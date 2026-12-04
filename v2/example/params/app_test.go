package params

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// services are the implementations of the tests.
var services = Services{
	Books:      booksService{},
	Shelves:    shelvesService{},
	Members:    membersService{log: slog.New(slog.DiscardHandler)},
	Transforms: transforms{},
	SecuritySchemas: SecuritySchemas{
		Token: tokens{
			"t-alice": {Name: "alice", Shelves: []string{"aa", "ab"}, Write: true},
			"t-bob":   {Name: "bob", Shelves: []string{"aa"}},
		},
		Session: sessions,
	},
}

func newServer(t *testing.T, opts ...oas.Option) *httptest.Server {
	t.Helper()
	router := chi.NewRouter()
	opts = append([]oas.Option{oas.Classify(byErr), oas.PassBadRequests("PostBooksApplicationJson", "PostBooksApplicationXml")}, opts...)
	if err := Mount(router, services, failures{}, opts...); err != nil {
		t.Fatalf("mount: %v", err)
	}

	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	return srv
}

func do(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}

	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	return resp.StatusCode, string(bytes.TrimSpace(raw))
}

// TestEmptyBody: a nil list or map body goes out as [] or {}, as null is
// not a value of its schema; a nil body of a nullable list goes out as
// null.
func TestEmptyBody(t *testing.T) {
	srv := newServer(t)
	for kind, want := range map[string]string{"list": "[]", "map": "{}", "maybe": "null"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/racks?lot=a&kind="+kind, nil)
		if _, body := do(t, req); body != want {
			t.Errorf("%s: got %s, want %s", kind, body, want)
		}
	}
}

