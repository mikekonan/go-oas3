# Migrating from v1 to v2

v2 reads the same specs and the same `x-go-*` extensions as v1.0.81. The
generated code is smaller because the shared part now lives in one package,
`github.com/mikekonan/go-oas3/v2/oas`, and the spec-specific part is checked
by the compiler: a response that the spec does not declare does not compile.

```bash
go install github.com/mikekonan/go-oas3/v2@latest
go-oas3 -swagger-addr api.yaml -package api -path ./api -compat
```

The directories of `-path` and `-componentsPath` are made when they do not
exist; v1 stopped.

`-compat` keeps the v1.0.81 behaviour on the wire. Without it, v2 answers
bad requests itself and checks more input; the lists are in "Failures" and
"Stricter checks" below. `example/difftest` checks
the flag: v1.0.81 and v2 `-compat` answer the same requests with the same
status, headers, body and hook calls.

Without `-compat`, a Go name writes ID, JSON, URL and the other
initialisms of stylecheck in upper case anywhere in the name, so a service
that implements the generated interfaces passes the linter without
`//nolint`: `GetItemsIdRev` becomes `GetItemsIDRev`, and
`PostBooksApplicationJson` becomes `PostBooksApplicationJSON`. `op.Name`
keeps the v1 spelling, `"GetItemsIdRev"`, so logs and metrics that key on
it do not change. `-compat` keeps the v1 names.

## go-oas3 migrate

`go-oas3 migrate` rewrites the code that uses the v1 generated package.
Regenerate the package with v2 first, then run it in the module of the
service:

```bash
go-oas3 -swagger-addr api.yaml -package api -path ./api -compat
go-oas3 migrate -path ./api            # all .go files under ., or name files and directories
go build ./... && go test ./...
```

It changes three things:

- A response chain becomes the status variable:
  `GetItemsResponseBuilder().StatusCode200().ApplicationJson().Body(b).Build()`
  becomes `GetItems200.Body(b)`. A builder kept in a variable is followed
  into its chains, closures included, and its declaration is removed.
- `NewResponse[B]()` in a method of an `x-go-generics` operation becomes
  `<Op>Custom`, and the result `*Response[B]` becomes `<Op>Response`.
- A name that moved to `oas`, such as `Hooks` or `RequestProcessingResult`,
  becomes `oas.<Name>`, and the import is added.

It does not guess. A name that the v2 package does not declare, and a
builder used outside a chain, stay as they are. Each such place is printed
as `file:line:col: message`, and the exit code is 1. A second run changes
nothing. migrate reads the source, not the types, so the compiler finds
the rest, such as `req.GetHeader()`.

`<Tag>Handler` keeps its v1 signature, so the wiring compiles as it is; move
to `Mount` when you want its checks. `example/difftest` runs the v1 service
of the diff test through migrate, and the migrated code answers as v1 does.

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
| `default` response: generation stopped with a panic | `GetItemsDefault.Status(code).Body(b)`; a status that the operation declares itself, or a code outside 200-599, gives the client 500 and the observer `EventUndeclared` |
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
| one `<Tag>Handler(impl, r, hooks, securitySchemas)` call per tag | `Mount(r, Services{...}, failures, oas.Observe(hooks))` once; it returns an error when a service is missing |
| `hooks *Hooks` | `hooks *oas.Hooks`, the same 24 fields |
| `<Tag>Handler` with a nil service fails on the first request | `<Tag>Handler` still exists and panics at start |
| a spec moves to new code one handler at a time | `Mount(..., oas.Skip("Loans"))` leaves the Loans routes to the v1 `LoansHandler` on the same router |
| `SecuritySchemas` is generated for every spec | only when the spec declares security schemes |

`Mount` accepts any router with `Method(method, pattern string, h http.Handler)`;
`chi.Router` has it. Other options: `oas.Wrap` adds middleware per operation,
`oas.RouteBy` picks a router per operation, `oas.BodyLimit` sets the
largest request body, `oas.BodyDepth` the deepest JSON or XML body.

## Failures

These defaults are new. `-compat` and `<Tag>Handler` keep the v1 behaviour:
bad requests reach the service, and `x-audience` is optional.

- Every operation has an audience: `x-audience` on the operation, on its
  path for the operations of the path, or on `info` for the whole spec. The values are those of rule #219 of the
  Zalando RESTful API Guidelines. Generation stops when an operation has
  none, or an unknown one.
- A request that fails parsing or security does not reach the service.
  `Mount` answers it with the first declared status of its class: 400 or
  422 for a parse failure, 401 for a security failure, then `default`. When
  the operation declares none of them, the client gets the first status of
  the class, 400 or 401, without a body, and the observer an
  `EventUndeclared` event. `oas.PassBadRequests("GetItems")` passes the
  bad requests of one operation to the service, as v1 did; without names it
  passes all of them. `Mount` fails when it would pass the bad requests of
  an operation with steps, as the steps do not run on them, see below.
- A service returns an error with `req.Fail(err)`. The classifier of the
  service, set once with `oas.Classify`, tells the class of the error, and
  the class picks the status in the same way. An error that the classifier
  does not know is `oas.Internal`, 500. The classes are `Internal` 500,
  `Invalid` 400 or 422, `Unauthorized` 401, `Forbidden` 403, `NotFound`
  404, `Conflict` 409, `TooMany` 429, `Unavailable` 503 and `Timeout` 408
  or 504; `Respond` may set any other status.
- The service decides what a failure shows. `Failures` is the third
  argument of `Mount`, so a service that forgets it does not compile:

  ```go
  Respond(ctx context.Context, op oas.Operation, fs []oas.Failure) oas.Failure
  Problem(ctx context.Context, op oas.Operation, f oas.Failure) Problem
  ```

  - `Respond` gets every failure of the request in order and returns the
    one the client gets. It fills `Message` and may clear `Field`; the mux
    fills neither. `In` and `Field` locate a value that failed: the
    parameter, or the path of the first field that broke a rule, such as
    `size.width` in the body or `x-tags.0` for an item of a header list.
    It may also change the status to any one from 400 to 599, such as
    404 for a caller who must not learn that the resource exists. A status
    the operation does not declare goes out without a body, and the
    observer gets `EventUndeclared`. A status outside 400-599 is not a
    failure and gives 500.
  - There is one more method per error body type of the spec, not per
    operation. A body type without a method does not compile.
  - `x-audience` is plain data in `op.Audience`. The mux has no rule about
    it; `Respond` may read it, for example to show the cause inside the
    company and the status text outside it.
  - `op.Name` is one of the `Operation<Name>` constants of the package,
    such as `OperationGetBooks`. Compare it with the constant, so a typo
    does not compile.
  - `<Tag>Handler` sends failures without a body and answers with the first
    failure.
- A request whose parameters do not parse still meets its guards, but the
  handler never sees it. So `Respond` can let a bad credential win over a
  bad field, and an outsider learns nothing about the fields. A guard sees
  the zero value of a parameter group that did not pass its schema, and of
  everything after it. A group that passed keeps its values. `Raw()` and
  `RawBody()` still have what was sent.
- The observer always gets the cause in an `EventFailed` event.
- When the response itself cannot go out, the client gets a plain 500
  `internal server error` and `Failures` is not called. This happens when
  the status is not declared or the body does not encode. `Failures` could
  fail in the same way, so the mux does not call it again. The observer
  gets the event with the cause. A panic of the handler goes up to the
  middleware of the service, as in v1.

## Security

Without `-compat`, guards check security. A guard is an ordinary Go type
with one method, written once per security scheme:

