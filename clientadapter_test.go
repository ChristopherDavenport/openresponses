package openresponses

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// proxyChain serves upstream through a Handler, then serves a Handler
// backed by a client of that server, and returns a client of the proxy.
func proxyChain(t *testing.T, upstream Adapter, opts ...HandlerOption) *Client {
	t.Helper()
	origin := httptest.NewServer(NewHandler(upstream))
	t.Cleanup(origin.Close)
	proxy := httptest.NewServer(NewHandler(NewClient(origin.URL).AsAdapter(), opts...))
	t.Cleanup(proxy.Close)
	return NewClient(proxy.URL)
}

func TestClientAdapterProxy(t *testing.T) {
	ctx := testContext(t)
	c := proxyChain(t, echoAdapter{})

	resp, err := c.Create(ctx, Request{Model: "m", Input: Items{UserText("hello")}})
	if err != nil || resp.OutputText() != "hello" {
		t.Fatalf("Create: %v %+v", err, resp)
	}

	stream, err := c.CreateStream(ctx, Request{Model: "m", Input: Items{UserText("streamed")}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var seq int64
	n := 0
	for ev := range stream.Events() {
		if ev.Sequence() != seq {
			t.Errorf("sequence %d, want %d", ev.Sequence(), seq)
		}
		seq++
		n++
	}
	if err := stream.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 4 || stream.Response().OutputText() != "streamed" {
		t.Errorf("n=%d response=%+v", n, stream.Response())
	}

	compact, err := c.Compact(ctx, CompactRequest{Model: "m", Input: Items{UserText("x")}})
	if err != nil || len(compact.Output) != 1 {
		t.Fatalf("Compact: %v %+v", err, compact)
	}

}

func TestClientAdapterErrorFidelity(t *testing.T) {
	ctx := testContext(t)
	limited := &fakeAdapter{
		create: func(context.Context, Request) (*Response, error) {
			return nil, TooManyRequests("rate_limited", "slow down").WithHeader("Retry-After", "7")
		},
		stream: func(_ context.Context, req Request, sink EventSink) error {
			if err := sink.Send(&ResponseCreatedEvent{Response: NewResponse(req)}); err != nil {
				return err
			}
			return ModelError("upstream_down", "model unavailable")
		},
	}
	c := proxyChain(t, limited)

	_, err := c.Create(ctx, Request{Model: "m", Input: Items{UserText("x")}})
	var e *Error
	if !errors.As(err, &e) || e.StatusCode != 429 || e.Code != "rate_limited" || e.Headers.Get("Retry-After") != "7" {
		t.Fatalf("Create error = %v", err)
	}

	// A mid-stream upstream failure arrives downstream as exactly one
	// error event followed by response.failed.
	stream, err := c.CreateStream(ctx, Request{Model: "m", Input: Items{UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var types []string
	for ev := range stream.Events() {
		types = append(types, ev.EventType())
	}
	if err := stream.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{EventResponseCreated, EventError, EventResponseFailed}
	if len(types) != len(want) {
		t.Fatalf("events = %v", types)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Errorf("event %d = %s, want %s", i, types[i], want[i])
		}
	}
	if final := stream.Response(); final.Error == nil || final.Error.Code != "upstream_down" || final.Error.Type != ErrorTypeModelError {
		t.Errorf("final = %+v", final)
	}
}

func TestClientAdapterTruncatedUpstream(t *testing.T) {
	ctx := testContext(t)
	// An upstream that emits an error event and drops the connection.
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"r\"}}\n\n")
		_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"sequence_number\":1,\"error\":{\"type\":\"too_many_requests\",\"code\":\"quota\",\"message\":\"out\",\"param\":null}}\n\n")
	}))
	defer origin.Close()
	proxy := httptest.NewServer(NewHandler(NewClient(origin.URL).AsAdapter()))
	defer proxy.Close()

	stream, err := NewClient(proxy.URL).CreateStream(ctx, Request{Model: "m", Input: Items{UserText("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	final, err := stream.Wait()
	if !errors.Is(err, &Error{Code: "quota"}) {
		t.Fatalf("err = %v", err)
	}
	if final == nil || final.Status != ResponseStatusFailed || final.Error.Code != "quota" {
		t.Errorf("final = %+v", final)
	}
	// The downstream stream is still well-formed: it ends with
	// response.failed and [DONE].
	res, err := http.Post(proxy.URL+"/responses", "application/json", jsonBody(Request{Model: "m", Input: Items{UserText("x")}, Stream: true}))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	frames, done := readFrames(t, string(body))
	if !done || frames[len(frames)-1].Event != EventResponseFailed {
		t.Errorf("frames = %+v done=%v", frames, done)
	}
}

func jsonBody(v any) io.Reader {
	data, _ := json.Marshal(v)
	return bytesReader(data)
}

// TestClientAdapterFiltersForwardedErrorHeaders checks that an upstream
// error event reaches the sink with the same header filter every *Error
// path applies: only failure headers in headers, and no other spelling
// of headers in the payload's Extra.
func TestClientAdapterFiltersForwardedErrorHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: error\ndata: "+
			`{"type":"error","sequence_number":0,"error":{"type":"too_many_requests","code":"c","message":"m","param":null,`+
			`"headers":{"Retry-After":"3","Set-Cookie":"secret"},"Headers":{"set-cookie":"secret"},"x:hint":"kept"}}`+"\n\n")
	}))
	defer upstream.Close()
	var got *ErrorEvent
	_ = NewClient(upstream.URL).AsAdapter().CreateStream(testContext(t), Request{Model: "m"}, EventSinkFunc(func(ev StreamEvent) error {
		if e, ok := ev.(*ErrorEvent); ok {
			got = e
		}
		return nil
	}))
	if got == nil {
		t.Fatal("no error event forwarded")
	}
	out, err := json.Marshal(got.Error)
	if err != nil {
		t.Fatal(err)
	}
	assertSameJSON(t, []byte(`{"type":"too_many_requests","code":"c","message":"m","param":null,"headers":{"Retry-After":"3"},"x:hint":"kept"}`), out)
}

