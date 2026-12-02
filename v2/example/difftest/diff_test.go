package difftest

import (
	"cmp"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"example/difftest/v1gen"
	"example/difftest/v2gen"

	"github.com/go-chi/chi/v5"
	"github.com/mikekonan/go-oas3/v2/oas"
)

// diffCase is one request sent to both versions.
type diffCase struct {
	name   string
	method string
	target string
	header map[string]string
	body   string
}

// answer is everything a client and a hook observer can see.
type answer struct {
	status int
	header http.Header
	body   string
	hooks  []string
}

const (
	item     = "/items/abc-1/7?limit=5&kind=book"
	itemJSON = `{"title":"abc","kind":"book"}`
)

var trace1 = map[string]string{"x-trace": "t1"}

func withTrace(h map[string]string) map[string]string {
	out := maps.Clone(h)
	out["x-trace"] = "t1"

	return out
}

func asJSON(h map[string]string) map[string]string {
	out := maps.Clone(h)
	if out == nil {
		out = map[string]string{}
	}

	out["Content-Type"] = "application/json"

	return out
}

var getItemCases = []diffCase{
	{name: "ok-minimal", target: item, header: trace1},
	{name: "ok-all", target: item + "&name=bob&since=2024-01-02T03:04:05Z&active=true&ref=5f0c6f9e-8a7b-4c2d-9e1f-0a1b2c3d4e5f",
		header: withTrace(map[string]string{"x-count": "3"})},
	{name: "id-short", target: "/items/ab/7?limit=5&kind=book", header: trace1},
	{name: "id-regex", target: "/items/ABC_1/7?limit=5&kind=book", header: trace1},
	{name: "id-escaped", target: "/items/abc%2D1/7?limit=5&kind=book", header: trace1},
	{name: "rev-not-int", target: "/items/abc-1/x?limit=5&kind=book", header: trace1},
	{name: "limit-missing", target: "/items/abc-1/7?kind=book", header: trace1},
	{name: "limit-zero", target: "/items/abc-1/7?limit=0&kind=book", header: trace1},
	{name: "limit-big", target: "/items/abc-1/7?limit=51&kind=book", header: trace1},
	{name: "limit-not-int", target: "/items/abc-1/7?limit=a&kind=book", header: trace1},
	{name: "name-long", target: item + "&name=abcdefghi", header: trace1},
	{name: "kind-bad", target: "/items/abc-1/7?limit=5&kind=tape", header: trace1},
	{name: "kind-missing", target: "/items/abc-1/7?limit=5", header: trace1},
	{name: "since-bad", target: item + "&since=yesterday", header: trace1},
	{name: "active-false", target: item + "&active=false", header: trace1},
	{name: "active-bad", target: item + "&active=maybe", header: trace1},
	{name: "ref-bad", target: item + "&ref=nope", header: trace1},
	{name: "trace-missing", target: item},
	{name: "trace-long", target: item, header: map[string]string{"x-trace": "1234567"}},
	{name: "count-bad", target: item, header: withTrace(map[string]string{"x-count": "many"})},
	{name: "many-errors", target: "/items/ab/x?kind=tape"},
	{name: "extra-param", target: item + "&extra=1", header: trace1},
}

