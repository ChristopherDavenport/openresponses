package anthropic

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ChristopherDavenport/openresponses"
	"github.com/ChristopherDavenport/openresponses/streamtest"
)

func lateRequest() openresponses.Request {
	call := &openresponses.FunctionCall{CallID: "c1", Name: "work", Arguments: "{}"}
	interim := openresponses.MarkInterim(&openresponses.FunctionCallOutput{CallID: "c1", Output: openresponses.FunctionCallOutputData{Text: "started"}}, "t1")
	late := openresponses.MarkLate(&openresponses.FunctionCallOutput{CallID: "c1", Output: openresponses.FunctionCallOutputData{Text: "done"}}, openresponses.LateCompleted, "t1")
	req := hello()
	req.Input = openresponses.Items{openresponses.UserText("go"), call, interim, openresponses.UserText("meanwhile"), late}
	return req
}

// capture records each request body and serves the canned stream.
func capture(bodies *[]string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*bodies = append(*bodies, string(b))
		next.ServeHTTP(w, r)
	})
}

func cannedReply() http.Handler {
	return sse(msgStart, textStart, textDelta(0, "ok"), textStop, endTurn, msgStop)
}

func TestPresentLateOutput(t *testing.T) {
	var bodies []string
	a := newAdapter(t, capture(&bodies, cannedReply()))
	resp, err := a.Create(context.Background(), lateRequest())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(bodies[0], `"type":"tool_result"`) != 1 || !strings.Contains(bodies[0], "The late result of your call c1, task t1: completed.") {
		t.Fatalf("body = %s", bodies[0])
	}
	ps, err := openresponses.ResponsePresentations(resp)
	if err != nil || len(ps) != 1 || !reflect.DeepEqual(ps[0].Of, []int{4}) || ps[0].By != issuer || len(ps[0].Items) != 1 {
		t.Fatalf("presentations = %#v, %v", ps, err)
	}
	if !strings.Contains(ps[0].Items[0].(*openresponses.Message).Content.Text(), "The late result of your call c1") {
		t.Fatalf("items = %#v", ps[0].Items)
	}

	// Handed back: the same payload, nothing reported.
	resp2, err := a.Create(context.Background(), openresponses.WithPresentations(lateRequest(), ps))
	if err != nil {
		t.Fatal(err)
	}
	if bodies[0] != bodies[1] {
		t.Fatalf("payloads differ:\n%s\n%s", bodies[0], bodies[1])
	}
	if _, ok := resp2.Extra[openresponses.MemberPresentations]; ok {
		t.Fatalf("handed-back presentation reported again: %v", resp2.Extra)
	}
}

func TestPresentOffer(t *testing.T) {
	var bodies []string
	a := newAdapter(t, capture(&bodies, cannedReply()))
	offer := openresponses.Presentation{Of: []int{4}, Items: openresponses.Items{openresponses.UserText("MY FRAME")}}
	resp, err := a.Create(context.Background(), openresponses.WithOffers(lateRequest(), []openresponses.Presentation{offer}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodies[0], "MY FRAME") || strings.Contains(bodies[0], "late result") || strings.Count(bodies[0], `"type":"tool_result"`) != 1 {
		t.Fatalf("body = %s", bodies[0])
	}
	ps, _ := openresponses.ResponsePresentations(resp)
	if len(ps) != 1 || ps[0].By != issuer || ps[0].Items[0].(*openresponses.Message).Content.Text() != "MY FRAME" {
		t.Fatalf("presentations = %#v", ps)
	}
}

func TestPresentStream(t *testing.T) {
	var bodies []string
	sink, err := streamtest.Run(context.Background(), newAdapter(t, capture(&bodies, cannedReply())), lateRequest())
	if err != nil {
		t.Fatal(err)
	}
	if ps, err := openresponses.ResponsePresentations(sink.Response()); err != nil || len(ps) != 1 || ps[0].Of[0] != 4 {
		t.Fatalf("presentations = %#v, %v", ps, err)
	}
	var terminal *openresponses.ResponseCompletedEvent
	for _, ev := range sink.Events() {
		if e, ok := ev.(*openresponses.ResponseCompletedEvent); ok {
			terminal = e
		}
	}
	if terminal == nil {
		t.Fatal("no response.completed")
	}
	if got, _ := openresponses.ResponsePresentations(terminal.Response); len(got) != 1 {
		t.Fatalf("terminal presentations = %#v", got)
	}
}

func TestPresentNothingToDo(t *testing.T) {
	var bodies []string
	resp, err := newAdapter(t, capture(&bodies, cannedReply())).Create(context.Background(), hello())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.Extra[openresponses.MemberPresentations]; ok {
		t.Fatalf("extra = %v", resp.Extra)
	}
	if strings.Contains(bodies[0], "late-result") || strings.Contains(bodies[0], "presentations") {
		t.Fatalf("body = %s", bodies[0])
	}
}

func TestPresentMalformedMember(t *testing.T) {
	calls := 0
	a := newAdapter(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	req := hello()
	req.Extra = map[string]any{openresponses.MemberOffers: []any{map[string]any{"of": []any{9}, "items": []any{}}}}
	_, err := a.Create(context.Background(), req)
	oerr, ok := err.(*openresponses.Error)
	if !ok || oerr.Type != openresponses.ErrorTypeInvalidRequest || oerr.Param != openresponses.MemberOffers+"[0].of" {
		t.Fatalf("err = %#v", err)
	}
	if calls != 0 {
		t.Fatalf("upstream called %d times", calls)
	}
}

// A late output that is its call's only output answers the call.
func TestPresentSoleLateOutputStays(t *testing.T) {
	var bodies []string
	a := newAdapter(t, capture(&bodies, cannedReply()))
	req := lateRequest()
	req.Input = openresponses.Items{req.Input[0], req.Input[1], req.Input[4]}
	resp, err := a.Create(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(bodies[0], `"type":"tool_result"`) != 1 || strings.Contains(bodies[0], "late result") || !strings.Contains(bodies[0], "done") {
		t.Fatalf("body = %s", bodies[0])
	}
	if _, ok := resp.Extra[openresponses.MemberPresentations]; ok {
		t.Fatalf("presentations on the response: %v", resp.Extra)
	}
}

func isErrorRequest(marked bool) openresponses.Request {
	call := &openresponses.FunctionCall{CallID: "c1", Name: "work", Arguments: "{}"}
	out := &openresponses.FunctionCallOutput{CallID: "c1", Output: openresponses.FunctionCallOutputData{Text: "boom"}}
	if marked {
		out = openresponses.MarkError(out)
	}
	req := hello()
	req.Input = openresponses.Items{openresponses.UserText("go"), call, out}
	return req
}

func TestIsErrorOutput(t *testing.T) {
	var bodies []string
	a := newAdapter(t, capture(&bodies, cannedReply()))
	for _, marked := range []bool{true, false} {
		if _, err := a.Create(context.Background(), isErrorRequest(marked)); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(bodies[0], `"is_error":true`) || strings.Contains(bodies[0], "openresponses-experimental") || !strings.Contains(bodies[0], "boom") {
		t.Fatalf("marked body = %s", bodies[0])
	}
	if strings.Contains(bodies[1], "is_error") {
		t.Fatalf("unmarked body = %s", bodies[1])
	}
}