```go
Check(ctx context.Context, in In, cred oas.Credential) (Who, error)
```

- `SecuritySchemas` is a struct with one guard for each scheme that an
  operation uses. Its fields have the type `oas.Guard[<Scheme>Input, Who]`.
  `oas.GuardFunc` turns a function into a guard.
- `<Scheme>Input` is what every operation under the scheme gives its guard:
  `Operation()`, `Raw()`, `RawBody()`, and a getter for each parameter that
  all these operations have with the same name and type. A guard that needs
  a parameter that one of them lacks does not compile.
- `Who` is what the guard learns about the caller: the `x-go-type` of the
  security scheme, `string` by default. The service reads it in
  `req.Security.<Scheme>`. The field is `Who` when every requirement branch
  has the scheme, and `*Who` when only some branches have it.
- A guard that also implements `oas.Finisher[Who]` sees the response before
  it goes out: the status and the exact body. It may set the headers that
  the status declares, for example a signature. This works for a failure
  too: a header declared on a 400 or a `default` is open to `Set` on that
  failure. `out.Declares(name)` says whether the status declares the
  header, so one `Finish` serves all statuses. An error turns the response
  into a failure; the finishers that have not run yet see that failure.
- A request without the credentials of any branch gets 401 before parsing.
- An empty requirement `{}` is tried last. A caller with valid credentials
  of another branch is known to the handler; a caller without them, or
  with bad ones, comes in as anonymous, and the field stays nil.
- Guards check the parsed parameters, so the security hooks come after the hooks of the parameters.
  The first branch whose guards all pass lets the request in. A branch
  without all its credentials runs none of its guards, so a guard that
  asks a database is not asked for a branch that fails anyway. The same
  holds for the `CheckFunc` of each scheme with `-compat`; v1 ran the
  check of the first scheme of a branch before it saw that the second one
  was not sent.
- The body is read and decoded only after the guards let the request in.
  So a caller without a good credential cannot make the service read,
  check or decode a large body, and the client of a body with
  `Expect: 100-continue` does not send it at all. A guard or a step that
  calls `RawBody()`, for example to check a signature, reads the body
  itself. v1 checked security before the body too.
- A guard error rejects its branch. A guard marks a refusal with
  `oas.Deny(err)`, 401, or `oas.Forbid(err)`, 403; `errors.Is` still finds
  `err`. Any other error means the guard could not check, such as a store
  that is down: the classifier of `Mount` gives its class, and
  `oas.Internal` when it gives none, so the client is not told to log in
  again. When one branch refuses and another fails, the request fails, as
  the caller might have passed the other branch. A step, a finisher and
  `req.Fail` take the same marks. A request without all the credentials
  of any branch fails with `oas.ErrNoCredentials`, 401, which `Respond`
  can tell from a refused credential. `oas.PassBadRequests` never lets a request
  past a guard.
- `req.SecurityCheckResults` keeps the credentials of the branch that
  passed, as in v1.
- With `x-go-skip-security-check` the guards still run, but a failure
  only goes to the observer, and every `req.Security` field is a pointer.
  `req.SecurityCheckResults` keeps the credentials whose guard passed. v1
  checked nothing then and kept every credential sent, so a handler could
  take a rejected one for a good one; `-compat` still does that.
- `security` at the root of the spec applies to every operation without its
  own `security`. `security: []` marks an operation as open. Generation
  stops when an `external-partner` or `external-public` operation has no
  security at all, so an open external operation is always a decision.
- `oauth2` and `openIdConnect` schemes read a bearer token from
  `Authorization`. A scheme must ask for the same scopes in every branch of
  an operation; the guard gets them in `cred.Scopes`.
- A scope must be one the scheme declares, so a typo stops generation and
  does not turn into a denial at run time. An `oauth2` scheme declares the
  scopes of its flows. Any scheme may list them in `x-scopes`, such as
  `x-scopes: [shelves:read, shelves:write]` on a bearer scheme. A scheme
  that declares no scopes takes any.

`-compat` keeps the v1 interface: one method per scheme on
`SecuritySchemas`, a check before parsing, and no root `security`.

## Steps

New in v2. A step is code of the service that runs around the handler, such
as a lock, a cache or an audit line. The spec says where it runs; the
service writes it once.

```yaml
x-go-steps:            # every operation runs these
  - Trail
paths:
  /shelves/{shelf}:
    put:
      x-go-steps:
        - Hold: [shelves]  # arguments of the step on this operation
  /books/{id}:
    get:
      x-go-steps:
        - Trail: false     # this operation does not run Trail
        - Cache
components:
  x-go-steps:
    Trail: {}
    Hold: {x-go-type: string}
    Cache: {at: beforeSecurity, x-go-type: string}
```

```go
Before(ctx context.Context, in In, args []string) (R, error)
```

- `Steps` is a struct with one field for each declared step that an
  operation lists. Its fields have the type `oas.Step[<Step>StepInput, R]`.
  `oas.StepFunc` turns a function into a step. `Mount` refuses a nil step
  that an operation runs; `<Tag>Handler` refuses only the steps and the
  guards of its own operations.
- `R` is the `x-go-type` of the step, `struct{}` by default. The handler
  reads it in `req.Steps.<Step>`.
- `<Step>StepInput` is what every operation with the step gives it: the
  getters a guard input has. A step at `afterSecurity`, the default, also
  gets `Security<Scheme>() (Who, bool)` for each scheme that all these
  operations have. A step at `beforeSecurity` runs on the parsed parameters
  before the guards and before the body is read, so it has no such
  getters. A step that needs what one
  of its operations lacks does not compile.
- The input of a step also has `Step<Other>() R` for each step with a
  result that runs before it on every operation it is on. The steps at
  `beforeSecurity` run first, then the others, each in the order of the
  list. A step that reads a step which runs later on one of its
  operations does not compile.
- Steps run in the order of the list: the steps of the spec root, then the
  steps of the operation. `Before` ends in one of three ways:
  - `return r, nil`: the request goes on.
  - `return zero, err`: the request fails. The classifier of `Mount` gives
    the class, `oas.Internal` when it gives none. The observer gets
    `EventStepFailed` with the name of the step in `Field`.
  - `return zero, oas.Answer(status, header, body)`: the step answers
    instead of the handler. The status, the headers and the `Content-Type`
    must be ones the operation declares, otherwise the client gets 500.
    An answer at `beforeSecurity` goes out without the guards: a request
    with any value in the credential slot, also a wrong one, gets it. So
    use that point only for data that anyone may see.
- A step that also implements `oas.Finisher[R]` sees the response, as a
  guard does. `Finish` runs once for each `Before` that passed, the last
  step first. It runs on failures too, and also when the response is a
  plain 500 or the handler panics; then it can only clean up.
- A request that does not parse runs no steps. So `Mount` fails when
  `oas.PassBadRequests` names an operation with steps, or names none and
  the spec has one: the handler would get the bad request without its
  steps, such as a check of access. `<Tag>Handler` passes bad requests to
  the operations of its tag without steps only. A request that a guard
  rejects runs no `afterSecurity` steps.
- Generation stops when an operation lists a step that `components`
  does not declare, lists a step twice, or turns off with `false` a step
  that the spec root does not list. Steps need typed security, so they do
  not work with `-compat`.

## Idempotency

New in v2. A group of `x-go-idempotency` keeps the response of a request
under its key. A retry with the same key gets the kept response, and the
handler does not run again.

