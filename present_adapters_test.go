package openresponses

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// recordingUpstream serves a canned reply, records the requests it gets
// and reports report as the presentations on every response.
type recordingUpstream struct {
	mu     sync.Mutex
	seen   []Request
	report []Presentation
}

func (u *recordingUpstream) adapter() Adapter {
	return &fakeAdapter{stream: func(_ context.Context, req Request, sink EventSink) error {
		u.mu.Lock()
		u.seen = append(u.seen, req)
		u.mu.Unlock()
		resp := NewResponse(req)
		resp.ID = NewID("resp")
		SetResponsePresentations(resp, u.report)
		if err := sink.Send(&ResponseCreatedEvent{Response: resp}); err != nil {
			return err
		}
		msg := &Message{ID: NewID("msg"), Status: StatusCompleted, Role: RoleAssistant, Content: Contents{&OutputText{Text: "ok"}}}
		if err := sink.Send(&OutputItemAddedEvent{Item: msg}); err != nil {
			return err
		}
		if err := sink.Send(&OutputItemDoneEvent{Item: msg}); err != nil {
			return err
		}
		resp.Output = Items{msg}
		resp.Status = ResponseStatusCompleted
		return sink.Send(&ResponseCompletedEvent{Response: resp})
	}}
}

func (u *recordingUpstream) last(t *testing.T) Request {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.seen) == 0 {
		t.Fatal("upstream saw no request")
	}
	return u.seen[len(u.seen)-1]
}

func lateRequestFor(model string) Request {
	call := &FunctionCall{CallID: "c1", Name: "work", Arguments: "{}"}
	interim := MarkInterim(&FunctionCallOutput{CallID: "c1", Output: FunctionCallOutputData{Text: "started"}}, "t1")
	late := MarkLate(&FunctionCallOutput{CallID: "c1", Output: FunctionCallOutputData{Text: "done"}}, LateCompleted, "t1")
	return Request{Model: model, Input: Items{UserText("go"), call, interim, UserText("meanwhile"), late}}
}

// finalResponse streams req through a and returns the response each
// terminal event carries.
func streamResponse(t *testing.T, a Adapter, req Request) *Response {
	t.Helper()
	var terminal *Response
	err := a.CreateStream(testContext(t), req, EventSinkFunc(func(ev StreamEvent) error {
		if e, ok := ev.(*ResponseCompletedEvent); ok {
			terminal = e.Response
		}
		return nil
	}))
	if err != nil || terminal == nil {
		t.Fatalf("stream: %v, terminal %v", err, terminal)
	}
	return terminal
}

func TestClientAdapterPresents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   []AdapterOption
		issuer string
	}{
		{"no issuer", nil, "openresponses"},
		{"issuer", []AdapterOption{WithIssuer("openrouter")}, "openrouter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := &recordingUpstream{}
			srv := httptest.NewServer(NewHandler(up.adapter()))
			t.Cleanup(srv.Close)
			a := NewClient(srv.URL).AsAdapter(tc.opts...)

			resp, err := a.Create(testContext(t), lateRequestFor("m"))
			if err != nil {
				t.Fatal(err)
			}
			seen := up.last(t)
			if len(seen.Input) != 5 {
				t.Fatalf("upstream input = %d items", len(seen.Input))
			}
			if _, ok := seen.Input[4].(*Message); !ok {
				t.Fatalf("upstream input[4] = %T", seen.Input[4])
			}
			for _, it := range seen.Input {
				if _, late := ItemLate(it); late {
					t.Fatal("late output reached the upstream")
				}
			}
			ps, err := ResponsePresentations(resp)
			if err != nil || len(ps) != 1 || !reflect.DeepEqual(ps[0].Of, []int{4}) || ps[0].By != tc.issuer {
				t.Fatalf("presentations = %#v, %v", ps, err)
			}

			// Handed back: same input, nothing reported.
			resp2, err := a.Create(testContext(t), WithPresentations(lateRequestFor("m"), ps))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(up.last(t).Input.Clone(), seen.Input.Clone()) {
				t.Fatal("handed-back input differs")
			}
			if _, ok := resp2.Extra[MemberPresentations]; ok {
				t.Fatalf("reported again: %v", resp2.Extra)
			}

			// Offer.
			offer := Presentation{Of: []int{4}, Items: Items{UserText("MY FRAME")}}
			resp3, err := a.Create(testContext(t), WithOffers(lateRequestFor("m"), []Presentation{offer}))
			if err != nil {
				t.Fatal(err)
			}
			if m, ok := up.last(t).Input[4].(*Message); !ok || m.Text() != "MY FRAME" {
				t.Fatalf("offer not sent: %#v", up.last(t).Input[4])
			}
			if ps, _ := ResponsePresentations(resp3); len(ps) != 1 || ps[0].By != tc.issuer {
				t.Fatalf("offer reported as %#v", ps)
			}

			// Stream.
			term := streamResponse(t, a, lateRequestFor("m"))
			if ps, _ := ResponsePresentations(term); len(ps) != 1 || ps[0].Of[0] != 4 {
				t.Fatalf("terminal presentations = %#v", ps)
			}

			// Nothing to present: no member.
			resp4, err := a.Create(testContext(t), Request{Model: "m", Input: Items{UserText("hi")}})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := resp4.Extra[MemberPresentations]; ok {
				t.Fatal("presentations member on a plain response")
			}
			if len(up.last(t).Extra) != 0 {
				t.Fatalf("upstream extra = %v", up.last(t).Extra)
			}
		})
	}
}

