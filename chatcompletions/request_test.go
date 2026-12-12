package chatcompletions

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/openresponses"
)

func ptr[T any](v T) *T { return &v }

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

// wire encodes req the way the adapter would and decodes the body.
func wire(t *testing.T, a *Adapter, req openresponses.Request) map[string]any {
	t.Helper()
	b, err := a.encodeRequest(req)
	if err != nil {
		t.Fatalf("encodeRequest: %v", err)
	}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func testAdapter(opts ...Option) *Adapter {
	return New(openresponses.NewClient("http://example.invalid/v1"), opts...)
}

func messages(body map[string]any) []map[string]any {
	var out []map[string]any
	for _, m := range body["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

func TestEncodeMessages(t *testing.T) {
	body := wire(t, testAdapter(WithReasoningReplay("reasoning_content")), openresponses.Request{
		Model:        "deepseek-reasoner",
		Instructions: "Be brief.",
		Input: openresponses.Items{
			openresponses.SystemText("You are a pirate."),
			openresponses.DeveloperText("Answer in French."),
			openresponses.UserText("What is the weather?"),
			&openresponses.ReasoningItem{Content: openresponses.Contents{&openresponses.ReasoningText{Text: "Need a lookup."}}},
			openresponses.AssistantText("Let me check."),
			&openresponses.FunctionCall{CallID: "call_1", Name: "weather", Arguments: `{"city":"Oslo"}`},
			&openresponses.FunctionCall{CallID: "call_2", Name: "time"},
			openresponses.NewFunctionCallOutput("call_1", "rainy"),
			openresponses.NewFunctionCallOutput("call_2", "noon"),
			openresponses.UserMessage(&openresponses.InputText{Text: "Thanks"}, &openresponses.InputImage{ImageURL: "https://example.com/cat.png", Detail: openresponses.ImageDetailLow}),
		},
	})
	if body["model"] != "deepseek-reasoner" || body["n"] != float64(1) || body["stream"] != true || body["stream_options"].(map[string]any)["include_usage"] != true {
		t.Fatalf("envelope = %v", body)
	}
	ms := messages(body)
	if len(ms) != 8 {
		t.Fatalf("got %d messages: %v", len(ms), ms)
	}
	want := []string{"system", "system", "developer", "user", "assistant", "tool", "tool", "user"}
	for i, role := range want {
		if ms[i]["role"] != role {
			t.Fatalf("message %d role = %v, want %s", i, ms[i]["role"], role)
		}
	}
	if ms[0]["content"] != "Be brief." || ms[1]["content"] != "You are a pirate." || ms[2]["content"] != "Answer in French." || ms[3]["content"] != "What is the weather?" {
		t.Fatalf("text messages = %v", ms[:4])
	}
	assistant := ms[4]
	if assistant["content"] != "Let me check." || assistant["reasoning_content"] != "Need a lookup." {
		t.Fatalf("assistant = %v", assistant)
	}
	calls := assistant["tool_calls"].([]any)
	first := calls[0].(map[string]any)
	fn := first["function"].(map[string]any)
	if len(calls) != 2 || first["id"] != "call_1" || first["type"] != "function" || fn["name"] != "weather" || fn["arguments"] != `{"city":"Oslo"}` {
		t.Fatalf("tool calls = %v", calls)
	}
	if calls[1].(map[string]any)["function"].(map[string]any)["arguments"] != "{}" {
		t.Fatalf("empty arguments should be {}: %v", calls[1])
	}
	if ms[5]["tool_call_id"] != "call_1" || ms[5]["content"] != "rainy" || ms[6]["tool_call_id"] != "call_2" {
		t.Fatalf("tool messages = %v %v", ms[5], ms[6])
	}
	parts := ms[7]["content"].([]any)
	img := parts[1].(map[string]any)["image_url"].(map[string]any)
	if len(parts) != 2 || parts[0].(map[string]any)["text"] != "Thanks" || img["url"] != "https://example.com/cat.png" || img["detail"] != "low" {
		t.Fatalf("parts = %v", parts)
	}
}

// sameJSON fails unless got and want are the same JSON value.
func sameJSON(t *testing.T, got any, want string) {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want: %v", err)
	}
	wb, _ := json.Marshal(w)
	if string(g) != string(wb) {
		t.Fatalf("got  %s\nwant %s", g, wb)
	}
}

func TestEncodeFunctionOutputMedia(t *testing.T) {
	img := &openresponses.InputImage{ImageURL: "data:image/png;base64,iVBO", Detail: openresponses.ImageDetailHigh}
	pdf := &openresponses.InputFile{Filename: "r.pdf", FileData: "data:application/pdf;base64,aGk="}
	output := func(callID string, parts ...openresponses.Content) *openresponses.FunctionCallOutput {
		return &openresponses.FunctionCallOutput{CallID: callID, Output: openresponses.FunctionCallOutputData{Parts: parts}}
	}
	body := wire(t, testAdapter(), openresponses.Request{Input: openresponses.Items{
		&openresponses.FunctionCall{CallID: "call_1", Name: "screenshot"},
		&openresponses.FunctionCall{CallID: "call_2", Name: "read"},
		&openresponses.FunctionCall{CallID: "call_3", Name: "time"},
		&openresponses.FunctionCall{CallID: "call_4", Name: "report"},
		output("call_1", img),
		output("call_2", &openresponses.InputText{Text: "page "}, &openresponses.InputText{Text: "one"}),
		openresponses.NewFunctionCallOutput("call_3", "noon"),
		output("call_4", &openresponses.InputText{Text: "attached"}, pdf, img),
		openresponses.UserText("Go on"),
		&openresponses.FunctionCall{CallID: "call_5", Name: "screenshot"},
		output("call_5", img),
	}})
	ms := messages(body)
	for i := range ms {
		if i == 0 || i == 7 {
			delete(ms[i], "tool_calls")
		}
	}
	sameJSON(t, ms, `[
		{"role":"assistant"},
		{"role":"tool","tool_call_id":"call_1","content":"[see next message]"},
		{"role":"tool","tool_call_id":"call_2","content":"page one"},
		{"role":"tool","tool_call_id":"call_3","content":"noon"},
		{"role":"tool","tool_call_id":"call_4","content":"attached"},
		{"role":"user","content":[
			{"type":"text","text":"Output of call call_1:"},
			{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBO","detail":"high"}},
			{"type":"text","text":"Output of call call_4:"},
			{"type":"file","file":{"filename":"r.pdf","file_data":"data:application/pdf;base64,aGk="}},
			{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBO","detail":"high"}}
		]},
		{"role":"user","content":"Go on"},
		{"role":"assistant"},
		{"role":"tool","tool_call_id":"call_5","content":"[see next message]"},
		{"role":"user","content":[
			{"type":"text","text":"Output of call call_5:"},
			{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBO","detail":"high"}}
		]}
	]`)
}

func TestEncodeReasoningWithoutReplay(t *testing.T) {
	body := wire(t, testAdapter(), openresponses.Request{Input: openresponses.Items{
		&openresponses.ReasoningItem{Summary: openresponses.Contents{&openresponses.SummaryText{Text: "thought"}}},
		openresponses.AssistantText("Hi"),
	}})
	m := messages(body)[0]
	if _, ok := m["reasoning_content"]; ok || m["content"] != "Hi" {
		t.Fatalf("reasoning must not be sent without a replay field: %v", m)
	}
}

func TestEncodeAssistantParts(t *testing.T) {
	body := wire(t, testAdapter(), openresponses.Request{Input: openresponses.Items{
		&openresponses.Message{Role: openresponses.RoleAssistant, Content: openresponses.Contents{
			&openresponses.OutputText{Text: "a"}, &openresponses.OutputText{Text: "b"}, &openresponses.Refusal{Refusal: "no"},
		}},
	}})
	m := messages(body)[0]
	parts := m["content"].([]any)
	if len(parts) != 2 || parts[1].(map[string]any)["text"] != "b" || m["refusal"] != "no" {
		t.Fatalf("assistant = %v", m)
	}
}

func TestEncodeConfig(t *testing.T) {
	body := wire(t, testAdapter(WithMaxTokensField("max_completion_tokens"), WithExtra()), openresponses.Request{
		MaxOutputTokens:   ptr(256),
		Temperature:       ptr(0.5),
		TopP:              ptr(0.9),
		PresencePenalty:   ptr(0.1),
		FrequencyPenalty:  ptr(0.2),
		TopLogprobs:       ptr(3),
		Include:           []openresponses.Include{openresponses.IncludeOutputTextLogprobs},
		ParallelToolCalls: ptr(false),
		Reasoning:         openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortHigh, Summary: openresponses.ReasoningSummaryAuto},
		Text:              openresponses.TextConfig{Verbosity: openresponses.VerbosityLow, Format: openresponses.JSONSchemaFormat("out", json.RawMessage(`{"type":"object"}`), true)},
		ServiceTier:       openresponses.ServiceTierFlex,
		SafetyIdentifier:  "user-1",
		PromptCacheKey:    "k",
		Metadata:          map[string]string{"team": "a"},
		Extra:             map[string]any{"top_k": 40, "model": "override-attempt"},
	})
	if body["max_completion_tokens"] != float64(256) || body["temperature"] != 0.5 || body["top_p"] != 0.9 || body["presence_penalty"] != 0.1 || body["frequency_penalty"] != 0.2 {
		t.Fatalf("sampling = %v", body)
	}
	if _, ok := body["max_tokens"]; ok {
		t.Fatalf("max_tokens should be renamed: %v", body)
	}
	if body["logprobs"] != true || body["top_logprobs"] != float64(3) || body["parallel_tool_calls"] != false {
		t.Fatalf("logprobs/parallel = %v", body)
	}
	if body["reasoning_effort"] != "high" || body["verbosity"] != "low" || body["service_tier"] != "flex" || body["safety_identifier"] != "user-1" || body["prompt_cache_key"] != "k" {
		t.Fatalf("passthrough fields = %v", body)
	}
	if body["metadata"].(map[string]any)["team"] != "a" {
		t.Fatalf("metadata = %v", body["metadata"])
	}
	rf := body["response_format"].(map[string]any)
	js := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["name"] != "out" || js["strict"] != true || js["schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("response_format = %v", rf)
	}
	if body["top_k"] != float64(40) || body["model"] != "" {
		t.Fatalf("extra must be forwarded without overriding mapped keys: %v", body)
	}

	body = wire(t, testAdapter(), openresponses.Request{Extra: map[string]any{"top_k": 40}, Text: openresponses.TextConfig{Format: &openresponses.TextFormat{Type: openresponses.TextFormatJSONObject}}})
	if _, ok := body["top_k"]; ok {
		t.Fatalf("extra must not be forwarded by default: %v", body)
	}
	if body["response_format"].(map[string]any)["type"] != "json_object" {
		t.Fatalf("json_object = %v", body["response_format"])
	}

	body = wire(t, testAdapter(), openresponses.Request{MaxOutputTokens: ptr(10)})
	if body["max_tokens"] != float64(10) {
		t.Fatalf("default field = %v", body)
	}
	for _, key := range []string{"tools", "tool_choice", "temperature", "response_format", "reasoning_effort", "metadata"} {
		if _, ok := body[key]; ok {
			t.Fatalf("empty request should not send %s: %v", key, body)
		}
	}
}

// TestEncodeLogprobs pins the include as what asks for logprobs:
// top_logprobs only sizes them.
func TestEncodeLogprobs(t *testing.T) {
	include := []openresponses.Include{openresponses.IncludeOutputTextLogprobs}
	cases := []struct {
		name     string
		req      openresponses.Request
		logprobs any
		top      any
	}{
		{"include", openresponses.Request{Include: include}, true, nil},
		{"include and top_logprobs", openresponses.Request{Include: include, TopLogprobs: ptr(3)}, true, float64(3)},
		{"top_logprobs alone", openresponses.Request{TopLogprobs: ptr(3)}, nil, nil},
		{"neither", openresponses.Request{}, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := wire(t, testAdapter(), tc.req)
			if body["logprobs"] != tc.logprobs || body["top_logprobs"] != tc.top {
				t.Fatalf("logprobs = %v/%v, want %v/%v", body["logprobs"], body["top_logprobs"], tc.logprobs, tc.top)
			}
		})
	}
}

