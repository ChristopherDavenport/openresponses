package gemini

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"iter"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChristopherDavenport/openresponses"
	"google.golang.org/genai"
)

// CreateStream runs one GenerateContent call and streams it to sink.
// Gemini's parts map onto the Emitter's items in order: text opens or
// extends a message, thoughts open or extend a reasoning item, a
// function call arrives whole and is emitted in one step, and any other
// part becomes a gemini.* extension item. The candidate's finish reason
// ends the response. A response Gemini cuts with finish reason
// CONTINUATION is continued, up to the configured number of
// continuations: the request is sent again with the continuation token
// and the next request's output goes on in the same response.
func (a *Adapter) CreateStream(ctx context.Context, req openresponses.Request, sink openresponses.EventSink) error {
	req, made, err := openresponses.Present(req, issuer)
	if err != nil {
		return err
	}
	contents, cfg, err := encodeRequest(req, a.thinking)
	if err != nil {
		return err
	}
	if a.forwardExtra {
		forwardExtra(cfg, forwardable(req.Extra))
	}
	d := &decoder{}
	resp := openresponses.NewResponse(req)
	openresponses.SetResponsePresentations(resp, made)
	d.em = openresponses.NewEmitter(openresponses.EventSinkFunc(func(ev openresponses.StreamEvent) error {
		d.annotate(ev)
		return sink.Send(ev)
	}), resp)
	for hop := 0; ; hop++ {
		if err := d.hop(a.client.Models.GenerateContentStream(ctx, req.Model, contents, cfg)); err != nil {
			return err
		}
		if d.token == nil {
			// The response ended with a terminal event.
			return nil
		}
		// The next request is this one with the token: maxOutputTokens
		// stays the caller's value, since Gemini counts it across the
		// continued requests and requires it never to shrink (API
		// reference, Candidate.finishReason CONTINUATION). The SDK's own
		// loop sends it unchanged too (genai v1.77.0 continuation.go:342-351,
		// prepareContinuationConfig).
		next := *cfg
		if req.MaxOutputTokens != nil {
			// When the output so far, thinking included, has spent it,
			// another request can produce nothing; this is the caller's
			// own cut, and reads as one.
			if u := d.em.Response().Usage; u != nil && u.OutputTokens >= *req.MaxOutputTokens {
				return d.em.Incomplete(openresponses.IncompleteReasonMaxOutputTokens)
			}
		}
		if hop >= a.continuations || len(d.token) == 0 {
			d.cut = true
			return d.em.Incomplete(openresponses.IncompleteReasonMaxOutputTokens)
		}
		next.ContinuationToken = d.token
		cfg = &next
		d.sent, d.checkpoint, d.token = d.token, nil, nil
	}
}

// hop drains one GenerateContent stream into the emitter. It returns
// nil once a terminal event has been sent or the stream ended with
// finish reason CONTINUATION, which leaves d.token non-nil.
func (d *decoder) hop(stream iter.Seq2[*genai.GenerateContentResponse, error]) error {
	// Each request numbers its own parts from zero.
	d.partAt, d.kind, d.partStarts = -1, "", map[int]int{}
	defer func() {
		// The next request's usage is its own, added to this one's.
		d.prior = d.em.Response().Usage
	}()
	for chunk, err := range stream {
		if err != nil {
			return mapError(err)
		}
		done, err := d.chunk(chunk)
		if err != nil || done {
			return err
		}
	}
	return openresponses.ServerError("truncated_stream", "the Gemini stream ended without a finish reason")
}

// cutMember is the incomplete_details member naming Gemini's finish
// reason when a CONTINUATION cut ends the response, which tells it from
// a MAX_TOKENS cut: a larger max_output_tokens does not help there, more
// continuations do.
const cutMember = slug + "finish_reason"

// annotate sets the members the Emitter has no call for on an event's
// response before the event is sent, so the event carries them as the
// final response does.
func (d *decoder) annotate(ev openresponses.StreamEvent) {
	if ev, ok := ev.(*openresponses.ResponseIncompleteEvent); ok && d.cut {
		if details := ev.Response.IncompleteDetails; details != nil {
			if details.Extra == nil {
				details.Extra = map[string]any{}
			}
			details.Extra[cutMember] = string(genai.FinishReasonContinuation)
		}
	}
}

