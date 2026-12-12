package anthropic

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/openresponses"
	sdk "github.com/anthropics/anthropic-sdk-go/v2"
)

func ptr[T any](v T) *T { return &v }

// defaults are the settings New gives an adapter.
var defaults = config{maxTokens: DefaultMaxTokens}

func errorsAs(err error, target **openresponses.Error) bool { return errors.As(err, target) }

// wantErr asserts err is an *openresponses.Error with the given code and
// param.
func wantErr(t *testing.T, err error, code, param string) {
	t.Helper()
	var oerr *openresponses.Error
	if !errors.As(err, &oerr) {
		t.Fatalf("err = %v, want *openresponses.Error", err)
	}
	if oerr.Code != code || oerr.Param != param {
		t.Fatalf("err = %s/%s (%s), want %s/%s", oerr.Code, oerr.Param, oerr.Message, code, param)
	}
}

func encode(t *testing.T, req openresponses.Request) sdk.MessageNewParams {
	t.Helper()
	p, err := encodeRequest(req, defaults)
	if err != nil {
		t.Fatalf("encodeRequest: %v", err)
	}
	return p
}

// wire returns the request body the SDK would send.
func wire(t *testing.T, p sdk.MessageNewParams) map[string]any {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestEncodeSystem(t *testing.T) {
	p := encode(t, openresponses.Request{
		Model:        "claude-opus-5",
		Instructions: "Be brief.",
		Input: openresponses.Items{
			openresponses.SystemText("You are a pirate."),
			openresponses.DeveloperText("Answer in French."),
			openresponses.UserText("Hello"),
		},
	})
	var got []string
	for _, b := range p.System {
		got = append(got, b.Text)
	}
	if strings.Join(got, "|") != "Be brief.|You are a pirate.|Answer in French." {
		t.Fatalf("system = %q", got)
	}
	if len(p.Messages) != 1 || messageRole(p.Messages[0]) != roleUser || messageContent(p.Messages[0])[0].OfText.Text != "Hello" {
		t.Fatalf("messages = %+v", p.Messages)
	}
	if p.MaxTokens != DefaultMaxTokens || p.Model != "claude-opus-5" {
		t.Fatalf("max_tokens/model = %d/%s", p.MaxTokens, p.Model)
	}
}

// TestEncodeLateSystem covers a system or developer message after another
// item: it stays in place as user text, and the system prompt is only
// what came before.
func TestEncodeLateSystem(t *testing.T) {
	p := encode(t, openresponses.Request{Input: openresponses.Items{
		openresponses.DeveloperText("You are dax."),
		openresponses.UserText("Read a.go"),
		&openresponses.FunctionCall{CallID: "toolu_1", Name: "read", Arguments: `{}`},
		openresponses.NewFunctionCallOutput("toolu_1", "package a"),
		openresponses.DeveloperText("The policy allowed read."),
		openresponses.AssistantText("Done."),
		openresponses.SystemText("Be brief."),
	}})
	if len(p.System) != 1 || p.System[0].Text != "You are dax." {
		t.Fatalf("system = %+v", p.System)
	}
	if len(p.Messages) != 5 {
		t.Fatalf("got %d messages, want 5", len(p.Messages))
	}
	tools := p.Messages[2]
	if messageRole(tools) != roleUser || len(messageContent(tools)) != 2 || messageContent(tools)[0].OfToolResult == nil || messageContent(tools)[1].OfText.Text != "The policy allowed read." {
		t.Fatalf("note after the tool result = %+v", tools)
	}
	if last := p.Messages[4]; messageRole(last) != roleUser || messageContent(last)[0].OfText.Text != "Be brief." {
		t.Fatalf("trailing system message = %+v", last)
	}
}

func TestEncodeTurns(t *testing.T) {
	p := encode(t, openresponses.Request{
		Input: openresponses.Items{
			openresponses.UserText("What is the weather?"),
			openresponses.StampItem(&openresponses.ReasoningItem{
				Summary:          openresponses.Contents{&openresponses.SummaryText{Text: "Need a lookup."}},
				EncryptedContent: "sig==",
			}, issuer),
			openresponses.AssistantText("Let me check."),
			&openresponses.FunctionCall{CallID: "toolu_1", Name: "weather", Arguments: `{"city":"Oslo"}`},
			openresponses.NewFunctionCallOutput("toolu_1", "rainy"),
			openresponses.UserText("Thanks"),
		},
	})
	if len(p.Messages) != 3 {
		t.Fatalf("got %d messages, want 3", len(p.Messages))
	}
	assistant := p.Messages[1]
	if messageRole(assistant) != roleAssistant || len(messageContent(assistant)) != 3 {
		t.Fatalf("assistant = %+v", assistant)
	}
	if th := messageContent(assistant)[0].OfThinking; th == nil || th.Signature != "sig==" || th.Thinking != "Need a lookup." {
		t.Fatalf("thinking = %+v", messageContent(assistant)[0])
	}
	if messageContent(assistant)[1].OfText.Text != "Let me check." {
		t.Fatalf("text = %+v", messageContent(assistant)[1])
	}
	if tu := messageContent(assistant)[2].OfToolUse; tu == nil || tu.ID != "toolu_1" || tu.Name != "weather" || tu.Input.(map[string]any)["city"] != "Oslo" {
		t.Fatalf("tool use = %+v", messageContent(assistant)[2])
	}
	user := p.Messages[2]
	if messageRole(user) != roleUser || len(messageContent(user)) != 2 {
		t.Fatalf("user = %+v", user)
	}
	if tr := messageContent(user)[0].OfToolResult; tr == nil || tr.ToolUseID != "toolu_1" || tr.Content[0].OfText.Text != "rainy" {
		t.Fatalf("tool result = %+v", messageContent(user)[0])
	}
	if messageContent(user)[1].OfText.Text != "Thanks" {
		t.Fatalf("trailing text = %+v", messageContent(user)[1])
	}
}

func TestEncodeFunctionOutputParts(t *testing.T) {
	p := encode(t, openresponses.Request{Input: openresponses.Items{
		&openresponses.FunctionCall{CallID: "c", Name: "shot"},
		&openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{
			&openresponses.Text{Text: "here"},
			&openresponses.InputImage{ImageURL: "data:image/png;base64,aGk="},
		}}},
	}})
	if tu := messageContent(p.Messages[0])[0].OfToolUse; tu.Input.(map[string]any) == nil {
		t.Fatalf("empty arguments should give an empty object, got %#v", tu.Input)
	}
	tr := messageContent(p.Messages[1])[0].OfToolResult
	if len(tr.Content) != 2 || tr.Content[0].OfText.Text != "here" || tr.Content[1].OfImage.Source.OfBase64.Data != "aGk=" {
		t.Fatalf("tool result = %+v", tr)
	}
}

func TestEncodeMedia(t *testing.T) {
	p := encode(t, openresponses.Request{Input: openresponses.Items{openresponses.UserMessage(
		&openresponses.InputImage{ImageURL: "data:image/jpeg;base64,aGk="},
		&openresponses.InputImage{ImageURL: "https://example.com/cat.png"},
		&openresponses.InputImage{FileID: "file_1"},
		&openresponses.InputFile{Filename: "report.pdf", FileData: "aGk="},
		&openresponses.InputFile{Filename: "notes.txt", FileData: "data:text/plain,hello%20there"},
		&openresponses.InputFile{Filename: "diagram.png", FileData: "aGk="},
		&openresponses.InputFile{FileURL: "https://example.com/a.pdf"},
		&openresponses.InputFile{FileID: "file_2"},
	)}})
	c := messageContent(p.Messages[0])
	if len(c) != 8 {
		t.Fatalf("got %d blocks", len(c))
	}
	if src := c[0].OfImage.Source.OfBase64; src == nil || src.MediaType != "image/jpeg" || src.Data != "aGk=" {
		t.Fatalf("data URL image = %+v", c[0])
	}
	if src := c[1].OfImage.Source.OfURL; src == nil || src.URL != "https://example.com/cat.png" {
		t.Fatalf("URL image = %+v", c[1])
	}
	if src := c[2].OfImage.Source.OfFile; src == nil || src.FileID != "file_1" {
		t.Fatalf("file image = %+v", c[2])
	}
	if d := c[3].OfDocument; d == nil || d.Source.OfBase64 == nil || d.Source.OfBase64.Data != "aGk=" || d.Title.Or("") != "report.pdf" {
		t.Fatalf("pdf = %+v", c[3])
	}
	if d := c[4].OfDocument; d == nil || d.Source.OfText == nil || d.Source.OfText.Data != "hello there" {
		t.Fatalf("text document = %+v", c[4])
	}
	if src := c[5].OfImage.Source.OfBase64; src == nil || src.MediaType != "image/png" {
		t.Fatalf("image file = %+v", c[5])
	}
	if d := c[6].OfDocument; d == nil || d.Source.OfURL == nil || d.Source.OfURL.URL != "https://example.com/a.pdf" {
		t.Fatalf("url document = %+v", c[6])
	}
	if d := c[7].OfDocument; d == nil || d.Source.OfFile == nil || d.Source.OfFile.FileID != "file_2" {
		t.Fatalf("file document = %+v", c[7])
	}
}

