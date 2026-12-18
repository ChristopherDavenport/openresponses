# Shared extensions

Status: draft 0.1

This document defines the extensions this library uses where the Open
Responses specification (version 2026-04-24) has no member for something
more than one provider needs. Each one is written so that it could
become a section of the specification without changing: where the
member goes, its JSON shape, the rules for writing and reading it, who
writes it and who reads it, and what is missing from the specification
that it supplies. Proposing any of them upstream is a later decision;
this document is where each one is checked first.

The key words MUST, MUST NOT, SHOULD, SHOULD NOT and MAY are to be read
as in RFC 2119.

| Extension | Placement | Issues | Verdict |
| --- | --- | --- | --- |
| [Unknown members are kept](#13-unknown-members-are-kept) | every object | #53, #56 | general rule |
| [A provider's own records](#16-a-providers-own-records) | items, content parts, annotations | agentturn#285 | general rule |
| [`sidecar:` media references](#17-media-held-in-a-session-store) | image, file and video URLs | agentturn#284 | general rule |
| [A trailing assistant turn](#18-adapters-and-a-trailing-assistant-turn) | the end of `input` | #77 | general rule |
| [`openresponses-experimental.effort`](#3-reasoning-effort-above-xhigh) | request `reasoning` | #51 | in the set |
| [`openresponses-experimental.issuer`](#4-who-issued-a-reasoning-item) | reasoning item | #56 | in the set |
| [`openresponses-experimental.cache_write_tokens`, `openresponses-experimental.cache_write_tokens_by_ttl`](#5-cache-writes) | `usage.input_tokens_details` | #53 | in the set |
| [`context_length_exceeded`](#6-error-codes) | error `code` value | #61 | in the set, as a code |
| [`insufficient_quota`](#6-error-codes) | error `code` value | #73 | in the set, as a code |
| [`openresponses-experimental.model_info`](#7-model-information) | `GET /models/{model}` model object | #51 | in the set |
| [`openresponses-experimental.interim`, `openresponses-experimental.late`, `openresponses-experimental.is_error`](#9-a-late-output-and-how-it-was-presented) | `function_call_output` item | agentsession#320 | in the set |
| [`openresponses-experimental.offers`, `openresponses-experimental.presentations`](#9-a-late-output-and-how-it-was-presented) | request, response | agentsession#320 | in the set |
| [Retryability](#8-not-in-the-set) | none | #58 | not needed |
| [Refusal category](#8-not-in-the-set) | `incomplete_details` | #59 | provider slug instead |
| [Claude content parts](#8-not-in-the-set) | content part | #63 | provider slug instead |

## 1. General rules

### 1.1 What the specification allows

The specification lets an implementor add fields to existing schemas,
provided that "extensions MUST NOT alter required core behavior", that
optional fields are preferred "so that portable clients can ignore them
safely", and that each field's types, allowed values and failure modes
are documented. New item types and streaming event types MUST carry the
implementor's slug, and clients SHOULD be prepared to meet unknown item
types and MUST be able to ignore unknown event types. The specification
also asks implementors to "avoid assuming other APIs will honor" an
extension and to propose patterns in common use through its TSC
process. This document follows all of that. Every member below is
optional, every member has a meaning that a reader who ignores it does
not get wrong, and every member is a candidate for that process.

### 1.2 Slugs

A slug names whoever defines the extension. Each one in this document is
named with the slug `openresponses-experimental.`, and the sibling
libraries name theirs the same way after their repository
(`agentsession.`, `agentturn.`). The specification does not define what
characters a slug may contain, and it does not mention hyphens, so
`openresponses-experimental` is a valid slug. Its examples join slug and
name with a colon (`acme:trace_event`). This library has joined them
with a dot since its first extension (`anthropic.`, `gemini.`), and this
set does the same.

"Experimental" marks each member of the set as a candidate for the
specification, not as unstable. A member the specification adopts
becomes its unprefixed specification form. From the release that writes
the specification form, writers in this library write only that form,
and readers accept both forms for two minor releases, so that sessions
and stored responses written before still read. When the specification
adopts a member with a different shape or meaning, the section here
states the mapping between the two forms for that period.

A **shared** extension is one whose meaning does not depend on the
provider: any adapter may write it and any reader may act on it. Only
shared extensions belong in this document. A shape that only one
provider has, such as a Claude content block or a Gemini server tool,
stays under that adapter's slug (`anthropic.`, `gemini.`) and is
defined in that adapter's README.

Field names are slug-prefixed even though the specification requires
the prefix only on types. A prefixed member cannot collide with a member
the specification adds later, and it names its definer wherever the JSON
is copied.

### 1.3 Unknown members are kept

An implementation that decodes and re-encodes a specification object
MUST keep every member it does not know, with its value unchanged. This
applies to every object at every depth, not only the top-level request
and response. Without this rule, a member below the top level is lost
the first time a proxy, a store or a session recorder reads and writes
the object. This library's root package keeps unknown members in an
`Extra` field on the request and response, every item, content part,
annotation and function tool, the `usage` object and both its details
objects, `reasoning`, `text` and its `format`, the object forms of
`tool_choice`, `stream_options`, `incomplete_details`, log
probabilities, every streaming event and the error object. An object it
adds later without one is a defect against this rule.

### 1.4 Readers

A reader that does not implement a shared member MUST ignore it, and
MUST still keep it as 1.3 requires. Every shared member is defined so
that ignoring it gives the behaviour the specification already defines.
A reader that implements a member MUST follow its rules.

### 1.5 Adapters and request members

An adapter that maps Open Responses onto a provider's API reads three
kinds of extension member on a request:

1. **Shared members it implements:** it acts on them as this document
   says.
2. **Shared members it does not implement:** it ignores them. This is
   not dropping a field silently in the sense of
   [PLAN rule 3](../providers/PLAN.md), because each shared member
   defines a fallback that the specification's own fields carry.
3. **Members under any other slug:** members under the adapter's own
   slug are provider parameters, defined in its README. A member under
   any other slug that is not a shared one is refused with
   `invalid_request`, with `param` set to the member's name, without a
   list of which slugs name providers. That is the case rule 3 is for: a
   setting meant for one provider that this one cannot honour. A tool
   under such a slug is a setting too, and is refused with
   `invalid_request` naming its `type`.

Any other unknown top-level member is treated as PLAN rule 8 says. An
input item, content part or annotation is not a request member; 1.6
says what an adapter does with one.

### 1.6 A provider's own records

**Gap.** Some records in a transcript are a provider's own: what only it
can read, such as signed or encrypted reasoning, redacted thinking and
the items and content parts it defines under its slug
(`anthropic.redacted_thinking`, `gemini.executable_code`). They reach
another provider's adapter whenever a transcript moves between
providers. The specification says that clients should be prepared to
meet unknown item types, and says nothing of what a server that maps
onto a provider does with one, or of how it tells another provider's
record from its own. Refusing such a record fails every request after
the move, sending it hands a provider a shape or a signature it cannot
read, and guessing its origin from its type needs every adapter to know
every other provider.

**Rule.** The record says whose it is.

- **Writers.** A provider MUST stamp every item, content part and
  annotation that is its own record with
  `openresponses-experimental.issuer`, `<issuer>` or
  `<issuer>/<variant>` as section 4 defines it, `<issuer>` being the
  slug its extensions are defined under. That covers its reasoning
  (section 4) and every record under its slug. It MUST NOT stamp a
  record of the specification's own types that another provider reads
  as it is, such as a message's text or a function call.
- **Its own issuer.** An adapter sends a record to its provider only
  when the record's issuer is its own, comparing the `<issuer>` parts;
  the `<variant>` is the issuer's to read.
- **Another issuer.** A record stamped with any other issuer MUST NOT
  be sent to the provider, and MUST NOT make the adapter refuse the
  request. The adapter leaves it out, or, for a record that carries
  content, MAY send a text rendering in its place (below). Its README
  says which.
- **No issuer, under a slug.** An item, content part or annotation
  under a slug that is not the adapter's own and not a shared slug
  (1.2), that carries no issuer, was claimed by nobody: the adapter
  cannot tell whether it carries meaning the provider must see, and
  refuses it as [PLAN rule 3](../providers/PLAN.md) says, with `param`
  naming its `type`, whatever its slug. One under the adapter's own slug
  is its provider's and is sent, or refused when malformed.
- **No issuer, reasoning.** A reasoning item with no issuer replays no
  signed state: its `encrypted_content` is not sent. Its summary MAY go
  as text (section 4, rule 3).

No adapter keeps a list of other providers or their slugs; the issuer on
the record is the whole test. Refusal stays the rule for a request
member or tool under another slug (1.5).

A record that carries content rather than a signature, such as a code
execution result or a web search result, is part of what the model was
told, and leaving it out changes what the next model is asked. For such
a record an adapter MAY send a text rendering of its content in its
place, as its provider's own text, instead of leaving it out. Its README
says which records it renders and how, and which it leaves out. A record
that carries only a signature or redacted reasoning has nothing to
render and is left out.

The details:

- The rule holds wherever the record sits: an item, a part in a message
  of any role or in a function call output, an annotation on
  `output_text` (Claude's citation locations), where the annotation is
  left out and the part kept.
- A message whose every part is left out is not sent. A function call
  output is still sent without the part, since its call needs an
  answer.
- The adapter leaves the record out of what it sends to its provider,
  and not out of the request it was given. The caller's input, a stored
  response and a session record keep it as 1.3 requires, so a later
  request to the provider that wrote it sends it again.
- Nothing in a response says what was left out or rendered; the
  specification has no member for it. The README is where a caller
  learns which records an adapter leaves out and which it renders.

**Pass-through adapters.** An adapter that speaks Open Responses to an
upstream has no issuer of its own: its provider is whatever stands
behind the upstream, which the request does not say. Whoever configures
it names the upstream's issuer and the issuers whose records the
upstream also takes. An upstream that is an Open Responses server over
one provider's adapter takes that provider's issuer. A server that
routes each model to its own adapter takes the issuer of each, since the
adapter it routes to applies this rule again. An upstream that is a
provider's own API takes its own issuer and no other.

A pass-through that has not been configured cannot know its provider,
and forwards every record as given. Leaving records out on a guess would
break the setup this library ships for proxies: an Open Responses server
over the Claude adapter, reached through a pass-through, needs Claude's
signed reasoning and its `anthropic.` blocks back (section 4).

A configured pass-through:

- MUST leave out an item, content part or annotation stamped with an
  issuer it was not given, as above, and a reasoning item with no issuer
  that carries `encrypted_content`, whose signed state nobody claimed.
  It compares `<issuer>` parts.
- MUST refuse a request member or tool under a slug that is not one of
  its issuers and not a shared slug, as 1.5 says, with `param` naming
  the member or the tool's `type`, before anything reaches the
  upstream. Unconfigured, it forwards them.
- Forwards unchanged an unstamped record under a slug, and unstamped
  reasoning without `encrypted_content`: the adapter behind the upstream
  decides on them, as above.
- When told the upstream's issuer, stamps with it what the upstream
  returns unstamped and is the upstream's own: reasoning items, and
  items, content parts and annotations under the issuer's slug (section
  4, Writers). A record the upstream stamped keeps its issuer.

In this library each adapter stamps its own records with its issuer:
`anthropic`, `gemini` and `chatcompletions`; the claude CLI provider
(kept in its own repository) stamps its transcript items
(`claudecli.session` and the like) with `claudecli`. The pass-through is
`ClientAdapter`: `WithIssuer` names who stands behind its upstream and
`WithAcceptedIssuers` the issuers it also takes. `ItemIssuer`,
`ContentIssuer` and `AnnotationIssuer` read the member, `StampItem`,
`StampContent` and `StampAnnotation` write it, and `ForeignRecord` and
`ForeignMember` state this rule and 1.5's for an adapter.

### 1.7 Media held in a session store

**Gap.** A session store may keep an item's media apart from the item
and write a reference in its place: a URL of the form
`sidecar:sha256:<hex>`, naming the blob by its hash (agentsession RFC
0001, "File"). The reference means something only to that store. No
provider can fetch it, and one handed it as an image or file URL tries
and fails, in its own words.

**Writers.** A `sidecar:` URL is a store reference that the writer
resolves before sending. Whoever builds a request from a record MUST
replace each `sidecar:` URL with the media's bytes, as a data URL or as
`file_data`, before sending the request, and MUST NOT send a `sidecar:`
URL to a server or an adapter.

**Adapters.** An adapter that receives a `sidecar:` URL in an image,
file or video field (`image_url`, `file_url`, `file_data`,
`video_url`), in a message or in a function call output, MUST refuse
the request with `invalid_request`, code `invalid_value` and `param`
naming the field. It MUST NOT fetch or resolve the reference, and MUST
NOT pass it to its provider as a URL to fetch. The scheme is matched
as a URL parser reads it: without regard to case, and after leading and
trailing spaces and control characters are removed. A padded reference
is refused as a reference, not as a value that is not a URL. An adapter that refuses the
part's type outright, as one whose provider takes no video does, has
already refused it.

Refusal here, where 1.6 leaves an item out, is deliberate. Media is
part of what the user or a tool said; leaving it out would change what
the model is asked without anyone seeing it, while the refusal names
the writer's mistake where it can be fixed.

### 1.8 Adapters and a trailing assistant turn

**Gap.** In Open Responses an input that ends on an assistant-side
item (an assistant message, a function call, reasoning, or a
provider's item of its own output) is context: the model responds
after it. Some providers read a request that ends on an assistant turn
as a prefix for the model to continue instead (prefill), and some of
their models refuse such a request outright: Anthropic documents that
Claude models from 4.6 on do not support prefill and answer it with a
400. The specification says nothing of how the end of the
input maps onto a provider that makes that distinction.

**Rule.** An adapter MUST NOT send an input that its provider reads
with a different meaning than Open Responses gives it. In particular,
a request MUST NOT end on an assistant turn the provider would
continue as a prefix. The adapter MUST refuse such an input before
sending, with `invalid_request`, code `invalid_value` and `param`
naming the item the request would end on.

The details:

- Two inputs end that way: the last item is on the assistant side, or
  the items after the last assistant-side item send the provider
  nothing (every part left out as 1.6 says), so the assistant turn
  before them comes last. `param` names the assistant-side item in
  both.
- The adapter MUST NOT drop or invent items to make the request pass:
  that changes what the model is asked without anyone seeing it.
- A prefix a caller wants the model to continue is a provider
  parameter, an item or member under that provider's slug, defined in
  its adapter's README; none is defined yet.
- A turn its provider paused is not prefill. An adapter's own
  continuation, which sends the paused output back for the provider to
  continue, is not an input it was given and is not covered. An input
  that ends in such output, a caller resuming the turn itself, is read
  alike by the provider and by Open Responses, as a turn to carry on,
  and is sent; the adapter's README says which items end a paused
  turn.

### 1.9 Writing an extension down

Every section in 3–7 says the same things in the same order: the gap in
the specification, where the member goes, its shape, who writes it, who
reads it, and the rules. A section that cannot say all of that does not
belong in this document.

## 2. Producers and consumers in this repository

| Extension | Written by | Read by |
| --- | --- | --- |
| `openresponses-experimental.effort` | clients (agentturn, dax) | `providers/anthropic` |
| `openresponses-experimental.issuer` | every adapter on its own records (`providers/anthropic`, `providers/gemini`, `chatcompletions`), `ClientAdapter` with `WithIssuer`, the claude CLI provider (`claudecli`) | every adapter and `ClientAdapter` on input (section 1.6); agentturn (#286, #242) |
| `openresponses-experimental.cache_write_tokens`, `openresponses-experimental.cache_write_tokens_by_ttl` | `providers/anthropic` | agenteval (#68), any price table |
| `context_length_exceeded` | all three adapters | agentturn's compaction |
| `insufficient_quota` | all three adapters; `Client` reads a 402 as it | agentturn's retry decision (agentturn#308) |
| `openresponses-experimental.model_info` | the handler (from an adapter), the Responses client's vendor mappings | dax, agentturn's compaction budget, agentkit's effort floor, effort fitting |

## 3. Reasoning effort above `xhigh`

**Gap.** `ReasoningEffortEnum` runs `none`, `low`, `medium`, `high`,
`xhigh`, and it describes `xhigh` as "the maximum reasoning effort
available". Some providers have a higher setting that they offer
alongside their own `xhigh`. Claude has both `xhigh` and `max`, so
mapping the specification's `xhigh` to Claude's `max` would make
Claude's `xhigh` unreachable. A client has no way to ask for the higher
setting.

**Placement.** A member of the request's `reasoning` object.

```json
"reasoning": {
  "effort": "xhigh",
  "openresponses-experimental.effort": "max"
}
```

**Values.** One value is defined:

- `max`: the most reasoning the model offers. That is above `xhigh`
  where the provider distinguishes the two, and the same as `xhigh`
  where it does not.

Values not listed here MUST NOT be sent. A reader that receives one it
does not know MUST treat the member as absent.

**Writers.** A client that sets the member MUST also set
`reasoning.effort` to the specification value nearest to it, which for
`max` is `xhigh`. A server or adapter that ignores the member then does
the closest thing the specification can express.

**Readers.** An adapter whose provider has the setting sends it in place
of `reasoning.effort`; the Claude adapter sends `output_config.effort:
max`. An adapter whose provider does not have it ignores the member and
maps `reasoning.effort`. A response MUST NOT echo the member unless the
provider honoured it.

**Replaces** the root constant `ReasoningEffortMax` proposed in #51,
which added a value the specification's enum does not have, and the
interim `anthropic.effort` request member. A provider-independent
meaning belongs under the shared slug.

## 4. Who issued a reasoning item

**Gap.** A reasoning item's `encrypted_content` can be verified only by
the provider that issued it: Claude's thinking `signature` and Gemini's
`thoughtSignature` both travel in that field (PLAN rule 5). The
specification has no member that says who issued it. A transcript that
moves between providers therefore sends one provider's signature to
another, which refuses the request. #56 reproduced this live: an
unsigned reasoning item sent to Claude comes back as a 400.

**Placement.** A member of a `reasoning` output item, and of every other
item, content part and annotation that is a provider's own record
(section 1.6).

```json
{
  "type": "reasoning",
  "id": "rs_…",
  "summary": [ … ],
  "encrypted_content": "…",
  "openresponses-experimental.issuer": "anthropic"
}
```

**Shape.** A string, `<issuer>` or `<issuer>/<variant>`:

- `<issuer>` is the slug under which the issuing provider's extensions
  are defined (`anthropic`, `gemini`).
- `<variant>` is defined by that issuer, for when its own formats
  differ. Other readers compare the `<issuer>` part; the issuer reads
  its variants.

OpenRouter's reasoning `format` (`anthropic-claude-v1`) shows that this
need exists outside this library.

**Writers.** An adapter MUST set the member to its own issuer on every
reasoning item it emits, with or without `encrypted_content`, as on
every record of its own (section 1.6). A client that knows which
provider stands behind a Responses API upstream SHOULD set it on the
reasoning that upstream returns with no member: in this library
`ClientAdapter` does so with `WithIssuer`, keeping a member the upstream
already set. Proxies, stores and session recorders keep it as 1.3
requires.

**Readers.** An adapter that receives a reasoning item:

1. **Its own issuer** (same `<issuer>` part): it MUST send
   `encrypted_content` back to its provider, as PLAN rule 5 says.
2. **Another issuer:** it MUST NOT send `encrypted_content` to its
   provider. It leaves the item out, or sends the item's summary as
   text, and its README states which. This is section 1.6's rule for a
   record another issuer stamped.
3. **No member:** nobody claimed the item. It MUST NOT send its
   `encrypted_content`, which it cannot tell from another provider's:
   Claude's `signature` and the base64 of Gemini's `thoughtSignature`
   are both base64 text. It MAY send the summary as text, or leave the
   item out, and its README states which.

Records written before this rule carry no member and are read by rule
3: no stored signature is replayed from them. A transcript recorded
through an unstamped pass-through is read the same way. A pass-through
adapter applies rule 2 by the issuers it is configured with, as section
1.6 says.

**Replaces** the per-adapter stamps proposed in the review of #56
(`anthropic.signature: true`, `gemini.signature: true`), which said the
same thing in two provider namespaces.

## 5. Cache writes

**Gap.** `input_tokens_details` has `cached_tokens`, the input read from
a provider's prompt cache. It has nothing for input written to the cache.
Claude prices a cache write at 1.25 times the input rate for a 5-minute
entry and 2 times for a 1-hour entry, so a cost computed from the
specification's usage prices every write as plain input. OpenRouter
reports the same quantity as an unprefixed `cache_write_tokens`.

**Placement.** Members of `usage.input_tokens_details`.

```json
"usage": {
  "input_tokens": 12000,
  "input_tokens_details": {
    "cached_tokens": 9600,
    "openresponses-experimental.cache_write_tokens": 2100,
    "openresponses-experimental.cache_write_tokens_by_ttl": { "5m": 100, "1h": 2000 }
  },
  "output_tokens": 300,
  "output_tokens_details": { "reasoning_tokens": 0 },
  "total_tokens": 12300
}
```

**Shape.**

- `openresponses-experimental.cache_write_tokens`: a non-negative integer, the input
  tokens written to the prompt cache by this response. They are counted
  in `input_tokens` and are disjoint from `cached_tokens`. A token read
  from the cache is not also written.
- `openresponses-experimental.cache_write_tokens_by_ttl`: an object that splits that
  count by how long the provider keeps the entry.
  - Each key is a duration: a decimal integer followed by `s`, `m` or
    `h`.
  - Each value is a non-negative integer.
  - The values sum to `openresponses-experimental.cache_write_tokens`.
  - It is present only when the provider reports the split.
  - A split with a key or value of another form is invalid as a whole,
    and a reader treats it as absent rather than reading part of it.

**Writers.** An adapter whose provider reports cache writes MUST set
`openresponses-experimental.cache_write_tokens`, and sets the split when the provider
reports it. Across the turns of one response (for example a resumed
pause), the counts are summed. The Claude adapter maps `cache_creation`:
`ephemeral_5m_input_tokens` becomes the `5m` entry and
`ephemeral_1h_input_tokens` the `1h` entry.

**Readers.** A price table that has a cache-write rate SHOULD price
these tokens at it, and the remaining
`input_tokens − cached_tokens − cache_write_tokens` at the input rate.
A reader MAY treat OpenRouter's unprefixed `cache_write_tokens` as the
same quantity when the shared member is absent. This library's reader
does, so usage that reaches it through OpenRouter is priced the same
way. Neither adapter writes the unprefixed name.

**Replaces** the unprefixed `cache_write_tokens` proposed in #53 (a
field the specification does not have) and a raw
`anthropic.cache_creation` object. The quantity does not depend on the
provider; only the TTL values do.

## 6. Error codes

**Gap.** The error object's `code` is a free string. The specification
names only a few codes (`previous_response_not_found`,
`websocket_connection_limit_reached`), so each provider's way of saying
the same thing reaches the client under a different code. The case that
matters most is a request whose input is larger than the model's context
window. A harness that compacts on overflow has to recognise it, and
today it must match three providers' messages. The next is a request
the account cannot pay for: Claude says `invalid_request_error` with a
400 ("Your credit balance is too low", or a usage limit reached) or
`billing_error` with a 402, OpenRouter a bare 402, and OpenAI
`insufficient_quota` with a 429, the status of a rate limit. A client
that decides by status retries it.

**Placement.** Values of an error's `code`. No new member is defined. A
value already used by an established upstream for the same condition is
adopted unprefixed, so a client that already handles that upstream needs
no change. A condition no upstream names would take an
`openresponses-experimental.`-prefixed value.

| Code | Type | Meaning |
| --- | --- | --- |
| `context_length_exceeded` | `invalid_request` | The request's input, with its instructions and tools, exceeds the model's context window. Retrying the same request cannot succeed. The client must shorten it. OpenAI already sends this code. |
| `insufficient_quota` | `invalid_request` | The account's or key's credit or spend limit cannot cover the request. Retrying the same request cannot succeed. OpenAI already sends this code. |

**Writers.** An adapter MUST report an overflow with code
`context_length_exceeded` and type `invalid_request`, whatever the
provider's own code. Each adapter's README states how it
recognises one: Claude sends `invalid_request_error` with "prompt is too
long", and Gemini sends `INVALID_ARGUMENT` with "input token count …
exceeds". A response cut short by the output token limit is not an
overflow. It ends `incomplete` with `max_output_tokens`, Claude's
`model_context_window_exceeded` stop included.

An adapter MUST report a request refused because the account's or
key's credit or spend limit cannot cover it with code
`insufficient_quota` and type `invalid_request`, whatever the
provider's own code, keeping the provider's message. It SHOULD keep
the HTTP status the provider sent, so the code, not the status, is
what says the request will not succeed. Each adapter's README states
how it recognises one: Claude sends `invalid_request_error` with a 400
and a message saying the credit balance is too low or a usage limit is
reached, or `billing_error` with a 402; OpenAI sends this code with a
429; and OpenRouter sends a 402.

**Readers.** A client MAY compact and retry on `context_length_exceeded`.
It MUST NOT retry the same request unchanged.

A client MUST NOT retry a request refused with `insufficient_quota`
unchanged, whatever HTTP status it arrived with, and MAY retry it
shortened or with a lower `max_output_tokens`. A client reading an HTTP
402 with no registered code, that is, no code in this section's table,
SHOULD take it as `insufficient_quota`, and SHOULD take an error typed
`insufficient_quota` with no code, as OpenAI may send one, as this
code too.
The code comes before the status: a client that decides retries by
status alone reads OpenAI's 429 as a rate limit and retries a request
that cannot succeed.

The codes the library already uses for refusing a request
(`invalid_value`, `missing_required_parameter`,
`unsupported_parameter`) are OpenAI's and keep their OpenAI meaning.
They belong in this registry when a section is written for them.

## 7. Model information

**Gap.** Nothing in the specification says what a model accepts, so
every layer above a model guesses:

- A harness compacts on a fixed token budget, because nothing gives it
  the context window.
- A product cannot choose a summary request's effort, because it does
  not know whether the model refuses `none`.
- An adapter sends an effort the model does not take, and the request
  fails.

Provider APIs publish this information (Claude's and Gemini's model
endpoints, OpenRouter's catalogue, Ollama's `/api/show`), each in its own
shape. The specification has no models resource to carry it.

**Placement.** A member of the model object served at `GET
/models/{model}`, under the same base URL as `/responses`. OpenAI and
the servers compatible with it (OpenRouter, Ollama, vLLM) already serve
that endpoint, with `id`, `object: "model"`, `created` and `owned_by`.
The member is added to that object, and every other member keeps its
meaning. A server that has no such endpoint MAY serve one that holds
only `id`, `object` and this member. It is not a member of a response:
a client needs the information before its first request, and repeating
it on every response would add bytes to each.

```json
{
  "id": "example-model",
  "object": "model",
  "openresponses-experimental.model_info": {
    "source": "anthropic",
    "context_window": 200000,
    "max_output_tokens": 64000,
    "reasoning": true,
    "efforts": ["none", "low", "medium", "high", "xhigh", "max"],
    "default_effort": "high",
    "input_modalities": ["text", "image", "file"]
  }
}
```

**Shape.** An object. Every member except `source` is optional, and an
absent member means the source did not say. It never means "no" or
zero.

| Member | Type | Meaning |
| --- | --- | --- |
| `source` | string | Who answered: the provider's slug (`anthropic`, `gemini`, `openrouter`, `ollama`) or the serving implementation's name. Required. |
| `context_window` | integer | The most input tokens one request may carry, with its instructions and tools. |
| `max_output_tokens` | integer | The most output tokens one response may carry, reasoning included. |
| `reasoning` | boolean | Whether the model reasons at all. |
| `efforts` | array of strings | The reasoning efforts the model accepts, ordered from least to most. The values are the specification's `ReasoningEffortEnum`, `minimal`, and `max` as defined in section 3. `none` is listed when reasoning can be turned off. A model that cannot reason lists only `none`. |
| `default_effort` | string | The effort the model runs at when the request sends none. |
| `input_modalities` | array of strings | The input content the model accepts: `text`, `image`, `file`, `audio`, `video`. |

Prices are not in the set. They vary by account, route and date, and
they change without the model changing. A price table belongs to its
reader (agenteval keeps one), keyed by `id`.

**Writers.** A writer fills a member only from what the provider
publishes, and leaves out what the provider does not say. It never
fills a member from a table of models it keeps, because such a table
falls behind every model release. The sources the provider adapters and
the Responses client map from:

| Member | Claude `GET /v1/models/{id}` | Gemini `models.get` | OpenRouter catalogue | Ollama `/api/show` |
| --- | --- | --- | --- | --- |
| `context_window` | `max_input_tokens` | `inputTokenLimit` | `context_length` | (not said) |
| `max_output_tokens` | `max_tokens` | `outputTokenLimit` | `top_provider.max_completion_tokens` | (not said) |
| `reasoning` | `capabilities.thinking.supported` | `thinking` | `reasoning` present, or `supported_parameters` has `reasoning` | `capabilities` has `thinking` |
| `efforts` | each level whose `capabilities.effort.<level>.supported` is true, when `capabilities.effort.supported` is true, after `none` unless the adapter refuses `none` for a model that cannot turn thinking off | `["none"]` when not thinking; otherwise not said | `reasoning.supported_efforts`, plus `none` unless `reasoning.mandatory` | `["none"]` when not thinking; otherwise not said |
| `default_effort` | (not said) | (not said) | `reasoning.default_effort` | (not said) |
| `input_modalities` | (not said) | (not said) | `architecture.input_modalities` | `capabilities` has `vision` → `image` |

In this library, the handler is to serve the endpoint when its adapter
can describe a model, and the Claude and Gemini adapters are to describe
models from their providers' model endpoints. None of this is
implemented yet. The Responses client reads the member from
an upstream that serves it, and otherwise maps the OpenRouter and Ollama
sources above.

**Readers.** The information is a hint taken before a request. The
response is the authority: a request the model refuses still fails as
the provider says, as PLAN rule 1 requires. With the information, a
reader:

- MAY derive a compaction budget from `context_window`.
- MAY fit a requested effort to `efforts`. The fit is the requested
  effort when it is listed, and otherwise the listed effort nearest to
  it in the order above, the lower of two equally near. A reader MUST
  NOT fit an effort other than `none` to `none` while the model lists
  any other effort.

Without it, or with a member absent, a reader MUST send the request as
asked, which is the specification's behaviour, and uses its own
defaults (for compaction, a fixed budget).

**Go binding.** #51 proposed `Info` and `Describer` types in the root
package with no wire form. They stay as this section's Go binding:
`Info` is the member's value, and `Describer` is an optional interface
beside `Streamer` that an adapter or the Responses client implements
when it can describe a model. dax's `internal/modelinfo` has been trying
out this shape since dax v0.0.1. With this section, its fields gain a
wire form that any implementation can serve or read.

## 8. Not in the set

**Retryability (#58).** Not needed. The specification already says
which error types can be retried (`server_error`: "Retrying later may
succeed"; `too_many_requests`: "retry after a delay"). Every adapter
maps a provider's refusal of the adapter's own credentials or
permissions to `invalid_request`. agentturn's default retry rule is to
decide by type rather than status; that change is filed against
agentturn.

**Refusal category (#59).** Claude reports a category with a `refusal`
stop, and Gemini reports safety ratings with its own categories. The
vocabularies differ by provider. Claude's category is therefore an
`anthropic.` member on `incomplete_details`, defined in that adapter's
README. The adapter MUST NOT write refusal text that Claude did not
send.

**Claude content parts (#63).** A Claude block with no counterpart in
the specification, such as `tool_reference`, is a content part
`{"type": "anthropic.<block type>", "block": <block>}`. It is defined in
the Claude adapter's README. The general rule that it applies, an
extension content part's `type` carries the definer's slug as an
extension item's does, is in 1.2.

## 9. A late output and how it was presented

The root package implements 9.1, 9.3 and `Present` (`late.go`). Every
adapter in this repository calls `Present` before it encodes `input`
and reports the presentations it made on its response, in `Create` and
on the response of every stream event that carries one:
`chatcompletions`, `providers/anthropic`, `providers/gemini`, `echo`
(issuer `echo`) and `ClientAdapter`. `ClientAdapter` presents under
the issuer `WithIssuer` names, `openresponses` without one, unless
`WithLateOutputs` says its upstream takes late outputs and the
presentation members itself; it then forwards them (positions moved
past any records it leaves out) and returns the upstream's
presentations with their positions mapped back to the caller's input.

**Gap.** A function call's work can outlast its turn: the tool answers
at once that the work was started, the model goes on, and the result
arrives turns later. It is the call's output, and the specification
has no way to say so: an output is written once, and most providers
take one output for a call, directly after the turn that made it. So
every client frames the late result as a user message, each in its own
words, and a transcript then says a user spoke where a call returned.
A provider that does let a call stay open across turns and takes its
output later cannot be given it, because the transcript no longer holds
it. And where an adapter does send something in an item's place,
nothing tells the client what, so its record of what the model was
sent is only what it handed over.

**Rule.** The transcript holds the output as an output, and the adapter
that cannot send it so says what it sent instead.

### 9.1 The members on an output

- `openresponses-experimental.interim`, on a `function_call_output`: an
  object, `{"task": "<id>"}`, `task` optional. The output was written
  in the call's turn and the call's work goes on.
- `openresponses-experimental.late`, on a `function_call_output`: an
  object, `{"status": "completed" | "failed" | "cancelled", "task":
  "<id>"}`, `task` optional. The item is the call's late output: what
  the work returned, unframed. It follows its `function_call` in
  `input`, and where the call was answered in its turn, that output
  too; it need not follow either directly. It MUST NOT stand between
  a function call and that call's outputs in its turn, nor inside a
  run of parallel outputs: it follows them.
- `openresponses-experimental.is_error`, on any `function_call_output`,
  inline or late: the JSON boolean `true`. The tool ran and answered,
  and the answer says it failed; the equivalent of MCP's `isError:
  true` on a tool result. It is not a status: under the MCP tasks
  extension a task whose tool result has `isError: true` still ends
  `completed`, so a `late` output may be `late.status: completed` and
  an error at once. A writer leaves the member out when the output is
  not an error; a reader treats absent and `false` alike. Any other
  value is invalid. An adapter whose provider has an equivalent maps
  it (the Anthropic adapter sets `is_error` on the `tool_result`); one
  that has none drops the member from the wire and sends the output's
  text unchanged. The default frame (9.2) says "with an error" after
  the status.
- **Writers.** A client writes the members. A `late` output is the only case
  in which `input` holds two outputs with one `call_id`.
- **Readers.** A reader that does not know `late` sees a second output
  for a call; a server that maps onto a provider MUST NOT send it so
  unless the provider takes it, as below.

### 9.2 What an adapter does with a late output

- **A provider that takes it.** Where the provider lets a call stay
  open across turns and takes its output later, the adapter sends the
  late output as the call's output, and an `interim` output of the same
  call as that provider wants it, or not at all. It reports no
  presentation for an item it sent as it is.
- **A provider that does not.** The adapter sends, in the late
  output's place in `input`, items the provider takes, a `user`
  message as a rule, and reports them (9.3). It takes the items from,
  in order: a presentation the request hands back for that item; an
  offer the request makes for it; the library's default frame. It MUST
  NOT drop a late output, and MUST NOT refuse a request for holding
  one. An offer, or a presentation by another issuer, with no `items`
  whose positions hold a late output is skipped whole, so the default
  frame applies; a handed-back presentation of the adapter's own is
  applied as recorded, whatever its items.
- **A late output that answers its call.** A late output that is the
  only output of its call on the `input`, the call being on it too,
  answers the call and is sent as that call's output: no frame, offer
  or foreign presentation applies to it, and nothing is reported. One
  whose call is not on the `input`, compacted away, is framed.
- **The default frame** is one `user` message: a first line naming the
  call, the task and how it ended, a line saying that what follows is
  the result of work the model started and not a message from the
  user, and the output's text between markers that say it is data;
  parts that are not text follow, outside the markers. A client that frames
  untrusted work its own way offers its frame instead.
- The same holds, by the same members, for any other item an adapter
  sends something in place of: an offer and a presentation name
  positions in `input`, whatever sits there.

### 9.3 Offers and presentations

Two members with one shape, a list of

```json
{"of": [12], "items": [{"type": "message", "role": "user", "content": []}], "by": "claudecli"}
```

- `of` is a non-empty list of positions in the request's `input`: the
  array of the request as the party reading the member received it,
  zero-based, ascending, none twice. `items` is what is sent in place
  of the items at those positions, at the place of the last of them.
  `by` is the issuer that made it, as section 4 writes an issuer; an
  offer carries none.
- `openresponses-experimental.offers`, on a request: what the client
  proposes be sent in place of items, for an adapter that cannot send
  them as they are. An adapter that can ignores the offer.
- `openresponses-experimental.presentations`, on a request: what
  earlier responses reported, handed back with positions for this
  request's `input`, so an item once presented is sent the same way in
  every later request and a provider's cache of the prefix holds. An
  adapter uses one whose `by` is its own issuer, by the `<issuer>`
  parts, and treats another issuer's as an offer. The positions are
  trusted: the client names the positions the items hold in this
  request, and the adapter does not check that an item there is the
  one a presentation was made for.
- `openresponses-experimental.presentations`, on a response, and on
  the `response` of its terminal stream event: what the adapter sent
  in place of items of this request that no presentation handed back
  covered. A response with none omits the member.
- Neither request member is part of the conversation. A client that
  hashes or stores a request to rebuild it later leaves both out. A
  server that stores a response for `previous_response_id` should
  store the presentations it made with it and apply them to the
  history it resolves; the `Handler` in this library does not yet,
  since its `ResponseStore` keeps the conversation's items alone. With
  a `previous_response_id`, positions number the `input` the request
  carries, the delta, as the adapter receives it.
- A presentation says what its maker sent, and no more. An adapter
  that makes the provider's request reports that request's items. One
  that hands the request to a program which makes the request reports
  what it handed over.

### 9.4 In this library

- The root package holds the members, `Presentation`, the accessors on
  an item, a request and a response, the default frame, and `Present`,
  which takes a request and an issuer and returns the `input` to send
  and the presentations made. An adapter for a provider that takes no
  late output calls it before it encodes `input`; every adapter in
  this repository is one such today, and `ClientAdapter` is too unless
  given `WithLateOutputs`. `ClientAdapter` presents the `input` it was
  given; history an upstream resolves from a `previous_response_id` is
  the upstream's to present. With `WithLateOutputs` it moves the
  positions of the members it forwards past the records it leaves out
  and maps the positions of the presentations the upstream reports
  back to the caller's `input`, dropping a presentation that names a
  position outside what it forwarded. Its `Compact` presents the items
  it sends and discards what it made, since a compaction response has
  no place for it.
- `Validate` does not reject a second output for a call, whether or not
  it carries `late`, since callers rely on that. It checks the form of
  `interim`, `late` and `is_error` on a `function_call_output`
  (`late.status` is one of the three values, `task` a string,
  `is_error` a boolean) and of `offers` and
  `presentations` on the request: lists of entries with a non-empty,
  ascending `of` in range of `input`, no position twice, and `items`
  present. With a `previous_response_id` the range is not checked.

**Missing from the specification.** An output that arrives after its
call's turn; and any statement, from the server, of what it sent the
model where that is not the `input` it was given.
