# gemini

An [openresponses](https://github.com/ChristopherDavenport/openresponses)
adapter for Google's Gemini models, over the
[google.golang.org/genai](https://pkg.go.dev/google.golang.org/genai)
SDK. It is a separate module so the SDK stays out of the root
library's dependency graph:

```sh
go get github.com/ChristopherDavenport/openresponses/providers/gemini
```

Requests map onto one `GenerateContent` call and its stream maps back
onto Open Responses items. Compaction is not supported.
`providers/PLAN.md` at the root of the repository has the full mapping.

## Client construction

The adapter takes a constructed `*genai.Client` and knows nothing about
endpoints or credentials. The Gemini API and Vertex AI differ only in
how the client is built:

```go
client, err := genai.NewClient(ctx, &genai.ClientConfig{APIKey: key, HTTPOptions: genai.HTTPOptions{APIVersion: "v1beta"}}) // Gemini API
client, err := genai.NewClient(ctx, &genai.ClientConfig{Backend: genai.BackendVertexAI, Project: p, Location: l})           // Vertex AI

http.Handle("/v1/", openresponses.NewHandler(gemini.New(client)))
```

The Vertex form uses Application Default Credentials
(`gcloud auth application-default login`, `GOOGLE_APPLICATION_CREDENTIALS`,
or the metadata server). The SDK reads `GOOGLE_API_KEY` or
`GEMINI_API_KEY`, `GOOGLE_CLOUD_PROJECT`, `GOOGLE_CLOUD_LOCATION` and
`GOOGLE_GENAI_USE_VERTEXAI` for any field left empty, so
`genai.NewClient(ctx, &genai.ClientConfig{})` works from the environment
alone.

Name the API version for the Gemini API. The SDK's default there is `v1`
since genai v1.78 (it was `v1beta`), which has no `-latest` aliases, lacks
some preview models and serves none of the features that are in `v1beta`
alone. `GOOGLE_GENAI_API_VERSION=v1beta` in the environment does the same
for a client that names none. The adapter uses the client's version as it
is. Vertex AI's default, `v1beta1`, has not changed.

## Reasoning effort

`reasoning.effort` reaches Gemini as one of two mutually exclusive
fields, and sending the wrong one is a 400. Gemini 3 and later take
`thinkingLevel`; Gemini 2.5 and earlier reject it and take
`thinkingBudget`, in tokens. The adapter reads which from the model ID,
taking the part after its last `/` so `publishers/google/models/…`
names read the same:

| model ID | encoding |
|---|---|
| starts with `gemini-1.` or `gemini-2.` | `thinkingBudget` |
| anything else, including an ID that names no generation | `thinkingLevel` |

An ID the table does not recognise gets the newest encoding, levels.
Each effort maps as follows:

| effort | `thinkingLevel` | `thinkingBudget` |
|---|---|---|
| `none` | `thinkingBudget: 0` | 0 |
| `minimal` | `MINIMAL` | 512 |
| `low` | `LOW` | 4096 |
| `medium` | `MEDIUM` | 8192 |
| `high` | `HIGH` | 24576 |
| `xhigh` | `HIGH` | the model's maximum, below |

`thinkingLevel` has no value for `none`, and the generations that take
levels still accept a budget, so `none` is a zero budget in both
encodings. A model that cannot stop thinking refuses it upstream, and
the request fails with Gemini's message as `invalid_request`; the
adapter does not decide that on the model's behalf. Google documents
no mapping for budgets, so `minimal` to `high` are the widest values
legal across the 2.5 family. `xhigh`, which the specification calls the
maximum available, is the highest setting the model takes: the top
level, `HIGH`, or the model's own maximum budget, from Google's
"Supported thinking budgets by model" table
([thinking](https://docs.cloud.google.com/vertex-ai/generative-ai/docs/thinking)):

| model ID (after the last `/`) starts with | maximum budget |
|---|---|
| `gemini-2.5-pro` | 32768 |
| `gemini-2.5-flash`, `gemini-2.5-flash-lite` | 24576 |
| anything else on budgets | 24576, the lowest known maximum |

A budget-encoded model the table does not know, such as a tuned model
or a private endpoint under `WithThinking(ThinkingBudget)`, gets 24576
for `xhigh`: every model in the table takes it, though a model whose
maximum is higher gets less than its most.

`openresponses-experimental.effort` in `reasoning` (docs/extensions.md
section 3) is ignored, as a shared member this adapter does not
implement: `xhigh` is already Gemini's highest setting. The adapter
maps `reasoning.effort` as if the member were absent, so `max`, whose
writer sets `reasoning.effort` to `xhigh` beside it, gets that highest
setting.

A model ID that does not name its generation, such as a tuned model or
a private endpoint, is assumed to take levels. Override it when that is
wrong; the option fixes the encoding and changes nothing else:

```go
gemini.New(client, gemini.WithThinking(gemini.ThinkingBudget))
```

## Input order

`instructions` and the system and developer messages that precede
every other input item form the system instruction, in that order. A
system or developer message after any other item stays where it is: its
text, unchanged, becomes text parts of the user turn at that point,
joining a user turn already open or opening one after a model turn.
Moving it into the system instruction would change what it applies to.
Only text is accepted in a system or developer message.

## Late outputs

A function call's late output (`openresponses-experimental.late`,
docs/extensions.md section 9) is never sent as a second result for its
call. Before it encodes `input` the adapter calls `openresponses.Present`
with the issuer `gemini`: the late output is replaced by the client's offer,
by a presentation of this adapter handed back, or by the default frame,
a user message. What it sent in place comes back as
`openresponses-experimental.presentations` on the response (and on a
stream's response events), with `of` in positions of the request's
`input`. Hand it back on later requests so the same item is sent the
same way. The request members `offers` and `presentations` are not sent to the
provider.

## What the request mapping rejects and ignores

A request field Gemini has no equivalent for comes back as an
`invalid_request` error with `code: unsupported_parameter` and `param`
naming the field, rather than being dropped: `parallel_tool_calls:
false`, `max_tool_calls`, `safety_identifier`, `truncation: auto`,
`text.verbosity`, `file_id` on images and files, `compaction` and
`item_reference` items, tools from other providers' slugs, and items
and content parts that carry no `openresponses-experimental.issuer`
under a slug other than `gemini.` or `openresponses-experimental.`
(`anthropic.`, `claudecli.`, `acme.`), with `param` naming the
record's `type` (docs/extensions.md section 1.6): nobody claimed such
a record, so it is not left out silently.
`reasoning.summary` alongside `reasoning.effort: none` is
`invalid_request` with `code: invalid_value`, since the two
contradict each other.
`previous_response_id` reaching the adapter means the handler has no
`ResponseStore`, and is `previous_response_not_found`.

An image, file or video whose `image_url`, `file_url`, `file_data` or
`video_url` is a `sidecar:` reference (`sidecar:sha256:<hex>`,
docs/extensions.md section 1.7) is `invalid_request` with `code:
invalid_value` and `param` naming the field. The reference names a blob
in a session store, which the caller resolves to the media's bytes
before sending; the adapter never fetches it and never passes it to
Gemini as a file URI.

Left out of the request, the documented exception to dropping nothing
(docs/extensions.md section 1.6): an input item or content part whose
`openresponses-experimental.issuer` names another issuer (its
`<issuer>` part is not `gemini`), under any slug, wherever it sits, in
a message of any role or in a function output. It is that issuer's
record of its own output, such as Claude's `redacted_thinking` or
`server_tool_use` blocks or the claude CLI provider's transcript
items, which Gemini cannot read, and refusing it would fail every request after a conversation
moves to Gemini. A message left with no content is not sent, and a
function output is sent without the part. Only what is sent to Gemini
changes: the request the adapter was given keeps the item, so a stored
response or session record still carries it for the provider that
wrote it. Nothing in the response reports the omission. On Gemini 3 a
function call from such a transcript, which carries no Gemini
signature, gets the placeholder described under
[Responses](#responses). A `gemini.` item with no issuer is replayed
as this adapter's own.

`include: ["message.output_text.logprobs"]` asks Gemini for logprobs,
and `top_logprobs` sets how many alternatives each token carries; on
its own `top_logprobs` requests nothing, and is only echoed on the
response.

Accepted without effect: `strict` on function tools and on
`text.format`, `include: ["reasoning.encrypted_content"]` (thought
signatures are always emitted), `stream_options` and `store` (the
handler's concerns), and `prompt_cache_key`, which is a caching hint:
Gemini caches implicitly, so the key has nothing to name. `metadata` becomes
Vertex AI labels, which the Gemini API rejects.

Unknown top-level request members are read by kind (PLAN.md rule 8).
A member under any other slug (`anthropic.`, `chatcompletions.`,
`claudecli.`, `agentsession.`: any name with a dot that is neither
`gemini.` nor `openresponses-experimental.`) is a setting meant for a
provider this adapter cannot honour (docs/extensions.md section 1.5), and is `invalid_request` with `code:
unsupported_parameter` and `param` naming the member. A member under
`gemini.` is a provider parameter; none is defined yet, so each is
refused the same way. A shared `openresponses-experimental.` member the
adapter does not implement is ignored, since each defines a fallback the
specification's own fields carry. Any other member is dropped, unless
the adapter is built with `WithExtra`:

```go
gemini.New(client, gemini.WithExtra())
```

which forwards those other members into the `GenerateContent` body, for
Gemini request fields the mapping does not cover, such as
`cachedContent`. A key the mapping sets is never overridden, in either
spelling: Gemini reads a field's snake_case proto name as well as its
camelCase JSON name, so `system_instruction` is not forwarded beside
the mapped `systemInstruction`, and of two members that spell one field
only the first in sorted order is forwarded. Every
member a client sends then reaches Gemini, so a server that does not
trust its clients should filter `Extra` first.

Extension types use the `gemini.` slug. A tool `{"type":
"gemini.google_search"}` is Google Search; its remaining keys are the
tool's configuration in the SDK's wire form (`excludeDomains`, and so
on), and `gemini.url_context` and `gemini.code_execution` work the
same way.

## Responses

Gemini's parts become items in order: text opens or extends an
assistant message, thoughts open or extend a reasoning item, a function
call arrives whole and is emitted as one `function_call` (the client
sees a single `function_call_arguments.delta` with the complete JSON),
and executable code, code execution results, inline data and file data
become `gemini.executable_code`, `gemini.code_execution_result`,
`gemini.inline_data` and `gemini.file_data` items whose `part` key is
the part in the SDK's wire form. Send those items back in `input` and
the part is replayed.

Thought signatures round-trip through `reasoning` items. Gemini puts
the signature on the first part after the thoughts, usually the
function call; the adapter emits a reasoning item carrying it in
`encrypted_content` just before that part, and when the conversation
comes back it puts the signature on that part again. Keep reasoning
items in the input you replay, or Gemini 3 rejects the next function
call turn.

Every record the adapter emits as its own names its issuer,
`"openresponses-experimental.issuer": "gemini"` (docs/extensions.md
sections 1.6 and 4): each reasoning item and each `gemini.*` item
(`gemini.executable_code`, `gemini.code_execution_result`), so a
transcript that moves between providers does not send one provider's
records to another. Standard messages, text, `url_citation`
annotations and function calls carry none. On input a reasoning item
is treated by its issuer's `<issuer>` part:

| issuer | what is sent |
|---|---|
| `gemini`, or `gemini/<variant>` | the summary as a thought part and `encrypted_content`, base64-decoded, as the signature; content that is not base64 is `invalid_request` on `encrypted_content` |
| absent | nothing: the item is left out whole |
| any other issuer | nothing: the item is left out whole |

An item with no issuer is of unknown origin. Its content cannot say
otherwise: Claude's thinking signatures are base64 as Gemini's are, so
an unstamped Claude item would pass for Gemini's own and Gemini 3 would
refuse its bytes. Leaving such items out is safe for Gemini sessions
recorded before the issuer member existed too: on Gemini 3 the step
they led gets the placeholder below, and earlier generations need no
signature. A left-out item's summary goes too, since it is reasoning
Gemini did not have.

Gemini 3 refuses a model step that calls a function without a thought
signature, and a transcript another provider wrote, or one whose
reasoning items were left out above, has only such steps. Google
documents a placeholder for this case: "You can set
`thought_signature` to `skip_thought_signature_validator`, but, this
should be a last resort as it will negatively impact model
performance"
([thought signatures](https://docs.cloud.google.com/vertex-ai/generative-ai/docs/thought-signatures)).
On a model the model ID table above puts in the levels generation,
whatever `WithThinking` sets, the first function call of each model
step gets that placeholder when it has no signature of its own: that is
the call Gemini 3 checks, and the only one Gemini signs in a parallel
step. A signature elsewhere in the step, such as on text a Gemini turn
ended with, does not cover it. A first call Gemini signed is left as it
is, and the generations the table puts on budgets do not validate
signatures, so nothing is added there. The string is the field's JSON
form, which is base64: the adapter sends the bytes it
decodes to, in the URL alphabet its underscores belong to.

`STOP` completes the response. `MAX_TOKENS` ends it incomplete with
`max_output_tokens`; the safety, recitation, blocklist, prohibited
content, SPII, language and image reasons, and a blocked prompt, end
it incomplete with `content_filter`. `MALFORMED_FUNCTION_CALL`,
`UNEXPECTED_TOOL_CALL`, `TOO_MANY_TOOL_CALLS` and `OTHER` fail it with
a `model_error` whose code is the reason in lower case. Grounding
supports become `url_citation` annotations with character offsets
into the message text, and logprobs, when the request includes them,
land on the `output_text` part. `model` on the response is the version Gemini served, and
`service_tier` the tier that served it, from the usage metadata's
`trafficType`, which only Vertex AI reports: `ON_DEMAND` is `default`,
`ON_DEMAND_PRIORITY` `priority` and `ON_DEMAND_FLEX` `flex`.
`ON_DEMAND_OFFPEAK` and `PROVISIONED_THROUGHPUT`, which have no Open
Responses tier, or no traffic type keep the requested tier.

A response Gemini cuts with `CONTINUATION` is continued by the
adapter: it sends the same request again with the continuation token,
and the next request's output goes on in the same response, extending
the item the cut left open, under one `response.created` and one
terminal event, with output indices running on. The token is the
finishing chunk's, or, when it carries none, the latest checkpoint
token an earlier chunk of that request carried, as the SDK's own loop
picks it. `WithContinuations` sets how many times (default 8,
`DefaultContinuations`); zero or less never continues, as in the
Anthropic adapter. A cut that is not continued ends the response
incomplete with what it has, the open item marked incomplete: the
limit was reached, Gemini sent no token, or the token is the one the
request was sent with, so the request made no progress.
`max_output_tokens` bounds the whole response: Gemini counts it across
the continued requests, so each request sends it unchanged, as the
SDK's own loop does. When the `output_tokens` the requests reported,
thinking included, have spent it, the response ends incomplete with
`max_output_tokens` and no further request, a plain cut without the
member below. A grounding segment's byte offsets, used when it
carries no text to search for, count from the start of the part it
names. The adapter numbers each request's parts as Gemini does and
moves the offsets on to where that part's text began in the message,
past earlier parts' and earlier requests' text. A part that put no
text into the open message is not moved.

```json
"incomplete_details": {"reason": "max_output_tokens", "gemini.finish_reason": "CONTINUATION"}
```

`max_output_tokens` is the reason because the output was cut at a
bound on its length, and a client reads it as a cut answer it may
continue; the member tells it from a `MAX_TOKENS` cut, which a larger
`max_output_tokens` would help and this would not. The SDK's own
automatic continuation, which has no bound on the requests it makes,
is turned off, and with it the SDK's resuming of a dropped stream from
a checkpoint. Each request is billed, and usage is summed over them.

Usage: `input_tokens` is `promptTokenCount` plus
`toolUsePromptTokenCount`, and `cached_tokens` is
`cachedContentTokenCount`, the part of the input read from a cache.
`output_tokens` is `candidatesTokenCount` plus `thoughtsTokenCount`, and
`reasoning_tokens` is `thoughtsTokenCount`. Gemini reports no cache
writes, so the adapter never sets
`openresponses-experimental.cache_write_tokens` (docs/extensions.md
section 5): implicit caching charges nothing to write, and an explicit
cache is a resource created and billed outside any request.

Upstream errors keep their HTTP status; the gRPC status in lower case
is the code, and a `RetryInfo` detail on a 429 becomes `Retry-After`.
The type follows the status: 404 is `not_found`, 408 is
`server_error` (a timeout upstream, which a retry may fix), 429 is
`too_many_requests`, the other 4xx statuses are `invalid_request`, and
anything else is `server_error`. A 401 `UNAUTHENTICATED` or 403
`PERMISSION_DENIED` refuses the adapter's own credentials. No retry
can fix that, so it is `invalid_request` with the 401 or 403 and the
code `unauthenticated` or `permission_denied`, never `server_error`.

An error envelope that arrives inside the stream, after the 200 has
gone out, is the same failure and maps exactly as the same envelope on
a non-2xx response: its `code` is the status. One with no `code`, or a
2xx `code`, takes the HTTP status its gRPC `status` stands for in
Google's mapping (`INVALID_ARGUMENT` 400, `UNAUTHENTICATED` 401,
`PERMISSION_DENIED` 403, `NOT_FOUND` 404, `RESOURCE_EXHAUSTED` 429,
`UNAVAILABLE` 503, `DEADLINE_EXCEEDED` 504, and so on) and maps as that
status would. One with neither takes its status from its type, so an
error never carries a 2xx. The SDK (v1.72.0) reads an envelope that arrives as a line of
its own; one sent as an SSE `data:` event is dropped by the SDK's
response converter before the adapter sees it. A stream that ends
without a finish reason, that case included, fails with a 500
`server_error` whose code is `truncated_stream`.
A request whose input exceeds the model's context window is
`invalid_request` with the code `context_length_exceeded`
(docs/extensions.md section 6) and the 400. Gemini has no code of its
own for it: the adapter recognises an `INVALID_ARGUMENT` (or any 400)
by its message, case ignored. The Gemini API says "The input token
count (N) exceeds the maximum number of tokens allowed (M)" and Vertex
AI says "the input token count is N but model only supports up to M";
either is an overflow when N is greater than M. A message in neither
form that contains both "input token count" and "exceeds" is taken as
one too. Output cut short by
`max_output_tokens` is not an overflow; it ends the response incomplete,
as above.

A request the account's credit cannot cover is `invalid_request` with
the code `insufficient_quota` (docs/extensions.md section 6). Gemini has
no error of its own for it that the adapter can tell from a rate limit:
`RESOURCE_EXHAUSTED` is the 429 of a per-minute limit and of a used-up
quota alike, and it stays `too_many_requests`. A 402, as a gateway in
front of Gemini sends, is `insufficient_quota` with its status and
message kept, whether it came as the HTTP status or as the `code` of an
envelope inside the stream.

## Model information

The adapter implements `openresponses.Describer`. `Describe` calls
Gemini's `models.get` and returns the
`openresponses-experimental.model_info` value (docs/extensions.md
section 7), filled only from what that endpoint publishes:

| Member | From `models.get` on the Gemini API |
|---|---|
| `source` | `gemini` |
| `context_window` | `inputTokenLimit` |
| `max_output_tokens` | `outputTokenLimit` |
| `reasoning` | `thinking`, which the API leaves out when false |
| `efforts` | `["none"]` when not thinking; otherwise not said |
| `default_effort`, `input_modalities` | not said |

On Vertex AI the model resource carries none of these and the SDK maps
none of them, so `Describe` returns `source` alone: an absent `thinking`
there must not read as false. A model Gemini does not know is a
`not_found` error.

## Versioning

The module is tagged `providers/gemini/vX.Y.Z`, independently of the
root library, and [CHANGELOG.md](CHANGELOG.md) records its changes.