var postItemCases = []diffCase{
	{name: "ok-minimal", body: itemJSON},
	{name: "ok-full", header: trace1, body: `{"title":"abcd","kind":"disc","note":"n","count":2,"price":1.5,"tags":["ab","cd"],` +
		`"when":"2024-01-02T03:04:05Z","code":"ABC","id":"5f0c6f9e-8a7b-4c2d-9e1f-0a1b2c3d4e5f","attrs":{"a":"b"},"size":{"w":1,"h":2}}`},
	{name: "empty", body: ""},
	{name: "broken", body: `{`},
	{name: "array", body: `[]`},
	{name: "trailing", body: itemJSON + ` x`},
	{name: "title-number", body: `{"title":5,"kind":"book"}`},
	{name: "title-missing", body: `{"kind":"book"}`},
	{name: "title-short", body: `{"title":"ab","kind":"book"}`},
	{name: "title-trim", body: `{"title":"  abc  ","kind":"book"}`},
	{name: "title-trim-short", body: `{"title":"  ab  ","kind":"book"}`},
	{name: "kind-bad", body: `{"title":"abc","kind":"tape"}`},
	{name: "count-zero", body: `{"title":"abc","kind":"book","count":0}`},
	{name: "price-zero", body: `{"title":"abc","kind":"book","price":0}`},
	{name: "price-negative", body: `{"title":"abc","kind":"book","price":-1}`},
	{name: "tags-many", body: `{"title":"abc","kind":"book","tags":["aa","bb","cc","dd"]}`},
	{name: "tag-short", body: `{"title":"abc","kind":"book","tags":["a"]}`},
	{name: "when-bad", body: `{"title":"abc","kind":"book","when":"x"}`},
	{name: "code-bad", body: `{"title":"abc","kind":"book","code":"abc"}`},
	{name: "id-bad", body: `{"title":"abc","kind":"book","id":"nope"}`},
	{name: "size-empty", body: `{"title":"abc","kind":"book","size":{}}`},
	{name: "size-zero", body: `{"title":"abc","kind":"book","size":{"w":0}}`},
	{name: "note-null", body: `{"title":"abc","kind":"book","note":null}`},
	{name: "unknown-field", body: `{"title":"abc","kind":"book","zzz":1}`},
	{name: "text-plain", header: map[string]string{"Content-Type": "text/plain"}, body: itemJSON},
}

var putItemCases = []diffCase{
	{name: "ok", body: `{"title":"abcd"}`},
	{name: "skip-validation", body: `{"title":"a"}`},
	{name: "empty", body: ""},
	{name: "broken", body: `{"title":`},
}

var securityCases = []diffCase{
	{name: "delete-none", method: http.MethodDelete, target: "/items/a"},
	{name: "delete-bearer-good", method: http.MethodDelete, target: "/items/a", header: map[string]string{"Authorization": "Bearer good"}},
	{name: "delete-bearer-bad", method: http.MethodDelete, target: "/items/a", header: map[string]string{"Authorization": "Bearer bad"}},
	{name: "delete-bearer-lower", method: http.MethodDelete, target: "/items/a", header: map[string]string{"Authorization": "bearer good"}},
	{name: "delete-token-prefix", method: http.MethodDelete, target: "/items/a", header: map[string]string{"Authorization": "Token good"}},
	{name: "delete-cookie-good", method: http.MethodDelete, target: "/items/a", header: map[string]string{"Cookie": "sid=good"}},
	{name: "delete-cookie-bad", method: http.MethodDelete, target: "/items/a", header: map[string]string{"Cookie": "sid=bad"}},
	{name: "delete-bad-then-good", method: http.MethodDelete, target: "/items/a",
		header: map[string]string{"Authorization": "Bearer bad", "Cookie": "sid=good"}},
	{name: "keys-none", target: "/keys"},
	{name: "keys-good", target: "/keys", header: map[string]string{"X-Key": "good"}},
	{name: "keys-bad", target: "/keys", header: map[string]string{"X-Key": "bad"}},
	{name: "skip-none", target: "/keys/skip"},
	{name: "skip-bad", target: "/keys/skip", header: map[string]string{"X-Key": "bad"}},
	{name: "skip-good", target: "/keys/skip", header: map[string]string{"X-Key": "good"}},
	{name: "basic-none", target: "/basic"},
	{name: "basic-good", target: "/basic", header: map[string]string{"Authorization": "Basic good"}},
	{name: "basic-bearer", target: "/basic", header: map[string]string{"Authorization": "Bearer good"}},
}

var responseCases = []diffCase{
	{name: "blob-echo", method: http.MethodPost, target: "/blobs/one", body: "raw bytes"},
	{name: "blob-zeros", method: http.MethodPost, target: "/blobs/zero", body: "a\x00b\x00"},
	{name: "blob-empty", method: http.MethodPost, target: "/blobs/none"},
	{name: "blob-redirect", method: http.MethodPost, target: "/blobs/go", body: "x"},
	{name: "shelf-ok", target: "/shelves/7"},
	{name: "shelf-404", target: "/shelves/404"},
	{name: "shelf-418", target: "/shelves/418"},
	{name: "shelf-not-int", target: "/shelves/seven"},
	{name: "shelves-json", target: "/shelves?format=json"},
	{name: "shelves-xml", target: "/shelves?format=xml"},
	{name: "shelves-500", target: "/shelves?format=none"},
	{name: "unknown-path", target: "/nowhere"},
	{name: "wrong-method", method: http.MethodPatch, target: "/shelves"},
}