// TestNoBody: a 304 that declares content goes out without a body and
// without a Content-Type.
func TestNoBody(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, newServer(t).URL+"/racks?lot=a&kind=same", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified || resp.Header.Get("Content-Type") != "" {
		t.Errorf("got %d %q, want 304 without Content-Type", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

// TestRequiredParsed: a required parameter fails when it is absent, also
// when its x-go-type-string-parse takes "".
func TestRequiredParsed(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, newServer(t).URL+"/racks?kind=list", nil)
	if status, body := do(t, req); status != http.StatusBadRequest || !strings.Contains(body, "lot is empty") {
		t.Errorf("got %d %s, want 400 with lot is empty", status, body)
	}
}

// TestParams covers parameter parsing: lists in query and header, the
// check of every list item, boolean, number, date-time, x-go-pointer, an
// optional enum $ref, a minimum that excludes zero and defaults.
func TestParams(t *testing.T) {
	srv := newServer(t)
	base := "names=ab,cd&page=1"

	cases := []struct {
		name  string
		query string
		tags  []string
		want  int
		body  string
	}{
		{"defaults", base, nil, 200,
			`{"flag":false,"ids":[7,8],"kind":"","names":["ab","cd"],"op":"get","page":1,"ratio":1,"since":""}`},
		{"all set", base + "&ids=1&ids=2&flag=true&ratio=0.75&since=2026-01-02T03:04:05Z&note=hi&kind=audio",
			[]string{"a, b", "c"}, 200,
			`{"flag":true,"ids":[1,2],"kind":"audio","names":["ab","cd"],"note":"hi","op":"get","page":1,"ratio":0.75,"since":"2026-01-02T03:04:05Z","tags":["a","b","c"]}`},
		{"empty tags line adds no item", base, []string{"", "a"}, 200, `"tags":["a"]}`},
		{"names repeated", "names=ab&names=cd,ef&page=1", nil, 200, `"names":["ab","cd","ef"]`},
		{"empty ratio and ids get the default", base + "&ratio=&ids=", nil, 200, `"ids":[7,8],`},
		{"empty note is absent", base + "&note=", nil, 200, `{"flag":false,"ids":[7,8],"kind":"","names":["ab","cd"],"op":"get","page":1,"ratio":1,"since":""}`},
		{"names missing", "page=1", nil, 400, `names`},
		{"names item too short", "names=ab,c&page=1", nil, 400, `names: (1: the length must be no less than 2.)`},
		{"ids item zero", base + "&ids=1&ids=0", nil, 400, `ids: (1: cannot be blank.)`},
		{"ids item not a number", base + "&ids=x", nil, 400, `strconv.Atoi`},
		{"ids item twice", base + "&ids=1&ids=2&ids=1", nil, 400, `ids: item 2 repeats an earlier item.`},
		{"tags item off regex", base, []string{"a,B"}, 400, `x-tags: (1: must be in a valid format`},
		{"flag not a boolean", base + "&flag=yes", nil, 400, `strconv.ParseBool`},
		{"since not a date-time", base + "&since=2026-01-02", nil, 400, `since: must be a valid date`},
		{"flag as 1", base + "&flag=1", nil, 400, `strconv.ParseBool`},
		{"flag in capitals", base + "&flag=TRUE", nil, 400, `strconv.ParseBool`},
		{"ratio below minimum", base + "&ratio=0.25", nil, 400, `ratio: must be no less than 0.5`},
		{"ratio NaN", base + "&ratio=NaN", nil, 400, `not a finite number`},
		{"page not a number", "names=ab&page=abc", nil, 400, `strconv.Atoi`},
		{"page not whole", "names=ab&page=1.5", nil, 400, `strconv.Atoi`},
		{"kind off enum", base + "&kind=video", nil, 400, `invalid Kind enum value`},
		{"page zero", "names=ab&page=0", nil, 400, `page: cannot be blank`},
		{"isbn off pattern", base + "&isbn=12", nil, 400, `isbn: must be in a valid format`},
		// The length is checked before the pattern: no regex reads a long value.
		{"isbn too long", base + "&isbn=" + strings.Repeat("x", 64), nil, 400, `isbn: the length must be no more than 10`},
		{"isbn matches", base + "&isbn=0123456789", nil, 200, `"op":"get"`},
		{"count of a named type", base + "&count=3&shelved=false", nil, 200, `"op":"get"`},
		{"count of a named type below minimum", base + "&count=-1", nil, 400, `count: must be no less than 1`},
		{"count of a named type off the step", base + "&count=4", nil, 400, `count: must be a multiple of 3`},
		{"count of a named type at zero", base + "&count=0", nil, 400, `count is 0, which its bounds do not allow`},
		{"count of a named type at zero as a float", base + "&count=0.0", nil, 400, `count is 0`},
		{"count of a named type not a number", base + "&count=x", nil, 400, `strconv.Atoi`},
		{"shelved of a named type not a boolean", base + "&shelved=x", nil, 400, `strconv.ParseBool`},
		{"wait of an integer x-go-type", base + "&wait=5", nil, 200, `"op":"get"`},
		{"wait of an integer x-go-type not a number", base + "&wait=x", nil, 400, `strconv.Atoi`},
		{"isbns of a list x-go-type", base + "&isbns=9780000000001&isbns=9780000000002", nil, 200, `"op":"get"`},
		{"isbns item its type turns away", base + "&isbns=9780000000001&isbns=12", nil, 400, `must be 13 digits`},
		{"kinds items of an allOf of a $ref", base + "&kinds=audio&kinds=paper", nil, 200, `"op":"get"`},
		{"kinds item off the enum of the $ref", base + "&kinds=audio&kinds=video", nil, 400, `invalid Kind enum value`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/books?"+tc.query, nil)
			for _, v := range tc.tags {
				req.Header.Add("X-Tags", v)
			}

			status, body := do(t, req)
			if status != tc.want || !strings.Contains(body, tc.body) {
				t.Fatalf("got %d %s, want %d with %s", status, body, tc.want, tc.body)
			}
		})
	}
}

// TestBody covers the request body: the content type picks the
// operation, a body of another type fails, list items are checked and a
// required value that its minimum excludes fails at zero. An absent
// optional property gets its default.
func TestBody(t *testing.T) {
	srv := newServer(t)

	cases := []struct {
		name string
		ct   string
		body string
		want string
	}{
		{"json", "application/json", `{"title":"Go","copies":2}`, `"op":"json","page":2,"ratio":0,"since":"","title":"Go"}`},
		{"json with charset", "application/json; charset=utf-8", `{"copies":1}`, `"op":"json"`},
		{"xml", "application/xml", `<copy><copies>3</copies></copy>`, `"op":"xml","page":3,`},
		{"xml without a required element fails", "application/xml", `<copy></copy>`, `"op":"xml error"`},
		{"xml of another root fails", "application/xml", `<Copy><copies>3</copies></Copy>`, `"op":"xml error"`},
		{"no content type fails", "", `<copy><copies>4</copies></copy>`, `"op":"xml error"`},
		{"other content type fails", "text/plain", `{"copies":1}`, `"op":"xml error"`},
		{"copies zero", "application/json", `{"copies":0}`, `"op":"json error"`},
		{"page item zero", "application/json", `{"copies":1,"pages":[1,0]}`, `"op":"json error"`},
		{"nested item empty", "application/json", `{"copies":1,"shelves":[["a"],[""]]}`, `"op":"json error"`},
		{"title short", "application/json", `{"copies":1,"title":"G"}`, `"op":"json error"`},
		{"title against pattern", "application/json", `{"copies":1,"title":"go"}`, `"op":"json error"`},
		{"title omitted", "application/json", `{"copies":1}`, `"op":"json","page":1,"ratio":0,"since":""}`},
		{"author name short", "application/json", `{"copies":1,"author":{"name":"A"}}`, `"op":"json error"`},
		{"author born early", "application/json", `{"copies":1,"author":{"name":"Al","born":5}}`, `"op":"json error"`},
		{"author without name", "application/json", `{"copies":1,"author":{}}`, `"op":"json error"`},
		{"edition year early", "application/json", `{"copies":1,"editions":[{"year":1500},{"year":1}]}`, `"op":"json error"`},
		{"edition by language early", "application/json", `{"copies":1,"byLang":{"en":{"year":1}}}`, `"op":"json error"`},
		{"edition in a set early", "application/json", `{"copies":1,"sets":[[{"year":1500}],[{"year":1}]]}`, `"op":"json error"`},
		{"absent lang gets the default", "application/json", `{"copies":1}`, `"kind":"en","op":"json"`},
		{"sent lang wins", "application/json", `{"copies":1,"lang":""}`, `"kind":"","op":"json"`},
		{"null lang wins", "application/json", `{"copies":1,"lang":null}`, `"kind":"","op":"json"`},
		{"lang of another type", "application/json", `{"copies":1,"lang":5}`, `"op":"json error"`},
		{"absent xml marks get the default", "application/xml", `<copy><copies>3</copies></copy>`, `"op":"xml","page":3,"ratio":0,"since":"","tags":["new"]`},
		{"sent xml marks win", "application/xml", `<copy><copies>3</copies><marks>a</marks><marks>b</marks></copy>`, `"tags":["a","b"]`},
		{"xml mark twice", "application/xml", `<copy><copies>3</copies><marks>a</marks><marks>a</marks></copy>`, `"op":"xml error"`},
		{"edition twice", "application/json", `{"copies":1,"editions":[{"year":1500},{"year":1500}]}`, `"op":"json error"`},
		{"shelf item twice", "application/json", `{"copies":1,"shelves":[["a","b"],["c","c"]]}`, `"op":"json error"`},
		{"empty shelf", "application/json", `{"copies":1,"shelves":[["a"],[]]}`, `"op":"json error"`},
		{"no labels", "application/json", `{"copies":1,"labels":{}}`, `"op":"json error"`},
		{"too many labels", "application/json", `{"copies":1,"labels":{"a":"x","b":"y","c":"z"}}`, `"op":"json error"`},
		{"label too long", "application/json", `{"copies":1,"labels":{"a":"long"}}`, `"op":"json error"`},
		{"isbn of the service type", "application/json", `{"copies":1,"isbn":"9780000000002"}`, `"op":"json"`},
		{"isbn checked by the service type", "application/json", `{"copies":1,"isbn":"978"}`, `"op":"json error"`},
		{"related isbn checked by the service type", "application/json", `{"copies":1,"related":["9780000000002","x"]}`, `"op":"json error"`},
		{"weight off the step", "application/json", `{"copies":1,"weight":0.35}`, `"op":"json error"`},
		{"stock off the step", "application/json", `{"copies":1,"stock":7}`, `"op":"json error"`},
		{"half of a named type off the step", "application/json", `{"copies":1,"half":0.3}`, `"op":"json error"`},
		{"halves item of a named type off the step", "application/json", `{"copies":1,"halves":[1,0.7]}`, `"op":"json error"`},
		{"series of two", "application/json", `{"copies":1,"series":{"name":"Go","next":{"name":"Go 2"}}}`, `"op":"json"`},
		{"next in series short", "application/json", `{"copies":1,"series":{"name":"Go","next":{"name":"G"}}}`, `"op":"json error"`},
		{"first in series without copies", "application/json", `{"copies":1,"series":{"name":"Go","first":{}}}`, `"op":"json error"`},
		{"edition with a key it does not have", "application/json", `{"copies":1,"editions":[{"year":1500,"month":1}]}`, `"op":"json error"`},
		{"edition key of another case", "application/json", `{"copies":1,"editions":[{"year":1500,"Year":1600}]}`, `"op":"json error"`},
		{"author with a key it does not have", "application/json", `{"copies":1,"author":{"name":"Al","x":1}}`, `"op":"json error"`},
		{"series with three properties", "application/json", `{"copies":1,"series":{"name":"Go","next":{"name":"Go 2"},"first":{"copies":1}}}`, `"op":"json error"`},
		{"none not empty", "application/json", `{"copies":1,"none":["a"]}`, `"op":"json error"`},
		{"code empty", "application/json", `{"copies":1,"codes":["ABC",""]}`, `"op":"json error"`},
		{"codes valid", "application/json", `{"copies":1,"codes":["ABC"]}`, `"op":"json","page":1,`},
		{"attrs valid", "application/json", `{"copies":1,"attrs":{"color":"red","size":5}}`, `"op":"json","page":1,`},
		{"attrs without color", "application/json", `{"copies":1,"attrs":{"size":5}}`, `"op":"json error"`},
		{"attrs color too short", "application/json", `{"copies":1,"attrs":{"color":"r"}}`, `"op":"json error"`},
		{"counts and steps valid", "application/json", `{"copies":1,"labels":{"a":"ok","b":""},"weight":0.3,"stock":10,"half":1.5,"halves":[2.5,3],"none":[]}`, `"op":"json","page":1,`},
		{"same shelf twice", "application/json", `{"copies":1,"shelves":[["a"],["a"]],"editions":[{"year":1500},{"year":1600}]}`, `"op":"json","page":1,`},
		{"size without a type and its width", "application/json", `{"copies":1,"size":{}}`, `"op":"json error"`},
		{"width below one in a size without a type", "application/json", `{"copies":1,"size":{"width":-1}}`, `"op":"json error"`},
		{"slot zero in a list without a type", "application/json", `{"copies":1,"slots":[0]}`, `"op":"json error"`},
		{"too many slots in a list without a type", "application/json", `{"copies":1,"slots":[1,1,1]}`, `"op":"json error"`},
		{"rooms without the required key", "application/json", `{"copies":1,"rooms":{"side":1}}`, `"op":"json error"`},
		{"row without keys", "application/json", `{"copies":1,"rows":[{"a":1},{}]}`, `"op":"json error"`},
		{"row value zero", "application/json", `{"copies":1,"rows":[{"a":0}]}`, `"op":"json error"`},
		{"level with two keys", "application/json", `{"copies":1,"levels":{"top":{"a":"x","b":"y"}}}`, `"op":"json error"`},
		{"nested values valid", "application/json",
			`{"copies":1,"author":{"name":"Al","born":1900},"editions":[{"year":1500}],"byLang":{"en":{"year":1600}},"sets":[[{"year":1700}]],` +
				`"size":{"width":2},"slots":[1,2],"rooms":{"main":0},"rows":[{"a":1}],"levels":{"top":{"a":"x"}}}`,
			`"op":"json","page":1,`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/books", strings.NewReader(tc.body))
			if tc.ct != "" {
				req.Header.Set("Content-Type", tc.ct)
			}

			status, body := do(t, req)
			if status != 200 || !strings.Contains(body, tc.want) {
				t.Fatalf("got %d %s, want 200 with %s", status, body, tc.want)
			}
		})
	}
}

