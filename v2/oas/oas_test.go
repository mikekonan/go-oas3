package oas_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// The types below are what the generator writes for one operation:
// PUT /things/{name} with a header, a path, a query and a JSON body.

type opPut struct{}

type status string

type thingHeader struct{ ID string }

type thingPath struct{ Name string }

type thingQuery struct {
	Status status
	Limit  int
	Tag    string
}

type thingBody struct {
	Title string `json:"title" xml:"title"`
}

type rateHeaders struct{ Limit int }

type putRequest struct {
	oas.Request[opPut]
	Header thingHeader
	Path   thingPath
	Query  thingQuery
	Body   thingBody
}

type putResponse = oas.Response[opPut]

type stdRouter struct{ *http.ServeMux }

type recorder struct {
	log []string
	req putRequest
	n   int
}

var (
	reHex = regexp.MustCompile("^[0-9a-f]+$")

	put200   = oas.Reply[oas.Headers[rateHeaders, oas.Content[opPut, thingBody]]](200, "application/json")
	put202   = oas.Reply[oas.Headers[rateHeaders, oas.Content[opPut, thingBody]]](202, "application/json")
	put201   = oas.Reply[oas.Content[opPut, thingBody]](201, "application/xml")
	put302   = oas.Reply[oas.Redirect[putResponse]](302, "")
	putOctet = oas.Reply[oas.Binary[opPut, []byte]](200, "application/octet-stream")
	putOther = oas.Default[oas.AnyStatus[oas.Content[opPut, thingBody]]]("application/json", 200, 201, 202, 302)

	putOp = oas.Operation{
		Name:        "PutThing",
		Method:      http.MethodPut,
		Pattern:     "/things/{name}",
		ContentType: "application/json",
		Security:    [][]oas.SecurityScheme{{"Bearer"}, {"Key"}},
	}
)

func (s status) Check() error {
	if s == "on" || s == "off" {
		return nil
	}

	return fmt.Errorf("invalid status %q", string(s))
}

func (thingHeader) Validate() error { return nil }

func (thingPath) Validate() error { return nil }

func (q thingQuery) Validate() error {
	if q.Limit > 100 {
		return errors.New("limit: must be no greater than 100")
	}

	return nil
}

func (b thingBody) Validate() error {
	if b.Title == "" {
		return errors.New("title: cannot be blank")
	}

	return nil
}

func (h rateHeaders) Apply(dst http.Header) {
	dst.Set("X-Rate-Limit", strconv.Itoa(h.Limit))
}

func (r *putRequest) parse(p *oas.Parser) {
	p.Header("x-id", &r.Header.ID, oas.Str, oas.Required, oas.Match(reHex))
	p.Validate(oas.InHeader, &r.Header, r.Header.Validate)
	p.Path("name", &r.Path.Name, oas.Str, oas.Required)
	p.Validate(oas.InPath, &r.Path, r.Path.Validate)
	p.Query("status", &r.Query.Status, oas.Enum, oas.Optional)
	p.Query("limit", &r.Query.Limit, oas.Lax(toInt))
	p.Query("tag", &r.Query.Tag, oas.Str, oas.Match(reHex))
	p.Validate(oas.InQuery, &r.Query, r.Query.Validate)
	p.Body(&r.Body, oas.JSON)
	p.Validate(oas.InBody, &r.Body, r.Body.Validate)
}

func (s stdRouter) Method(method string, pattern string, h http.Handler) {
	s.Handle(method+" "+pattern, h)
}

func toInt(v any) int {
	n, _ := strconv.Atoi(fmt.Sprint(v))

	return n
}

func checkScheme(want string) oas.CheckFunc {
	return func(_ *http.Request, _ oas.SecurityScheme, _ string, value string) error {
		if value != want {
			return errors.New("bad token")
		}

		return nil
	}
}

func (rec *recorder) hooks() *oas.Hooks {
	add := func(s string) { rec.log = append(rec.log, s) }
	h2 := func(s string) func(*http.Request, string) {
		return func(*http.Request, string) { add(s) }
	}
	h3 := func(s string) func(*http.Request, string, oas.RequestProcessingResult) {
		return func(_ *http.Request, _ string, res oas.RequestProcessingResult) { add(s + ":" + res.Err().Error()) }
	}
	h4 := func(s string) func(*http.Request, string, string, oas.RequestProcessingResult) {
		return func(_ *http.Request, _ string, field string, res oas.RequestProcessingResult) {
			add(s + ":" + field + ":" + res.Err().Error())
		}
	}

	return &oas.Hooks{
		RequestSecurityParseFailed:    h3("SecurityParseFailed"),
		RequestSecurityParseCompleted: h2("SecurityParseCompleted"),
		RequestSecurityCheckFailed:    h4("SecurityCheckFailed"),
		RequestSecurityCheckCompleted: func(_ *http.Request, _ string, scheme string) { add("SecurityCheckCompleted:" + scheme) },
		RequestBodyUnmarshalFailed:    h3("BodyUnmarshalFailed"),
		RequestHeaderParseFailed:      h4("HeaderParseFailed"),
		RequestPathParseFailed:        h4("PathParseFailed"),
		RequestQueryParseFailed:       h4("QueryParseFailed"),
		RequestBodyValidationFailed:   h3("BodyValidationFailed"),
		RequestHeaderValidationFailed: h3("HeaderValidationFailed"),
		RequestPathValidationFailed:   h3("PathValidationFailed"),
		RequestQueryValidationFailed:  h3("QueryValidationFailed"),
		RequestBodyUnmarshalCompleted: h2("BodyUnmarshalCompleted"),
		RequestHeaderParseCompleted:   h2("HeaderParseCompleted"),
		RequestPathParseCompleted:     h2("PathParseCompleted"),
		RequestQueryParseCompleted:    h2("QueryParseCompleted"),
		RequestParseCompleted:         h2("ParseCompleted"),
		RequestProcessingCompleted:    h2("ProcessingCompleted"),
		RequestRedirectStarted:        func(_ *http.Request, _ string, url string) { add("RedirectStarted:" + url) },
		ResponseBodyMarshalCompleted:  h2("MarshalCompleted"),
		ResponseBodyWriteCompleted:    func(_ *http.Request, _ string, n int) { add("WriteCompleted:" + strconv.Itoa(n)) },
		ResponseBodyMarshalFailed:     func(_ http.ResponseWriter, _ *http.Request, _ string, err error) { add("MarshalFailed:" + err.Error()) },
		ResponseBodyWriteFailed:       func(_ *http.Request, _ string, _ int, err error) { add("WriteFailed:" + err.Error()) },
		ServiceCompleted:              h2("ServiceCompleted"),
	}
}