// decoder folds GenerateContent chunks into Emitter calls. At most one
// writer is open at a time, matching Gemini's sequential parts. It lives
// for the whole response, across the requests a continuation makes, so
// an item one request leaves open is extended by the next.
type decoder struct {
	em        *openresponses.Emitter
	msg       *openresponses.MessageWriter
	reasoning *openresponses.ReasoningWriter
	// cited is the byte offset in the open message's text after the
	// last citation, so grounding segments are located in order.
	cited int
	// partAt is the index of this request's current part, as Gemini
	// numbers the parts of its response, and kind its kind; streamed
	// text, or thought, that follows the same kind extends the part.
	partAt int
	kind   string
	// partStarts holds, for each text part of this request, the byte
	// offset in the open message's text where the part began. Gemini's
	// segment offsets count from the start of the part they name
	// (Segment.StartIndex), and the message may hold earlier parts' and
	// earlier requests' text.
	partStarts map[int]int
	seen       bool
	// prior is the usage of the requests before this one. Within a
	// request each chunk's usage metadata is its running total, so it
	// replaces the last; across requests the totals are added.
	prior *openresponses.Usage
	// token is set, non-nil, when a request ended with finish reason
	// CONTINUATION, to the token to continue from: empty when there is
	// none, or when it is the token that request was sent with.
	token []byte
	// checkpoint is the latest continuation token a chunk of this
	// request carried, and sent the token this request was sent with.
	checkpoint, sent []byte
	// cut is set when a CONTINUATION cut ends the response incomplete.
	cut bool
}

// chunk applies one response chunk. It reports true once a terminal
// event has been sent, or when the chunk ends the request with finish
// reason CONTINUATION, which sets d.token and sends nothing.
func (d *decoder) chunk(chunk *genai.GenerateContentResponse) (bool, error) {
	if !d.seen {
		d.seen = true
		// Before the first event, so response.created carries it.
		if chunk.ModelVersion != "" {
			d.em.Response().Model = chunk.ModelVersion
		}
	}
	if chunk.UsageMetadata != nil {
		d.em.Response().Usage = addUsage(d.prior, usage(chunk.UsageMetadata))
		if tier, ok := servedTier(chunk.UsageMetadata.TrafficType); ok {
			d.em.Response().ServiceTier = tier
		}
	}
	if fb := chunk.PromptFeedback; fb != nil && fb.BlockReason != "" {
		// The input was refused before generation; there are no candidates.
		return true, d.em.Incomplete(openresponses.IncompleteReasonContentFilter)
	}
	if len(chunk.Candidates) == 0 {
		return false, nil
	}
	c := chunk.Candidates[0]
	if len(c.ContinuationToken) > 0 {
		d.checkpoint = c.ContinuationToken
	}
	if c.Content != nil {
		for _, p := range c.Content.Parts {
			kind := partKind(p)
			next := kind != "" && (kind != d.kind || kind != "text" && kind != "thought")
			if next {
				d.partAt++
				d.kind = kind
			}
			if err := d.part(p); err != nil {
				return false, err
			}
			if next && kind == "text" && d.msg != nil {
				d.partStarts[d.partAt] = len(messageText(d.msg)) - len(p.Text)
			}
		}
	}
	if c.LogprobsResult != nil && d.msg != nil {
		if err := d.msg.Logprobs(logprobs(c.LogprobsResult)...); err != nil {
			return false, err
		}
	}
	if c.GroundingMetadata != nil {
		if err := d.ground(c.GroundingMetadata); err != nil {
			return false, err
		}
	}
	if c.FinishReason == "" {
		return false, nil
	}
	if c.FinishReason == genai.FinishReasonContinuation {
		// Not an end: CreateStream decides whether to continue. The open
		// item stays open for the next request to extend. The token is
		// the latest checkpoint, the finishing chunk's own when it has
		// one, and a request that ends on the token it was sent with
		// made no progress, as genai v1.77.0 decides in
		// continuation.go:215-219 (observe) and 307-316 (nextResumeToken).
		d.token = []byte{}
		if len(d.checkpoint) > 0 && !bytes.Equal(d.checkpoint, d.sent) {
			d.token = d.checkpoint
		}
		return true, nil
	}
	return true, d.finish(c)
}

