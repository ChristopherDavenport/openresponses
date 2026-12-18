package openresponses

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ClientAdapter serves a remote Open Responses server as an [Adapter], so
// a [Client] composes with local backends: behind a [Handler] it is a
// proxy, inside a wrapper it is a fallback, a recorder's upstream or one
// leg of a fan-out.
//
// Create and Compact forward unchanged, including *Error values, so an
// upstream 429 reaches the downstream caller as a 429 with its headers.
// CreateStream pumps the upstream event stream into the sink:
//
//   - events are forwarded as they arrive, including error and
//     response.failed, so an upstream failure is reported once and in
//     the upstream's own words;
//   - sequence numbers are reassigned by the sink, because they are
//     per-stream and the downstream stream is a new one;
//   - the adapter returns an error only when the upstream transport
//     fails or the stream ends without a terminal event, in which case
//     the handler closes the downstream stream with error and
//     response.failed.
//
// The WebSocket protocol composes for free: the local Handler runs each
// turn through CreateStream, so a proxy serves WebSocket downstream over
// HTTP upstream. When the local Handler has a [ResponseStore] it inlines
// stored history and clears previous_response_id before this adapter
// runs, so the upstream server's own store is bypassed and the proxy
// owns the conversation it proxies.
//
// Rules of docs/extensions.md apply to the request before it is
// forwarded, as they do in an adapter that maps onto a provider. Media
// whose URL is a sidecar: reference is always refused (section 1.7).
//
// The adapter has no provider of its own; whoever configures it says who
// stands behind the upstream (section 1.6, pass-through adapters).
// [WithIssuer] names the upstream's issuer and [WithAcceptedIssuers] the
// issuers whose records it also takes. Once either is given:
//
//   - an input item, content part or annotation stamped with
//     openresponses-experimental.issuer by any other issuer is left out,
//     and a message left with no content is left out with it;
//   - a reasoning item with no issuer that carries encrypted_content is
//     left out, since nobody claimed its signed state (section 4);
//   - a request member or tool under a slug that is not the upstream's,
//     an accepted issuer's or the shared one is refused (section 1.5);
//   - an unstamped item or part under a slug is forwarded: the adapter
//     behind the upstream decides on it.
//
// Without either the adapter cannot know what stands behind the upstream
// and forwards every item, member and tool as given. The request the
// caller passed is never changed.
//
// With [WithIssuer] the adapter also stamps what the upstream returns
// unstamped and is the upstream's own: reasoning items, and items,
// content parts and annotations under the issuer's slug (section 4,
// Writers).
type ClientAdapter struct {
	Client *Client

	// configured is whether WithIssuer or WithAcceptedIssuers was given.
	configured bool
	// accepted are the issuers WithAcceptedIssuers named, by IssuerName.
	accepted []string
	// issuer is what WithIssuer named, "" without it.
	issuer string
	// lateOutputs is whether WithLateOutputs was given.
	lateOutputs bool
}

var _ Adapter = (*ClientAdapter)(nil)

// AdapterOption configures a [ClientAdapter].
type AdapterOption func(*ClientAdapter)

// WithIssuer names who stands behind the upstream, as an
// openresponses-experimental.issuer value, `<issuer>` or
// `<issuer>/<variant>` ("openrouter", "ollama", "openai"), as
// docs/extensions.md section 4 lets a client that knows it do.
//
// On output, a reasoning item the upstream returns with no issuer is
// stamped with it, and so is an item, content part or annotation under
// the issuer's slug (`openrouter.` for "openrouter"): in a response, in
// a compacted output and in every streamed event that carries an item
// or a response. A record the upstream stamped keeps its own issuer, so
// an Open Responses server over this library's adapters keeps theirs.
//
// On input, a record stamped with any issuer but this one and those
// [WithAcceptedIssuers] names is left out, as the ClientAdapter type
// says. Issuers compare by their `<issuer>` part ([SameIssuer]). An empty
// issuer is the same as not giving the option.
func WithIssuer(issuer string) AdapterOption {
	return func(a *ClientAdapter) {
		a.issuer = issuer
		a.configured = a.configured || issuer != ""
	}
}