// serve mounts PutThing with reply as the service and runs one request.
func (rec *recorder) serve(t *testing.T, r *http.Request, reply func(req putRequest) putResponse, opts ...oas.Option) *httptest.ResponseRecorder {
	t.Helper()

	mux := http.NewServeMux()
	m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil, append(opts, oas.Observe(rec.hooks()))...)
	m.Scheme("Bearer", oas.HTTPAuth("Authorization", "Bearer "), checkScheme("good"))
	m.Scheme("Key", oas.APIKeyHeader("X-Key"), checkScheme("k1"))
	// Free: the free responses of these cases behave as in v1.
	oas.Handle(m, putOp, (*putRequest).parse, func(_ context.Context, req putRequest) putResponse {
		rec.req = req
		rec.n++

		return reply(req)
	}).Free()

	if err := m.Done(); err != nil {
		t.Fatalf("Done: %v", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)

	return w
}

func goodRequest(mods ...func(r *http.Request)) *http.Request {
	r := httptest.NewRequest(http.MethodPut, "/things/abc?status=on&limit=5&tag=ab", strings.NewReader(`{"title":"t"}`))
	r.Header.Set("x-id", "ab")
	r.Header.Set("Authorization", "Bearer good")
	r.Header.Set("Content-Type", "application/json")
	for _, mod := range mods {
		mod(r)
	}

	return r
}

func echo(req putRequest) putResponse {
	return put200.Headers(rateHeaders{Limit: req.Query.Limit}).Body(req.Body)
}

func TestHandleSuccessHookOrder(t *testing.T) {
	var rec recorder
	w := rec.serve(t, goodRequest(), echo)

	want := []string{
		"SecurityCheckCompleted:Bearer", "SecurityParseCompleted",
		"HeaderParseCompleted", "PathParseCompleted", "QueryParseCompleted", "BodyUnmarshalCompleted",
		"ParseCompleted", "ProcessingCompleted", "MarshalCompleted", "WriteCompleted:13", "ServiceCompleted",
	}
	if !slices.Equal(rec.log, want) {
		t.Fatalf("hooks:\n got %q\nwant %q", rec.log, want)
	}

	if w.Code != 200 || w.Body.String() != `{"title":"t"}` || w.Header().Get("X-Rate-Limit") != "5" ||
		w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("response: %d %q %v", w.Code, w.Body.String(), w.Header())
	}

	got := rec.req
	if got.Header.ID != "ab" || got.Path.Name != "abc" || got.Query != (thingQuery{"on", 5, "ab"}) ||
		got.SecurityCheckResults["Bearer"] != "good" || got.ProcessingResult.Type() != oas.ParseSucceed {
		t.Fatalf("request: %+v", got)
	}
}

func TestHandleParseFailures(t *testing.T) {
	setHeader := func(k string, v string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(k, v) }
	}
	setQuery := func(q string) func(*http.Request) {
		return func(r *http.Request) { r.URL.RawQuery = q }
	}
	setBody := func(b string) func(*http.Request) {
		return func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(b)) }
	}

	tests := []struct {
		name string
		mod  func(r *http.Request)
		typ  oas.ResultType
		hook string
	}{
		{"required header", setHeader("x-id", ""), oas.HeaderParseFailed, "HeaderParseFailed:x-id:x-id is empty"},
		{"regex", setHeader("x-id", "zz"), oas.HeaderParseFailed, "HeaderParseFailed:x-id:x-id not matched by the '^[0-9a-f]+$' regex"},
		{"enum", setQuery("status=bad&tag=ab"), oas.QueryParseFailed, `QueryParseFailed:status:invalid status "..."`},
		{"empty optional with regex", setQuery("status=on"), oas.QueryParseFailed, "QueryParseFailed:tag:tag not matched by the '^[0-9a-f]+$' regex"},
		{"query validation", setQuery("limit=500&tag=ab"), oas.QueryValidationFailed, "QueryValidationFailed:limit: must be no greater than 100"},
		{"body decode", setBody("{"), oas.BodyUnmarshalFailed, "BodyUnmarshalFailed:unexpected EOF"},
		{"body read", func(r *http.Request) {
			r.Body = io.NopCloser(io.MultiReader(strings.NewReader(`{"ti`), iotest.ErrReader(errors.New("cut"))))
		}, oas.BodyUnmarshalFailed, "BodyUnmarshalFailed:cut"},
		{"body validation", setBody(`{"title":""}`), oas.BodyValidationFailed, "BodyValidationFailed:title: cannot be blank"},
		{"security", setHeader("Authorization", "Bearer bad"), oas.SecurityParseFailed, "SecurityParseFailed:failed passing security checks"},
		{"security sent twice", func(r *http.Request) { r.Header.Add("Authorization", "Bearer good") },
			oas.SecurityParseFailed, "SecurityParseFailed:failed passing security checks"},
		{"header sent twice", func(r *http.Request) { r.Header.Add("x-id", "cd") },
			oas.HeaderParseFailed, "HeaderParseFailed:x-id:the parameter is sent 2 times, not once"},
		{"query sent twice", setQuery("status=on&limit=5&limit=500&tag=ab"),
			oas.QueryParseFailed, "QueryParseFailed:limit:the parameter is sent 2 times, not once"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var rec recorder
			w := rec.serve(t, goodRequest(tt.mod), echo, oas.PassBadRequests())

			res := rec.req.ProcessingResult
			if rec.n != 1 || res.Type() != tt.typ || w.Code != 200 {
				t.Fatalf("calls %d, type %d, code %d", rec.n, res.Type(), w.Code)
			}

			i := slices.Index(rec.log, tt.hook)
			if i < 0 || slices.Contains(rec.log, "ParseCompleted") || rec.log[i+1] != "ProcessingCompleted" {
				t.Fatalf("hooks: %q", rec.log)
			}
		})
	}
}

