package chatcompletions

import (
	"context"
	"encoding/json"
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
	return openresponses.Request{Model: "deepseek-chat", Input: openresponses.Items{
		openresponses.UserText("go"), call, interim, openresponses.UserText("meanwhile"), late,
	}}
}

// capture serves a text reply and records each request body.
func capture(bodies *[]map[string]any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*bodies = append(*bodies, body)
		serve(content("ok"), finish("stop")).ServeHTTP(w, r)
	})
}

func toolMessages(body map[string]any) int {
	n := 0
	for _, m := range messages(body) {
		if m["role"] == "tool" {
			n++
		}
	}
	return n
}

func hasText(body map[string]any, s string) bool {
	for _, m := range messages(body) {
		if c, _ := m["content"].(string); strings.Contains(c, s) {
			return true
		}
	}
	return false
}

func TestPresentLateOutput(t *testing.T) {
	var bodies []map[string]any
	a := newAdapter(t, capture(&bodies))
	resp, err := a.Create(context.Background(), lateRequest())
	if err != nil {
		t.Fatal(err)
	}
	if toolMessages(bodies[0]) != 1 || !hasText(bodies[0], "The late result of your call c1, task t1: completed.") || !hasText(bodies[0], "<<<late-result") {
		t.Fatalf("body = %v", bodies[0])
	}
	ps, err := openresponses.ResponsePresentations(resp)
	if err != nil || len(ps) != 1 || !reflect.DeepEqual(ps[0].Of, []int{4}) || ps[0].By != issuer || len(ps[0].Items) != 1 {
		t.Fatalf("presentations = %#v, %v", ps, err)
	}
	if !strings.Contains(ps[0].Items[0].(*openresponses.Message).Content.Text(), "The late result of your call c1") {
		t.Fatalf("items = %#v", ps[0].Items)
	}

	// Handed back: same payload, nothing reported.
	req := openresponses.WithPresentations(lateRequest(), ps)
	resp2, err := a.Create(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(bodies[0]["messages"], bodies[1]["messages"]) {
		t.Fatalf("payloads differ:\n%v\n%v", bodies[0]["messages"], bodies[1]["messages"])
	}
	if _, ok := resp2.Extra[openresponses.MemberPresentations]; ok {
		t.Fatalf("handed-back presentation reported again: %v", resp2.Extra)
	}
}

func TestPresentOffer(t *testing.T) {
	var bodies []map[string]any
	a := newAdapter(t, capture(&bodies))
	offer := openresponses.Presentation{Of: []int{4}, Items: openresponses.Items{openresponses.UserText("MY FRAME")}}
	resp, err := a.Create(context.Background(), openresponses.WithOffers(lateRequest(), []openresponses.Presentation{offer}))
	if err != nil {
		t.Fatal(err)
	}
	if !hasText(bodies[0], "MY FRAME") || hasText(bodies[0], "late result") || toolMessages(bodies[0]) != 1 {
		t.Fatalf("body = %v", bodies[0])
	}
	ps, _ := openresponses.ResponsePresentations(resp)
	if len(ps) != 1 || ps[0].By != issuer || ps[0].Items[0].(*openresponses.Message).Content.Text() != "MY FRAME" {
		t.Fatalf("presentations = %#v", ps)
	}
}

func TestPresentStream(t *testing.T) {
	var bodies []map[string]any
	sink, err := streamtest.Run(context.Background(), newAdapter(t, capture(&bodies)), lateRequest())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := openresponses.ResponsePresentations(sink.Response())
	if err != nil || len(ps) != 1 || ps[0].Of[0] != 4 {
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
	var bodies []map[string]any
	resp, err := newAdapter(t, capture(&bodies)).Create(context.Background(), hello())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.Extra[openresponses.MemberPresentations]; ok {
		t.Fatalf("extra = %v", resp.Extra)
	}
	if len(messages(bodies[0])) != 1 {
		t.Fatalf("body = %v", bodies[0])
	}
}

func TestPresentMalformedMember(t *testing.T) {
	calls := 0
	a := newAdapter(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	req := hello()
	req.Extra = map[string]any{openresponses.MemberOffers: []any{map[string]any{"of": []any{9}, "items": []any{}}}}
	_, err := a.Create(context.Background(), req)
	wantErr(t, err, openresponses.CodeInvalidValue, openresponses.MemberOffers+"[0].of")
	if calls != 0 {
		t.Fatalf("upstream called %d times", calls)
	}
}

// A late output that is its call's only output answers the call.
func TestPresentSoleLateOutputStays(t *testing.T) {
	var bodies []map[string]any
	a := newAdapter(t, capture(&bodies))
	req := lateRequest()
	req.Input = openresponses.Items{req.Input[0], req.Input[1], req.Input[4]}
	resp, err := a.Create(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if toolMessages(bodies[0]) != 1 || hasText(bodies[0], "late result") || !hasText(bodies[0], "done") {
		t.Fatalf("body = %v", bodies[0])
	}
	if _, ok := resp.Extra[openresponses.MemberPresentations]; ok {
		t.Fatalf("presentations on the response: %v", resp.Extra)
	}
}
