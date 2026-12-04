package oas

import (
	"net/http"
	"slices"
	"strings"
)

// reply is the data of a response. Steps copy it by value; maps and slices
// are replaced, never written in place, so a shared status variable stays
// unchanged.
type reply struct {
	status     int
	ct         string
	body       any
	raw        []byte
	headers    http.Header
	cookies    []http.Cookie
	url        string
	set        bool
	undeclared bool
	// cause says why the response is undeclared, when it is more than the
	// status.
	cause error
	// custom is the free response of x-go-generics: the mux checks it
	// against the spec when it is sent.
	custom bool
	// asIs: the body is bytes that go out as they are, whatever the
	// content type says.
	asIs bool
	// empty is what a JSON body that encodes to null goes out as.
	empty string
	fails []Failure
	// allow are the headers a failure status declares: a finisher may set
	// them, the mux sends none.
	allow []string
	// taken are the statuses that a "default" response does not cover.
	taken []int
}

// step is a stage of a response chain. Only this package implements it, so
// a chain can only be built from the steps the generator chose.
type step[S any] interface {
	get() reply
	from(r reply) S
}

// Response is a finished response of the operation K. K is a marker type of
// the generated package, so a response of one operation is not a response
// of another and cannot be converted to one.
//
// The zero Response means "no response": the client gets 500.
type Response[K any] struct {
	r reply
	_ [0]K
}

// Reply starts the response chain S with a status and a content type. The
// generator writes one such variable per declared status.
func Reply[S step[S]](status int, contentType string) S {
	var s S

	return s.from(reply{status: status, ct: contentType, set: true})
}

// Default starts the chain S of the "default" response. taken are the
// statuses that the operation declares itself: each has its own response,
// so the default one does not cover them.
func Default[S step[S]](contentType string, taken ...int) S {
	var s S

	return s.from(reply{ct: contentType, set: true, taken: taken})
}

// Pick returns the candidate whose status is code. All candidates have one
// type, so the compiler checks the body and headers that follow. A code
// that no candidate has gives a response the spec does not declare: the
// client gets 500 and the observer gets EventUndeclared.
func Pick[S step[S]](code int, first S, rest ...S) S {
	if first.get().status == code {
		return first
	}

	for _, s := range rest {
		if s.get().status == code {
			return s
		}
	}

	r := first.get()
	r.status = code
	r.undeclared = true

	return first.from(r)
}

// Status is the HTTP status.
func (x Response[K]) Status() int {
	return x.r.status
}

// ContentType is the content type of the body.
func (x Response[K]) ContentType() string {
	return x.r.ct
}

// Body is the value passed to Body, or nil.
func (x Response[K]) Body() any {
	return x.r.body
}

// BodyBytes is the raw body passed to BodyBytes, or nil.
func (x Response[K]) BodyBytes() []byte {
	return x.r.raw
}

// Header is a copy of the response headers.
func (x Response[K]) Header() http.Header {
	return x.r.headers.Clone()
}

// Cookies is a copy of the response cookies.
func (x Response[K]) Cookies() []http.Cookie {
	return slices.Clone(x.r.cookies)
}

// Err is the error passed to Fail, or nil.
func (x Response[K]) Err() error {
	if len(x.r.fails) == 0 {
		return nil
	}

	return x.r.fails[0].Err
}

// RedirectURL is the redirect target, or "".
func (x Response[K]) RedirectURL() string {
	return x.r.url
}

func (x Response[K]) get() reply {
	return x.r
}

func (Response[K]) from(r reply) Response[K] {
	return Response[K]{r: r}
}

// NotNull makes a JSON body of s that encodes to null, such as a nil list,
// go out as empty, such as [] or {}. The generator gives it to the
// statuses whose schema is a list, a map or bytes that is not nullable:
// null is not a value of such a schema.
func NotNull[S step[S]](s S, empty string) S {
	r := s.get()
	r.empty = empty

	return s.from(r)
}

// Content is the body step of a status with a body of type B.
type Content[K, B any] struct {
	r reply
}

// Body sets the body. It is encoded by the content type of the status.
func (c Content[K, B]) Body(body B) Response[K] {
	r := c.r
	r.body = body

	return Response[K]{r: r}
}