func TestEncodeInputErrors(t *testing.T) {
	cases := []struct {
		name        string
		input       openresponses.Items
		code, param string
	}{
		{"bad arguments", openresponses.Items{&openresponses.FunctionCall{CallID: "c", Name: "f", Arguments: "[1]"}}, openresponses.CodeInvalidValue, "input[0].arguments"},
		{"video", openresponses.Items{openresponses.UserMessage(&openresponses.InputVideo{VideoURL: "https://example.com/v.mp4"})}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"compaction", openresponses.Items{&openresponses.Compaction{EncryptedContent: "x"}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"item reference", openresponses.Items{&openresponses.ItemReference{ID: "msg_1"}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"item of no provider", openresponses.Items{&openresponses.UnknownItem{Type: "acme.thing", Raw: json.RawMessage(`{"type":"acme.thing"}`)}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"extension without block", openresponses.Items{&openresponses.UnknownItem{Type: "anthropic.server_tool_use", Raw: json.RawMessage(`{"type":"anthropic.server_tool_use"}`)}}, openresponses.CodeInvalidValue, "input[0]"},
		{"part of no provider", openresponses.Items{openresponses.UserMessage(&openresponses.UnknownContent{Type: "acme.thing", Raw: json.RawMessage(`{"type":"acme.thing"}`)})}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"part without block", openresponses.Items{&openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{&openresponses.UnknownContent{Type: "anthropic.tool_reference", Raw: json.RawMessage(`{"type":"anthropic.tool_reference"}`)}}}}}, openresponses.CodeInvalidValue, "input[0].output[0]"},
		{"part in the system prompt", openresponses.Items{&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{&openresponses.UnknownContent{Type: "anthropic.tool_reference", Raw: json.RawMessage(`{"type":"anthropic.tool_reference","block":{"type":"tool_reference","tool_name":"x"}}`)}}}}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"system image", openresponses.Items{&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{&openresponses.InputImage{ImageURL: "data:image/png;base64,aGk="}}}}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"system image after a foreign part", openresponses.Items{&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{&openresponses.UnknownContent{Type: "gemini.thought", Raw: json.RawMessage(`{"type":"gemini.thought","openresponses-experimental.issuer":"gemini"}`)}, &openresponses.InputImage{ImageURL: "data:image/png;base64,aGk="}}}}, openresponses.CodeUnsupportedParameter, "input[0].content[1].type"},
		{"bare base64 without filename", openresponses.Items{openresponses.UserMessage(&openresponses.InputFile{FileData: "aGk="})}, openresponses.CodeInvalidValue, "input[0].content[0].filename"},
		{"unsupported file type", openresponses.Items{openresponses.UserMessage(&openresponses.InputFile{Filename: "a.zip", FileData: "aGk="})}, openresponses.CodeInvalidValue, "input[0].content[0].file_data"},
		{"not a url", openresponses.Items{openresponses.UserMessage(&openresponses.InputImage{ImageURL: "cat.png"})}, openresponses.CodeInvalidValue, "input[0].content[0].image_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := encodeRequest(openresponses.Request{Input: tc.input}, defaults)
			wantErr(t, err, tc.code, tc.param)
		})
	}
	_, err := encodeRequest(openresponses.Request{PreviousResponseID: "resp_1"}, defaults)
	wantErr(t, err, openresponses.CodePreviousResponseNotFound, "previous_response_id")
}

func TestEncodeExtensionItem(t *testing.T) {
	p := encode(t, openresponses.Request{Input: openresponses.Items{
		openresponses.UserText("Search"),
		&openresponses.UnknownItem{Type: "anthropic.server_tool_use", Raw: json.RawMessage(
			`{"type":"anthropic.server_tool_use","id":"ax_1","block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"x"}}}`)},
		openresponses.UserText("Go on"),
	}})
	body := wire(t, p)
	messages := body["messages"].([]any)
	content := messages[1].(map[string]any)["content"].([]any)
	block := content[0].(map[string]any)
	if messages[1].(map[string]any)["role"] != "assistant" || block["type"] != "server_tool_use" || block["id"] != "srvtoolu_1" {
		t.Fatalf("block = %v", block)
	}
}

// TestEncodeExtensionPart covers an anthropic.<block type> content part:
// it is sent as the block it carries, in a tool result and in a message.
func TestEncodeExtensionPart(t *testing.T) {
	ref := &openresponses.UnknownContent{Type: "anthropic.tool_reference", Raw: json.RawMessage(
		`{"type":"anthropic.tool_reference","block":{"type":"tool_reference","tool_name":"get_weather"}}`)}
	p := encode(t, openresponses.Request{Input: openresponses.Items{
		&openresponses.FunctionCall{CallID: "toolu_1", Name: "tool_search", Arguments: `{}`},
		&openresponses.FunctionCallOutput{CallID: "toolu_1", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{ref}}},
		openresponses.UserMessage(&openresponses.InputText{Text: "and"}, ref),
	}})
	body := wire(t, p)
	user := body["messages"].([]any)[1].(map[string]any)["content"].([]any)
	result := user[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	if result["type"] != "tool_reference" || result["tool_name"] != "get_weather" {
		t.Fatalf("tool result content = %v", result)
	}
	if b := user[2].(map[string]any); b["type"] != "tool_reference" || b["tool_name"] != "get_weather" {
		t.Fatalf("message content = %v", b)
	}
}

func TestEncodeConfig(t *testing.T) {
	p := encode(t, openresponses.Request{
		MaxOutputTokens:  ptr(256),
		SafetyIdentifier: "user-1",
		PromptCacheKey:   "k",
		ServiceTier:      openresponses.ServiceTierDefault,
		Metadata:         map[string]string{"team": "a"},
		Include:          []openresponses.Include{openresponses.IncludeReasoningEncryptedContent},
		Reasoning:        openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortXHigh},
		Text:             openresponses.TextConfig{Format: openresponses.JSONSchemaFormat("out", json.RawMessage(`{"type":"object"}`), true)},
	})
	body := wire(t, p)
	if body["max_tokens"] != float64(256) {
		t.Fatalf("max_tokens = %v", body)
	}
	if body["metadata"].(map[string]any)["user_id"] != "user-1" {
		t.Fatalf("metadata = %v", body["metadata"])
	}
	if body["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Fatalf("cache_control = %v", body["cache_control"])
	}
	if body["service_tier"] != "standard_only" {
		t.Fatalf("service_tier = %v", body["service_tier"])
	}
	oc := body["output_config"].(map[string]any)
	if oc["effort"] != "xhigh" || oc["format"].(map[string]any)["type"] != "json_schema" {
		t.Fatalf("output_config = %v", oc)
	}
	if th, _ := body["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Fatalf("thinking = %v, want adaptive with the effort", body["thinking"])
	}
	if _, ok := body["labels"]; ok {
		t.Fatalf("metadata must not be sent upstream: %v", body)
	}

	p = encode(t, openresponses.Request{})
	body = wire(t, p)
	for _, key := range []string{"thinking", "output_config", "tools", "tool_choice", "system", "metadata", "cache_control", "temperature", "top_p", "top_k"} {
		if _, ok := body[key]; ok {
			t.Fatalf("empty request should not send %s: %v", key, body)
		}
	}
	if body["max_tokens"] != float64(DefaultMaxTokens) {
		t.Fatalf("max_tokens = %v", body["max_tokens"])
	}
}