// TestSentTwiceLax: -compat reads the first of several values, as v1 did.
func TestSentTwiceLax(t *testing.T) {
	var rec recorder
	rec.serve(t, goodRequest(func(r *http.Request) {
		r.URL.RawQuery = "status=on&limit=5&limit=500&tag=ab"
		r.Header.Add("x-id", "cd")
	}), echo, oas.LaxBody())

	if res := rec.req.ProcessingResult; res.Type() != oas.ParseSucceed || rec.req.Query.Limit != 5 || rec.req.Header.ID != "ab" {
		t.Fatalf("type %d, limit %d, id %q", res.Type(), rec.req.Query.Limit, rec.req.Header.ID)
	}
}

func TestSecurityBranches(t *testing.T) {
	var rec recorder
	rec.serve(t, goodRequest(func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer bad")
		r.Header.Set("X-Key", "k1")
	}), echo)

	want := map[oas.SecurityScheme]string{"Key": "k1"}
	if !maps.Equal(rec.req.SecurityCheckResults, want) || rec.req.ProcessingResult.Type() != oas.ParseSucceed {
		t.Fatalf("results %v, type %d", rec.req.SecurityCheckResults, rec.req.ProcessingResult.Type())
	}

	if rec.log[0] != "SecurityCheckFailed:Bearer:bad token" || rec.log[1] != "SecurityCheckCompleted:Key" {
		t.Fatalf("hooks: %q", rec.log)
	}
}

func TestRespond(t *testing.T) {
	type named []byte

	tests := []struct {
		name  string
		reply func(req putRequest) putResponse
		code  int
		body  string
		head  [2]string
		hook  string
	}{
		{"nil response", func(putRequest) putResponse { return putResponse{} }, 500, "internal server error\n",
			[2]string{}, "MarshalFailed:service returned a nil response"},
		{"undeclared", func(req putRequest) putResponse {
			return oas.Pick(500, put200, put202).Headers(rateHeaders{}).Body(req.Body)
		}, 500, "internal server error\n", [2]string{}, "MarshalFailed:status 500 is not declared"},
		{"picked", func(req putRequest) putResponse {
			return oas.Pick(202, put200, put202).Headers(rateHeaders{}).Body(req.Body)
		}, 202, `{"title":"t"}`, [2]string{"X-Rate-Limit", "0"}, "WriteCompleted:13"},
		{"default", func(req putRequest) putResponse { return putOther.Status(409).Body(req.Body) }, 409, `{"title":"t"}`,
			[2]string{}, "WriteCompleted:13"},
		{"default with a declared status", func(req putRequest) putResponse { return putOther.Status(202).Body(req.Body) }, 500,
			"internal server error\n", [2]string{}, "MarshalFailed:status 202 is not declared"},
		{"default with no status", func(req putRequest) putResponse { return putOther.Status(42).Body(req.Body) }, 500,
			"internal server error\n", [2]string{}, "MarshalFailed:status 42 is not declared"},
		{"default with 204 and a body", func(req putRequest) putResponse { return putOther.Status(204).Body(req.Body) }, 204,
			"", [2]string{"Content-Type", ""}, "ServiceCompleted"},
		// net/http would send 103 before the response and then 200.
		{"default with a 1xx", func(req putRequest) putResponse { return putOther.Status(103).Body(req.Body) }, 500,
			"internal server error\n", [2]string{}, "MarshalFailed:status 103 is not declared"},
		{"xml", func(req putRequest) putResponse { return put201.Body(req.Body) }, 201,
			"<thingBody><title>t</title></thingBody>", [2]string{"Content-Type", "application/xml"}, "MarshalCompleted"},
		{"redirect", func(putRequest) putResponse { return put302.To("/x") }, 302, "", [2]string{"Location", "/x"}, "RedirectStarted:/x"},
		{"octet", func(putRequest) putResponse { return putOctet.Body([]byte("raw")) }, 200, "raw",
			[2]string{"Content-Type", "application/octet-stream"}, "WriteCompleted:3"},
		{"encoded", func(putRequest) putResponse { return put201.BodyBytesWithEncoding("gzip", []byte("zz")) }, 201, "zz",
			[2]string{"Content-Encoding", "gzip"}, "WriteCompleted:2"},
		{"free html", func(putRequest) putResponse {
			return oas.NewResponse[opPut]().Status(418).TextHtml().Body(42).Header("X-A", "b").Build()
		}, 418, "42", [2]string{"X-A", "b"}, "WriteCompleted:2"},
		{"free octet of a named type", func(putRequest) putResponse {
			return oas.NewResponse[opPut]().Status(200).ApplicationOctetStream().Body(named("x")).Build()
		}, 500, "internal server error\n", [2]string{}, "MarshalFailed:application/octet-stream body is not bytes or a string"},
		{"free response with a 1xx", func(putRequest) putResponse {
			return oas.NewResponse[opPut]().Status(102).TextHtml().Body("x").Build()
		}, 500, "internal server error\n", [2]string{}, "MarshalFailed:status 102 is not declared"},
		{"free response without a status", func(putRequest) putResponse {
			return oas.NewResponse[opPut]().TextHtml().Body("x").Build()
		}, 500, "internal server error\n", [2]string{}, "MarshalFailed:status 0 is not declared"},
		{"free octet of format byte", func(putRequest) putResponse {
			return oas.NewResponse[opPut]().Status(200).ApplicationOctetStream().Body(oas.Base64("x")).Build()
		}, 200, "x", [2]string{"Content-Type", "application/octet-stream"}, "WriteCompleted:1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var rec recorder
			w := rec.serve(t, goodRequest(), tt.reply)

			if w.Code != tt.code || (tt.body != "" && w.Body.String() != tt.body) {
				t.Fatalf("response %d %q", w.Code, w.Body.String())
			}

			if tt.head[0] != "" && w.Header().Get(tt.head[0]) != tt.head[1] {
				t.Fatalf("header %s = %q", tt.head[0], w.Header().Get(tt.head[0]))
			}

			if !slices.Contains(rec.log, tt.hook) {
				t.Fatalf("hooks: %q", rec.log)
			}
		})
	}
}