// part routes one part to the right writer. A thought signature on a
// part that is not itself a thought (the shape Gemini 3 uses: the
// signature rides on the first part after thinking) is carried by a
// reasoning item emitted just before that part, so the request encoder
// can put it back where it came from.
func (d *decoder) part(p *genai.Part) error {
	if len(p.ThoughtSignature) > 0 && !p.Thought {
		r, err := d.openReasoning()
		if err != nil {
			return err
		}
		r.EncryptedContent(base64.StdEncoding.EncodeToString(p.ThoughtSignature))
		if err := d.closeOpen(); err != nil {
			return err
		}
	}
	switch {
	case p.FunctionCall != nil:
		if err := d.closeOpen(); err != nil {
			return err
		}
		args := "{}"
		if p.FunctionCall.Args != nil {
			data, err := json.Marshal(p.FunctionCall.Args)
			if err != nil {
				return openresponses.ServerError("invalid_upstream_response", "function call arguments: "+err.Error())
			}
			args = string(data)
		}
		w, err := d.em.FunctionCall(p.FunctionCall.ID, p.FunctionCall.Name)
		if err != nil {
			return err
		}
		if err := w.Arguments(args); err != nil {
			return err
		}
		return w.Close()
	case p.Thought:
		r, err := d.openReasoning()
		if err != nil {
			return err
		}
		if p.Text != "" {
			if err := r.Summary(p.Text); err != nil {
				return err
			}
		}
		if len(p.ThoughtSignature) > 0 {
			r.EncryptedContent(base64.StdEncoding.EncodeToString(p.ThoughtSignature))
		}
		return nil
	case p.Text != "":
		m, err := d.openMessage()
		if err != nil {
			return err
		}
		return m.Text(p.Text)
	case p.ExecutableCode != nil:
		return d.extension("executable_code", p)
	case p.CodeExecutionResult != nil:
		return d.extension("code_execution_result", p)
	case p.InlineData != nil:
		return d.extension("inline_data", p)
	case p.FileData != nil:
		return d.extension("file_data", p)
	}
	// An empty part carries nothing worth an event.
	return nil
}

// extension emits a part the specification has no item for as
// {"type": "gemini.<kind>", "id", "status", "part": <part>,
// "openresponses-experimental.issuer": "gemini"}, the shape the request
// encoder replays, stamped as this adapter's own record
// (docs/extensions.md section 1.6).
func (d *decoder) extension(kind string, p *genai.Part) error {
	if err := d.closeOpen(); err != nil {
		return err
	}
	part, err := json.Marshal(p)
	if err != nil {
		return openresponses.ServerError("invalid_upstream_response", kind+" part: "+err.Error())
	}
	item := &openresponses.UnknownItem{Type: slug + kind, ID: openresponses.NewID("gx"), Status: openresponses.StatusCompleted}
	item.Raw, err = json.Marshal(struct {
		Type   string               `json:"type"`
		ID     string               `json:"id"`
		Status openresponses.Status `json:"status"`
		Part   json.RawMessage      `json:"part"`
		Issuer string               `json:"openresponses-experimental.issuer"`
	}{item.Type, item.ID, item.Status, part, issuer})
	if err != nil {
		return err
	}
	return d.em.Item(item)
}

func (d *decoder) openMessage() (*openresponses.MessageWriter, error) {
	if d.msg != nil {
		return d.msg, nil
	}
	if err := d.closeOpen(); err != nil {
		return nil, err
	}
	m, err := d.em.Message(openresponses.PhaseFinalAnswer)
	if err != nil {
		return nil, err
	}
	d.msg = m
	d.cited = 0
	// Parts recorded so far put their text in a message now closed.
	clear(d.partStarts)
	return m, nil
}

func (d *decoder) openReasoning() (*openresponses.ReasoningWriter, error) {
	if d.reasoning != nil {
		return d.reasoning, nil
	}
	if err := d.closeOpen(); err != nil {
		return nil, err
	}
	r, err := d.em.Reasoning()
	if err != nil {
		return nil, err
	}
	// Every reasoning item names its issuer, so its signature is sent
	// back here and nowhere else.
	r.Item().SetIssuer(issuer)
	d.reasoning = r
	return r, nil
}

func (d *decoder) closeOpen() error {
	switch {
	case d.msg != nil:
		m := d.msg
		d.msg = nil
		return m.Close()
	case d.reasoning != nil:
		r := d.reasoning
		d.reasoning = nil
		return r.Close()
	}
	return nil
}

