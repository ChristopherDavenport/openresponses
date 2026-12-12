package openresponses

import (
	"encoding/json"
	"testing"
)

// TestStampAndReadIssuer covers the issuer helpers on known types, which
// keep the member in Extra, and on unknown ones, which keep it in their
// raw bytes: a stamp is read back, survives an encode and decode, leaves
// the original unchanged, and an empty issuer removes it.
func TestStampAndReadIssuer(t *testing.T) {
	type record struct {
		stamp func(issuer string) any
		read  func(v any) string
		orig  any
	}
	item := func(v Item) record {
		return record{func(i string) any { return StampItem(v, i) }, func(x any) string { return ItemIssuer(x.(Item)) }, v}
	}
	content := func(v Content) record {
		return record{func(i string) any { return StampContent(v, i) }, func(x any) string { return ContentIssuer(x.(Content)) }, v}
	}
	annotation := func(v Annotation) record {
		return record{func(i string) any { return StampAnnotation(v, i) }, func(x any) string { return AnnotationIssuer(x.(Annotation)) }, v}
	}
	cases := []struct {
		name   string
		record record
		decode func([]byte) (any, error)
	}{
		{"reasoning", item(&ReasoningItem{ID: "rs_1", EncryptedContent: "sig", Extra: map[string]any{"x": 1}}), func(b []byte) (any, error) { return UnmarshalItem(b) }},
		{"unknown item", item(&UnknownItem{Type: "anthropic.redacted_thinking", Raw: json.RawMessage(`{"type":"anthropic.redacted_thinking","data":"d"}`)}), func(b []byte) (any, error) { return UnmarshalItem(b) }},
		{"unknown item without raw", item(&UnknownItem{Type: "claudecli.session", ID: "s"}), func(b []byte) (any, error) { return UnmarshalItem(b) }},
		{"output text", content(&OutputText{Text: "hi"}), func(b []byte) (any, error) { return UnmarshalContent(b) }},
		{"unknown part", content(&UnknownContent{Type: "gemini.thought", Raw: json.RawMessage(` {"type":"gemini.thought"} `)}), func(b []byte) (any, error) { return UnmarshalContent(b) }},
		{"url citation", annotation(&URLCitation{URL: "https://x"}), func(b []byte) (any, error) { return UnmarshalAnnotation(b) }},
		{"unknown annotation", annotation(&UnknownAnnotation{Type: "anthropic.char_location", Raw: json.RawMessage(`{}`)}), func(b []byte) (any, error) { return UnmarshalAnnotation(b) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.record
			before, _ := json.Marshal(r.orig)
			if got := r.read(r.orig); got != "" {
				t.Fatalf("unstamped issuer = %q", got)
			}
			s := r.stamp("anthropic/v2")
			if got := r.read(s); got != "anthropic/v2" {
				t.Fatalf("stamped issuer = %q", got)
			}
			if after, _ := json.Marshal(r.orig); string(after) != string(before) {
				t.Fatalf("original changed:\n%s\n%s", before, after)
			}
			data, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := tc.decode(data)
			if err != nil {
				t.Fatalf("decode %s: %v", data, err)
			}
			if got := r.read(decoded); got != "anthropic/v2" {
				t.Fatalf("decoded issuer = %q from %s", got, data)
			}
			restamped := r.read(stampAgain(s, "gemini"))
			if restamped != "gemini" {
				t.Fatalf("restamped issuer = %q", restamped)
			}
			if got := r.read(stampAgain(s, "")); got != "" {
				t.Fatalf("cleared issuer = %q", got)
			}
		})
	}
}

// stampAgain stamps whichever kind of record v is.
func stampAgain(v any, issuer string) any {
	switch v := v.(type) {
	case Item:
		return StampItem(v, issuer)
	case Content:
		return StampContent(v, issuer)
	case Annotation:
		return StampAnnotation(v, issuer)
	}
	return v
}

// TestForeignRecord pins the rule of docs/extensions.md section 1.6 as
// ForeignRecord and ForeignMember state it.
func TestForeignRecord(t *testing.T) {
	cases := []struct {
		own, typ, issuer string
		want             RecordAction
	}{
		{"anthropic", "reasoning", "anthropic", RecordSend},
		{"anthropic", "reasoning", "anthropic/v2", RecordSend},
		{"anthropic/v2", "reasoning", "anthropic", RecordSend},
		{"anthropic", "reasoning", "gemini", RecordLeaveOut},
		{"anthropic", "reasoning", "", RecordSend},
		{"anthropic", "anthropic.redacted_thinking", "", RecordSend},
		{"anthropic", "gemini.executable_code", "gemini", RecordLeaveOut},
		{"anthropic", "claudecli.session", "claudecli", RecordLeaveOut},
		{"anthropic", "claudecli.session", "", RecordRefuse},
		{"anthropic", "acme.thing", "", RecordRefuse},
		{"anthropic", "acme.thing", "acme", RecordLeaveOut},
		{"anthropic", "openresponses-experimental.note", "", RecordSend},
		{"anthropic", "message", "", RecordSend},
		{"chatcompletions", "anthropic.tool_reference", "anthropic", RecordLeaveOut},
	}
	for _, tc := range cases {
		if got := ForeignRecord(tc.own, tc.typ, tc.issuer); got != tc.want {
			t.Errorf("ForeignRecord(%q, %q, %q) = %d, want %d", tc.own, tc.typ, tc.issuer, got, tc.want)
		}
	}
	members := []struct {
		own, name string
		want      bool
	}{
		{"anthropic", "anthropic.top_k", false},
		{"anthropic", "gemini.top_k", true},
		{"anthropic", "acme.trace", true},
		{"anthropic", "openresponses-experimental.effort", false},
		{"anthropic", "top_k", false},
		{"gemini/v1", "gemini.cached_content", false},
	}
	for _, tc := range members {
		if got := ForeignMember(tc.own, tc.name); got != tc.want {
			t.Errorf("ForeignMember(%q, %q) = %v, want %v", tc.own, tc.name, got, tc.want)
		}
	}
	if !SameIssuer("anthropic", "anthropic./x") || SameIssuer("", "") || SameIssuer("anthropic", "gemini") {
		t.Error("SameIssuer")
	}
}