// TestEnums covers the enums that have no name in the spec: of list
// items in a query, a body property, list items in a body, a response
// header and a response body.
func TestEnums(t *testing.T) {
	srv := newServer(t)

	// headers: x-format, x-formats, x-count and x-layout; "-" is a header
	// that is not sent.
	cases := []struct {
		name, query, body string
		status            int
		headers           [4]string
		want              string
	}{
		{"valid", "?formats=audio&formats=paper", `{"layout":"grid","sizes":["s","m"]}`, 200, [4]string{"audio", "audio,paper", "2", "grid"}, `"audio"`},
		{"no query", "", `{}`, 200, [4]string{"paper", "-", "-", "-"}, `"paper"`},
		{"query item off enum", "?formats=video", `{}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"body property off enum", "", `{"layout":"table"}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"body item off enum", "", `{"sizes":["s","xl"]}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"currency", "?currency=EUR", `{"currencies":["USD"]}`, 200, [4]string{"paper", "-", "-", "-"}, `"paper"`},
		{"currency off enum", "?currency=GBP", `{}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"currency item off enum", "", `{"currencies":["USD","GBP"]}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"country", "?land=DEU&lands=AUT", `{}`, 200, [4]string{"paper", "-", "-", "-"}, `"paper"`},
		{"country off enum", "?land=AUT", `{}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"not a country", "?lands=AUT&lands=ZZZ", `{}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"any object", "", `{"labels":{"a":1,"b":[]},"sealed":{}}`, 200, [4]string{"paper", "-", "-", "-"}, `"paper"`},
		{"any object, a string", "", `{"labels":"a"}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"any object, too many keys", "", `{"labels":{"a":1,"b":2,"c":3}}`, 400, [4]string{"-", "-", "-", "-"}, ""},
		{"sealed object with a key", "", `{"sealed":{"a":1}}`, 400, [4]string{"-", "-", "-", "-"}, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/formats"+tc.query, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}

			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			body := string(bytes.TrimSpace(raw))
			var headers [4]string
			for i, key := range []string{"x-format", "x-formats", "x-count", "x-layout"} {
				headers[i] = "-"
				if v, ok := resp.Header[http.CanonicalHeaderKey(key)]; ok {
					headers[i] = strings.Join(v, "|")
				}
			}

			if resp.StatusCode != tc.status || headers != tc.headers || tc.want != "" && body != tc.want {
				t.Fatalf("got %d %q %s, want %d %q %s", resp.StatusCode, headers, body, tc.status, tc.headers, tc.want)
			}
		})
	}
}