```yaml
paths:
  /loans:
    post:
      x-go-idempotency: Loans          # busy 409, mismatch 422
  /renewals:
    post:
      x-go-idempotency: {name: Loans, busy: 429, mismatch: 400}
```

- The group is a ready step. It runs after all `x-go-steps`, right before
  the handler. The service gives it in `Steps.<Group>`, a field of type
  `oas.Idempotency[<Group>StepInput]`. The input has the same getters as
  the input of a step at `afterSecurity`.
- `oas.Idempotency` is a set of callbacks (Strategy):
  - `Key` names the request: `oas.IdempotencyKey{Scope, Key}`. Scope is
    whose key it is, such as the caller. An empty `Key` turns the group off
    for this request. Required. On an operation with security an empty
    `Scope` fails the request with 500 and `EventStepFailed`, as two
    callers with the same key would share a response. A service whose keys
    are unique across callers sets a constant `Scope`.
  - `Store` keeps the responses (Repository): `Lock`, `Get` and `Put`. The
    store decides how long it keeps them. Required.
  - `Same` is the fingerprint of the request. By default it is SHA-256 of
    the operation name, the path with the query, and the body. So the same
    key on another operation or another path is a mismatch too. Header
    parameters are not part of it: when a header changes what the request
    does, set `Same` and add that header from `In`.
  - `Busy` runs while another request holds the key. It may wait and return
    true to try again. By default the request gets the busy status at once.
  - `Keep` decides whether to keep a response. By default it keeps every
    response after the handler started, even when the client went away or
    the handler panicked. So a retry never runs the handler twice.
  `Mount` refuses a group without `Key` or `Store`.
- The same key with another fingerprint gets the mismatch status with
  `oas.ErrMismatch`. A key that another request holds gets the busy status
  with `oas.ErrBusy`. The failure strategy sees these errors and builds the
  body, as for any other failure. Defaults are those of the IETF
  Idempotency-Key draft: busy 409, mismatch 422.
- A kept response has the status, the `Content-Type`, the headers the
  status declares and the body. The finishers of the guards and the steps
  see a replay as any other response, so they sign it again.
- A failure to keep a response does not change it: the client gets what the
  handler returned, and the observer gets `EventStepFailed` with the group
  name in `Field`. The next request with the key runs the handler again.
- Rejections before the group run nothing in it, so they are not kept: a
  request that does not parse, a guard that says no, a step that fails.
- Generation stops when the group name is not an exported Go name, a status
  is not from 400 to 599, the operation declares neither the status nor
  `default`, or the name is also a step. The group needs typed security, so
  it does not work with `-compat`.

## Spec by audience

New in v2. `SpecFor(a oas.Audience, show func(ext string) bool)` returns a
handler that serves the spec a reader of that audience may see. `Spec`
stays as it was: the whole spec with every extension.

```go
r.Get("/openapi.json", api.SpecFor(oas.ExternalPartner, nil))
r.Get("/internal/openapi.json", api.SpecFor(oas.CompanyInternal, func(ext string) bool {
	return ext == "x-rate-limit"
}))
```

- A reader sees the operations whose `x-audience` is the same as theirs or
  wider. Wider means more public: `component-internal`,
  `business-unit-internal`, `company-internal`, `external-partner`,
  `external-public`. So a partner sees the partner and the public
  operations. A company team sees all operations except the
  `business-unit-internal` and `component-internal` ones.
- The served spec has no `x-go-*`, `x-log`, `x-trace` and `x-audience`. The
  generator reads them; a reader does not need them. Other extensions are
  gone too, unless `show` lets them through; `nil` shows none. A key that
  is a name stays: a property or a header called `x-trace` is not an
  extension. So do examples and defaults.
- Components that the kept operations do not reach are gone: schemas,
  responses, parameters, security schemes and the rest. So are the tags no
  kept operation has, and paths without operations.
- The specs are built at generation time. Audiences with the same spec
  share one copy. `SpecFor` applies `show` once, when it is called. An
  audience that is not one of the `oas` constants panics in `SpecFor`, at
  start.
- `-compat` does not generate `SpecFor`.

## Logs and traces

New in v2. Nothing goes to logs or spans unless the spec marks it.

```yaml
x-log:                        # the whole spec
  fields:
    header.x-request-id: {value: true}
...
    email:                    # a schema property
      type: string
      x-log: {value: {mask: 2}, length: true}
      x-trace: {hash: true}
...
    post:                     # an operation
      x-log:
        fields:
          body: {length: true}
          response.body.op: {value: true}
```

- `x-log` and `x-trace` are separate. Each one has its own flags, so a field
  can go to the log, to the span, or to both in different forms.
- A field is a parameter (`path.id`, `query.page`, `header.x-request-id`),
  a field of the request body at any depth (`body.email`), the whole `body`
  or `headers`, `response.headers`, `response.body`, or a field of a
  response body (`response.body.op`).
- A field that is not required and has its zero value goes out as absent:
  an empty string, 0, an empty list, or the zero value of an `x-go-type`,
  such as a uuid of zeros. A request that left the field out sent nothing.
  An optional `x-go-type` field must be of a comparable Go type to be
  logged; any other type does not compile, so log it in the handler.
- Inside an object of an `x-go-type`, at any depth, a field is read by the
  name and type its schema gives. When the Go type names it otherwise, or
  has a method in its place, the generated code does not compile: log that
  value in the handler. A field of an inline object is a field as well.
- On a field of an `x-go-type`, `length` and `{max, mask}` compile when the
  Go type is a string or a byte slice, such as `type Email string` or
  `json.RawMessage`.
- Flags: `value` (`{max, mask}` cut and mask a string), `length`, `count`
  (items of a list, keys of a map), `hash` (the first 8 bytes of SHA-256),
  `present`, and `transform: <name>`. Each flag takes `{key: ...}`. The
  default key is the field name and the flag: `email`, `notesCount`,
  `emailLen` for `length`.
- Marks come from three levels: the root of the spec, the field (a schema
  property or a parameter), and the operation. They merge flag by flag: a
  narrower level adds a flag, or removes it with `false`.
- `x-log` takes `line: every` or `line: final`. `every` puts the value in
  each line logged with the request context, from the handler on. `final`
  puts it in the final line only. Request fields are `every` by default;
  `body`, `headers` and response fields are `final`.
- Generation stops when a path is not a field of the operation, a flag does
  not fit the type of the field, two values share a key, a key is one that
  the log line has itself (`time`, `level`, `msg`, `source`, `op`, `status`,
  `duration`, `class`, `err`), or `value` or `hash` would give away a
  secret: a `format: password` or `writeOnly` field, also behind `allOf`,
  `oneOf` or `anyOf`, the credential of a security scheme, also inside
  the `Cookie` header, or the `Authorization`, `Proxy-Authorization` or
  `Cookie` header, which carry credentials whatever the schemes. `hash` has no key, so anyone who hashes common
  values finds a password or a short code; a transform can use a keyed
  hash instead. Two response bodies may use one key: a response has one body.
- A parameter schema that is an `allOf` of one `$ref` and words becomes the
  referenced schema, as in v1. So do the items of a list parameter, and,
  without `-compat`, a response header and its items. Its own `x-log` and
  `x-trace` would be lost, so generation stops: put them on the parameter.
- A transform is a method of the generated `Transforms` interface. The
  service sets `Services.Transforms`, so a missing transform does not
  compile. `<Tag>Handler` takes it as its last argument.

The runtime needs no logging or tracing library:

- `oas.LogHandler(h)` wraps a `slog.Handler` and adds the `every` values to
  each line. `oas.LogFields(ctx)` gives them to an adapter for another
  logger.
- `oas.Observe(oas.LogDone(logger))` writes one final line per request: the
  operation, the status on the wire, the duration, the class and cause of a
  failure, and the marked values. The raw `body` and `headers` go out even
  when the request does not parse.
- The cause of a parameter that does not convert has no value of the
  parameter, so a credential or a value that `x-log` masks does not reach
  the line: `strconv.Atoi: invalid syntax`, or the text of the converter
  with the value cut out as `...`. `errors.Unwrap` gives the cause as the
  converter returned it. `-compat` keeps the text of v1.
- The same holds for a body that does not decode, where a field may be
  `writeOnly`: the texts of `encoding/json`, `strconv` and `time` lose the
  value, as in `json: cannot unmarshal number into Go struct field
  Locker.code of type int`. A decoder of an `x-go-type` of your own keeps
  its text, so keep values out of it.
- `oas.Trace(tracer)` starts a span per request. `oas.Tracer` and `oas.Span`
  are two small interfaces for an adapter. The span name is the method and
  the pattern, never the values of the path. The span ends with the
  `EventDone` event.

## Behaviour that changed

These are fixes. Each case either did not compile or did not work in v1.
`-compat` keeps them, because no working v1 code depends on the old
behaviour.

- Two properties or parameters that get one Go field, such as `ID` and
  `id`, stop generation, and so does a name that gives no exported Go name,
  such as `3d`, or the name of a method of the type, `validate`. v1 wrote
  code that did not compile; a property with an empty name became an
  embedded field `string`.
- Any other two parts of the spec that give one Go name stop generation
  before a file is written, and the error names the Go name. The enum
  value `small` of `Size` and a schema `SizeSmall` both give `SizeSmall`;
  a query parameter `get-limit` gives the field `GetLimit`, which is also
  the getter of the parameter `limit`. v1 wrote code that did not compile.
- A request body with several content types: v1 registered one handler per
  content type on the same route, and the last one won. v2 picks the
  operation by the request `Content-Type`: the most specific type that
  accepts it, so `application/json` wins over `application/*` and `*/*`.
  The last one is the fallback.
  Without `-compat` the body must still have the type of that operation,
  see "Stricter checks".
- A string parameter with a `format` other than `uuid`,
  `iso4217-currency-code` or `iso3166-alpha-2`: v1 parsed it and left the
  field empty. v2 fills the field.
- An `apiKey` security scheme `in: query` works.
- With `-compat`, an operation without its own `security` stops generation
  when the spec has root `security`. v1 did not apply the root security, so
  such an operation was open to anyone. Declare security on the operation,
  `security: []` for an open one, or generate without `-compat`, which
  applies the root security.
- A parameter whose `x-go-type` is a `~string` type compiles without
  `x-go-type-string-parse`. So does an `integer` parameter whose
  `x-go-type` is an integer type, such as `time.Duration`, a `string`
  parameter with an `enum` and an `x-go-type`, and a list parameter with
  an `x-go-type` on the list. v1 wrote code that did not compile for them.
- The generated code does not check the `enum` of a schema with
  `x-go-type`: the type has no constants, and its own `Validate` checks
  the value.
- An optional query parameter with an enum `$ref` compiles.
- A parameter with an inline enum gets its own type `<Op><In><Param>Enum`.
- An object written in place inside a schema or a body gets its own type:
  the parent type and the property, such as `ParcelSize`; `Item` is added
  for a list item and `Value` for a map value, such as `ParcelSizesItem`.
  v1 named a type that it did not declare, so the code did not compile.
  A generated name that another type already has stops generation.
- An enum written in place gets its own type too, where v1 named a type
  that it did not declare: a list item or a map value, such as
  `ParcelTagsItem`; the item of a list parameter, `<Op><In><Param>Item`; a
  response header, `<Op><Status>Headers<Header>`; and a body, under the
  name of the body type. The enum of a property of such a body is
  `<Body><Property>Enum`. v1 put the content type in that name, so the
  field had a type that was not declared.
- Enum values must be strings, and each value must give a constant name
  of its own: `by-air` and `by_air` both give `ByAir`. Other values stop
  generation; v1 stopped with a panic, or wrote code that did not compile.
  A `null` value is allowed and gets no constant.
- A parameter with an enum of `format: iso4217-currency-code`,
  `iso3166-alpha-2` or `iso3166-alpha-3` compiles. v1 named a type that it
  did not declare.
- A parameter of `format: iso3166-alpha-3` is read and must be a country
  code, as one of `iso3166-alpha-2` must. v1 left the field empty.
- A nullable enum, with `nullable: true` or `null` among its values,
  accepts JSON `null` and keeps its zero value, as other types do. v1
  turned `null` away for every enum. Its zero value goes out as `null`,
  unless `""` is one of its values; v1 wrote `""`, which is not a value,
  and a required property could not leave it out.
- A required property that is `nullable` accepts JSON `null`; only a
  missing key is an error. With `x-go-pointer` the field is nil on `null`.
  Without it the field keeps its zero value, and the zero must pass the
  rules of the property: a `minLength`, `minimum`, `minItems`, `pattern`
  or checked `format` such as `date-time` still turns `null` away, so use
  `x-go-pointer` where `null` and the zero differ. v1 answered `null` with
  "is required".
- A `null` where the schema is not `nullable`, in an optional property, an
  item of a list, a value of a map or a whole body, is read as the zero of
  the type, as encoding/json reads it, and the zero must pass the rules.
  Only a required property turns it away as missing. So the service never
  gets a value that the rules would not let in.
- An `allOf` of objects, such as a `$ref` and an object in place, gives one
  type with the properties, the required names and the rules of all parts.
  v1 did not declare the type, so the code did not compile. A part that
  only describes is left out, and an `allOf` of one `$ref` keeps the type
  of the `$ref`, as before. A property in two parts is one property: when
  one part only describes it or both give it the same rules, it keeps
  those rules, and two objects give one object with the properties of
  both. `writeOnly`, the `xml` name and extensions such as `x-log` stay
  from both parts, so a secret stays a secret for the logs. The parts may
  come in any order, and one part may extend another. Any other `allOf`
  stops generation, in a parameter too: a part that is not an object, such
  as a string with a `maxLength`, a property with other rules in two parts,
  parts that refer to each other, or `allOf` beside `oneOf`, `anyOf` or
  `additionalProperties`. v1 took the type of the first `$ref` and lost
  the rules of the other parts. The served spec keeps the `allOf` as
  written.
- An operation that names one security scheme in several branches of its
  `security`, such as `[{token: [read]}, {token: [read], key: []}]`,
  compiles. v1 put the scheme twice in one map, so the code did not
  compile. With `-compat`, whose guards get no scopes, a scheme with other
  scopes in another branch has none in `Scopes`.
- An `http` security scheme is read by its own name, in any case:
  `scheme: Bearer` reads a bearer token, and `digest` or `negotiate` read
  their own credentials. v1 knew only `bearer` in lower case and read any
  other scheme as basic, so a request with a valid token got 401.
- With `-compat`, an `application/octet-stream` body whose schema is not a
  string, such as an object, is `[]byte` in the request and in the
  response, read and written as it is. v1 gave the body the type of the
  schema and put bytes in it, so a named type did not compile.
- An `integer` bound beyond int64, such as `maximum: 9223372036854776000`,
  gives the same rule on every CPU: such a maximum lets every value in,
  and such a minimum lets none in. v1 turned the bound into an `int` in a
  way that differs by CPU: on amd64 that maximum became
  -9223372036854775808, so every request got 400.