// TestCustomIsChecked: the free response of x-go-generics may send only
// what the operation declares; with Free it goes out as in v1. A content
// type matches a declared one without its parameters, in any case and
// within a range; a response without a body sends no Content-Type.
func TestCustomIsChecked(t *testing.T) {
	ok := oas.NewResponse[opPut]().Status(200).ApplicationJson().Body(thingBody{"a"}).Header("X-Limit", "1")
	tests := []struct {
		name  string
		free  bool
		reply putResponse
		code  int
		event string
		ct    string
	}{
		{"declared", false, ok.Build(), 200, "", "application/json"},
		{"content type as a header", false, ok.ContentType("").Header("Content-Type", "application/json").Build(), 200, "", "application/json"},
		{"status", false, ok.Status(418).Build(), 500, "status 418: the status is not declared", ""},
		{"header", false, ok.Header("X-Other", "b").Build(), 500, "header X-Other is not declared for status 200", ""},
		{"content type", false, ok.TextHtml().Build(), 500, `content type "text/html" is not declared for status 200`, ""},
		{"cookie", false, ok.Cookie(http.Cookie{Name: "s", Value: "1"}).Build(), 500, "header Set-Cookie is not declared for status 200", ""},
		{"declared cookie", false, ok.Status(201).Cookie(http.Cookie{Name: "s", Value: "1"}).Build(), 201, "", "application/json"},
		{"cookie as a header", false, ok.Header("Set-Cookie", "s=1").Build(), 500, "header Set-Cookie is not declared for status 200", ""},
		{"declared cookie as a header", false, ok.Status(201).Header("Set-Cookie", "s=1").Build(), 201, "", "application/json"},
		{"content type with a parameter", false, ok.Status(202).ContentType("application/json; charset=utf-8").Build(), 202, "", "application/json; charset=utf-8"},
		{"content type in a range", false, ok.Status(202).ContentType("text/plain").Body("hi").Build(), 202, "", "text/plain"},
		{"content type out of the range", false, ok.Status(202).ContentType("image/png").Build(), 500, `content type "image/png" is not declared for status 202`, ""},
		{"no body", false, oas.NewResponse[opPut]().Status(204).Build(), 204, "", ""},
		{"free", true, ok.Status(418).Build(), 418, "status 418: the status is not declared", "application/json"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var events []oas.Event
			mux := http.NewServeMux()
			m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil, oas.Observe(oas.ObserverFunc(func(_ context.Context, e oas.Event) {
				events = append(events, e)
			})))
			m.Scheme("Bearer", oas.HTTPAuth("Authorization", "Bearer "), checkScheme("good"))
			m.Scheme("Key", oas.APIKeyHeader("X-Key"), checkScheme("k1"))
			route := oas.Handle(m, putOp, (*putRequest).parse, func(context.Context, putRequest) putResponse { return tt.reply })
			route.Answers(oas.Status(200, "application/json").Headers("X-Limit"), oas.Status(201, "application/json").Headers("X-Limit").Cookies(),
				oas.Status(202, "Application/JSON; charset=utf-8", "text/*").Headers("X-Limit"), oas.Status(204))
			if tt.free {
				route.Free()
			}

			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, goodRequest())
			if w.Code != tt.code {
				t.Fatalf("status %d %q", w.Code, w.Body.String())
			}

			if ct := w.Header().Get("Content-Type"); tt.code < 500 && ct != tt.ct {
				t.Fatalf("Content-Type %q", ct)
			}

			e, found := lastEvent(events, oas.EventUndeclared)
			if tt.event == "" && found || tt.event != "" && (!found || e.Err.Error() != tt.event) {
				t.Fatalf("event %+v", e)
			}
		})
	}
}

// TestCheckBranchWithoutCredentials: in a branch of CheckFunc schemes, a
// missing credential fails the branch before any check runs.
func TestCheckBranchWithoutCredentials(t *testing.T) {
	calls := 0
	count := func(_ *http.Request, _ oas.SecurityScheme, _ string, _ string) error {
		calls++

		return nil
	}

	mux := http.NewServeMux()
	m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil)
	m.Scheme("Bearer", oas.HTTPAuth("Authorization", "Bearer "), count)
	m.Scheme("Key", oas.APIKeyHeader("X-Key"), count)
	op := putOp
	op.Security = [][]oas.SecurityScheme{{"Bearer", "Key"}}
	oas.Handle(m, op, (*putRequest).parse, func(_ context.Context, req putRequest) putResponse { return echo(req) })
	if err := m.Done(); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, goodRequest())
	if w.Code < 400 || calls != 0 {
		t.Fatalf("status %d, checks %d", w.Code, calls)
	}
}

func TestReplyDoesNotShareState(t *testing.T) {
	a := put200.Headers(rateHeaders{Limit: 1}).Body(thingBody{"a"})
	b := put200.Headers(rateHeaders{Limit: 2}).Body(thingBody{"b"})
	if a.Header().Get("X-Rate-Limit") != "1" || b.Header().Get("X-Rate-Limit") != "2" {
		t.Fatalf("headers leak: %v %v", a.Header(), b.Header())
	}

	free := oas.NewResponse[opPut]().Cookie(http.Cookie{Name: "a"})
	c1, c2 := free.Cookie(http.Cookie{Name: "b"}).Build(), free.Cookie(http.Cookie{Name: "c"}).Build()
	if c1.Cookies()[1].Name != "b" || c2.Cookies()[1].Name != "c" {
		t.Fatalf("cookies leak: %v %v", c1.Cookies(), c2.Cookies())
	}
}

