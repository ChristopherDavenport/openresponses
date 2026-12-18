package anthropic

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"mime"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/ChristopherDavenport/openresponses"
	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
)

// Slug prefix for Claude extension types: tools, items and annotations
// the Open Responses specification does not define.
const slug = "anthropic."

// encodeRequest translates a request into the parameters of one Messages
// call. Fields the Messages API has no equivalent for are rejected with
// invalid_request naming the field; nothing is dropped silently.
// cfg holds the adapter's settings; see [WithMaxTokens], [WithCacheTTL]
// and [WithThinking].
func encodeRequest(req openresponses.Request, cfg config) (sdk.MessageNewParams, error) {
	if req.PreviousResponseID != "" {
		// The handler resolves continuation when it has a store. Reaching
		// here means it has none, and the Messages API keeps no state.
		return sdk.MessageNewParams{}, openresponses.PreviousResponseNotFound(req.PreviousResponseID)
	}
	p, err := encodeConfig(req, cfg)
	if err != nil {
		return sdk.MessageNewParams{}, err
	}
	messages, system, last, err := encodeInput(req.Input)
	if err != nil {
		return sdk.MessageNewParams{}, err
	}
	if n := len(messages); n > 0 && messages[n-1].OfAssistant != nil && !pausedTurn(req.Input[last]) {
		return sdk.MessageNewParams{}, prefill(req.Input, last)
	}
	if req.Instructions != "" {
		system = append([]sdk.TextBlockParam{{Text: req.Instructions}}, system...)
	}
	p.Messages = messages
	p.System = system
	if err := encodeExtra(req.Extra, cfg.forwardExtra, &p); err != nil {
		return sdk.MessageNewParams{}, err
	}
	return p, nil
}

// prefill is the error for an input whose encoding would end on an
// assistant turn, the one items[last] ends. Claude reads a trailing
// assistant turn as a prefix to continue, which models from Claude 4.6
// on refuse, as Anthropic documents, while in Open Responses a trailing
// assistant item is context to respond after: sent, the request would
// mean something other than the input (#77). Nothing is dropped or invented to make it pass. A turn
// Claude paused is resumed with its output as the last turn: the
// adapter's own continuation never passes through here, and a caller's
// is let through by [pausedTurn].
func prefill(items openresponses.Items, last int) *openresponses.Error {
	p := fmt.Sprintf("input[%d]", last)
	msg := fmt.Sprintf("the request would end on an assistant turn, at %s: Claude reads a trailing assistant turn as a prefix to continue (prefill), not as context to respond after; end the input with a user message or a function call output", p)
	if last < len(items)-1 {
		msg += fmt.Sprintf(" (the items after %s send Claude nothing)", p)
	}
	return invalid(p, msg)
}

// pausedTurn reports whether item, the last an input sends, is a
// server-side tool block: a server or MCP tool call (server_tool_use,
// mcp_tool_use) or a server-side tool's result (any *_tool_result, such
// as web_search_tool_result or mcp_tool_result). A turn Claude paused
// (pause_turn) that the adapter did not resume can end on any of them.
// Sent back, Claude carries the turn on, which is what Open Responses
// means by it too, so it is not prefill; the adapter's own continuation
// sends the same output, and a caller cannot write a prefix with such
// blocks. A paused turn can also end on text or thinking, but nothing in
// a response marks it as paused, so such an ending is refused as
// prefill.
func pausedTurn(item openresponses.Item) bool {
	it, ok := item.(*openresponses.UnknownItem)
	if !ok {
		return false
	}
	block, ok := strings.CutPrefix(it.Type, slug)
	return ok && (block == "server_tool_use" || block == "mcp_tool_use" || strings.HasSuffix(block, "_tool_result"))
}

// record applies docs/extensions.md section 1.6 to an input item or
// content part of type typ stamped by recIssuer. Another issuer's record
// is left out (skip), never refused: a transcript that moves between
// providers keeps it for the provider it came from. An unstamped record
// under a slug that is neither this adapter's nor the shared one is
// refused with param p.type, as PLAN rule 3 says.
func record(typ, recIssuer, p string) (skip bool, err error) {
	switch openresponses.ForeignRecord(issuer, typ, recIssuer) {
	case openresponses.RecordLeaveOut:
		return true, nil
	case openresponses.RecordRefuse:
		return false, unsupported(p + ".type")
	}
	return false, nil
}

// sidecar returns the error for a media field holding a sidecar:
// reference, or nil (docs/extensions.md section 1.7). The reference
// names a blob in a session store, which the writer resolves before it
// sends; passed on, it would be a URL Claude tries and fails to fetch.
func sidecar(param, value string) *openresponses.Error {
	// A URL parser strips leading and trailing C0 controls and spaces
	// before reading the scheme, so the match does too.
	value = strings.TrimFunc(value, func(r rune) bool { return r <= ' ' })
	if len(value) < len("sidecar:") || !strings.EqualFold(value[:len("sidecar:")], "sidecar:") {
		return nil
	}
	return invalid(param, fmt.Sprintf("%s is a sidecar: reference to a session store's blob; the writer resolves it to the media's bytes before sending, and the adapter never fetches it", param))
}