// BodyBytes sets an already encoded body.
func (c Content[K, B]) BodyBytes(body []byte) Response[K] {
	r := c.r
	r.raw = body

	return Response[K]{r: r}
}

// BodyBytesWithEncoding sets an already encoded body and its
// Content-Encoding.
func (c Content[K, B]) BodyBytesWithEncoding(encoding string, body []byte) Response[K] {
	r := c.r
	r.raw = body
	r.headers = withHeader(r.headers, "Content-Encoding", encoding)

	return Response[K]{r: r}
}

func (c Content[K, B]) get() reply {
	return c.r
}

func (Content[K, B]) from(r reply) Content[K, B] {
	return Content[K, B]{r: r}
}

// Binary is the body step of a status whose body goes out as it is: bytes,
// such as application/octet-stream or image/png, or text, such as
// text/plain.
type Binary[K any, B ~[]byte | ~string] struct {
	r reply
}

// Body sets the body. It is written as is.
func (c Binary[K, B]) Body(body B) Response[K] {
	r := c.r
	r.body, r.asIs = []byte(body), true

	return Response[K]{r: r}
}

// BodyBytes sets the body.
func (c Binary[K, B]) BodyBytes(body []byte) Response[K] {
	r := c.r
	r.raw = body

	return Response[K]{r: r}
}

// BodyBytesWithEncoding sets the body and its Content-Encoding.
func (c Binary[K, B]) BodyBytesWithEncoding(encoding string, body []byte) Response[K] {
	r := c.r
	r.raw = body
	r.headers = withHeader(r.headers, "Content-Encoding", encoding)

	return Response[K]{r: r}
}

func (c Binary[K, B]) get() reply {
	return c.r
}

func (Binary[K, B]) from(r reply) Binary[K, B] {
	return Binary[K, B]{r: r}
}

// HeaderSet is a generated struct of the headers one status declares.
// Apply sets the headers it sends and gives the others a nil value: such a
// header is declared, so a finisher may set it, but it is not on the wire.
type HeaderSet interface {
	Apply(dst http.Header)
}

// Headers is the step that sets the declared headers H of a status.
type Headers[H HeaderSet, N step[N]] struct {
	r reply
}

// Headers sets the declared headers.
func (s Headers[H, N]) Headers(headers H) N {
	r := s.r
	r.headers = r.headers.Clone()
	if r.headers == nil {
		r.headers = http.Header{}
	}

	headers.Apply(r.headers)

	var n N

	return n.from(r)
}

// HeaderList is the value of a list header in the simple style of
// OpenAPI: the items, each through str, joined by commas.
func HeaderList[T any](items []T, str func(any) string) string {
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = str(item)
	}

	return strings.Join(parts, ",")
}

func (s Headers[H, N]) get() reply {
	return s.r
}

func (Headers[H, N]) from(r reply) Headers[H, N] {
	return Headers[H, N]{r: r}
}

// Cookies is the step of a status that declares Set-Cookie.
type Cookies[N step[N]] struct {
	r reply
}

// SetCookie sets the cookies of the response.
func (s Cookies[N]) SetCookie(cookies ...http.Cookie) N {
	r := s.r
	r.cookies = append(slices.Clip(r.cookies), cookies...)

	var n N

	return n.from(r)
}

func (s Cookies[N]) get() reply {
	return s.r
}

func (Cookies[N]) from(r reply) Cookies[N] {
	return Cookies[N]{r: r}
}

// Redirect is the step of a 3xx status without a body.
type Redirect[N step[N]] struct {
	r reply
}

// To sets the redirect target.
func (s Redirect[N]) To(url string) N {
	r := s.r
	r.url = url

	var n N

	return n.from(r)
}

func (s Redirect[N]) get() reply {
	return s.r
}

func (Redirect[N]) from(r reply) Redirect[N] {
	return Redirect[N]{r: r}
}

// AnyStatus is the step of the "default" response: the service chooses the
// status, the spec still fixes the body.
type AnyStatus[N step[N]] struct {
	r reply
}

// Status sets the status. A status that the operation declares itself,
// or a code that is not an HTTP status, is undeclared: the client gets 500
// and the observer gets EventUndeclared.
func (s AnyStatus[N]) Status(code int) N {
	r := s.r
	r.status = code
	r.undeclared = !isStatus(code) || slices.Contains(r.taken, code)

	var n N

	return n.from(r)
}

