package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ChristopherDavenport/openresponses"
	"github.com/ChristopherDavenport/openresponses/streamtest"
	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// newAdapter returns an adapter whose client talks to handler over an
// in-process server, without the SDK's retries.
func newAdapter(t *testing.T, handler http.Handler, opts ...Option) *Adapter {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := sdk.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0))
	return New(client.Messages, opts...)
}

// sse serves each event, the event name taken from its type field, the
// way the Messages API streams.
func sse(events ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, events...)
	})
}

func writeSSE(w http.ResponseWriter, events ...string) {
	for _, ev := range events {
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(ev), &head)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, ev)
	}
}

func apiError(status int, body string, headers map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
}

func run(t *testing.T, req openresponses.Request, events ...string) *streamtest.Sink {
	t.Helper()
	sink, err := streamtest.Run(context.Background(), newAdapter(t, sse(events...)), req)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	return sink
}

func hello() openresponses.Request {
	return openresponses.Request{Model: "claude-opus-5", Input: openresponses.Items{openresponses.UserText("Hi")}}
}

const (
	msgStart  = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-20260401","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":4,"cache_creation_input_tokens":2}}}`
	textStart = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	textStop  = `{"type":"content_block_stop","index":0}`
	endTurn   = `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5,"output_tokens_details":{"thinking_tokens":2}}}`
	msgStop   = `{"type":"message_stop"}`
)