// encodeExtra reads the request's unknown top-level members by kind
// (PLAN rule 8). An anthropic.<field> member is the Messages API field
// <field>, sent as given; one naming a field the mapping already set is
// refused rather than allowed to contradict it. A member under another
// provider's slug is refused. A shared openresponses-experimental.
// member at the top level is not one this adapter implements, so it is
// ignored. Anything else is dropped, or forwarded under [WithExtra]
// without overriding a mapped field.
func encodeExtra(extra map[string]any, forward bool, p *sdk.MessageNewParams) error {
	if len(extra) == 0 {
		return nil
	}
	mapped, err := json.Marshal(p)
	if err != nil {
		return err
	}
	var set map[string]json.RawMessage
	if err := json.Unmarshal(mapped, &set); err != nil {
		return err
	}
	fields := map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(extra)) {
		if field, ok := strings.CutPrefix(key, slug); ok {
			if field == "" {
				return invalid(key, "an anthropic. member names a Messages API field after the slug")
			}
			if slices.Contains(samplingParams, field) {
				return sampling(key)
			}
			if _, ok := set[field]; ok {
				return invalid(key, fmt.Sprintf("%s conflicts with %s, which the request already sets", key, field))
			}
			fields[field] = extra[key]
			continue
		}
		if openresponses.ForeignMember(issuer, key) {
			return openresponses.InvalidRequest(openresponses.CodeUnsupportedParameter,
				fmt.Sprintf("%s is a setting for another provider, which the Messages API cannot honour", key), key)
		}
		if strings.HasPrefix(key, openresponses.ExtensionSlug) || !forward {
			continue
		}
		if slices.Contains(samplingParams, key) {
			return sampling(key)
		}
		if _, ok := set[key]; !ok {
			if _, ok := fields[key]; !ok {
				fields[key] = extra[key]
			}
		}
	}
	if len(fields) > 0 {
		p.SetExtraFields(fields)
	}
	return nil
}

func unsupported(param string) *openresponses.Error {
	return openresponses.InvalidRequest(openresponses.CodeUnsupportedParameter,
		fmt.Sprintf("%s is not supported by the Messages API", param), param)
}

// samplingParams are the Messages API's sampling parameters. API version
// 2026-10-21, which anthropic-sdk-go v2 sends, refuses each at any
// value, its default included, so the adapter refuses them before
// sending in whatever spelling it would send them.
var samplingParams = []string{"temperature", "top_p", "top_k"}

// sampling is the error for a sampling parameter, named by param.
func sampling(param string) *openresponses.Error {
	return openresponses.InvalidRequest(openresponses.CodeUnsupportedParameter,
		fmt.Sprintf("%s is not supported: the Messages API at version 2026-10-21 refuses temperature, top_p and top_k at any value", param), param)
}

func invalid(param, message string) *openresponses.Error {
	return openresponses.InvalidRequest(openresponses.CodeInvalidValue, message, param)
}

// encodeConfig maps the request's settings.
func encodeConfig(req openresponses.Request, cfg config) (sdk.MessageNewParams, error) {
	p := sdk.MessageNewParams{Model: sdk.Model(req.Model), MaxTokens: cfg.maxTokens}
	if req.MaxOutputTokens != nil {
		p.MaxTokens = int64(*req.MaxOutputTokens)
	}
	switch {
	case req.Temperature != nil:
		return p, sampling("temperature")
	case req.TopP != nil:
		return p, sampling("top_p")
	case req.PresencePenalty != nil:
		return p, unsupported("presence_penalty")
	case req.FrequencyPenalty != nil:
		return p, unsupported("frequency_penalty")
	case req.Includes(openresponses.IncludeOutputTextLogprobs):
		// top_logprobs alone requests nothing, so only the include is
		// refused; it is accepted without effect otherwise.
		return p, openresponses.InvalidRequest(openresponses.CodeUnsupportedParameter,
			"include message.output_text.logprobs is not supported by the Messages API", "include")
	case req.MaxToolCalls != nil:
		return p, unsupported("max_tool_calls")
	case req.Truncation == openresponses.TruncationAuto:
		return p, unsupported("truncation")
	case req.Text.Verbosity != "":
		return p, unsupported("text.verbosity")
	}
	if req.SafetyIdentifier != "" {
		p.Metadata = sdk.MetadataParam{UserID: param.NewOpt(req.SafetyIdentifier)}
	}
	if req.PromptCacheKey != "" {
		// Claude caches on request. A cache key is the client asking for it,
		// so the request opts in; the key itself has nothing to name. An
		// unset TTL is left off, and the API applies its five minutes.
		p.CacheControl = sdk.NewCacheControlEphemeralParam()
		p.CacheControl.TTL = cfg.cacheTTL
	}
	// metadata is the client's own bookkeeping; the response echoes it and
	// nothing upstream wants it.

	switch req.ServiceTier {
	case "":
	case openresponses.ServiceTierAuto:
		p.ServiceTier = sdk.MessageNewParamsServiceTierAuto
	case openresponses.ServiceTierDefault:
		p.ServiceTier = sdk.MessageNewParamsServiceTierStandardOnly
	default:
		return p, unsupported("service_tier")
	}

	thinking := cfg.thinking
	if thinking == ThinkingAuto {
		thinking = ThinkingFor(req.Model)
	}
	if err := encodeReasoning(req.Reasoning, req.Model, thinking, thinkingConflict(req), &p); err != nil {
		return p, err
	}

	if f := req.Text.Format; f != nil {
		switch f.Type {
		case "", openresponses.TextFormatText:
		case openresponses.TextFormatJSONSchema:
			var schema map[string]any
			if err := json.Unmarshal(f.Schema, &schema); err != nil || schema == nil {
				return p, invalid("text.format.schema", "schema is not a JSON object")
			}
			p.OutputConfig.Format = sdk.JSONOutputFormatParam{Schema: schema}
		default:
			// json_object has no schema to constrain against.
			return p, unsupported("text.format.type")
		}
	}

	tools, err := encodeTools(req.Tools)
	if err != nil {
		return p, err
	}
	p.Tools = tools

	choice, err := encodeToolChoice(req.ToolChoice, req.ParallelToolCalls != nil && !*req.ParallelToolCalls)
	if err != nil {
		return p, err
	}
	p.ToolChoice = choice
	return p, nil
}

