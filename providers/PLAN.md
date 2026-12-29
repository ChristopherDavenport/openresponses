# Provider adapters

This directory holds adapters that serve third-party model APIs through
`openresponses.Adapter`. Each provider is a nested Go module, so its SDK
stays out of the root package's dependency graph, and each lives in this
repository so a root API change and the adapter updates it forces land
in one pull request while the root is pre-1.0.

## Layout

```
providers/
  PLAN.md
  anthropic/   module github.com/ChristopherDavenport/openresponses/providers/anthropic
  gemini/      module github.com/ChristopherDavenport/openresponses/providers/gemini
```

Each module has the same shape:

- `go.mod` requires the root at the version the whole repository is
  released at and replaces it with the tree (`../..`), so one pull
  request can change the root and the adapters it affects. `make
  replaces` refuses a first-party require without that `replace`.
  Consumers ignore a dependency's `replace` and get the require, which
  names the commit the provider was tagged from. `conformance/` is
  unpublished and does the same with a root require of `v0.0.0`.
- `New` takes the provider SDK's own client, already constructed. The
  adapter never sees a URL, a key or a credential.
- `Create` is `openresponses.CollectStream` over `CreateStream`, so
  there is one translation path.
- `openresponses.UnsupportedCompaction` is embedded until compaction has
  a design.
- Tests replay recorded provider responses from an `httptest.Server`
  through `streamtest.Run`. CI needs no network and no keys.
- A `README.md` shows client construction for each endpoint the
  provider serves. Examples live in an `examples/` directory inside the
  module, because the root module cannot import a provider without
  pulling the provider's SDK into the root graph. Each module keeps its
  own `CHANGELOG.md` for its own notes, though every module is released
  at the same version.

## Rules every adapter follows

1. Map shapes; do not validate model capabilities. A field the provider
   rejects for a given model comes back as `invalid_request` carrying the
   provider's message. An adapter that knows which model supports which
   parameter lags every model release. Where a provider takes one
   setting in mutually exclusive encodings by model generation, the
   adapter picks the encoding from the model ID by a table in its
   README, assumes the newest encoding for an ID it does not recognise,
   and offers an option to fix the encoding. It still never refuses a
   value on a model's behalf, with one exception: a value the
   provider's own documentation says a model rejects, with no encoding
   that model accepts, is refused as rule 3 refuses a field with no
   equivalent, with `invalid_request`, `param` set and a message naming
   the model, rather than sent to fail. The README cites the document
   (the Anthropic adapter refuses effort `none` for models that cannot
   turn thinking off).
2. Endpoints and credentials belong to the client. Vertex, Bedrock and
   API keys are lines in the README that construct the SDK client; the
   adapter has no Vertex code.
3. Nothing is dropped silently. A request field with no provider
   equivalent returns `invalid_request` with `param` set. Any exception
   is listed in the adapter's README. A shared extension member
   (`openresponses-experimental.`, [docs/extensions.md](../docs/extensions.md))
   that the adapter does not implement is not such a field: each one
   defines a fallback that the specification's own fields carry, so the
   adapter ignores it.
4. Provider extensions ride on the slug-prefixed unknown types,
   `anthropic.` and `gemini.`, per CONTRIBUTING. Server tools go in as
   `UnknownTool` and their results come out as `UnknownItem`. An input
   item or content part under another provider's slug is left out of
   the request, neither sent nor refused, as docs/extensions.md section
   1.6 says; each README lists it among its exceptions to rule 3.
   Media whose URL is a `sidecar:` reference is `invalid_request`
   naming the field, never sent to be fetched (section 1.7).
5. Reasoning round-trips through `ReasoningItem.EncryptedContent`.
   Anthropic's thinking `signature` and Gemini's `thoughtSignature` both
   go there, base64 for Gemini's bytes, and come back out as the
   provider's block on the next turn. It is always emitted, since stored
   continuation depends on it being in what the handler saves. Each
   reasoning item an adapter emits names its issuer in
   `openresponses-experimental.issuer`, and an adapter sends
   `encrypted_content` back only as docs/extensions.md section 4 says:
   its own items, never another issuer's, and items with no issuer
   unless the content is detectably foreign.
6. `previous_response_id` is the handler's job through a
   `ResponseStore`. Without one the adapter returns
   `PreviousResponseNotFound`.
7. Streaming goes through `Emitter`. Both providers emit content blocks
   sequentially, which matches its one-open-item model.