func textDelta(index int, text string) string {
	return fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%q}}`, index, text)
}

func TestStreamText(t *testing.T) {
	sink := run(t, hello(), msgStart, textStart, textDelta(0, "Hel"), textDelta(0, "lo"), textStop, endTurn, msgStop)
	resp := sink.Response()
	if resp.Status != openresponses.ResponseStatusCompleted || resp.OutputText() != "Hello" || len(resp.Output) != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Model != "claude-opus-5-20260401" {
		t.Fatalf("model = %q, want the served version", resp.Model)
	}
	u := resp.Usage
	if u == nil || u.InputTokens != 16 || u.InputTokensDetails.CachedTokens != 4 || u.OutputTokens != 5 || u.OutputTokensDetails.ReasoningTokens != 2 || u.TotalTokens != 21 {
		t.Fatalf("usage = %+v", u)
	}
	var deltas []string
	for _, ev := range sink.Events() {
		if d, ok := ev.(*openresponses.OutputTextDeltaEvent); ok {
			deltas = append(deltas, d.Delta)
		}
	}
	if strings.Join(deltas, "|") != "Hel|lo" {
		t.Fatalf("deltas = %q", deltas)
	}
}

func TestCreate(t *testing.T) {
	resp, err := newAdapter(t, sse(msgStart, textStart, textDelta(0, "Hello"), textStop, endTurn, msgStop)).Create(context.Background(), hello())
	if err != nil {
		t.Fatal(err)
	}
	if resp.OutputText() != "Hello" || resp.Status != openresponses.ResponseStatusCompleted {
		t.Fatalf("resp = %+v", resp)
	}
}

func TestStreamServiceTier(t *testing.T) {
	cases := []struct {
		name     string
		req      openresponses.ServiceTier
		upstream string // usage.service_tier on message_start; empty omits it
		want     openresponses.ServiceTier
	}{
		{"standard", openresponses.ServiceTierAuto, "standard", openresponses.ServiceTierDefault},
		{"priority", openresponses.ServiceTierAuto, "priority", openresponses.ServiceTierPriority},
		{"no request tier", "", "priority", openresponses.ServiceTierPriority},
		{"batch keeps the request", openresponses.ServiceTierAuto, "batch", openresponses.ServiceTierAuto},
		{"absent keeps the request", openresponses.ServiceTierAuto, "", openresponses.ServiceTierAuto},
		{"absent with no request tier", "", "", openresponses.ServiceTierDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := hello()
			req.ServiceTier = tc.req
			sink := run(t, req, withTier(msgStart, tc.upstream), textStart, textDelta(0, "Hi"), textStop, endTurn, msgStop)
			created := sink.Events()[0].(*openresponses.ResponseCreatedEvent)
			if got := created.Response.ServiceTier; got != tc.want {
				t.Errorf("response.created service_tier = %q, want %q", got, tc.want)
			}
			if got := sink.Response().ServiceTier; got != tc.want {
				t.Errorf("terminal service_tier = %q, want %q", got, tc.want)
			}
		})
	}
}

// withTier adds usage.service_tier to a message_start event; an empty
// tier leaves it absent.
func withTier(start, tier string) string {
	if tier == "" {
		return start
	}
	return strings.Replace(start, `"usage":{`, `"usage":{"service_tier":"`+tier+`",`, 1)
}

func TestStreamToolUse(t *testing.T) {
	sink := run(t, hello(), msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"Oslo\"}"}}`,
		textStop,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_2","name":"ping","input":{}}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":9}}`, msgStop)
	calls := sink.Response().FunctionCalls()
	if len(calls) != 2 || calls[0].CallID != "toolu_1" || calls[0].Name != "weather" || calls[0].Arguments != `{"city":"Oslo"}` {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[1].CallID != "toolu_2" || calls[1].Arguments != "{}" {
		t.Fatalf("empty call = %+v", calls[1])
	}
	var deltas []string
	for _, ev := range sink.Events() {
		if d, ok := ev.(*openresponses.FunctionCallArgumentsDeltaEvent); ok {
			deltas = append(deltas, d.Delta)
		}
	}
	if len(deltas) != 3 {
		t.Fatalf("argument deltas = %q", deltas)
	}
}

func TestThinkingRoundTrip(t *testing.T) {
	sink := run(t, hello(), msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me "}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think."}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2lnbmF0dXJl"}}`,
		textStop,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"f","input":{}}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":9}}`, msgStop)
	out := sink.Response().Output
	if len(out) != 2 {
		t.Fatalf("output = %d items", len(out))
	}
	rs, ok := out[0].(*openresponses.ReasoningItem)
	if !ok || rs.Summary.Text() != "Let me think." || rs.EncryptedContent != "c2lnbmF0dXJl" {
		t.Fatalf("reasoning = %+v", out[0])
	}
	if rs.Issuer() != "anthropic" {
		t.Fatalf("issuer = %q, want anthropic", rs.Issuer())
	}
	for _, ev := range sink.Events() {
		if added, ok := ev.(*openresponses.OutputItemAddedEvent); ok && added.OutputIndex == 0 {
			data, err := json.Marshal(added)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), `"openresponses-experimental.issuer":"anthropic"`) {
				t.Fatalf("output_item.added = %s, want the issuer", data)
			}
		}
	}
	messages, _, _, err := encodeInput(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || len(messageContent(messages[0])) != 2 {
		t.Fatalf("messages = %+v", messages)
	}
	th := messageContent(messages[0])[0].OfThinking
	if th == nil || th.Thinking != "Let me think." || th.Signature != "c2lnbmF0dXJl" {
		t.Fatalf("thinking block = %+v", messageContent(messages[0])[0])
	}
	if messageContent(messages[0])[1].OfToolUse == nil {
		t.Fatalf("tool use = %+v", messageContent(messages[0])[1])
	}
}