func TestEncodeToolsAndChoice(t *testing.T) {
	body := wire(t, testAdapter(), openresponses.Request{
		Tools: openresponses.Tools{
			openresponses.NewFunctionTool("weather", "Look up weather", json.RawMessage(`{"type":"object"}`)),
			&openresponses.FunctionTool{Name: "time", Strict: ptr(true)},
		},
		ToolChoice: openresponses.ToolChoice{Allowed: &openresponses.AllowedTools{Mode: openresponses.ToolChoiceRequired, Tools: []openresponses.ToolReference{openresponses.FunctionReference("weather")}}},
	})
	tools := body["tools"].([]any)
	w := tools[0].(map[string]any)["function"].(map[string]any)
	if len(tools) != 2 || w["name"] != "weather" || w["description"] != "Look up weather" || w["parameters"].(map[string]any)["type"] != "object" {
		t.Fatalf("tools = %v", tools)
	}
	tm := tools[1].(map[string]any)["function"].(map[string]any)
	if tm["strict"] != true {
		t.Fatalf("strict = %v", tm)
	}
	if _, ok := tm["parameters"]; ok {
		t.Fatalf("nil parameters should be omitted: %v", tm)
	}
	tc := body["tool_choice"].(map[string]any)
	allowed := tc["allowed_tools"].(map[string]any)
	if tc["type"] != "allowed_tools" || allowed["mode"] != "required" || allowed["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["name"] != "weather" {
		t.Fatalf("tool_choice = %v", tc)
	}

	for _, tc := range []struct {
		choice openresponses.ToolChoice
		want   any
	}{
		{openresponses.ToolChoice{Mode: openresponses.ToolChoiceAuto}, "auto"},
		{openresponses.ToolChoice{Mode: openresponses.ToolChoiceNone}, "none"},
		{openresponses.ToolChoice{Mode: openresponses.ToolChoiceRequired}, "required"},
	} {
		if got := wire(t, testAdapter(), openresponses.Request{ToolChoice: tc.choice})["tool_choice"]; got != tc.want {
			t.Fatalf("tool_choice = %v, want %v", got, tc.want)
		}
	}
	fn := wire(t, testAdapter(), openresponses.Request{ToolChoice: openresponses.ToolChoiceFunction("weather")})["tool_choice"].(map[string]any)
	if fn["type"] != "function" || fn["function"].(map[string]any)["name"] != "weather" {
		t.Fatalf("function choice = %v", fn)
	}
}