// An upstream error event is forwarded as section 6 reads it: OpenAI's
// insufficient_quota typed invalid_request, and a 402 with no registered
// code as insufficient_quota, the status kept.
func TestClientAdapterForwardsInsufficientQuota(t *testing.T) {
	for name, tc := range map[string]struct{ event, want string }{
		"openai":    {`{"type":"error","sequence_number":0,"status":429,"error":{"type":"insufficient_quota","code":"insufficient_quota","message":"m","param":null}}`, `{"type":"invalid_request","code":"insufficient_quota","message":"m","param":null}`},
		"bare 402":  {`{"type":"error","sequence_number":0,"status":402,"error":{"type":"invalid_request","code":"credits","message":"m","param":null}}`, `{"type":"invalid_request","code":"insufficient_quota","message":"m","param":null}`},
		"type only": {`{"type":"error","sequence_number":0,"error":{"type":"insufficient_quota","code":null,"message":"m","param":null}}`, `{"type":"invalid_request","code":"insufficient_quota","message":"m","param":null}`},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: error\ndata: "+tc.event+"\n\n")
			}))
			defer upstream.Close()
			var got *ErrorEvent
			_ = NewClient(upstream.URL).AsAdapter().CreateStream(testContext(t), Request{Model: "m"}, EventSinkFunc(func(ev StreamEvent) error {
				if e, ok := ev.(*ErrorEvent); ok {
					got = e
				}
				return nil
			}))
			if got == nil {
				t.Fatal("no error event forwarded")
			}
			out, err := json.Marshal(got.Error)
			if err != nil {
				t.Fatal(err)
			}
			assertSameJSON(t, []byte(tc.want), out)
		})
	}
}

// captureUpstream serves a server that records the input of every
// request it receives and refuses each one, and returns a client of it
// and the inputs it saw.
func captureUpstream(t *testing.T) (*Client, *[]json.RawMessage) {
	t.Helper()
	var seen []json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input json.RawMessage `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, body.Input)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request","code":"seen","message":"seen","param":null}}`)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL), &seen
}

// adapterCalls runs input through each of a ClientAdapter's three
// methods.
var adapterCalls = []struct {
	name string
	call func(ctx context.Context, a *ClientAdapter, input Items) error
}{
	{"Create", func(ctx context.Context, a *ClientAdapter, input Items) error {
		_, err := a.Create(ctx, Request{Model: "m", Input: input})
		return err
	}},
	{"CreateStream", func(ctx context.Context, a *ClientAdapter, input Items) error {
		return a.CreateStream(ctx, Request{Model: "m", Input: input}, EventSinkFunc(func(StreamEvent) error { return nil }))
	}},
	{"Compact", func(ctx context.Context, a *ClientAdapter, input Items) error {
		_, err := a.Compact(ctx, CompactRequest{Model: "m", Input: input})
		return err
	}},
}