func TestDoneReportsMissingParts(t *testing.T) {
	mux := http.NewServeMux()
	m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil)
	m.Require("Things", false)
	oas.Handle(m, putOp, (*putRequest).parse, func(context.Context, putRequest) putResponse { return putResponse{} })

	err := m.Done()
	for _, want := range []string{"service Things is not set", "security scheme Bearer is not set", "security scheme Key is not set"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("error %v, want %q", err, want)
		}
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, goodRequest())
	if w.Code != http.StatusNotFound {
		t.Fatalf("a route was registered: %d", w.Code)
	}
}

// TestContentTypePicksOperation: the most specific declared type that
// accepts the request Content-Type wins; with none, the last operation.
func TestContentTypePicksOperation(t *testing.T) {
	two := []string{"application/xml", "application/json"}
	wild := []string{"*/*", "application/*", "application/xml", "application/json"}
	tests := []struct {
		types []string
		ct    string
		want  string
	}{
		{two, "application/xml; charset=utf-8", "application/xml"},
		{two, "", "application/json"},
		{wild, "application/json", "application/json"},
		{wild, "Application/XML", "application/xml"},
		{wild, "application/pdf", "application/*"},
		{wild, "text/plain", "*/*"},
	}
	for _, tt := range tests {
		mux := http.NewServeMux()
		m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil)
		for _, ct := range tt.types {
			op := oas.Operation{Name: ct, Method: http.MethodPost, Pattern: "/p", ContentType: ct}
			oas.Handle(m, op, func(*putRequest, *oas.Parser) {}, func(context.Context, putRequest) putResponse {
				return oas.NewResponse[opPut]().Status(200).TextHtml().Body(ct).Build()
			}).Free()
		}

		if err := m.Done(); err != nil {
			t.Fatal(err)
		}

		r := httptest.NewRequest(http.MethodPost, "/p", nil)
		r.Header.Set("Content-Type", tt.ct)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Body.String() != tt.want {
			t.Fatalf("content type %q served by %q, want %q", tt.ct, w.Body.String(), tt.want)
		}
	}
}

// TestRequestBody: an optional body may be missing and a required one may
// not; a body must have the declared content type and fit the limit. A
// range read as JSON takes JSON types only: a browser sends the others to
// any site without asking it first.
func TestRequestBody(t *testing.T) {
	tests := []struct {
		name     string
		required bool
		lax      bool
		ct       string
		body     string
		want     string
		declared string
		asIs     bool
	}{
		{"optional missing", false, false, "", "", "<nil>", "", false},
		{"required missing", true, false, "", "", "request body is required", "", false},
		{"wrong content type", false, false, "text/plain", `{"title":"t"}`, `content type "text/plain" is not application/json`, "", false},
		{"no content type", false, false, "", `{"title":"t"}`, `content type "" is not application/json`, "", false},
		{"charset", true, false, "application/json; charset=utf-8", `{"title":"t"}`, "<nil>", "", false},
		{"too large", false, false, "application/json", `{"title":"far too long"}`, "http: request body too large", "", false},
		{"spaces after", true, false, "application/json", "{\"title\":\"t\"} \n", "<nil>", "", false},
		{"data after", true, false, "application/json", `{"title":"t"}{}`, "the body has data after its value", "", false},
		{"data after, lax", true, true, "application/json", `{"title":"t"}{}`, "<nil>", "", false},
		{"range, JSON", true, false, "application/merge-patch+json", `{"title":"t"}`, "<nil>", "*/*", false},
		{"range, text", true, false, "text/plain", `{"title":"t"}`, `content type "text/plain" is not a JSON type`, "*/*", false},
		{"range, form", true, false, "application/x-www-form-urlencoded", `{"title":"t"}`,
			`content type "application/x-www-form-urlencoded" is not a JSON type`, "application/*", false},
		{"range, no content type", true, false, "", `{"title":"t"}`, `content type "" is not a JSON type`, "*/*", false},
		{"range, read as is", true, false, "text/plain", `{"title":"t"}`, "<nil>", "*/*", true},
		{"range, lax", true, true, "text/plain", `{"title":"t"}`, "<nil>", "*/*", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			opts := []oas.Option{oas.BodyLimit(16), oas.PassBadRequests()}
			if tt.lax {
				opts = append(opts, oas.LaxBody())
			}

			m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil, opts...)
			op := oas.Operation{
				Name:         "Post",
				Method:       http.MethodPost,
				Pattern:      "/p",
				ContentType:  cmp.Or(tt.declared, "application/json"),
				BodyRequired: tt.required,
				BodyAsIs:     tt.asIs,
			}
			parse := func(r *putRequest, p *oas.Parser) {
				p.Body(&r.Body, oas.JSON)
				p.Validate(oas.InBody, &r.Body, r.Body.Validate)
			}
			var got error
			oas.Handle(m, op, parse, func(_ context.Context, req putRequest) putResponse {
				got = req.ProcessingResult.Err()

				return oas.NewResponse[opPut]().Status(200).TextHtml().Body("ok").Build()
			}).Free()
			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			r := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader(tt.body))
			r.Header.Set("Content-Type", tt.ct)
			mux.ServeHTTP(httptest.NewRecorder(), r)
			if fmt.Sprint(got) != tt.want {
				t.Fatalf("got %v, want %s", got, tt.want)
			}
		})
	}
}

