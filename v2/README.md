# go-oas3 v2

go-oas3 reads an OpenAPI 3 spec and writes the Go server code for it: routes,
request parsing, input checks and typed responses. You write the handlers.

v2 keeps the shared code in one package, `github.com/mikekonan/go-oas3/v2/oas`,
and lets the compiler check the rest against the spec:

- a handler can return only the statuses, headers and bodies that the spec
  declares for its operation;
- `Mount` does not compile without the failure strategy, and returns an error
  when a service, a guard or a step is missing;
- a spec that the generated code cannot serve correctly stops generation.

Coming from v1? Read [MIGRATION.md](MIGRATION.md). The `-compat` flag keeps
the v1.0.81 behaviour on the wire, and
[`go-oas3 migrate`](MIGRATION.md#go-oas3-migrate) rewrites the v1 response
chains and moved names in your code.

## Install

v2 needs Go 1.27 or newer.

```bash
go install github.com/mikekonan/go-oas3/v2@latest
go-oas3 -swagger-addr api.yaml -package api -path ./api
go mod tidy
```

The generated code imports `oas`, `chi` and `ozzo-validation`, and for some
formats also `go-types`, `uuid` and `cast`. `go mod tidy` adds them.
The checks are written for `ozzo-validation/v4` v4.3.0: its rules decide
which empty values pass, so another version can check a request
differently. Keep that version, or run the tests of the generated code
when you change it.

| Flag | Meaning |
|---|---|
| `-swagger-addr` | the spec: a file or a URL; `swagger.yaml` by default |
| `-package`, `-path` | the package name and the directory of the routes; required. The package is named after the directory, so the directory needs a Go name |
| `-componentsPackage`, `-componentsPath` | where the schema types go; the same as `-package` and `-path` by default |
| `-authorization`, `-a` | `key:value,key:value` headers for a remote spec |
| `-compat` | answer on the wire as v1.0.81 did |
| `-prioritize-x-go-type` | `x-go-type` wins over the schema type |
| `-default-generics` | every operation gets the generic response, see `x-go-generics` |
| `-pass-raw-request` | kept for v1; does nothing |
| `-version` | print the version and exit |

## Example

A spec with one operation:

```yaml
openapi: 3.0.3
info:
  title: library
  version: 1.0.0
  x-audience: company-internal   # who may call the operations
paths:
  /books/{id}:
    get:
      tags: [books]
      parameters:
        - in: path
          name: id
          required: true
          schema: {type: integer, minimum: 1}
      responses:
        "200":
          description: the book
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Book"}
        "400":
          description: a bad id
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Problem"}
        "404":
          description: no such book
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Problem"}
components:
  schemas:
    Book:
      type: object
      required: [id, title]
      properties:
        id: {type: integer}
        title: {type: string, minLength: 1}
    Problem:
      type: object
      required: [error]
      properties:
        error: {type: string}
```

The service:

```go
type (
	books    struct{}
	failures struct{}
)

func (books) GetBooksID(_ context.Context, req api.GetBooksIDRequest) api.GetBooksIDResponse {
	if req.Path.ID != 1 {
		return api.GetBooksID404.Body(api.Problem{Error: "no such book"})
	}

	return api.GetBooksID200.Body(api.Book{ID: 1, Title: "Dune"})
}

// Respond picks the failure the client gets and what it says.
func (failures) Respond(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
	f := fs[0]
	f.Message = http.StatusText(f.Status)

	return f
}

// Problem is the body of a failure whose status has a Problem body.
func (failures) Problem(_ context.Context, _ oas.Operation, f oas.Failure) api.Problem {
	return api.Problem{Error: f.Message}
}

func main() {
	r := chi.NewRouter()
	if err := api.Mount(r, api.Services{Books: books{}}, failures{}); err != nil {
		log.Fatal(err)
	}

	r.Get("/openapi.json", api.SpecFor(oas.CompanyInternal, nil))
	log.Fatal(http.ListenAndServe(":8080", r))
}
```

What the client gets:

| Request | Response |
|---|---|
| `GET /books/1` | 200 `{"id":1,"title":"Dune"}` |
| `GET /books/2` | 404 `{"error":"no such book"}` |
| `GET /books/0` | 400 `{"error":"Bad Request"}`; the id breaks `minimum: 1`, so the handler does not run |

`api.GetBooksID500` does not exist, because the spec does not declare 500.
So a handler that tries to return it does not compile.

## What is generated

| File | Directory | Content |
|---|---|---|
| `routes_gen.go` | `-path` | `Mount`, the services, the requests and responses |
| `components_gen.go` | `-componentsPath` | the schema types with `Validate` |
| `spec_gen.go` | `-path` | `Spec` and `SpecFor` |

| Name | What it is |
|---|---|
| `<Parent><Prop>` | an object written in place inside a schema or a body, such as `ParcelSize`; `Item` is added for a list item and `Value` for a map value |
| `<Tag>Service` | an interface with one method per operation of the tag; the first tag of an operation counts, `Default` when it has none |
| `<Op>Request` | the parsed request: `Path`, `Query`, `Header`, `Body`, and `Security` and `Steps` when the spec has them. `Raw()` is the `*http.Request`, `RawBody()` a copy of the body |
| `<Op>Response` | the only type the method may return |
| `<Op><Status>` | one variable per declared status. It has only the steps that the spec declares for the status: `Headers`, `SetCookie`, `To`, `Body` |
| `oas.Pick(code, <Op>400, <Op>404)` | a status chosen at run time from declared ones |
| `Services` | one field per tag, and `SecuritySchemas`, `Steps` and `Transforms` when the spec needs them |
| `Mount(r, services, failures, opts...)` | registers every operation on any router with `Method(method, pattern, handler)`, such as `chi.Router` |
| `Failures` | the failure strategy: `Respond` and one method per error body type |
| `Spec`, `SpecFor(audience, show)` | handlers that serve the whole spec, or the part one audience may see, with only the extensions `show` lets through |

## Failures

A request that does not parse, or that a guard rejects, does not reach the
handler. `Mount` answers it with the first status the operation declares for
the class: 400 or 422 for a bad request, 401 for a missing credential, then
`default`. A guard refuses with `oas.Deny(err)`, 401, or `oas.Forbid(err)`,
403. A handler fails with `req.Fail(err)`. The classifier set with
`oas.Classify` maps any other error to a class, such as `oas.NotFound`, and
an error it does not know is 500.

The service decides what a failure shows. `Respond` gets every failure of the
request and returns the one the client gets. A method per error body type,
such as `Problem` above, builds the body. A body type without its method does
not compile. More in [MIGRATION.md, Failures](MIGRATION.md#failures).

## Unknown paths and wrong methods

`Mount` registers the paths of the spec as they are written. It does not
read `servers`: a spec served under `https://example.org/v1` registers
`/items`, not `/v1/items`. Mount the router under that prefix, such as
`root.Mount("/v1", r)` with chi.

`Mount` registers the operations of the spec, nothing else. A request to a
path that the spec does not have, or with a method that the path does not
have, never reaches an operation: the router answers it. chi answers 404 with
a plain text body and 405 with an empty body.

To answer them with the error body of the spec, set the two handlers of the
router after `Mount`:

```go
r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
	writeProblem(w, http.StatusNotFound, "no such path")
})
r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if r.Match(chi.NewRouteContext(), m, req.URL.Path) {
			w.Header().Add("Allow", m)
		}
	}

	writeProblem(w, http.StatusMethodNotAllowed, "method not allowed")
})

func writeProblem(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Problem{Error: msg})
}
```

- A 405 must name the allowed methods in `Allow` (RFC 9110). chi sets it only
  in its own handler, so a custom handler sets it itself. The loop asks the
  router which methods match the path. Add `HEAD` or `OPTIONS` to the list if
  the spec uses them.
- These requests have no operation. Hooks, the observer, guards and steps do
  not see them. Log them in a router middleware if you need them.

## Features

Each feature starts in the spec. The service gives the code through a typed
field, and a missing piece is a compile error or a `Mount` error.

| Feature | In the spec | In Go | More |
|---|---|---|---|
| Security | `securitySchemes`, `security` | a guard per scheme in `SecuritySchemas`; the handler reads who called in `req.Security` | [Security](MIGRATION.md#security) |
| Steps | `x-go-steps` | a step in `Steps` runs code around the handler: a lock, a cache, an audit line | [Steps](MIGRATION.md#steps) |
| Idempotency | `x-go-idempotency` | `oas.Idempotency` with your `Key` and `Store`; a retry gets the kept response | [Idempotency](MIGRATION.md#idempotency) |
| Spec by audience | `x-audience` | `SpecFor(oas.ExternalPartner, nil)` serves only what a partner may see | [Spec by audience](MIGRATION.md#spec-by-audience) |
| Logs and traces | `x-log`, `x-trace` | `oas.LogHandler`, `oas.LogDone`, `oas.Trace`; nothing goes out unless the spec marks it | [Logs and traces](MIGRATION.md#logs-and-traces) |
| Middleware | | `oas.Wrap` per operation, `oas.RouteBy` picks a router per operation | [Wiring](MIGRATION.md#wiring) |
| Body size | | `oas.BodyLimit(n)`; the default is 10 MiB. `oas.BodyDepth(n)`; the default is 64 levels | [Stricter checks](MIGRATION.md#stricter-checks) |
| Content types | `content`, `xml` | JSON and XML by tags with the names of the spec; text and binary bodies as `string` or `[]byte` | [Stricter checks](MIGRATION.md#stricter-checks) |

## Extensions

| Extension | Where | What it does |
|---|---|---|
| `x-audience` | operation, path, `info` | who may call the operation; the values of rule #219 of the Zalando RESTful API Guidelines. Required without `-compat` |
| `x-go-type` | schema, parameter, security scheme, step | the Go type to use: `path/to/pkg.Type` such as `github.com/google/uuid.UUID`, or a type of predeclared names such as `[]byte`. Any other text stops generation |
| `x-go-type-string-parse` | parameter | the function that parses the text of the parameter into the `x-go-type`: `path/to/pkg.Func`, or `Func` of the generated package |
| `x-go-pointer` | property, parameter, response header | a pointer field; a nil header is not sent |
| `x-go-omitempty` | property, response header | `omitempty` in the JSON tag; a zero header is not sent |
| `x-go-string-trimmable` | string property | trim spaces before the checks |
| `x-go-regex` | string schema, parameter | check the value with this regular expression instead of `pattern`; give it when `pattern` uses syntax that Go does not support |
| `x-go-skip-validation` | schema, property | no checks for this value |
| `x-go-skip-security-check` | operation | guards run, but a failure only goes to the observer |
| `x-go-generics` | operation | the generic response `<Op>Custom.Status(code).BodyAny(b).Build()`; `-default-generics` turns it on for every operation |
| `x-go-steps` | root, operation, `components` | steps around the handler |
| `x-go-idempotency` | operation | keep responses for retries |
| `x-log`, `x-trace` | root, operation, property, parameter | what goes to logs and spans |
| `x-scopes` | security scheme | the scopes an operation may ask of the scheme; another scope stops generation. `oauth2` declares them in its flows |

## Development

Run from `v2/`:

```bash
go build -o go-oas3 .
example/gen.sh ./go-oas3            # regenerate the fixtures
go test ./oas/ ./internal/...
(cd example && go test ./...)
bash example/compilefail/run.sh     # code that must not compile
example/genfail/run.sh ./go-oas3    # specs that must stop generation
```