// TestClientAdapterSidecarMedia pins docs/extensions.md section 1.7 for a
// pass-through: a sidecar: reference is refused naming the field, before
// anything reaches the upstream, whatever slugs the adapter accepts.
func TestClientAdapterSidecarMedia(t *testing.T) {
	const ref = "sidecar:sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	output := func(c Content) Item {
		return &FunctionCallOutput{CallID: "c", Output: FunctionCallOutputData{Parts: Contents{&InputText{Text: "x"}, c}}}
	}
	cases := []struct {
		name  string
		item  Item
		param string
	}{
		{"image_url", UserMessage(&InputImage{ImageURL: ref}), "input[1].content[0].image_url"},
		{"file_url", UserMessage(&InputFile{FileURL: ref}), "input[1].content[0].file_url"},
		{"file_data", UserMessage(&InputFile{Filename: "a.pdf", FileData: ref}), "input[1].content[0].file_data"},
		{"video_url", UserMessage(&InputVideo{VideoURL: ref}), "input[1].content[0].video_url"},
		{"upper-case scheme", UserMessage(&InputImage{ImageURL: "SIDECAR:sha256:00"}), "input[1].content[0].image_url"},
		{"padded image_url", UserMessage(&InputImage{ImageURL: " \t" + ref + "\n"}), "input[1].content[0].image_url"},
		{"padded video_url", UserMessage(&InputVideo{VideoURL: " " + ref}), "input[1].content[0].video_url"},
		{"tool output image", output(&InputImage{ImageURL: ref}), "input[1].output[1].image_url"},
		{"tool output file", output(&InputFile{Filename: "a.pdf", FileData: ref}), "input[1].output[1].file_data"},
	}
	for _, call := range adapterCalls {
		for _, tc := range cases {
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				client, seen := captureUpstream(t)
				err := call.call(testContext(t), client.AsAdapter(WithAcceptedIssuers("anthropic")), Items{UserText("hi"), tc.item})
				var oerr *Error
				if !errors.As(err, &oerr) || oerr.Type != ErrorTypeInvalidRequest || oerr.Code != CodeInvalidValue || oerr.Param != tc.param || !contains(oerr.Message, "sidecar: reference") {
					t.Fatalf("err = %v, want invalid_request/invalid_value on %s naming the sidecar: reference", err, tc.param)
				}
				if len(*seen) != 0 {
					t.Fatalf("upstream received %s", (*seen)[0])
				}
			})
		}
	}
}