// TestJSONShape: a JSON body nested deeper than the limit fails before it
// is decoded; brackets in strings do not count. A body within the depth
// whose bytes, counted once per object around them, weigh more than 8
// times the body limit fails too. A key sent twice in one object fails,
// as readers differ on which value wins; a lax mux keeps the last one, as
// encoding/json does.
func TestJSONShape(t *testing.T) {
	nested := func(title string, depth int) string {
		return `{"title":` + title + `,"x":` + strings.Repeat("[", depth-1) + strings.Repeat("]", depth-1) + "}"
	}
	// 33 objects in 199 bytes weigh 3366.
	chain := strings.Repeat(`{"a":`, 33) + "1" + strings.Repeat("}", 33)
	tests := []struct {
		name string
		opts []oas.Option
		body string
		want string
	}{
		{"at the limit", nil, nested(`"t"`, 64), "<nil>"},
		{"past the limit", nil, nested(`"t"`, 65), "the body is nested more than 64 levels deep"},
		{"brackets in a string", nil, nested(`"\\\"[[{{"`, 64), "<nil>"},
		{"own limit", []oas.Option{oas.BodyDepth(2)}, nested(`"t"`, 3), "the body is nested more than 2 levels deep"},
		{"no limit", []oas.Option{oas.BodyDepth(0)}, nested(`"t"`, 500), "<nil>"},
		{"too heavy", []oas.Option{oas.BodyLimit(200)}, chain, "the body nests too much data: 3366 bytes counted once per object or element around them, more than 1600"},
		{"heavy, no body limit", []oas.Option{oas.BodyLimit(0)}, chain, "<nil>"},
		{"heavy array", []oas.Option{oas.BodyLimit(200)}, `{"x":` + strings.Repeat("[", 60) + strings.Repeat("]", 60) + "}", "<nil>"},
		{"key twice", nil, `{"title":"t","title":"u"}`, `an object in the body has the key "title" twice`},
		{"key twice, escaped", nil, `{"title":"t","\u0074itle":"u"}`, `an object in the body has the key "title" twice`},
		{"key twice, nested", nil, `{"title":"t","x":[{"a":1},{"b":{"c":2,"c":3}}]}`, `an object in the body has the key "c" twice`},
		{"key twice, after a nested object", nil, `{"x":{"a":1},"title":"t","x":2}`, `an object in the body has the key "x" twice`},
		{"key in two objects", nil, `{"title":"t","x":{"title":"u"},"y":[{"a":1},{"a":2}]}`, "<nil>"},
		{"key twice, lax", []oas.Option{oas.LaxBody()}, `{"title":"t","title":"u"}`, "<nil>"},
		{"key and string value", nil, `{"title":"title","x":"title"}`, "<nil>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil, append(tt.opts, oas.PassBadRequests())...)
			op := oas.Operation{Name: "Post", Method: http.MethodPost, Pattern: "/p", ContentType: "application/json"}
			var got error
			oas.Handle(m, op, func(r *putRequest, p *oas.Parser) { p.Body(&r.Body, oas.JSON) }, func(_ context.Context, req putRequest) putResponse {
				got = req.ProcessingResult.Err()

				return oas.NewResponse[opPut]().Status(200).TextHtml().Body("ok").Build()
			}).Free()
			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			r := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader(tt.body))
			r.Header.Set("Content-Type", "application/json")
			mux.ServeHTTP(httptest.NewRecorder(), r)
			if fmt.Sprint(got) != tt.want {
				t.Fatalf("got %v, want %s", got, tt.want)
			}
		})
	}
}

// TestXMLShape: an XML body nested deeper than the limit fails before it
// is decoded, and so does one whose bytes, counted once per element around
// them, weigh more than 8 times the body limit. The check of uniqueItems
// encodes the rest of the body again at each level, so a deep body would
// cost seconds of CPU.
func TestXMLShape(t *testing.T) {
	nested := func(depth int) string {
		return "<a><title>t</title>" + strings.Repeat("<x>", depth-1) + strings.Repeat("</x>", depth-1) + "</a>"
	}
	// 34 elements in 239 bytes weigh 4199.
	chain := "<a>" + strings.Repeat("<x>", 33) + "1" + strings.Repeat("</x>", 33) + "</a>"
	tests := []struct {
		name string
		opts []oas.Option
		body string
		want string
	}{
		{"at the limit", nil, nested(64), "<nil>"},
		{"past the limit", nil, nested(65), "the body is nested more than 64 levels deep"},
		{"self-closing", nil, "<a><title>t</title>" + strings.Repeat("<x/>", 100) + "</a>", "<nil>"},
		{"tags in text", nil, "<a><title>&lt;x&gt;&lt;x&gt;</title><![CDATA[<x><x>]]></a>", "<nil>"},
		{"own limit", []oas.Option{oas.BodyDepth(2)}, nested(3), "the body is nested more than 2 levels deep"},
		{"no limit", []oas.Option{oas.BodyDepth(0)}, nested(500), "<nil>"},
		{"too heavy", []oas.Option{oas.BodyLimit(240)}, chain, "the body nests too much data: 4199 bytes counted once per object or element around them, more than 1920"},
		{"heavy, no body limit", []oas.Option{oas.BodyLimit(0)}, chain, "<nil>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil, append(tt.opts, oas.PassBadRequests())...)
			op := oas.Operation{Name: "Post", Method: http.MethodPost, Pattern: "/p", ContentType: "application/xml"}
			var got error
			oas.Handle(m, op, func(r *putRequest, p *oas.Parser) { p.Body(&r.Body, oas.XML) }, func(_ context.Context, req putRequest) putResponse {
				got = req.ProcessingResult.Err()

				return oas.NewResponse[opPut]().Status(200).TextHtml().Body("ok").Build()
			}).Free()
			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			r := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader(tt.body))
			r.Header.Set("Content-Type", "application/xml")
			mux.ServeHTTP(httptest.NewRecorder(), r)
			if fmt.Sprint(got) != tt.want {
				t.Fatalf("got %v, want %s", got, tt.want)
			}
		})
	}
}