- A parameter `in: path` whose `{name}` the path does not have, and a path
  with one `{name}` twice, stop generation. v1 wrote an operation that
  turned every request away as bad, or one that chi refused to mount.
- A parameter that is an object, a list of objects or lists, or a value
  without a type stops generation, whatever its style, `deepObject`
  included. v1 wrote code that did not compile.
- A parameter or a response header described with `content` instead of
  `schema` stops generation. v1 stopped with a panic.
- A response header that is a list goes out as its items joined by commas,
  the simple style of OpenAPI. v1 sent an empty value.
- A content without a schema gets the schema of its type: a string for
  `text/*` and XML, bytes for binary types, any value for JSON. v1 stopped
  with a panic.
- A request body that is a list, a string or another type without fields is
  checked against its schema: `maxLength`, `pattern`, the item rules. v1
  called a `Validate` method that such a type does not have, so the code
  did not compile.
- A path parameter reaches the service decoded. chi gives it still
  encoded when the client encodes a character that the decoded path
  cannot tell apart, such as `%2F` for `/`, and v1 passed it on as it
  was: the service got `a%2Fb`, a pattern that does not allow `/` let it
  through, and `abc%2D1`, which is `abc-1`, failed a pattern that allows
  `-`. The items of a path list are split before they are decoded, so an
  encoded comma stays in its item.
- A property with `x-go-pointer` compiles when it is required, or when it
  has a length, a `pattern` or `x-go-string-trimmable`; so does an optional
  property of `format: byte` with a length or a pattern. A required pointer
  fails when it is missing or `null`.
- A schema that holds itself by value, directly or through other schemas,
  such as `parent` of a `Node` that is a `Node`, compiles: the property
  that closes the loop is a pointer, `Parent *Node`, as with
  `x-go-pointer`. v1 wrote a type that held itself, which Go rejects. A
  list or a map breaks the loop already and stays as it is. The served spec
  stays as written.
- A property of `format: uuid` does not check its `minLength`, `maxLength`
  or `pattern`. v1 counted the 16 bytes of the UUID, not its text, and its
  pattern never matched, so every request failed. The parser of the UUID
  checks its form. It is github.com/google/uuid, which also takes the 32
  digits without dashes, the form with `urn:uuid:` and the form in
  braces. The service gets the same UUID from each, and a response always
  writes the form with dashes.
- `x-go-string-trimmable` on a value that is not a plain string, such as an
  enum, a list, a `uuid` or a currency code, stops generation. v1 wrote
  code that did not compile.
- When the generated code does not render, the generator writes no file,
  so the previous output stays as it was. v1 left that file empty and the
  files before it new. New files get mode 0644, not 0755.
- A regular expression used by a schema and by a parameter is declared in
  each package that uses it, so separate `-path` and `-componentsPath` compile.
- Parameters of type `array` (in query and header), `boolean`, `number`,
  `string` with `format: date-time`, and parameters with `x-go-pointer`
  compile. A query list reads repeated keys (`ids=1&ids=2`), or
  comma-separated values with `explode: false`; a header list reads
  comma-separated values. The lines of a header are one list, as RFC 9110
  says, and so are the repeats of a query key with `explode: false`; an
  empty one adds no item. A `boolean` parameter takes `true` or `false`
  only; `1`, `t` or `TRUE` are a bad request.
- A parameter that `$ref`s a schema of type `integer`, `number` or
  `boolean`, such as `count: {$ref: Count}`, compiles and keeps the type of
  the schema. `x-go-pointer` on such a schema makes the fields that use it
  pointers, `Shelved *Shelved`; the type itself stays `type Shelved bool`.
  v1 wrote `type Shelved *bool`, which no field could use.
- Service code gets copies of what other code also reads: `Operation()`,
  `Event.Op`, the operation of `Wrap`, `RouteBy` and the failure strategy,
  `Credential.Scopes`, `RawBody()`, and the getters of the inputs that
  return a slice or a map. A change to a copy changes nothing for the
  route, the handler or the next request. `Who` and the results of steps
  are copied as values; the slices and maps inside them stay shared.
  `Raw()` is a new copy of the request on each call, with a body that
  reads from the start. A finisher gets its own copy of the status and
  the body; only `Set` changes the response.

## Stricter checks

These change what the server accepts and sends. `-compat` turns them off,
unless the item says otherwise.

- The spec must pass the OpenAPI validation of kin-openapi; examples,
  defaults and patterns are left to the checks below. v1 did not validate
  the spec, and kin-openapi keeps a key that OpenAPI does not have as an
  extension, so the rule was lost without a word: `security` on a path
  item, or `securty`, left the operation open, and `const` did not check
  anything. Such a key now stops generation, and so does a keyword beside
  a `$ref`, which OpenAPI 3.0 ignores; a `description` or a `summary` there
  passes. Put `security` on the operation or at the root.
- Only OpenAPI 3.0 is read. 3.1 reads `exclusiveMinimum`, `nullable` and
  the keywords beside a `$ref` in another way, and v1 read it as 3.0.
- A `$ref` into another file, such as `shared.yaml#/types/time`, or a
  `#/types/time` written inside that file, takes the component of the spec
  that it means, with the Go type and the rules of that component: the one
  that is a `$ref` to the same place, else the one of the same name and
  type. v1 named its Go type by the last segment of the `$ref` and took the
  rules from the file, so a `time` of the file was the `time.Time` of the
  component `Time` but was checked as a string, and a `$ref` to a type
  that the spec has under another name did not compile. A `$ref` with no
  such component stops generation, unless its schema has `x-go-type`. A
  component that is itself such a `$ref` is declared from its schema.
- An `x-go-*` extension other than `x-go-omitempty`, and `x-log` or
  `x-trace`, written beside a `$ref` stops generation. OpenAPI ignores
  what stands beside a `$ref`, and so did v1, so the mark was lost: a field
  meant to be a pointer was a value, and a field meant to skip its checks
  was checked. Write `allOf: [{$ref: ...}]` and put the extension beside
  the `allOf`.
- A body is read and written by the kind of its content type. v1 knew only
  `application/xml` and `application/octet-stream` by their exact names and
  used JSON for the rest.
  - JSON: `application/json`, `text/json`, a `+json` suffix such as
    `application/problem+json`, and `*/*`.
  - XML: `application/xml`, `text/xml` and a `+xml` suffix. An element
    has the `xml.name` of its schema, also from a part of an `allOf` that
    only describes, else the name of the property; `xml.attribute` and
    `xml.wrapped` work. A type with `xml.name` checks
    the name of the root element; a type without it writes its Go name and
    reads any root. Without `-compat` an inline body that merges one `$ref`
    with more, such as `allOf: [$ref: Line]` beside `required: [unit]`, has
    the root element of that `$ref`: its `xml.name`, else its Go name. It
    checks that name, as a type with `xml.name` does, also where a body of
    the `$ref` alone reads any root. v1 wrote the name of the body type,
    such as `PostLines200TextXml`.
    A required element is checked, as a required JSON key
    is. An XML body with a string schema goes as it is. Elements go out in
    the order of the property names, see below for the ones that may be
    left out. v1 used the Go field names and did not check required
    elements.
  - An XML body that encoding/xml cannot read back stops generation: a list
    at the root, a map, a list of lists, a value of any type, `oneOf`,
    `anyOf`, and `xml.namespace` or `xml.prefix`.
  - Two properties of one type that take the same XML name stop
    generation, also when they come from two parts of an `allOf`, and so
    does an element with the name of the wrapper of a list. encoding/xml
    fails on every value of such a type. v1 generated it, and every body of
    the type failed.
  - Text (`text/plain`, `text/csv`, ...) and binary types (`image/png`,
    `application/pdf`, ...) go in and out as they are. v1 wrote a
    `text/plain` string with JSON quotes and a PNG as a base64 JSON string.
    The schema of such a body must be a string.
  - Form and multipart bodies stop generation: v1 decoded them as JSON, so
    every real request failed.
  - A response declared as `*/*` goes out with the type of its body,
    `application/json`, not with `*/*`.