func TestClientAdapterMalformedMemberNeverReachesUpstream(t *testing.T) {
	up := &recordingUpstream{}
	srv := httptest.NewServer(NewHandler(up.adapter()))
	t.Cleanup(srv.Close)
	req := Request{Model: "m", Input: Items{UserText("hi")}, Extra: map[string]any{MemberOffers: []any{map[string]any{"of": []any{3}, "items": []any{}}}}}
	_, err := NewClient(srv.URL).AsAdapter().Create(testContext(t), req)
	if e, ok := err.(*Error); !ok || e.Param != MemberOffers+"[0].of" {
		t.Fatalf("err = %#v", err)
	}
	if len(up.seen) != 0 {
		t.Fatal("upstream was called")
	}
}

func TestClientAdapterWithLateOutputs(t *testing.T) {
	reported := []Presentation{{Of: []int{4}, Items: Items{UserText("upstream frame")}, By: "claudecli"}}
	up := &recordingUpstream{report: reported}
	srv := httptest.NewServer(NewHandler(up.adapter()))
	t.Cleanup(srv.Close)
	a := NewClient(srv.URL).AsAdapter(WithLateOutputs())

	offer := Presentation{Of: []int{4}, Items: Items{UserText("MY FRAME")}}
	req := WithOffers(lateRequestFor("m"), []Presentation{offer})
	resp, err := a.Create(testContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	seen := up.last(t)
	if _, ok := ItemLate(seen.Input[4]); !ok || len(seen.Input) != 5 {
		t.Fatalf("late output not forwarded as it is: %#v", seen.Input)
	}
	got, err := RequestOffers(seen)
	if err != nil || len(got) != 1 || got[0].Of[0] != 4 {
		t.Fatalf("offers forwarded = %#v, %v", got, err)
	}
	ps, err := ResponsePresentations(resp)
	if err != nil || len(ps) != 1 || ps[0].By != "claudecli" || !reflect.DeepEqual(ps[0].Of, []int{4}) {
		t.Fatalf("presentations passed through = %#v, %v", ps, err)
	}
	term := streamResponse(t, a, req)
	if ps, _ := ResponsePresentations(term); len(ps) != 1 || ps[0].By != "claudecli" {
		t.Fatalf("terminal presentations = %#v", ps)
	}

	// Positions follow the items the adapter leaves out.
	a = NewClient(srv.URL).AsAdapter(WithIssuer("up"), WithLateOutputs())
	foreign := StampItem(UserText("from elsewhere"), "other")
	in := lateRequestFor("m")
	in.Input = append(Items{foreign}, in.Input...) // the late output is now at 5
	pres := Presentation{Of: []int{0, 5}, Items: Items{UserText("kept")}, By: "up"}
	if _, err := a.Create(testContext(t), WithPresentations(in, []Presentation{pres})); err != nil {
		t.Fatal(err)
	}
	got, err = RequestPresentations(up.last(t))
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0].Of, []int{4}) {
		t.Fatalf("remapped = %#v, %v", got, err)
	}
}