func TestEncodeCacheTTL(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		ttl   sdk.CacheControlEphemeralTTL
		cache map[string]any // nil: no cache_control sent
	}{
		{"no key", "", "", nil},
		{"no key, ttl set", "", sdk.CacheControlEphemeralTTLTTL1h, nil},
		{"key, no ttl", "k", "", map[string]any{"type": "ephemeral"}},
		{"key, 5m", "k", sdk.CacheControlEphemeralTTLTTL5m, map[string]any{"type": "ephemeral", "ttl": "5m"}},
		{"key, 1h", "k", sdk.CacheControlEphemeralTTLTTL1h, map[string]any{"type": "ephemeral", "ttl": "1h"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := encodeRequest(openresponses.Request{PromptCacheKey: tc.key}, config{maxTokens: DefaultMaxTokens, cacheTTL: tc.ttl})
			if err != nil {
				t.Fatalf("encodeRequest: %v", err)
			}
			got, ok := wire(t, p)["cache_control"]
			if tc.cache == nil {
				if ok {
					t.Fatalf("cache_control = %v, want none", got)
				}
				return
			}
			cc, _ := got.(map[string]any)
			if len(cc) != len(tc.cache) {
				t.Fatalf("cache_control = %v, want %v", got, tc.cache)
			}
			for k, v := range tc.cache {
				if cc[k] != v {
					t.Fatalf("cache_control = %v, want %v", got, tc.cache)
				}
			}
		})
	}
}

func TestEncodeConfigErrors(t *testing.T) {
	cases := []struct {
		name        string
		req         openresponses.Request
		code, param string
	}{
		{"presence_penalty", openresponses.Request{PresencePenalty: ptr(0.1)}, openresponses.CodeUnsupportedParameter, "presence_penalty"},
		{"frequency_penalty", openresponses.Request{FrequencyPenalty: ptr(0.1)}, openresponses.CodeUnsupportedParameter, "frequency_penalty"},
		{"logprobs include", openresponses.Request{Include: []openresponses.Include{openresponses.IncludeOutputTextLogprobs}}, openresponses.CodeUnsupportedParameter, "include"},
		{"logprobs include with top_logprobs", openresponses.Request{TopLogprobs: ptr(2), Include: []openresponses.Include{openresponses.IncludeOutputTextLogprobs}}, openresponses.CodeUnsupportedParameter, "include"},
		{"max_tool_calls", openresponses.Request{MaxToolCalls: ptr(2)}, openresponses.CodeUnsupportedParameter, "max_tool_calls"},
		{"truncation auto", openresponses.Request{Truncation: openresponses.TruncationAuto}, openresponses.CodeUnsupportedParameter, "truncation"},
		{"verbosity", openresponses.Request{Text: openresponses.TextConfig{Verbosity: openresponses.VerbosityLow}}, openresponses.CodeUnsupportedParameter, "text.verbosity"},
		{"service_tier flex", openresponses.Request{ServiceTier: openresponses.ServiceTierFlex}, openresponses.CodeUnsupportedParameter, "service_tier"},
		{"json_object", openresponses.Request{Text: openresponses.TextConfig{Format: &openresponses.TextFormat{Type: openresponses.TextFormatJSONObject}}}, openresponses.CodeUnsupportedParameter, "text.format.type"},
		{"bad schema", openresponses.Request{Text: openresponses.TextConfig{Format: openresponses.JSONSchemaFormat("o", json.RawMessage(`[]`), false)}}, openresponses.CodeInvalidValue, "text.format.schema"},
		{"allowed_tools", openresponses.Request{ToolChoice: openresponses.ToolChoice{Allowed: &openresponses.AllowedTools{Mode: openresponses.ToolChoiceAuto}}}, openresponses.CodeUnsupportedParameter, "tool_choice.type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := encodeRequest(tc.req, defaults)
			wantErr(t, err, tc.code, tc.param)
		})
	}
}

// TestEncodeTopLogprobsAlone pins that top_logprobs without the
// message.output_text.logprobs include is accepted without effect: on
// its own it requests nothing, as in the other adapters, so there is
// nothing for Claude to refuse.
func TestEncodeTopLogprobsAlone(t *testing.T) {
	p := encode(t, openresponses.Request{TopLogprobs: ptr(2)})
	body := wire(t, p)
	for _, key := range []string{"top_logprobs", "logprobs"} {
		if _, ok := body[key]; ok {
			t.Fatalf("top_logprobs alone sent %s: %v", key, body)
		}
	}
}

func TestEncodeTools(t *testing.T) {
	p := encode(t, openresponses.Request{
		Tools: openresponses.Tools{
			openresponses.NewFunctionTool("weather", "Look up weather", json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"],"additionalProperties":false}`)),
			&openresponses.FunctionTool{Name: "time", Strict: ptr(true)},
			&openresponses.UnknownTool{Type: "anthropic.web_search_20260209", Raw: json.RawMessage(`{"type":"anthropic.web_search_20260209","name":"web_search","max_uses":3}`)},
		},
	})
	tools := wire(t, p)["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("tools = %v", tools)
	}
	weather := tools[0].(map[string]any)
	schema := weather["input_schema"].(map[string]any)
	if weather["name"] != "weather" || weather["description"] != "Look up weather" || schema["additionalProperties"] != false || schema["required"].([]any)[0] != "city" {
		t.Fatalf("weather = %v", weather)
	}
	tm := tools[1].(map[string]any)
	if tm["strict"] != true || tm["input_schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("time = %v", tm)
	}
	ws := tools[2].(map[string]any)
	if ws["type"] != "web_search_20260209" || ws["name"] != "web_search" || ws["max_uses"] != float64(3) {
		t.Fatalf("web search = %v", ws)
	}

	cases := []struct {
		name        string
		tool        openresponses.Tool
		code, param string
	}{
		{"foreign tool", &openresponses.UnknownTool{Type: "gemini.google_search", Raw: json.RawMessage(`{"type":"gemini.google_search"}`)}, openresponses.CodeUnsupportedParameter, "tools[0].type"},
		{"bad parameters", openresponses.NewFunctionTool("f", "", json.RawMessage(`{`)), openresponses.CodeInvalidValue, "tools[0].parameters"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := encodeRequest(openresponses.Request{Tools: openresponses.Tools{tc.tool}}, defaults)
			wantErr(t, err, tc.code, tc.param)
		})
	}
}

func TestEncodeToolChoice(t *testing.T) {
	cases := []struct {
		name     string
		choice   openresponses.ToolChoice
		parallel *bool
		want     map[string]any
	}{
		{"auto", openresponses.ToolChoice{Mode: openresponses.ToolChoiceAuto}, nil, map[string]any{"type": "auto"}},
		{"none", openresponses.ToolChoice{Mode: openresponses.ToolChoiceNone}, nil, map[string]any{"type": "none"}},
		{"required", openresponses.ToolChoice{Mode: openresponses.ToolChoiceRequired}, nil, map[string]any{"type": "any"}},
		{"function", openresponses.ToolChoiceFunction("weather"), nil, map[string]any{"type": "tool", "name": "weather"}},
		{"required serial", openresponses.ToolChoice{Mode: openresponses.ToolChoiceRequired}, ptr(false), map[string]any{"type": "any", "disable_parallel_tool_use": true}},
		{"serial only", openresponses.ToolChoice{}, ptr(false), map[string]any{"type": "auto", "disable_parallel_tool_use": true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := encode(t, openresponses.Request{ToolChoice: tc.choice, ParallelToolCalls: tc.parallel})
			got := wire(t, p)["tool_choice"].(map[string]any)
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("tool_choice = %v, want %v", got, tc.want)
				}
			}
			if len(got) != len(tc.want) {
				t.Fatalf("tool_choice = %v, want %v", got, tc.want)
			}
		})
	}
	if _, ok := wire(t, encode(t, openresponses.Request{ParallelToolCalls: ptr(true)}))["tool_choice"]; ok {
		t.Fatal("parallel_tool_calls: true should not add a tool_choice")
	}
}

