package gemini

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/openresponses"
	"google.golang.org/genai"
)

func ptr[T any](v T) *T { return &v }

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

func encode(t *testing.T, req openresponses.Request) ([]*genai.Content, *genai.GenerateContentConfig) {
	t.Helper()
	contents, cfg, err := encodeRequest(req, ThinkingAuto)
	if err != nil {
		t.Fatalf("encodeRequest: %v", err)
	}
	return contents, cfg
}

func TestEncodeSystemInstruction(t *testing.T) {
	contents, cfg := encode(t, openresponses.Request{
		Model:        "gemini-2.5-pro",
		Instructions: "Be brief.",
		Input: openresponses.Items{
			openresponses.SystemText("You are a pirate."),
			openresponses.UserText("Hello"),
			openresponses.DeveloperText("Answer in French."),
		},
	})
	var got []string
	for _, p := range cfg.SystemInstruction.Parts {
		got = append(got, p.Text)
	}
	want := []string{"Be brief.", "You are a pirate."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("system parts = %q, want %q", got, want)
	}
	// A developer message after the conversation has started stays where
	// it was put, as user text, rather than moving into the system
	// instruction.
	if len(contents) != 1 || contents[0].Role != genai.RoleUser || len(contents[0].Parts) != 2 ||
		contents[0].Parts[0].Text != "Hello" || contents[0].Parts[1].Text != "Answer in French." {
		t.Fatalf("contents = %+v, want one user turn of Hello then the developer text", contents)
	}

	// After a model turn it opens the next user turn.
	contents, cfg = encode(t, openresponses.Request{Input: openresponses.Items{
		openresponses.UserText("Hi"),
		openresponses.AssistantText("Hello."),
		openresponses.SystemText("Be formal from here."),
		openresponses.UserText("How are you?"),
	}})
	if cfg.SystemInstruction != nil {
		t.Fatalf("system = %+v, want none", cfg.SystemInstruction)
	}
	if len(contents) != 3 || contents[2].Role != genai.RoleUser || len(contents[2].Parts) != 2 || contents[2].Parts[0].Text != "Be formal from here." {
		t.Fatalf("contents = %+v", contents)
	}
	if cfg.CandidateCount != 1 {
		t.Fatalf("CandidateCount = %d, want 1", cfg.CandidateCount)
	}
}

func TestEncodeTurns(t *testing.T) {
	contents, _ := encode(t, openresponses.Request{
		Input: openresponses.Items{
			openresponses.UserText("What is the weather?"),
			func() *openresponses.ReasoningItem {
				r := geminiReasoning(base64.StdEncoding.EncodeToString([]byte("sig")))
				r.Summary = openresponses.Contents{&openresponses.SummaryText{Text: "Need a lookup."}}
				return r
			}(),
			openresponses.AssistantText("Let me check."),
			&openresponses.FunctionCall{CallID: "call_1", Name: "weather", Arguments: `{"city":"Oslo"}`},
			openresponses.NewFunctionCallOutput("call_1", "rainy"),
			openresponses.UserText("Thanks"),
		},
	})
	if len(contents) != 3 {
		t.Fatalf("got %d turns, want 3: %+v", len(contents), contents)
	}
	if contents[0].Role != genai.RoleUser {
		t.Fatalf("turn 0 role = %q", contents[0].Role)
	}
	model := contents[1]
	if model.Role != genai.RoleModel || len(model.Parts) != 3 {
		t.Fatalf("model turn = %+v, want 3 parts", model)
	}
	if !model.Parts[0].Thought || model.Parts[0].ThoughtSignature != nil || model.Parts[0].Text != "Need a lookup." {
		t.Fatalf("thought part = %+v", model.Parts[0])
	}
	// The signature rides on the first part after the thoughts.
	if model.Parts[1].Text != "Let me check." || string(model.Parts[1].ThoughtSignature) != "sig" {
		t.Fatalf("text part = %+v", model.Parts[1])
	}
	fc := model.Parts[2].FunctionCall
	if fc == nil || fc.ID != "call_1" || fc.Name != "weather" || fc.Args["city"] != "Oslo" {
		t.Fatalf("function call = %+v", model.Parts[2])
	}
	user := contents[2]
	if user.Role != genai.RoleUser || len(user.Parts) != 2 {
		t.Fatalf("user turn = %+v, want function response then text", user)
	}
	fr := user.Parts[0].FunctionResponse
	if fr == nil || fr.ID != "call_1" || fr.Name != "weather" || fr.Response["output"] != "rainy" {
		t.Fatalf("function response = %+v", user.Parts[0])
	}
	if user.Parts[1].Text != "Thanks" {
		t.Fatalf("trailing text = %+v", user.Parts[1])
	}
}

func TestEncodeFunctionOutputObject(t *testing.T) {
	contents, _ := encode(t, openresponses.Request{
		Input: openresponses.Items{
			&openresponses.FunctionCall{CallID: "c", Name: "f", Arguments: ""},
			openresponses.NewFunctionCallOutput("c", `{"temp": 12, "unit": "C"}`),
		},
	})
	fr := contents[1].Parts[0].FunctionResponse
	if fr.Response["temp"] != float64(12) || fr.Response["unit"] != "C" {
		t.Fatalf("response = %v, want the object itself", fr.Response)
	}
	if contents[0].Parts[0].FunctionCall.Args != nil {
		t.Fatalf("empty arguments should give nil args, got %v", contents[0].Parts[0].FunctionCall.Args)
	}
}

func TestEncodeFunctionOutputMedia(t *testing.T) {
	contents, _ := encode(t, openresponses.Request{
		Input: openresponses.Items{
			&openresponses.FunctionCall{CallID: "c", Name: "shot"},
			&openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{
				&openresponses.Text{Text: "here"},
				&openresponses.InputImage{ImageURL: "data:image/png;base64,aGk="},
			}}},
		},
	})
	fr := contents[1].Parts[0].FunctionResponse
	if fr.Response["output"] != "here" || len(fr.Parts) != 1 || fr.Parts[0].InlineData.MIMEType != "image/png" || string(fr.Parts[0].InlineData.Data) != "hi" {
		t.Fatalf("function response = %+v", fr)
	}
}