- A property goes on the wire by its name in the spec. v1 lowered the first
  letter: `ID` went out as `id` and `CallbackURL` as `callbackURL`.
  Requests in the old form still decode, because encoding/json matches keys
  without regard to case; responses and the keys of validation errors
  change. The error of a header parameter names the header as the spec
  does. A name that encoding/json cannot use as a key, such as one with a
  comma or a quote, stops generation.
- A header parameter named `Accept`, `Content-Type` or `Authorization` is
  read and checked as any other parameter, as in v1, although OpenAPI
  says to ignore it: the spec asks for it on purpose, and the handler may
  read its field. Telemetry treats `Authorization` as a credential.

- A request body must come with a content type that the operation declares.
  A body of another type, or a body without `Content-Type`, gets 400.
  Parameters such as `charset` do not matter; `*/*` or `image/*` in the
  spec accept any type that matches. A range that is read as JSON, such as
  `*/*` or `application/*` with an object schema, takes JSON types only,
  such as `application/json` or `application/merge-patch+json`; with a
  string schema the body is read as it is and any type goes. v1 read any
  body as the declared type.
  A page on another site can send a form or a plain-text body without a
  CORS preflight, so it could call a JSON operation with the cookies of the
  user. With `-compat` this stays open: protect such routes in another way,
  for example with a CSRF token.
- An optional request body that the client does not send stays zero, and
  its schema is not checked. v1 answered 400, because it could not decode
  the empty body. A required JSON body that is empty fails with "request
  body is required".
- A JSON or XML request body with data after its value fails as a bad
  request: `{"a":1}{"a":2}` or `{"a":1} x`. Spaces may follow, and in XML
  also comments and processing instructions. v1 read the first value and
  dropped the rest, so a proxy that reads the whole text could see another
  request than the service.
- A request body is read up to 10 MiB, also with `-compat`. A larger body
  fails as a bad request. `oas.BodyLimit(n)` sets another limit, and `0`
  turns it off. v1 read a body of any size into memory.
- A JSON request body may nest objects and arrays 64 levels deep, and an
  XML one elements, also with `-compat`. A deeper body fails as a bad
  request before it is decoded. `oas.BodyDepth(n)` sets another limit,
  and `0` turns it off. The decoder of a type that holds itself, such as a
  tree, reads the rest of a JSON body again at each level, and the check
  of `uniqueItems`, or of the `required` keys of a map, encodes the whole
  list or map again at each level. So without a limit one deep body can
  hold a CPU for minutes.
- Within that depth a large body nested deep still costs work per level.
  So a JSON or XML body also fails before it is decoded when its bytes,
  each counted once for every object or element around it, come to more
  than 8 times the body limit. A flat body of the full limit passes, and
  so does a body of 1 MiB nested 64 objects deep. The decode of the
  heaviest body that passes costs about three times that of a flat body of
  the same size. With `uniqueItems` on a list of a type that holds itself,
  the heaviest body that passes costs about a second of CPU at the default
  limit. Only a caller that the guards let in can send it. Lower
  `oas.BodyLimit` where that matters.
  `oas.BodyLimit(0)` turns this check off with the size limit.
- A JSON request body in which one object has the same key twice fails as
  a bad request: `{"a":1,"a":2}`, also when one of the keys is written
  with escapes. The same key in two different objects is fine. v1 kept
  the last value, as encoding/json does, while many other readers keep the
  first, so a proxy or a signature check could see another request than
  the service. With `-compat` the last value still wins.
- In the same way an XML request body fails when an element that is not
  a list comes twice in one parent, such as `<qty>9</qty><qty>2</qty>`,
  or an element has an attribute twice. v1 kept the last one. A list may
  repeat its items, and the wrapper of a list may still come twice: its
  items join. Elements and attributes match by their local name, as in
  v1: a namespace is not checked. With `-compat` the last one still wins.
- A value of `format: byte` in XML is base64, as in JSON: the element
  or attribute `aGk=` holds the bytes `hi`, and a value that is not
  base64 fails as a bad request. Whitespace in it is skipped, as XML
  Schema does, so a value split into lines reads. Without `-compat` such
  a value has the type `oas.Base64` in a spec with XML; it is a `[]byte`
  that encoding/xml reads and writes as base64, and JSON reads and writes
  it as any `[]byte`. v1 read and wrote the text as it is, so `aGk=` held
  the four bytes of the text, and a value of other bytes went out broken.

- An optional property leaves a zero value that its schema does not allow off the wire:
  `null` for a nil list, map, pointer or value of any type, unless the
  schema is `nullable`; `""` for an enum without `""` and for a string
  whose `minLength` or `pattern` rejects it; `0` for a number whose
  bounds reject zero. The field gets `omitzero` in its JSON tag and
  `omitempty` in its XML tag. v1 sent these values, and a client that
  checks the spec rejects them. Other zeros, such as `""` for a plain
  string or `0` for a plain number, are values and still go out.
  encoding/xml writes an object and the wrapper element of a list despite
  `omitempty`, so the generated `MarshalXML` leaves them out as the JSON
  does: a zero object, a nil list, and with `x-go-omitempty` an empty
  list. Such an element goes after the other elements. v1 wrote an empty
  element, such as `<author><name></name></author>` for an absent author.

- A required property that is a list, a map or `format: byte` and is not
  `nullable` goes out as `[]`, `{}` or `""` while its field is nil: the
  generated `MarshalJSON` fills it. v1 sent `null`, which is not a value
  of such a schema. A `nullable` property, a property with `x-go-type` or
  `x-go-pointer`, and an optional one are written as before. A JSON
  response body with such a schema goes out the same way: its reply
  variable comes wrapped in `oas.NotNull`, so `Body(nil)` sends `[]` or
  `{}`. The free response of `x-go-generics` sends what it gets.

- A handler cannot end a request with a `1xx` status: net/http sends a
  `1xx` before the response and then `200`, and `101` needs the
  connection, which a handler does not get. A `1xx` response in the spec
  stops generation. `Status` of a `default` or free response with a `1xx`
  gives the client 500 and the observer `EventUndeclared`. `-compat`
  generates a `1xx` response as v1 did.

- A `204` or `304` response has no body in HTTP: net/http drops it.
  The content such a status declares is left out, so its reply variable is
  a plain response with no `Body` step and no `Content-Type`. v1 gave it a
  body that never went out and a `Content-Type` on `204`. The served spec
  keeps the content. With `-compat` the reply is as in v1. A `default` or
  free response with `204` or `304` goes out without its body and without
  `Content-Type`, in both modes.

- A response header is a string, a number, a boolean or a list of them;
  another schema, such as an object, stops generation. v1 sent an empty
  value. A header with `x-go-pointer` is not sent while it is nil, and an
  optional header is not sent while it is zero when it has
  `x-go-omitempty` or a schema that rejects zero, such as an enum without
  `""` or `minItems: 1`. v1 sent an empty value. Other zeros go out as in
  v1: an optional integer at `0` sends `0`. A header that is not sent is
  still declared, so a finisher may set it.