// WithLateOutputs says the upstream takes a late output and the
// presentation members itself (docs/extensions.md section 9): it applies
// [Present] to what it receives and reports what it sent in place of
// items. The adapter then does not call [Present]. It forwards a
// request's offers and presentations, with their positions moved to
// where the input items they name stand after the adapter's own
// leaving out of records, and returns the presentations the upstream's
// response carries, on the response and on every event that carries
// one, with their positions moved back to the caller's input. A
// presentation that names a position outside the input it forwarded is
// dropped. With a previous_response_id the upstream's positions number
// input the adapter has not seen, so they are returned as they are.
//
// Without this option the adapter calls [Present] itself with the
// issuer [WithIssuer] names, "openresponses" when none, on the input it
// is given, before it forwards the request, and reports the
// presentations it made on the response and on the response of every
// lifecycle event; any the upstream reported are replaced, since their
// positions are in the input the adapter forwarded. History the
// upstream resolves from a previous_response_id is the upstream's to
// present; the adapter presents the input it was given.
func WithLateOutputs() AdapterOption {
	return func(a *ClientAdapter) { a.lateOutputs = true }
}

// presentIssuer is the issuer the adapter presents under.
func (a *ClientAdapter) presentIssuer() string {
	if a.issuer != "" {
		return a.issuer
	}
	return "openresponses"
}

// forwardRequest prepares req for the upstream: the late outputs and
// presentation members as [WithLateOutputs] says, the input as prepare
// does. It returns the request to send and the presentations the
// adapter made, which it reports.
func (a *ClientAdapter) forwardRequest(req Request) (Request, forwarded, error) {
	if err := a.checkMembers(req.Extra, req.Tools); err != nil {
		return req, forwarded{}, err
	}
	var made []Presentation
	if !a.lateOutputs {
		var err error
		req, made, err = Present(req, a.presentIssuer())
		if err != nil {
			return req, forwarded{}, err
		}
	}
	input, idx, err := a.prepare(req.Input)
	if err != nil {
		return req, forwarded{}, err
	}
	if a.lateOutputs {
		var err error
		if req, err = remapPresentations(req, idx); err != nil {
			return req, forwarded{}, err
		}
	}
	f := forwarded{made: made}
	if a.lateOutputs && req.PreviousResponseID == "" {
		f.back = idx
		f.mapBack = true
	}
	req.Input = input
	return req, f, nil
}

// forwarded is what the adapter keeps of a forwarded request to shape
// the response: the presentations it made, and, with [WithLateOutputs],
// the caller's position of each item it forwarded.
type forwarded struct {
	made    []Presentation
	back    []int
	mapBack bool
}

// remapPresentations moves the positions of the request's offers and
// presentations from the original input to the input after the items
// idx (original positions, ascending) are kept; a position of an item
// left out is dropped, and an entry left with none is dropped.
func remapPresentations(req Request, idx []int) (Request, error) {
	if len(idx) == len(req.Input) {
		return req, nil
	}
	newPos := make(map[int]int, len(idx))
	for n, o := range idx {
		newPos[o] = n
	}
	for _, member := range []string{MemberOffers, MemberPresentations} {
		if _, ok := req.Extra[member]; !ok {
			continue
		}
		var ps []Presentation
		var err error
		if member == MemberOffers {
			ps, err = RequestOffers(req)
		} else {
			ps, err = RequestPresentations(req)
		}
		if err != nil {
			return req, err
		}
		if err := validatePresentations(ps, len(req.Input), member); err != nil {
			return req, err
		}
		var out []Presentation
		for _, p := range ps {
			var of []int
			for _, pos := range p.Of {
				if n, ok := newPos[pos]; ok {
					of = append(of, n)
				}
			}
			if len(of) > 0 {
				p.Of = of
				out = append(out, p)
			}
		}
		if member == MemberOffers {
			req = WithOffers(req, out)
		} else {
			req = WithPresentations(req, out)
		}
	}
	return req, nil
}

// reportPresentations sets what the adapter made on resp, replacing any
// the upstream reported; with [WithLateOutputs] it moves the positions
// of what the upstream reported back to the caller's input instead.
func (a *ClientAdapter) reportPresentations(resp *Response, f forwarded) {
	if resp == nil {
		return
	}
	if !a.lateOutputs {
		SetResponsePresentations(resp, f.made)
		return
	}
	if !f.mapBack {
		return
	}
	if _, ok := resp.Extra[MemberPresentations]; !ok {
		return
	}
	ps, err := ResponsePresentations(resp)
	if err != nil {
		SetResponsePresentations(resp, nil)
		return
	}
	var out []Presentation
next:
	for _, p := range ps {
		of := make([]int, len(p.Of))
		for i, pos := range p.Of {
			if pos < 0 || pos >= len(f.back) {
				continue next
			}
			of[i] = f.back[pos]
		}
		p.Of = of
		out = append(out, p)
	}
	SetResponsePresentations(resp, out)
}