// TestMount: one call mounts every service, a missing service is an
// error at start, every wrapper sees the operation with its x-* keys, and
// RouteBy puts an operation on its own router.
func TestMount(t *testing.T) {
	if err := Mount(chi.NewRouter(), Services{}, failures{}); err == nil {
		t.Fatal("mounted without the books service")
	}

	if err := Mount(chi.NewRouter(), services, nil); err == nil || !strings.Contains(err.Error(), "Failures") {
		t.Fatalf("mounted without failures: %v", err)
	}

	seen := map[string]oas.Operation{}
	wrap := oas.Wrap(func(op oas.Operation, next http.Handler) http.Handler {
		seen[op.Name] = op

		return next
	})
	posts := chi.NewRouter()
	routeBy := oas.RouteBy(func(op oas.Operation) oas.Router {
		if op.Method == http.MethodPost {
			return posts
		}

		return nil
	})

	router := chi.NewRouter()
	if err := Mount(router, services, failures{}, wrap, routeBy); err != nil {
		t.Fatalf("mount: %v", err)
	}

	get, byID := seen["GetBooks"], seen["GetBooksID"]
	if len(seen) != 9 || get.Pattern != "/books" || !slices.Equal(get.Tags, []string{"books"}) || get.Audience != oas.CompanyInternal ||
		string(get.Extensions["x-rate-limit"]) != "10" || string(get.Extensions["x-owner"]) != `{"team":"shelf"}` {
		t.Fatalf("operations %+v", seen)
	}

	if byID.Audience != oas.ExternalPublic || byID.Extensions != nil {
		t.Fatalf("the operation keeps its own audience: %+v", byID)
	}

	post := func(h http.Handler) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/books", strings.NewReader(`{"copies":1}`))
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)

		return w.Code
	}

	if got := post(router); got != http.StatusMethodNotAllowed {
		t.Fatalf("POST on the main router: %d", got)
	}

	if got := post(posts); got != http.StatusOK {
		t.Fatalf("POST on its own router: %d", got)
	}
}