func TestEncodeInputErrors(t *testing.T) {
	cases := []struct {
		name        string
		input       openresponses.Items
		code, param string
	}{
		{"output without call", openresponses.Items{openresponses.NewFunctionCallOutput("nope", "x")}, openresponses.CodeInvalidValue, "input[0].call_id"},
		{"bad arguments", openresponses.Items{&openresponses.FunctionCall{CallID: "c", Name: "f", Arguments: "[1]"}}, openresponses.CodeInvalidValue, "input[0].arguments"},
		{"bad signature", openresponses.Items{geminiReasoning("***")}, openresponses.CodeInvalidValue, "input[0].encrypted_content"},
		{"compaction", openresponses.Items{&openresponses.Compaction{EncryptedContent: "x"}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"item reference", openresponses.Items{&openresponses.ItemReference{ID: "msg_1"}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"foreign item", openresponses.Items{&openresponses.UnknownItem{Type: "acme.thing", Raw: json.RawMessage(`{"type":"acme.thing"}`)}}, openresponses.CodeUnsupportedParameter, "input[0].type"},
		{"system image", openresponses.Items{&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{&openresponses.InputImage{ImageURL: "data:image/png;base64,aGk="}}}}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"system image after a foreign part", openresponses.Items{&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{&openresponses.UnknownContent{Type: "anthropic.tool_reference", Raw: json.RawMessage(`{"type":"anthropic.tool_reference","openresponses-experimental.issuer":"anthropic"}`)}, &openresponses.InputImage{ImageURL: "data:image/png;base64,aGk="}}}}, openresponses.CodeUnsupportedParameter, "input[0].content[1].type"},
		{"part of no provider", openresponses.Items{openresponses.UserMessage(&openresponses.UnknownContent{Type: "acme.thing", Raw: json.RawMessage(`{"type":"acme.thing"}`)})}, openresponses.CodeUnsupportedParameter, "input[0].content[0].type"},
		{"image file_id", openresponses.Items{openresponses.UserMessage(&openresponses.InputImage{FileID: "file_1"})}, openresponses.CodeUnsupportedParameter, "input[0].content[0].file_id"},
		{"file file_id", openresponses.Items{openresponses.UserMessage(&openresponses.InputFile{FileID: "file_1"})}, openresponses.CodeUnsupportedParameter, "input[0].content[0].file_id"},
		{"bare base64 without filename", openresponses.Items{openresponses.UserMessage(&openresponses.InputFile{FileData: "aGk="})}, openresponses.CodeInvalidValue, "input[0].content[0].filename"},
		{"not a url", openresponses.Items{openresponses.UserMessage(&openresponses.InputImage{ImageURL: "cat.png"})}, openresponses.CodeInvalidValue, "input[0].content[0].image_url"},
		{"data url without type", openresponses.Items{openresponses.UserMessage(&openresponses.InputImage{ImageURL: "data:;base64,aGk="})}, openresponses.CodeInvalidValue, "input[0].content[0].image_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := encodeRequest(openresponses.Request{Input: tc.input}, ThinkingAuto)
			wantErr(t, err, tc.code, tc.param)
		})
	}
}

// geminiReasoning is a reasoning item this adapter issued, carrying
// encrypted as its signature.
func geminiReasoning(encrypted string) *openresponses.ReasoningItem {
	r := &openresponses.ReasoningItem{EncryptedContent: encrypted}
	r.SetIssuer(issuer)
	return r
}

// TestEncodeReasoningIssuer pins docs/extensions.md section 4: a
// signature goes back to Gemini only from an item Gemini issued or one
// that names no issuer and is not detectably foreign.
func TestEncodeReasoningIssuer(t *testing.T) {
	sig := base64.StdEncoding.EncodeToString([]byte("sig"))
	call := &openresponses.FunctionCall{CallID: "c1", Name: "f", Arguments: "{}"}
	withSummary := func(r *openresponses.ReasoningItem) *openresponses.ReasoningItem {
		r.Summary = openresponses.Contents{&openresponses.SummaryText{Text: "thinking"}}
		return r
	}
	foreign := func(encrypted string) *openresponses.ReasoningItem {
		r := &openresponses.ReasoningItem{EncryptedContent: encrypted}
		r.SetIssuer("anthropic")
		return r
	}
	cases := []struct {
		name string
		item *openresponses.ReasoningItem
		// thought is whether a thought part is sent, sig the signature the
		// call carries.
		thought bool
		sig     string
	}{
		{"own", withSummary(geminiReasoning(sig)), true, "sig"},
		// An item with no issuer is of unknown origin. Claude's
		// signatures are base64 too, so the content cannot tell, and the
		// item is left out whatever it holds.
		{"no issuer, base64", withSummary(&openresponses.ReasoningItem{EncryptedContent: sig}), false, ""},
		{"no issuer, empty", withSummary(&openresponses.ReasoningItem{}), false, ""},
		{"no issuer, not base64", withSummary(&openresponses.ReasoningItem{EncryptedContent: "EqQB***"}), false, ""},
		{"another issuer", withSummary(foreign(sig)), false, ""},
		// Issuers compare by their <issuer> part, so a variant of
		// gemini is this adapter's own.
		{"own variant", withSummary(func() *openresponses.ReasoningItem {
			r := geminiReasoning(sig)
			r.SetIssuer("gemini/other")
			return r
		}()), true, "sig"},
		{"another issuer's variant", withSummary(func() *openresponses.ReasoningItem {
			r := geminiReasoning(sig)
			r.SetIssuer("anthropic/gemini")
			return r
		}()), false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			contents, _, err := encodeInput(openresponses.Items{openresponses.UserText("hi"), tc.item, call})
			if err != nil {
				t.Fatal(err)
			}
			model := contents[len(contents)-1]
			var thought bool
			var got string
			for _, p := range model.Parts {
				thought = thought || p.Thought
				if p.FunctionCall != nil {
					got = string(p.ThoughtSignature)
				}
			}
			if thought != tc.thought || got != tc.sig {
				t.Fatalf("thought part %v, call signature %q; want %v, %q", thought, got, tc.thought, tc.sig)
			}
		})
	}
}