8. Extension members on a request are read by kind, as
   docs/extensions.md section 1.5 says. A shared member the adapter
   implements is acted on, and one it does not implement is ignored
   (rule 3). A member under the adapter's own slug is a provider
   parameter, defined in its README. A member under another provider's
   slug is `invalid_request` with `param` set to the member's name: it
   is a setting meant for a provider this one cannot honour. Any other
   unknown top-level member in `Request.Extra` is dropped by default,
   with an option to forward it.
9. When a provider's id grammar refuses a `call_id`, the adapter
   rewrites it within the request by a stated deterministic function,
   applied identically to the call and its output. Ids the grammar
   accepts pass unchanged, and rewritten ids never appear in a response.
   Each README states its function, so another implementation produces
   the same ids; the Anthropic adapter's is `call_` followed by the first
   24 hex digits of the SHA-256 of the `call_id`.
10. An input is never sent with a meaning its provider reads otherwise:
   a request that would end on an assistant turn the provider continues
   as a prefix is refused before sending, with `invalid_request` naming
   the item it would end on, and nothing is dropped or added to make it
   pass (docs/extensions.md section 1.8, #77).
11. An adapter that continues a response the provider cut MUST bound
   the continuations and report the cut when the bound is reached
   (#84). Both adapters end such a response
   `Incomplete(max_output_tokens)` and name the provider's reason under
   their slug in `incomplete_details`.

## Errors

Every adapter maps a provider failure to `*openresponses.Error` by the
same rules, so one failure reads the same way through each of them and
a client can decide whether to retry from the error type alone. The
specification says which types a retry can help: `server_error` and
`too_many_requests`.

- The same upstream failure maps to the same `Error` whether it
  arrives as an HTTP status or as an error event inside a 2xx stream.
  The adapter takes the type and status the provider's error type has
  on a non-streamed response (Claude: `overloaded_error` is 529
  `server_error`, `rate_limit_error` 429 `too_many_requests`,
  `api_error` 500 `server_error`), and otherwise leaves the status to
  the type. A 2xx status is never put on an error. A Chat Completions
  `{"error": …}` frame inside a stream is classified by its `code` and
  `type` when it carries them, as the same error would be on a
  non-streamed response.
- An upstream refusal of the adapter's own credentials or permissions
  (Gemini `UNAUTHENTICATED` and `PERMISSION_DENIED`, Claude
  `authentication_error` and `permission_error`) is `invalid_request`,
  with the upstream status and the provider's code. Retrying cannot fix
  it, so it is never `server_error`.
- A request refused because its input exceeds the model's context
  window is `invalid_request` with code `context_length_exceeded`,
  whatever the provider's own code, as docs/extensions.md section 6
  defines it. Each README states how its adapter recognises one. Output
  cut short by a token limit is not an overflow: that response ends
  `incomplete` with `max_output_tokens`, Claude's
  `model_context_window_exceeded` stop included.
- A request refused because the account's credit or spend limit cannot
  cover it is `invalid_request` with code `insufficient_quota`, whatever
  the provider's own code and whatever status it came with, as
  docs/extensions.md section 6 defines it. The status stays the
  provider's (OpenAI's 429, a 402), so a client judges it by the code.
  Each README states how its adapter recognises one, and an HTTP 402
  with no registered code is one in every adapter and in `Client`.
- An error that arrives with an HTTP status and no type of its own
  takes its type from the status, by `ErrorTypeForStatus`, which
  `Client` and the Chat Completions adapter both use. Only
  `server_error` and `too_many_requests` are retried, so a 4xx the same
  request meets again is `invalid_request`:

  | Status | Type |
  | --- | --- |
  | 404 | `not_found` |
  | 408 | `server_error` |
  | 429 | `too_many_requests` |
  | any other 4xx (400, 401, 403, 405, 409, 413, 422, …) | `invalid_request` |
  | 5xx and anything else | `server_error` |

- `Retry-After` and the rate-limit headers travel in `Error.Headers`,
  as `Client` already does for Open Responses upstreams.

## Build and release

A committed `go.work` at the repository root lists `.`, `conformance`
and each provider module, so editors and `go build ./...` in any
directory see the tree. It is not what makes a release work: the
`replace` directives are, because `go mod tidy` ignores the workspace.
`./...` does not cross module boundaries, so the Makefile loops over
the modules; `PROVIDERS` lists the provider modules and `SUBMODULES`
includes them. `go mod tidy` runs per module.

Every published module is released at one version, from one commit,
and each provider requires the root at exactly that version. Tags are
`vX.Y.Z`, `providers/anthropic/vX.Y.Z` and `providers/gemini/vX.Y.Z`,
and a provider that did not change still gets its tag. `make release
VERSION=vX.Y.Z` points every provider's root require at the version,
dates the changelogs, tidies, runs `make check`, commits, guards and
tags the root and then each provider with `make release-guard`, and
pushes the branch and every tag in one `git push --atomic`, so no tag is
visible without the others. `make extracted` builds, vets and tests
each provider with its `replace` dropped, as a consumer gets it.
CLAUDE.md holds the whole procedure and the reason for each guard.

Workspace mode rejects `-mod=mod`, so a `GOFLAGS=-mod=mod` in the
environment fails as soon as `go.work` exists. The default
`-mod=readonly` works.

CI caches each module's `go.sum`. Live tests against a real provider
are a manual target that reads a key from the environment; they never
run in CI.

## Environment variables

The library takes explicit configuration; only examples read the
environment. For Vertex the examples use Google's names,
`GOOGLE_CLOUD_PROJECT` and `GOOGLE_CLOUD_LOCATION`, because the Gemini
SDK reads exactly those itself (with `GOOGLE_GENAI_USE_VERTEXAI`
selecting the backend) and the Anthropic example can read the same two.
Keys come from `ANTHROPIC_API_KEY` and `GEMINI_API_KEY`. The Open
Responses side keeps `OPENRESPONSES_BASE_URL`, `OPENRESPONSES_API_KEY`
and `OPENRESPONSES_MODEL`.

## Anthropic

Dependency: `github.com/anthropics/anthropic-sdk-go/v2` (v2.10.0 at the
time of writing), which sends API version 2026-10-21. Its module graph includes `aws-sdk-go-v2`,
`google.golang.org/api`, `grpc` and OpenTelemetry, which is why this is
a module rather than a package.

The adapter takes an `anthropic.MessageService`, the one service it
uses. Both `anthropic.Client` and `bedrock.MantleClient` expose one as
`.Messages`, so a single constructor covers every endpoint:

```go
sdk.NewClient(option.WithAPIKey(key)).Messages                       // direct
sdk.NewClient(vertex.WithGoogleAuth(ctx, location, project)).Messages // Vertex, Application Default Credentials
sdk.NewClient(bedrock.WithLoadDefaultConfig(ctx)).Messages            // Bedrock, InvokeModel
mantle.Messages                                                       // Bedrock Mantle, from bedrock.NewMantleClient
```

The SDK's package is also named `anthropic`, so code that imports both
aliases one; the examples import the SDK as `sdk`.

`vertex.WithGoogleAuth` resolves ADC through
`google.FindDefaultCredentials` and maps `global`, `us`, `eu` and
regional hosts. Per-model regions mean one client per region; route by
`req.Model` outside the adapter.

### Request

| Open Responses | Messages |
|---|---|
| `instructions`, then the `system` and `developer` messages before every other item | `system` |
| a `system` or `developer` message after any other item | text blocks of a user turn, in place |
| consecutive same-role items | one message; every `function_call_output` after an assistant turn joins one user message of `tool_result` blocks |
| `call_id` outside `^[a-zA-Z0-9_-]+$` | `call_` and the first 24 hex digits of its SHA-256, on the `tool_use` and its `tool_result` (rule 9) |
| `FunctionTool` | `tools[]` with `input_schema` and `strict` |
| `tool_choice` auto / none / required / function | auto / none / any / tool |
| `parallel_tool_calls: false` | `disable_parallel_tool_use` |
| `max_output_tokens` | `max_tokens`, which is required; `WithMaxTokens` sets the default (32768) |
| `reasoning.effort` | by model, from the ID (rule 1; README table): before 4.6 `thinking: enabled` with a `budget_tokens` per effort; otherwise `output_config.effort` (`minimal` as `low`) with `thinking: adaptive`, `display: summarized` or `omitted` by `reasoning.summary`; `WithThinking` fixes the encoding. With a forced tool Claude refuses thinking: the effort goes alone, and a summary, or an effort before 4.6, is `invalid_request` (rule 3; README table) |
| `reasoning.effort: none` | `thinking: disabled`; `between_tools` on Sonnet 5.5; `invalid_request` naming the model on Opus 5.5, Fable and Mythos, which cannot turn thinking off |
| `reasoning["openresponses-experimental.effort"]: max` | `output_config.effort: max` (a 32000 budget before 4.6); `xhigh` is never `max` |
| `reasoning.summary` alone | `thinking: adaptive` with `display: summarized` (a `high` budget before 4.6) |
| `text.format` json_schema | `output_config.format`; `json_object` is `invalid_request`, there is no schema-free mode |
| `safety_identifier` | `metadata.user_id` |
| `metadata` | accepted and echoed on the response, never sent upstream |
| `prompt_cache_key` | top-level `cache_control: ephemeral`, with `ttl` when `WithCacheTTL` sets one; the client asked for caching, and the key has nothing to name |
| `service_tier` | `auto` and `default` (`standard_only`); `flex` and `priority` are `invalid_request` |
| `temperature`, `top_p`, and `top_k` as `anthropic.top_k` or forwarded | `invalid_request` at any value: API version 2026-10-21 (anthropic-sdk-go v2) refuses them |
| `presence_penalty`, `frequency_penalty`, `max_tool_calls`, `tool_choice` allowed_tools, `input_video` | `invalid_request` |
| `include` of `message.output_text.logprobs` | `invalid_request`; Claude returns no logprobs |
| `top_logprobs` without that include | accepted without effect; on its own it requests nothing |
| `input_image.file_id`, `input_file.file_id` | Files API sources |
| `ReasoningItem`, issuer `anthropic` or none, with `encrypted_content` | `thinking` block from the summary text and the signature |
| `ReasoningItem` of another issuer, or without `encrypted_content` | left out (rule 5; README) |
| `refusal` part of an assistant message | left out; a message left empty is not sent. It renders `stop_details.explanation`, which a request has no form for, and replayed it makes Claude refuse later requests (README; #77) |
| an input whose last sent item is on the assistant side | `invalid_request` naming that item; Claude would read it as prefill (rule 10; README). Not a server-side tool block last (`server_tool_use`, `mcp_tool_use`, `*_tool_result`), a paused turn a caller resumes |
| `anthropic.*` items | the `block` they carry, replayed verbatim through `param.Override` |
| `anthropic.<block type>` content parts | the `block` they carry, in `tool_result` content or message content |
| `gemini.*`, `chatcompletions.*` items and content parts | left out; a message left empty is not sent (rule 4; README) |
| `image_url`, `file_url`, `file_data` holding a `sidecar:` reference | `invalid_request` naming the field (rule 4) |
| `Request.Extra` `anthropic.<field>` | the Messages field `<field>`; `invalid_request` when the mapping set it |
| `Request.Extra` `gemini.*`, `chatcompletions.*` | `invalid_request` with `param` (rule 8) |
| other `Request.Extra` members | dropped; forwarded under `WithExtra`, never over a mapped field |

### Response

| Messages | Open Responses |
|---|---|
| `text` | message `output_text`; citations become annotations |
| `tool_use` | `FunctionCall`; `id` becomes `call_id`, input is re-encoded as JSON |
| `thinking` | `ReasoningItem`: text as the summary, signature as `encrypted_content`, `openresponses-experimental.issuer: anthropic` |
| `redacted_thinking`, `server_tool_use`, tool result blocks, anything newer | `anthropic.<block type>` `UnknownItem` carrying the block; input deltas are folded in before it is emitted |
| `end_turn`, `tool_use`, `stop_sequence` | `Complete` |
| `max_tokens`, `model_context_window_exceeded` | `Incomplete(max_output_tokens)` |
| `refusal` | `Incomplete(content_filter)`; Claude's explanation, when sent, as a `Refusal` content part; the category as `incomplete_details["anthropic.refusal_category"]` |
| `pause_turn` | the turn's output is replayed as the assistant message and the call re-issued, up to `WithContinuations` (8); then `Incomplete(max_output_tokens)` with `incomplete_details["anthropic.stop_reason"]` `pause_turn` (rule 11) |
| citations | `web_search_result_location` becomes a `url_citation` spanning the text block it arrived on; other citation types are `anthropic.<type>` annotations |
| usage | `input_tokens` is input + cache read + cache creation; cache read becomes `cached_tokens`, cache creation `openresponses-experimental.cache_write_tokens` with `cache_write_tokens_by_ttl` (5m, 1h), thinking tokens `reasoning_tokens`; summed across resumed turns |
| `GET /v1/models/{id}` (with `WithModels`) | `Describe`: `Info` as docs/extensions.md section 7 maps it |
| `usage.service_tier` on `message_start` | `service_tier`: `standard` is `default`, `priority` is `priority`; `batch` or none keeps the requested tier; the last resumed turn's wins |

Streaming: `content_block_start` opens a `Message`, `FunctionCall` or
`Reasoning` writer; deltas feed `Text`, `Arguments`, or `Text` and
`EncryptedContent`; `message_delta` carries the stop reason and usage.
A writer closes when the next block starts or the response ends, not
at `content_block_stop`: that arrives before the stop reason, and a
block the token limit cut off must still be open for `Incomplete` to
mark it.

Errors: `*anthropic.Error` maps to `*openresponses.Error` by the
API's error type, whether it came as an HTTP status or as an `error`
event in the stream, by the table in the README (the Errors section
above); an unknown type falls back to the HTTP status. "prompt is too
long" is `context_length_exceeded`; `billing_error`, any 402, and an
`invalid_request_error` saying "credit balance is too low" or "API
usage limits" are `insufficient_quota`, each with its status. `Retry-After` and the rate-limit
headers are copied into `Error.Headers`, as `Client` already does for
Open Responses upstreams.

Open: whether compaction uses the server-side beta or a summarising
call. `redacted_thinking` is an extension item rather than a reasoning
item because a reasoning item with only `encrypted_content` is the
common shape of a thinking block whose display is omitted, and the two
must replay as different blocks.

## Gemini

Dependency: `google.golang.org/genai` (v1.85.0 at the time of writing).
The adapter takes a `*genai.Client`:

```go
genai.NewClient(ctx, &genai.ClientConfig{APIKey: key, HTTPOptions: genai.HTTPOptions{APIVersion: "v1beta"}}) // Gemini API
genai.NewClient(ctx, &genai.ClientConfig{Backend: genai.BackendVertexAI, Project: p, Location: l})           // Vertex, ADC
```

### Where it differs from Anthropic

- `FunctionResponse` needs `Name`, and `function_call_output` carries
  only `call_id`. Look back through `req.Input` for the `FunctionCall`
  with that `call_id`; the handler's inlined history guarantees it is
  there.
- Function-call arguments are `map[string]any`, so `arguments` goes
  through `json.Marshal` and `json.Unmarshal`. The Gemini API often
  omits the call `ID`; mint one with `openresponses.NewID`.
- Thoughts are summaries. `Part{Thought: true}` text feeds
  `ReasoningWriter.Summary`. Gemini puts `ThoughtSignature` on the first
  part after the thoughts (the function call, in a tool turn), so the
  decoder emits a reasoning item carrying it in `encrypted_content`
  just before that part, and the encoder holds a reasoning item's
  signature until the next non-thought part of the model turn and puts
  it there, giving it a thought part of its own only when the turn
  ends without one. The replayed turn has Gemini's own layout.
- Every reasoning item the decoder emits carries
  `openresponses-experimental.issuer: "gemini"` (rule 5). On input
  only an item issued by `gemini` is sent. One another issuer wrote, or
  one with no issuer, is left out whole, summary included: Claude's
  signatures are base64 as Gemini's are, so an unattributed item's
  origin cannot be told. On a Gemini 3 model, the first function call
  of each model step gets Google's documented placeholder,
  `skip_thought_signature_validator`, when it has no signature of its
  own, so Gemini 3 accepts a transcript switched from another provider.
- `instructions` and the system and developer messages that precede
  every other input item form the system instruction. A system or
  developer message after any other item stays in place as text parts
  of the user turn.
- Tools use `FunctionDeclaration.ParametersJsonSchema`; `Parameters
  *Schema` is an OpenAPI subset and lossy. `strict` has no equivalent
  and is accepted without effect, the documented exception to rule 3.
  A `gemini.<name>` tool is the server tool of that name: the slug is
  stripped, `snake_case` becomes `camelCase`, and the tool's other keys
  are its configuration in the SDK's wire form, so
  `{"type": "gemini.google_search", "excludeDomains": [...]}` needs no
  per-tool code. Extension items carry a part the same way:
  `{"type": "gemini.<kind>", "id": ..., "part": <genai part>}`, and are
  replayed into the model turn on input.
- `tool_choice` auto / none / required map to
  `FunctionCallingConfig.Mode` AUTO / NONE / ANY; a named function is
  ANY with `AllowedFunctionNames`. There is no `parallel_tool_calls`
  knob.
- `reasoning.effort` goes as `thinkingLevel` or `thinkingBudget`, by
  the model ID table in the README (rule 1): IDs starting `gemini-1.`
  or `gemini-2.` take budgets, everything else takes levels, and
  `WithThinking` fixes the encoding. minimal / low / medium / high map
  to the levels one to one and to budgets 512 / 4096 / 8192 / 24576.
  `xhigh` is the highest setting the model takes: `HIGH`, or the
  model's maximum budget by the README's table from Google's thinking
  docs (2.5 Pro 32768, 2.5 Flash and Flash-Lite 24576, 24576 for a
  model it does not know). `none` is `thinkingBudget: 0` in both encodings,
  since the level field has no value for it; a model that cannot stop
  thinking refuses it upstream. `openresponses-experimental.effort` is
  ignored, since its fallback `xhigh` is already the highest setting. Any
  `reasoning.summary` sets `IncludeThoughts: true`.
- Temperature, top_p and both penalties are native. The
  `message.output_text.logprobs` include sets `ResponseLogprobs`, and
  `top_logprobs` sets `Logprobs` alongside it; `top_logprobs` without
  the include requests nothing. `max_output_tokens` is optional.
  `CandidateCount` is pinned to 1. `metadata` becomes `Labels` on
  Vertex only. `prompt_cache_key` is a caching hint; Gemini caches
  implicitly, so the key is accepted without effect.
- Top-level `Request.Extra` (rule 8): a member under `anthropic.`,
  `chatcompletions.` or `gemini.` (no Gemini request parameter is
  defined yet) is `invalid_request` naming it, shared members are
  ignored, and any other is dropped unless `WithExtra` forwards it
  into the `GenerateContent` body without overriding a mapped key.
- Structured output is `ResponseMIMEType: "application/json"` with
  `ResponseJsonSchema`.
- Images, files and video: data URLs become `InlineData`; every other
  URL becomes `FileData` with the media type inferred from the path.
  Which references a backend can read (`gs://` on Vertex AI, Files API
  and YouTube URLs on the Gemini API) is for the backend to say, per
  rule 1; a fetcher option for plain `https://` images can come later.
  `file_id` has no lookup here and is `invalid_request`. A `sidecar:`
  reference in any of them is `invalid_request` naming the field
  (rule 4).
- `anthropic.*` and `chatcompletions.*` items and content parts are
  left out, a message left empty with them (rule 4); on Gemini 3 the
  function calls of such a transcript get the placeholder signature.
- Finish reasons: STOP is `Complete`; MAX_TOKENS is
  `Incomplete(max_output_tokens)`; SAFETY, RECITATION, BLOCKLIST,
  PROHIBITED_CONTENT, SPII and the IMAGE_* reasons are
  `Incomplete(content_filter)`; MALFORMED_FUNCTION_CALL,
  UNEXPECTED_TOOL_CALL and OTHER are `ModelError`. CONTINUATION is
  continued: the request is re-sent with `ContinuationToken`, up to
  `WithContinuations` (8), into the same response; at the limit, or
  with no token, `Incomplete(max_output_tokens)` with
  `incomplete_details["gemini.finish_reason"]` `CONTINUATION` (rule
  11). The SDK's `AutomaticContinuation` is off, since it has no
  bound. A blocked prompt
  (`PromptFeedback.BlockReason` with no candidates) is
  `Incomplete(content_filter)` with empty output.
- Usage: `PromptTokenCount + ToolUsePromptTokenCount` is input,
  `CachedContentTokenCount` is cached, `CandidatesTokenCount +
  ThoughtsTokenCount` is output, `ThoughtsTokenCount` is
  `reasoning_tokens`, each summed across continued requests. Gemini
  reports no cache writes, so
  `openresponses-experimental.cache_write_tokens` is never set.
  `ResponseID` and `ModelVersion` fill the response. `TrafficType`,
  which only Vertex AI reports, is the served `service_tier`: ON_DEMAND
  is `default`, ON_DEMAND_PRIORITY `priority`, ON_DEMAND_FLEX `flex`;
  ON_DEMAND_OFFPEAK and PROVISIONED_THROUGHPUT, which have no Open
  Responses tier, or none keep the requested tier.
- Grounding becomes `URLCitation` annotations from
  `GroundingChunks[i].Web` joined through `GroundingSupports[].Segment`.
  Gemini's segment offsets are bytes within a part and the spec's
  `start_index` is a character index within the message, so each
  segment is located by its text in the accumulated message and
  converted to character offsets; `end_index` is exclusive.
- Streaming: `GenerateContentStream` yields chunks whose parts are
  deltas for text and thoughts, but a `FunctionCall` part arrives whole
  by default. Open, write and close it in one step; the client sees one
  `function_call_arguments.delta` with the full JSON, which the spec
  allows. `FunctionCallingConfig.StreamFunctionCallArguments` and
  `PartialArgs` exist for streamed arguments and are out of scope for
  the first version. The last chunk carries `FinishReason` and
  `UsageMetadata`.
- Errors: `genai.APIError{Code, Message, Status}` takes its type from
  `Code` by `ErrorTypeForStatus`, with the lower-cased `Status` as the
  code, so 401 `UNAUTHENTICATED` and 403 `PERMISSION_DENIED` are
  `invalid_request` with that status, never `server_error`. An
  `INVALID_ARGUMENT` overflow message, the Gemini API's "The input token
  count (N) exceeds …" or Vertex AI's "the input token count is N but
  model only supports up to M" with N above M, is
  `context_length_exceeded`. An envelope inside the stream maps as the
  same one on a non-2xx response; one with no code or a 2xx code takes
  the HTTP status its gRPC `Status` stands for, and one with neither
  takes its status from its type. The SDK
  drops an envelope sent as an SSE `data:` event, which then surfaces
  as `truncated_stream`. `APIError` exposes no headers, so
  `Retry-After` is synthesized from a `google.rpc.RetryInfo` in
  `Details` when one is present.
  A model error's message is the candidate's `finishMessage`, on both
  backends since genai v1.81, or a generic one that names the finish
  reason when Gemini sends none.
- `Describe` (`openresponses.Describer`) reads `models.get`:
  `inputTokenLimit`, `outputTokenLimit` and `thinking`, with efforts
  `["none"]` when not thinking. On Vertex AI it returns the source
  alone, since that model resource carries none of them.
- Compaction is unsupported. Implicit caching is automatic; explicit
  `CachedContent` is a resource name that could ride in `Extra` later.

## Chat Completions

The third adapter is a protocol, not a provider: `chatcompletions/` in
the root module, next to `websocket/`, because it needs nothing beyond
the standard library and reuses `Client` for address, auth and
transport. It covers the long tail (DeepSeek, Mistral, Groq, Together,
Fireworks, Cerebras, xAI, Perplexity, llama.cpp, LiteLLM, Vertex's
OpenAI-compatible endpoint, Azure's legacy path) with one
implementation. The slug is `chatcompletions.`. The protocol has no
extension blocks to carry, so only the error members below use it.

Where it differs from the SDK-backed adapters:

- Most of the request maps one to one: sampling and penalties,
  `parallel_tool_calls`, `reasoning_effort`,
  `response_format` (both `json_object` and `json_schema`),
  `verbosity`, `service_tier`, `safety_identifier`,
  `prompt_cache_key`, `metadata` and `tool_choice` including
  `allowed_tools`. `n` is pinned to 1 and `stream_options.include_usage`
  is always on.
- The `message.output_text.logprobs` include sends `logprobs: true`,
  with `top_logprobs` alongside it when set; `top_logprobs` without the
  include requests nothing.
- Reasoning has no standard field. Decoding accepts `reasoning_content`
  (DeepSeek) and a string `reasoning` (OpenRouter, Groq) into the
  reasoning item's content; there is no signature. Replay is opt-in
  through `WithReasoningReplay(field)`, because providers disagree on
  whether reasoning may be sent back at all; without it reasoning
  items are accepted and not sent, the documented exception to rule 3,
  and `reasoning.summary` has no effect.
- `anthropic.*` and `gemini.*` items and content parts are left out,
  a message left empty with them (rule 4), the other exception to rule
  3. An `image_url` or `file_data` holding a `sidecar:` reference is
  `invalid_request` naming the field.
- A chunk's `service_tier` is the response's when it is one of the
  specification's four; anything else (OpenAI's `scale`) keeps the
  requested tier.
- `max_output_tokens` is sent as `max_tokens` unless
  `WithMaxTokensField` says `max_completion_tokens`; providers split.
- `WithExtra` forwards `Request.Extra` for provider parameters
  (`top_k`, routing), never overriding a mapped key. Off by default. A
  member under `anthropic.` or `gemini.` is `invalid_request` naming it,
  with or without the option (rule 8).
- Function outputs are one `tool` message each. A
  `function_call_output` with image or file parts is sent as a `tool`
  message holding its text parts (or the text `[see next message]` when
  it has none), and its image and file parts follow in one `user`
  message after the run of tool messages, introduced by a text part
  `Output of call <call_id>:`. When several outputs in one run have
  such parts, that one message holds each output's introduction and
  parts in the order of the outputs. This replaces the earlier rule that
  function outputs were text only, under which an image in a tool result
  was `invalid_request`. `input_video`, in a function output or a
  message, `file_url` and image `file_id` have no place in the protocol
  and are `invalid_request`. Assistant history
  folds into one assistant message per turn since tool calls are a
  field of the message that made them.
- Tool calls stream by index and are opened when the name is known
  (the first delta everywhere in practice); a call resuming after a
  later one started is an upstream error.
- An HTTP error's status decides its type by the Errors section's
  table, as it does for `Client`. A
  mid-stream `{"error": …}` frame fails the response with the status
  its `code`, else its `type`, has on a non-streamed response, and that
  status's type: a code from 400 to 599, as a number (OpenRouter) or a
  string (LiteLLM), is the status itself, and OpenAI's names map as
  OpenAI sends them (`rate_limit_exceeded` and `rate_limit_error` 429,
  `invalid_request_error` 400, `authentication_error` 401,
  `permission_error` 403, `server_error` 500, and Claude-compatible
  `overloaded_error` 529). A frame naming neither is a `server_error`.
- A 400, 413 or 422 refusal, or a frame naming neither status nor a
  known error, is a context overflow (`context_length_exceeded`) when its code
  is `context_length_exceeded` (OpenAI), its type is
  `exceed_context_size_error` (llama.cpp), or its message contains,
  ignoring case, "maximum context length" (OpenAI, vLLM, DeepSeek,
  OpenRouter), "exceeds the available context size" (llama.cpp), "too
  large for model with" (Mistral), "prompt is too long" (Claude's
  compatible endpoint) or "exceeds the maximum number of tokens allowed"
  (Gemini's). An overflow is the input alone exceeding the window, so a
  message carrying counts is one only when they say so: the window from
  "maximum context length is N", and the input from "N input tokens",
  "resulted in N tokens" or "(N in the messages", else the total from
  "requested [about] N tokens" less "N in the completion" or "N in the
  output". A message without counts that names `max_tokens` or
  `max_completion_tokens` refuses the output limit and is not one.
- An error whose code or type is `insufficient_quota` (OpenAI, which
  sends it with a 429), or any 402 (OpenRouter's exhausted credits)
  whose code is not `context_length_exceeded`, is `invalid_request`
  with code `insufficient_quota` (docs/extensions.md section 6), with
  the status it came with. A stream frame naming `insufficient_quota`
  reads as OpenAI's 429, and one with code 402 as a 402.
- The error's code is the envelope's `code`, else its `type`, else
  `http_<status>` (`upstream_error` for a frame). Its `param` and the
  failure headers are kept. The envelope's `type` is kept as the
  error's `chatcompletions.type` member, and an envelope `code` the
  adapter replaces, as for an overflow, as `chatcompletions.code`, in
  its string form.
- Usage maps `prompt_tokens`, `completion_tokens`, `cached_tokens` and
  `reasoning_tokens`. OpenRouter's `prompt_tokens_details.cache_write_tokens`
  becomes `openresponses-experimental.cache_write_tokens`
  (docs/extensions.md section 5), and DeepSeek's
  `prompt_cache_hit_tokens` is `cached_tokens` when
  `prompt_tokens_details` has none. Every other member of the usage
  object and its two details objects is kept in `Extra` at the same
  depth, such as OpenRouter's `cost`.
- The SSE reader moved to `internal/sse` so the root package and this
  one share it.

## Shared code

With both adapters written, this is what they share. Duplicated
verbatim: `parseDataURL`, `typeByExtension`, the `unsupported` and
`invalid` error helpers, and `messageText`. Same shape on different
SDK types, so not shareable as code: turn folding, message content
encoding, function output encoding, the extension item wrapper (`part`
for Gemini, `block` for Anthropic) and the streaming decoder's
one-open-writer discipline. Provider-specific with no counterpart: the
`call_id` to name lookback and the pending-signature carrier (Gemini),
`pause_turn` continuation and block-boundary citations (Anthropic).

Nested modules cannot import a root `internal/`, so the duplicated
helpers stay duplicated until they are worth a root export.
`ParseDataURL` is the candidate: data URLs are part of the spec's own
`input_image` and `input_file`, so a root helper is justified on its
own terms. The rest is too small to export.

## Order of work

1. Wiring: `go.work`, `SUBMODULES`, the release targets, CI cache entries,
   and a sentence in CONTRIBUTING that provider knowledge lives here and
   never in the root.
2. `providers/gemini`: module, request encoder with its
   `invalid_request` cases, streaming decoder, fixture tests, README.
   Done.
3. `providers/anthropic`: the same, plus the thinking round-trip
   through a tool-use turn and `pause_turn` continuation. Done.
4. Examples inside each module, and a manual live-test target that
   reads a key from the environment.
5. A fetcher option for `https://` images on Gemini.
6. Compaction for both, once there is a design.
7. `ParseDataURL` to the root, if a third consumer appears or the two
   copies drift.