// TestClientAdapterForeignSlug pins docs/extensions.md section 1.6 (and
// section 4's rule 2) for a pass-through: the caller names the upstream's
// issuer and the issuers it accepts, and an item, content part or
// reasoning item another issuer stamped is left out, as is unstamped
// reasoning that carries encrypted_content; accepting none leaves out
// every stamped record. Unconfigured, the adapter cannot know its
// upstream and forwards everything. Unstamped slugged records and shared
// ones pass unchanged, and the caller's input is not changed.
func TestClientAdapterForeignSlug(t *testing.T) {
	raw := func(typ, issuer string) json.RawMessage {
		if issuer == "" {
			return json.RawMessage(`{"type":"` + typ + `"}`)
		}
		return json.RawMessage(`{"type":"` + typ + `","openresponses-experimental.issuer":"` + issuer + `"}`)
	}
	part := func(typ, issuer string) Content { return &UnknownContent{Type: typ, Raw: raw(typ, issuer)} }
	item := func(typ, issuer string) Item { return &UnknownItem{Type: typ, Raw: raw(typ, issuer)} }
	reasoning := func(issuer string) Item {
		r := &ReasoningItem{ID: "rs_" + issuer, Summary: Contents{}, EncryptedContent: "c2ln"}
		r.SetIssuer(issuer)
		return r
	}
	input := func() Items {
		return Items{
			UserMessage(&InputText{Text: "hi"}, part("anthropic.tool_reference", "anthropic"), part("gemini.thought", "gemini")),
			item("anthropic.redacted_thinking", "anthropic"),
			item("gemini.executable_code", "gemini"),
			item("chatcompletions.note", "chatcompletions"),
			item("claudecli.session", "claudecli"),
			item("acme.thing", ""),
			item("openresponses-experimental.note", ""),
			reasoning("anthropic"),
			reasoning("anthropic/other"),
			reasoning("gemini"),
			reasoning("openrouter"),
			reasoning("openrouter/v1"),
			reasoning(""),
			&ReasoningItem{ID: "rs_summary", Summary: Contents{&SummaryText{Text: "s"}}},
			&FunctionCallOutput{CallID: "c", Output: FunctionCallOutputData{Parts: Contents{&InputText{Text: "1"}, part("gemini.code_execution_result", "gemini")}}},
			UserMessage(part("gemini.thought", "gemini")),
			UserMessage(part("claudecli.rate_limit", "claudecli")),
			UserMessage(part("acme.part", "")),
		}
	}
	// summary names each item the upstream received: its type, a
	// reasoning item's issuer, and the types of a message's or an
	// output's parts.
	summary := func(t *testing.T, raw json.RawMessage) []string {
		t.Helper()
		var items []struct {
			Type    string `json:"type"`
			Issuer  string `json:"openresponses-experimental.issuer"`
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
			Output json.RawMessage `json:"output"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("input %s: %v", raw, err)
		}
		var out []string
		for _, it := range items {
			s := it.Type
			if it.Issuer != "" {
				s += "@" + it.Issuer
			}
			for _, c := range it.Content {
				s += " " + c.Type
			}
			var parts []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(it.Output, &parts) == nil {
				for _, p := range parts {
					s += " " + p.Type
				}
			}
			out = append(out, s)
		}
		return out
	}
	cases := []struct {
		name string
		opts []AdapterOption
		want []string
	}{
		{"no option", nil, []string{
			"message input_text anthropic.tool_reference gemini.thought", "anthropic.redacted_thinking@anthropic", "gemini.executable_code@gemini",
			"chatcompletions.note@chatcompletions", "claudecli.session@claudecli", "acme.thing", "openresponses-experimental.note",
			"reasoning@anthropic", "reasoning@anthropic/other", "reasoning@gemini", "reasoning@openrouter", "reasoning@openrouter/v1", "reasoning", "reasoning",
			"function_call_output input_text gemini.code_execution_result", "message gemini.thought",
			"message claudecli.rate_limit", "message acme.part",
		}},
		{"accepts none", []AdapterOption{WithAcceptedIssuers()}, []string{
			"message input_text", "acme.thing", "openresponses-experimental.note", "reasoning",
			"function_call_output input_text", "message acme.part",
		}},
		{"anthropic", []AdapterOption{WithAcceptedIssuers("anthropic")}, []string{
			"message input_text anthropic.tool_reference", "anthropic.redacted_thinking@anthropic", "acme.thing", "openresponses-experimental.note",
			"reasoning@anthropic", "reasoning@anthropic/other", "reasoning", "function_call_output input_text", "message acme.part",
		}},
		{"a router for both", []AdapterOption{WithAcceptedIssuers("anthropic.", "gemini")}, []string{
			"message input_text anthropic.tool_reference gemini.thought", "anthropic.redacted_thinking@anthropic", "gemini.executable_code@gemini",
			"acme.thing", "openresponses-experimental.note",
			"reasoning@anthropic", "reasoning@anthropic/other", "reasoning@gemini", "reasoning",
			"function_call_output input_text gemini.code_execution_result", "message gemini.thought", "message acme.part",
		}},
		{"claude cli", []AdapterOption{WithAcceptedIssuers("claudecli")}, []string{
			"message input_text", "claudecli.session@claudecli", "acme.thing", "openresponses-experimental.note",
			"reasoning", "function_call_output input_text", "message claudecli.rate_limit", "message acme.part",
		}},
		// The upstream's own issuer: its records are forwarded, every other
		// issuer's left out.
		{"issuer", []AdapterOption{WithIssuer("openrouter")}, []string{
			"message input_text", "acme.thing", "openresponses-experimental.note",
			"reasoning@openrouter", "reasoning@openrouter/v1", "reasoning",
			"function_call_output input_text", "message acme.part",
		}},
		{"issuer and an accepted provider", []AdapterOption{WithIssuer("openrouter"), WithAcceptedIssuers("anthropic")}, []string{
			"message input_text anthropic.tool_reference", "anthropic.redacted_thinking@anthropic", "acme.thing", "openresponses-experimental.note",
			"reasoning@anthropic", "reasoning@anthropic/other", "reasoning@openrouter", "reasoning@openrouter/v1", "reasoning",
			"function_call_output input_text", "message acme.part",
		}},
		{"empty issuer is unconfigured", []AdapterOption{WithIssuer("")}, []string{
			"message input_text anthropic.tool_reference gemini.thought", "anthropic.redacted_thinking@anthropic", "gemini.executable_code@gemini",
			"chatcompletions.note@chatcompletions", "claudecli.session@claudecli", "acme.thing", "openresponses-experimental.note",
			"reasoning@anthropic", "reasoning@anthropic/other", "reasoning@gemini", "reasoning@openrouter", "reasoning@openrouter/v1", "reasoning", "reasoning",
			"function_call_output input_text gemini.code_execution_result", "message gemini.thought",
			"message claudecli.rate_limit", "message acme.part",
		}},
	}
	for _, call := range adapterCalls {
		for _, tc := range cases {
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				client, seen := captureUpstream(t)
				in := input()
				before, _ := json.Marshal(in)
				_ = call.call(testContext(t), client.AsAdapter(tc.opts...), in)
				if len(*seen) != 1 {
					t.Fatalf("upstream saw %d requests", len(*seen))
				}
				if got := summary(t, (*seen)[0]); !slices.Equal(got, tc.want) {
					t.Fatalf("upstream input =\n%q\nwant\n%q", got, tc.want)
				}
				if after, _ := json.Marshal(in); string(after) != string(before) {
					t.Fatalf("caller's input changed:\n%s\n%s", before, after)
				}
			})
		}
	}
}

// TestClientAdapterIssuer pins WithIssuer on output (docs/extensions.md
// section 4): every reasoning item the upstream returns with no issuer,
// and every item, content part and annotation under the issuer's slug,
// is stamped, in Create, Compact and each streamed event that carries an
// item or a response. A record the upstream stamped keeps its own, and
// one under another slug stays unstamped. Without the option nothing is
// stamped.
func TestClientAdapterIssuer(t *testing.T) {
	const unstamped = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"c2ln"}`
	const stamped = `{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"c2ln","openresponses-experimental.issuer":"anthropic"}`
	const message = `{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[{"type":"openrouter.loc"}]},{"type":"openrouter.part"}]}`
	const own = `{"type":"openrouter.note","id":"n_1"}`
	const other = `{"type":"acme.note","id":"n_2"}`
	response := func(output string) string {
		return `{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"m","output":[` + output + `]}`
	}
	all := unstamped + "," + stamped + "," + message + "," + own + "," + other
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case r.URL.Path == "/responses/compact":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"cmp_1","object":"response.compaction","created_at":1,"output":[`+unstamped+`,`+stamped+`],"usage":null}`)
		case body.Stream:
			w.Header().Set("Content-Type", "text/event-stream")
			for _, ev := range []string{
				`{"type":"response.created","sequence_number":0,"response":` + response(unstamped) + `}`,
				`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":` + unstamped + `}`,
				`{"type":"response.output_item.done","sequence_number":2,"output_index":0,"item":` + unstamped + `}`,
				`{"type":"response.output_item.done","sequence_number":3,"output_index":1,"item":` + stamped + `}`,
				`{"type":"response.completed","sequence_number":4,"response":` + response(all) + `}`,
			} {
				var head struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal([]byte(ev), &head)
				_, _ = io.WriteString(w, "event: "+head.Type+"\ndata: "+ev+"\n\n")
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, response(all))
		}
	}))
	t.Cleanup(upstream.Close)
	issuers := func(items Items) []string {
		var out []string
		for _, it := range items {
			switch it := it.(type) {
			case *ReasoningItem, *UnknownItem:
				out = append(out, ItemIssuer(it))
			case *Message:
				for _, c := range it.Content {
					if t, ok := c.(*OutputText); ok {
						for _, ann := range t.Annotations {
							out = append(out, AnnotationIssuer(ann))
						}
						continue
					}
					out = append(out, ContentIssuer(c))
				}
			}
		}
		return out
	}
	cases := []struct {
		name string
		opts []AdapterOption
		own  string // the issuer an unstamped record of the upstream's ends with
	}{
		{"no option", nil, ""},
		{"openrouter", []AdapterOption{WithIssuer("openrouter")}, "openrouter"},
		{"empty", []AdapterOption{WithIssuer("")}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testContext(t)
			a := NewClient(upstream.URL).AsAdapter(tc.opts...)
			want := []string{tc.own, "anthropic"}
			wantAll := []string{tc.own, "anthropic", tc.own, tc.own, tc.own, ""}

			resp, err := a.Create(ctx, Request{Model: "m", Input: Items{UserText("x")}})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if got := issuers(resp.Output); !slices.Equal(got, wantAll) {
				t.Errorf("Create issuers = %q, want %q", got, wantAll)
			}

			compact, err := a.Compact(ctx, CompactRequest{Model: "m", Input: Items{UserText("x")}})
			if err != nil {
				t.Fatalf("Compact: %v", err)
			}
			if got := issuers(compact.Output); !slices.Equal(got, want) {
				t.Errorf("Compact issuers = %q, want %q", got, want)
			}

			var got []string
			err = a.CreateStream(ctx, Request{Model: "m", Input: Items{UserText("x")}}, EventSinkFunc(func(ev StreamEvent) error {
				switch e := ev.(type) {
				case *ResponseCreatedEvent:
					got = append(got, "created "+strings.Join(issuers(e.Response.Output), ","))
				case *OutputItemAddedEvent:
					got = append(got, "added "+strings.Join(issuers(Items{e.Item}), ","))
				case *OutputItemDoneEvent:
					got = append(got, "done "+strings.Join(issuers(Items{e.Item}), ","))
				case *ResponseCompletedEvent:
					got = append(got, "completed "+strings.Join(issuers(e.Response.Output), ","))
				}
				return nil
			}))
			if err != nil {
				t.Fatalf("CreateStream: %v", err)
			}
			wantEvents := []string{"created " + tc.own, "added " + tc.own, "done " + tc.own, "done anthropic", "completed " + strings.Join(wantAll, ",")}
			if !slices.Equal(got, wantEvents) {
				t.Errorf("stream = %q, want %q", got, wantEvents)
			}
		})
	}
}

