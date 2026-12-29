# Changelog

All user-visible changes to this library. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
uses [Semantic Versioning](https://semver.org/); before v1.0.0 minor
versions may break the API.

## v0.0.28 - 2026-12-28

- **Breaking.** The module requires Go 1.26 (was 1.25), as
  `github.com/coder/websocket` does from v1.8.17. A module that requires
  this one has to declare Go 1.26 too.
- Dependencies: `github.com/coder/websocket` v1.8.17 (was v1.8.15), which
  the `websocket` package alone uses.

## v0.0.27 - 2026-12-18

- New member `openresponses-experimental.is_error` on any
  function_call_output (docs/extensions.md section 9.1): the output is
  an error result, MCP's `isError`; not a late status. New root API
  `MemberIsError`, `ItemIsError` and `MarkError`; `Request.Validate`
  refuses a non-boolean value. The default late frame's header reads
  "completed, with an error" for a marked output and is unchanged for
  any other. The anthropic adapter sets `is_error` on the
  `tool_result`; the other adapters leave the member off the wire.

## v0.0.26 - 2026-12-17

- Late outputs and presentations (docs/extensions.md section 9). New
  root members `openresponses-experimental.interim` and `.late` on a
  function_call_output, `.offers` and `.presentations` on a request,
  `.presentations` on a response. New root API: `Interim`, `Late`,
  `Presentation`, `ItemInterim`, `ItemLate`, `MarkInterim`, `MarkLate`,
  `RequestOffers`, `RequestPresentations`, `WithOffers`,
  `WithPresentations`, `ResponsePresentations`,
  `SetResponsePresentations`, `DefaultLateFrame` and `Present` (with
  `PresentKeep`). `Request.Validate` checks the form of the members.
  `chatcompletions`, `echo` and `ClientAdapter` call `Present` and
  report the presentations they made on the response, in `Create` and
  on a stream's events. `ClientAdapter` presents under its issuer
  (`openresponses` when none), and the new option `WithLateOutputs`
  says the upstream does it, so the adapter forwards the members and
  returns the upstream's presentations with their positions mapped back
  to the caller's input. `ClientAdapter.Compact` presents the items it
  sends. A late output that is the only output of its call on the
  input stays that call's output; an offer or foreign presentation
  with no items over a late output is skipped so the default frame
  applies; the default frame's header replaces control characters and
  breaks the markers. The anthropic and gemini
  adapters do the same (their own changelogs).

## v0.0.25 - 2026-12-17

- providers/anthropic: `ThinkingFor`, the effort encoding a model ID
  reads as.

## v0.0.24 - 2026-12-12

- **Breaking.** One issuer rule for a provider's own records
  (docs/extensions.md sections 1.5, 1.6 and 4), replacing the lists of
  other providers' slugs each adapter kept. A provider stamps every
  item, content part and annotation that is its own record with
  `openresponses-experimental.issuer`; an adapter sends such a record
  only when the issuer is its own (by `<issuer>` part), leaves out one
  another issuer stamped, and refuses one under another slug that no
  issuer stamped, whatever the slug (so records written before the
  stamp, such as unstamped `anthropic.` or `claudecli.` items, are now
  refused rather than left out). A request member or tool under any
  slug but the adapter's own and the shared one is refused by name.
  New root helpers: `ItemIssuer`, `ContentIssuer`, `AnnotationIssuer`,
  `StampItem`, `StampContent`, `StampAnnotation`, `IssuerName`,
  `SameIssuer`, `TypeSlug`, `ForeignRecord` (with `RecordAction`) and
  `ForeignMember`.
- **Breaking.** `ClientAdapter`: `WithProviderSlugs` is replaced by
  `WithAcceptedIssuers`, the issuers whose records the upstream takes
  besides its own, and `WithIssuer(issuer)` names who stands behind the
  upstream. Once either is given, input records another issuer stamped
  are left out, as is unstamped reasoning carrying `encrypted_content`,
  and a member or tool under a slug that is none of these issuers' and
  not shared is refused. With `WithIssuer`, unstamped reasoning and
  records under the issuer's slug that the upstream returns are stamped
  (responses, compacted output, streamed events). Unconfigured, it
  forwards everything as given.
- **Behaviour change.** chatcompletions stamps the reasoning it returns
  with issuer `chatcompletions`, leaves out input records another issuer
  stamped and refuses unstamped ones under another slug, and refuses an
  `Extra` member under any slug but `chatcompletions.` and the shared
  one, with or without `WithExtra`.

## v0.0.23 - 2026-12-06

- providers/gemini requires `github.com/gorilla/websocket` at the commit
  that fixes GO-2026-6278 (a weak random source for WebSocket mask
  keys), above the v1.5.3 that `google.golang.org/genai` requires and
  that no tagged release fixes, so every consumer of the provider gets
  the fix rather than each pinning it on its own.

## v0.0.22 - 2026-11-16

- providers/PLAN.md rule 11: an adapter that continues a response the
  provider cut must bound the continuations and report the cut when
  the bound is reached (#84). Both adapters here end such a response
  incomplete with `max_output_tokens` and name the provider's reason
  under their slug in `incomplete_details`: the Gemini adapter now
  continues a `CONTINUATION` cut itself, and the Anthropic adapter's
  `pause_turn` at the limit no longer completes. Their changelogs have
  the details.

## v0.0.21 - 2026-11-15

- Behaviour change: the `chatcompletions` adapter requests logprobs only
  when the request's `include` names `message.output_text.logprobs`,
  which is what the specification says asks for them; `top_logprobs`
  then sets how many alternatives each token carries. Before, the
  include was ignored and `top_logprobs` alone turned logprobs on. This
  changes behaviour for a caller that sets only `top_logprobs`: it now
  gets no logprobs, and has to add the include to keep them. A request
  with the include and no `top_logprobs` now gets logprobs without
  alternatives, where before it got none.
- The `chatcompletions` adapter reports the tier that served the request
  in the response's `service_tier`, read from the `service_tier` the
  upstream puts on its chunks, as the specification defines the field.
  It used to echo the request, so a request for `auto`, or for no tier,
  never said which tier ran it. A value the specification has no name
  for, such as OpenAI's `scale`, and an upstream that sends none keep
  the echoed request tier.

## v0.0.20 - 2026-11-09

- docs/extensions.md section 1.8 states a general adapter rule: an
  adapter never sends an input its provider reads with another meaning,
  and refuses, with `invalid_request` naming the item, one that would
  end on an assistant turn its provider continues as a prefix (#77).
  The section on writing an extension down is now 1.9. PLAN rule 10
  says the same for this repository's adapters.

## v0.0.19 - 2026-11-04

- docs/extensions.md section 6 registers `insufficient_quota`, type
  `invalid_request`, adopted unprefixed from OpenAI (#73): a request
  the account's or key's credit or spend limit cannot cover. An adapter
  reports it whatever the provider's code, keeping the provider's
  message and status; a client must not retry it unchanged whatever
  status it arrived with, and should read an HTTP 402 with no registered
  code as it. New `CodeInsufficientQuota`, `InsufficientQuota` and
  `IsInsufficientQuota`. Behaviour change: `Client` and
  `ErrorPayload.Err` read a 402 with no registered code as
  `insufficient_quota`, and type that code `invalid_request` whatever
  the status, so OpenAI's 429 for it is no longer `IsRateLimited`; an
  error typed `insufficient_quota` with no code reads as the code too.
  `ClientAdapter` applies the same reading to the HTTP errors it returns
  and to the upstream error events it forwards. `chatcompletions` does
  the same: OpenAI's `insufficient_quota` was `too_many_requests`, and
  OpenRouter's 402 kept code `402` (now kept as `chatcompletions.code`).

## v0.0.18 - 2026-11-02

- docs/extensions.md section 1.6: an adapter leaves out an input item
  or content part whose type carries another provider's slug, rather
  than sending it or refusing the request (agentturn#285). An adapter
  MAY instead send a text rendering of an item that carries content, such
  as a code execution or web search result, and its README says which
  it does; none of this library's adapters renders one yet. It is section
  4's rule for reasoning another issuer signed, applied to whole items,
  so a conversation that moves between providers no longer fails on the
  first request after the move. Tools and request members under another
  provider's slug are not items: section 1.5 refuses them, which the
  Claude and Gemini adapters already did, `chatcompletions` now does,
  and a configured `ClientAdapter` does (below).
- docs/extensions.md section 1.7: a `sidecar:` media URL, a session
  store's reference to a blob, is the writer's to resolve before sending
  (agentturn#284). An adapter refuses one in `image_url`, `file_url`,
  `file_data` or `video_url` with `invalid_request`, code
  `invalid_value`, naming the field, and never passes it on to be
  fetched.
- `ClientAdapter` applies both, as a pass-through (section 1.6,
  "Pass-through adapters"). Behaviour change: it now refuses a
  `sidecar:` URL with `invalid_request` naming the field, before
  anything reaches the upstream. The new `WithProviderSlugs` option
  names the providers its upstream accepts, and once given, an item,
  content part, reasoning item or `output_text` annotation under any
  other provider's slug
  (`anthropic`, `gemini`, `chatcompletions`) is left out;
  `WithProviderSlugs()` with no slugs, for an upstream that is a
  provider's own API such as OpenAI or OpenRouter, leaves out every
  provider's. Without the option it forwards every item as before: a
  proxy in front of an Open Responses server over the Claude adapter
  needs Claude's signed reasoning back, and should say
  `WithProviderSlugs("anthropic")` if it sets the option at all. Items
  under other slugs, shared ones and unstamped reasoning are forwarded
  either way. Once configured it also refuses, before sending, a request
  member or tool under a provider's slug it was not given, with
  `invalid_request`, code `unsupported_parameter` and `param` naming it
  (section 1.5); unconfigured, it forwards them as before. `AsAdapter` now takes options
  (`AsAdapter(opts ...AdapterOption)`); existing calls compile
  unchanged.
- `chatcompletions` follows section 1.5. Behaviour change: a request
  member under `anthropic.` or `gemini.` is `invalid_request` with code
  `unsupported_parameter` and `param` naming it. It was dropped, or
  forwarded into the body under `WithExtra`.
- `chatcompletions` applies both. Behaviour change: an `anthropic.*` or
  `gemini.*` item or content part was `invalid_request`; it is now left
  out, and a message left with no content is not sent. A `sidecar:`
  `image_url` or `file_data` was sent to the provider as given.

## v0.0.17 - 2026-10-27

- Members the specification does not define are kept below the top
  level too, as [docs/extensions.md](docs/extensions.md) section 1.3
  requires of every object. Each built-in item and content part, the
  URL citation, the function tool, `usage` and both its details objects,
  `reasoning`, `text` and its `format`, the object forms of
  `tool_choice`, `stream_options`, `incomplete_details` and the log
  probabilities now have an `Extra` field that decoding fills and
  encoding writes back, as `Request.Extra` and `Response.Extra` already
  did at the top level. A proxy, store or session recorder built on this
  package dropped them before, so a member such as a provider's cache
  write count in `usage.input_tokens_details` was lost the first time a
  response was decoded. Every built-in streaming event, `ErrorPayload`
  and `Error` have the same `Extra`: an error forwarded from an upstream,
  as an HTTP envelope, an error event or a failed response, keeps the
  members it carried, while `headers` still passes only the failure
  headers: a member named `headers` in any other case is dropped from
  such an error's `Extra`, so it cannot carry headers past the filter.
- `ClientAdapter` forwards an upstream error event with that same
  filter applied: only failure headers in its payload's `headers`, and
  no other spelling of `headers`. It forwarded the event unchanged, so a
  proxy passed an upstream's `Set-Cookie` in the error payload to its
  own clients. **Breaking:** these types contain a map, so they
  are no longer comparable with `==`; compare fields or use
  `reflect.DeepEqual`.
- `Extra` keeps a member exactly as it arrived. Values are decoded with
  `UseNumber`, so a number in `Extra` is a `json.Number` holding its
  literal text: `9007199254740993` and `1.50` re-encode unchanged, and
  `1.0e400` no longer fails the whole decode. **Breaking:** code that
  read a number from `Request.Extra` or `Response.Extra` as `float64`
  gets a `json.Number`; numbers Go code puts in `Extra` encode as
  before. Only a key spelled exactly as the specification spells it
  fills a field: encoding/json alone matched `CALL_ID` or `Call_Id` to
  `call_id`, which invented a member on re-encode or lost one of two
  values, and such a key now stays in `Extra`. A member the type
  declares is never taken from `Extra` on encode, even when the field
  is empty and omitted.
- Go bindings for the shared extensions in
  [docs/extensions.md](docs/extensions.md), in `extensions.go`:
  `ExtensionSlug` and the member names `MemberEffort`, `MemberIssuer`,
  `MemberCacheWriteTokens`, `MemberCacheWriteTokensByTTL` and
  `MemberModelInfo`, and accessors on the objects that carry them.
  `ReasoningConfig.SetExtendedEffort(EffortMax)` asks for an effort
  above `xhigh` and sets `effort` to `xhigh` for a server that ignores
  it; `ExtendedEffort` reads it back. `ReasoningItem.Issuer` and
  `SetIssuer` say who issued a reasoning item's `encrypted_content`.
  `InputTokensDetails.CacheWriteTokens`, `CacheWriteTokensByTTL`,
  `SetCacheWriteTokens` and `SetCacheWriteTokensByTTL` carry prompt
  cache writes, split by TTL when the provider reports it; a split with
  a malformed key or value reads as absent (`nil, false`), never as the
  part that could be read. `CacheWriteTokens` reads OpenRouter's
  unprefixed `cache_write_tokens` when the shared member is absent. `EffortMax`
  is not a `ReasoningEffort` constant: the specification's enum stops at
  `xhigh`. No adapter writes or reads these members yet.
- `Info` is what a model accepts (context window, output limit, whether
  it reasons, its efforts, default effort and input modalities), the
  value of `openresponses-experimental.model_info`. `Describer`, beside
  `Streamer`, is the optional interface an adapter implements when it
  can describe a model. Nothing implements it yet.
- `CodeContextLengthExceeded` (`context_length_exceeded`, the code
  OpenAI sends) is the code for a request whose input exceeds the
  model's context window. `ContextLengthExceeded` builds the error, and
  `IsContextLengthExceeded`, beside `IsRateLimited`, recognises it by
  code, so a harness that compacts on overflow has one thing to match.
- `ItemID(Item)` returns an item's own `id` member and `CallID(Item)` its
  `call_id` member, for every item type, extension items included: an
  `UnknownItem`'s `call_id` is read from its raw JSON and a registered
  extension type's from its encoding. An `item_reference` has no id of
  its own, so `ItemID` returns "" for it. A consumer that pairs calls
  with outputs or tracks items by id no longer needs a type switch that
  misses extension calls.
- `Text`'s documentation no longer recommends it for function call
  outputs. A `function_call_output` takes `input_text`, `input_image`,
  `input_file` and `input_video` parts, so a tool result's text is an
  `InputText`; a `text` part there is off-spec, and Ollama refuses the
  request (ChristopherDavenport/agenttool#100). `Client` and
  `websocket.Conn` now send a `text` part of a `function_call_output` as
  `input_text`, without changing the caller's request, so a tool written
  to the old documentation keeps working. `NormalizeOutputParts` is that
  rewrite, for a transport that sends requests itself.
- `Response.Clone` copies the response's reasoning, text and tool choice,
  with every `Extra` map in them deep-copied, and `NewResponse` copies
  the `Extra` maps of the tools and tool choice it echoes. A clone or a
  new response shared those maps with its source, so setting an
  extension member on one changed the other, including the responses
  the `Accumulator` and the response store hold.
- `NewResponse` echoes the request's reasoning effort and summary
  without its `Extra` members. A response carries an extension member of
  `reasoning` only when the adapter honoured it, which the adapter
  decides.
- `ErrorTypeForStatus` is the type of an error that arrives with an
  HTTP status and no type, and `Client` uses it: 404 is `not_found`,
  408 `server_error`, 429 `too_many_requests`, any other 4xx
  `invalid_request`, and anything else `server_error`.
  **Behaviour change:** `Client` made every status it did not list a
  `server_error`, so a 401, 403, 405, 409 or 413 without a type read as
  retryable and a retry policy sent the same request again. They are now
  `invalid_request` and not retried.
- `chatcompletions` sends a `function_call_output` with image or file
  parts instead of refusing it, so an agent whose tool returns a
  screenshot runs on a Chat Completions server. The `tool` message holds
  the output's text parts, or `[see next message]` when it has none, and
  the image and file parts follow the run of tool messages in one `user`
  message, each output's parts introduced by a text part
  `Output of call <call_id>:`, as providers/PLAN.md states. Video in a
  function output is still `invalid_request`.
- `chatcompletions` maps an `{"error": …}` frame inside a stream as the
  same error would map on a non-streamed response, from its `code` or
  `type` (`rate_limit_exceeded` is 429 `too_many_requests`,
  `overloaded_error` 529 `server_error`, `authentication_error` 401
  `invalid_request`) or OpenRouter's numeric status code. Every such
  frame was a 500 `server_error`, so a rate limit mid-stream read as a
  server failure.
- `chatcompletions` reports a context overflow as `invalid_request` with
  code `context_length_exceeded` whatever the upstream calls it, so
  `IsContextLengthExceeded` matches it. It recognises OpenAI's code,
  llama.cpp's `exceed_context_size_error` and the messages vLLM,
  DeepSeek, OpenRouter, Mistral and the Claude- and Gemini-compatible
  endpoints send; providers/PLAN.md lists them. A message whose counts
  show that the input fits, such as vLLM's refusal of a `max_tokens`
  larger than the rest of the window, is not an overflow, since
  compacting cannot fix it.
- `chatcompletions` types an upstream HTTP error by its status with
  `ErrorTypeForStatus`, as `Client` does, and a mid-stream frame by the
  status its code names, so a 408 is a retryable `server_error` rather
  than `invalid_request`. The envelope's `type` is kept as the
  `chatcompletions.type` member of the error, and a code the adapter
  replaces as `chatcompletions.code`.
- `chatcompletions` reports OpenRouter's cache writes
  (`prompt_tokens_details.cache_write_tokens`) as
  `openresponses-experimental.cache_write_tokens`, reads DeepSeek's
  `prompt_cache_hit_tokens` as `cached_tokens`, and keeps the usage
  members it does not map, such as OpenRouter's `cost` and OpenAI's
  `audio_tokens`, in the `Extra` of the usage object or details object
  they arrived in. They were dropped, so a cache write was priced as
  plain input and DeepSeek's cache reads were not seen at all.

## v0.0.16 - 2026-10-26

- A function call that the token limit cut off now ends `incomplete` in
  the `chatcompletions` adapter, on `finish_reason` `length` or
  `content_filter`. The adapter closed the call before it read the
  finish reason, so `output_item.done` reported a call with partial,
  unparseable arguments as `completed`, and a consumer that ran calls as
  their items finished would run it. The call now stays open until the
  response ends, and `output_item.done` and the final response both say
  `incomplete`; a call the model finishes is `completed` as before.
- `Emitter.Incomplete` no longer marks an item whose writer was already
  closed. It marked whichever writer it held last, open or not, so the
  final response could call an item `incomplete` after its
  `output_item.done` had said `completed`. That happened to a Gemini
  function call, which arrives whole, when `MAX_TOKENS` ended the
  output right after it: the call was complete, and now both say so. An
  adapter that learns why output stopped only after an item ends has to
  leave that item open for `Incomplete` to mark it.

## v0.0.15 - 2026-10-04

- Decoding accepts the names OpenAI's Responses API gives the reasoning
  text events, `response.reasoning_text.delta` and
  `response.reasoning_text.done`, as the same `ReasoningDeltaEvent` and
  `ReasoningDoneEvent` the specification spells `response.reasoning.delta`
  and `response.reasoning.done`. A server that follows OpenAI (OpenRouter
  among them) streamed its reasoning whole as far as the client was
  concerned: the deltas decoded to `UnknownEvent`, so reasoning showed
  once at completion instead of streaming. Marshalling still emits the
  specification's names.

## v0.0.14 - 2026-10-02

- `Accumulator.Position` and `Accumulator.ItemAt` map an output index to
  the item the stream's events there currently name: its position in
  `Response().Output`, and the item itself. Since v0.0.13 appends an item
  opened at an already-closed index, `Output[i]` is no longer the item an
  event at index `i` names once an index is reused; a consumer that reads
  items by index as events arrive no longer has to mirror the
  accumulator's bookkeeping to find them. For a conforming stream
  `Position(i)` is `(i, true)` for every index opened. The result is
  false for an index never opened and for a negative index. A terminal
  snapshot replaces `Output`, and so does one before it that carries
  output while no index has been reused; positions are indexes again,
  so the mapping is only that of the server's own list from then on. A
  snapshot with no output keeps what is held, and one after a reuse
  keeps the mapping and appends the items it alone names with no index.

## v0.0.13 - 2026-10-02

- `streamtest.WithOutputIndexReuse` is an `Option`, accepted by `Validate`
  and `Run`, that accepts an output index reused after `output_item.done`
  at that index, the stream Ollama 0.23 emits for parallel function calls.
  Validation stays strict without it, and the option relaxes only that one
  rule: a first use of an index must still be the next unused one, the
  events inside an item must still name the index it was added at, and the
  terminal response must still hold every item added. It is for tests of
  code that reads such a stream, which no longer have to rewrite the
  indexes to satisfy the validator. `Validate` and `Run` gain a variadic
  `...Option` parameter, so existing calls compile unchanged.
- `Accumulator` keeps every item of a stream that reuses an output index
  after closing the item there, which is how Ollama 0.23 streams parallel
  function calls: the later item is appended instead of overwriting the
  first, the events that follow at that index reach it, and
  `Accumulator.ReusedIndexes` and `EventStream.ReusedIndexes` report the
  reuse, since a position in `Output` is then not an output index. A
  response read mid-stream, or from a stream cut before its terminal
  snapshot, now holds every call; the terminal snapshot still replaces
  `Output` as before, while a snapshot before it is not taken once an
  index has been reused, since its positions and the indexes of the
  events still to come would not agree; an item only such a snapshot
  names is appended, by id. `streamtest.Validate` still rejects such a stream
  as non-conforming unless given `streamtest.WithOutputIndexReuse`. (#26)
- Release process: `release-guard` takes the version floor, and the
  tag-exists check, from the tags origin has published, read once with
  `git ls-remote` and joined with the local tags, so a clone that has not
  fetched cannot approve a version below one already on the proxy. An
  unreachable origin refuses rather than falling back to the stale floor.
  A test under `scripts/` reproduces the stale clone. (#20)

## v0.0.12 - 2026-09-23

- Each provider module now requires the root at exactly the version it
  is released at, rather than at the previous release, and carries a
  `replace` of the root pointing at the tree. A consumer who takes only
  `providers/anthropic` at a version now gets the root commit that
  provider was built and tested against, instead of the one before it.
  Consumers ignore a `replace` in a dependency, so only the `require`
  reaches them; the published `go.sum` files no longer carry first-party
  entries. This is the shape OpenTelemetry-Go publishes.

## v0.0.11 - 2026-09-23

No library changes; the API is identical to v0.0.10. Released so every
published module in the repository shares one version line.

- Release process: `make release-guard TAG=...` checks a tag before it
  is pushed, refusing a version that sorts below the current root
  release, a required root version the proxy does not serve, or a module
  that fails to build with `GOWORK=off`. CI runs `make release-check` on
  every push, so `main` stays taggable rather than the check running
  after a tag is already permanent. `CLAUDE.md` documents the procedure.
- `make no-replace`, part of `check`, refuses a `replace` of a
  first-party module in any published module. Consumers ignore a
  `replace`, so a provider carrying one builds green everywhere here,
  `release-check` included, while shipping a `go.mod` naming a root
  version it was never built against. `conformance` is the one
  exemption, and it is never published.
- `make tidy-check` fails when `go mod tidy` would change any `go.mod`
  or `go.sum`, without writing, so a stray requirement surfaces in
  `check` instead of only in CI's diff.
- `providers/anthropic` and `providers/gemini` v0.0.11 retract their
  v0.0.1, which required root v0.0.9 and so downgraded consumers that
  resolved it.

## v0.0.10 - 2026-09-21

- `chatcompletions`: an `Adapter` that serves any Chat Completions
  endpoint, built on `Client` for address, authentication and
  transport. `WithMaxTokensField`, `WithReasoningReplay` and `WithExtra`
  cover the places providers differ. Reasoning items round-trip only
  into the field `WithReasoningReplay` names, since the protocol has
  none.
- Provider adapters for Claude (`providers/anthropic`) and Gemini
  (`providers/gemini`) as separate modules, so their SDKs stay out of
  this module's dependency graph; each has its own changelog. A
  committed `go.work` builds them against the local root, and `make
  release-check` builds them the way consumers do.

## v0.0.9 - 2026-09-18

- **Breaking**: the WebSocket transport moved to the `websocket`
  subpackage so the root package depends on the standard library alone.
  `client.Dial(ctx)` is now `websocket.Dial(ctx, client)` and returns a
  `*websocket.Conn` (was `*WebSocketConn`); the handler options
  `WithWebSocketKeepalive`, `WithWebSocketLifetime`,
  `WithWebSocketOrigins` and `WithWebSocketCacheSize` are now
  `websocket.WithKeepalive`, `WithLifetime`, `WithOrigins` and
  `WithCacheSize` on `websocket.Handler`, which wraps a `Handler` to add
  the upgrade on `GET .../responses`. A bare `Handler` answers an upgrade
  request with `method_not_allowed`.
- For transports built outside the package: `ResolveContinuation`,
  `History` and `StampPreviousID` are exported, as are the `Adapter`,
  `Store` and `MaxBodyBytes` accessors on `Handler` and `RequestHeaders`,
  `HTTPClient` and `MaxResponseBytes` on `Client`, plus
  `ErrorFromResponse`.
- `make deps` (also in CI) fails if the root package ever depends on
  anything outside the standard library.

## v0.0.8 - 2026-09-16

- CI tests the minimum (1.25) and current Go versions, runs staticcheck
  and govulncheck, and pins the official compliance suite to a fixed
  upstream commit. A weekly workflow tracks upstream drift instead.
- Pushing an annotated tag now publishes a GitHub release.
- The vendored OpenAPI document carries its Apache 2.0 notice (see
  `NOTICE`).
- The internal planning document was removed from the repository.

## v0.0.7 - 2026-09-16

- Review fixes: `Stream` renamed to `Events`; `SequenceSetter` exported;
  absent-key passthrough on `Response`; WebSocket keepalive with a
  client-side reader goroutine; 16 MiB default body limit; header
  allowlist on `ErrorPayload.Err`; the store clones history.
- Schema validation moved to the nested `conformance` module.
- GitHub Actions CI.
- `examples/proxy`: a `Handler` over `client.AsAdapter()`.

## v0.0.6 - 2026-09-16

- `ClientAdapter` serves a remote server as an `Adapter`.
- `Error.Headers` carries only error-describing headers;
  `ResponseHeaders` holds the rest.

## v0.0.5 - 2026-09-16

- Documentation: the layer beyond the wire, the streaming lifecycle and
  the `ResponseStore` asymmetry.

## v0.0.4 - 2026-09-16

- `ResponseStore` resolves `previous_response_id` over every transport.
- Stream iterator.

## v0.0.3 - 2026-09-16

- `MessageWriter.Logprobs`.
- Generated call IDs documented as opaque.

## v0.0.2 - 2026-09-16

- `Emitter` and the `streamtest` package.
- Error headers.
- Unified `Usage` and `Reasoning` shapes.

## v0.0.1 - 2026-09-16

- First release.