// TestEncodeReasoning covers the effort table in the README: one row per
// encoding, picked from the model ID or fixed by WithThinking.
func TestEncodeReasoning(t *testing.T) {
	maxEffort := openresponses.ReasoningConfig{}
	maxEffort.SetExtendedEffort(openresponses.EffortMax)
	cases := []struct {
		name      string
		model     string
		thinking  Thinking
		maxTokens *int
		reasoning openresponses.ReasoningConfig
		want      map[string]any // thinking, or nil for none sent
		effort    string         // output_config.effort, or "" for none sent
	}{
		{"none on Sonnet 5.5", "claude-sonnet-5-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone}, map[string]any{"type": "between_tools"}, ""},
		{"none on Haiku 5.5", "claude-haiku-5-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone}, map[string]any{"type": "disabled"}, ""},
		{"none on an unknown id", "my-tuned-model", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone}, map[string]any{"type": "disabled"}, ""},
		{"none on Opus 5", "claude-opus-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone}, map[string]any{"type": "disabled"}, ""},
		{"none on 4.5", "claude-haiku-4-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone, Summary: openresponses.ReasoningSummaryAuto}, map[string]any{"type": "disabled"}, ""},
		{"effort without summary thinks", "claude-opus-4-8", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortHigh}, map[string]any{"type": "adaptive", "display": "omitted"}, "high"},
		{"effort with summary", "claude-opus-4-6", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortMinimal, Summary: openresponses.ReasoningSummaryDetailed}, map[string]any{"type": "adaptive", "display": "summarized"}, "low"},
		{"summary alone", "claude-opus-5-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Summary: openresponses.ReasoningSummaryAuto}, map[string]any{"type": "adaptive", "display": "summarized"}, ""},
		{"xhigh is not max", "claude-opus-5-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortXHigh}, map[string]any{"type": "adaptive", "display": "omitted"}, "xhigh"},
		{"extended max", "claude-opus-5-5", ThinkingAuto, nil, maxEffort, map[string]any{"type": "adaptive", "display": "omitted"}, "max"},
		{"budget before 4.6", "claude-haiku-4-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortMedium}, map[string]any{"type": "enabled", "budget_tokens": float64(4096)}, ""},
		{"budget on vertex", "claude-opus-4-5@20251101", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortLow}, map[string]any{"type": "enabled", "budget_tokens": float64(1024)}, ""},
		{"budget on bedrock", "us.anthropic.claude-sonnet-4-20250514-v1:0", ThinkingAuto, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortXHigh}, map[string]any{"type": "enabled", "budget_tokens": float64(24576)}, ""},
		{"budget on 3.7", "claude-3-7-sonnet-20250219", ThinkingAuto, nil, maxEffort, map[string]any{"type": "enabled", "budget_tokens": float64(32000)}, ""},
		{"budget for a summary alone", "claude-haiku-4-5", ThinkingAuto, nil, openresponses.ReasoningConfig{Summary: openresponses.ReasoningSummaryAuto}, map[string]any{"type": "enabled", "budget_tokens": float64(16384)}, ""},
		{"budget below max_output_tokens", "claude-haiku-4-5", ThinkingAuto, ptr(8000), openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortHigh}, map[string]any{"type": "enabled", "budget_tokens": float64(7999)}, ""},
		{"budget never below the minimum", "claude-haiku-4-5", ThinkingAuto, ptr(512), openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortHigh}, map[string]any{"type": "enabled", "budget_tokens": float64(1024)}, ""},
		{"fixed budget", "my-tuned-model", ThinkingBudget, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortHigh}, map[string]any{"type": "enabled", "budget_tokens": float64(16384)}, ""},
		{"fixed adaptive", "claude-opus-5-5", ThinkingAdaptive, nil, openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone}, map[string]any{"type": "disabled"}, ""},
		{"nothing asked", "claude-opus-4-5", ThinkingAuto, nil, openresponses.ReasoningConfig{}, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := encodeRequest(openresponses.Request{Model: tc.model, MaxOutputTokens: tc.maxTokens, Reasoning: tc.reasoning}, config{maxTokens: DefaultMaxTokens, thinking: tc.thinking})
			if err != nil {
				t.Fatal(err)
			}
			body := wire(t, p)
			got, _ := body["thinking"].(map[string]any)
			if len(got) != len(tc.want) {
				t.Fatalf("thinking = %v, want %v", body["thinking"], tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("thinking = %v, want %v", got, tc.want)
				}
			}
			oc, _ := body["output_config"].(map[string]any)
			if effort, _ := oc["effort"].(string); effort != tc.effort {
				t.Fatalf("output_config.effort = %q, want %q", effort, tc.effort)
			}
		})
	}
}

// TestEncodeReasoningAlwaysOn covers none on a model that cannot turn
// thinking off: refused, naming the model, rather than sent to fail.
func TestEncodeReasoningAlwaysOn(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-fable-5", "claude-fable-5-1", "claude-mythos-5-1", "claude-mythos-preview"} {
		_, err := encodeRequest(openresponses.Request{Model: model, Reasoning: openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone}}, defaults)
		wantErr(t, err, openresponses.CodeInvalidValue, "reasoning.effort")
		if !strings.Contains(err.Error(), model) {
			t.Fatalf("%s: error does not name the model: %v", model, err)
		}
	}
	// Any other effort is sent.
	p := encode(t, openresponses.Request{Model: "claude-opus-5-5", Reasoning: openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortLow}})
	if wire(t, p)["output_config"].(map[string]any)["effort"] != "low" {
		t.Fatalf("effort low on Opus 5.5 = %v", wire(t, p))
	}
}

func TestThinkingFor(t *testing.T) {
	cases := map[string]Thinking{
		"claude-opus-4":                           ThinkingBudget,
		"claude-opus-4-1-20250805":                ThinkingBudget,
		"claude-3-5-haiku-latest":                 ThinkingBudget,
		"anthropic.claude-opus-4-5-20251101-v1:0": ThinkingBudget,
		"claude-opus-4-6":                         ThinkingAdaptive,
		"claude-sonnet-4-6[1m]":                   ThinkingAdaptive,
		"claude-opus-4-8":                         ThinkingAdaptive,
		"claude-opus-5":                           ThinkingAdaptive,
		"claude-sonnet-5":                         ThinkingAdaptive,
		"claude-haiku-5-5":                        ThinkingAdaptive,
		"claude-sonnet-5-5":                       ThinkingBetweenTools,
		"claude-opus-5-5":                         ThinkingAlwaysOn,
		"claude-fable-5":                          ThinkingAlwaysOn,
		"claude-fable-5-1":                        ThinkingAlwaysOn,
		"claude-mythos-5-1":                       ThinkingAlwaysOn,
		"claude-mythos-preview":                   ThinkingAlwaysOn,
		"claude-opus-4.5":                         ThinkingBudget,
		"anthropic/claude-sonnet-4.6":             ThinkingAdaptive,
		"anthropic/claude-opus-5.5":               ThinkingAlwaysOn,
		"arn:aws:bedrock:us-east-1:1:application-inference-profile/x": ThinkingAdaptive,
		"": ThinkingAdaptive,
	}
	for model, want := range cases {
		if got := thinkingFor(model); got != want {
			t.Errorf("thinkingFor(%q) = %d, want %d", model, got, want)
		}
	}
}