func TestEncodePreviousResponseID(t *testing.T) {
	_, _, err := encodeRequest(openresponses.Request{PreviousResponseID: "resp_1"}, ThinkingAuto)
	wantErr(t, err, openresponses.CodePreviousResponseNotFound, "previous_response_id")
	if !openresponses.IsNotFound(err) {
		t.Fatalf("err = %v, want not_found", err)
	}
}

func TestEncodeMedia(t *testing.T) {
	contents, _ := encode(t, openresponses.Request{
		Input: openresponses.Items{openresponses.UserMessage(
			&openresponses.InputImage{ImageURL: "data:image/jpeg;base64,aGk=", Detail: openresponses.ImageDetailHigh},
			&openresponses.InputImage{ImageURL: "https://example.com/cat.png"},
			&openresponses.InputFile{Filename: "report.pdf", FileData: "aGk="},
			&openresponses.InputFile{Filename: "notes.txt", FileURL: "gs://bucket/notes.txt"},
			&openresponses.InputFile{FileData: "data:text/plain,hello%20there"},
			&openresponses.InputVideo{VideoURL: "https://www.youtube.com/watch?v=abc"},
		)},
	})
	parts := contents[0].Parts
	if len(parts) != 6 {
		t.Fatalf("got %d parts", len(parts))
	}
	if p := parts[0]; p.InlineData == nil || p.InlineData.MIMEType != "image/jpeg" || string(p.InlineData.Data) != "hi" ||
		p.MediaResolution == nil || p.MediaResolution.Level != genai.PartMediaResolutionLevelMediaResolutionHigh {
		t.Fatalf("data URL image = %+v", p)
	}
	if p := parts[1]; p.FileData == nil || p.FileData.FileURI != "https://example.com/cat.png" || p.FileData.MIMEType != "image/png" {
		t.Fatalf("URL image = %+v", p)
	}
	if p := parts[2]; p.InlineData == nil || p.InlineData.MIMEType != "application/pdf" || p.InlineData.DisplayName != "report.pdf" || string(p.InlineData.Data) != "hi" {
		t.Fatalf("base64 file = %+v", p)
	}
	if p := parts[3]; p.FileData == nil || p.FileData.FileURI != "gs://bucket/notes.txt" || p.FileData.DisplayName != "notes.txt" || p.FileData.MIMEType != "text/plain" {
		t.Fatalf("gs file = %+v", p)
	}
	if p := parts[4]; p.InlineData == nil || p.InlineData.MIMEType != "text/plain" || string(p.InlineData.Data) != "hello there" {
		t.Fatalf("plain data URL = %+v", p)
	}
	if p := parts[5]; p.FileData == nil || p.FileData.FileURI != "https://www.youtube.com/watch?v=abc" {
		t.Fatalf("video = %+v", p)
	}
}

func TestEncodeExtensionItem(t *testing.T) {
	contents, _ := encode(t, openresponses.Request{
		Input: openresponses.Items{
			&openresponses.UnknownItem{Type: "gemini.executable_code", Raw: json.RawMessage(
				`{"type":"gemini.executable_code","id":"x","part":{"executableCode":{"language":"PYTHON","code":"print(1)"}}}`)},
		},
	})
	p := contents[0].Parts[0]
	if contents[0].Role != genai.RoleModel || p.ExecutableCode == nil || p.ExecutableCode.Code != "print(1)" {
		t.Fatalf("extension part = %+v", p)
	}
	_, _, err := encodeRequest(openresponses.Request{Input: openresponses.Items{
		&openresponses.UnknownItem{Type: "gemini.executable_code", Raw: json.RawMessage(`{"type":"gemini.executable_code"}`)},
	}}, ThinkingAuto)
	wantErr(t, err, openresponses.CodeInvalidValue, "input[0]")
}

func TestEncodeConfig(t *testing.T) {
	_, cfg := encode(t, openresponses.Request{
		Model:             "gemini-3-pro-preview",
		MaxOutputTokens:   ptr(256),
		Temperature:       ptr(0.5),
		TopP:              ptr(0.9),
		PresencePenalty:   ptr(0.1),
		FrequencyPenalty:  ptr(0.2),
		TopLogprobs:       ptr(3),
		Include:           []openresponses.Include{openresponses.IncludeOutputTextLogprobs},
		ParallelToolCalls: ptr(true),
		ServiceTier:       openresponses.ServiceTierDefault,
		PromptCacheKey:    "conversation-1",
		Metadata:          map[string]string{"team": "a"},
		Reasoning:         openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortHigh, Summary: openresponses.ReasoningSummaryAuto},
		Text:              openresponses.TextConfig{Format: openresponses.JSONSchemaFormat("out", json.RawMessage(`{"type":"object"}`), true)},
	})
	if cfg.MaxOutputTokens != 256 || *cfg.Temperature != 0.5 || *cfg.TopP != 0.9 || *cfg.PresencePenalty != float32(0.1) || *cfg.FrequencyPenalty != float32(0.2) {
		t.Fatalf("sampling = %+v", cfg)
	}
	if !cfg.ResponseLogprobs || *cfg.Logprobs != 3 {
		t.Fatalf("logprobs = %v/%v", cfg.ResponseLogprobs, cfg.Logprobs)
	}
	if cfg.ServiceTier != genai.ServiceTierStandard || cfg.Labels["team"] != "a" {
		t.Fatalf("tier/labels = %v/%v", cfg.ServiceTier, cfg.Labels)
	}
	if cfg.ThinkingConfig == nil || cfg.ThinkingConfig.ThinkingLevel != genai.ThinkingLevelHigh || !cfg.ThinkingConfig.IncludeThoughts {
		t.Fatalf("thinking = %+v", cfg.ThinkingConfig)
	}
	if cfg.ResponseMIMEType != "application/json" {
		t.Fatalf("mime = %q", cfg.ResponseMIMEType)
	}
	if schema, ok := cfg.ResponseJsonSchema.(map[string]any); !ok || schema["type"] != "object" {
		t.Fatalf("schema = %#v", cfg.ResponseJsonSchema)
	}

	_, cfg = encode(t, openresponses.Request{
		Model:     "gemini-2.5-flash",
		Reasoning: openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortNone},
		Text:      openresponses.TextConfig{Format: &openresponses.TextFormat{Type: openresponses.TextFormatJSONObject}},
	})
	if cfg.ThinkingConfig == nil || cfg.ThinkingConfig.ThinkingBudget == nil || *cfg.ThinkingConfig.ThinkingBudget != 0 {
		t.Fatalf("effort none = %+v", cfg.ThinkingConfig)
	}
	if cfg.ResponseMIMEType != "application/json" || cfg.ResponseJsonSchema != nil {
		t.Fatalf("json_object = %q/%v", cfg.ResponseMIMEType, cfg.ResponseJsonSchema)
	}

	_, cfg = encode(t, openresponses.Request{})
	if cfg.ThinkingConfig != nil || cfg.Temperature != nil || cfg.ToolConfig != nil || cfg.Tools != nil || cfg.SystemInstruction != nil {
		t.Fatalf("empty request should leave the config empty: %+v", cfg)
	}
}