func (s AnyStatus[N]) get() reply {
	return s.r
}

func (AnyStatus[N]) from(r reply) AnyStatus[N] {
	return AnyStatus[N]{r: r}
}

// ResponseBuilder is the free response of an operation marked x-go-generics:
// the status, content type and headers are chosen at run time, the body is
// any value. It exists only where the spec asks for it. The mux checks it
// when it is sent: what the operation does not declare gives the client 500
// and the observer EventUndeclared; with -compat it goes out as it is.
type ResponseBuilder[K any] struct {
	r reply
}

// NewResponse starts a free response with the JSON content type. It has no
// status until Status sets one: without it the client gets 500 and the
// observer EventUndeclared, also with -compat, where v1 panicked.
func NewResponse[K any]() ResponseBuilder[K] {
	return ResponseBuilder[K]{r: reply{ct: "application/json", set: true, custom: true, undeclared: true}}
}

// Status sets the status. A code that is not an HTTP status gives the
// client 500 and the observer EventUndeclared.
func (b ResponseBuilder[K]) Status(code int) ResponseBuilder[K] {
	b.r.status = code
	b.r.undeclared = !isStatus(code)

	return b
}

// ContentType sets the content type.
func (b ResponseBuilder[K]) ContentType(ct string) ResponseBuilder[K] {
	b.r.ct = ct

	return b
}

// ApplicationJson sets the content type application/json.
func (b ResponseBuilder[K]) ApplicationJson() ResponseBuilder[K] {
	return b.ContentType("application/json")
}

// ApplicationXml sets the content type application/xml.
func (b ResponseBuilder[K]) ApplicationXml() ResponseBuilder[K] {
	return b.ContentType("application/xml")
}

// ApplicationOctetStream sets the content type application/octet-stream.
func (b ResponseBuilder[K]) ApplicationOctetStream() ResponseBuilder[K] {
	return b.ContentType("application/octet-stream")
}

// ApplicationFormUrlencoded sets the content type
// application/x-www-form-urlencoded.
func (b ResponseBuilder[K]) ApplicationFormUrlencoded() ResponseBuilder[K] {
	return b.ContentType("application/x-www-form-urlencoded")
}

// TextPlain sets the content type text/plain.
func (b ResponseBuilder[K]) TextPlain() ResponseBuilder[K] {
	return b.ContentType("text/plain")
}

// TextHtml sets the content type text/html.
func (b ResponseBuilder[K]) TextHtml() ResponseBuilder[K] {
	return b.ContentType("text/html")
}

// TextCsv sets the content type text/csv.
func (b ResponseBuilder[K]) TextCsv() ResponseBuilder[K] {
	return b.ContentType("text/csv")
}

// Body sets the body.
func (b ResponseBuilder[K]) Body(body any) ResponseBuilder[K] {
	b.r.body = body

	return b
}

// BodyAny sets the body. It is the same as Body.
func (b ResponseBuilder[K]) BodyAny(body any) ResponseBuilder[K] {
	return b.Body(body)
}

// BodyRaw sets an already encoded body.
func (b ResponseBuilder[K]) BodyRaw(raw []byte) ResponseBuilder[K] {
	b.r.raw = raw

	return b
}

// Header sets a header.
func (b ResponseBuilder[K]) Header(key string, value string) ResponseBuilder[K] {
	b.r.headers = withHeader(b.r.headers, key, value)

	return b
}

// Cookie adds a cookie.
func (b ResponseBuilder[K]) Cookie(c http.Cookie) ResponseBuilder[K] {
	b.r.cookies = append(slices.Clip(b.r.cookies), c)

	return b
}

// Redirect sets the redirect target. It takes effect with a 301, 302, 303,
// 307 or 308 status only.
func (b ResponseBuilder[K]) Redirect(url string) ResponseBuilder[K] {
	b.r.url = url

	return b
}

// Build finishes the response.
func (b ResponseBuilder[K]) Build() Response[K] {
	return Response[K]{r: b.r}
}

func withHeader(h http.Header, key string, value string) http.Header {
	h = h.Clone()
	if h == nil {
		h = http.Header{}
	}

	h.Set(key, value)

	return h
}