// ground turns grounding supports into url_citation annotations on the
// open message. Gemini locates a support by the cited text and byte
// offsets within a part; the specification wants character offsets
// within the message, so each segment is found in the message text and
// converted. Citations that reach us with no message open get one, so
// nothing is lost.
func (d *decoder) ground(gm *genai.GroundingMetadata) error {
	if len(gm.GroundingSupports) == 0 {
		return nil
	}
	m, err := d.openMessage()
	if err != nil {
		return err
	}
	text := messageText(m)
	for _, support := range gm.GroundingSupports {
		if support == nil || support.Segment == nil {
			continue
		}
		// A part this request put no text into the open message is not
		// moved on: its offsets read from the message's start.
		start, end := locate(text, support.Segment, &d.cited, d.partStarts[int(support.Segment.PartIndex)])
		for _, i := range support.GroundingChunkIndices {
			if int(i) >= len(gm.GroundingChunks) || gm.GroundingChunks[i] == nil || gm.GroundingChunks[i].Web == nil {
				continue
			}
			web := gm.GroundingChunks[i].Web
			if err := m.Annotation(&openresponses.URLCitation{URL: web.URI, Title: web.Title, StartIndex: start, EndIndex: end}); err != nil {
				return err
			}
		}
	}
	return nil
}

func messageText(m *openresponses.MessageWriter) string {
	content := m.Item().Content
	if n := len(content); n > 0 {
		if t, ok := content[n-1].(*openresponses.OutputText); ok {
			return t.Text
		}
	}
	return ""
}

// locate returns the character range of seg within text. The segment's
// own text is searched for from *cited onward, so repeated phrases
// resolve in order; when it is absent the byte offsets are used, moved
// on by base, the bytes of text in the message before the part the
// segment names began. end is exclusive.
func locate(text string, seg *genai.Segment, cited *int, base int) (start, end int) {
	byteStart, byteEnd := base+int(seg.StartIndex), base+int(seg.EndIndex)
	if seg.Text != "" {
		if i := strings.Index(text[min(*cited, len(text)):], seg.Text); i >= 0 {
			byteStart = *cited + i
			byteEnd = byteStart + len(seg.Text)
			*cited = byteEnd
		}
	}
	byteStart = max(0, min(byteStart, len(text)))
	byteEnd = max(byteStart, min(byteEnd, len(text)))
	start = utf8.RuneCountInString(text[:byteStart])
	end = start + utf8.RuneCountInString(text[byteStart:byteEnd])
	return start, end
}

// finish ends the response according to the candidate's finish reason.
func (d *decoder) finish(c *genai.Candidate) error {
	switch c.FinishReason {
	case genai.FinishReasonStop:
		return d.em.Complete()
	case genai.FinishReasonMaxTokens:
		return d.em.Incomplete(openresponses.IncompleteReasonMaxOutputTokens)
	case genai.FinishReasonSafety, genai.FinishReasonRecitation, genai.FinishReasonBlocklist,
		genai.FinishReasonProhibitedContent, genai.FinishReasonSPII, genai.FinishReasonLanguage,
		genai.FinishReasonImageSafety, genai.FinishReasonImageProhibitedContent, genai.FinishReasonImageRecitation:
		return d.em.Incomplete(openresponses.IncompleteReasonContentFilter)
	}
	// MALFORMED_FUNCTION_CALL, UNEXPECTED_TOOL_CALL, TOO_MANY_TOOL_CALLS,
	// OTHER and the rest are failures of the generation itself.
	// CONTINUATION never reaches here; chunk hands it to CreateStream.
	msg := c.FinishMessage
	if msg == "" {
		msg = "Gemini stopped generating: " + string(c.FinishReason)
	}
	return openresponses.ModelError(strings.ToLower(string(c.FinishReason)), msg)
}

// usage maps token counts. Open Responses counts every input token,
// cached ones included, in input_tokens, and every output token,
// thinking included, in output_tokens.
func usage(u *genai.GenerateContentResponseUsageMetadata) *openresponses.Usage {
	out := &openresponses.Usage{
		InputTokens:  int(u.PromptTokenCount) + int(u.ToolUsePromptTokenCount),
		OutputTokens: int(u.CandidatesTokenCount) + int(u.ThoughtsTokenCount),
		TotalTokens:  int(u.TotalTokenCount),
	}
	out.InputTokensDetails.CachedTokens = int(u.CachedContentTokenCount)
	out.OutputTokensDetails.ReasoningTokens = int(u.ThoughtsTokenCount)
	if out.TotalTokens == 0 {
		out.TotalTokens = out.InputTokens + out.OutputTokens
	}
	return out
}

