package openresponses

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
)

// This file holds the issuer rule of docs/extensions.md sections 1.5,
// 1.6 and 4: a provider stamps every item, content part and annotation
// that is its own record with [MemberIssuer], and an adapter sends such a
// record to its provider only when the issuer is its own.

// ItemIssuer returns the [MemberIssuer] item carries, `<issuer>` or
// `<issuer>/<variant>`, or "" when it carries none. It reads the Extra
// field of a known item and the raw bytes of an [UnknownItem].
func ItemIssuer(item Item) string { return issuerOf(item) }

// ContentIssuer returns the [MemberIssuer] a content part carries, or ""
// when it carries none. It reads the Extra field of a known part and the
// raw bytes of an [UnknownContent].
func ContentIssuer(c Content) string { return issuerOf(c) }

// AnnotationIssuer returns the [MemberIssuer] an annotation carries, or
// "" when it carries none. It reads the Extra field of a known annotation
// and the raw bytes of an [UnknownAnnotation].
func AnnotationIssuer(a Annotation) string { return issuerOf(a) }

// StampItem returns a copy of item whose [MemberIssuer] is issuer; an
// empty issuer removes the member. item itself is not changed. The copy
// is shallow but for its Extra map, or its raw bytes for an
// [UnknownItem]. An item with neither (a type defined outside this
// package) is returned as it is.
func StampItem(item Item, issuer string) Item {
	if out, ok := stamped(item, issuer); ok {
		return out.(Item)
	}
	return item
}

// StampContent returns a copy of c whose [MemberIssuer] is issuer, as
// [StampItem] does for an item.
func StampContent(c Content, issuer string) Content {
	if out, ok := stamped(c, issuer); ok {
		return out.(Content)
	}
	return c
}

// StampAnnotation returns a copy of a whose [MemberIssuer] is issuer, as
// [StampItem] does for an item.
func StampAnnotation(a Annotation, issuer string) Annotation {
	if out, ok := stamped(a, issuer); ok {
		return out.(Annotation)
	}
	return a
}

// IssuerName returns the `<issuer>` part of an issuer value, the slug its
// provider's extensions are defined under: "anthropic" for
// "anthropic/v2". A trailing dot is dropped, so a slug given as
// "anthropic." names the same issuer.
func IssuerName(issuer string) string {
	name, _, _ := strings.Cut(issuer, "/")
	return strings.TrimSuffix(name, ".")
}

// SameIssuer reports whether two issuer values name the same issuer,
// comparing their `<issuer>` parts. An empty value names nobody and is
// never the same as another.
func SameIssuer(a, b string) bool {
	return a != "" && b != "" && IssuerName(a) == IssuerName(b)
}

// TypeSlug returns the slug a type or member name carries, without its
// dot ("anthropic" for "anthropic.redacted_thinking"), or "" when the
// name carries none. The shared slug [ExtensionSlug] is returned as
// "openresponses-experimental".
func TypeSlug(name string) string {
	slug, _, ok := strings.Cut(name, ".")
	if !ok {
		return ""
	}
	return slug
}

// shared reports whether a slug is the shared one, [ExtensionSlug].
func shared(slug string) bool { return slug+"." == ExtensionSlug }

// RecordAction is what docs/extensions.md section 1.6 has an adapter do
// with an input item, content part or annotation.
type RecordAction int

const (
	// RecordSend: the adapter maps the record as it maps any other. It
	// is its own provider's record, or a standard or shared type, which
	// the adapter sends or refuses by its own rules.
	RecordSend RecordAction = iota
	// RecordLeaveOut: another issuer's record. The adapter leaves it out
	// of what it sends, or renders its content as text where section 1.6
	// allows, and never refuses the request for it. Reasoning another
	// issuer stamped is left out or sent as summary text (section 4).
	RecordLeaveOut
	// RecordRefuse: a slugged type that no issuer claimed and that is
	// not under the adapter's own slug. The adapter refuses it as
	// PLAN rule 3 says, with param naming its type.
	RecordRefuse
)

// ForeignRecord applies the rule of docs/extensions.md section 1.6 for an
// adapter whose issuer is own (`<issuer>`, the slug its extensions are
// defined under), to a record of type typ that carries issuer
// ([ItemIssuer], [ContentIssuer], [AnnotationIssuer]):
//
//   - stamped with own's `<issuer>`: [RecordSend];
//   - stamped with any other issuer: [RecordLeaveOut];
//   - not stamped, with no slug, the shared slug or own's slug:
//     [RecordSend];
//   - not stamped, under any other slug: [RecordRefuse].
//
// Reasoning with no issuer is [RecordSend] here; the adapter replays no
// signed state from it (section 4, rule 3).
func ForeignRecord(own, typ, issuer string) RecordAction {
	if issuer != "" {
		if SameIssuer(issuer, own) {
			return RecordSend
		}
		return RecordLeaveOut
	}
	slug := TypeSlug(typ)
	if slug == "" || shared(slug) || slug == IssuerName(own) {
		return RecordSend
	}
	return RecordRefuse
}