- The free response `<Op>Custom` of x-go-generics may send only what the
  operation declares: the status, the headers of that status and one of its
  content types. A cookie needs `Set-Cookie` among the headers of the
  status. A content type matches a declared one as a request body does:
  without parameters such as `charset`, in any case, and within a range
  such as `text/*`. A response without a body sends no `Content-Type`.
  Anything else gives the client 500 and the observer
  `EventUndeclared`. With `-compat` the response goes out as in v1; the
  observer still gets `EventUndeclared`, the v1 hooks do not. A free
  response without `Status` gives 500 and `EventUndeclared` in both
  modes; v1 panicked on the status 0.

- Without `-compat` the request check parses the text of a string of
  `format: date` (`2006-01-02`), `date-time` (RFC 3339), `email` (an
  address without a display name) and `uri` (an absolute URI). The value
  stays a string. A required value fails at `""`, and an optional property
  or response header at `""` is left out of the response. v1 took any text.
  Other formats, such as `hostname`, are not checked, and a format with
  `x-go-type` is left to that type. `date-time` is read as `time.Parse`
  reads `time.RFC3339`, so the handler can parse every value that passes:
  `T` and `Z` in upper case and no leap second, which RFC 3339 also allows.
  A `default` of such a format that fails the check stops generation, as
  the default of an absent value would fail every request.

- `pattern` is checked, as `x-go-regex` is. v1 ignored it. When both are
  set, `x-go-regex` wins. A regular expression that Go cannot compile stops
  generation, also with `-compat`; v1 compiled it at start and panicked.
  An optional parameter that is not sent, or sent empty, is not matched:
  v1 matched `""` against `x-go-regex`, so such a request failed. A
  parameter is matched after its length, by the `Validate` of its group,
  so a long value fails on its length and no regex reads it. The error is
  `isbn: must be in a valid format`; v1 matched while parsing, before the
  length, and said `isbn not matched by the '...' regex`.
- A failed rule of a parameter names the parameter as the spec does:
  `page: cannot be blank`. v1 named a query, path or cookie parameter by
  its Go field, `Page`, which the client does not know. Every field of a
  parameter struct has a `json` tag with the name of the parameter.
- A required string, a list item and a sent `x-go-pointer` value fail at
  `""` when `pattern` or `x-go-regex` does not match `""`. v1 skipped the
  match for `""`, so `""` passed `^[A-Z]{3}$`.
- Every item of a list is checked against the item schema: length, bounds,
  `pattern`, nested lists. An empty item fails when the item bounds do not
  allow it, for example `0` with `minimum: 1`.
- A nested object is checked against its schema: an object property, and
  each object in a list or a map, at any depth. v1 checked only the fields
  of the top object. An optional object without `x-go-pointer` whose fields
  are all zero counts as absent and is not checked, as an optional number
  at `0` is.
- A schema without a type is an object when it has rules of an object
  only (`properties`, `required`, `additionalProperties`, `minProperties`,
  `maxProperties`), and a list when it has rules of a list only (`items`,
  `minItems`, `maxItems`, `uniqueItems`), so its rules are checked. A
  bound of a number, a rule of a string or a `format` without a type, or
  rules of two types, stop generation. v1 gave such a property the type
  `any` and checked none of its rules. An enum without a type is a string
  enum, as before.
- An object written in place with both `properties` and
  `additionalProperties` is a struct of its properties, as one under
  `components` is. v1 made it a map of the `additionalProperties` type, so
  a valid object could fail to decode and its properties were not checked.
- An optional property with `x-go-pointer` that comes with a zero its
  bounds do not allow fails: `""` with `minLength: 1`, `0` with
  `minimum: 1`. v1 let such a number through as "not set".
- `minLength` and `maxLength` of `format: byte` count the characters of the
  base64 text, as the spec says. v1 counted the decoded bytes, so
  `minLength: 8` turned away 6 bytes, which are 8 characters. A `pattern`
  on `format: byte` stops generation: the value holds the decoded bytes,
  and v1 matched them, not the text.
- `maxLength: 0` allows only `""`. v1 read it as no limit.
- An enum value is checked in an XML element, an XML attribute, an item of
  an XML list and a text body, as it is in JSON. v1 checked it only in
  JSON, so `<kind>other</kind>` reached the service.
- An enum of `format: iso4217-currency-code`, `iso3166-alpha-2` or
  `iso3166-alpha-3` allows only its values. Its type is the type of
  go-types, which checks only that the code exists, so v1 let every
  currency or country through.
- A required number fails at `0` when its bounds do not allow zero. v1 let it
  through, because the validator treats zero as "not set". So does an
  optional parameter that is sent as `0`, such as `?page=0` with
  `minimum: 1`: the parser knows that it was sent. An optional property of
  the body without `x-go-pointer` still passes at `0`: in the struct, zero
  and "not set" look the same.
- A required parameter fails when it is absent or empty, whatever converts
  it. v1 left that to the converter, so an `x-go-type-string-parse` that
  takes `""`, such as `net/url.PathUnescape`, or a string `x-go-type` with
  an enum let a request without the parameter reach the handler.
  `-compat` keeps v1.
- The extensions that name Go code take names only, also with `-compat`.
  `x-go-type` is `path/to/pkg.Type` or a type of predeclared names such as
  `[]byte`; `x-go-type-string-parse` is `path/to/pkg.Func` or `Func`; the
  `true`/`false` extensions take a boolean. v1 copied the text into the
  generated file as it was, so a spec, or a file it refers to, could put
  any code there. `x-go-map-type` stops generation: v1 never read it. Name
  a Go map type in `x-go-type` instead.
- A property, a list item or a body that is an `allOf` of one `$ref` and
  words, such as a `$ref` with a `description` beside it, has the rules of
  the `$ref`: `maxLength`, `pattern`, the bounds of a number. Its
  `nullable`, `writeOnly`, `xml` and extensions stay. A schema of
  components of that shape is an alias of the type of the `$ref`, such as
  `type PlainCopy = Plain`, so it keeps the `Validate` and the JSON decoder
  of that type. v1 checked none of these rules, and its new type had no
  methods. A rule beside such an `allOf`, such as a `maxLength` or a
  `required` name, is one more part of the `allOf`: objects merge, and
  another type stops generation. v1 lost that rule too.
- The scheme name in the `Authorization` header matches in any case and
  may have more than one space after it, as RFC 9110 says: v1 answered
  `bearer t1` with 401. The service still checks the token.
- A credential sent twice, in two header lines or in two query keys, is no
  credential, also with `-compat`. Readers differ on which value counts:
  Go takes the first, many proxies the last. So a proxy could check one
  token and the service read another. An `apiKey` cookie may still come
  twice, for two paths, and the first one counts, as in v1.
- A header or query parameter that holds one value fails as a bad request
  when it comes more than once: `limit=5&limit=500`, or two `X-Id` lines.
  v1 read the first value. A list parameter still reads all of them. With
  `-compat` the first value still counts.
- A required property with `readOnly: true` is required in responses
  only, as OpenAPI says: a request may leave it off, and its rules hold
  when it is sent. Its field keeps no `omitempty`, so a response always
  has it. A value that a client sends still reaches the service: a
  service that must not take it from a client clears it. v1 turned away a
  request without it. When one part of an `allOf` marks a property
  `readOnly`, it is `readOnly` in the merged type, whichever part comes
  first and also when that part says nothing else about it.