// A response's presentations and a request's members survive the wire,
// Create and stream, through a Handler and a Client.
func TestPresentationsOverHTTP(t *testing.T) {
	reported := []Presentation{{Of: []int{1, 3}, Items: Items{UserText("framed")}, By: "x/v1"}}
	up := &recordingUpstream{report: reported}
	srv := httptest.NewServer(NewHandler(up.adapter()))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL)

	offers := []Presentation{{Of: []int{0}, Items: Items{}}}
	req := WithOffers(Request{Model: "m", Input: Items{UserText("a"), UserText("b"), UserText("c"), UserText("d")}}, offers)
	req = WithPresentations(req, reported)
	resp, err := c.Create(testContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResponsePresentations(resp)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0].Of, []int{1, 3}) || got[0].By != "x/v1" || got[0].Items[0].(*Message).Text() != "framed" {
		t.Fatalf("create presentations = %#v, %v", got, err)
	}
	seen := up.last(t)
	if o, err := RequestOffers(seen); err != nil || len(o) != 1 || o[0].Items == nil {
		t.Fatalf("offers over the wire = %#v, %v", o, err)
	}
	if p, err := RequestPresentations(seen); err != nil || len(p) != 1 || p[0].By != "x/v1" {
		t.Fatalf("presentations over the wire = %#v, %v", p, err)
	}

	stream, err := c.CreateStream(testContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var terminal *Response
	for ev := range stream.Events() {
		if e, ok := ev.(*ResponseCompletedEvent); ok {
			terminal = e.Response
		}
	}
	if err := stream.Err(); err != nil || terminal == nil {
		t.Fatalf("stream: %v", err)
	}
	if got, err := ResponsePresentations(terminal); err != nil || len(got) != 1 || got[0].By != "x/v1" {
		t.Fatalf("stream presentations = %#v, %v", got, err)
	}
}