// TestClientAdapterProviderMembers pins docs/extensions.md section 1.5
// for a pass-through: once configured, a request member or tool under a
// slug that is not the upstream's issuer, an accepted issuer or the
// shared one is refused naming it, and nothing is sent. The others are
// forwarded; unconfigured, everything is.
func TestClientAdapterProviderMembers(t *testing.T) {
	tool := func(typ string) Tools {
		return Tools{&UnknownTool{Type: typ, Raw: json.RawMessage(`{"type":"` + typ + `"}`)}}
	}
	cases := []struct {
		name  string
		opts  []AdapterOption
		req   Request
		param string // "" when the request is forwarded
	}{
		{"other provider's member", []AdapterOption{WithAcceptedIssuers("anthropic")}, Request{Extra: map[string]any{"gemini.cached_content": "c"}}, "gemini.cached_content"},
		{"member when accepting none", []AdapterOption{WithAcceptedIssuers()}, Request{Extra: map[string]any{"anthropic.top_k": 5}}, "anthropic.top_k"},
		{"other provider's tool", []AdapterOption{WithAcceptedIssuers("anthropic")}, Request{Tools: tool("gemini.google_search")}, "tools[0].type"},
		{"unclaimed slug's member", []AdapterOption{WithAcceptedIssuers("anthropic")}, Request{Extra: map[string]any{"acme.trace": "t"}}, "acme.trace"},
		{"member beside the issuer", []AdapterOption{WithIssuer("openrouter")}, Request{Extra: map[string]any{"anthropic.top_k": 5}}, "anthropic.top_k"},
		{"accepted member", []AdapterOption{WithAcceptedIssuers("anthropic")}, Request{Extra: map[string]any{"anthropic.top_k": 5}}, ""},
		{"accepted tool", []AdapterOption{WithAcceptedIssuers("anthropic")}, Request{Tools: tool("anthropic.web_search_20260209")}, ""},
		{"the issuer's own member", []AdapterOption{WithIssuer("openrouter/v1")}, Request{Extra: map[string]any{"openrouter.provider": "p"}}, ""},
		{"shared member", []AdapterOption{WithAcceptedIssuers()}, Request{Extra: map[string]any{"openresponses-experimental.x": 1, "top_k": 2}}, ""},
		{"unconfigured", nil, Request{Extra: map[string]any{"gemini.cached_content": "c"}, Tools: tool("gemini.google_search")}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, seen := captureUpstream(t)
			tc.req.Model = "m"
			_, err := client.AsAdapter(tc.opts...).Create(testContext(t), tc.req)
			if tc.param == "" {
				if len(*seen) != 1 {
					t.Fatalf("not forwarded: %v", err)
				}
				return
			}
			var oerr *Error
			if !errors.As(err, &oerr) || oerr.Type != ErrorTypeInvalidRequest || oerr.Code != CodeUnsupportedParameter || oerr.Param != tc.param {
				t.Fatalf("err = %v, want invalid_request/unsupported_parameter on %s", err, tc.param)
			}
			if len(*seen) != 0 {
				t.Fatal("refused request reached the upstream")
			}
		})
	}
	t.Run("Compact", func(t *testing.T) {
		client, seen := captureUpstream(t)
		_, err := client.AsAdapter(WithAcceptedIssuers("anthropic")).Compact(testContext(t), CompactRequest{Model: "m", Extra: map[string]any{"gemini.x": 1}})
		var oerr *Error
		if !errors.As(err, &oerr) || oerr.Param != "gemini.x" || len(*seen) != 0 {
			t.Fatalf("err = %v, seen %d", err, len(*seen))
		}
	})
}