// WithAcceptedIssuers names the issuers whose records the upstream takes
// besides its own, by `<issuer>` ("anthropic", or "anthropic." as a
// slug): an Open Responses server over the Claude adapter takes
// "anthropic", and a server that routes each model to its own adapter
// takes the issuer of each, since the adapter it routes to applies
// docs/extensions.md section 1.6 itself. With no issuers the upstream
// takes none but its own, which is right for an upstream that is a
// provider's own API. Without this option and [WithIssuer] nothing is
// left out: the adapter cannot tell what the upstream takes.
func WithAcceptedIssuers(issuers ...string) AdapterOption {
	return func(a *ClientAdapter) {
		a.configured = true
		for _, s := range issuers {
			a.accepted = append(a.accepted, IssuerName(s))
		}
	}
}

// accepts reports whether the upstream takes a record issuer stamped.
func (a *ClientAdapter) accepts(issuer string) bool {
	return SameIssuer(issuer, a.issuer) || slices.Contains(a.accepted, IssuerName(issuer))
}

// leaveOut reports whether a record stamped with issuer is left out of
// the input: another issuer's, once the adapter is configured.
func (a *ClientAdapter) leaveOut(issuer string) bool {
	return a.configured && issuer != "" && !a.accepts(issuer)
}

// foreignMember reports whether a request member or tool type is a
// setting for a provider the upstream does not take: under a slug that is
// not the upstream's, an accepted issuer's or the shared one.
func (a *ClientAdapter) foreignMember(name string) bool {
	slug := TypeSlug(name)
	if !a.configured || slug == "" || shared(slug) {
		return false
	}
	return !a.accepts(slug)
}

// own reports whether an unstamped type the upstream returned is its own
// record under the slug of [WithIssuer]'s issuer.
func (a *ClientAdapter) own(typ string) bool {
	return a.issuer != "" && TypeSlug(typ) == IssuerName(a.issuer)
}

// stamp returns item with [WithIssuer]'s issuer set when it is the
// upstream's own record and carries none: a reasoning item, or an item
// under the issuer's slug, as a copy. A message's parts and annotations
// under that slug are stamped in place: the item is the upstream's,
// decoded for this call. Anything else is returned as it is.
func (a *ClientAdapter) stamp(item Item) Item {
	if a.issuer == "" {
		return item
	}
	switch it := item.(type) {
	case *ReasoningItem:
		if it.Issuer() == "" {
			return StampItem(it, a.issuer)
		}
	case *UnknownItem:
		if a.own(it.Type) && ItemIssuer(it) == "" {
			return StampItem(it, a.issuer)
		}
	case *Message:
		for i, c := range it.Content {
			switch c := c.(type) {
			case *UnknownContent:
				if a.own(c.Type) && ContentIssuer(c) == "" {
					it.Content[i] = StampContent(c, a.issuer)
				}
			case *OutputText:
				for j, ann := range c.Annotations {
					if a.own(ann.AnnotationType()) && AnnotationIssuer(ann) == "" {
						c.Annotations[j] = StampAnnotation(ann, a.issuer)
					}
				}
			}
		}
	}
	return item
}

// stampItems stamps each item in items, in place: the items are the
// upstream's, decoded for this call.
func (a *ClientAdapter) stampItems(items Items) {
	for i, item := range items {
		items[i] = a.stamp(item)
	}
}

// stampEvent stamps the records an upstream event carries: the item of
// response.output_item.added and .done, and the output of a response the
// lifecycle events carry.
func (a *ClientAdapter) stampEvent(ev StreamEvent) {
	if a.issuer == "" {
		return
	}
	var resp *Response
	switch e := ev.(type) {
	case *OutputItemAddedEvent:
		e.Item = a.stamp(e.Item)
	case *OutputItemDoneEvent:
		e.Item = a.stamp(e.Item)
	case *ResponseCreatedEvent:
		resp = e.Response
	case *ResponseQueuedEvent:
		resp = e.Response
	case *ResponseInProgressEvent:
		resp = e.Response
	case *ResponseCompletedEvent:
		resp = e.Response
	case *ResponseFailedEvent:
		resp = e.Response
	case *ResponseIncompleteEvent:
		resp = e.Response
	}
	if resp != nil {
		a.stampItems(resp.Output)
	}
}

