package difftest

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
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
	{name: "post-minimal", body: itemJSON},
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
	{name: "ok", header: asJSON(nil), body: `{"title":"abcd"}`},
	{name: "skip-validation", header: asJSON(nil), body: `{"title":"a"}`},
	{name: "optional-missing", body: ""},
	{name: "no-content-type", body: `{"title":"abcd"}`},
	{name: "broken", header: asJSON(nil), body: `{"title":`},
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

var octets = map[string]string{"Content-Type": "application/octet-stream"}

var responseCases = []diffCase{
	{name: "blob-echo", method: http.MethodPost, target: "/blobs/one", header: octets, body: "raw bytes"},
	{name: "blob-zeros", method: http.MethodPost, target: "/blobs/zero", header: octets, body: "a\x00b\x00"},
	{name: "blob-empty", method: http.MethodPost, target: "/blobs/none"},
	{name: "blob-redirect", method: http.MethodPost, target: "/blobs/go", header: octets, body: "x"},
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

// notServed explains every case where v1.0.81 calls a parse or security
// hook with a failure: without -compat, Mount answers such a request itself.
const notServed = "A request that fails parsing or security does not reach the service"

// Security without -compat: guards check the parsed parameters, and
// x-go-skip-security-check runs them too. An operation without parameters
// checks security first, as v1 did.
const (
	afterParse = "Guards check the parsed parameters, so the security hooks come after the hooks of the parameters"
	skipRuns   = "With `x-go-skip-security-check` the guards still run"
)

// zeroOff: the echoed item has optional properties whose zero the spec does
// not allow.
const zeroOff = "An optional property leaves a zero value that its schema does not allow off the wire"

// fixedInCompat are the cases where v1.0.81 did not work and v2 answers
// differently with -compat too, each with the MIGRATION.md text that tells
// why.
var fixedInCompat = map[string]string{
	"id-escaped": "A path parameter reaches the service decoded",
}

// changedByDefault are the other cases where v2 without -compat answers
// differently from v1.0.81, each with the MIGRATION.md text that tells why.
var changedByDefault = map[string]string{
	"delete-bearer-good":   afterParse,
	"delete-cookie-good":   afterParse,
	"delete-bad-then-good": afterParse,
	"delete-bearer-lower":  "The scheme name in the `Authorization` header matches in any case",
	"skip-none":            afterParse,
	"skip-good":            skipRuns,
	"skip-bad":             skipRuns,
	"limit-zero":           "A required number fails at `0` when its bounds do not allow zero",
	"limit-not-int":        "An integer parameter must be a whole number",
	"rev-not-int":          "An integer parameter must be a whole number",
	"count-bad":            "An integer parameter must be a whole number",
	"shelf-not-int":        "An integer parameter must be a whole number",
	"tag-short":            "Every item of a list is checked against the item schema",
	"shelf-418":            "The free response `<Op>Custom` of x-go-generics",
	"text-plain":           "A request body must come with a content type that the operation declares",
	"no-content-type":      "A request body must come with a content type that the operation declares",
	"optional-missing":     "An optional request body that the client does not send",
	"shelves-xml":          "v1 used the Go field names",
	"post-minimal":         zeroOff,
	"trailing":             zeroOff,
	"title-trim":           zeroOff,
	"count-zero":           zeroOff,
	"price-zero":           zeroOff,
	"size-zero":            zeroOff,
	"note-null":            zeroOff,
	"unknown-field":        zeroOff,
}

func TestDiffGetItem(t *testing.T) {
	run(t, withDefaults(http.MethodGet, "", getItemCases))
}

func TestDiffPostItem(t *testing.T) {
	run(t, postCases())
}

func TestDiffPutItem(t *testing.T) {
	run(t, withDefaults(http.MethodPut, "/items/a", putItemCases))
}

func TestDiffSecurity(t *testing.T) {
	run(t, withDefaults(http.MethodGet, "", securityCases))
}

func TestDiffResponse(t *testing.T) {
	run(t, withDefaults(http.MethodGet, "", responseCases))
}

// TestDefaults: without -compat, v2 answers like v1.0.81 except in the
// cases of changedByDefault, and MIGRATION.md describes each of them.
func TestDefaults(t *testing.T) {
	doc, err := os.ReadFile("../../MIGRATION.md")
	if err != nil {
		t.Fatalf("read MIGRATION.md: %v", err)
	}

	cases := slices.Concat(
		withDefaults(http.MethodGet, "", getItemCases),
		postCases(),
		withDefaults(http.MethodPut, "/items/a", putItemCases),
		withDefaults(http.MethodGet, "", securityCases),
		withDefaults(http.MethodGet, "", responseCases),
	)
	v1, v2 := newV1(), newV2new(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want, got := v1.serve(c), v2.serve(c)
			diffs := compare(want, got)
			reason, listed := changedByDefault[c.name]
			if !listed {
				reason, listed = fixedInCompat[c.name]
			}

			switch {
			case !listed && len(diffs) > 0 && failedInV1(want):
				reason = notServed
				if got.status < 400 {
					t.Errorf("served a bad request: %d", got.status)
				}
			case listed && len(diffs) == 0:
				t.Errorf("listed as changed, but answers as v1")
			case !listed && len(diffs) > 0:
				t.Errorf("not listed, but differs:\n%s", strings.Join(diffs, "\n"))
			}

			if reason != "" && !strings.Contains(string(doc), reason) {
				t.Errorf("MIGRATION.md does not say %q", reason)
			}
		})
	}
}