// encodeReasoning maps the effort and the summary setting onto the
// encoding the model's generation takes (see [Thinking] and the README's
// table). The shared openresponses-experimental.effort member, when it
// asks for max, takes the place of reasoning.effort. Whether a model
// takes the value is the model's business.
func encodeReasoning(r openresponses.ReasoningConfig, model string, thinking Thinking, conflict string, p *sdk.MessageNewParams) error {
	effort := sdk.OutputConfigEffort("")
	switch r.Effort {
	case "":
	case openresponses.ReasoningEffortNone:
		effort = "none"
	case openresponses.ReasoningEffortMinimal, openresponses.ReasoningEffortLow:
		effort = sdk.OutputConfigEffortLow
	case openresponses.ReasoningEffortMedium:
		effort = sdk.OutputConfigEffortMedium
	case openresponses.ReasoningEffortHigh:
		effort = sdk.OutputConfigEffortHigh
	case openresponses.ReasoningEffortXHigh:
		effort = sdk.OutputConfigEffortXhigh
	default:
		return invalid("reasoning.effort", fmt.Sprintf("unknown reasoning effort %q", r.Effort))
	}
	if r.ExtendedEffort() == openresponses.EffortMax {
		effort = sdk.OutputConfigEffortMax
	}
	switch {
	case effort == "none" && thinking == ThinkingAlwaysOn:
		// Sending a request the model is known to refuse would lose the
		// reason; this one names it.
		return invalid("reasoning.effort", fmt.Sprintf("model %s always thinks and cannot turn thinking off; use effort low instead of none", model))
	case effort == "none" && thinking == ThinkingBetweenTools:
		p.Thinking = sdk.ThinkingConfigParamUnion{OfBetweenTools: &sdk.ThinkingConfigBetweenToolsParam{}}
	case effort == "none":
		p.Thinking = sdk.ThinkingConfigParamUnion{OfDisabled: &sdk.ThinkingConfigDisabledParam{}}
	case effort == "" && r.Summary == "":
	case conflict != "" && r.Summary != "":
		// No thinking, so no summary to show.
		return openresponses.InvalidRequest(openresponses.CodeUnsupportedParameter,
			fmt.Sprintf("reasoning.summary needs thinking, which Claude refuses with %s", conflict), "reasoning.summary")
	case conflict != "" && thinking == ThinkingBudget:
		// Before 4.6 an effort is only a thinking budget.
		return openresponses.InvalidRequest(openresponses.CodeUnsupportedParameter,
			fmt.Sprintf("%s rules out thinking, the only way model %s takes reasoning.effort", conflict, model), conflict)
	case thinking == ThinkingBudget:
		if effort == "" {
			// A summary alone asks for thinking at the API's default
			// effort, which is high.
			effort = sdk.OutputConfigEffortHigh
		}
		p.Thinking = sdk.ThinkingConfigParamUnion{OfEnabled: &sdk.ThinkingConfigEnabledParam{BudgetTokens: thinkingBudget(effort, p.MaxTokens)}}
	case conflict != "":
		// Claude refuses thinking with a forced tool or modified
		// sampling, so the effort goes alone.
		p.OutputConfig.Effort = effort
	default:
		p.OutputConfig.Effort = effort
		// Thinking is sent with every effort: Claude 4.6 to 4.8 do not
		// think without it. Without a summary the thinking text is
		// omitted, and the signature still comes back.
		display := sdk.ThinkingConfigAdaptiveDisplayOmitted
		if r.Summary != "" {
			display = sdk.ThinkingConfigAdaptiveDisplaySummarized
		}
		p.Thinking = sdk.ThinkingConfigParamUnion{OfAdaptive: &sdk.ThinkingConfigAdaptiveParam{Display: display}}
	}
	return nil
}

// thinkingConflict returns the request parameter Claude refuses
// thinking with, or "": a forced tool (tool_choice required or a named
// function). The sampling parameters Claude also refused thinking with
// are refused outright (see sampling). The README's table says what
// each encoding does then.
func thinkingConflict(req openresponses.Request) string {
	if req.ToolChoice.Function != nil || req.ToolChoice.Mode == openresponses.ToolChoiceRequired {
		return "tool_choice"
	}
	return ""
}

// thinkingBudgets are the budget_tokens sent for each effort under
// [ThinkingBudget]. Each is below [DefaultMaxTokens], and 1024 is the
// API's minimum.
var thinkingBudgets = map[sdk.OutputConfigEffort]int64{
	sdk.OutputConfigEffortLow:    1024,
	sdk.OutputConfigEffortMedium: 4096,
	sdk.OutputConfigEffortHigh:   16384,
	sdk.OutputConfigEffortXhigh:  24576,
	sdk.OutputConfigEffortMax:    32000,
}