// TestEncodeLogprobs pins the include as what asks for logprobs:
// top_logprobs only sizes them.
func TestEncodeLogprobs(t *testing.T) {
	include := []openresponses.Include{openresponses.IncludeOutputTextLogprobs}
	cases := []struct {
		name     string
		req      openresponses.Request
		response bool
		top      *int32
	}{
		{"include", openresponses.Request{Include: include}, true, nil},
		{"include and top_logprobs", openresponses.Request{Include: include, TopLogprobs: ptr(3)}, true, ptr(int32(3))},
		{"top_logprobs alone", openresponses.Request{TopLogprobs: ptr(3)}, false, nil},
		{"neither", openresponses.Request{}, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg := encode(t, tc.req)
			if cfg.ResponseLogprobs != tc.response || !reflect.DeepEqual(cfg.Logprobs, tc.top) {
				t.Fatalf("logprobs = %v/%v, want %v/%v", cfg.ResponseLogprobs, cfg.Logprobs, tc.response, tc.top)
			}
		})
	}
}

// TestThinkingFor pins which generation takes which encoding. Sending the
// wrong one is a 400 from Gemini, and a model ID that does not name its
// generation has to fall to levels rather than guess.
func TestThinkingFor(t *testing.T) {
	cases := map[string]Thinking{
		"gemini-2.5-pro":                          ThinkingBudget,
		"gemini-2.5-flash-lite":                   ThinkingBudget,
		"gemini-1.5-pro":                          ThinkingBudget,
		"publishers/google/models/gemini-2.5-pro": ThinkingBudget,
		"gemini-3-pro-preview":                    ThinkingLevel,
		"gemini-3.1-flash":                        ThinkingLevel,
		"projects/p/locations/l/endpoints/123":    ThinkingLevel,
		"":                                        ThinkingLevel,
	}
	for model, want := range cases {
		if got := thinkingFor(model); got != want {
			t.Errorf("thinkingFor(%q) = %v, want %v", model, got, want)
		}
	}
}

// TestEncodeReasoning covers both encodings over the whole effort ladder.
// Exactly one of thinkingLevel and thinkingBudget may be set: Gemini
// rejects a request carrying both.
func TestEncodeReasoning(t *testing.T) {
	cases := []struct {
		name   string
		model  string
		opt    Thinking
		effort openresponses.ReasoningEffort
		level  genai.ThinkingLevel
		budget *int32
		code   string
	}{
		{name: "3 high", model: "gemini-3-pro-preview", effort: openresponses.ReasoningEffortHigh, level: genai.ThinkingLevelHigh},
		{name: "3 minimal", model: "gemini-3-flash", effort: openresponses.ReasoningEffortMinimal, level: genai.ThinkingLevelMinimal},
		{name: "2.5 high", model: "gemini-2.5-pro", effort: openresponses.ReasoningEffortHigh, budget: genai.Ptr(int32(24576))},
		{name: "2.5 minimal", model: "gemini-2.5-flash", effort: openresponses.ReasoningEffortMinimal, budget: genai.Ptr(int32(512))},
		{name: "2.5 low", model: "gemini-2.5-flash", effort: openresponses.ReasoningEffortLow, budget: genai.Ptr(int32(4096))},
		{name: "2.5 medium", model: "gemini-2.5-flash", effort: openresponses.ReasoningEffortMedium, budget: genai.Ptr(int32(8192))},
		{name: "2.5 none", model: "gemini-2.5-flash", effort: openresponses.ReasoningEffortNone, budget: genai.Ptr(int32(0))},
		// An override beats the model ID, for a tuned endpoint.
		{name: "forced budget", model: "gemini-3-pro-preview", opt: ThinkingBudget, effort: openresponses.ReasoningEffortHigh, budget: genai.Ptr(int32(24576))},
		{name: "forced level", model: "gemini-2.5-pro", opt: ThinkingLevel, effort: openresponses.ReasoningEffortHigh, level: genai.ThinkingLevelHigh},
		// The level field has no "none", so it is a zero budget, which
		// the generations that take levels also accept. Whether the model
		// can stop thinking is for Gemini to say, not the adapter.
		{name: "3 none", model: "gemini-3-pro-preview", effort: openresponses.ReasoningEffortNone, budget: genai.Ptr(int32(0))},
		{name: "unknown none", model: "projects/p/locations/l/endpoints/123", effort: openresponses.ReasoningEffortNone, budget: genai.Ptr(int32(0))},
		// xhigh is the most the model offers: the top level, and the
		// largest 2.5 budget, which a model with a lower ceiling refuses.
		{name: "xhigh", model: "gemini-3-pro-preview", effort: openresponses.ReasoningEffortXHigh, level: genai.ThinkingLevelHigh},
		{name: "xhigh on 2.5", model: "gemini-2.5-pro", effort: openresponses.ReasoningEffortXHigh, budget: genai.Ptr(int32(32768))},
		// xhigh is the model's own maximum budget, so 2.5 Flash gets the
		// most it takes rather than one it refuses.
		{name: "xhigh on 2.5 flash", model: "gemini-2.5-flash", effort: openresponses.ReasoningEffortXHigh, budget: genai.Ptr(int32(24576))},
		{name: "xhigh on 2.5 flash-lite", model: "publishers/google/models/gemini-2.5-flash-lite", effort: openresponses.ReasoningEffortXHigh, budget: genai.Ptr(int32(24576))},
		// A budget model the table does not know gets the lowest known
		// maximum.
		{name: "xhigh on unknown budget model", model: "projects/p/locations/l/endpoints/123", opt: ThinkingBudget, effort: openresponses.ReasoningEffortXHigh, budget: genai.Ptr(int32(24576))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := openresponses.ReasoningConfig{Effort: tc.effort}
			tcfg, err := encodeReasoning(r, tc.model, tc.opt)
			if tc.code != "" {
				wantErr(t, err, tc.code, "reasoning.effort")
				return
			}
			if err != nil {
				t.Fatalf("encodeReasoning: %v", err)
			}
			if tcfg.ThinkingLevel != tc.level {
				t.Errorf("level = %q, want %q", tcfg.ThinkingLevel, tc.level)
			}
			switch {
			case tc.budget == nil && tcfg.ThinkingBudget != nil:
				t.Errorf("budget = %d, want unset", *tcfg.ThinkingBudget)
			case tc.budget != nil && tcfg.ThinkingBudget == nil:
				t.Errorf("budget unset, want %d", *tc.budget)
			case tc.budget != nil && *tcfg.ThinkingBudget != *tc.budget:
				t.Errorf("budget = %d, want %d", *tcfg.ThinkingBudget, *tc.budget)
			}
			if tcfg.ThinkingLevel != "" && tcfg.ThinkingBudget != nil {
				t.Errorf("both level and budget set: %+v", tcfg)
			}
		})
	}
}