- A property with `writeOnly: true`, such as a password, never goes out in
  a response. The type gets a `MarshalJSON`, and a `MarshalXML` with XML
  bodies, that leave it out. The service still gets it from a request.
  The generated code writes responses only, so these methods leave it out
  everywhere: to write it, marshal a conversion to a type of your own,
  such as `type full Member`. v1 sent it back, so a service that answered
  with the value it got also sent the password.
- `oneOf`, `anyOf` or `not` in a request stops generation: in a parameter,
  in the body, or in any property or item under it. The generated code
  does not check them. The field is a Go `any`, so v1 let a value of any
  shape reach the service. Give such a schema an `x-go-type` of your own
  type that checks the value while it is read, for example in its
  `UnmarshalJSON` or its `Validate`. A response may keep them, and its
  field stays `any`.
- A `discriminator` in a request stops generation too, in the same places.
  It picks the schema of a value by one property, but the value decodes
  into the schema that has the discriminator. So `{"kind":"book"}` reached
  the service without the fields and the rules of the book. Use an
  `x-go-type` here as well. A response may keep it.
- The generated `Validate` of a request calls the `Validate() error` of a
  value whose type `x-go-type` names, in a property, a parameter, a list
  or a map, as it does for a generated type. An optional value that is
  zero is not set, so its `Validate` does not run. A type without the
  method, and a predeclared type such as `bool` or `[]byte`, pass. v1
  called it only when the property had a rule of its own, such as
  `maxLength`, so a request with a value the type turns away reached the
  service. `-compat` keeps v1.
- A list with `uniqueItems: true` turns away a request that has the same
  item twice, also in a parameter or in a list inside a list. Items are
  compared as the service gets them, by the JSON form of the decoded
  value, so two objects with the same fields are the same item. So are two
  items that differ only where the Go type cannot tell them apart: a
  property that is absent or zero, absent or `null`, absent or at its
  default, a key that the type does not have, or two numbers that one
  `float64` holds. The service never gets two items that look the same. A
  list with `x-go-type` is the service's own type and is not checked. v1
  let the repeated item in.
- A number or an integer with `multipleOf` turns away a value that is not
  a multiple of it. The value and the base are divided as the decimals
  they are written as, so `0.3` is a multiple of `0.1`. A `multipleOf` of
  0 or below stops generation. v1 did not read `multipleOf`.
- A map, an object with `additionalProperties` and no `properties`,
  checks `minProperties`, `maxProperties`, the keys of `required` and the
  rules of its values, such as a `maxLength`, also when the map is an item
  of a list or a value of another map. v1 checked none of them.
- A name in `required` that is not a property of an object with
  `properties` stops generation: the struct has no field for it, so a
  request without it passed and no response could have it. v1 dropped the
  name without a word. A part of an `allOf` may name a property of
  another part.
- An object without `properties` and without `additionalProperties`,
  such as `{type: object}`, is a `map[string]interface{}`, as
  `additionalProperties: true` is. v1 made it an `interface{}`, which took
  a string, a number or a list as well, and did not check
  `minProperties` and `maxProperties`. With `additionalProperties: false`
  such an object is the empty map only. With `-compat` it stays an
  `interface{}`.
- An object with `properties` checks the keys of a JSON request.
  A key that names a property in another case, such as `TITLE` for
  `title`, fails as a bad request. v1 took it for the property, as
  encoding/json matches a field in any case, while a proxy or a client
  that reads the spec does not see it. With `-compat` such a key still
  fills the property.
  `additionalProperties: false` turns away a key that is not a property.
  `minProperties` and `maxProperties` count the keys sent; a key with
  `null` counts. v1 dropped the other keys and did not count them. With
  `additionalProperties` of a schema, the other
  keys are still dropped and their values are not checked, as the struct
  has no field for them.
- An `allOf` merges `minProperties` and `maxProperties` of its parts, and
  the merged object allows no other key when a part has
  `additionalProperties: false`. Such a part sees its own properties only,
  so when another part adds a property, no object is valid, and generation
  stops. An XML request body with these keywords stops generation too:
  encoding/xml drops the elements that the type does not have.
- `maxItems: 0` and `maxProperties: 0` allow an empty list or map only:
  v1 read 0 as no limit. A list inside a list checks its `minItems` also
  when it is empty: `[[]]` fails `minItems: 1` of the inner list.
- An `integer` bound that is not whole rounds inward, as the spec means:
  `minimum: 2.5` asks for 3 or more, and `maximum: -2.5` for -3 or less.
  v1 cut the bound toward zero, so it let 2 and -2 in, and an exclusive
  minimum of -2.5 turned away -2.
- An `integer` with `format: int32` keeps to the int32 range. Its Go type
  is still `int`, so v1 let a larger number in, and a service that turned
  it into `int32` got another number. A type from `x-go-type` keeps its
  own range.
- An optional parameter that is not sent, or is sent empty, gets the
  `default` of its schema, as if the client sent it: `default: true`
  comes as `true`, and a list default as its items. A default that does
  not fit the schema, such as `many` for an integer or a value off the
  enum, stops generation. v1 left the field at its zero value, so the
  service could not tell an absent `default: true` from `false`.
- An optional property of a request body that is not sent gets the
  `default` of its schema. A sent value wins, even `0`, `""`, `[]` or
  `null`. This works for a string, a number, a boolean, an enum and a list
  of them. A default of an object, or of a type of its own (`x-go-type`, a
  `uuid`, a currency or country code), is not set. A default that does not
  fit the schema stops generation. v1 left the field at its zero value.
- A parameter is read in its default style: `simple` in a path or a
  header, `form` in a query. Another style stops generation: v1 read
  `matrix`, `label`, `spaceDelimited` and `pipeDelimited` as the default,
  so a list `a|b` came as one item.
- A parameter of `format: byte`, `binary` or `json` stops generation,
  unless `x-go-type-string-parse` names its parser: v1 did not read such a
  parameter at all, so the field stayed empty, even when it was required.
- Without `-compat` a response header of `format: byte`, or a list of
  them, stops generation: the header is written by `cast.ToString`, which
  does not write base64. Drop the format and set the base64 text. v1
  wrote the bytes as they are.
- `x-go-type-string-parse` reads the text of a parameter of any type, so
  a `type: integer` parameter can be a struct in Go. v1 called it for
  `type: string` only and wrote code that did not compile for the others.
- Each `{name}` of a path is declared as a parameter `in: path`, else
  generation stops. v1 gave the service no field for it.
- An integer parameter must be a whole number. v1 read `abc` as `0` and
  `1.5` as `1`, so the handler got a value the client did not send; v2
  answers 400. A number parameter does not accept `NaN` or infinity, also
  with `-compat`: `NaN` passes every bound. Nor does it accept a hex
  float such as `0x1p-1` or digits split by `_`, which strconv reads and
  a proxy that checks the value does not.

## Removed names

The `names` block lists the v1 exported names that v2 does not have, as
regular expressions. The builder types are replaced by the status variables
above; `GetHeader` by the `Header` field. A schema type without required and
`x-go-string-trimmable` properties has no `UnmarshalJSON`: `encoding/json`
decodes it the same way. A name that only changed the case of an
initialism is not listed.

```names
^[A-Za-z0-9]+ResponseBuilder(\.Build)?$
^[A-Za-z0-9]+Request\.GetHeader$
^[A-Za-z0-9]+\.UnmarshalJSON$
```