// thinkingBudget returns the budget for effort, lowered below maxTokens
// as the API requires, but never below the API's minimum of 1024: a
// max_tokens that leaves no room for that is the API's to refuse.
func thinkingBudget(effort sdk.OutputConfigEffort, maxTokens int64) int64 {
	b := thinkingBudgets[effort]
	if b >= maxTokens {
		b = max(maxTokens-1, 1024)
	}
	return b
}

// ThinkingFor derives the effort encoding from a model ID, as
// [ThinkingAuto] does, by the README's table; it never returns
// ThinkingAuto. It is exported for a client that fits an effort to the
// model before it sends a request and cannot ask [Adapter.Describe],
// such as one behind a gateway without the models endpoint: the adapter
// refuses none for a model that is [ThinkingAlwaysOn]. The family is the first of
// opus, sonnet, haiku, fable and mythos after "claude-"; the version is
// the first number after "claude-" and the one after it when that is a
// one- or two-digit minor version, with - or . between them. So
// claude-opus-4-5, claude-opus-4.5 (OpenRouter's form),
// claude-3-7-sonnet-20250219, claude-sonnet-4@20250514 and
// us.anthropic.claude-haiku-4-5-20251001-v1:0 all read. An ID that names
// no version is taken to take adaptive thinking with none disabled,
// which most current models accept.
func ThinkingFor(model string) Thinking {
	i := strings.Index(model, "claude-")
	if i < 0 {
		return ThinkingAdaptive
	}
	name := model[i+len("claude-"):]
	if j := strings.IndexAny(name, "@[:"); j >= 0 {
		name = name[:j]
	}
	family := ""
	major, minor := -1, 0
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '.' })
	for k, part := range parts {
		switch part {
		case "opus", "sonnet", "haiku", "fable", "mythos":
			if family == "" {
				family = part
			}
		}
		if major >= 0 {
			continue
		}
		if n, ok := version(part); ok {
			major = n
			if k+1 < len(parts) {
				if m, ok := version(parts[k+1]); ok {
					minor = m
				}
			}
		}
	}
	atLeast := func(maj, min int) bool { return major > maj || major == maj && minor >= min }
	switch {
	case family == "fable" || family == "mythos":
		// Always on, Mythos Preview included.
		return ThinkingAlwaysOn
	case major < 0:
		return ThinkingAdaptive
	case !atLeast(4, 6):
		return ThinkingBudget
	case family == "opus" && atLeast(5, 5):
		return ThinkingAlwaysOn
	case family == "sonnet" && atLeast(5, 5):
		return ThinkingBetweenTools
	}
	return ThinkingAdaptive
}