// TestEncodeReasoningEffortMax: Gemini has no setting above high, so
// openresponses-experimental.effort is ignored and reasoning.effort is
// mapped as if the member were absent (docs/extensions.md section 3).
func TestEncodeReasoningEffortMax(t *testing.T) {
	member := map[string]any{openresponses.MemberEffort: openresponses.EffortMax}

	tc, err := encodeReasoning(openresponses.ReasoningConfig{Extra: member}, "gemini-3-pro-preview", ThinkingAuto)
	if err != nil || tc != nil {
		t.Fatalf("member alone = %+v, %v; want no thinking config", tc, err)
	}

	tc, err = encodeReasoning(openresponses.ReasoningConfig{Effort: openresponses.ReasoningEffortHigh, Extra: member}, "gemini-3-pro-preview", ThinkingAuto)
	if err != nil || tc.ThinkingLevel != genai.ThinkingLevelHigh {
		t.Fatalf("high with member = %+v, %v", tc, err)
	}

	// A writer sets xhigh beside max, and xhigh is already Gemini's
	// highest setting.
	var r openresponses.ReasoningConfig
	r.SetExtendedEffort(openresponses.EffortMax)
	tc, err = encodeReasoning(r, "gemini-3-pro-preview", ThinkingAuto)
	if err != nil || tc.ThinkingLevel != genai.ThinkingLevelHigh {
		t.Fatalf("max = %+v, %v; want HIGH", tc, err)
	}
}

// A summary of thinking that was switched off is contradictory, and
// Gemini rejects the pair rather than picking one.
func TestEncodeReasoningNoneWithSummary(t *testing.T) {
	_, err := encodeReasoning(openresponses.ReasoningConfig{
		Effort:  openresponses.ReasoningEffortNone,
		Summary: openresponses.ReasoningSummaryAuto,
	}, "gemini-2.5-flash", ThinkingAuto)
	wantErr(t, err, openresponses.CodeInvalidValue, "reasoning.summary")
}

func TestEncodeConfigErrors(t *testing.T) {
	cases := []struct {
		name        string
		req         openresponses.Request
		code, param string
	}{
		{"parallel_tool_calls false", openresponses.Request{ParallelToolCalls: ptr(false)}, openresponses.CodeUnsupportedParameter, "parallel_tool_calls"},
		{"max_tool_calls", openresponses.Request{MaxToolCalls: ptr(2)}, openresponses.CodeUnsupportedParameter, "max_tool_calls"},
		{"safety_identifier", openresponses.Request{SafetyIdentifier: "u"}, openresponses.CodeUnsupportedParameter, "safety_identifier"},
		{"truncation auto", openresponses.Request{Truncation: openresponses.TruncationAuto}, openresponses.CodeUnsupportedParameter, "truncation"},
		{"verbosity", openresponses.Request{Text: openresponses.TextConfig{Verbosity: openresponses.VerbosityLow}}, openresponses.CodeUnsupportedParameter, "text.verbosity"},
		{"service_tier", openresponses.Request{ServiceTier: "gold"}, openresponses.CodeInvalidValue, "service_tier"},
		{"bad schema", openresponses.Request{Text: openresponses.TextConfig{Format: openresponses.JSONSchemaFormat("o", json.RawMessage(`{`), false)}}, openresponses.CodeInvalidValue, "text.format.schema"},
		{"format type", openresponses.Request{Text: openresponses.TextConfig{Format: &openresponses.TextFormat{Type: "yaml"}}}, openresponses.CodeInvalidValue, "text.format.type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := encodeRequest(tc.req, ThinkingAuto)
			wantErr(t, err, tc.code, tc.param)
		})
	}
}