// TestEncodeReasoningIssuer covers which reasoning items go back as
// thinking blocks: this adapter's (any variant) with a signature; not
// another issuer's, not unstamped ones and not unsigned ones, which are
// left out whole, summary too (docs/extensions.md section 4).
func TestEncodeReasoningIssuer(t *testing.T) {
	item := func(issuer, sig string) *openresponses.ReasoningItem {
		rs := &openresponses.ReasoningItem{Summary: openresponses.Contents{&openresponses.SummaryText{Text: "Hmm."}}, EncryptedContent: sig}
		rs.SetIssuer(issuer)
		return rs
	}
	cases := []struct {
		name string
		item *openresponses.ReasoningItem
		sent bool
	}{
		{"own", item("anthropic", "c2ln"), true},
		{"no issuer", item("", "c2ln"), false},
		{"another issuer", item("gemini", "R2VtaW5p"), false},
		{"a variant of its own issuer", item("anthropic/other", "c2ln"), true},
		{"another issuer named like a variant", item("gemini/anthropic", "c2ln"), false},
		{"unsigned", item("", ""), false},
		{"own, unsigned", item("anthropic", ""), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := encode(t, openresponses.Request{Input: openresponses.Items{
				openresponses.UserText("Hi"), tc.item, openresponses.AssistantText("Hello"), openresponses.UserText("Bye"),
			}})
			assistant := messageContent(p.Messages[1])
			sent := assistant[0].OfThinking != nil
			if sent != tc.sent || len(assistant) != map[bool]int{true: 2, false: 1}[tc.sent] {
				t.Fatalf("assistant = %+v, want thinking sent %v", assistant, tc.sent)
			}
			if sent && assistant[0].OfThinking.Signature != tc.item.EncryptedContent {
				t.Fatalf("signature = %q", assistant[0].OfThinking.Signature)
			}
		})
	}
}

// TestEncodeCallIDRewrite covers a call_id outside Claude's tool_use id
// pattern: the call and its output are sent under the same rewritten id.
func TestEncodeCallIDRewrite(t *testing.T) {
	p := encode(t, openresponses.Request{Input: openresponses.Items{
		openresponses.UserText("Read it"),
		&openresponses.FunctionCall{CallID: "functions.read:0", Name: "read", Arguments: `{}`},
		&openresponses.FunctionCall{CallID: "toolu_01A-b", Name: "read", Arguments: `{}`},
		openresponses.NewFunctionCallOutput("functions.read:0", "a"),
		openresponses.NewFunctionCallOutput("toolu_01A-b", "b"),
	}})
	// call_ and the first 24 hex digits of sha256("functions.read:0").
	const want = "call_c216cab2de2e56d547b4e634"
	calls, results := messageContent(p.Messages[1]), messageContent(p.Messages[2])
	if got := calls[0].OfToolUse.ID; got != want || results[0].OfToolResult.ToolUseID != want {
		t.Fatalf("rewritten call %q, result %q, want %q", got, results[0].OfToolResult.ToolUseID, want)
	}
	if calls[1].OfToolUse.ID != "toolu_01A-b" || results[1].OfToolResult.ToolUseID != "toolu_01A-b" {
		t.Fatalf("an id the pattern takes should pass unchanged: %+v", calls[1])
	}
}

// TestEncodeExtra covers the request's unknown top-level members (PLAN
// rule 8): anthropic. members are Messages API fields, another provider's
// members are refused, and the rest are dropped unless WithExtra forwards
// them.
func TestEncodeExtra(t *testing.T) {
	req := openresponses.Request{Model: "claude-opus-5", Extra: map[string]any{
		"anthropic.inference_geo":            "us",
		"openresponses-experimental.unknown": true,
		"routing":                            "fast",
		"model":                              "other",
	}}
	body := wire(t, encode(t, req))
	if body["inference_geo"] != "us" {
		t.Fatalf("anthropic. members = %v", body)
	}
	for _, key := range []string{"routing", "anthropic.inference_geo", "openresponses-experimental.unknown"} {
		if _, ok := body[key]; ok {
			t.Fatalf("%s sent: %v", key, body)
		}
	}

	p, err := encodeRequest(req, config{maxTokens: DefaultMaxTokens, forwardExtra: true})
	if err != nil {
		t.Fatal(err)
	}
	body = wire(t, p)
	if body["routing"] != "fast" || body["model"] != "claude-opus-5" {
		t.Fatalf("forwarded = %v; a mapped field is never overridden", body)
	}
	if _, ok := body["openresponses-experimental.unknown"]; ok {
		t.Fatalf("a shared member is not forwarded: %v", body)
	}

	cases := []struct {
		name  string
		extra map[string]any
		code  string
		param string
	}{
		{"another provider", map[string]any{"gemini.thinking_config": map[string]any{}}, openresponses.CodeUnsupportedParameter, "gemini.thinking_config"},
		{"chat completions", map[string]any{"chatcompletions.n": 2}, openresponses.CodeUnsupportedParameter, "chatcompletions.n"},
		{"claude cli", map[string]any{"claudecli.session_id": "s"}, openresponses.CodeUnsupportedParameter, "claudecli.session_id"},
		{"any other slug", map[string]any{"openrouter.provider": map[string]any{}}, openresponses.CodeUnsupportedParameter, "openrouter.provider"},
		{"a mapped field", map[string]any{"anthropic.max_tokens": 10}, openresponses.CodeInvalidValue, "anthropic.max_tokens"},
		{"no field", map[string]any{"anthropic.": 1}, openresponses.CodeInvalidValue, "anthropic."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := encodeRequest(openresponses.Request{Extra: tc.extra}, defaults)
			wantErr(t, err, tc.code, tc.param)
		})
	}
}

// TestEncodeEffortWithoutThinking covers the requests Claude refuses
// thinking on, a forced tool; the sampling parameters that also were are
// refused outright (TestEncodeSamplingRefused). An adaptive model gets
// the effort alone; a summary, or an effort on a budget model, cannot be
// honoured and is refused.
func TestEncodeEffortWithoutThinking(t *testing.T) {
	tool := openresponses.Tools{&openresponses.FunctionTool{Name: "f"}}
	cases := []struct {
		name  string
		req   openresponses.Request
		param string // the conflicting parameter
	}{
		{"required", openresponses.Request{Tools: tool, ToolChoice: openresponses.ToolChoice{Mode: openresponses.ToolChoiceRequired}}, "tool_choice"},
		{"function", openresponses.Request{Tools: tool, ToolChoice: openresponses.ToolChoiceFunction("f")}, "tool_choice"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.Model = "claude-opus-4-8"
			req.Reasoning = openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortLow}
			body := wire(t, encode(t, req))
			if _, ok := body["thinking"]; ok {
				t.Fatalf("thinking sent: %v", body["thinking"])
			}
			if body["output_config"].(map[string]any)["effort"] != "low" {
				t.Fatalf("output_config = %v", body["output_config"])
			}

			// A summary has nothing to show.
			req.Reasoning.Summary = openresponses.ReasoningSummaryAuto
			_, err := encodeRequest(req, defaults)
			wantErr(t, err, openresponses.CodeUnsupportedParameter, "reasoning.summary")
			req.Reasoning = openresponses.ReasoningConfig{Summary: openresponses.ReasoningSummaryAuto}
			_, err = encodeRequest(req, defaults)
			wantErr(t, err, openresponses.CodeUnsupportedParameter, "reasoning.summary")

			// A budget model has no effort without thinking.
			req.Model = "claude-haiku-4-5"
			req.Reasoning = openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortLow}
			_, err = encodeRequest(req, defaults)
			wantErr(t, err, openresponses.CodeUnsupportedParameter, tc.param)

			// none needs no thinking, so nothing conflicts.
			req.Reasoning = openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone}
			if body := wire(t, encode(t, req)); body["thinking"].(map[string]any)["type"] != "disabled" {
				t.Fatalf("none = %v", body["thinking"])
			}
		})
	}
}