// partKind names the kind of part p is, for numbering parts as Gemini
// does: streamed text, or thought, of one kind extends one part, and
// every other part is a part of its own. An empty part is none.
func partKind(p *genai.Part) string {
	switch {
	case p.Thought:
		return "thought"
	case p.FunctionCall != nil:
		return "function_call"
	case p.Text != "":
		return "text"
	case p.ExecutableCode != nil, p.CodeExecutionResult != nil, p.InlineData != nil, p.FileData != nil:
		return "other"
	}
	return ""
}

// addUsage adds b to the usage of earlier requests, a, which may be nil.
func addUsage(a, b *openresponses.Usage) *openresponses.Usage {
	if a == nil {
		return b
	}
	b.InputTokens += a.InputTokens
	b.OutputTokens += a.OutputTokens
	b.TotalTokens += a.TotalTokens
	b.InputTokensDetails.CachedTokens += a.InputTokensDetails.CachedTokens
	b.OutputTokensDetails.ReasoningTokens += a.OutputTokensDetails.ReasoningTokens
	return b
}

// servedTier maps the traffic type Vertex AI reports serving the request
// with, the inverse of the request's service_tier mapping. Off-peak and
// provisioned throughput have no Open Responses tier (flex is not
// off-peak), and the Gemini API reports no traffic type at all; these
// report false and the response keeps the requested tier.
func servedTier(t genai.TrafficType) (openresponses.ServiceTier, bool) {
	switch t {
	case genai.TrafficTypeOnDemand:
		return openresponses.ServiceTierDefault, true
	case genai.TrafficTypeOnDemandPriority:
		return openresponses.ServiceTierPriority, true
	case genai.TrafficTypeOnDemandFlex:
		return openresponses.ServiceTierFlex, true
	}
	return "", false
}

// logprobs maps a chunk's chosen tokens and their alternatives.
func logprobs(r *genai.LogprobsResult) []openresponses.LogProb {
	out := make([]openresponses.LogProb, 0, len(r.ChosenCandidates))
	for i, chosen := range r.ChosenCandidates {
		if chosen == nil {
			continue
		}
		lp := openresponses.LogProb{Token: chosen.Token, Logprob: float64(chosen.LogProbability), Bytes: tokenBytes(chosen.Token)}
		if i < len(r.TopCandidates) && r.TopCandidates[i] != nil {
			for _, alt := range r.TopCandidates[i].Candidates {
				if alt == nil {
					continue
				}
				lp.TopLogprobs = append(lp.TopLogprobs, openresponses.TopLogProb{Token: alt.Token, Logprob: float64(alt.LogProbability), Bytes: tokenBytes(alt.Token)})
			}
		}
		out = append(out, lp)
	}
	return out
}

func tokenBytes(token string) []int {
	out := make([]int, len(token))
	for i := range len(token) {
		out[i] = int(token[i])
	}
	return out
}

// mapError converts an SDK error into the matching *openresponses.Error.
// The HTTP status decides the type, the gRPC status becomes the code,
// and a RetryInfo detail becomes Retry-After so a 429 keeps its meaning
// through the handler. An error envelope inside the stream reaches here
// as the same genai.APIError a non-2xx response produces, so one failure
// maps to one Error whichever way it arrived.
func mapError(err error) error {
	var oerr *openresponses.Error
	if errors.As(err, &oerr) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var apiErr genai.APIError
	if !errors.As(err, &apiErr) {
		return openresponses.ServerError("upstream_error", err.Error())
	}
	code := strings.ToLower(apiErr.Status)
	if code == "" {
		code = "gemini_error"
	}
	status := apiErr.Code
	if status < 400 {
		// An envelope inside a stream may name its gRPC status and no
		// code. It is the same failure as the HTTP status that gRPC
		// status stands for, so it maps as that status would.
		status = grpcStatus[apiErr.Status]
	}
	var out *openresponses.Error
	switch typ := openresponses.ErrorTypeForStatus(status); {
	case contextOverflow(apiErr):
		out = openresponses.ContextLengthExceeded(apiErr.Message)
	case status == http.StatusPaymentRequired:
		// Gemini sends no error of its own for an exhausted balance that
		// tells it from a rate limit; a 402, as a gateway in front of it
		// sends, is the shared code (docs/extensions.md section 6).
		out = openresponses.InsufficientQuota(apiErr.Message)
	default:
		// The type follows the status by the root's table (PLAN.md,
		// Errors); with no status at all it is server_error. 401 UNAUTHENTICATED and 403 PERMISSION_DENIED refuse the
		// adapter's own credentials, which no retry can fix, so they are
		// invalid_request with Gemini's status and code like any other
		// refusal, never server_error; 408 is a timeout upstream, which a
		// retry may fix.
		out = &openresponses.Error{Type: typ, Code: code, Message: apiErr.Message}
		if typ == openresponses.ErrorTypeTooManyRequests {
			if delay, ok := retryDelay(apiErr.Details); ok {
				out.WithHeader("Retry-After", strconv.Itoa(delay))
			}
		}
	}
	if status >= 400 {
		// An error that arrives inside a 2xx stream carries the code its
		// envelope names, or the one its gRPC status stands for. One with
		// neither leaves the status to the type: an error never reads as
		// a success.
		out.StatusCode = status
	}
	return out
}