// version reads a one- or two-digit version number; a date such as
// 20250514 is not one.
func version(s string) (int, bool) {
	if len(s) == 0 || len(s) > 2 {
		return 0, false
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

// encodeTools maps function tools and passes anthropic.* tools through:
// the slug is stripped from the type and the rest of the tool is sent as
// written, so {"type": "anthropic.web_search_20260209", "name":
// "web_search"} is the web search tool.
func encodeTools(tools openresponses.Tools) ([]sdk.ToolUnionParam, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	out := make([]sdk.ToolUnionParam, 0, len(tools))
	for i, tool := range tools {
		p := fmt.Sprintf("tools[%d]", i)
		switch t := tool.(type) {
		case *openresponses.FunctionTool:
			schema := json.RawMessage(`{"type":"object"}`)
			if len(t.Parameters) > 0 && string(t.Parameters) != "null" {
				if !json.Valid(t.Parameters) {
					return nil, invalid(p+".parameters", "parameters is not valid JSON")
				}
				schema = t.Parameters
			}
			fn := sdk.ToolParam{Name: t.Name, InputSchema: param.Override[sdk.ToolInputSchemaParam](schema)}
			if t.Description != "" {
				fn.Description = param.NewOpt(t.Description)
			}
			if t.Strict != nil {
				fn.Strict = param.NewOpt(*t.Strict)
			}
			out = append(out, sdk.ToolUnionParam{OfTool: &fn})
		case *openresponses.UnknownTool:
			raw, err := unslug(t.Type, t.Raw)
			if err != nil {
				return nil, invalid(p+".type", err.Error())
			}
			if raw == nil {
				return nil, unsupported(p + ".type")
			}
			out = append(out, param.Override[sdk.ToolUnionParam](raw))
		default:
			return nil, unsupported(p + ".type")
		}
	}
	return out, nil
}

// unslug returns raw with the anthropic. prefix removed from its type, or
// nil when typ does not carry the prefix.
func unslug(typ string, raw json.RawMessage) (json.RawMessage, error) {
	name, ok := strings.CutPrefix(typ, slug)
	if !ok {
		return nil, nil
	}
	fields := map[string]json.RawMessage{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
	}
	fields["type"] = json.RawMessage(strconvQuote(name))
	return json.Marshal(fields)
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func encodeToolChoice(c openresponses.ToolChoice, disableParallel bool) (sdk.ToolChoiceUnionParam, error) {
	var opt param.Opt[bool]
	if disableParallel {
		opt = param.NewOpt(true)
	}
	switch {
	case c.Function != nil:
		return sdk.ToolChoiceUnionParam{OfTool: &sdk.ToolChoiceToolParam{Name: c.Function.Name, DisableParallelToolUse: opt}}, nil
	case c.Allowed != nil:
		// No way to allow a subset of the configured tools.
		return sdk.ToolChoiceUnionParam{}, unsupported("tool_choice.type")
	case c.Mode == openresponses.ToolChoiceNone:
		return sdk.ToolChoiceUnionParam{OfNone: &sdk.ToolChoiceNoneParam{}}, nil
	case c.Mode == openresponses.ToolChoiceRequired:
		return sdk.ToolChoiceUnionParam{OfAny: &sdk.ToolChoiceAnyParam{DisableParallelToolUse: opt}}, nil
	case c.Mode == openresponses.ToolChoiceAuto, c.Mode == "" && disableParallel:
		return sdk.ToolChoiceUnionParam{OfAuto: &sdk.ToolChoiceAutoParam{DisableParallelToolUse: opt}}, nil
	case c.Mode != "":
		return sdk.ToolChoiceUnionParam{}, invalid("tool_choice", fmt.Sprintf("unknown tool choice %q", c.Mode))
	}
	return sdk.ToolChoiceUnionParam{}, nil
}

// encodeInput folds the items into alternating user and assistant
// messages. Everything the user side sends (messages, function outputs)
// joins one user message; everything the assistant produced (messages,
// function calls, reasoning, extension blocks) joins one assistant
// message, so a tool result always directly follows the message that
// called it. System and developer messages before every other item are
// returned separately for the system prompt; a later one stays where it
// is, as user text, so the system prompt and the cached prefix it
// starts do not change. last is the index of the last item that sent
// a block, so the item that ends the last message; -1 when none did.
func encodeInput(items openresponses.Items) (messages []sdk.MessageParam, system []sdk.TextBlockParam, last int, err error) {
	last = -1
	var at int // the index of the item being encoded
	add := func(role string, blocks []sdk.ContentBlockParamUnion) {
		if len(blocks) == 0 {
			return
		}
		last = at
		if n := len(messages); n > 0 && messageRole(messages[n-1]) == role {
			messages[n-1] = newMessage(role, append(messageContent(messages[n-1]), blocks...))
			return
		}
		messages = append(messages, newMessage(role, blocks))
	}
	leading := true // no item but system and developer messages yet
	for i, item := range items {
		at = i
		p := fmt.Sprintf("input[%d]", i)
		msg, isMessage := item.(*openresponses.Message)
		if !isMessage || msg.Role != openresponses.RoleSystem && msg.Role != openresponses.RoleDeveloper {
			leading = false
		}
		switch it := item.(type) {
		case *openresponses.Message:
			blocks, err := encodeBlocks(it.Content, p+".content", it.Role == openresponses.RoleAssistant)
			if err != nil {
				return nil, nil, -1, err
			}
			switch it.Role {
			case openresponses.RoleUser:
				add(roleUser, blocks)
			case openresponses.RoleAssistant:
				add(roleAssistant, blocks)
			case openresponses.RoleSystem, openresponses.RoleDeveloper:
				if !leading {
					add(roleUser, blocks)
					continue
				}
				// blocks has no entry for a part left out as another
				// issuer's, so the error names the part by its place in
				// the content.
				j := 0
				for k, c := range it.Content {
					if u, ok := c.(*openresponses.UnknownContent); ok {
						if skip, _ := record(u.Type, openresponses.ContentIssuer(u), ""); skip {
							continue
						}
					}
					if blocks[j].OfText == nil {
						return nil, nil, -1, unsupported(fmt.Sprintf("%s.content[%d].type", p, k))
					}
					system = append(system, *blocks[j].OfText)
					j++
				}
			default:
				return nil, nil, -1, invalid(p+".role", fmt.Sprintf("unknown role %q", it.Role))
			}
		case *openresponses.FunctionCall:
			input, err := decodeArguments(it.Arguments)
			if err != nil {
				return nil, nil, -1, invalid(p+".arguments", "arguments is not a JSON object: "+err.Error())
			}
			add(roleAssistant, []sdk.ContentBlockParamUnion{sdk.NewToolUseBlock(toolUseID(it.CallID), input, it.Name)})
		case *openresponses.FunctionCallOutput:
			block, err := encodeFunctionOutput(it, p+".output")
			if err != nil {
				return nil, nil, -1, err
			}
			add(roleUser, []sdk.ContentBlockParamUnion{block})
		case *openresponses.ReasoningItem:
			if !replayable(it) {
				// Claude refuses a thinking block it did not sign, and
				// reasoning nobody or another issuer claimed is left out
				// whole; see replayable.
				continue
			}
			// A thinking block is its text and its signature, both returned
			// unchanged. The text lives in the summary (see decoder).
			text := it.Summary.Text()
			if text == "" {
				text = it.Content.Text()
			}
			add(roleAssistant, []sdk.ContentBlockParamUnion{sdk.NewThinkingBlock(it.EncryptedContent, text)})
		case *openresponses.UnknownItem:
			skip, err := record(it.Type, openresponses.ItemIssuer(it), p)
			if err != nil {
				return nil, nil, -1, err
			}
			if skip {
				continue
			}
			block, err := extensionBlock(it.Type, it.Raw)
			if err != nil {
				return nil, nil, -1, invalid(p, err.Error())
			}
			if block == nil {
				return nil, nil, -1, unsupported(p + ".type")
			}
			add(roleAssistant, []sdk.ContentBlockParamUnion{param.Override[sdk.ContentBlockParamUnion](block)})
		default:
			// Compaction and item_reference need state this adapter does not
			// keep.
			return nil, nil, -1, unsupported(p + ".type")
		}
	}
	for i, m := range messages {
		if m.OfUser != nil {
			messages[i] = newMessage(roleUser, toolResultsFirst(m.OfUser.Content))
		}
	}
	return messages, system, last, nil
}

// The roles of the messages encodeInput builds. anthropic-sdk-go v2 has
// one param type per role, so a message's role is which field is set.
const (
	roleUser      = "user"
	roleAssistant = "assistant"
)

// newMessage returns a user or assistant message holding blocks.
func newMessage(role string, blocks []sdk.ContentBlockParamUnion) sdk.MessageParam {
	if role == roleAssistant {
		return sdk.NewAssistantMessage(blocks...)
	}
	return sdk.NewUserMessage(blocks...)
}

// messageRole returns the role of a message newMessage built.
func messageRole(m sdk.MessageParam) string {
	if m.OfAssistant != nil {
		return roleAssistant
	}
	return roleUser
}

// messageContent returns the blocks of a message newMessage built.
func messageContent(m sdk.MessageParam) []sdk.ContentBlockParamUnion {
	if m.OfAssistant != nil {
		return m.OfAssistant.Content
	}
	if m.OfUser != nil {
		return m.OfUser.Content
	}
	return nil
}

// toolResultsFirst orders a user turn the way Claude requires: every
// tool_result block first, then the other blocks, each kind in input
// order. A note or message that arrived between function outputs then
// follows them all.
func toolResultsFirst(blocks []sdk.ContentBlockParamUnion) []sdk.ContentBlockParamUnion {
	out := make([]sdk.ContentBlockParamUnion, 0, len(blocks))
	for _, b := range blocks {
		if b.OfToolResult != nil {
			out = append(out, b)
		}
	}
	for _, b := range blocks {
		if b.OfToolResult == nil {
			out = append(out, b)
		}
	}
	return out
}

// replayable reports whether a reasoning item goes back to Claude as a
// thinking block (docs/extensions.md, section 4). Only an item this
// adapter issued (same <issuer> part) with encrypted_content does: that
// is Claude's signature. An item another issuer stamped, or one with no
// issuer, is left out whole, summary too: its encrypted_content cannot
// be told from another provider's (Claude's signatures and the base64
// the Gemini adapter writes are both base64 text), Claude refuses a
// thinking block without a signature, and a summary sent as assistant
// text would put words in Claude's mouth that it never wrote.
func replayable(it *openresponses.ReasoningItem) bool {
	return it.EncryptedContent != "" && openresponses.SameIssuer(it.Issuer(), issuer)
}

// toolUseID returns the id a call_id is sent as. Claude holds tool_use
// ids to ^[a-zA-Z0-9_-]+$, and other servers mint call_ids outside it
// (functions.read:0), so such an id is rewritten to call_ followed by
// the first 24 hex digits of its SHA-256. The function is the same for
// the call and its output, so they still pair; an id the pattern accepts
// passes unchanged. Responses carry Claude's own ids, so a rewritten id
// never appears in one.
func toolUseID(callID string) string {
	if callID != "" && strings.IndexFunc(callID, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) < 0 {
		return callID
	}
	sum := sha256.Sum256([]byte(callID))
	return "call_" + hex.EncodeToString(sum[:])[:24]
}

func decodeArguments(s string) (map[string]any, error) {
	args := map[string]any{}
	if strings.TrimSpace(s) == "" {
		return args, nil
	}
	if err := json.Unmarshal([]byte(s), &args); err != nil {
		return nil, err
	}
	return args, nil
}

// encodeFunctionOutput builds the tool_result block. Text and media parts
// are carried as content; the tool_use_id is the call_id, which is the
// id Claude issued when the call came from this adapter, rewritten as
// [toolUseID] says when it is not. An output marked
// [openresponses.MemberIsError] sets is_error.
func encodeFunctionOutput(out *openresponses.FunctionCallOutput, p string) (sdk.ContentBlockParamUnion, error) {
	result := sdk.ToolResultBlockParam{ToolUseID: toolUseID(out.CallID)}
	if openresponses.ItemIsError(out) {
		// MemberIsError is MCP's isError; Messages has is_error.
		result.IsError = param.NewOpt(true)
	}
	if out.Output.Parts == nil {
		if out.Output.Text != "" {
			result.Content = []sdk.ToolResultBlockParamContentUnion{{OfText: &sdk.TextBlockParam{Text: out.Output.Text}}}
		}
		return sdk.ContentBlockParamUnion{OfToolResult: &result}, nil
	}
	for j, part := range out.Output.Parts {
		pp := fmt.Sprintf("%s[%d]", p, j)
		switch c := part.(type) {
		case *openresponses.Text:
			result.Content = append(result.Content, sdk.ToolResultBlockParamContentUnion{OfText: &sdk.TextBlockParam{Text: c.Text}})
		case *openresponses.InputText:
			result.Content = append(result.Content, sdk.ToolResultBlockParamContentUnion{OfText: &sdk.TextBlockParam{Text: c.Text}})
		case *openresponses.OutputText:
			result.Content = append(result.Content, sdk.ToolResultBlockParamContentUnion{OfText: &sdk.TextBlockParam{Text: c.Text}})
		case *openresponses.InputImage:
			img, err := imageBlock(c, pp)
			if err != nil {
				return sdk.ContentBlockParamUnion{}, err
			}
			result.Content = append(result.Content, sdk.ToolResultBlockParamContentUnion{OfImage: img})
		case *openresponses.InputFile:
			block, err := fileBlock(c, pp)
			if err != nil {
				return sdk.ContentBlockParamUnion{}, err
			}
			switch {
			case block.OfDocument != nil:
				result.Content = append(result.Content, sdk.ToolResultBlockParamContentUnion{OfDocument: block.OfDocument})
			case block.OfImage != nil:
				result.Content = append(result.Content, sdk.ToolResultBlockParamContentUnion{OfImage: block.OfImage})
			}
		case *openresponses.UnknownContent:
			skip, err := record(c.Type, openresponses.ContentIssuer(c), pp)
			if err != nil {
				return sdk.ContentBlockParamUnion{}, err
			}
			if skip {
				continue
			}
			block, err := extensionBlock(c.Type, c.Raw)
			if err != nil {
				return sdk.ContentBlockParamUnion{}, invalid(pp, err.Error())
			}
			if block == nil {
				return sdk.ContentBlockParamUnion{}, unsupported(pp + ".type")
			}
			result.Content = append(result.Content, param.Override[sdk.ToolResultBlockParamContentUnion](block))
		default:
			return sdk.ContentBlockParamUnion{}, unsupported(pp + ".type")
		}
	}
	return sdk.ContentBlockParamUnion{OfToolResult: &result}, nil
}

// extensionBlock returns the block an anthropic.* item or content part
// carries: either is {"type": "anthropic.<block type>", ..., "block":
// <block>}. It returns nil, nil for a type without the slug.
func extensionBlock(typ string, raw json.RawMessage) (json.RawMessage, error) {
	if !strings.HasPrefix(typ, slug) {
		return nil, nil
	}
	var wrapper struct {
		Block json.RawMessage `json:"block"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return nil, err
	}
	if len(wrapper.Block) == 0 || !json.Valid(wrapper.Block) || string(wrapper.Block) == "null" {
		return nil, fmt.Errorf("%s has no block", typ)
	}
	return wrapper.Block, nil
}

// encodeBlocks maps message content. Text of any flavour is a text
// block; images and files become image and document blocks; an
// anthropic.* part is the block it carries, and another issuer's part
// is left out (see [record]).
//
// An assistant message's refusal parts are left out (assistant set),
// whoever wrote them: a refusal's explanation (this adapter's comes from
// stop_details.explanation) has no form in a Messages request,
// Anthropic's guidance is to discard a refused response's output, and
// replayed as text it makes Claude refuse later requests (#77).
func encodeBlocks(contents openresponses.Contents, p string, assistant bool) ([]sdk.ContentBlockParamUnion, error) {
	blocks := make([]sdk.ContentBlockParamUnion, 0, len(contents))
	for j, content := range contents {
		pp := fmt.Sprintf("%s[%d]", p, j)
		switch c := content.(type) {
		case *openresponses.InputText:
			blocks = append(blocks, sdk.NewTextBlock(c.Text))
		case *openresponses.OutputText:
			blocks = append(blocks, sdk.NewTextBlock(c.Text))
		case *openresponses.Text:
			blocks = append(blocks, sdk.NewTextBlock(c.Text))
		case *openresponses.Refusal:
			if assistant {
				continue
			}
			blocks = append(blocks, sdk.NewTextBlock(c.Refusal))
		case *openresponses.InputImage:
			img, err := imageBlock(c, pp)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, sdk.ContentBlockParamUnion{OfImage: img})
		case *openresponses.InputFile:
			block, err := fileBlock(c, pp)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, block)
		case *openresponses.InputVideo:
			return nil, unsupported(pp + ".type")
		case *openresponses.UnknownContent:
			skip, err := record(c.Type, openresponses.ContentIssuer(c), pp)
			if err != nil {
				return nil, err
			}
			if skip {
				continue
			}
			block, err := extensionBlock(c.Type, c.Raw)
			if err != nil {
				return nil, invalid(pp, err.Error())
			}
			if block == nil {
				return nil, unsupported(pp + ".type")
			}
			blocks = append(blocks, param.Override[sdk.ContentBlockParamUnion](block))
		default:
			return nil, unsupported(pp + ".type")
		}
	}
	return blocks, nil
}

// imageBlock maps an input_image: a Files API id, a data URL as base64,
// or any other URL but a sidecar: reference as a URL source for the API
// to fetch.
func imageBlock(c *openresponses.InputImage, p string) (*sdk.ImageBlockParam, error) {
	if err := sidecar(p+".image_url", c.ImageURL); err != nil {
		return nil, err
	}
	// detail is a resolution hint the Messages API does not take.
	switch {
	case c.FileID != "":
		return &sdk.ImageBlockParam{Source: sdk.ImageBlockParamSourceUnion{OfFile: &sdk.FileImageSourceParam{FileID: c.FileID}}}, nil
	case strings.HasPrefix(c.ImageURL, "data:"):
		mt, data, err := parseDataURL(c.ImageURL)
		if err != nil {
			return nil, invalid(p+".image_url", err.Error())
		}
		return &sdk.ImageBlockParam{Source: sdk.ImageBlockParamSourceUnion{OfBase64: &sdk.Base64ImageSourceParam{
			MediaType: sdk.Base64ImageSourceMediaType(mt), Data: base64.StdEncoding.EncodeToString(data),
		}}}, nil
	case c.ImageURL != "":
		if u, err := url.Parse(c.ImageURL); err != nil || u.Scheme == "" {
			return nil, invalid(p+".image_url", "not a URL: "+c.ImageURL)
		}
		return &sdk.ImageBlockParam{Source: sdk.ImageBlockParamSourceUnion{OfURL: &sdk.URLImageSourceParam{URL: c.ImageURL}}}, nil
	}
	return nil, openresponses.InvalidRequest(openresponses.CodeMissingRequiredParameter, "input_image needs image_url or file_id", p)
}

// fileBlock maps an input_file onto a document block, or an image block
// when the file is an image. Inline data is a data URL or bare base64
// typed by the filename; PDFs and text are the document sources the API
// takes.
func fileBlock(f *openresponses.InputFile, p string) (sdk.ContentBlockParamUnion, error) {
	doc := func(src sdk.DocumentBlockParamSourceUnion) sdk.ContentBlockParamUnion {
		d := &sdk.DocumentBlockParam{Source: src}
		if f.Filename != "" {
			d.Title = param.NewOpt(f.Filename)
		}
		return sdk.ContentBlockParamUnion{OfDocument: d}
	}
	if err := sidecar(p+".file_url", f.FileURL); err != nil {
		return sdk.ContentBlockParamUnion{}, err
	}
	if err := sidecar(p+".file_data", f.FileData); err != nil {
		return sdk.ContentBlockParamUnion{}, err
	}
	switch {
	case f.FileID != "":
		return doc(sdk.DocumentBlockParamSourceUnion{OfFile: &sdk.FileDocumentSourceParam{FileID: f.FileID}}), nil
	case f.FileURL != "":
		if u, err := url.Parse(f.FileURL); err != nil || u.Scheme == "" {
			return sdk.ContentBlockParamUnion{}, invalid(p+".file_url", "not a URL: "+f.FileURL)
		}
		return doc(sdk.DocumentBlockParamSourceUnion{OfURL: &sdk.URLPDFSourceParam{URL: f.FileURL}}), nil
	case f.FileData != "":
		var mt string
		var data []byte
		if strings.HasPrefix(f.FileData, "data:") {
			var err error
			if mt, data, err = parseDataURL(f.FileData); err != nil {
				return sdk.ContentBlockParamUnion{}, invalid(p+".file_data", err.Error())
			}
		} else {
			var err error
			if data, err = base64.StdEncoding.DecodeString(f.FileData); err != nil {
				return sdk.ContentBlockParamUnion{}, invalid(p+".file_data", "file_data is not base64: "+err.Error())
			}
			if mt = typeByExtension(f.Filename); mt == "" {
				return sdk.ContentBlockParamUnion{}, invalid(p+".filename", "file_data needs a filename with a known extension, or a data URL with a media type")
			}
		}
		switch {
		case mt == "application/pdf":
			return doc(sdk.DocumentBlockParamSourceUnion{OfBase64: &sdk.Base64PDFSourceParam{Data: base64.StdEncoding.EncodeToString(data)}}), nil
		case strings.HasPrefix(mt, "text/"):
			return doc(sdk.DocumentBlockParamSourceUnion{OfText: &sdk.PlainTextSourceParam{Data: string(data)}}), nil
		case strings.HasPrefix(mt, "image/"):
			return sdk.ContentBlockParamUnion{OfImage: &sdk.ImageBlockParam{Source: sdk.ImageBlockParamSourceUnion{OfBase64: &sdk.Base64ImageSourceParam{
				MediaType: sdk.Base64ImageSourceMediaType(mt), Data: base64.StdEncoding.EncodeToString(data),
			}}}}, nil
		}
		return sdk.ContentBlockParamUnion{}, invalid(p+".file_data", fmt.Sprintf("the Messages API takes PDF, text and image files, not %s", mt))
	}
	return sdk.ContentBlockParamUnion{}, openresponses.InvalidRequest(openresponses.CodeMissingRequiredParameter,
		"input_file needs file_data, file_url or file_id", p)
}

// typeByExtension infers a media type from a path, without the charset
// parameter Go adds to text types.
func typeByExtension(p string) string {
	mt, _, err := mime.ParseMediaType(mime.TypeByExtension(path.Ext(p)))
	if err != nil {
		return ""
	}
	return mt
}

// parseDataURL decodes data:<media type>[;base64],<data>.
func parseDataURL(raw string) (string, []byte, error) {
	meta, payload, ok := strings.Cut(strings.TrimPrefix(raw, "data:"), ",")
	if !ok {
		return "", nil, fmt.Errorf("data URL has no comma")
	}
	mt, isBase64 := strings.CutSuffix(meta, ";base64")
	if i := strings.IndexByte(mt, ';'); i >= 0 {
		mt = mt[:i]
	}
	if mt == "" {
		return "", nil, fmt.Errorf("data URL has no media type")
	}
	if isBase64 {
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return "", nil, fmt.Errorf("data URL payload is not base64: %w", err)
		}
		return mt, data, nil
	}
	data, err := url.PathUnescape(payload)
	if err != nil {
		return "", nil, fmt.Errorf("data URL payload: %w", err)
	}
	return mt, []byte(data), nil
}