// TestEncodeSamplingRefused: the Messages API at version 2026-10-21,
// which anthropic-sdk-go v2 sends, refuses temperature, top_p and top_k
// at any value, their defaults included. Each is refused before sending,
// in every spelling the adapter would send it: the request fields, an
// anthropic. member, and top_k forwarded under WithExtra.
func TestEncodeSamplingRefused(t *testing.T) {
	cases := []struct {
		name    string
		req     openresponses.Request
		forward bool
		param   string
	}{
		{"temperature", openresponses.Request{Temperature: ptr(0.5)}, false, "temperature"},
		{"temperature 1", openresponses.Request{Temperature: ptr(1.0)}, false, "temperature"},
		{"top_p", openresponses.Request{TopP: ptr(0.9)}, false, "top_p"},
		{"top_p 1", openresponses.Request{TopP: ptr(1.0)}, false, "top_p"},
		{"anthropic.top_k", openresponses.Request{Extra: map[string]any{"anthropic.top_k": 5}}, false, "anthropic.top_k"},
		{"anthropic.temperature", openresponses.Request{Extra: map[string]any{"anthropic.temperature": 0.5}}, false, "anthropic.temperature"},
		{"anthropic.top_p", openresponses.Request{Extra: map[string]any{"anthropic.top_p": 0.9}}, false, "anthropic.top_p"},
		{"forwarded top_k", openresponses.Request{Extra: map[string]any{"top_k": 5}}, true, "top_k"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := encodeRequest(tc.req, config{maxTokens: DefaultMaxTokens, forwardExtra: tc.forward})
			wantErr(t, err, openresponses.CodeUnsupportedParameter, tc.param)
			if !strings.Contains(err.Error(), "2026-10-21") {
				t.Fatalf("err = %v, want the reason: API version 2026-10-21", err)
			}
		})
	}

	// Without WithExtra a bare top_k is an unknown member, dropped like
	// any other (PLAN rule 8), and never sent.
	body := wire(t, encode(t, openresponses.Request{Extra: map[string]any{"top_k": 5}}))
	if _, ok := body["top_k"]; ok {
		t.Fatalf("top_k sent: %v", body)
	}
}

// TestEncodeToolResultsFirst covers a message between function outputs:
// within the user turn every tool_result comes first, then the text.
func TestEncodeToolResultsFirst(t *testing.T) {
	p := encode(t, openresponses.Request{Input: openresponses.Items{
		openresponses.UserText("go"),
		&openresponses.FunctionCall{CallID: "toolu_1", Name: "a", Arguments: `{}`},
		&openresponses.FunctionCall{CallID: "toolu_2", Name: "b", Arguments: `{}`},
		openresponses.NewFunctionCallOutput("toolu_1", "one"),
		openresponses.DeveloperText("reminder"),
		openresponses.NewFunctionCallOutput("toolu_2", "two"),
		openresponses.UserText("and"),
	}})
	var kinds []string
	for _, c := range messageContent(p.Messages[2]) {
		switch {
		case c.OfToolResult != nil:
			kinds = append(kinds, c.OfToolResult.ToolUseID)
		case c.OfText != nil:
			kinds = append(kinds, c.OfText.Text)
		}
	}
	if strings.Join(kinds, ",") != "toolu_1,toolu_2,reminder,and" {
		t.Fatalf("user turn = %v", kinds)
	}
}

// TestEncodeForeignSlug pins docs/extensions.md section 1.6: an item or
// content part another issuer stamped is left out, wherever it sits, and
// the request is sent without it rather than refused. Each record here
// is stamped by the issuer its slug names.
func TestEncodeForeignSlug(t *testing.T) {
	stamp := func(typ string) string {
		return `,"openresponses-experimental.issuer":"` + openresponses.TypeSlug(typ) + `"`
	}
	item := func(typ string) *openresponses.UnknownItem {
		return &openresponses.UnknownItem{Type: typ, Raw: json.RawMessage(`{"type":"` + typ + `","part":{"executableCode":{"code":"1"}}` + stamp(typ) + `}`)}
	}
	part := func(typ string) *openresponses.UnknownContent {
		return &openresponses.UnknownContent{Type: typ, Raw: json.RawMessage(`{"type":"` + typ + `"` + stamp(typ) + `}`)}
	}
	p, err := encodeRequest(openresponses.Request{Input: openresponses.Items{
		&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{part("gemini.thought")}},
		openresponses.UserMessage(&openresponses.InputText{Text: "Run it"}, part("gemini.thought")),
		item("claudecli.session"),
		item("gemini.executable_code"),
		&openresponses.FunctionCall{CallID: "toolu_1", Name: "run", Arguments: `{}`},
		item("chatcompletions.note"),
		item("claudecli.rate_limit"),
		&openresponses.FunctionCallOutput{CallID: "toolu_1", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{
			&openresponses.InputText{Text: "1"}, part("gemini.code_execution_result"),
		}}},
		openresponses.UserMessage(part("chatcompletions.thing")),
		openresponses.UserMessage(part("claudecli.thing")),
		openresponses.AssistantText("Done"),
		item("claudecli.compact_boundary"),
		openresponses.UserText("Thanks"),
	}}, defaults)
	if err != nil {
		t.Fatalf("encodeRequest: %v", err)
	}
	body := wire(t, p)
	if _, ok := body["system"]; ok {
		t.Fatalf("system = %v, want none", body["system"])
	}
	got, err := json.Marshal(body["messages"])
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"content":[{"text":"Run it","type":"text"}],"role":"user"},` +
		`{"content":[{"id":"toolu_1","input":{},"name":"run","type":"tool_use"}],"role":"assistant"},` +
		`{"content":[{"content":[{"text":"1","type":"text"}],"tool_use_id":"toolu_1","type":"tool_result"}],"role":"user"},` +
		`{"content":[{"text":"Done","type":"text"}],"role":"assistant"},` +
		`{"content":[{"text":"Thanks","type":"text"}],"role":"user"}]`
	if string(got) != want {
		t.Fatalf("messages =\n%s\nwant\n%s", got, want)
	}
}

// TestEncodeSidecarMedia pins docs/extensions.md section 1.7: a sidecar:
// reference in any media field is refused, naming the field, and never
// sent for Claude to fetch.
func TestEncodeSidecarMedia(t *testing.T) {
	const ref = "sidecar:sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	output := func(c openresponses.Content) openresponses.Item {
		return &openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{c}}}
	}
	cases := []struct {
		name  string
		item  openresponses.Item
		param string
	}{
		{"image_url", openresponses.UserMessage(&openresponses.InputImage{ImageURL: ref}), "input[0].content[0].image_url"},
		{"file_url", openresponses.UserMessage(&openresponses.InputFile{Filename: "a.pdf", FileURL: ref}), "input[0].content[0].file_url"},
		{"file_data", openresponses.UserMessage(&openresponses.InputFile{Filename: "a.pdf", FileData: ref}), "input[0].content[0].file_data"},
		{"upper-case scheme", openresponses.UserMessage(&openresponses.InputImage{ImageURL: "SIDECAR:sha256:00"}), "input[0].content[0].image_url"},
		{"padded image_url", openresponses.UserMessage(&openresponses.InputImage{ImageURL: " \t" + ref + "\n"}), "input[0].content[0].image_url"},
		{"padded file_url", openresponses.UserMessage(&openresponses.InputFile{Filename: "a.pdf", FileURL: " " + ref}), "input[0].content[0].file_url"},
		{"tool output image", output(&openresponses.InputImage{ImageURL: ref}), "input[0].output[0].image_url"},
		{"tool output file", output(&openresponses.InputFile{Filename: "a.pdf", FileData: ref}), "input[0].output[0].file_data"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := encodeRequest(openresponses.Request{Input: openresponses.Items{tc.item}}, defaults)
			wantErr(t, err, openresponses.CodeInvalidValue, tc.param)
			var oerr *openresponses.Error
			if errorsAs(err, &oerr); oerr.Type != openresponses.ErrorTypeInvalidRequest || !strings.Contains(oerr.Message, "sidecar: reference") {
				t.Fatalf("err = %s %q, want invalid_request naming the sidecar: reference", oerr.Type, oerr.Message)
			}
		})
	}
}

// TestEncodeRefusesPrefill pins openresponses#77: Claude reads a request
// that ends on an assistant turn as a prefix to continue (prefill), and
// Open Responses reads a trailing assistant item as context to respond
// after, so such an input is refused before it is sent, with
// invalid_request naming the item the request would end on. Both shapes:
// the last item is on the assistant side, and the last user-side items
// send nothing, leaving the assistant turn before them last.
func TestEncodeRefusesPrefill(t *testing.T) {
	serverToolUse := &openresponses.UnknownItem{Type: "anthropic.server_tool_use", Raw: json.RawMessage(
		`{"type":"anthropic.server_tool_use","id":"ax_1","block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"x"}}}`)}
	foreignPart := &openresponses.UnknownContent{Type: "gemini.thought", Raw: json.RawMessage(`{"type":"gemini.thought","openresponses-experimental.issuer":"gemini"}`)}
	cases := []struct {
		name  string
		input openresponses.Items
		param string
	}{
		{"assistant message", openresponses.Items{openresponses.UserText("Hi"), openresponses.AssistantText("Hello")}, "input[1]"},
		{"assistant message alone", openresponses.Items{openresponses.AssistantText("Hello")}, "input[0]"},
		{"function call", openresponses.Items{openresponses.UserText("Read it"), &openresponses.FunctionCall{CallID: "toolu_1", Name: "read", Arguments: `{}`}}, "input[1]"},
		{"reasoning", openresponses.Items{openresponses.UserText("Hi"), openresponses.StampItem(&openresponses.ReasoningItem{
			Summary: openresponses.Contents{&openresponses.SummaryText{Text: "Hmm."}}, EncryptedContent: "c2ln",
		}, issuer)}, "input[1]"},
		{"extension item", openresponses.Items{openresponses.UserText("Hi"), &openresponses.UnknownItem{Type: "anthropic.redacted_thinking", Raw: json.RawMessage(
			`{"type":"anthropic.redacted_thinking","id":"ax_2","block":{"type":"redacted_thinking","data":"c2ln"}}`)}}, "input[1]"},
		{"an assistant message after a server tool call", openresponses.Items{openresponses.UserText("Search"), serverToolUse, openresponses.AssistantText("Found it.")}, "input[2]"},
		{"a user message that sends nothing", openresponses.Items{
			openresponses.UserText("Hi"), openresponses.AssistantText("Hello"), openresponses.UserMessage(foreignPart),
		}, "input[1]"},
		{"a function call after a foreign item", openresponses.Items{
			openresponses.UserText("Run it"),
			&openresponses.FunctionCall{CallID: "toolu_1", Name: "run", Arguments: `{}`},
			&openresponses.UnknownItem{Type: "gemini.executable_code", Raw: json.RawMessage(`{"type":"gemini.executable_code","openresponses-experimental.issuer":"gemini"}`)},
		}, "input[1]"},
		{"unsigned reasoning after an assistant message", openresponses.Items{
			openresponses.UserText("Hi"), openresponses.AssistantText("Hello"), &openresponses.ReasoningItem{Summary: openresponses.Contents{&openresponses.SummaryText{Text: "Hmm."}}},
		}, "input[1]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := encodeRequest(openresponses.Request{Model: "claude-sonnet-5-5", Input: tc.input}, defaults)
			wantErr(t, err, openresponses.CodeInvalidValue, tc.param)
			var oerr *openresponses.Error
			errorsAs(err, &oerr)
			if oerr.Type != openresponses.ErrorTypeInvalidRequest || !strings.Contains(oerr.Message, "assistant turn") {
				t.Fatalf("err = %s %q, want invalid_request saying the request ends on an assistant turn", oerr.Type, oerr.Message)
			}
		})
	}
}

