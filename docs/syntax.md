# Conduit definition syntax

A **conduit** is a YAML or JSON document that turns a sequence of HTTP calls into a
single function. This is the complete reference for writing one: every field, how
execution is ordered, how expressions are evaluated, and the failure modes worth
knowing about before you ship.

For a two-step definition to start from, jump to [Quick start](#quick-start). For a
field-by-field lookup, see [Top-level fields](#top-level-fields) and
[Step fields](#step-fields).

This document is the prose reference. The normative artifacts are the published
[JSON Schema](../spec/schema/conduit.schema.json) for shape, and the
[conformance corpus](../spec/README.md) for behavior — where a fixture and this prose
disagree, the fixture is right and this document has a bug in it.

---

## Quick start

This definition fetches a user, then that user's posts. Saved as `user-posts.yaml`, it
runs as written against [JSONPlaceholder](https://jsonplaceholder.typicode.com):

```sh
conduit run user-posts.yaml -i '{"user_id": 1, "limit": 3}'
```

```yaml
name: user_posts
description: Fetch a user and the titles of their posts.

input_schema:
  type: object
  required: [user_id]

steps:
  - id: user
    url: '"https://jsonplaceholder.typicode.com/users/" & $string(input.user_id)'
    output_schema:
      type: object
      required: [id, name]

  - id: posts
    url: '"https://jsonplaceholder.typicode.com/posts"'
    query_transform: '{ "userId": $conduit_json("user").id, "_limit": $number(input.limit ?? 3) }'
    output_schema:
      type: array

output:
  transform: |
    {
      "user_name": $conduit_json("user").name,
      "post_ids": $conduit_json("posts").id[],
      "post_titles": $conduit_json("posts").title[]
    }
```

The shape to notice: each step names an `id`, requests a `url`, and reads
earlier responses by step `id`. The final `output` assembles
whatever shape the caller needs from the responses, read with
`$conduit_json`.

---

## Execution model

A run proceeds in a fixed order:

1. The input is validated against `input_schema`, if present.
2. All steps start at once. Each one waits for the steps it reads or lists in `needs`,
   then sends its request.
3. If a step fails, the run fails and no further requests are sent.
4. Each response is validated against that step's `output_schema`, if present.
5. `output.transform` runs against the fully populated context.
6. The result is validated against the top-level `output_schema`, if present.

### The context object

Every expression in a definition — `url`, `headers`, `query_transform`,
`body.transform`, and `output.transform` — is a [JSONata](https://jsonata.org) expression
evaluated against the same context object:

| Binding | Value                                                                                       |
| ------- | ------------------------------------------------------------------------------------------- |
| `input` | The caller's input, exactly as supplied                                                     |
| `steps` | Deprecated: `{ <stepId>: <response> }`; see [Migrating from `steps`](#migrating-from-steps) |
| `env`   | Environment variables; `process.env` by default                                             |

Responses are read with functions that take a step's `id`, such as
`$conduit_json("user")`; see [Reading responses](#reading-responses). Reading a response
waits for that step to finish, so the order of steps in the file does not matter.

### Ordering and cycles

A step depends on every step it reads, and on every step in its `needs`. **`needs` is
optional**: use it when a step must come after another but does not read its response, such
as fetching a list after adding to it:

```yaml
- id: add
  method: POST
  url: '"https://api.example.com/items"'
  body:
    transform: '{ "name": input.name }'

- id: list
  needs: [add]
  url: '"https://api.example.com/items"'
```

A step that depends on itself, directly or through other steps, fails the run with
`Cycle detected in conduit steps: a -> b -> a`. A cycle made of `needs` alone is found
before any request is sent. One that involves reading a response is found when the
expression runs, so unrelated steps may already have been sent.

There is no dynamic fan-out. The step list is fixed when the definition is written, so
per-item requests must be unrolled into individual steps or pushed into a single
endpoint that accepts a batch.

---

## Top-level fields

| Field           | Required | Type        | Description                                                                          |
| --------------- | -------- | ----------- | ------------------------------------------------------------------------------------ |
| `name`          | yes      | string      | Non-empty identifier, used in error messages                                         |
| `steps`         | yes      | array       | At least one step (see [Step fields](#step-fields))                                  |
| `output`        | yes      | object      | What the run returns: `{ type, transform }`; see [Body and output](#body-and-output) |
| `description`   | no       | string      | Human-readable summary                                                               |
| `input_schema`  | no       | JSON Schema | Validates the input before any step runs                                             |
| `output_schema` | no       | JSON Schema | Validates the value of `output.transform`                                            |
| `$schema`       | no       | string      | Accepted for editor tooling; not used at runtime                                     |

Unknown top-level keys are a **parse error**, so a typo like `inputschema` fails loudly
at load time.

---

## Step fields

| Field             | Required | Type             | Description                                                                              |
| ----------------- | -------- | ---------------- | ---------------------------------------------------------------------------------------- |
| `id`              | yes      | string           | Unique, non-empty; the key this response is filed under                                  |
| `url`             | yes      | string           | JSONata expression evaluating to an absolute request URL                                 |
| `method`          | no       | enum             | `GET` (default), `POST`, `PUT`, `PATCH`, `DELETE`                                        |
| `headers`         | no       | map of strings   | Header name → JSONata expression (value is coerced to a string)                          |
| `query_transform` | no       | string           | JSONata expression evaluating to the query parameter object                              |
| `body`            | no       | object           | Request body (non-`GET`): `{ type, transform }`; see [Body and output](#body-and-output) |
| `needs`           | no       | array of strings | Steps to wait for without reading them; see [Ordering](#ordering-and-cycles)             |
| `cache_ttl`       | no       | number ≥ 0       | `GET`-only response cache lifetime in seconds; `0` disables                              |
| `timeout`         | no       | number > 0       | Seconds the request may take, up to 300; `10` by default                                 |
| `output_schema`   | no       | JSON Schema      | Validates this step's parsed response                                                    |

Two rules about the step object are worth stating explicitly, because they fail
differently from the top level:

- **Duplicate `id`s are a parse error**, as is a `needs` entry pointing at a step that
  does not exist. Both are reported before the run starts.
- **Unknown keys on a step are silently dropped.** Unlike the top level, a typo inside a
  step is not caught — `cacheTTL: 300` or `query_trasform` is accepted and then ignored,
  so the step quietly runs without the behavior you intended. Check spelling.

---

## Expressions

### Writing them in YAML

A JSONata expression is just a string. Single-quote it in YAML so the inner double
quotes survive:

```yaml
url: '"https://api.example.com/users"' # string literal
url: '"/users/" & input.user_id' # concatenation
```

Multi-line expressions read better as YAML literal blocks (`|`), which preserve
indentation and newlines:

```yaml
output:
  transform: |
    {
      "user_name": $conduit_json("user").name,
      "orders": $conduit_json("orders").orders.id
    }
```

### Object keys must be quoted

JSONata treats an unquoted key in an object constructor as a **field reference**, not a
literal name. An unresolvable reference makes the whole pair vanish:

```jsonata
{ uid: input.x }       // evaluates to {} — the pair is dropped
{ "uid": input.x }     // { "uid": ... }
```

Quote every key you write. The same applies to output objects, so an unquoted key in
`output.transform` produces an object that is missing that field rather than an error.

### Filtering and reshaping

`[]` filters a sequence, and `.field` projects a field out of every element:

```jsonata
$conduit_json("orders").orders[price > 100]        // the orders over 100
$conduit_json("orders").orders[price > 100].id     // their ids
```

To build a **new** object per element, map over a bound variable with `$map`. Bind each
element to `$o` and reference its fields through it:

```jsonata
$map($conduit_json("orders").orders, function($o) { { "id": $o.id, "total": $o.price * $o.qty } })
```

Two traps here, both of which fail quietly rather than raising an error:

- **A bare `{ ... }` does not map.** `$conduit_json("orders").orders{ "id": id }` evaluates to a
  single object with array values — `{"id": ["o1","o2","o3"]}` — not the list of objects
  you expected. A leading `.` (`$conduit_json("orders").orders.{ "id": id }`) maps correctly, and so
  does `$map`.
- **Fields must be read from the bound variable.** Inside a `{}` constructor, a bare
  `price * qty` resolves against the whole context rather than the current element, so
  it throws `The left side of the "*" operator must evaluate to a number`. Write
  `$o.price * $o.qty`.

### Keep results a consistent shape

A projection collapses to a scalar when exactly one element matches, and to an array when
several do. The same expression therefore returns `"o1"` against one match and
`["o1", "o3"]` against two — a difference that breaks callers expecting a list.

Append `[]` to force an array, whatever the match count:

```jsonata
$conduit_json("orders").orders[price > 100].id     // "o1" or ["o1","o3"] — avoid
$conduit_json("orders").orders[price > 100].id[]   // always an array
```

### Reading input defensively

`??` supplies a fallback when the left side is missing, and `$exists()` tests for a field
that may be absent:

```jsonata
input.user_query_id
input.limit ?? 20
$exists(input.verbose) ? 1 : 0
```

Use `??` on any input field your `input_schema` does not mark as required. Without it, a
missing field propagates `undefined` into the request, often surfacing much later as an
opaque HTTP error.

### Regular expressions

A regex pattern must be a **literal**, written between slashes. A quoted string is
matched literally, so this does nothing:

```jsonata
$replace(input.title, "[0-9]+", "")   // no change — "[0-9]+" is a literal string
$replace(input.title, /[0-9]+/, "")   // strips digits
```

This is easy to miss because the string form is accepted silently rather than rejected.
`$match` is stricter: given a string pattern it fails outright with a signature error.

> **Portability** `$match` reports the match position as `index` in the TypeScript
> implementation and as `start`/`end` in Go, so neither name is portable. Lookahead and
> backreferences work in neither portably. See
> [the parity notes](../spec/jsonata-parity.md#known-risk-regex).

### Reading hyphenated keys

Response and header keys are frequently hyphenated — `content-type`, `x-api-key`. Neither
dot nor bracket notation can reach them, and neither errors: they quietly yield the
enclosing object. Use `$lookup()`:

```jsonata
$conduit_json("r").headers.x-api-key              // undefined
$conduit_json("r").headers["x-api-key"]           // the whole headers object — not what you meant
$lookup($conduit_json("r").headers, "x-api-key")  // correct
```

This bites hardest in the `echo` fixture of the [conformance corpus](../spec/README.md),
where reading a header back is the whole point of the assertion.

### Numbers in query parameters

Query values are serialized to strings. JSONata does not convert for you, so a numeric
field reaching `query_transform` as a number must be handled explicitly if the API
rejects it:

```jsonata
{ "limit": $number(input.limit) }
```

### Secrets and environment variables

Read credentials from `env` and build the header expression from them:

```yaml
headers:
  authorization: '"Bearer " & env.API_TOKEN'
```

A missing variable evaluates to `undefined`, and header values are coerced with
`String(...)` — so an unset token silently sends the literal text `undefined`. Supply a
default:

```yaml
headers:
  authorization: '"Bearer " & (env.API_TOKEN ?? "")'
```

---

## Validation

`input_schema`, each step's `output_schema`, and the top-level `output_schema` are
[JSON Schema](https://json-schema.org) documents checked with
[ajv](https://ajv.js.org). All three are optional; omitting one skips that check.

Validation is deliberately lenient, so a malformed schema never takes a working
definition down:

- A schema that is absent, or is not an object, is ignored.
- A schema ajv cannot compile is skipped with a logged warning and no validation runs.

Failures that _do_ occur are reported with the conduit or step that produced them:

| Message                                     | Meaning                              |
| ------------------------------------------- | ------------------------------------ |
| `Conduit "<name>" input ...`                | Input failed `input_schema`          |
| `Step "<id>" output validation failed: ...` | Response failed its schema           |
| `Conduit "<name>" output ...`               | `output.transform` failed its schema |

A step's `output_schema` sees the response body parsed as JSON, or as text if it does not
parse, so a schema written against the shape you expect is also a useful check on an
upstream API's behavior.

---

## Caching

`cache_ttl` opts a step into response caching for a given number of seconds. It applies
to `GET` only; other methods ignore the field entirely, and `0` (or omitting it) means
no caching.

- The cache key is the method, URL, and query string **sorted by key**, so two steps
  requesting the same URL with the same parameters in a different order share an entry.
- **Headers are not part of the key.** A cached entry will be served to a request
  carrying different credentials, so do not set `cache_ttl` on a URL whose response varies
  by auth. A response cached under one user's token can otherwise be handed to another.
- Identical `GET`s in the same run are deduplicated, including steps running in
  parallel — the second caller awaits the first request instead of issuing its own. Runs
  sharing a cache share this too, so concurrent runs against a cold cache fetch once.
- Failures are never cached, including a response that fails the step's `output_schema`. An
  entry that has expired is refetched on next access.
- Every step checks its own `output_schema`, even when it reuses a cached response.
- Entries live in a `Map` you own, so they can be shared across runs or discarded with
  `.clear()`. See [GET caching](../README.md#get-caching) for the programmatic API.

---

## HTTP behavior

Details of how a step turns expressions into a request, and what comes back.

**The URL must be absolute.** It is parsed with `new URL()`, so a relative path fails.
Build paths by concatenating onto a literal base. Numbers are stringified with `$string()`
rather than implicitly:

```yaml
# path segment
url: '"/users/" & input.user_id'

# full URL, numeric id
url: '"https://api.example.com/users/" & $string(input.user_id)'
```

**`query_transform` replaces any query string in `url`.** If the URL already carries
parameters and `query_transform` is also set, the URL's own query string is overwritten.
Put every parameter in one place or the other, not both.

**Array parameters repeat the key.** `{ "tag": ["a","b"] }` serializes as
`tag[]=a&tag[]=b`.

**`null` is sent as the text `null`** in a query parameter or a header. Leave the key out
to leave the parameter out.

**Bodies apply to non-`GET` requests only.** `body` is ignored on a `GET`. On other
methods, a transform yielding `undefined` sends no body. A `GET` that needs parameters
wants `query_transform` instead.

**Each request times out after 10 seconds.** Set `timeout` on a step whose server needs
longer, in seconds and up to 300. It covers the request until its whole response has been
read.

**Nothing is sent unless it is asked for.** A step sends the headers its own `headers`
declare and no others — no `User-Agent`, no `Accept-Language`. Pass `headers` to
`executeConduit` (or `Options.Headers` in Go) to add headers to every request in a run:

```ts
await executeConduit(def, input, { headers: { "Accept-Language": "fr-FR" } });
```

They are defaults, not overrides: a step's own `headers` still win, which is what lets
a definition send credentials the caller does not know about.

**Responses are decoded by the expression that reads them.** Use `$conduit_json`,
`$conduit_text` or `$conduit_base64`; see [Reading responses](#reading-responses). The
response's own `content-type` is not consulted.

**A failed request fails the run.** Whoever called the conduit knows nothing of its steps,
so the error only says what went wrong:

| Failure          | Error                                                                 |
| ---------------- | --------------------------------------------------------------------- |
| A non-2xx status | The response, if it is JSON or text, or else the status (`Not Found`) |
| No answer        | `Timed out after 10 seconds` or `Could not reach the server`          |
| A relative URL   | `Invalid URL`                                                         |

HTML pages are left out, and a response is cut at 500 characters. The caller sees the rest
as it is, so mind APIs that put secrets in their errors.

The step, method and URL are logged to stderr, and are fields of the error, a
`RequestError` in both TypeScript and Go:

```
[conduit] Step user GET https://api.example.com/users/ failed: {"error":"no such user"}
```

### Body and output

A step's `body` and the top-level `output` have the same shape:

| Field       | Required | Description                                     |
| ----------- | -------- | ----------------------------------------------- |
| `transform` | yes      | JSONata expression producing the value          |
| `type`      | no       | What to make of that value: `json` unless given |

Unknown keys in either are a parse error. The types mean the same in both places:

| `type`               | `transform` must yield         | A `body` sends                  | An `output` returns                        |
| -------------------- | ------------------------------ | ------------------------------- | ------------------------------------------ |
| `json` (default)     | any value                      | JSON                            | the value                                  |
| `text`               | a string                       | the string verbatim, as UTF-8   | the string                                 |
| `binary_from_base64` | a base64 string                | the bytes it stands for         | `Uint8Array` in TypeScript, `[]byte` in Go |
| `form`               | an object; see [Forms](#forms) | URL-encoded or multipart fields | not allowed                                |

For example, this uploads a downloaded image and also returns it:

```yaml
steps:
  - id: image
    url: input.image_url
  - id: upload
    method: PUT
    url: '"https://api.example.com/avatar"'
    body:
      type: binary_from_base64
      transform: '$conduit_base64("image")'

output:
  type: binary_from_base64
  transform: '$conduit_base64("image")'
```

The CLI prints a `json` output formatted, and writes the other two as they are, so
`conduit run image.yaml > image.png` works. The top-level `output_schema` checks the value
of `output.transform`, before base64 is decoded.

`body_transform` and `output_transform` are **deprecated** shorthand for a `json` body and
output. `output_transform: X` means the same as `output: { transform: X }`. Setting both
forms is a parse error.

### Body content types

| `body.type`          | Default `content-type`                                                   |
| -------------------- | ------------------------------------------------------------------------ |
| `json`               | `application/json`                                                       |
| `form`               | `application/x-www-form-urlencoded`, or `multipart/form-data` with files |
| `text`               | `text/plain; charset=utf-8`                                              |
| `binary_from_base64` | `application/octet-stream`                                               |

A value of the wrong shape fails the step before anything is sent.

For all but multipart forms, a `content-type` header set by the step or the
caller wins over the default, so XML is a `text` body with its own header:

```yaml
- id: submit
  method: POST
  url: '"https://api.example.com/orders"'
  headers:
    content-type: '"application/xml"'
  body:
    type: text
    transform: '"<order id=\"" & input.id & "\"/>"'
```

### Forms

Each value in a `form` is a scalar, a file, or an array of them. A **file** is an object with
a `base64` key:

```yaml
body:
  type: form
  transform: |
    {
      "title": input.title,
      "photo": {
        "base64": $conduit_base64("image"),
        "filename": "photo.png",
        "content_type": "image/png"
      }
    }
```

`filename` defaults to `file`, and `content_type` to `application/octet-stream`. Any other
key in a file, or an object without `base64`, is an error.

The form is sent as `multipart/form-data` if it has at least one file, and URL-encoded
otherwise. Either way fields are sorted by name, `null` becomes an empty value, and an array
repeats the key as `tag[]`.

### Binary data

Expressions only ever see text and JSON, so binary data is a base64 string inside them and
bytes outside: `$conduit_base64(id)` reads a response as base64, and a `binary_from_base64` body or
[output](#body-and-output) turns it back into bytes. A base64 string from anywhere else works
the same way, such as a file inside a JSON response:

```yaml
body:
  type: binary_from_base64
  transform: '$conduit_json("export").file_base64'
```

To send the base64 text itself, use a `text` body, or put it in a `json` one. Decoding
takes the standard alphabet without line breaks; padding is optional.

### Reading responses

These functions are available in every expression. Each takes a step's `id` and decodes
its response the way you choose:

| Function               | Returns                                                     |
| ---------------------- | ----------------------------------------------------------- |
| `$conduit_text(id)`    | The body as text, never parsed: `123` is the string `"123"` |
| `$conduit_json(id)`    | The parsed body; fails if it is not JSON, or is empty       |
| `$conduit_base64(id)`  | The body's bytes as a base64 string                         |
| `$conduit_headers(id)` | The response headers, under lowercase names                 |

This downloads an image and uploads it elsewhere:

```yaml
steps:
  - id: image
    url: input.image_url

  - id: upload
    method: PUT
    url: '"https://api.example.com/avatar"'
    headers:
      content-type: '$lookup($conduit_headers("image"), "content-type")'
    body:
      type: binary_from_base64
      transform: '$conduit_base64("image")'
```

- **Nothing is decoded until a function is called**, and the result is kept for the rest
  of the run, so a large body is never encoded unless an expression asks for it.
- **Reading a response waits for its step.** There is no need to list the step in `needs`.
  A step that does not exist is an error.
- **`output_schema` checks the body as JSON when it parses, and as text otherwise**,
  whichever function reads it later.
- **Keep the parentheses.** As with any JSONata function, `$conduit_text` on its own is
  not an error: it tends to become a missing or empty value.
- **`$conduit_base64` is not `$base64encode`.** The built-in works on a string that has
  already been decoded, which corrupts binary data.

### Migrating from `steps`

`steps.<id>` is **deprecated**. It still works, but new definitions should use the
functions above. It holds the body parsed as JSON when possible and as text otherwise, so
its type depends on what the server happened to send, and it does not wait: it
is silently `undefined` for a step that is not in `needs`, directly or through another step.

| Before                   | After                            |
| ------------------------ | -------------------------------- |
| `steps.user.name`        | `$conduit_json("user").name`     |
| `steps.page` (HTML, CSV) | `$conduit_text("page")`          |
| `steps.posts.title[]`    | `$conduit_json("posts").title[]` |

`$conduit_json` fails where `steps` was lenient: on a body that is not JSON, including an
empty one. Once a step no longer reads `steps`, it usually needs no `needs` either.

---

## Pitfalls

| Symptom                                                                | Cause                                                                         | Fix                                          |
| ---------------------------------------------------------------------- | ----------------------------------------------------------------------------- | -------------------------------------------- |
| Request succeeds, output object is missing a field                     | Unquoted JSONata key in an object constructor                                 | Quote the key: `{ "id": id }`                |
| Output is a bare string instead of a list                              | Projection collapsed to a scalar on a single match                            | Append `[]`, or wrap in `[...]`              |
| Output is one object holding arrays instead of a list of objects       | `{}` without a leading `.` does not map over a sequence                       | Use `$map`, or `seq.{ ... }`                 |
| Reading `content-type` yields the whole headers object                 | Hyphenated keys need `$lookup()`; dot and bracket notation both fail silently | `$lookup(obj, "content-type")`               |
| A regex substitution does nothing                                      | The pattern was quoted, so it matched literally                               | Use a literal: `/[0-9]+/`, not `"[0-9]+"`    |
| Transform throws "left side of the operator must evaluate to a number" | Bare field inside `{}` resolved against the context, not the element          | Bind the element (`$o.price * $o.qty`)       |
| `$conduit_text` or similar yields nothing                              | The function was named but not called                                         | Call it with a step id: `$conduit_text("s")` |
| `steps.a` is `undefined`                                               | `steps` does not wait for a step missing from `needs`                         | Use `$conduit_json("a")`, which waits        |
| A step's option has no effect                                          | Unknown key on a step is silently dropped                                     | Check the spelling against the field table   |
| Query parameters are ignored                                           | `query_transform` overwrote the query string already in `url`                 | Keep all parameters in one place             |
| API receives the literal text `undefined`                              | Unset `env` variable coerced to a string in a header                          | Append `?? ""` to the expression             |
| `GET` request has no body                                              | `body` is ignored on `GET`                                                    | Use `query_transform`                        |
| Cached data returned to the wrong caller                               | `cache_ttl` on a URL whose response varies by auth                            | Remove `cache_ttl`, or vary the URL          |
| API rejects the request (403, 406)                                     | The step sends nothing the site wants                                         | Add headers via `ExecuteOptions.headers`     |
| Fails only under a second identical call                               | Query parameter order differs between the two steps                           | Sort keys in `query_transform`               |

---

## Templates

Starting points for common shapes. Replace the `api.example.com` hosts with real
endpoints.

### Single request

```yaml
name: current_rate
description: Fetch a single current value.
steps:
  - id: rate
    url: '"https://api.example.com/rates/current"'
    output_schema:
      type: object
      required: [value]

output:
  transform: '{ "rate": $conduit_json("rate").value }'
```

### Two requests, second depends on the first

```yaml
name: user_profile
steps:
  - id: user
    url: '"https://api.example.com/users"'
    query_transform: '{ "uid": input.user_query_id }'
    output_schema:
      type: object
      required: [id, name]

  - id: posts
    url: '"https://api.example.com/posts"'
    query_transform: '{ "userId": $conduit_json("user").id, "limit": $number(input.limit ?? 10) }'
    output_schema:
      type: array

output:
  transform: |
    {
      "name": $conduit_json("user").name,
      "post_titles": $conduit_json("posts").title[]
    }
```

### Authenticated POST

Credentials come from `env`, which defaults to `process.env`. The `??` default keeps an
unset variable from reaching the server as the text `undefined`.

```yaml
name: create_ticket
steps:
  - id: create
    method: POST
    url: '"https://api.example.com/tickets"'
    headers:
      authorization: '"Bearer " & (env.API_TOKEN ?? "")'
    body:
      transform: |
        {
          "title": input.title,
          "body": input.body,
          "priority": input.priority ?? "normal"
        }
    output_schema:
      type: object
      required: [id, url]

output:
  transform: '{ "ticket": $conduit_json("create").id, "url": $conduit_json("create").url }'
```

There is no need to set `content-type` yourself — a JSON body is serialized with
`content-type: application/json` automatically. Add a header only to override it.

### Cached GET

Only safe where the response is the same for every caller. For a URL behind
credentials, leave `cache_ttl` off — the key does not include headers.

```yaml
name: product_catalog
steps:
  - id: catalog
    url: '"https://api.example.com/catalog"'
    cache_ttl: 300
    output_schema:
      type: object
      required: [products]

output:
  transform: '{ "products": $conduit_json("catalog").products }'
```

---

## Before you ship

- Every `id` is unique, and every `needs` entry names a step that exists.
- Every step that must follow another without reading its response lists it in `needs`.
- Every object key in every transform is quoted.
- Every projection that should return a list ends in `[]`.
- Optional input fields are read with `??`.
- Every step has an `output_schema` if its response shape is not guaranteed.
- `cache_ttl` appears only on `GET` steps whose response does not depend on credentials.
- `conduit validate <file>` parses and checks the definition without running it.