func TestStreamExtensionBlocks(t *testing.T) {
	sink := run(t, hello(), msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque"}}`,
		textStop,
		`{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"go\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://go.dev","title":"Go"}]}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`,
		textDelta(3, "Go is a language."),
		`{"type":"content_block_stop","index":3}`,
		endTurn, msgStop)
	out := sink.Response().Output
	var types []string
	for _, item := range out {
		types = append(types, item.ItemType())
	}
	if strings.Join(types, ",") != "anthropic.redacted_thinking,anthropic.server_tool_use,anthropic.web_search_tool_result,message" {
		t.Fatalf("items = %v", types)
	}
	// Every anthropic.* item is this adapter's own record, stamped as
	// docs/extensions.md section 1.6 says.
	for _, item := range out[:3] {
		if got := openresponses.ItemIssuer(item); got != issuer {
			t.Fatalf("%s issuer = %q, want %q", item.ItemType(), got, issuer)
		}
	}
	if got := openresponses.ItemIssuer(out[3]); got != "" {
		t.Fatalf("message issuer = %q, want none", got)
	}
	var wire struct {
		Block map[string]any `json:"block"`
	}
	if err := json.Unmarshal(out[1].(*openresponses.UnknownItem).Raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Block["type"] != "server_tool_use" || wire.Block["input"].(map[string]any)["query"] != "go" {
		t.Fatalf("server_tool_use block = %v, want the input from the deltas", wire.Block)
	}

	// The whole output replays as one assistant message in the API's own
	// block shapes.
	messages, _, _, err := encodeInput(out)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	var replayed []map[string]any
	if err := json.Unmarshal(data, &replayed); err != nil {
		t.Fatal(err)
	}
	blocks := replayed[0]["content"].([]any)
	if len(replayed) != 1 || replayed[0]["role"] != "assistant" || len(blocks) != 4 {
		t.Fatalf("replayed = %s", data)
	}
	if b := blocks[0].(map[string]any); b["type"] != "redacted_thinking" || b["data"] != "opaque" {
		t.Fatalf("redacted thinking = %v", b)
	}
	if b := blocks[2].(map[string]any); b["type"] != "web_search_tool_result" || b["tool_use_id"] != "srvtoolu_1" {
		t.Fatalf("tool result = %v", b)
	}
}

func TestStreamCitations(t *testing.T) {
	sink := run(t, hello(), msgStart,
		textStart, textDelta(0, "Café: "), textStop,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		textDelta(1, "nice place"),
		`{"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"https://example.com/a","title":"A","cited_text":"nice place","encrypted_index":"x"}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"char_location","document_index":0,"document_title":"Doc","cited_text":"nice place","start_char_index":3,"end_char_index":13}}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		textDelta(2, "."),
		`{"type":"content_block_stop","index":2}`,
		endTurn, msgStop)
	out := sink.Response().Output
	if len(out) != 1 {
		t.Fatalf("text blocks should merge into one message, got %d items", len(out))
	}
	text := out[0].(*openresponses.Message).Content[0].(*openresponses.OutputText)
	if text.Text != "Café: nice place." || len(text.Annotations) != 2 {
		t.Fatalf("text = %q annotations = %d", text.Text, len(text.Annotations))
	}
	url, ok := text.Annotations[0].(*openresponses.URLCitation)
	if !ok || url.URL != "https://example.com/a" || url.Title != "A" || url.StartIndex != 6 || url.EndIndex != 16 {
		t.Fatalf("url citation = %+v", text.Annotations[0])
	}
	if runes := []rune(text.Text); string(runes[6:16]) != "nice place" {
		t.Fatalf("offsets select %q", string(runes[6:16]))
	}
	other, ok := text.Annotations[1].(*openresponses.UnknownAnnotation)
	if !ok || other.Type != "anthropic.char_location" || !strings.Contains(string(other.Raw), `"document_title":"Doc"`) {
		t.Fatalf("document citation = %+v", text.Annotations[1])
	}
	if got := openresponses.AnnotationIssuer(other); got != issuer {
		t.Fatalf("document citation issuer = %q, want %q", got, issuer)
	}
	if got := openresponses.AnnotationIssuer(url); got != "" {
		t.Fatalf("url citation issuer = %q, want none", got)
	}
}

func TestStreamStopReasons(t *testing.T) {
	sink := run(t, hello(), msgStart, textStart, textDelta(0, "Once upon"), textStop,
		`{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":5}}`, msgStop)
	resp := sink.Response()
	if resp.Status != openresponses.ResponseStatusIncomplete || resp.IncompleteDetails.Reason != openresponses.IncompleteReasonMaxOutputTokens {
		t.Fatalf("max_tokens = %+v", resp.IncompleteDetails)
	}
	if msg := resp.Output[0].(*openresponses.Message); msg.Status != openresponses.StatusIncomplete {
		t.Fatalf("message = %+v", msg)
	}

	// A refusal is a content filter: incomplete, with Claude's
	// explanation as the refusal part and its category under the slug.
	sink = run(t, hello(), msgStart, textStart, textDelta(0, "Sure, "), textStop,
		`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_sequence":null,"stop_details":{"type":"refusal","category":"cyber","explanation":"No."}},"usage":{"output_tokens":1}}`, msgStop)
	resp = sink.Response()
	msg := resp.Output[0].(*openresponses.Message)
	if resp.Status != openresponses.ResponseStatusIncomplete || resp.IncompleteDetails.Reason != openresponses.IncompleteReasonContentFilter || len(msg.Content) != 2 {
		t.Fatalf("refusal = %+v %+v", resp.Status, resp.IncompleteDetails)
	}
	if r, ok := msg.Content[1].(*openresponses.Refusal); !ok || r.Refusal != "No." {
		t.Fatalf("refusal part = %+v", msg.Content[1])
	}
	var incomplete *openresponses.ResponseIncompleteEvent
	for _, ev := range sink.Events() {
		if e, ok := ev.(*openresponses.ResponseIncompleteEvent); ok {
			incomplete = e
		}
	}
	data, err := json.Marshal(incomplete)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"anthropic.refusal_category":"cyber"`) {
		t.Fatalf("response.incomplete = %s", data)
	}

	// Without an explanation the adapter writes no refusal text.
	sink = run(t, hello(), msgStart,
		`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_sequence":null,"stop_details":{"type":"refusal","category":null,"explanation":null}},"usage":{"output_tokens":1}}`, msgStop)
	resp = sink.Response()
	if resp.Status != openresponses.ResponseStatusIncomplete || len(resp.Output) != 0 || resp.IncompleteDetails.Extra[refusalCategoryMember] != nil {
		t.Fatalf("refusal without explanation = %+v %+v", resp.Output, resp.IncompleteDetails)
	}

	_, err = streamtest.Run(context.Background(), newAdapter(t, sse(msgStart, textStart, textDelta(0, "x"), textStop)), hello())
	wantErr(t, err, "truncated_stream", "")
}

// doneStatus returns the status output_item.done carried for the item
// at index.
func doneStatus(t *testing.T, sink *streamtest.Sink, index int) openresponses.Status {
	t.Helper()
	for _, ev := range sink.Events() {
		if d, ok := ev.(*openresponses.OutputItemDoneEvent); ok && d.OutputIndex == index {
			switch v := d.Item.(type) {
			case *openresponses.FunctionCall:
				return v.Status
			case *openresponses.ReasoningItem:
				return v.Status
			case *openresponses.Message:
				return v.Status
			}
		}
	}
	t.Fatalf("no output_item.done for index %d", index)
	return ""
}

// TestStreamCutOffBlocks covers a tool_use or thinking block cut off by
// the token limit. Claude sends its content_block_stop before the
// message_delta that says why, so the item has to stay open until then.
func TestStreamCutOffBlocks(t *testing.T) {
	maxTokens := `{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":5}}`
	toolUse := `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`
	partial := `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"Os"}}`

	sink := run(t, hello(), msgStart, toolUse, partial, textStop, maxTokens, msgStop)
	resp := sink.Response()
	if resp.Status != openresponses.ResponseStatusIncomplete || resp.IncompleteDetails.Reason != openresponses.IncompleteReasonMaxOutputTokens {
		t.Fatalf("resp = %+v %+v", resp.Status, resp.IncompleteDetails)
	}
	call := resp.Output[0].(*openresponses.FunctionCall)
	if call.Status != openresponses.StatusIncomplete || call.Arguments != `{"city":"Os` {
		t.Fatalf("call = %+v", call)
	}
	if st := doneStatus(t, sink, 0); st != openresponses.StatusIncomplete {
		t.Fatalf("output_item.done status = %q", st)
	}

	sink = run(t, hello(), msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me"}}`,
		textStop, maxTokens, msgStop)
	resp = sink.Response()
	if rs := resp.Output[0].(*openresponses.ReasoningItem); resp.Status != openresponses.ResponseStatusIncomplete || rs.Status != openresponses.StatusIncomplete {
		t.Fatalf("reasoning = %+v in %s response", rs, resp.Status)
	}
	if st := doneStatus(t, sink, 0); st != openresponses.StatusIncomplete {
		t.Fatalf("output_item.done status = %q", st)
	}

	// Only the block the limit cut off is incomplete.
	sink = run(t, hello(), msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Hmm."}}`,
		textStop,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`,
		`{"type":"content_block_stop","index":1}`,
		maxTokens, msgStop)
	out := sink.Response().Output
	if rs := out[0].(*openresponses.ReasoningItem); rs.Status != openresponses.StatusCompleted || doneStatus(t, sink, 0) != openresponses.StatusCompleted {
		t.Fatalf("reasoning before the cut = %+v", rs)
	}
	if call := out[1].(*openresponses.FunctionCall); call.Status != openresponses.StatusIncomplete || call.Arguments != "{}" || doneStatus(t, sink, 1) != openresponses.StatusIncomplete {
		t.Fatalf("call = %+v", call)
	}

	// A call that ends the turn normally is completed.
	sink = run(t, hello(), msgStart, toolUse,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"Oslo\"}"}}`,
		textStop,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":9}}`, msgStop)
	resp = sink.Response()
	if call := resp.Output[0].(*openresponses.FunctionCall); resp.Status != openresponses.ResponseStatusCompleted || call.Status != openresponses.StatusCompleted {
		t.Fatalf("call = %+v in %s response", call, resp.Status)
	}
	if st := doneStatus(t, sink, 0); st != openresponses.StatusCompleted {
		t.Fatalf("output_item.done status = %q", st)
	}
}

func TestPauseTurnContinues(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			writeSSE(w, withTier(msgStart, "standard"),
				`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"go"}}}`,
				textStop,
				`{"type":"message_delta","delta":{"stop_reason":"pause_turn","stop_sequence":null},"usage":{"output_tokens":3}}`, msgStop)
			return
		}
		writeSSE(w, withTier(msgStart, "priority"), textStart, textDelta(0, "Done."), textStop, endTurn, msgStop)
	})
	sink, err := streamtest.Run(context.Background(), newAdapter(t, h), hello())
	if err != nil {
		t.Fatal(err)
	}
	resp := sink.Response()
	if len(bodies) != 2 {
		t.Fatalf("got %d requests, want 2", len(bodies))
	}
	messages := bodies[1]["messages"].([]any)
	last := messages[len(messages)-1].(map[string]any)
	block := last["content"].([]any)[0].(map[string]any)
	if last["role"] != "assistant" || block["type"] != "server_tool_use" || block["id"] != "srvtoolu_1" {
		t.Fatalf("second request should replay the paused turn, got %v", last)
	}
	if resp.Status != openresponses.ResponseStatusCompleted || len(resp.Output) != 2 || resp.OutputText() != "Done." {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Usage.OutputTokens != 8 || resp.Usage.InputTokens != 32 {
		t.Fatalf("usage should sum both turns: %+v", resp.Usage)
	}
	if resp.ServiceTier != openresponses.ServiceTierPriority {
		t.Fatalf("service_tier = %q, want the last turn's", resp.ServiceTier)
	}
}

// pausedStream is one Messages stream that Claude pauses after a server
// tool call.
func pausedStream(id string) []string {
	return []string{msgStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"` + id + `","name":"web_search","input":{}}}`,
		textStop,
		`{"type":"message_delta","delta":{"stop_reason":"pause_turn","stop_sequence":null},"usage":{"output_tokens":3}}`, msgStop}
}

// TestPauseTurnLimit: a turn still paused when the continuations run
// out ends the response incomplete (PLAN rule 11), with what the turns
// produced and the stop reason under the adapter's slug; zero
// continuations never resume.
func TestPauseTurnLimit(t *testing.T) {
	check := func(t *testing.T, r *openresponses.Response, items int) {
		t.Helper()
		if r.Status != openresponses.ResponseStatusIncomplete || r.IncompleteDetails == nil ||
			r.IncompleteDetails.Reason != openresponses.IncompleteReasonMaxOutputTokens {
			t.Fatalf("resp = %s %+v, want incomplete max_output_tokens", r.Status, r.IncompleteDetails)
		}
		if got := r.IncompleteDetails.Extra["anthropic.stop_reason"]; got != "pause_turn" {
			t.Fatalf("incomplete_details = %+v, want anthropic.stop_reason pause_turn", r.IncompleteDetails)
		}
		if len(r.Output) != items {
			t.Fatalf("output = %d items, want %d", len(r.Output), items)
		}
	}

	t.Run("zero", func(t *testing.T) {
		sink, err := streamtest.Run(context.Background(), newAdapter(t, sse(pausedStream("srvtoolu_1")...), WithContinuations(0)), hello())
		if err != nil {
			t.Fatal(err)
		}
		check(t, sink.Response(), 1)
	})

	t.Run("limit", func(t *testing.T) {
		var mu sync.Mutex
		var turns int
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			turns++
			n := turns
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			writeSSE(w, pausedStream(fmt.Sprintf("srvtoolu_%d", n))...)
		})
		sink, err := streamtest.Run(context.Background(), newAdapter(t, h, WithContinuations(1)), hello())
		if err != nil {
			t.Fatal(err)
		}
		if turns != 2 {
			t.Fatalf("turns = %d, want 2", turns)
		}
		check(t, sink.Response(), 2)
		if u := sink.Response().Usage; u == nil || u.OutputTokens != 6 {
			t.Fatalf("usage = %+v, want both turns", u)
		}
	})

	t.Run("create", func(t *testing.T) {
		resp, err := newAdapter(t, sse(pausedStream("srvtoolu_1")...), WithContinuations(0)).Create(context.Background(), hello())
		if err != nil {
			t.Fatal(err)
		}
		check(t, resp, 1)
	})
}

func TestMapError(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		headers map[string]string
		typ     openresponses.ErrorType
		code    string
		message string
		retry   string
	}{
		{"rate limited", 429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, map[string]string{"Retry-After": "9", "anthropic-ratelimit-requests-remaining": "0", "request-id": "req_1"}, openresponses.ErrorTypeTooManyRequests, "rate_limit_error", "slow down", "9"},
		{"invalid", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`, nil, openresponses.ErrorTypeInvalidRequest, "invalid_request_error", "bad", ""},
		{"authentication", 401, `{"type":"error","error":{"type":"authentication_error","message":"key"}}`, nil, openresponses.ErrorTypeInvalidRequest, "authentication_error", "key", ""},
		{"not found", 404, `{"type":"error","error":{"type":"not_found_error","message":"no model"}}`, nil, openresponses.ErrorTypeNotFound, "not_found_error", "no model", ""},
		{"overloaded", 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, nil, openresponses.ErrorTypeServerError, "overloaded_error", "busy", ""},
		{"permission", 403, `{"type":"error","error":{"type":"permission_error","message":"no access"}}`, nil, openresponses.ErrorTypeInvalidRequest, "permission_error", "no access", ""},
		{"unknown type", 503, `{"type":"error","error":{"type":"new_error","message":"down"}}`, nil, openresponses.ErrorTypeServerError, "new_error", "down", ""},
		{"context overflow", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 215000 tokens > 200000 maximum"}}`, nil, openresponses.ErrorTypeInvalidRequest, openresponses.CodeContextLengthExceeded, "prompt is too long: 215000 tokens > 200000 maximum", ""},
		// docs/extensions.md section 6: Claude's billing_error is the
		// shared insufficient_quota, and so is a 402 from a proxy with no
		// Claude error type. The status stays 402.
		{"billing", 402, `{"type":"error","error":{"type":"billing_error","message":"Your credit balance is too low to access the Anthropic API."}}`, nil, openresponses.ErrorTypeInvalidRequest, openresponses.CodeInsufficientQuota, "Your credit balance is too low to access the Anthropic API.", ""},
		// In practice Claude refuses a low balance with a 400
		// invalid_request_error, told apart by its message.
		{"credit too low", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits."}}`, nil, openresponses.ErrorTypeInvalidRequest, openresponses.CodeInsufficientQuota, "Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits.", ""},
		{"usage limits", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"You have reached your specified API usage limits. You will regain access on 2026-12-01 at 00:00 UTC."}}`, nil, openresponses.ErrorTypeInvalidRequest, openresponses.CodeInsufficientQuota, "You have reached your specified API usage limits. You will regain access on 2026-12-01 at 00:00 UTC.", ""},
		{"proxy 402", 402, `{"error":{"message":"out of credit"}}`, nil, openresponses.ErrorTypeInvalidRequest, openresponses.CodeInsufficientQuota, "out of credit", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := streamtest.Run(context.Background(), newAdapter(t, apiError(tc.status, tc.body, tc.headers)), hello())
			var oerr *openresponses.Error
			if !errorsAs(err, &oerr) {
				t.Fatalf("err = %v", err)
			}
			if oerr.Type != tc.typ || oerr.Code != tc.code || oerr.Message != tc.message || oerr.HTTPStatus() != tc.status {
				t.Fatalf("err = %+v", oerr)
			}
			if got := oerr.Headers.Get("Retry-After"); got != tc.retry {
				t.Fatalf("Retry-After = %q, want %q", got, tc.retry)
			}
			if tc.headers != nil && (oerr.Headers.Get("Anthropic-Ratelimit-Requests-Remaining") != "0" || oerr.Headers.Get("Request-Id") != "req_1") {
				t.Fatalf("headers = %v", oerr.Headers)
			}
		})
	}
}

// TestStreamErrorEvent covers an error event inside a 200 stream: it maps
// as the same error type does as an HTTP status, and never keeps the
// stream's 200.
func TestStreamErrorEvent(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		typ    openresponses.ErrorType
		code   string
		status int
	}{
		{"overloaded", `{"type":"overloaded_error","message":"Overloaded"}`, openresponses.ErrorTypeServerError, "overloaded_error", 529},
		{"rate limited", `{"type":"rate_limit_error","message":"slow down"}`, openresponses.ErrorTypeTooManyRequests, "rate_limit_error", 429},
		{"api error", `{"type":"api_error","message":"oops"}`, openresponses.ErrorTypeServerError, "api_error", 500},
		{"unknown type", `{"type":"new_error","message":"?"}`, openresponses.ErrorTypeServerError, "new_error", 500},
		{"billing", `{"type":"billing_error","message":"Your credit balance is too low to access the Anthropic API."}`, openresponses.ErrorTypeInvalidRequest, openresponses.CodeInsufficientQuota, 402},
		{"credit too low", `{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}`, openresponses.ErrorTypeInvalidRequest, openresponses.CodeInsufficientQuota, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := streamtest.Run(context.Background(), newAdapter(t, sse(msgStart, `{"type":"error","error":`+tc.body+`}`)), hello())
			var oerr *openresponses.Error
			if !errorsAs(err, &oerr) {
				t.Fatalf("err = %v", err)
			}
			if oerr.Type != tc.typ || oerr.Code != tc.code || oerr.HTTPStatus() != tc.status {
				t.Fatalf("err = %s/%s/%d, want %s/%s/%d", oerr.Type, oerr.Code, oerr.HTTPStatus(), tc.typ, tc.code, tc.status)
			}
		})
	}
}

// TestStreamCacheWrites covers cache writes: counted in input_tokens and
// reported as the shared members, split by TTL when Claude splits them,
// and summed across resumed turns.
func TestStreamCacheWrites(t *testing.T) {
	start := func(creation string) string {
		return `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":4,` + creation + `}}}`
	}
	split := start(`"cache_creation_input_tokens":2100,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":2000}`)

	u := run(t, hello(), split, textStart, textDelta(0, "x"), textStop, endTurn, msgStop).Response().Usage
	if u.InputTokens != 2114 || u.InputTokensDetails.CachedTokens != 4 {
		t.Fatalf("usage = %+v", u)
	}
	if n, ok := u.InputTokensDetails.CacheWriteTokens(); !ok || n != 2100 {
		t.Fatalf("cache_write_tokens = %d, %v", n, ok)
	}
	if byTTL, ok := u.InputTokensDetails.CacheWriteTokensByTTL(); !ok || len(byTTL) != 2 || byTTL["5m"] != 100 || byTTL["1h"] != 2000 {
		t.Fatalf("cache_write_tokens_by_ttl = %v, %v", byTTL, ok)
	}

	// No split: the count alone. No writes: neither member.
	u = run(t, hello(), msgStart, textStart, textDelta(0, "x"), textStop, endTurn, msgStop).Response().Usage
	if n, ok := u.InputTokensDetails.CacheWriteTokens(); !ok || n != 2 {
		t.Fatalf("cache_write_tokens = %d, %v", n, ok)
	}
	if _, ok := u.InputTokensDetails.CacheWriteTokensByTTL(); ok {
		t.Fatalf("a split Claude did not report: %v", u.InputTokensDetails.Extra)
	}
	u = run(t, hello(), start(`"cache_creation_input_tokens":0`), textStart, textDelta(0, "x"), textStop, endTurn, msgStop).Response().Usage
	if len(u.InputTokensDetails.Extra) != 0 {
		t.Fatalf("no writes, members %v", u.InputTokensDetails.Extra)
	}

	// Summed across a resumed turn.
	var turns int
	var mu sync.Mutex
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		turns++
		n := turns
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			writeSSE(w, split,
				`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`,
				textStop,
				`{"type":"message_delta","delta":{"stop_reason":"pause_turn","stop_sequence":null},"usage":{"output_tokens":3}}`, msgStop)
			return
		}
		writeSSE(w, start(`"cache_creation_input_tokens":50,"cache_creation":{"ephemeral_5m_input_tokens":50,"ephemeral_1h_input_tokens":0}`), textStart, textDelta(0, "Done."), textStop, endTurn, msgStop)
	})
	sink, err := streamtest.Run(context.Background(), newAdapter(t, h), hello())
	if err != nil {
		t.Fatal(err)
	}
	u = sink.Response().Usage
	if n, _ := u.InputTokensDetails.CacheWriteTokens(); n != 2150 {
		t.Fatalf("cache_write_tokens = %d, want both turns", n)
	}
	if byTTL, _ := u.InputTokensDetails.CacheWriteTokensByTTL(); byTTL["5m"] != 150 || byTTL["1h"] != 2000 {
		t.Fatalf("cache_write_tokens_by_ttl = %v", byTTL)
	}
}