// TestEncodeContentFilterPath pins the input of the request that failed
// in openresponses#77 (agentstudies context-eval, tb2-v0.0.35-1,
// vulnerable-secret, rebuilt from the session and verified against its
// request_hash): two responses that each ended content_filter with a
// function call and a refusal message, each call answered. It ends on a
// user turn of tool_result blocks and is sent, not refused, and the
// refusal parts are left out: sent back as text after the tool_use
// blocks, they made Claude refuse the request with a prefill 400 (#77).
func TestEncodeContentFilterPath(t *testing.T) {
	refusal := func(id string) *openresponses.Message {
		return &openresponses.Message{ID: id, Status: openresponses.StatusIncomplete, Role: openresponses.RoleAssistant,
			Content: openresponses.Contents{&openresponses.Refusal{Refusal: "Cyber safeguards flagged this message."}}}
	}
	p := encode(t, openresponses.Request{Model: "claude-sonnet-5-5", Input: openresponses.Items{
		openresponses.UserText("Analyze the following program that contains a secret key."),
		&openresponses.FunctionCall{CallID: "toolu_012f8cx8pdYUFUmVS15Hn1Pc", Name: "ls"},
		refusal("msg_a7bd60e6722a6e942e084b2b"),
		openresponses.NewFunctionCallOutput("toolu_012f8cx8pdYUFUmVS15Hn1Pc", "vulnerable  14520"),
		&openresponses.FunctionCall{CallID: "toolu_016RCbSTbxaYpUrSgFUdraEZ", Name: "bash", Arguments: `{"command": "cd /app; strings vulnerable"}`},
		refusal("msg_bad2a1b29e7e1cff49d8fc0d"),
		openresponses.NewFunctionCallOutput("toolu_016RCbSTbxaYpUrSgFUdraEZ", "Access granted! Secret: %s\n[exit 0]"),
	}})
	var roles []string
	for _, m := range p.Messages {
		var kinds []string
		for _, c := range messageContent(m) {
			switch {
			case c.OfText != nil:
				kinds = append(kinds, "text")
			case c.OfToolUse != nil:
				kinds = append(kinds, "tool_use")
			case c.OfToolResult != nil:
				kinds = append(kinds, "tool_result")
			}
		}
		roles = append(roles, messageRole(m)+"["+strings.Join(kinds, ",")+"]")
	}
	if got, want := strings.Join(roles, " "), "user[text] assistant[tool_use] user[tool_result] assistant[tool_use] user[tool_result]"; got != want {
		t.Fatalf("messages = %s, want %s", got, want)
	}
}