// TestClientAdapterForeignAnnotation covers an annotation on output_text
// stamped by an issuer the upstream does not accept: it is left out with
// the part kept, as section 1.6 leaves out such a part. Others stay, and
// an unconfigured adapter keeps them all.
func TestClientAdapterForeignAnnotation(t *testing.T) {
	ann := func(typ, issuer string) Annotation {
		return StampAnnotation(&UnknownAnnotation{Type: typ}, issuer)
	}
	input := func() Items {
		return Items{&Message{Role: RoleAssistant, Content: Contents{
			&OutputText{Text: "a", Annotations: Annotations{ann("anthropic.char_location", "anthropic"), ann("gemini.grounding", "gemini"), ann("acme.note", "")}},
			&OutputText{Text: "b", Annotations: Annotations{ann("anthropic.char_location", "anthropic")}},
		}}}
	}
	cases := []struct {
		name string
		opts []AdapterOption
		want string
	}{
		{"gemini", []AdapterOption{WithAcceptedIssuers("gemini")}, `[["gemini.grounding","acme.note"],[]]`},
		{"unconfigured", nil, `[["anthropic.char_location","gemini.grounding","acme.note"],["anthropic.char_location"]]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, seen := captureUpstream(t)
			in := input()
			_, _ = client.AsAdapter(tc.opts...).Create(testContext(t), Request{Model: "m", Input: in})
			var items []struct {
				Content []struct {
					Text        string `json:"text"`
					Annotations []struct {
						Type string `json:"type"`
					} `json:"annotations"`
				} `json:"content"`
			}
			if len(*seen) != 1 || json.Unmarshal((*seen)[0], &items) != nil || len(items) != 1 {
				t.Fatalf("upstream saw %s", *seen)
			}
			got := [][]string{}
			for _, c := range items[0].Content {
				types := []string{}
				for _, a := range c.Annotations {
					types = append(types, a.Type)
				}
				got = append(got, types)
			}
			out, _ := json.Marshal(got)
			if string(out) != tc.want {
				t.Fatalf("annotations = %s, want %s", out, tc.want)
			}
			if n := len(in[0].(*Message).Content[0].(*OutputText).Annotations); n != 3 {
				t.Fatalf("caller's annotations changed: %d left", n)
			}
		})
	}
}

// TestClientAdapterEmptiedOutput covers a function output whose every
// part is left out: it is still sent, since its call needs an answer, as
// the empty string rather than an empty array, the form every upstream
// takes.
func TestClientAdapterEmptiedOutput(t *testing.T) {
	client, seen := captureUpstream(t)
	_, _ = client.AsAdapter(WithAcceptedIssuers()).Create(testContext(t), Request{Model: "m", Input: Items{
		&FunctionCall{CallID: "c", Name: "f", Arguments: "{}"},
		&FunctionCallOutput{CallID: "c", Output: FunctionCallOutputData{Parts: Contents{&UnknownContent{Type: "gemini.thought", Raw: json.RawMessage(`{"type":"gemini.thought","openresponses-experimental.issuer":"gemini"}`)}}}},
	}})
	var items []map[string]json.RawMessage
	if len(*seen) != 1 || json.Unmarshal((*seen)[0], &items) != nil || len(items) != 2 {
		t.Fatalf("upstream saw %s", *seen)
	}
	if out := string(items[1]["output"]); out != `""` {
		t.Fatalf("output = %s, want \"\"", out)
	}
}