func TestEncodeFiles(t *testing.T) {
	body := wire(t, testAdapter(), openresponses.Request{Input: openresponses.Items{openresponses.UserMessage(
		&openresponses.InputFile{Filename: "a.pdf", FileData: "data:application/pdf;base64,aGk="},
		&openresponses.InputFile{FileID: "file_1"},
	)}})
	parts := messages(body)[0]["content"].([]any)
	f0 := parts[0].(map[string]any)["file"].(map[string]any)
	f1 := parts[1].(map[string]any)["file"].(map[string]any)
	if parts[0].(map[string]any)["type"] != "file" || f0["filename"] != "a.pdf" || f0["file_data"] != "data:application/pdf;base64,aGk=" || f1["file_id"] != "file_1" {
		t.Fatalf("files = %v", parts)
	}
}

func TestEncodeErrors(t *testing.T) {
	cases := []struct {
		name        string
		req         openresponses.Request
		code, param string
	}{
		{"max_tool_calls", openresponses.Request{MaxToolCalls: ptr(2)}, openresponses.CodeUnsupportedParameter, "max_tool_calls"},
		{"truncation", openresponses.Request{Truncation: openresponses.TruncationAuto}, openresponses.CodeUnsupportedParameter, "truncation"},
		{"format type", openresponses.Request{Text: openresponses.TextConfig{Format: &openresponses.TextFormat{Type: "yaml"}}}, openresponses.CodeInvalidValue, "text.format.type"},
		{"bad schema", openresponses.Request{Text: openresponses.TextConfig{Format: openresponses.JSONSchemaFormat("o", json.RawMessage(`{`), false)}}, openresponses.CodeInvalidValue, "text.format.schema"},
		{"foreign tool", openresponses.Request{Tools: openresponses.Tools{&openresponses.UnknownTool{Type: "anthropic.web_search_20260209"}}}, openresponses.CodeUnsupportedParameter, "tools[0].type"},
		{"bad parameters", openresponses.Request{Tools: openresponses.Tools{openresponses.NewFunctionTool("f", "", json.RawMessage(`{`))}}, openresponses.CodeInvalidValue, "tools[0].parameters"},
		{"video", openresponses.Request{Input: openresponses.Items{openresponses.UserMessage(&openresponses.InputVideo{VideoURL: "https://x/v.mp4"})}}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"image file_id", openresponses.Request{Input: openresponses.Items{openresponses.UserMessage(&openresponses.InputImage{FileID: "f"})}}, openresponses.CodeUnsupportedParameter, "input[0].content[0].file_id"},
		{"file_url", openresponses.Request{Input: openresponses.Items{openresponses.UserMessage(&openresponses.InputFile{FileURL: "https://x/a.pdf"})}}, openresponses.CodeUnsupportedParameter, "input[0].content[0].file_url"},
		{"system image", openresponses.Request{Input: openresponses.Items{&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{&openresponses.InputImage{ImageURL: "https://x/a.png"}}}}}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"tool output video", openresponses.Request{Input: openresponses.Items{&openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{&openresponses.InputText{Text: "clip"}, &openresponses.InputVideo{VideoURL: "https://x/v.mp4"}}}}}}, openresponses.CodeUnsupportedParameter, "input[0].output[1].type"},
		{"tool output image file_id", openresponses.Request{Input: openresponses.Items{&openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{&openresponses.InputImage{FileID: "f"}}}}}}, openresponses.CodeUnsupportedParameter, "input[0].output[0].file_id"},
		{"tool output file_url", openresponses.Request{Input: openresponses.Items{&openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{&openresponses.InputFile{FileURL: "https://x/a.pdf"}}}}}}, openresponses.CodeUnsupportedParameter, "input[0].output[0].file_url"},
		{"compaction", openresponses.Request{Input: openresponses.Items{&openresponses.Compaction{EncryptedContent: "x"}}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"item of no provider", openresponses.Request{Input: openresponses.Items{&openresponses.UnknownItem{Type: "acme.thing"}}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"part of no provider", openresponses.Request{Input: openresponses.Items{openresponses.UserMessage(&openresponses.InputText{Text: "a"}, &openresponses.UnknownContent{Type: "acme.thing"})}}, openresponses.CodeUnsupportedParameter, "input[0].content[1].type"},
		{"unstamped item under another slug", openresponses.Request{Input: openresponses.Items{&openresponses.UnknownItem{Type: "anthropic.redacted_thinking"}}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"unstamped part under another slug", openresponses.Request{Input: openresponses.Items{openresponses.UserMessage(&openresponses.InputText{Text: "a"}, &openresponses.UnknownContent{Type: "claudecli.thing"})}}, openresponses.CodeUnsupportedParameter, "input[0].content[1].type"},
		{"system image after a foreign part", openresponses.Request{Input: openresponses.Items{&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{openresponses.StampContent(&openresponses.UnknownContent{Type: "gemini.thought"}, "gemini"), &openresponses.InputImage{ImageURL: "https://x/a.png"}}}}}, openresponses.CodeUnsupportedParameter, "input[0].content[1].type"},
		{"previous response", openresponses.Request{PreviousResponseID: "resp_1"}, openresponses.CodePreviousResponseNotFound, "previous_response_id"},
		{"another provider's member", openresponses.Request{Extra: map[string]any{"anthropic.top_k": 5}}, openresponses.CodeUnsupportedParameter, "anthropic.top_k"},
		{"the claude CLI provider's member", openresponses.Request{Extra: map[string]any{"claudecli.session_id": "s"}}, openresponses.CodeUnsupportedParameter, "claudecli.session_id"},
		{"unclaimed slug's member", openresponses.Request{Extra: map[string]any{"acme.trace": "t"}}, openresponses.CodeUnsupportedParameter, "acme.trace"},
		{"another provider's member, sorted first", openresponses.Request{Extra: map[string]any{"top_k": 5, "gemini.b": 1, "anthropic.a": 1}}, openresponses.CodeUnsupportedParameter, "anthropic.a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := testAdapter().encodeRequest(tc.req)
			wantErr(t, err, tc.code, tc.param)
		})
	}
}

