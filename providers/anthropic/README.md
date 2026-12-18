# anthropic

An [openresponses](https://github.com/ChristopherDavenport/openresponses)
adapter for Claude, over the
[anthropic-sdk-go v2](https://pkg.go.dev/github.com/anthropics/anthropic-sdk-go/v2)
Messages API. It is a separate module so the SDK stays out of the root
library's dependency graph:

```sh
go get github.com/ChristopherDavenport/openresponses/providers/anthropic
```

Requests map onto one Messages call and its stream maps back onto Open
Responses items. Compaction is not supported. `providers/PLAN.md` at
the root of the repository has the full mapping.

## Client construction

The adapter takes the SDK's `MessageService` and knows nothing about
endpoints or credentials. Every client the SDK builds exposes the
service as its `Messages` field, so the Claude API, Vertex AI and
Bedrock differ only in how the client is built:

```go
import (
    sdk "github.com/anthropics/anthropic-sdk-go/v2"
    "github.com/anthropics/anthropic-sdk-go/v2/bedrock"
    "github.com/anthropics/anthropic-sdk-go/v2/option"
    "github.com/anthropics/anthropic-sdk-go/v2/vertex"
)

messages := sdk.NewClient(option.WithAPIKey(key)).Messages                       // Claude API
messages := sdk.NewClient(vertex.WithGoogleAuth(ctx, location, project)).Messages // Vertex AI
messages := sdk.NewClient(bedrock.WithLoadDefaultConfig(ctx)).Messages            // Bedrock

http.Handle("/v1/", openresponses.NewHandler(anthropic.New(messages)))
```

The Vertex form uses Application Default Credentials
(`gcloud auth application-default login`, `GOOGLE_APPLICATION_CREDENTIALS`,
or the metadata server) and takes `global`, `us`, `eu` or a region as
the location. A `bedrock.MantleClient` works the same way through its
`Messages` field. The SDK's package is also named `anthropic`, so code
that imports both aliases one.

SDK v2 sends API version `2026-10-21`. On Amazon Bedrock
(`bedrock-runtime`) that version serves only Claude 4.7 and later; a
caller of an older model there has to stay on an adapter release built
on SDK v1. The version refuses `temperature`, `top_p` and `top_k`,
which the adapter therefore refuses before sending (see below).

`WithMaxTokens` sets the `max_tokens` sent when a request has no
`max_output_tokens` (the Messages API requires it; the default is
32768). `WithContinuations` sets how many times a turn Claude pauses
for a long-running server tool is resumed before the response ends
incomplete with what it has (default 8; zero or less never resumes).
`WithCacheTTL` sets how long the prompt cache keeps what a request
writes, for requests that carry `prompt_cache_key`. Unset, the API's
five minutes apply; `sdk.CacheControlEphemeralTTLTTL1h` keeps it for
an hour. A one-hour write costs twice the base input price, against
1.25 times for five minutes, so pick it when requests sharing a prefix
arrive 5 to 60 minutes apart.

## Request

`instructions`, then the system and developer messages that come before
every other input item, in order, form `system`. A system or developer
message after any other item stays where it is, as text blocks of a user
turn with its text unchanged, joining the user message around it: a
note after tool results follows them in the same user message. A later
system message is therefore never moved into `system`, which is the
front of the prefix the prompt cache matches. Claude's mid-conversation
system message is not used.

Claude holds a `tool_use` id to `^[a-zA-Z0-9_-]+$`, and a `call_id`
from another server may fall outside it (`functions.read:0`). Such a
`call_id` is sent as `call_` followed by the first 24 hex digits of the
SHA-256 of the `call_id`'s UTF-8 bytes, on the `tool_use` and on the
`tool_result` that answers it, so the two still pair; `functions.read:0`
becomes `call_c216cab2de2e56d547b4e634`. A `call_id` the pattern accepts
is sent unchanged. The rewrite holds within the request only: response
items carry the ids Claude issued. The other items fold into alternating
messages: every user-side item (user messages, function outputs) joins
one user message and every assistant-side item (assistant messages,
function calls, reasoning, `anthropic.` items) one assistant message. Within a user turn every
`tool_result` block comes first and the other blocks after them, each in
input order, as Claude requires: a developer note or user message that
arrived between two function outputs follows both results.

### Request members outside the specification

Unknown top-level members of a request (`Request.Extra`) are read by
kind, as PLAN rule 8 and docs/extensions.md section 1.5 say:

- `anthropic.<field>` is a Messages API parameter: the request is sent
  with `<field>` set to the member's value, as given, so
  `{"anthropic.inference_geo": "us"}` sends `inference_geo: "us"`.
  `anthropic.temperature`, `anthropic.top_p` and `anthropic.top_k` are
  refused, as the request fields are. A
  member naming a field the adapter already sets from the request
  (`anthropic.max_tokens`, `anthropic.thinking` when an effort is set,
  ...) is `invalid_request` with `code: invalid_value` and `param` the
  member's name, rather than overriding the mapping. Whether Claude
  takes the field is the API's to say.
- A member under any other slug (`gemini.`, `chatcompletions.`,
  `claudecli.`, `acme.`: any name with a dot that is neither
  `anthropic.` nor `openresponses-experimental.`) is `invalid_request`
  with `code: unsupported_parameter` and `param` the member's name: it
  is a setting for a provider this one cannot honour (docs/extensions.md
  section 1.5).
- A shared `openresponses-experimental.` member at the top level is not
  one this adapter implements, so it is ignored.
- Any other member is dropped. `WithExtra` forwards it into the request
  as it is, never overriding a field the adapter set; off by default.
  A `top_k` it would forward is refused.

## Late outputs

A function call's late output (`openresponses-experimental.late`,
docs/extensions.md section 9) is never sent as a second result for its
call. Before it encodes `input` the adapter calls `openresponses.Present`
with the issuer `anthropic`: the late output is replaced by the client's offer,
by a presentation of this adapter handed back, or by the default frame,
a user message. What it sent in place comes back as
`openresponses-experimental.presentations` on the response (and on a
stream's response events), with `of` in positions of the request's
`input`. Hand it back on later requests so the same item is sent the
same way. The request members `offers` and `presentations` are not sent to the
provider.

## What the request mapping rejects and ignores

A request field the Messages API has no equivalent for comes back as an
`invalid_request` error with `code: unsupported_parameter` and `param`
naming the field, rather than being dropped: `temperature` and
`top_p` at any value, their defaults included, since API version
`2026-10-21` refuses them (the message says so), `presence_penalty`,
`frequency_penalty`, `include` of `message.output_text.logprobs`
(Claude returns no logprobs), `max_tool_calls`, `truncation: auto`, `text.verbosity`, `text.format`
of type `json_object` (there is no schema-free JSON mode),
`service_tier` `flex` and `priority`, `tool_choice` of type
`allowed_tools`, `input_video`, `compaction` and `item_reference`
items, tools from other providers' slugs, and items and content parts
that carry no `openresponses-experimental.issuer` under a slug other
than `anthropic.` or `openresponses-experimental.` (`gemini.`,
`claudecli.`, `acme.`), with `param` naming the record's `type`
(docs/extensions.md section 1.6): nobody claimed such a record, so it
is not left out silently. `previous_response_id`
reaching the adapter means the handler has no `ResponseStore`, and is
`previous_response_not_found`.

An input that would end the Messages request on an assistant turn is
`invalid_request` with `code: invalid_value` and `param` naming the
item it would end on (docs/extensions.md section 1.8, #77). Claude
reads a trailing assistant turn as a prefix to continue (prefill), and
Anthropic documents that models from Claude 4.6 on do not support it
and answer it with a 400, where in Open Responses a trailing assistant
item is context to respond after. The 400 that #77 was filed for,
though worded as a prefill refusal, came from a replayed `refusal`
part in a request that ended on a user turn; see below. Two inputs
end that way: the last item is an assistant message, a function call,
reasoning that is sent, or an `anthropic.` item other than a
server-side tool block; or every item after the last of those sends
Claude nothing, such as a user message whose parts are all another
issuer's records, so the assistant turn comes last. The adapter
neither drops nor adds an item to make such a request pass.

A turn Claude paused (`pause_turn`) is not prefill: the adapter's own
continuation sends the paused output last, as Claude asks, and so may
a caller. An input whose last sent item is a server-side tool block,
as a paused turn that the adapter did not resume
(`WithContinuations(0)`, or the continuations ran out) may end, is sent
as it is: `anthropic.server_tool_use` or `anthropic.mcp_tool_use` (a
server or MCP tool call), or any `anthropic.<kind>_tool_result` (a
server-side tool's result, such as `anthropic.web_search_tool_result`
or `anthropic.mcp_tool_result`). A caller cannot write a prefix with
such blocks. A known limit: a paused turn that ends on text or thinking
is refused as prefill. Only the response's `incomplete_details` marks
the turn as paused, and the items a caller sends back carry nothing, so
the adapter cannot tell such a resume from a prefix.

An image or file whose `image_url`, `file_url` or `file_data` is a
`sidecar:` reference (`sidecar:sha256:<hex>`, docs/extensions.md
section 1.7) is `invalid_request` with `code: invalid_value` and
`param` naming the field. The reference names a blob in a session
store, which the caller resolves to the media's bytes before sending;
the adapter never fetches it and never passes it to Claude as a URL.

Left out of the request, the documented exception to dropping nothing
(docs/extensions.md section 1.6): an input item or content part whose
`openresponses-experimental.issuer` names another issuer (its
`<issuer>` part is not `anthropic`), under any slug, wherever it sits,
in a message of any role or in a function output. It is that issuer's
record of its own output, such as Gemini's `executableCode` or the
claude CLI provider's transcript items, which Claude cannot read, and refusing it would fail every request
after a conversation moves to Claude. A message left with no content is
not sent, and a function output is sent without the part. Only what is
sent to Claude changes: the request the adapter was given keeps the
item, so a stored response or session record still carries it for the
provider that wrote it. Nothing in the response reports the omission.
Reasoning another issuer stamped, or that carries no issuer, is left
out too; see [Responses](#responses). An `anthropic.` record with no
issuer is replayed as this adapter's own.

An assistant message's `refusal` parts are left out as well, whoever
wrote them: this adapter, from Claude's `stop_details.explanation`
(see [Responses](#responses)), or another provider earlier in the
conversation, such as an OpenAI refusal through the Chat Completions
adapter. A refusal has no form in a Messages request; Anthropic's
refusal guidance is to discard a refused response's output; and sent
back as text, it can make Claude refuse a later request of the
conversation with a 400 whose message speaks of assistant prefill,
though the request ends on a user turn (#77). An assistant message with
nothing else is not sent, so `[user, refusal-only assistant]` is sent
as the user turn alone, where the prefill check refused it before, and
`[user A, refusal-only assistant, user B]` as one user turn of A and B:
Claude is not told that it refused. This is the one case where leaving
an item out lets a request through that would otherwise be refused.
The caller's input keeps the part, as with every item left out.

Accepted without effect: `metadata` (echoed on the response, never sent
upstream), `input_image.detail`, `include` of
`reasoning.encrypted_content` (thinking signatures are always emitted),
`top_logprobs` without the logprobs include (on its own it requests
nothing, and it is echoed on the response), `stream_options` and
`store` (the handler's concerns).
`safety_identifier` becomes `metadata.user_id`. `prompt_cache_key`
turns on prompt caching for the request: Claude caches on request, and
the key itself has nothing to name; `WithCacheTTL` sets how long the
cache keeps it. `reasoning.effort` and `reasoning.summary` map as the
next section says.

## Reasoning effort

Claude models differ in the thinking types they take, and each refuses
the others with a 400. The adapter picks the encoding from the model ID
by the table below, which follows Anthropic's per-model table in
[Troubleshooting thinking](https://platform.claude.com/docs/en/build-with-claude/thinking-troubleshooting#thinking-support-defaults-and-rejected-configurations)
and [Extended thinking](https://platform.claude.com/docs/en/build-with-claude/extended-thinking)
(as read 2026-10-27). `WithThinking` fixes the encoding.

| Models | Encoding | `none` sends |
|---|---|---|
| Claude before 4.6 (Opus 4.5, Sonnet 4.5, Haiku 4.5, Claude 4, 3.x) | `ThinkingBudget` | `thinking: disabled` |
| Opus 4.6 to 4.8, Sonnet 4.6, Opus 5, Sonnet 5, Haiku 5.5; an ID that names no version | `ThinkingAdaptive` | `thinking: disabled` |
| Sonnet 5.5 and later Sonnets | `ThinkingBetweenTools` | `thinking: between_tools` |
| Opus 5.5 and later Opuses, every Fable and Mythos | `ThinkingAlwaysOn` | nothing: `invalid_request` |

The documents say Opus 5.5, Fable 5 and 5.1, Mythos 5 and 5.1 and
Mythos Preview are "Always on" and "cannot turn thinking off": they
refuse `disabled`, and "only Claude Sonnet 5.5 accepts
`between_tools`". A request with `none` for one of them would fail, so
the adapter refuses it itself, with `invalid_request`, `param`
`reasoning.effort` and a message naming the model, instead of sending
it. PLAN rule 1 allows this one refusal on a model's behalf because the
document above states the API's refusal for every such model. `low` is the
least thinking those models take.

The other efforts:

| Effort | `ThinkingBudget` | the adaptive encodings |
|---|---|---|
| `minimal`, `low` | `thinking: enabled`, `budget_tokens: 1024` | `output_config.effort: low` |
| `medium` | `budget_tokens: 4096` | `output_config.effort: medium` |
| `high` | `budget_tokens: 16384` | `output_config.effort: high` |
| `xhigh` | `budget_tokens: 24576` | `output_config.effort: xhigh` |
| `openresponses-experimental.effort: max` | `budget_tokens: 32000` | `output_config.effort: max` |
| no effort, a summary | `budget_tokens: 16384` (the API's default effort, `high`) | `thinking: adaptive`, no `output_config.effort` |

- Under the adaptive encodings, every effort except `none` also sends
  `thinking: adaptive`, with `display: summarized` when
  `reasoning.summary` is set and `display: omitted` when it is not.
  Opus 4.6 to 4.8 and Sonnet 4.6 do not think without it; with
  `omitted` the thinking text is empty and the signature still comes
  back, so the reasoning item round-trips.
- Under `ThinkingBudget`, `output_config.effort` is not sent, and any
  summary setting leaves the display to the model. The budget must be
  below `max_tokens`: when it is not, it is lowered to `max_tokens - 1`,
  but never below the API's minimum of 1024, so a `max_output_tokens`
  of 1024 or less with an effort is the API's to refuse.
- `none` turns thinking off and ignores `reasoning.summary`.
- Claude refuses thinking with a forced tool or modified sampling; the
  table below says what each encoding does then. It sends no
  `output_config.effort`, so the API's limits on `disabled` and
  `between_tools` at `xhigh` and `max` do not arise.
- The shared member `openresponses-experimental.effort: max` on
  `reasoning` (docs/extensions.md, section 3) takes the place of
  `reasoning.effort`. The specification's `xhigh` is never sent as
  `max`, because Claude has both. The response does not echo the
  member.
- The model is read from the ID. The family is the first of `opus`,
  `sonnet`, `haiku`, `fable` and `mythos` after `claude-`; the version is
  the first number after `claude-`, and the one after it when that is a
  one- or two-digit minor version, with `-` or `.` between the parts.
  So `claude-opus-4-5`, `anthropic/claude-opus-4.5` (OpenRouter),
  `claude-3-7-sonnet-20250219`, `claude-sonnet-4@20250514` (Vertex) and
  `us.anthropic.claude-haiku-4-5-20251001-v1:0` (Bedrock) all read. A
  Fable or Mythos ID is `ThinkingAlwaysOn` whatever its version. An ID
  with no version after `claude-`, such as an inference profile ARN, is
  `ThinkingAdaptive`, the encoding most current models take.
  `ThinkingFor(model)` returns the encoding an ID reads as, for a client
  that has to know before it sends whether `none` is refused.

### Requests Claude refuses thinking with

Claude refuses `thinking` together with a forced tool: `tool_choice`
`required` (`any`) or a named function (`tool`). The sampling
parameters it also refused thinking with are refused outright under
API version `2026-10-21`. When the request forces a tool:

| Reasoning asked for | Adaptive encodings | `ThinkingBudget` |
|---|---|---|
| `none`, or nothing | as without the parameter | as without the parameter |
| an effort, no summary | `output_config.effort` alone, no `thinking`; Opus 4.6 to 4.8 and Sonnet 4.6 then do not think | `invalid_request`, `code: unsupported_parameter`, `param` the parameter: an effort is only a budget there |
| `reasoning.summary`, with or without an effort | `invalid_request`, `code: unsupported_parameter`, `param: reasoning.summary`: there is no thinking to summarise | the same |

Extension types use the `anthropic.` slug. A tool `{"type":
"anthropic.web_search_20260209", "name": "web_search"}` is that server
tool, sent as written with the slug removed, so every tool the API
offers is reachable without adapter changes.

A content part `{"type": "anthropic.<block type>", "block": <block>}`
is the Claude block it carries, for a block that has no Open Responses
part, such as the `tool_reference` blocks of a tool search result. The
adapter sends the block as given wherever it sends content: in a
function call output's `tool_result` and in a user or assistant
message. Whether the Messages API takes that block type there is the
API's to say. A part without a JSON `block` is `invalid_request`, and
one in a leading system or developer message, which becomes the text
of `system`, is refused with `unsupported_parameter`, as are content
parts under any other slug.

## Responses

Content blocks become items in order: text blocks open or extend an
assistant message, thinking blocks are reasoning items, `tool_use`
blocks are `function_call` items streamed argument by argument, and
every other block (`redacted_thinking`, `server_tool_use`, the tool
result blocks) becomes an `anthropic.<block type>` item whose `block`
key is the block as received. Send those items back in `input` and the
block is replayed unchanged.

Thinking round-trips through `reasoning` items: the thinking text is
the item's summary and the signature is `encrypted_content`, and
encoding the item back produces the same thinking block. Keep
reasoning items in the input you replay; Claude needs the signature
on the next tool-use turn.

Every record the adapter emits as its own carries
`"openresponses-experimental.issuer": "anthropic"` (docs/extensions.md,
sections 1.6 and 4): each reasoning item, from its `output_item.added`
event on, each `anthropic.*` item (`anthropic.redacted_thinking`,
server-side tool blocks) and each `anthropic.*` citation annotation.
Standard messages, text, `url_citation` annotations and function calls
carry none.

On input, a reasoning item goes back as a thinking block only when its
issuer's `<issuer>` part is `anthropic` (any variant) and its
`encrypted_content` is not empty. Any other reasoning item is left out
of the request whole, summary too, the documented exception to
dropping nothing: an item another issuer stamped, and an item with no
issuer, whose `encrypted_content` cannot be told from another
provider's (Claude's signatures and the base64 of Gemini's
`thoughtSignature` are both base64 text). Claude refuses a thinking
block without its signature, and the adapter does not send the summary
as text, which would read to Claude as words it wrote. Records written
before the issuer member existed carry none, so no signature is
replayed from them; a reasoning upstream reached through the root's
`ClientAdapter` (OpenRouter, Ollama, OpenAI) should be given
`WithIssuer` so its reasoning is told apart.

`end_turn`, `tool_use` and `stop_sequence` complete the response.
`max_tokens` and `model_context_window_exceeded` end it incomplete
with `max_output_tokens`. `refusal`, a stop Claude's safety classifiers
make, ends it incomplete with `content_filter`, as the Gemini adapter
ends a safety stop. Claude's `stop_details.explanation`, when it sends
one, becomes a `refusal` content part of the assistant message, after
any text already streamed; when it sends none there is no refusal part,
since the adapter writes no refusal text of its own. The part is not
sent back to Claude on a later request (see
[What the request mapping rejects and ignores](#what-the-request-mapping-rejects-and-ignores)).
The category
(`cyber`, `bio`, ...) is the member `anthropic.refusal_category` of
`incomplete_details`, present when Claude names one:

```json
"incomplete_details": {"reason": "content_filter", "anthropic.refusal_category": "cyber"}
```

Categories differ by provider, so the member is under this adapter's
slug rather than a shared one. `pause_turn` resumes the turn
with its own output replayed, up to the configured continuations. A
turn still paused when they run out ends the response incomplete with
`max_output_tokens`, as PLAN rule 11 asks of an adapter that continues
a cut response, and names the stop reason:

```json
"incomplete_details": {"reason": "max_output_tokens", "anthropic.stop_reason": "pause_turn"}
```

The member tells it from a `max_tokens` cut, where a larger
`max_output_tokens` helps; here more continuations would.
Web search citations become `url_citation` annotations spanning the
cited text block; document citations pass through as
`anthropic.<citation type>` annotations. Usage counts cached and
cache-creation tokens in `input_tokens`, reports cache reads in
`cached_tokens` and thinking in `reasoning_tokens`, and sums across
resumed turns; `model` on the response is the version Claude served.
`service_tier` is the tier that served the request, from
`usage.service_tier` on `message_start`: `standard` is `default` and
`priority` is `priority`, so a request for `auto` says whether
priority capacity ran it. `batch`, which has no Open Responses tier,
or no tier keeps the requested one; after a resumed `pause_turn` the
last turn's tier is the response's.

Cache writes are reported in `input_tokens_details` as the shared
members of docs/extensions.md section 5, and stay counted in
`input_tokens`. `openresponses-experimental.cache_write_tokens` is
`cache_creation_input_tokens`, present when it is above zero.
`openresponses-experimental.cache_write_tokens_by_ttl` maps
`cache_creation.ephemeral_5m_input_tokens` to `5m` and
`ephemeral_1h_input_tokens` to `1h`, leaving out an entry of zero. It is
present only when `message_start` carries `cache_creation` and its two
counts sum to `cache_creation_input_tokens`; `message_delta` has no
split, so the one from `message_start` stands for the turn while it
still sums. Across resumed turns both are summed, and the split is
dropped when a turn with writes had none.

```json
"input_tokens_details": {
  "cached_tokens": 4,
  "openresponses-experimental.cache_write_tokens": 2100,
  "openresponses-experimental.cache_write_tokens_by_ttl": {"5m": 100, "1h": 2000}
}
```

## Errors

An upstream failure keeps the API's error type as the code, and the
type decides the Open Responses type and status, whether the failure
came as an HTTP status or as an `error` event inside a 200 stream:

| Claude error type | Type | Status |
|---|---|---|
| `invalid_request_error`, `request_too_large` | `invalid_request` | 400, 413 |
| `billing_error` | `invalid_request`, code `insufficient_quota` | 402 |

An `invalid_request_error` saying the credit balance is too low or a
usage limit is reached is code `insufficient_quota` too, with its 400
(below).
| `authentication_error`, `permission_error` | `invalid_request` | 401, 403 |
| `not_found_error` | `not_found` | 404 |
| `rate_limit_error` | `too_many_requests` | 429 |
| `api_error`, `timeout_error` | `server_error` | 500, 504 |
| `overloaded_error` | `server_error` | 529 |

A refusal of the adapter's own key or permissions is `invalid_request`,
since a retry cannot fix it. A body without Claude's error envelope, as
Vertex AI (`RESOURCE_EXHAUSTED`), Bedrock and proxies send, or with an
error type not in the table, takes its type from the HTTP status by
the rule every adapter shares (`openresponses.ErrorTypeForStatus`, the
status table in PLAN.md "Errors"): 404 `not_found`, 408 `server_error`,
429 `too_many_requests`, any other 4xx `invalid_request`, and
`server_error` for the rest, keeping the status and with code
`api_error` when there is no type. The table above is the same rule
applied to each type's status. Inside a stream,
whose status is 200, an unknown type is `server_error` with no status
of its own, so it reads as 500. A 2xx status is never put on an error.

A context overflow is `invalid_request` with code
`context_length_exceeded` (docs/extensions.md, section 6). Claude has no
code of its own for it: the adapter recognises an
`invalid_request_error` whose message contains `prompt is too long`,
ignoring case, and keeps Claude's message. Output cut short by
`max_tokens` or `model_context_window_exceeded` is not an overflow; that
response ends incomplete, as above.

A request the account's credit cannot cover is `invalid_request` with
code `insufficient_quota` (docs/extensions.md, section 6). Claude
usually refuses it with a 400 `invalid_request_error`, so the adapter
recognises an `invalid_request_error` whose message contains "credit
balance is too low" or "API usage limits", ignoring case, as well as
`billing_error` and any 402 without a Claude error type, as from a
proxy. It keeps Claude's message and status, in a stream as over HTTP. A client
must not retry it unchanged; it is told apart from a refusal it may
retry by the code, not the status.

`Retry-After`, the rate-limit headers and the request id travel with
every error.

## Model information

With `WithModels(client.Models)`, the adapter implements
`openresponses.Describer`: `Describe` reads `GET /v1/models/{model}` and
returns the shared model information of docs/extensions.md section 7,
with `source: "anthropic"`. `context_window` is `max_input_tokens` and
`max_output_tokens` is `max_tokens`, each when above zero; `reasoning`
is `capabilities.thinking.supported`; when
`capabilities.effort.supported` is true, `efforts` is each of `low`,
`medium`, `high`, `xhigh` and `max` whose
`capabilities.effort.<level>.supported` is true, after `none` unless the
adapter refuses `none` for the model (`ThinkingAlwaysOn`, by the
reasoning effort table or `WithThinking`). Claude does not say a
default effort or input modalities, so those are left out, and nothing
is filled from a table of models. A model Claude does not know is
`not_found`. Without `WithModels`, which a Vertex AI client has no
endpoint for, `Describe` returns `not_found` for every model, and a
client sends its requests as asked.

## Versioning

The module is tagged `providers/anthropic/vX.Y.Z`, independently of the
root library, and [CHANGELOG.md](CHANGELOG.md) records its changes.