// The upstream numbers the input it received, which is the caller's
// without the records the adapter left out.
func TestClientAdapterWithLateOutputsMapsReportedPositions(t *testing.T) {
	reported := []Presentation{
		{Of: []int{9}, Items: Items{UserText("nowhere")}, By: "up"},
		{Of: []int{3, 4}, Items: Items{UserText("frame")}, By: "up"},
	}
	up := &recordingUpstream{report: reported}
	srv := httptest.NewServer(NewHandler(up.adapter()))
	t.Cleanup(srv.Close)
	a := NewClient(srv.URL).AsAdapter(WithIssuer("up"), WithLateOutputs())

	in := lateRequestFor("m")
	in.Input = append(Items{StampItem(UserText("from elsewhere"), "other")}, in.Input...) // late at 5
	resp, err := a.Create(testContext(t), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(up.last(t).Input) != 5 {
		t.Fatalf("forwarded %d items", len(up.last(t).Input))
	}
	check := func(r *Response) {
		t.Helper()
		ps, err := ResponsePresentations(r)
		if err != nil || len(ps) != 1 || !reflect.DeepEqual(ps[0].Of, []int{4, 5}) {
			t.Fatalf("presentations = %#v, %v", ps, err)
		}
	}
	check(resp)
	check(streamResponse(t, a, in))

	// Every event that carries the member is mapped, not only the last.
	err = a.CreateStream(testContext(t), in, EventSinkFunc(func(ev StreamEvent) error {
		if e, ok := ev.(*ResponseCreatedEvent); ok {
			check(e.Response)
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestClientAdapterPresentsDeltaOfAContinuation(t *testing.T) {
	var sent []Request
	var mu sync.Mutex
	up := &fakeAdapter{stream: func(ctx context.Context, r Request, sink EventSink) error {
		mu.Lock()
		sent = append(sent, r)
		mu.Unlock()
		return helloStream(ctx, r, sink)
	}}
	srv := httptest.NewServer(NewHandler(up))
	t.Cleanup(srv.Close)
	a := NewClient(srv.URL).AsAdapter()
	// The call is in history the upstream resolves; the delta holds two
	// outputs for it, so the late one is presented on the delta alone.
	req := Request{Model: "m", PreviousResponseID: "resp_x", Input: Items{
		plainOut("c1", "started"), lateOut("c1", "done", LateCompleted, ""),
	}}
	resp, err := a.Create(testContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || len(sent[0].Input) != 2 {
		t.Fatalf("sent = %#v", sent)
	}
	if m, ok := sent[0].Input[1].(*Message); !ok || !strings.Contains(m.Text(), "The late result of your call c1") {
		t.Fatalf("delta not presented: %#v", sent[0].Input[1])
	}
	if ps, _ := ResponsePresentations(resp); len(ps) != 1 || ps[0].Of[0] != 1 {
		t.Fatalf("presentations = %#v", ps)
	}
}

func TestClientAdapterCompactPresents(t *testing.T) {
	var bodies []CompactRequest
	srv := httptest.NewServer(NewHandler(&compactRecorder{seen: &bodies}))
	t.Cleanup(srv.Close)
	in := lateRequestFor("m").Input

	a := NewClient(srv.URL).AsAdapter()
	offer := Presentation{Of: []int{3}, Items: Items{UserText("MY FRAME")}}
	req := CompactRequest{Model: "m", Input: in, Extra: map[string]any{}}
	req.Extra[MemberOffers] = []Presentation{offer}
	if _, err := a.Compact(testContext(t), req); err != nil {
		t.Fatal(err)
	}
	got := bodies[len(bodies)-1]
	if len(got.Input) != 5 || got.Extra[MemberOffers] != nil {
		t.Fatalf("sent %d items, extra %v", len(got.Input), got.Extra)
	}
	if m, ok := got.Input[3].(*Message); !ok || m.Text() != "MY FRAME" {
		t.Fatalf("input[3] = %#v", got.Input[3])
	}
	if m, ok := got.Input[4].(*Message); !ok || m.Content.Text() == "" {
		t.Fatalf("late output not framed: %#v", got.Input[4])
	}

	// With the option the members are forwarded and nothing is applied.
	a = NewClient(srv.URL).AsAdapter(WithLateOutputs())
	if _, err := a.Compact(testContext(t), req); err != nil {
		t.Fatal(err)
	}
	got = bodies[len(bodies)-1]
	if _, ok := ItemLate(got.Input[4]); !ok {
		t.Fatalf("late output changed: %#v", got.Input[4])
	}
	if offers, err := RequestOffers(Request{Extra: got.Extra}); err != nil || len(offers) != 1 {
		t.Fatalf("offers = %#v, %v", offers, err)
	}
}

type compactRecorder struct {
	echoAdapter
	seen *[]CompactRequest
}

func (c *compactRecorder) Compact(_ context.Context, req CompactRequest) (*CompactResponse, error) {
	*c.seen = append(*c.seen, req)
	return &CompactResponse{ID: NewID("resp"), Output: Items{&Compaction{ID: NewID("cmp"), EncryptedContent: "x"}}}, nil
}

// When an adapter fails mid-stream, the handler's response.failed is the
// last response the stream carried, so it keeps the presentations.
func TestHandlerFailedResponseKeepsPresentations(t *testing.T) {
	reported := []Presentation{{Of: []int{0}, Items: Items{UserText("f")}, By: "x"}}
	srv := httptest.NewServer(NewHandler(&fakeAdapter{stream: func(_ context.Context, req Request, sink EventSink) error {
		resp := NewResponse(req)
		resp.ID = NewID("resp")
		SetResponsePresentations(resp, reported)
		if err := sink.Send(&ResponseCreatedEvent{Response: resp}); err != nil {
			return err
		}
		return ServerError("boom", "mid-stream")
	}}))
	t.Cleanup(srv.Close)
	stream, err := NewClient(srv.URL).CreateStream(testContext(t), Request{Model: "m", Input: Items{UserText("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var failed *Response
	for ev := range stream.Events() {
		if e, ok := ev.(*ResponseFailedEvent); ok {
			failed = e.Response
		}
	}
	if failed == nil {
		t.Fatal("no response.failed")
	}
	if ps, _ := ResponsePresentations(failed); len(ps) != 1 {
		t.Fatalf("failed response presentations = %#v", ps)
	}
}