// TestEncodeForeignSlug pins docs/extensions.md section 1.6: an item or
// content part another issuer stamped is left out, wherever it sits, and
// the request is sent without it rather than refused. A message left with
// nothing to send is not sent. Each record here is stamped with the
// issuer its slug names.
func TestEncodeForeignSlug(t *testing.T) {
	item := func(typ string) openresponses.Item {
		return openresponses.StampItem(&openresponses.UnknownItem{Type: typ, Raw: json.RawMessage(`{"type":"` + typ + `"}`)}, openresponses.TypeSlug(typ))
	}
	part := func(typ string) openresponses.Content {
		return openresponses.StampContent(&openresponses.UnknownContent{Type: typ, Raw: json.RawMessage(`{"type":"` + typ + `"}`)}, openresponses.TypeSlug(typ))
	}
	body := wire(t, testAdapter(), openresponses.Request{Input: openresponses.Items{
		&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{part("anthropic.tool_reference")}},
		openresponses.UserMessage(&openresponses.InputText{Text: "Run it"}, part("anthropic.tool_reference")),
		&openresponses.Message{Role: openresponses.RoleAssistant, Content: openresponses.Contents{&openresponses.OutputText{Text: "a"}, part("gemini.thought")}},
		item("anthropic.redacted_thinking"),
		item("claudecli.session"),
		&openresponses.FunctionCall{CallID: "c1", Name: "run", Arguments: `{}`},
		item("gemini.executable_code"),
		item("claudecli.rate_limit"),
		&openresponses.FunctionCallOutput{CallID: "c1", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{
			&openresponses.InputText{Text: "1"}, part("anthropic.tool_reference"),
		}}},
		openresponses.UserMessage(part("gemini.thought")),
		openresponses.UserMessage(part("claudecli.thing")),
		&openresponses.Message{Role: openresponses.RoleAssistant, Content: openresponses.Contents{part("anthropic.tool_reference")}},
		openresponses.AssistantText("Done"),
		item("claudecli.compact_boundary"),
	}})
	sameJSON(t, body["messages"], `[
		{"role":"user","content":"Run it"},
		{"role":"assistant","content":"a","tool_calls":[{"id":"c1","type":"function","function":{"name":"run","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"1"},
		{"role":"assistant","content":"Done"}
	]`)
}