func TestDiffGetItem(t *testing.T) {
	run(t, http.MethodGet, "", getItemCases)
}

func TestDiffPostItem(t *testing.T) {
	cases := make([]diffCase, 0, len(postItemCases))
	for _, c := range postItemCases {
		if c.header == nil || c.header["Content-Type"] == "" {
			c.header = asJSON(c.header)
		}

		cases = append(cases, c)
	}

	run(t, http.MethodPost, "/items", cases)
}

func TestDiffPutItem(t *testing.T) {
	run(t, http.MethodPut, "/items/a", putItemCases)
}

func TestDiffSecurity(t *testing.T) {
	run(t, http.MethodGet, "", securityCases)
}

func TestDiffResponse(t *testing.T) {
	run(t, http.MethodGet, "", responseCases)
}

// run sends each case to both versions. method and target are the
// defaults for cases that leave them empty.
func run(t *testing.T, method string, target string, cases []diffCase) {
	t.Helper()
	v1, v2 := newV1(), newV2(t)
	for _, c := range cases {
		c.method = cmp.Or(c.method, method)
		c.target = cmp.Or(c.target, target)
		t.Run(c.name, func(t *testing.T) {
			want, got := v1.serve(c), v2.serve(c)
			if want.status != got.status {
				t.Errorf("status: v1 %d, v2 %d", want.status, got.status)
			}

			if !maps.EqualFunc(want.header, got.header, slices.Equal) {
				t.Errorf("header:\n v1 %v\n v2 %v", want.header, got.header)
			}

			if want.body != got.body {
				t.Errorf("body:\n v1 %q\n v2 %q", want.body, got.body)
			}

			if !slices.Equal(want.hooks, got.hooks) {
				t.Errorf("hooks:\n v1 %q\n v2 %q", want.hooks, got.hooks)
			}
		})
	}
}

// server is one version behind a chi router with its hooks recorded. The
// two sides live in different packages; pkg is replaced in error texts that
// name a Go type, because a real service has one package.
type server struct {
	handler http.Handler
	trace   *trace
	pkg     string
}

func newV1() server {
	tr := &trace{}
	r := chi.NewRouter()
	hooks := v1Hooks(tr)
	v1gen.AuthHandler(v1Service{}, r, hooks, v1Security{})
	v1gen.BlobsHandler(v1Service{}, r, hooks)
	v1gen.ItemsHandler(v1Service{}, r, hooks, v1Security{})
	v1gen.ShelvesHandler(v1Service{}, r, hooks)

	return server{handler: r, trace: tr, pkg: "v1gen."}
}

func newV2(t *testing.T) server {
	tr := &trace{}
	r := chi.NewRouter()
	err := v2gen.Mount(r, v2gen.Services{
		SecuritySchemas: v2Security{},
		Auth:            v2Service{},
		Blobs:           v2Service{},
		Items:           v2Service{},
		Shelves:         v2Service{},
	}, oas.Observe(v2Hooks(tr)))
	if err != nil {
		t.Fatalf("mount: %v", err)
	}

	return server{handler: r, trace: tr, pkg: "v2gen."}
}

func (s server) serve(c diffCase) answer {
	s.trace.events = nil
	req := httptest.NewRequest(c.method, c.target, strings.NewReader(c.body))
	for k, v := range c.header {
		req.Header.Set(k, v)
	}

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Result().Body)

	hooks := make([]string, 0, len(s.trace.events))
	for _, e := range s.trace.events {
		hooks = append(hooks, strings.ReplaceAll(e, s.pkg, "gen."))
	}

	return answer{status: rec.Code, header: rec.Result().Header, body: strings.ReplaceAll(string(body), s.pkg, "gen."), hooks: hooks}
}