// TestXMLEnd: after the root element only spaces, comments and processing
// instructions may come.
func TestXMLEnd(t *testing.T) {
	tests := []struct {
		body string
		ok   bool
	}{
		{"<a>t</a>\n", true},
		{"<a>t</a><!-- c --><?p x?>", true},
		{"<a>t</a>x", false},
		{"<a>t</a><b/>", false},
		{"<a>t</a></b>", false},
	}
	for _, tt := range tests {
		var v struct {
			Text string `xml:",chardata"`
		}
		if err := oas.XML(strings.NewReader(tt.body), &v); (err == nil) != tt.ok || v.Text != "t" {
			t.Errorf("%q: got %q, %v", tt.body, v.Text, err)
		}
	}
}

// TestRawRequest: the service always gets the request and the body bytes,
// and the body can be read again from the request.
func TestRawRequest(t *testing.T) {
	var rec recorder
	r := goodRequest()
	rec.serve(t, r, echo)

	again, err := io.ReadAll(rec.req.Raw().Body)
	if err != nil {
		t.Fatalf("read again: %v", err)
	}

	if string(rec.req.RawBody()) != `{"title":"t"}` || string(again) != `{"title":"t"}` || rec.req.Body.Title != "t" {
		t.Fatalf("raw %q, again %q, body %+v", rec.req.RawBody(), again, rec.req.Body)
	}

	if rec.req.Raw().URL.Path != r.URL.Path {
		t.Fatalf("raw request %v", rec.req.Raw().URL)
	}

	// Each call is a copy: a change to one reaches neither the next call
	// nor the request.
	first := rec.req.Raw()
	first.Header.Set("Authorization", "changed")
	first.URL.Path = "/changed"
	next := rec.req.Raw()
	if next.Header.Get("Authorization") != "Bearer good" || next.URL.Path != r.URL.Path {
		t.Fatalf("a copy changed the request: %v %v", next.Header, next.URL)
	}
}

// TestPathDecoded: a path parameter reaches the service decoded, whether
// the router gives it encoded or not; the items of a list are split before
// they are decoded, so an encoded comma stays in its item. The path func
// gives the value as chi does: encoded when the request has RawPath.
func TestPathDecoded(t *testing.T) {
	tests := []struct {
		path  string
		value string
		items []string
	}{
		{"/p/a%20b,c", "a b,c", []string{"a b", "c"}},
		{"/p/a%2Fb,c%2Cd", "a/b,c,d", []string{"a/b", "c,d"}},
		{"/p/a%25b%2F", "a%b/", []string{"a%b/"}},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			var value string
			var items []string
			mux := http.NewServeMux()
			path := func(r *http.Request, name string) string {
				if r.URL.RawPath != "" {
					return strings.TrimPrefix(r.URL.RawPath, "/p/")
				}

				return r.PathValue(name)
			}
			m := oas.NewMux(stdRouter{mux}, path, nil)
			op := oas.Operation{Name: "P", Method: http.MethodGet, Pattern: "/p/{v}"}
			oas.Handle(m, op, func(_ *putRequest, p *oas.Parser) {
				p.Path("v", &value, oas.Str, oas.Required)
				p.List(oas.InPath, "v", &items, oas.Str, oas.Required)
			}, func(context.Context, putRequest) putResponse {
				return oas.NewResponse[opPut]().Status(204).Build()
			}).Free()
			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if w.Code != http.StatusNoContent || value != tt.value || !slices.Equal(items, tt.items) {
				t.Fatalf("got %d %q %q, want %q %q", w.Code, value, items, tt.value, tt.items)
			}
		})
	}
}

// TestOrDefault: an absent or empty parameter reads its default as if the
// client sent it, in each way a list is sent; a sent value wins.
func TestOrDefault(t *testing.T) {
	tests := []struct {
		query string
		want  string
	}{
		{"", "20 [a b] [x y]"},
		{"?n=&all=&list=", "20 [a b] [x y]"},
		{"?n=3&all=c&all=d&list=z", "3 [c d] [z]"},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			var n int
			var all, list []string
			mux := http.NewServeMux()
			m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil)
			op := oas.Operation{Name: "P", Method: http.MethodGet, Pattern: "/p"}
			oas.Handle(m, op, func(_ *putRequest, p *oas.Parser) {
				p.Query("n", &n, strconv.Atoi, oas.OrDefault("20"))
				p.QueryAll("all", &all, oas.Str, oas.OrDefault("a,b"))
				p.List(oas.InQuery, "list", &list, oas.Str, oas.OrDefault("x,y"))
			}, func(context.Context, putRequest) putResponse {
				return oas.NewResponse[opPut]().Status(204).Build()
			}).Free()
			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/p"+tt.query, nil))
			if got := fmt.Sprint(n, all, list); w.Code != http.StatusNoContent || got != tt.want {
				t.Fatalf("got %d %s, want %s", w.Code, got, tt.want)
			}
		})
	}
}

// TestParseErrorHidesValue: the text of a conversion error, which reaches
// the log line, does not show the value; the value may be a credential.
func TestParseErrorHidesValue(t *testing.T) {
	key := func(raw string) (string, error) {
		return "", fmt.Errorf("bad key %q, %s", raw, raw)
	}
	tests := []struct {
		query string
		want  string
	}{
		{"?n=s3cret", "strconv.Atoi: invalid syntax"},
		{"?list=1,s3cret", "strconv.Atoi: invalid syntax"},
		{"?key=s3cret", `bad key "...", ...`},
		{"?key=s%22c", `bad key "...", ...`},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			var got error
			mux := http.NewServeMux()
			m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil, oas.Observe(oas.ObserverFunc(func(_ context.Context, e oas.Event) {
				if e.Kind == oas.EventParseFailed {
					got = e.Result.Err()
				}
			})))
			op := oas.Operation{Name: "P", Method: http.MethodGet, Pattern: "/p"}
			oas.Handle(m, op, func(_ *putRequest, p *oas.Parser) {
				var n int
				var list []int
				var k string
				p.Query("n", &n, strconv.Atoi, oas.Optional)
				p.List(oas.InQuery, "list", &list, strconv.Atoi, oas.Optional)
				p.Query("key", &k, key, oas.Optional)
			}, func(context.Context, putRequest) putResponse {
				return oas.NewResponse[opPut]().Status(204).Build()
			}).Free()
			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/p"+tt.query, nil))
			if got == nil || got.Error() != tt.want {
				t.Fatalf("got %v, want %s", got, tt.want)
			}
		})
	}
}