// TestEncodeSidecarMedia pins docs/extensions.md section 1.7: a sidecar:
// reference in any media field is refused, naming the field, and never
// sent for the provider to fetch.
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
		{"padded file_data", openresponses.UserMessage(&openresponses.InputFile{Filename: "a.pdf", FileData: " " + ref}), "input[0].content[0].file_data"},
		{"tool output image", output(&openresponses.InputImage{ImageURL: ref}), "input[0].output[0].image_url"},
		{"tool output file", output(&openresponses.InputFile{Filename: "a.pdf", FileData: ref}), "input[0].output[0].file_data"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := testAdapter().encodeRequest(openresponses.Request{Input: openresponses.Items{tc.item}})
			wantErr(t, err, openresponses.CodeInvalidValue, tc.param)
			var oerr *openresponses.Error
			if errors.As(err, &oerr); oerr.Type != openresponses.ErrorTypeInvalidRequest || !strings.Contains(oerr.Message, "sidecar: reference") {
				t.Fatalf("err = %s %q, want invalid_request naming the sidecar: reference", oerr.Type, oerr.Message)
			}
		})
	}
}

// TestEncodeProviderMemberWithExtra pins docs/extensions.md section 1.5:
// WithExtra forwards unknown members, but not one under a slug other than
// this adapter's and the shared one, which is refused.
func TestEncodeProviderMemberWithExtra(t *testing.T) {
	_, err := testAdapter(WithExtra()).encodeRequest(openresponses.Request{Extra: map[string]any{"gemini.cached_content": "c", "top_k": 5}})
	wantErr(t, err, openresponses.CodeUnsupportedParameter, "gemini.cached_content")
	_, err = testAdapter(WithExtra()).encodeRequest(openresponses.Request{Extra: map[string]any{"acme.trace": "t"}})
	wantErr(t, err, openresponses.CodeUnsupportedParameter, "acme.trace")
	body := wire(t, testAdapter(WithExtra()), openresponses.Request{Extra: map[string]any{"top_k": 5}})
	if body["top_k"] != float64(5) {
		t.Fatalf("body = %v", body)
	}
}

// TestEncodeReasoningIssuer pins docs/extensions.md section 4 for this
// adapter: reasoning another issuer stamped is left out, its own and
// unstamped reasoning go to the replay field.
func TestEncodeReasoningIssuer(t *testing.T) {
	reasoning := func(text, issuer string) openresponses.Item {
		r := &openresponses.ReasoningItem{Summary: openresponses.Contents{&openresponses.SummaryText{Text: text}}, EncryptedContent: "sig"}
		r.SetIssuer(issuer)
		return r
	}
	body := wire(t, testAdapter(WithReasoningReplay("reasoning_content")), openresponses.Request{Input: openresponses.Items{
		openresponses.UserText("Hi"),
		reasoning("theirs.", "anthropic"),
		reasoning("ours.", "chatcompletions"),
		reasoning("variant.", "chatcompletions/x"),
		reasoning("unknown.", ""),
		openresponses.AssistantText("Hello"),
		openresponses.UserText("Again"),
	}})
	sameJSON(t, body["messages"], `[
		{"role":"user","content":"Hi"},
		{"role":"assistant","content":"Hello","reasoning_content":"ours.variant.unknown."},
		{"role":"user","content":"Again"}
	]`)
}
