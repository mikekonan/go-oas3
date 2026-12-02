# Migrating from v1 to v2

v2 reads the same specs and the same `x-go-*` extensions as v1.0.81. The
generated code is smaller because the shared part now lives in one package,
`github.com/mikekonan/go-oas3/v2/oas`, and the spec-specific part is checked
by the compiler: a response that the spec does not declare does not compile.

```bash
go install github.com/mikekonan/go-oas3/v2@latest
go-oas3 -swagger-addr api.yaml -package api -path ./api -compat
```

`-compat` keeps the v1.0.81 behaviour on the wire. Without it, v2 checks
more input; the list is in "Stricter checks" below. `example/difftest` checks
the flag: v1.0.81 and v2 `-compat` answer the same requests with the same
status, headers, body and hook calls.

## Responses

The builder cascade is gone. Every declared status is a variable named
`<Op><Status>`. Its type allows only the steps that the spec declares for this
status: headers, cookies, redirect target, body. The last step returns
`<Op>Response`, which belongs to this operation only.

| v1 | v2 |
|---|---|
| `PostItemsResponseBuilder().StatusCode201().ApplicationJson().Body(b).Build()` | `PostItems201.Body(b)` |
| `GetShelvesResponseBuilder().StatusCode200().ApplicationXml().Body(b).Build()` | `GetShelves200Xml.Body(b)` (a suffix is added only when a status has several content types) |
| `...StatusCode200().Headers(h).SetCookie(c).ApplicationOctetStream().Body(b).Build()` | `PostBlobsName200.Headers(h).SetCookie(c).Body(b)` |
| `...StatusCode307(url).Headers(h).Build()` | `PostBlobsName307.To(url).Headers(h)` |
| `default` response: generation stopped with a panic | `GetItemsDefault.Status(code).Body(b)` |
| status chosen at run time: a `switch` over builders | `oas.Pick(code, GetItems400, GetItems404).Body(b)` |
| x-go-generics: `NewResponse[B]().Status(404).BodyAny(b).Build()`, the method returns `*Response[B]` | `GetShelvesIDCustom.Status(404).BodyAny(b).Build()`, the method returns `GetShelvesIDResponse`; the strict variables (`GetShelvesID200`, ...) are there as well |

`oas.Pick` takes candidates of one type, so the compiler still checks the
body. A code that is not among the candidates gives the client 500 and the
observer an `EventUndeclared` event.

If a schema of the spec is already called `<Op>Response`, the operation
response type is called `<Op>Result`.

Tests can read a response without reflect: `Status()`, `ContentType()`,
`Body()`, `BodyBytes()`, `Header()`, `Cookies()`, `RedirectURL()`.

## Requests

| v1 | v2 |
|---|---|
| `RequestMeta`, `RequestProcessingResult`, `SecurityScheme`, `SecurityCheckResult`, `ResultType` constants in the generated package | the same names in `oas` |
| `req.GetHeader()` returns `any` | `req.Header` is the typed header group |
| raw request only with `-pass-raw-request` | `req.Raw()` and `req.RawBody()` always; the flag is accepted and does nothing |

`req.ProcessingResult`, `req.SecurityCheckResults` and the `Header`, `Path`,
`Query` and `Body` fields work as before.

## Wiring

| v1 | v2 |
|---|---|
| one `<Tag>Handler(impl, r, hooks, securitySchemas)` call per tag | `Mount(r, Services{...}, oas.Observe(hooks))` once; it returns an error when a service is missing |
| `hooks *Hooks` | `hooks *oas.Hooks`, the same 24 fields |
| `<Tag>Handler` with a nil service fails on the first request | `<Tag>Handler` still exists and panics at start |
| `SecuritySchemas` is generated for every spec | only when the spec declares security schemes |

`Mount` accepts any router with `Method(method, pattern string, h http.Handler)`;
`chi.Router` has it. Other options: `oas.Wrap` adds middleware per operation,
`oas.RouteBy` picks a router per operation.

## Behaviour that changed

These are fixes. Each case either did not compile or did not work in v1.

- A request body with several content types: v1 registered one handler per
  content type on the same route, and the last one won. v2 picks the
  operation by the request `Content-Type`; the last one is the fallback.
- A string parameter with a `format` other than `uuid`,
  `iso4217-currency-code` or `iso3166-alpha-2`: v1 parsed it and left the
  field empty. v2 fills the field.
- An `apiKey` security scheme `in: query` works.
- A parameter whose `x-go-type` is a `~string` type compiles without
  `x-go-type-string-parse`.
- An optional query parameter with an enum `$ref` compiles.
- A parameter with an inline enum gets its own type `<Op><In><Param>Enum`.
- A regular expression used by a schema and by a parameter is declared in
  each package that uses it, so separate `-path` and `-componentsPath` compile.
- Parameters of type `array` (in query and header), `boolean`, `number`,
  `string` with `format: date-time`, and parameters with `x-go-pointer`
  compile. A query list reads repeated keys (`ids=1&ids=2`), or one
  comma-separated value with `explode: false`; a header list reads one
  comma-separated value.

## Stricter checks

These change what the server accepts. `-compat` turns them off.

- Every item of a list is checked against the item schema: length, bounds,
  `x-go-regex`, nested lists. An empty item fails when the item bounds do not
  allow it, for example `0` with `minimum: 1`.
- A required number fails at `0` when its bounds do not allow zero. v1 let it
  through, because the validator treats zero as "not set". An integer
  parameter that is not a number is read as `0`, as in v1, so it fails too.
  An optional number without `x-go-pointer` still passes at `0`: zero and
  "not set" look the same.

## Removed names

The `names` block lists the v1 exported names that v2 does not have, as
regular expressions. The builder types are replaced by the status variables
above; `GetHeader` by the `Header` field.

```names
^[A-Za-z0-9]+ResponseBuilder(\.Build)?$
^[A-Za-z0-9]+Request\.GetHeader$
```