func TestEncodeTools(t *testing.T) {
	_, cfg := encode(t, openresponses.Request{
		Tools: openresponses.Tools{
			&openresponses.UnknownTool{Type: "gemini.google_search", Raw: json.RawMessage(`{"type":"gemini.google_search","excludeDomains":["spam.example"]}`)},
			openresponses.NewFunctionTool("weather", "Look up weather", json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`)),
			&openresponses.UnknownTool{Type: "gemini.url_context"},
			openresponses.NewFunctionTool("time", "Current time", nil),
		},
	})
	if len(cfg.Tools) != 3 {
		t.Fatalf("got %d tools, want declarations + 2 server tools: %+v", len(cfg.Tools), cfg.Tools)
	}
	decls := cfg.Tools[0].FunctionDeclarations
	if len(decls) != 2 || decls[0].Name != "weather" || decls[1].Name != "time" {
		t.Fatalf("declarations = %+v", decls)
	}
	if schema, ok := decls[0].ParametersJsonSchema.(map[string]any); !ok || schema["type"] != "object" {
		t.Fatalf("parameters = %#v", decls[0].ParametersJsonSchema)
	}
	if decls[1].ParametersJsonSchema != nil {
		t.Fatalf("nil parameters should stay nil, got %#v", decls[1].ParametersJsonSchema)
	}
	if gs := cfg.Tools[1].GoogleSearch; gs == nil || !reflect.DeepEqual(gs.ExcludeDomains, []string{"spam.example"}) {
		t.Fatalf("google search = %+v", cfg.Tools[1])
	}
	if cfg.Tools[2].URLContext == nil {
		t.Fatalf("url context = %+v", cfg.Tools[2])
	}

	cases := []struct {
		name        string
		tool        openresponses.Tool
		code, param string
	}{
		{"foreign tool", &openresponses.UnknownTool{Type: "web_search", Raw: json.RawMessage(`{"type":"web_search"}`)}, openresponses.CodeUnsupportedParameter, "tools[0].type"},
		{"unknown gemini tool", &openresponses.UnknownTool{Type: "gemini.crystal_ball", Raw: json.RawMessage(`{"type":"gemini.crystal_ball"}`)}, openresponses.CodeInvalidValue, "tools[0].type"},
		{"bad parameters", openresponses.NewFunctionTool("f", "", json.RawMessage(`{`)), openresponses.CodeInvalidValue, "tools[0].parameters"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := encodeRequest(openresponses.Request{Tools: openresponses.Tools{tc.tool}}, ThinkingAuto)
			wantErr(t, err, tc.code, tc.param)
		})
	}
}

func TestEncodeToolChoice(t *testing.T) {
	cases := []struct {
		name   string
		choice openresponses.ToolChoice
		mode   genai.FunctionCallingConfigMode
		names  []string
	}{
		{"auto", openresponses.ToolChoice{Mode: openresponses.ToolChoiceAuto}, genai.FunctionCallingConfigModeAuto, nil},
		{"none", openresponses.ToolChoice{Mode: openresponses.ToolChoiceNone}, genai.FunctionCallingConfigModeNone, nil},
		{"required", openresponses.ToolChoice{Mode: openresponses.ToolChoiceRequired}, genai.FunctionCallingConfigModeAny, nil},
		{"function", openresponses.ToolChoiceFunction("weather"), genai.FunctionCallingConfigModeAny, []string{"weather"}},
		{"allowed", openresponses.ToolChoice{Allowed: &openresponses.AllowedTools{Mode: openresponses.ToolChoiceRequired, Tools: []openresponses.ToolReference{openresponses.FunctionReference("a"), openresponses.FunctionReference("b")}}}, genai.FunctionCallingConfigModeAny, []string{"a", "b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg := encode(t, openresponses.Request{ToolChoice: tc.choice})
			fcc := cfg.ToolConfig.FunctionCallingConfig
			if fcc.Mode != tc.mode || !reflect.DeepEqual(fcc.AllowedFunctionNames, tc.names) {
				t.Fatalf("config = %+v, want %s %v", fcc, tc.mode, tc.names)
			}
		})
	}
	_, _, err := encodeRequest(openresponses.Request{ToolChoice: openresponses.ToolChoice{Allowed: &openresponses.AllowedTools{
		Mode: openresponses.ToolChoiceAuto, Tools: []openresponses.ToolReference{{Type: "gemini.google_search"}},
	}}}, ThinkingAuto)
	wantErr(t, err, openresponses.CodeUnsupportedParameter, "tool_choice.tools[0].type")
}

// TestEncodePlaceholderSignature: Gemini 3 refuses a model step whose
// function call carries no thought signature, which is every step of a
// transcript another provider wrote. Such a step gets Google's
// placeholder on its first function call; a step that has a signature,
// and every step on a generation that does not validate, is left alone.
func TestEncodePlaceholderSignature(t *testing.T) {
	foreign := openresponses.Items{
		openresponses.UserText("weather in Oslo and Bergen?"),
		&openresponses.FunctionCall{CallID: "c1", Name: "weather", Arguments: `{"city":"Oslo"}`},
		&openresponses.FunctionCall{CallID: "c2", Name: "weather", Arguments: `{"city":"Bergen"}`},
		openresponses.NewFunctionCallOutput("c1", "rain"),
		openresponses.NewFunctionCallOutput("c2", "sun"),
	}
	contents, _ := encode(t, openresponses.Request{Model: "gemini-3-pro-preview", Input: foreign})
	model := contents[1]
	if got := string(model.Parts[0].ThoughtSignature); got != string(placeholderSignature) {
		t.Fatalf("first call signature = %q, want the placeholder", got)
	}
	if model.Parts[1].ThoughtSignature != nil {
		t.Fatalf("second call signature = %q, want none: only the first call of a step carries one", model.Parts[1].ThoughtSignature)
	}
	// On the wire it is the string Google documents.
	wire, err := json.Marshal(model.Parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		ThoughtSignature []byte `json:"thoughtSignature"`
	}
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	want, _ := base64.RawURLEncoding.DecodeString("skip_thought_signature_validator")
	if string(decoded.ThoughtSignature) != string(want) {
		t.Fatalf("wire signature decodes to %q, want the bytes of skip_thought_signature_validator", decoded.ThoughtSignature)
	}

	contents, _ = encode(t, openresponses.Request{Model: "gemini-2.5-pro", Input: foreign})
	if contents[1].Parts[0].ThoughtSignature != nil {
		t.Fatalf("2.5 signature = %q, want none", contents[1].Parts[0].ThoughtSignature)
	}

	own := openresponses.Items{
		openresponses.UserText("weather?"),
		geminiReasoning(base64.StdEncoding.EncodeToString([]byte("sig"))),
		&openresponses.FunctionCall{CallID: "c1", Name: "weather", Arguments: `{}`},
	}
	contents, _ = encode(t, openresponses.Request{Model: "gemini-3-pro-preview", Input: own})
	if got := string(contents[1].Parts[0].ThoughtSignature); got != "sig" {
		t.Fatalf("own signature = %q, want sig", got)
	}
}

// TestEncodeUnstampedClaudeReasoning: a Claude thinking signature is
// padded standard base64, so an unstamped Claude item looks like
// Gemini's. It is left out, and the step it led gets the placeholder on
// a Gemini 3 model rather than Claude's bytes.
func TestEncodeUnstampedClaudeReasoning(t *testing.T) {
	claude := base64.StdEncoding.EncodeToString([]byte("\x08\x04\x12\xa9\x08\n\x10claude-protobuf-signature-bytes"))
	items := openresponses.Items{
		openresponses.UserText("weather?"),
		&openresponses.ReasoningItem{EncryptedContent: claude, Summary: openresponses.Contents{&openresponses.SummaryText{Text: "claude thinking"}}},
		&openresponses.FunctionCall{CallID: "toolu_1", Name: "weather", Arguments: `{}`},
	}
	contents, _ := encode(t, openresponses.Request{Model: "gemini-3-pro-preview", Input: items})
	for _, p := range contents[1].Parts {
		if p.FunctionCall != nil && string(p.ThoughtSignature) != string(placeholderSignature) {
			t.Errorf("call signature = %q, want the placeholder", p.ThoughtSignature)
		}
		if p.Thought {
			t.Errorf("unattributed summary sent as a Gemini thought: %q", p.Text)
		}
	}
}

// TestPlaceholderFollowsModel: the placeholder depends on the model's
// generation, not on the encoding WithThinking fixes.
func TestPlaceholderFollowsModel(t *testing.T) {
	items := openresponses.Items{
		openresponses.UserText("weather?"),
		&openresponses.FunctionCall{CallID: "c1", Name: "weather", Arguments: `{}`},
		openresponses.NewFunctionCallOutput("c1", "rain"),
	}
	contents, _, err := encodeRequest(openresponses.Request{Model: "gemini-3-pro-preview", Input: items}, ThinkingBudget)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents[1].Parts[0].ThoughtSignature) != string(placeholderSignature) {
		t.Fatalf("signature = %q, want the placeholder on a Gemini 3 model whatever the encoding", contents[1].Parts[0].ThoughtSignature)
	}
	contents, _, err = encodeRequest(openresponses.Request{Model: "gemini-2.5-pro", Input: items}, ThinkingLevel)
	if err != nil {
		t.Fatal(err)
	}
	if contents[1].Parts[0].ThoughtSignature != nil {
		t.Fatalf("signature = %q, want none on Gemini 2.5 whatever the encoding", contents[1].Parts[0].ThoughtSignature)
	}
}

// TestPlaceholderOnUnsignedFirstCall: Gemini 3 checks the first function
// call of a step for a signature, so a signature elsewhere in the step,
// here on text a Gemini turn ended with, does not cover a call another
// provider made after it.
func TestPlaceholderOnUnsignedFirstCall(t *testing.T) {
	items := openresponses.Items{
		openresponses.UserText("go"),
		geminiReasoning(base64.StdEncoding.EncodeToString([]byte("sig"))),
		openresponses.AssistantText("Partial answer"),
		&openresponses.FunctionCall{CallID: "toolu_1", Name: "f", Arguments: `{}`},
		openresponses.NewFunctionCallOutput("toolu_1", "ok"),
	}
	contents, _ := encode(t, openresponses.Request{Model: "gemini-3-pro-preview", Input: items})
	parts := contents[1].Parts
	if len(parts) != 2 || string(parts[0].ThoughtSignature) != "sig" {
		t.Fatalf("parts = %+v, want the text with Gemini's signature then the call", parts)
	}
	if string(parts[1].ThoughtSignature) != string(placeholderSignature) {
		t.Fatalf("call signature = %q, want the placeholder", parts[1].ThoughtSignature)
	}
}

// TestEncodeForeignSlug pins docs/extensions.md section 1.6: an item or
// content part another issuer stamped is left out, wherever it sits, and
// the request is sent without it rather than refused. Each record here
// is stamped by the issuer its slug names. The
// history is Claude's, with a redacted thinking block and a server tool
// call, as a conversation that moves to Gemini carries it.
func TestEncodeForeignSlug(t *testing.T) {
	item := func(typ string) *openresponses.UnknownItem {
		return &openresponses.UnknownItem{Type: typ, Raw: json.RawMessage(`{"type":"` + typ + `","block":{"type":"x"},"openresponses-experimental.issuer":"` + openresponses.TypeSlug(typ) + `"}`)}
	}
	part := func(typ string) *openresponses.UnknownContent {
		return &openresponses.UnknownContent{Type: typ, Raw: json.RawMessage(`{"type":"` + typ + `","block":{"type":"x"},"openresponses-experimental.issuer":"` + openresponses.TypeSlug(typ) + `"}`)}
	}
	contents, cfg, err := encodeRequest(openresponses.Request{Model: "gemini-3-pro", Input: openresponses.Items{
		&openresponses.Message{Role: openresponses.RoleSystem, Content: openresponses.Contents{part("anthropic.tool_reference")}},
		openresponses.UserMessage(&openresponses.InputText{Text: "Run it"}, part("anthropic.tool_reference")),
		item("claudecli.session"),
		item("anthropic.redacted_thinking"),
		item("anthropic.server_tool_use"),
		&openresponses.FunctionCall{CallID: "c1", Name: "run", Arguments: `{}`},
		item("chatcompletions.note"),
		item("claudecli.rate_limit"),
		&openresponses.FunctionCallOutput{CallID: "c1", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{
			&openresponses.InputText{Text: "1"}, part("anthropic.tool_reference"),
		}}},
		openresponses.UserMessage(part("chatcompletions.thing")),
		openresponses.UserMessage(part("claudecli.thing")),
		openresponses.AssistantText("Done"),
		item("claudecli.compact_boundary"),
	}}, ThinkingAuto)
	if err != nil {
		t.Fatalf("encodeRequest: %v", err)
	}
	if cfg.SystemInstruction != nil {
		t.Fatalf("system instruction = %+v, want none", cfg.SystemInstruction)
	}
	var got []string
	for _, c := range contents {
		for _, p := range c.Parts {
			switch {
			case p.Text != "":
				got = append(got, c.Role+" text "+p.Text)
			case p.FunctionCall != nil:
				got = append(got, c.Role+" call "+p.FunctionCall.Name)
			case p.FunctionResponse != nil:
				got = append(got, fmt.Sprintf("%s response %v %d", c.Role, p.FunctionResponse.Response["output"], len(p.FunctionResponse.Parts)))
			default:
				got = append(got, fmt.Sprintf("%s other %+v", c.Role, p))
			}
		}
	}
	want := []string{"user text Run it", "model call run", "user response 1 0", "model text Done"}
	if !slices.Equal(got, want) {
		t.Fatalf("contents = %q, want %q", got, want)
	}
}

// TestEncodeSidecarMedia pins docs/extensions.md section 1.7: a sidecar:
// reference in any media field is refused, naming the field, and never
// sent as a file URI for Gemini to fetch.
func TestEncodeSidecarMedia(t *testing.T) {
	const ref = "sidecar:sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	call := &openresponses.FunctionCall{CallID: "c", Name: "shot"}
	output := func(c openresponses.Content) openresponses.Items {
		return openresponses.Items{call, &openresponses.FunctionCallOutput{CallID: "c", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{c}}}}
	}
	user := func(c openresponses.Content) openresponses.Items {
		return openresponses.Items{openresponses.UserMessage(c)}
	}
	cases := []struct {
		name  string
		input openresponses.Items
		param string
	}{
		{"image_url", user(&openresponses.InputImage{ImageURL: ref}), "input[0].content[0].image_url"},
		{"file_url", user(&openresponses.InputFile{Filename: "a.pdf", FileURL: ref}), "input[0].content[0].file_url"},
		{"file_data", user(&openresponses.InputFile{Filename: "a.pdf", FileData: ref}), "input[0].content[0].file_data"},
		{"video_url", user(&openresponses.InputVideo{VideoURL: ref}), "input[0].content[0].video_url"},
		{"upper-case scheme", user(&openresponses.InputImage{ImageURL: "Sidecar:sha256:00"}), "input[0].content[0].image_url"},
		{"padded image_url", user(&openresponses.InputImage{ImageURL: " \t" + ref + "\n"}), "input[0].content[0].image_url"},
		{"padded file_data", user(&openresponses.InputFile{Filename: "a.pdf", FileData: " " + ref}), "input[0].content[0].file_data"},
		{"tool output image", output(&openresponses.InputImage{ImageURL: ref}), "input[1].output[0].image_url"},
		{"tool output file", output(&openresponses.InputFile{Filename: "a.pdf", FileData: ref}), "input[1].output[0].file_data"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := encodeRequest(openresponses.Request{Input: tc.input}, ThinkingAuto)
			wantErr(t, err, openresponses.CodeInvalidValue, tc.param)
			var oerr *openresponses.Error
			if errorsAs(err, &oerr); oerr.Type != openresponses.ErrorTypeInvalidRequest || !strings.Contains(oerr.Message, "sidecar: reference") {
				t.Fatalf("err = %s %q, want invalid_request naming the sidecar: reference", oerr.Type, oerr.Message)
			}
		})
	}
}

// TestEncodeIssuerRule pins the issuer rule of docs/extensions.md section
// 1.6: a record this adapter stamped is sent, another issuer's stamp is
// left out even under gemini., and an unstamped record under a slug that
// is neither gemini. nor the shared one is refused, naming its type.
func TestEncodeIssuerRule(t *testing.T) {
	const code = `"type":"gemini.executable_code","part":{"executableCode":{"language":"PYTHON","code":"print(1)"}}`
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
	call := &openresponses.FunctionCall{CallID: "c1", Name: "run", Arguments: `{}`}
	output := func(c openresponses.Content) openresponses.Item {
		return &openresponses.FunctionCallOutput{CallID: "c1", Output: openresponses.FunctionCallOutputData{Parts: openresponses.Contents{&openresponses.InputText{Text: "1"}, c}}}
	}
	cases := []struct {
		name  string
		input openresponses.Items
		sent  bool   // the executable code part reaches the request
		param string // refused naming this param, when set
	}{
		{"own stamp", openresponses.Items{item("gemini.executable_code", code+`,"openresponses-experimental.issuer":"gemini"`)}, true, ""},
		{"own unstamped slug", openresponses.Items{item("gemini.executable_code", code)}, true, ""},
		{"another issuer's stamp under gemini.", openresponses.Items{item("gemini.executable_code", code+`,"openresponses-experimental.issuer":"anthropic"`)}, false, ""},
		{"another issuer's item", openresponses.Items{item("claudecli.session", `"type":"claudecli.session","openresponses-experimental.issuer":"claudecli"`)}, false, ""},
		{"unstamped foreign item", openresponses.Items{item("claudecli.session", `"type":"claudecli.session"`)}, false, "input[1].type"},
		{"unstamped item under an unknown slug", openresponses.Items{item("acme.note", `"type":"acme.note"`)}, false, "input[1].type"},
		{"unstamped foreign part", openresponses.Items{openresponses.UserMessage(&openresponses.InputText{Text: "x"}, part("anthropic.tool_reference", ""))}, false, "input[1].content[1].type"},
		{"another issuer's part", openresponses.Items{openresponses.UserMessage(&openresponses.InputText{Text: "x"}, part("anthropic.tool_reference", "anthropic"))}, false, ""},
		{"unstamped foreign output part", openresponses.Items{call, output(part("anthropic.tool_reference", ""))}, false, "input[2].output[1].type"},
		{"another issuer's output part", openresponses.Items{call, output(part("anthropic.tool_reference", "anthropic"))}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := append(openresponses.Items{openresponses.UserText("hi")}, tc.input...)
			input = append(input, openresponses.UserText("bye"))
			contents, _, err := encodeInput(input)
			if tc.param != "" {
				wantErr(t, err, openresponses.CodeUnsupportedParameter, tc.param)
				return
			}
			if err != nil {
				t.Fatalf("encodeInput: %v", err)
			}
			var sent bool
			for _, c := range contents {
				for _, p := range c.Parts {
					sent = sent || p.ExecutableCode != nil
				}
			}
			if sent != tc.sent {
				t.Fatalf("executable code sent %v, want %v", sent, tc.sent)
			}
		})
	}
}