// presentEvent reports the presentations the adapter made on the
// response a lifecycle event carries.
func (a *ClientAdapter) presentEvent(ev StreamEvent, f forwarded) {
	switch e := ev.(type) {
	case *ResponseCreatedEvent:
		a.reportPresentations(e.Response, f)
	case *ResponseQueuedEvent:
		a.reportPresentations(e.Response, f)
	case *ResponseInProgressEvent:
		a.reportPresentations(e.Response, f)
	case *ResponseCompletedEvent:
		a.reportPresentations(e.Response, f)
	case *ResponseFailedEvent:
		a.reportPresentations(e.Response, f)
	case *ResponseIncompleteEvent:
		a.reportPresentations(e.Response, f)
	}
}

// checkMembers refuses a request member or tool [foreignMember] reports,
// as docs/extensions.md section 1.5 refuses a setting meant for another
// provider. Members in sorted order, so the same request is refused for
// the same member.
func (a *ClientAdapter) checkMembers(extra map[string]any, tools Tools) error {
	for _, key := range slices.Sorted(maps.Keys(extra)) {
		if a.foreignMember(key) {
			return InvalidRequest(CodeUnsupportedParameter,
				key+" is a setting for a provider the upstream does not take", key)
		}
	}
	for i, t := range tools {
		if a.foreignMember(t.ToolType()) {
			param := fmt.Sprintf("tools[%d].type", i)
			return InvalidRequest(CodeUnsupportedParameter,
				t.ToolType()+" is a tool of a provider the upstream does not take", param)
		}
	}
	return nil
}

// prepare returns the input to forward: the input without the records
// [leaveOut] reports, an unclaimed reasoning item's signed state, and a
// message left with no content. It refuses a sidecar: reference first.
// The items it changes are copies; input is not changed.
// It also returns the positions in input of the items it kept, in order.
func (a *ClientAdapter) prepare(input Items) (Items, []int, error) {
	for i, item := range input {
		if err := sidecarItem(item, fmt.Sprintf("input[%d]", i)); err != nil {
			return nil, nil, err
		}
	}
	var out Items
	idx := make([]int, 0, len(input))
	for pos, item := range input {
		if a.leaveOut(ItemIssuer(item)) {
			continue
		}
		switch it := item.(type) {
		case *ReasoningItem:
			if a.configured && it.Issuer() == "" && it.EncryptedContent != "" {
				continue
			}
		case *Message:
			if kept, changed := a.keep(it.Content); changed {
				if len(kept) == 0 {
					continue
				}
				cp := *it
				cp.Content = kept
				item = &cp
			}
		case *FunctionCallOutput:
			if kept, changed := a.keep(it.Output.Parts); changed {
				// The output is sent without the part: its call needs an
				// answer. With no part left it is the empty string, which
				// every upstream takes, rather than an empty array.
				cp := *it
				cp.Output.Parts = kept
				if len(kept) == 0 {
					cp.Output = FunctionCallOutputData{}
				}
				item = &cp
			}
		}
		out = append(out, item)
		idx = append(idx, pos)
	}
	return out, idx, nil
}

// keep returns contents without the parts [leaveOut] reports, and
// output_text without such annotations, and whether anything was left
// out. A part it changes is a copy.
func (a *ClientAdapter) keep(contents Contents) (Contents, bool) {
	kept := Contents{}
	changed := false
	for _, c := range contents {
		if a.leaveOut(ContentIssuer(c)) {
			changed = true
			continue
		}
		if t, ok := c.(*OutputText); ok {
			if anns := a.keepAnnotations(t.Annotations); len(anns) != len(t.Annotations) {
				cp := *t
				cp.Annotations = anns
				kept = append(kept, &cp)
				changed = true
				continue
			}
		}
		kept = append(kept, c)
	}
	return kept, changed
}

// keepAnnotations returns annotations without those [leaveOut] reports,
// such as Claude's citation locations, which another upstream refuses as
// an unknown type.
func (a *ClientAdapter) keepAnnotations(anns Annotations) Annotations {
	kept := Annotations{}
	for _, ann := range anns {
		if a.leaveOut(AnnotationIssuer(ann)) {
			continue
		}
		kept = append(kept, ann)
	}
	return kept
}