// failedInV1 is true when v1.0.81 reported a failed parse or security
// check of the request. A failed scheme alone is not enough: another branch
// may still let the request in.
func failedInV1(a answer) bool {
	return slices.ContainsFunc(a.hooks, func(h string) bool {
		name, _, _ := strings.Cut(h, " ")

		return strings.HasPrefix(name, "Request") && strings.HasSuffix(name, "Failed") && name != "RequestSecurityCheckFailed"
	})
}

// run sends each case to v1.0.81 and v2 -compat; the answers must match.
func run(t *testing.T, cases []diffCase) {
	t.Helper()
	v1, v2, mig := newV1(), newV2(t), newMig()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := v1.serve(c)
			if _, fixed := fixedInCompat[c.name]; fixed {
				if len(compare(want, v2.serve(c))) == 0 || len(compare(want, mig.serve(c))) == 0 {
					t.Error("listed as fixed, but answers as v1")
				}

				return
			}

			for _, d := range compare(want, v2.serve(c)) {
				t.Error(d)
			}

			for _, d := range compare(want, mig.serve(c)) {
				t.Error("migrated: " + d)
			}
		})
	}
}

// withDefaults fills the method and target of cases that leave them empty.
func withDefaults(method string, target string, cases []diffCase) []diffCase {
	out := make([]diffCase, 0, len(cases))
	for _, c := range cases {
		c.method = cmp.Or(c.method, method)
		c.target = cmp.Or(c.target, target)
		out = append(out, c)
	}

	return out
}

// postCases are postItemCases sent as JSON unless they set a content type.
func postCases() []diffCase {
	cases := withDefaults(http.MethodPost, "/items", postItemCases)
	for i, c := range cases {
		if c.header == nil || c.header["Content-Type"] == "" {
			cases[i].header = asJSON(c.header)
		}
	}

	return cases
}

func compare(want answer, got answer) []string {
	var diffs []string
	if want.status != got.status {
		diffs = append(diffs, fmt.Sprintf("status: v1 %d, v2 %d", want.status, got.status))
	}

	if !maps.EqualFunc(want.header, got.header, slices.Equal) {
		diffs = append(diffs, fmt.Sprintf("header:\n v1 %v\n v2 %v", want.header, got.header))
	}

	if want.body != got.body {
		diffs = append(diffs, fmt.Sprintf("body:\n v1 %q\n v2 %q", want.body, got.body))
	}

	if !slices.Equal(want.hooks, got.hooks) {
		diffs = append(diffs, fmt.Sprintf("hooks:\n v1 %q\n v2 %q", want.hooks, got.hooks))
	}

	return diffs
}

// server is one version behind a chi router with its hooks recorded. The
// two sides live in different packages; pkg is replaced in error texts that
// name a Go type, because a real service has one package.
type server struct {
	handler http.Handler
	trace   *trace
	pkg     string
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