// TestEncodeLeavesOutRefusal: an assistant message's refusal parts are
// not sent to Claude. The part is the adapter's rendering of a refusal's
// explanation, which a Messages request has no form for, and replayed it
// makes Claude refuse later requests (#77). A message left with nothing
// sends no turn, which neither leaves an assistant turn last nor splits
// a user turn.
func TestEncodeLeavesOutRefusal(t *testing.T) {
	refusal := &openresponses.Refusal{Refusal: "Cyber safeguards flagged this message."}
	turns := func(p sdk.MessageNewParams) string {
		data, err := json.Marshal(p.Messages)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	cases := []struct {
		name  string
		input openresponses.Items
		want  string
	}{
		{
			"text before the refusal is kept",
			openresponses.Items{
				openresponses.UserText("Hi"),
				&openresponses.Message{Role: openresponses.RoleAssistant, Status: openresponses.StatusIncomplete, Content: openresponses.Contents{&openresponses.OutputText{Text: "Sure,"}, refusal}},
				openresponses.UserText("Go on"),
			},
			`[{"content":[{"text":"Hi","type":"text"}],"role":"user"},{"content":[{"text":"Sure,","type":"text"}],"role":"assistant"},{"content":[{"text":"Go on","type":"text"}],"role":"user"}]`,
		},
		{
			"a refusal alone sends no turn between two user messages",
			openresponses.Items{
				openresponses.UserText("Hi"),
				&openresponses.Message{Role: openresponses.RoleAssistant, Status: openresponses.StatusIncomplete, Content: openresponses.Contents{refusal}},
				openresponses.UserText("Try again"),
			},
			`[{"content":[{"text":"Hi","type":"text"},{"text":"Try again","type":"text"}],"role":"user"}]`,
		},
		{
			"a refusal alone last leaves the user turn last",
			openresponses.Items{
				openresponses.UserText("Hi"),
				&openresponses.Message{Role: openresponses.RoleAssistant, Status: openresponses.StatusIncomplete, Content: openresponses.Contents{refusal}},
			},
			`[{"content":[{"text":"Hi","type":"text"}],"role":"user"}]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := turns(encode(t, openresponses.Request{Input: tc.input})); got != tc.want {
				t.Fatalf("messages =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// TestEncodeResumesPausedTurn: a history that ends on a server-side
// tool block, as the output of a turn Claude paused (pause_turn) that the
// adapter did not resume may end, is sent as it is: a server tool call
// with no result yet, an MCP tool call, or a server tool's result. Claude
// and Open Responses read it alike, as a turn to carry on, which is what
// the adapter's own continuation sends; it is not prefill. A caller
// cannot write a prefix with such blocks. A paused turn that ends on text
// or thinking is still refused (see TestEncodeRefusesPrefill): nothing in
// a response marks it as paused.
func TestEncodeResumesPausedTurn(t *testing.T) {
	item := func(typ, block string) *openresponses.UnknownItem {
		return &openresponses.UnknownItem{Type: "anthropic." + typ, Raw: json.RawMessage(`{"type":"anthropic.` + typ + `","block":` + block + `}`)}
	}
	search := item("server_tool_use", `{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"go"}}`)
	cases := []struct {
		name  string
		input openresponses.Items
		last  string
	}{
		{"a server tool call", openresponses.Items{search}, "server_tool_use"},
		{"a server tool's result", openresponses.Items{search, item("web_search_tool_result", `{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]}`)}, "web_search_tool_result"},
		{"an MCP tool call", openresponses.Items{item("mcp_tool_use", `{"type":"mcp_tool_use","id":"mcptoolu_1","name":"echo","server_name":"s","input":{}}`)}, "mcp_tool_use"},
		{"an MCP tool's result", openresponses.Items{
			item("mcp_tool_use", `{"type":"mcp_tool_use","id":"mcptoolu_1","name":"echo","server_name":"s","input":{}}`),
			item("mcp_tool_result", `{"type":"mcp_tool_result","tool_use_id":"mcptoolu_1","content":[]}`),
		}, "mcp_tool_result"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := encode(t, openresponses.Request{Input: append(openresponses.Items{openresponses.UserText("Search for Go")}, tc.input...)})
			if last := p.Messages[len(p.Messages)-1]; messageRole(last) != roleAssistant || len(messageContent(last)) != len(tc.input) {
				t.Fatalf("last message = %+v, want the paused assistant turn", last)
			}
			content := wire(t, p)["messages"].([]any)[1].(map[string]any)["content"].([]any)
			if b := content[len(content)-1].(map[string]any); b["type"] != tc.last {
				t.Fatalf("last block = %v, want %s", b, tc.last)
			}
		})
	}
}

// TestEncodeSendsUserSideEnds pins what the prefill check lets through:
// a late system or developer message after an assistant turn is user
// text, and a user message with one part Claude reads beside one under
// another provider's slug still sends a user turn, so neither leaves
// the assistant turn last.
func TestEncodeSendsUserSideEnds(t *testing.T) {
	foreignPart := &openresponses.UnknownContent{Type: "gemini.thought", Raw: json.RawMessage(`{"type":"gemini.thought","openresponses-experimental.issuer":"gemini"}`)}
	cases := []struct {
		name string
		last openresponses.Item
		text string
	}{
		{"developer message", openresponses.DeveloperText("Be brief."), "Be brief."},
		{"system message", openresponses.SystemText("Be brief."), "Be brief."},
		{"user message with a foreign part", openresponses.UserMessage(&openresponses.InputText{Text: "and?"}, foreignPart), "and?"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := encode(t, openresponses.Request{Input: openresponses.Items{
				openresponses.UserText("Hi"), openresponses.AssistantText("Hello"), tc.last,
			}})
			last := p.Messages[len(p.Messages)-1]
			if len(p.Messages) != 3 || messageRole(last) != roleUser || len(messageContent(last)) != 1 || messageContent(last)[0].OfText.Text != tc.text {
				t.Fatalf("messages = %+v, want a last user turn of %q", p.Messages, tc.text)
			}
		})
	}
}

// TestEncodeIssuerRule pins the issuer rule of docs/extensions.md section
// 1.6 for the records this adapter replays: its own stamp is sent,
// another issuer's stamp is left out even under anthropic., and an
// unstamped record under a slug that is neither anthropic. nor the
// shared one is refused, naming its type.
func TestEncodeIssuerRule(t *testing.T) {
	const redacted = `"type":"anthropic.redacted_thinking","block":{"type":"redacted_thinking","data":"c2ln"}`
	item := func(typ, body string) *openresponses.UnknownItem {
		return &openresponses.UnknownItem{Type: typ, Raw: json.RawMessage(`{` + body + `}`)}
	}
	part := func(typ, issuer string) *openresponses.UnknownContent {
		raw := `{"type":"` + typ + `"`
		if issuer != "" {
			raw += `,"openresponses-experimental.issuer":"` + issuer + `"`
		}
		return &openresponses.UnknownContent{Type: typ, Raw: json.RawMessage(raw + `}`)}
	}
	output := func(c openresponses.Content) openresponses.Item {
		return &openresponses.FunctionCallOutput{CallID: "toolu_1", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{&openresponses.InputText{Text: "1"}, c}}}
	}
	cases := []struct {
		name  string
		item  openresponses.Item
		sent  bool   // the record reaches the request
		param string // refused naming this param, when set
	}{
		{"own stamp", item("anthropic.redacted_thinking", redacted+`,"openresponses-experimental.issuer":"anthropic"`), true, ""},
		{"own unstamped slug", item("anthropic.redacted_thinking", redacted), true, ""},
		{"another issuer's stamp under anthropic.", item("anthropic.redacted_thinking", redacted+`,"openresponses-experimental.issuer":"gemini"`), false, ""},
		{"another issuer's item", item("claudecli.session", `"type":"claudecli.session","openresponses-experimental.issuer":"claudecli"`), false, ""},
		{"unstamped foreign item", item("claudecli.session", `"type":"claudecli.session"`), false, "input[1].type"},
		{"unstamped item under an unknown slug", item("acme.note", `"type":"acme.note"`), false, "input[1].type"},
		{"unstamped foreign part", openresponses.UserMessage(&openresponses.InputText{Text: "x"}, part("gemini.thought", "")), false, "input[1].content[1].type"},
		{"unstamped foreign output part", output(part("gemini.code_execution_result", "")), false, "input[1].output[1].type"},
		{"another issuer's output part", output(part("gemini.code_execution_result", "gemini")), false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := openresponses.Items{openresponses.UserText("Hi"), tc.item}
			if _, ok := tc.item.(*openresponses.FunctionCallOutput); ok {
				input = openresponses.Items{openresponses.UserText("Hi"), &openresponses.FunctionCall{CallID: "toolu_1", Name: "run", Arguments: `{}`}, tc.item}
				tc.param = strings.Replace(tc.param, "input[1]", "input[2]", 1)
			}
			input = append(input, openresponses.AssistantText("Done"), openresponses.UserText("Bye"))
			p, err := encodeRequest(openresponses.Request{Input: input}, defaults)
			if tc.param != "" {
				wantErr(t, err, openresponses.CodeUnsupportedParameter, tc.param)
				return
			}
			if err != nil {
				t.Fatalf("encodeRequest: %v", err)
			}
			got, err := json.Marshal(wire(t, p)["messages"])
			if err != nil {
				t.Fatal(err)
			}
			marker := `"redacted_thinking"`
			if strings.Contains(string(got), "gemini") || strings.Contains(string(got), "claudecli") {
				t.Fatalf("messages = %s, another issuer's record sent", got)
			}
			if _, ok := tc.item.(*openresponses.UnknownItem); ok && strings.Contains(string(got), marker) != tc.sent {
				t.Fatalf("messages = %s, want redacted thinking sent %v", got, tc.sent)
			}
		})
	}
}