// undeclaredService answers with a status that the spec does not declare.
type undeclaredService struct{ booksService }

func (undeclaredService) PostBooksApplicationJson(context.Context, PostBooksApplicationJsonRequest) PostBooksResponse {
	return oas.Pick(http.StatusNotFound, PostBooks200).Body(Seen{})
}

// TestUndeclaredStatus: a status computed at run time is checked against
// the spec; an undeclared one gives the client 500 and the observer an
// event with the status. The compile-time half lives in compilefail.
func TestUndeclaredStatus(t *testing.T) {
	var got oas.Event
	obs := oas.ObserverFunc(func(_ context.Context, e oas.Event) {
		if e.Kind == oas.EventUndeclared {
			got = e
		}
	})

	router := chi.NewRouter()
	s := services
	s.Books = undeclaredService{}
	if err := Mount(router, s, failures{}, oas.Observe(obs)); err != nil {
		t.Fatalf("mount: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/books", strings.NewReader(`{"copies":1}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError || got.Status != http.StatusNotFound || got.Op == nil || got.Op.Name != OperationPostBooksApplicationJson {
		t.Fatalf("status %d, event %+v", w.Code, got)
	}
}

// TestObserve: one observer gets every event of a request, with the
// cause of a failure, and the v1 hooks plug in next to it.
func TestObserve(t *testing.T) {
	var kinds []oas.EventKind
	var failed oas.Event
	obs := oas.ObserverFunc(func(_ context.Context, e oas.Event) {
		kinds = append(kinds, e.Kind)
		if e.Kind == oas.EventParseFailed {
			failed = e
		}
	})

	var hooked string
	hooks := &oas.Hooks{RequestQueryParseFailed: func(_ *http.Request, op string, param string, _ oas.RequestProcessingResult) {
		hooked = op + " " + param
	}}

	router := chi.NewRouter()
	if err := Mount(router, services, failures{}, oas.Observe(obs, hooks)); err != nil {
		t.Fatalf("mount: %v", err)
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/books?names=ab&page=1&flag=yes", nil))

	if w.Code != http.StatusBadRequest || failed.In != oas.InQuery || failed.Field != "flag" || failed.Result.Err() == nil {
		t.Fatalf("status %d, event %+v", w.Code, failed)
	}

	if hooked != "GetBooks flag" {
		t.Fatalf("hook got %q", hooked)
	}

	if len(kinds) < 2 || kinds[len(kinds)-2] != oas.EventCompleted || kinds[len(kinds)-1] != oas.EventDone || !slices.Contains(kinds, oas.EventWritten) {
		t.Fatalf("events %v", kinds)
	}
}

// TestPathDecoded: chi gives a path parameter still encoded when the path
// has an encoded character such as /; the service gets it decoded all the
// same.
func TestPathDecoded(t *testing.T) {
	srv := newServer(t)
	for path, want := range map[string]string{"a%20b": "post a b", "a%2Fb": "post a/b", "a%2fb%20c%25": "post a/b c%"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/members/"+path, strings.NewReader(memberBody))
		req.Header.Set("Content-Type", "application/json")
		code, body := do(t, req)
		if code != http.StatusOK || !strings.Contains(body, `"op":"`+want+`"`) {
			t.Errorf("%s: got %d %s, want %q", path, code, body, want)
		}
	}
}