// sidecarItem refuses a sidecar: reference in the media of a message or
// a function output (docs/extensions.md section 1.7). The reference
// names a blob in a session store, which the writer resolves before it
// sends; no upstream can fetch it.
func sidecarItem(item Item, p string) error {
	var contents Contents
	switch it := item.(type) {
	case *Message:
		contents, p = it.Content, p+".content"
	case *FunctionCallOutput:
		contents, p = it.Output.Parts, p+".output"
	}
	for j, c := range contents {
		pp := fmt.Sprintf("%s[%d]", p, j)
		var fields [][2]string
		switch c := c.(type) {
		case *InputImage:
			fields = [][2]string{{"image_url", c.ImageURL}}
		case *InputFile:
			fields = [][2]string{{"file_url", c.FileURL}, {"file_data", c.FileData}}
		case *InputVideo:
			fields = [][2]string{{"video_url", c.VideoURL}}
		}
		for _, f := range fields {
			// A URL parser strips leading and trailing C0 controls and
			// spaces before reading the scheme, so the match does too.
			v := strings.TrimFunc(f[1], func(r rune) bool { return r <= ' ' })
			if len(v) >= len("sidecar:") && strings.EqualFold(v[:len("sidecar:")], "sidecar:") {
				param := pp + "." + f[0]
				return InvalidRequest(CodeInvalidValue, param+" is a sidecar: reference to a session store's blob; the writer resolves it to the media's bytes before sending, and the adapter never forwards it", param)
			}
		}
	}
	return nil
}

// AsAdapter returns the client as an [Adapter]. See [ClientAdapter].
func (c *Client) AsAdapter(opts ...AdapterOption) *ClientAdapter {
	a := &ClientAdapter{Client: c}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

// Create forwards the request.
func (a *ClientAdapter) Create(ctx context.Context, req Request) (*Response, error) {
	req, f, err := a.forwardRequest(req)
	if err != nil {
		return nil, err
	}
	resp, err := a.Client.Create(ctx, req)
	if resp != nil && a.issuer != "" {
		a.stampItems(resp.Output)
	}
	a.reportPresentations(resp, f)
	return resp, err
}

// Compact forwards the request. Without [WithLateOutputs] it first runs
// [Present] on the items it was given, so a late output is sent
// compacted as its frame, and discards the presentations it made, since
// a [CompactResponse] has no place for them. With the option the
// upstream does that: the members are forwarded, their positions moved
// past the records the adapter leaves out.
func (a *ClientAdapter) Compact(ctx context.Context, req CompactRequest) (*CompactResponse, error) {
	if err := a.checkMembers(req.Extra, nil); err != nil {
		return nil, err
	}
	as := Request{Input: req.Input, Extra: req.Extra}
	if !a.lateOutputs {
		var err error
		if as, _, err = Present(as, a.presentIssuer()); err != nil {
			return nil, err
		}
	}
	input, idx, err := a.prepare(as.Input)
	if err != nil {
		return nil, err
	}
	if a.lateOutputs {
		if as, err = remapPresentations(as, idx); err != nil {
			return nil, err
		}
	}
	req.Extra = as.Extra
	req.Input = input
	resp, err := a.Client.Compact(ctx, req)
	if resp != nil && a.issuer != "" {
		a.stampItems(resp.Output)
	}
	return resp, err
}

// CreateStream forwards the request and pumps the upstream events into
// sink. An error event is forwarded with the header filter every error
// from a peer gets (see [Error.Headers]): its payload keeps only the
// headers that describe a failure, and no other spelling of headers.
func (a *ClientAdapter) CreateStream(ctx context.Context, req Request, sink EventSink) error {
	req, f, err := a.forwardRequest(req)
	if err != nil {
		return err
	}
	stream, err := a.Client.CreateStream(ctx, req)
	if err != nil {
		return err
	}
	defer stream.Close()
	var lastError *ErrorEvent
	for ev := range stream.Events() {
		if e, ok := ev.(*ErrorEvent); ok {
			cp := *e
			cp.Error = e.Error.forwardable()
			// Read as Client reads an HTTP error (section 6).
			cp.Error.Code, cp.Error.Type = quota(e.Status, cp.Error.Code, cp.Error.Type)
			cp.Extra = cloneExtra(e.Extra)
			lastError = &cp
			ev = &cp
		}
		a.stampEvent(ev)
		a.presentEvent(ev, f)
		if err := sink.Send(ev); err != nil {
			return err
		}
	}
	err = stream.Err()
	if err == nil {
		return nil
	}
	// An upstream that sent an error event and then dropped the stream
	// has already said why; surface that reason rather than the
	// truncation so the downstream caller sees the real cause.
	if lastError != nil && err == ErrTruncatedStream {
		return lastError.Err()
	}
	return err
}