// ForeignMember reports whether a request member or tool type is a
// setting for another provider, which an adapter whose issuer is own
// refuses with invalid_request naming it (docs/extensions.md section
// 1.5): a name under a slug that is neither own's nor the shared one.
func ForeignMember(own, name string) bool {
	slug := TypeSlug(name)
	return slug != "" && !shared(slug) && slug != IssuerName(own)
}

// issuerOf reads [MemberIssuer] from an unknown type's raw bytes or a
// known type's Extra field.
func issuerOf(v any) string {
	switch u := v.(type) {
	case *UnknownItem:
		return rawIssuer(u.Raw)
	case *UnknownContent:
		return rawIssuer(u.Raw)
	case *UnknownAnnotation:
		return rawIssuer(u.Raw)
	}
	if f, ok := extraField(v); ok {
		s, _ := f.Interface().(map[string]any)[MemberIssuer].(string)
		return s
	}
	return ""
}

// rawIssuer reads [MemberIssuer] from an object's bytes.
func rawIssuer(raw json.RawMessage) string {
	if len(raw) == 0 || !bytes.Contains(raw, []byte(MemberIssuer)) {
		return ""
	}
	var head map[string]json.RawMessage
	if json.Unmarshal(raw, &head) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(head[MemberIssuer], &s)
	return s
}

// extraField returns the settable Extra map field of a pointer to a
// struct that has one.
func extraField(v any) (reflect.Value, bool) {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		return reflect.Value{}, false
	}
	f := rv.Elem().FieldByName("Extra")
	if !f.IsValid() || f.Type() != reflect.TypeFor[map[string]any]() {
		return reflect.Value{}, false
	}
	return f, true
}

// stamped returns a copy of v with [MemberIssuer] set to issuer, or
// removed when issuer is empty, and whether v is a type that can carry
// it.
func stamped(v any, issuer string) (any, bool) {
	switch u := v.(type) {
	case *UnknownItem:
		cp := *u
		raw, err := withRawMember(u, issuer)
		if err != nil {
			return v, false
		}
		cp.Raw = raw
		return &cp, true
	case *UnknownContent:
		cp := *u
		raw, err := withRawMember(u, issuer)
		if err != nil {
			return v, false
		}
		cp.Raw = raw
		return &cp, true
	case *UnknownAnnotation:
		cp := *u
		raw, err := withRawMember(u, issuer)
		if err != nil {
			return v, false
		}
		cp.Raw = raw
		return &cp, true
	}
	if _, ok := extraField(v); !ok {
		return v, false
	}
	rv := reflect.ValueOf(v)
	cp := reflect.New(rv.Elem().Type())
	cp.Elem().Set(rv.Elem())
	f := cp.Elem().FieldByName("Extra")
	extra := cloneExtra(f.Interface().(map[string]any))
	if issuer == "" {
		delete(extra, MemberIssuer)
	} else {
		setExtra(&extra, MemberIssuer, issuer)
	}
	if len(extra) == 0 {
		extra = nil
	}
	f.Set(reflect.ValueOf(extra))
	return cp.Interface(), true
}

// withRawMember returns v's encoding with [MemberIssuer] set to issuer,
// or removed when issuer is empty. A new member is added at the end of
// the object, so the bytes before it stay as they were.
func withRawMember(v json.Marshaler, issuer string) (json.RawMessage, error) {
	data, err := v.MarshalJSON()
	if err != nil {
		return nil, err
	}
	data = bytes.TrimSpace(data)
	if rawIssuer(data) == "" && issuer == "" {
		return data, nil
	}
	if rawIssuer(data) == "" && issuer != "" && bytes.HasSuffix(data, []byte("}")) {
		value, _ := json.Marshal(issuer)
		body := bytes.TrimSpace(data[:len(data)-1])
		out := append([]byte(nil), body...)
		if !bytes.HasSuffix(body, []byte("{")) {
			out = append(out, ',')
		}
		out = append(out, '"')
		out = append(out, MemberIssuer...)
		out = append(out, `":`...)
		out = append(out, value...)
		out = append(out, '}')
		return out, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, err
	}
	if issuer == "" {
		delete(obj, MemberIssuer)
	} else {
		obj[MemberIssuer], _ = json.Marshal(issuer)
	}
	return json.Marshal(obj)
}