type codeBody struct {
	Code int       `json:"code" xml:"code"`
	At   time.Time `json:"at" xml:"at"`
}

type codeRequest struct {
	oas.Request[opPut]
	Body codeBody
}

// TestBodyErrorHidesValue: the text of a body that did not decode does not
// show the value of the field, which may be writeOnly.
func TestBodyErrorHidesValue(t *testing.T) {
	const at = `parsing time "..." as "2006-01-02T15:04:05Z07:00": cannot parse "..." as "2006"`
	tests := []struct {
		ct   string
		body string
		want string
	}{
		{"application/json", `{"code":98765432109876543210}`, "json: cannot unmarshal number into Go struct field codeBody.code of type int"},
		{"application/json", `{"code":4711.5}`, "json: cannot unmarshal number into Go struct field codeBody.code of type int"},
		{"application/json", `{"at":"s3cret"}`, at},
		{"application/xml", `<a><code>4711x</code></a>`, `strconv.ParseInt: parsing "...": invalid syntax`},
		{"application/xml", `<a><at>s3cret</at></a>`, at},
	}
	for _, tt := range tests {
		t.Run(tt.body, func(t *testing.T) {
			var got error
			mux := http.NewServeMux()
			m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, nil, oas.Observe(oas.ObserverFunc(func(_ context.Context, e oas.Event) {
				if e.Kind == oas.EventParseFailed {
					got = e.Result.Err()
				}
			})))
			decode := oas.JSON[codeBody]
			if tt.ct == "application/xml" {
				decode = oas.XML[codeBody]
			}

			op := oas.Operation{Name: "Post", Method: http.MethodPost, Pattern: "/p", ContentType: tt.ct}
			oas.Handle(m, op, func(r *codeRequest, p *oas.Parser) { p.Body(&r.Body, decode) }, func(context.Context, codeRequest) putResponse {
				return oas.NewResponse[opPut]().Status(204).Build()
			}).Free()
			if err := m.Done(); err != nil {
				t.Fatal(err)
			}

			r := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader(tt.body))
			r.Header.Set("Content-Type", tt.ct)
			mux.ServeHTTP(httptest.NewRecorder(), r)
			if got == nil || got.Error() != tt.want {
				t.Fatalf("got %v, want %s", got, tt.want)
			}
		})
	}
}

func TestKeys(t *testing.T) {
	tests := []struct {
		name   string
		data   string
		least  int
		most   int
		closed bool
		known  []string
		want   string
	}{
		{name: "known keys", data: `{"a":1,"b":{"c":2}}`, most: -1, closed: true, known: []string{"a", "b"}},
		{name: "unknown key", data: `{"a":1,"c":2}`, most: -1, closed: true, known: []string{"a", "b"}, want: `"c" is not a property of the object`},
		{name: "key of another case", data: `{"A":1}`, most: -1, closed: true, known: []string{"a"}, want: `"A" is not a property`},
		{name: "no key when closed and empty", data: `{"z":1}`, most: -1, closed: true, want: `"z" is not a property`},
		{name: "any key when open", data: `{"z":1}`, most: -1, known: []string{"a"}},
		{name: "key of another case when open", data: `{"Title":1}`, most: -1, known: []string{"title"}, want: `"Title" is not a property`},
		{name: "key of another case, unicode fold", data: `{"\u212a":1}`, most: -1, known: []string{"k"}, want: `is not a property`},
		{name: "two properties in two cases", data: `{"id":1,"ID":2}`, most: -1, known: []string{"ID", "id"}},
		{name: "too few", data: `{"a":1}`, least: 2, most: -1, want: "the object has 1 properties, fewer than 2"},
		{name: "key twice counts once", data: `{"a":1,"a":2}`, least: 2, most: -1, want: "fewer than 2"},
		{name: "null value counts", data: `{"a":null,"b":null}`, least: 2, most: 2},
		{name: "too many", data: `{"a":1,"b":2}`, most: 1, want: "the object has 2 properties, more than 1"},
		{name: "not an object", data: `null`, least: 1, most: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := oas.Keys([]byte(tt.data), tt.least, tt.most, tt.closed, tt.known...)
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("got %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestIntRange(t *testing.T) {
	if _, err := oas.Int[int8]("127"); err != nil {
		t.Fatalf("127 into int8: %v", err)
	}

	if _, err := oas.Int[int8]("128"); !errors.Is(err, strconv.ErrRange) {
		t.Fatalf("128 into int8: got %v, want a range error", err)
	}
}

// TestFloat: a number parameter is a decimal number; strconv also reads
// hex and digits split by _.
func TestFloat(t *testing.T) {
	for raw, ok := range map[string]bool{"0.5": true, "-1e3": true, "0x1p-1": false, "0X1P-1": false, "1_000": false, "NaN": false, "Inf": false} {
		if _, err := oas.Float[float64](raw); (err == nil) != ok {
			t.Errorf("%s: got %v", raw, err)
		}
	}
}

// TestFormats: the checks of format email and uri.
func TestFormats(t *testing.T) {
	cases := []struct {
		check func(string) bool
		text  string
		want  bool
	}{
		{oas.IsEmail, "a@b.org", true},
		{oas.IsEmail, "a.b", false},
		{oas.IsEmail, "Ann <a@b.org>", false},
		{oas.IsEmail, "<a@b.org>", false},
		{oas.IsURI, "https://a.org/b?c=d", true},
		{oas.IsURI, "urn:isbn:0451450523", true},
		{oas.IsURI, "/b/c", false},
		{oas.IsURI, "https://a.org/b c", false},
	}

	for _, c := range cases {
		if got := c.check(c.text); got != c.want {
			t.Errorf("%q: got %v, want %v", c.text, got, c.want)
		}
	}
}