// WithCacheTTL reaches the request the adapter sends.
func TestWithCacheTTL(t *testing.T) {
	var body map[string]any
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, msgStart, textStart, textDelta(0, "Hi."), textStop, endTurn, msgStop)
	})
	req := hello()
	req.PromptCacheKey = "k"
	if _, err := streamtest.Run(context.Background(), newAdapter(t, h, WithCacheTTL(sdk.CacheControlEphemeralTTLTTL1h)), req); err != nil {
		t.Fatal(err)
	}
	if cc, _ := body["cache_control"].(map[string]any); cc["type"] != "ephemeral" || cc["ttl"] != "1h" {
		t.Fatalf("cache_control = %v", body["cache_control"])
	}
}

// TestMapErrorWithoutEnvelope covers an error body without Claude's
// envelope (Vertex, Bedrock, a proxy): the HTTP status decides, as for
// any upstream.
func TestMapErrorWithoutEnvelope(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		typ    openresponses.ErrorType
	}{
		{"vertex 429", 429, `{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED"}}`, openresponses.ErrorTypeTooManyRequests},
		{"bedrock 400", 400, `{"message":"Input is too long for requested model."}`, openresponses.ErrorTypeInvalidRequest},
		{"vertex 403", 403, `{"error":{"code":403,"message":"Permission denied","status":"PERMISSION_DENIED"}}`, openresponses.ErrorTypeInvalidRequest},
		{"proxy 401 html", 401, `<html>401</html>`, openresponses.ErrorTypeInvalidRequest},
		{"proxy 404", 404, `{"detail":"no route"}`, openresponses.ErrorTypeNotFound},
		{"timeout 408", 408, `{"detail":"slow"}`, openresponses.ErrorTypeServerError},
		{"bad gateway", 502, `<html>502</html>`, openresponses.ErrorTypeServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := streamtest.Run(context.Background(), newAdapter(t, apiError(tc.status, tc.body, nil)), hello())
			var oerr *openresponses.Error
			if !errorsAs(err, &oerr) {
				t.Fatalf("err = %v", err)
			}
			if oerr.Type != tc.typ || oerr.HTTPStatus() != tc.status {
				t.Fatalf("HTTP %d -> %s/%s/%d, want %s", tc.status, oerr.Type, oerr.Code, oerr.HTTPStatus(), tc.typ)
			}
		})
	}
}