// grpcStatus is the HTTP status each google.rpc.Code name stands for, as
// Google's API design guide maps them. OK maps to nothing.
var grpcStatus = map[string]int{
	"CANCELLED":           499,
	"UNKNOWN":             http.StatusInternalServerError,
	"INVALID_ARGUMENT":    http.StatusBadRequest,
	"DEADLINE_EXCEEDED":   http.StatusGatewayTimeout,
	"NOT_FOUND":           http.StatusNotFound,
	"ALREADY_EXISTS":      http.StatusConflict,
	"PERMISSION_DENIED":   http.StatusForbidden,
	"RESOURCE_EXHAUSTED":  http.StatusTooManyRequests,
	"FAILED_PRECONDITION": http.StatusBadRequest,
	"ABORTED":             http.StatusConflict,
	"OUT_OF_RANGE":        http.StatusBadRequest,
	"UNIMPLEMENTED":       http.StatusNotImplemented,
	"INTERNAL":            http.StatusInternalServerError,
	"UNAVAILABLE":         http.StatusServiceUnavailable,
	"DATA_LOSS":           http.StatusInternalServerError,
	"UNAUTHENTICATED":     http.StatusUnauthorized,
}

// overflowMessages are Gemini's wordings of a context overflow, each
// with the input token count and the limit:
//
//	The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).
//	Unable to submit request because the input token count is 1200000 but model only supports up to 1048575.
//
// The first is the Gemini API's, the second Vertex AI's.
var overflowMessages = []*regexp.Regexp{
	regexp.MustCompile(`input token count \((\d+)\) exceeds the maximum number of tokens allowed \((\d+)\)`),
	regexp.MustCompile(`input token count is (\d+) but model only supports up to (\d+)`),
}

// contextOverflow reports whether Gemini refused the request because its
// input exceeds the model's context window. Gemini has no code of its
// own for that: it is INVALID_ARGUMENT, a 400, and the message is
// matched. A message in one of overflowMessages' forms is an overflow
// when its count exceeds its limit. Failing those, a message that says
// "input token count" and "exceeds" is taken as one.
func contextOverflow(e genai.APIError) bool {
	if e.Code != http.StatusBadRequest && e.Status != "INVALID_ARGUMENT" {
		return false
	}
	msg := strings.ToLower(e.Message)
	for _, re := range overflowMessages {
		if m := re.FindStringSubmatch(msg); m != nil {
			n, err1 := strconv.Atoi(m[1])
			limit, err2 := strconv.Atoi(m[2])
			return err1 == nil && err2 == nil && n > limit
		}
	}
	return strings.Contains(msg, "input token count") && strings.Contains(msg, "exceeds")
}

// retryDelay finds a google.rpc.RetryInfo detail and returns its delay
// in whole seconds, rounded up.
func retryDelay(details []map[string]any) (int, bool) {
	for _, detail := range details {
		if t, _ := detail["@type"].(string); !strings.HasSuffix(t, "google.rpc.RetryInfo") {
			continue
		}
		s, _ := detail["retryDelay"].(string)
		dur, err := time.ParseDuration(s)
		if err != nil {
			return 0, false
		}
		return int(math.Ceil(dur.Seconds())), true
	}
	return 0, false
}
