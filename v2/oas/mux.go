package oas

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mikekonan/go-oas3/v2/internal/media"
)

// Router is where the mux registers its handlers. chi.Router implements it.
type Router interface {
	Method(method string, pattern string, h http.Handler)
}

// PathFunc reads a path parameter from a request, such as chi.URLParam. It
// gives the value as it stands in the path that the router matched: still
// percent-encoded when the request has r.URL.RawPath, decoded when it has
// not, as chi does. The parser decodes it.
type PathFunc func(r *http.Request, name string) string

// Operation describes one operation of the spec. The generator writes one
// per operation; observers and wrappers read it.
type Operation struct {
	Name    string
	Method  string
	Pattern string
	Tags    []string
	// ContentType is the content type of the request body, or "".
	ContentType string
	// BodyRequired is true when the spec requires the request body. An
	// optional body that the client did not send stays zero.
	BodyRequired bool
	// BodyAsIs is true when the request body is read as it is, as bytes or
	// a string, and not decoded.
	BodyAsIs bool
	// Security lists the requirement branches: any branch passes when all
	// of its schemes pass.
	Security [][]SecurityScheme
	// Scopes are the scopes each scheme requires, when the spec lists any.
	Scopes            map[SecurityScheme][]string
	SkipSecurityCheck bool
	// NoContent is true when no response of the operation declares a body.
	// The body of such a response is never written.
	NoContent bool
	// Audience is the x-audience of the operation or of the spec.
	Audience Audience
	// Extensions are the x-* keys of the operation as JSON, without the
	// x-go-* keys of the generator.
	Extensions map[string]json.RawMessage
}

// Option configures a Mux.
type Option func(m *Mux)

// Mux collects the operations of a generated package and registers them on
// a Router when Done is called.
type Mux struct {
	router     Router
	path       PathFunc
	observers  []Observer
	wraps      []func(op Operation, next http.Handler) http.Handler
	routeBy    func(op Operation) Router
	failures   FailureResponder
	classifier Classifier
	pass       map[string]bool
	passAll    bool
	// skip has the services that Skip names, true once Mount checked one.
	skip      map[string]bool
	schemes   map[SecurityScheme]scheme
	tracer    Tracer
	bodyLimit int64
	bodyDepth int
	laxBody   bool
	routes    []*route
	errs      []error
}

type route struct {
	op    Operation
	fails []FailStatus
	pass  bool
	// steps are the names of the steps of the route, which do not run on a
	// request that does not parse.
	steps    []string
	branches [][]scheme
	// answers are the statuses the steps and the free response of the
	// route may answer with.
	answers []statusSpec
	// free lets the free response send what answers does not have (-compat).
	free bool
	// guarded are the schemes with a typed guard. A route with guards checks
	// security after parsing; one without uses the CheckFunc of each scheme.
	guarded []SecurityScheme
	// marked is true when the spec marks fields of the operation; sent and
	// bodies are the marked fields of the response.
	marked bool
	sent   []Field[*Outgoing]
	bodies []func(body any, s *values)
	serve  func(w http.ResponseWriter, r *http.Request, rt *route)
}

// call is the state of one request.
type call struct {
	ctx    context.Context
	r      *http.Request
	op     *Operation
	rt     *route
	m      *Mux
	finish []pass
	// What EventDone reports: the marked values, the span, the start, the
	// status on the wire and the first failure.
	f      *values
	span   Span
	began  time.Time
	w      http.ResponseWriter
	status int
	body   any
	sent   []byte
	class  Class
	err    error
	// in is the request body, takeRaw reads the raw fields for EventDone.
	in      *payload
	takeRaw func()
}

var (
	errNilResponse      = errors.New("service returned a nil response")
	errStatusUndeclared = errors.New("the status is not declared")
	errBodyRequired     = errors.New("request body is required")
)

// defaultBodyLimit is the size of a request body that BodyLimit does not
// change, and defaultBodyDepth the nesting that BodyDepth does not change.
// A JSON or XML body may weigh bodyWeight times the body limit, see
// nesting.
const (
	defaultBodyLimit = 10 << 20
	defaultBodyDepth = 64
	bodyWeight       = 8
)

// NewMux starts a mux on r. path reads path parameters. failures answers
// failed requests; nil answers with the first failure as it is, which only
// suits handlers that send failures without a body.
func NewMux(r Router, path PathFunc, failures FailureResponder, opts ...Option) *Mux {
	m := &Mux{router: r, path: path, failures: failures, schemes: map[SecurityScheme]scheme{}, pass: map[string]bool{}, skip: map[string]bool{}, bodyLimit: defaultBodyLimit, bodyDepth: defaultBodyDepth}
	for _, opt := range opts {
		opt(m)
	}

	return m
}

// Observe sends every event of every operation to the observers. Nil
// observers are skipped.
func Observe(observers ...Observer) Option {
	return func(m *Mux) {
		for _, o := range observers {
			if o != nil {
				m.observers = append(m.observers, o)
			}
		}
	}
}

// Skip leaves out the services of the named tags: Mount does not require
// them, nor the guards and steps that only their operations run, and
// registers none of their routes. The handlers of another version may serve
// those routes on the same router while a spec moves one tag at a time. A
// name that is not a service of the spec, or a service that is set, is an
// error of Mount: the list stays what is left to move.
func Skip(services ...string) Option {
	return func(m *Mux) {
		for _, s := range services {
			m.skip[s] = false
		}
	}
}

// Wrap puts middleware around the handler of every operation. The first
// Wrap is the outermost.
func Wrap(wrap func(op Operation, next http.Handler) http.Handler) Option {
	return func(m *Mux) {
		m.wraps = append(m.wraps, wrap)
	}
}

// RouteBy picks the router of each operation, for example a sub-router
// with its own middleware. A nil result means the router of NewMux.
func RouteBy(pick func(op Operation) Router) Option {
	return func(m *Mux) {
		m.routeBy = pick
	}
}

// BodyLimit sets the largest request body in bytes; 0 or less means no
// limit. The default is 10 MiB. The mux reads the body after the guards,
// but a guard that calls RawBody, for example to check a signature, reads
// it for every request it sees, so without a limit anyone can make the
// service hold any amount of data. A larger body fails as Invalid; its
// error is *http.MaxBytesError. A JSON or XML body also fails when its
// bytes, each counted once for every object or element around it, come to
// more than 8 times the limit: see BodyDepth.
func BodyLimit(n int64) Option {
	return func(m *Mux) {
		m.bodyLimit = n
	}
}

// BodyDepth sets the deepest nesting of objects and arrays in a JSON
// request body, and of elements in an XML one; 0 or less means no limit.
// The default is 64. A deeper body fails as Invalid before it is decoded.
// The decoder of a type that holds itself, such as a tree, reads the rest
// of a JSON body again at each level, and the check of uniqueItems or of
// the required keys of a map encodes the whole list or map again at each
// level, so without a limit one deep body costs seconds of CPU. The
// guards run before the body is read, so only a request they let in can
// cost that. Within the depth a large body nested deep still costs work
// per level, so BodyLimit bounds the weight of the body as well.
func BodyDepth(n int) Option {
	return func(m *Mux) {
		m.bodyDepth = n
	}
}

// LaxBody reads request bodies as go-oas3 v1 did: under any content type,
// and an empty body is decoded like any other, so an optional body that is
// not sent fails to decode. The generator passes it with -compat.
func LaxBody() Option {
	return func(m *Mux) {
		m.laxBody = true
	}
}

// Scheme registers how the security scheme name is read and checked.
func (m *Mux) Scheme(name SecurityScheme, extract Extractor, check CheckFunc) {
	m.schemes[name] = scheme{name: name, extract: extract, check: check}
}

// Require records an error when a service is missing. It returns ok, so
// the generated code skips the operations of a missing service.
func (m *Mux) Require(name string, ok bool) bool {
	err := fmt.Errorf("service %s is not set", name)
	// Several tags may require one value, such as Transforms: it is
	// reported once.
	if !ok && !slices.ContainsFunc(m.errs, func(e error) bool { return e.Error() == err.Error() }) {
		m.errs = append(m.errs, err)
	}

	return ok
}

// Service is Require for the service of a tag, which Skip may leave out.
func (m *Mux) Service(name string, ok bool) bool {
	if _, skipped := m.skip[name]; !skipped {
		return m.Require(name, ok)
	}

	m.skip[name] = true
	if ok {
		m.errs = append(m.errs, fmt.Errorf("Skip: service %s is set", name))
	}

	return false
}

// Done checks the operations and registers them. Nothing is registered
// when there is an error.
func (m *Mux) Done() error {
	for _, rt := range m.routes {
		m.resolve(rt)
		rt.pass = m.passAll || m.pass[rt.op.Name]
		// A passed bad request would reach the handler without the steps,
		// such as a check of access or idempotency.
		if rt.pass && len(rt.steps) > 0 {
			m.errs = append(m.errs, fmt.Errorf("PassBadRequests: operation %s has steps (%s), which do not run on a bad request: name the operations without steps",
				rt.op.Name, strings.Join(rt.steps, ", ")))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(m.pass)) {
		if !slices.ContainsFunc(m.routes, func(rt *route) bool { return rt.op.Name == name }) {
			m.errs = append(m.errs, fmt.Errorf("PassBadRequests: operation %s is not in the spec", name))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(m.skip)) {
		if !m.skip[name] {
			m.errs = append(m.errs, fmt.Errorf("Skip: service %s is not in the spec", name))
		}
	}

	if err := errors.Join(m.errs...); err != nil {
		return err
	}

	type key struct{ method, pattern string }

	groups := map[key][]*route{}
	var order []key
	for _, rt := range m.routes {
		k := key{rt.op.Method, rt.op.Pattern}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}

		groups[k] = append(groups[k], rt)
	}

	for _, k := range order {
		rts := groups[k]
		m.pick(rts[0].op).Method(k.method, k.pattern, m.byContentType(rts))
	}

	return nil
}

// Handle adds an operation. parse fills the request, serve is the method of
// the service. The types of both bind the request and the response to the
// operation, so a service method of another operation does not compile.
// fails are the statuses the spec declares for failures of the operation.
//
// A request that fails parsing or security is answered here, unless
// PassBadRequests names the operation. A parameter that does not parse is
// Invalid, a request without credentials is Unauthorized, and a guard
// error has the class that classify gives it. PassBadRequests never lets a request past a typed guard.
//
// The cheap checks come first: the credentials, the parameters, the steps
// before security, the guards. The body is read and decoded only for a
// request that passed them, so a caller without a good credential cannot
// make the service read or decode a large body.
func Handle[Req any, K any, P interface {
	*Req
	meta() *RequestMeta
}](m *Mux, op Operation, parse func(req P, p *Parser), serve func(ctx context.Context, req Req) Response[K], fails ...FailStatus) *Route[P] {
	h := &Route[P]{}
	h.rt = &route{op: op, fails: fails, serve: func(w http.ResponseWriter, r *http.Request, rt *route) {
		defer r.Body.Close()

		var req Req
		c := m.start(w, r, rt)
		defer c.end()

		meta := P(&req).meta()
		p := m.begin(c, rt, meta)
		if c.f != nil {
			c.takeRaw = func() { take(c.f, P(&req), h.in, inRaw) }
		}

		if !h.present(c) {
			c.emit(Event{Kind: EventSecurityFailed, Err: ErrNoCredentials})
			c.respond(w, failed(Failure{Err: ErrNoCredentials}))

			return
		}

		// The first pass of parse reads the parameters. A request whose
		// parameters did not parse still meets its guards, so the
		// FailureResponder can choose between the two failures. The
		// handler never sees it.
		var fs []Failure
		parse(&req, p)
		switch {
		case !p.failed:
			if c.f != nil {
				take(c.f, P(&req), h.in, inParams)
			}

			if !h.stepsAt(c, w, &req, BeforeSecurity) {
				return
			}
		case !rt.pass:
			fs = append(fs, badRequest(meta.ProcessingResult))
		}

		results, err := h.secure(c, &req)
		if err != nil {
			fs = append(fs, Failure{Err: err})
		}

		if len(fs) > 0 {
			c.respond(w, failed(fs...))

			return
		}

		p.release()
		parse(&req, p)
		switch {
		case !p.failed:
			c.emit(Event{Kind: EventParsed})
			if c.f != nil {
				take(c.f, P(&req), h.in, inBody)
			}
		case !rt.pass:
			// The parameters passed, or the request would be answered
			// above: the body failed.
			c.respond(w, failed(badRequest(meta.ProcessingResult)))

			return
		}

		if results != nil {
			meta.SecurityCheckResults = results
		}

		if !p.failed && !h.stepsAt(c, w, &req, AfterSecurity) {
			return
		}

		c.respond(w, serve(c.ctx, req).r)
	}}
	m.routes = append(m.routes, h.rt)

	return h
}

// begin starts the parser on the parameters; the body waits for the
// guards. The body of an operation that declares one is read on first use:
// by release, or by a guard or a step that asks for RawBody. A route
// without typed guards checks security here, with the CheckFunc of each
// scheme, before anything else of the request is read. The decoder would
// read the whole body anyway, so keeping the bytes for RawBody costs one
// copy at most.
func (m *Mux) begin(c *call, rt *route, meta *RequestMeta) *Parser {
	meta.raw, meta.op = c.r, c.op
	p := &Parser{c: c, meta: meta, path: m.path}
	if rt.op.ContentType != "" {
		meta.body = &payload{read: func() ([]byte, error) { return m.readBody(c) }}
		c.in = meta.body
	}

	if len(rt.op.Security) == 0 || len(rt.guarded) > 0 {
		return p
	}

	results, ok := checkSecurity(c, rt.branches, rt.op.SkipSecurityCheck)
	meta.SecurityCheckResults = results
	if !ok {
		p.fail(Event{Kind: EventSecurityFailed}, SecurityParseFailed, errFailedPassingSecurityChecks)

		return p
	}

	c.emit(Event{Kind: EventSecurityPassed})

	return p
}

// readBody reads the request body up to the limit. A body whose
// Content-Length is over the limit is not read at all.
func (m *Mux) readBody(c *call) ([]byte, error) {
	if m.bodyLimit > 0 && c.r.ContentLength > m.bodyLimit {
		return nil, &http.MaxBytesError{Limit: m.bodyLimit}
	}

	r := io.Reader(c.r.Body)
	if m.bodyLimit > 0 {
		r = http.MaxBytesReader(c.w, c.r.Body, m.bodyLimit)
	}

	data, err := io.ReadAll(r)
	c.r.Body = io.NopCloser(bytes.NewReader(data))

	return data, err
}

// contentType checks the Content-Type of a body that was sent. A browser
// sends a form, text/plain or no content type to any site without asking
// it first, so a JSON body under another content type is how a page forges
// a request. A range such as */* that is read as JSON takes JSON types
// only.
func (m *Mux) contentType(c *call, sent bool) error {
	want, got := c.op.ContentType, c.r.Header.Get("Content-Type")
	switch {
	case !sent || m.laxBody:
		return nil
	case !accepts(want, got):
		return fmt.Errorf("content type %q is not %s", got, want)
	case media.Of(want) == media.JSON && !c.op.BodyAsIs && media.Of(got) != media.JSON:
		return fmt.Errorf("content type %q is not a JSON type", got)
	}

	return nil
}

// checkBody checks a body that was read before it is decoded: its content
// type, then how deep it nests and how much data it nests, then the keys
// of its JSON objects.
func (m *Mux) checkBody(c *call, data []byte) error {
	if err := m.contentType(c, len(data) > 0); err != nil {
		return err
	}

	readJSON := media.Of(c.op.ContentType) == media.JSON && !c.op.BodyAsIs
	var deepest int
	var weight int64
	switch {
	case readJSON:
		deepest, weight = nesting(data)
	case media.Of(c.op.ContentType) == media.XML && !c.op.BodyAsIs:
		deepest, weight = xmlNesting(data)
	}

	switch {
	case m.bodyDepth > 0 && deepest > m.bodyDepth:
		return fmt.Errorf("the body is nested more than %d levels deep", m.bodyDepth)
	case m.bodyLimit > 0 && weight > bodyWeight*m.bodyLimit:
		return fmt.Errorf("the body nests too much data: %d bytes counted once per object or element around them, more than %d", weight, bodyWeight*m.bodyLimit)
	case !m.laxBody && readJSON:
		if key, ok := repeatedKey(data); ok {
			return fmt.Errorf("an object in the body has the key %s twice", strconv.Quote(key))
		}
	}

	return nil
}

// nesting gives how deep objects and arrays nest in the JSON text data,
// and its weight: each byte counted once for every object around it. The
// decoder of a type with its own UnmarshalJSON reads the bytes of its
// object again, so the weight is about the work of decoding data. data
// need not be valid: the decoder checks that.
func nesting(data []byte) (deepest int, weight int64) {
	depth, objects, inString, escaped := 0, 0, false, false
	for _, b := range data {
		weight += int64(objects)
		if inString {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				inString = false
			}

			continue
		}

		switch b {
		case '"':
			inString = true
		case '{':
			objects++
			depth++
		case '[':
			depth++
		case '}':
			objects = max(objects-1, 0)
			depth = max(depth-1, 0)
		case ']':
			depth = max(depth-1, 0)
		}

		deepest = max(deepest, depth)
	}

	return deepest, weight
}

// xmlNesting is nesting for the XML text data: how deep elements nest,
// and each byte counted once for every element around it. A list with
// uniqueItems, or a map with required keys, is encoded again whole by its
// check at each level, so the weight is about the work of those checks.
// data need not be valid: the decoder checks that.
func xmlNesting(data []byte) (deepest int, weight int64) {
	d := xml.NewDecoder(bytes.NewReader(data))
	var starts []int64
	for {
		at := d.InputOffset()
		tok, err := d.RawToken()
		if err != nil {
			return deepest, weight
		}

		_, start := tok.(xml.StartElement)
		_, end := tok.(xml.EndElement)
		switch n := len(starts); {
		case start:
			starts = append(starts, at)
			deepest = max(deepest, len(starts))
		case end && n > 0:
			weight += d.InputOffset() - starts[n-1]
			starts = starts[:n-1]
		}
	}
}

// repeatedKey finds a key that one object in the JSON text data has twice.
// encoding/json keeps the last value of such a key and many other readers
// keep the first, so a proxy, a log or a signature check in front of the
// service may see one body and the service another. data need not be
// valid: the decoder reports that.
func repeatedKey(data []byte) (string, bool) {
	type level struct {
		keys map[string]bool // nil in an array
		key  bool            // the next token of the object is a key
	}

	var stack []level
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		t, err := dec.Token()
		if err != nil {
			return "", false
		}

		if n := len(stack); n > 0 && stack[n-1].key && t != json.Delim('}') {
			key, _ := t.(string)
			if stack[n-1].keys[key] {
				return key, true
			}

			stack[n-1].keys[key] = true
			stack[n-1].key = false

			continue
		}

		switch t {
		case json.Delim('{'):
			stack = append(stack, level{keys: map[string]bool{}, key: true})

			continue
		case json.Delim('['):
			stack = append(stack, level{})

			continue
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		}

		if n := len(stack); n > 0 && stack[n-1].keys != nil {
			stack[n-1].key = true
		}
	}
}

// accepts tells whether a body of content type got may go to an operation
// that declares want, such as application/json or application/*.
func accepts(want string, got string) bool {
	w := declared(want)
	if w == "*/*" {
		return true
	}

	g, _, err := mime.ParseMediaType(got)
	if err != nil {
		return false
	}

	if t, ok := strings.CutSuffix(w, "/*"); ok {
		return strings.HasPrefix(g, t+"/")
	}

	return g == w
}

// specific ranks a declared content type: */* lowest, then type/*, then
// an exact type.
func specific(want string) int {
	w := declared(want)
	switch {
	case w == "*/*":
		return 0
	case strings.HasSuffix(w, "/*"):
		return 1
	default:
		return 2
	}
}

// declared is the content type want without its parameters, in lower case.
func declared(want string) string {
	w, _, err := mime.ParseMediaType(want)
	if err != nil {
		return strings.ToLower(want)
	}

	return w
}

// resolve turns the scheme names of an operation into schemes.
func (m *Mux) resolve(rt *route) {
	rt.branches = make([][]scheme, 0, len(rt.op.Security))
	for _, names := range rt.op.Security {
		branch := make([]scheme, 0, len(names))
		for _, name := range names {
			s, ok := m.schemes[name]
			switch {
			case !ok || s.extract == nil || len(rt.guarded) == 0 && s.check == nil:
				m.errs = append(m.errs, fmt.Errorf("operation %s: security scheme %s is not set", rt.op.Name, name))

				continue
			case len(rt.guarded) > 0 && !slices.Contains(rt.guarded, name):
				m.errs = append(m.errs, fmt.Errorf("operation %s: security scheme %s has no guard", rt.op.Name, name))

				continue
			}

			branch = append(branch, s)
		}

		rt.branches = append(rt.branches, branch)
	}
}

func (m *Mux) pick(op Operation) Router {
	if m.routeBy != nil {
		if r := m.routeBy(*op.clone()); r != nil {
			return r
		}
	}

	return m.router
}

func (m *Mux) wrap(rt *route) http.Handler {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt.serve(w, r, rt)
	})
	for i := len(m.wraps) - 1; i >= 0; i-- {
		h = m.wraps[i](*rt.op.clone(), h)
	}

	return h
}

// byContentType serves one method and pattern. When several operations
// share them, the request Content-Type picks one; the last is the default.
func (m *Mux) byContentType(rts []*route) http.Handler {
	handlers := make([]http.Handler, len(rts))
	for i, rt := range rts {
		handlers[i] = m.wrap(rt)
	}

	if len(rts) == 1 {
		return handlers[0]
	}

	// The most specific declared type that accepts the request wins, so
	// application/* does not take a body that application/json declares.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ct := r.Header.Get("Content-Type")
		best, rank := len(handlers)-1, -1
		for i, rt := range rts {
			if n := specific(rt.op.ContentType); n > rank && accepts(rt.op.ContentType, ct) {
				best, rank = i, n
			}
		}

		handlers[best].ServeHTTP(w, r)
	})
}

// classify is the class of an error: the mark of Deny or Forbid, then the
// classifier, then Unauthorized for ErrNoCredentials and Internal for the
// rest.
func (m *Mux) classify(err error) Class {
	if r, ok := errors.AsType[*refusal](err); ok {
		return r.class
	}

	if m.classifier != nil {
		if class := m.classifier.Classify(err); class != 0 {
			return class
		}
	}

	if errors.Is(err, ErrNoCredentials) {
		return Unauthorized
	}

	return Internal
}

func (c *call) emit(e Event) {
	e.Op, e.Request = c.op.clone(), c.r
	for _, o := range c.m.observers {
		o.Observe(c.ctx, e)
	}
}

// respond writes the response the way go-oas3 v1 did, event for event.
func (c *call) respond(w http.ResponseWriter, x reply) {
	if !x.set {
		c.fail(w, Event{Kind: EventMarshalFailed, Err: errNilResponse})

		return
	}

	if len(x.fails) > 0 {
		x = c.failure(x.fails)
	}

	if x.custom && !x.undeclared {
		x = c.custom(x)
	}

	if x.undeclared {
		c.fail(w, Event{Kind: EventUndeclared, Status: x.status, Err: cmp.Or(x.cause, fmt.Errorf("status %d is not declared", x.status))})

		return
	}

	h := w.Header()
	for k, vs := range x.headers {
		h[k] = vs
	}

	for i := range x.cookies {
		http.SetCookie(w, &x.cookies[i])
	}

	if x.url != "" && isRedirect(x.status) {
		if !c.finished(w, x, nil) {
			return
		}

		c.emit(Event{Kind: EventRedirect, URL: x.url})
		c.status, c.body = x.status, x.body
		http.Redirect(w, c.r, x.url, x.status)
		c.emit(Event{Kind: EventCompleted})

		return
	}

	c.emit(Event{Kind: EventHandled})

	// HTTP has no body on 204 and 304: net/http fails the write, and a
	// Content-Type would name a body that is not there.
	if c.op.NoContent || x.status == http.StatusNoContent || x.status == http.StatusNotModified {
		x.body = nil
		if !c.finished(w, x, nil) {
			return
		}

		c.status, c.body = x.status, x.body
		w.WriteHeader(x.status)
		c.emit(Event{Kind: EventCompleted})

		return
	}

	body, ok := c.encode(w, x)
	if !ok || !c.finished(w, x, body) {
		return
	}

	if x.ct != "" {
		h.Set("Content-Type", c.m.wireType(x))
	}

	c.status, c.body, c.sent = x.status, x.body, body
	w.WriteHeader(x.status)
	c.write(w, body)
}

// custom checks the free response of x-go-generics against what the
// operation declares. A Content-Type set as a header counts as the content
// type. With Free (-compat) the response goes out unchanged, as v1 sent it,
// and only the observer hears of what is not declared.
func (c *call) custom(x reply) reply {
	y := x
	y.headers = x.headers.Clone()
	if ct := y.headers.Get("Content-Type"); ct != "" {
		y.ct = cmp.Or(y.ct, ct)
		y.headers.Del("Content-Type")
	}

	err := c.rt.admit(&y, x.body != nil || len(x.raw) > 0)
	switch {
	case c.rt.free:
		if err != nil {
			c.emit(Event{Kind: EventUndeclared, Status: x.status, Err: err})
		}

		return x
	case err != nil:
		x.undeclared, x.cause = true, err

		return x
	}

	return y
}

// encode runs before WriteHeader, so a failure can still become a 500.
func (c *call) encode(w http.ResponseWriter, x reply) ([]byte, bool) {
	if x.body == nil {
		return x.raw, true
	}

	body, err := encodeBody(x, c.m.laxBody)
	if err != nil {
		c.fail(w, Event{Kind: EventMarshalFailed, Err: err})

		return nil, false
	}

	c.emit(Event{Kind: EventMarshaled})

	return body, true
}

func (c *call) write(w http.ResponseWriter, body []byte) {
	if len(body) > 0 {
		n, err := w.Write(body)
		if err != nil {
			c.emit(Event{Kind: EventWriteFailed, Written: n, Err: err})

			return
		}

		c.emit(Event{Kind: EventWritten, Written: n})
	}

	c.emit(Event{Kind: EventCompleted})
}

// failure answers the failures of a request. The FailureResponder picks the
// failure, its status and what its body shows; the observer gets the cause
// of the one picked. A status that the operation does not declare, also
// through "default", goes out without a body, and the observer gets
// EventUndeclared. Only a status outside 400-599 is not a failure: that is
// a bug of the FailureResponder, and the client gets 500.
func (c *call) failure(fs []Failure) reply {
	for i := range fs {
		fs[i] = c.settle(fs[i])
	}

	f := fs[0]
	if c.m.failures != nil {
		f = c.settle(c.m.failures.Respond(c.ctx, *c.op.clone(), fs))
	}

	c.failed(f.Class, f.Err)

	st, ok := declaredFail(c.rt.fails, f.Status)
	if !ok && (f.Status < 400 || f.Status > 599) {
		c.emit(Event{Kind: EventFailed, Status: http.StatusInternalServerError, Class: f.Class, Err: f.Err})

		return reply{status: f.Status, set: true, undeclared: true}
	}

	c.emit(Event{Kind: EventFailed, Status: f.Status, Class: f.Class, Err: f.Err})
	if !ok {
		c.emit(Event{Kind: EventUndeclared, Status: f.Status, Err: fmt.Errorf("status %d is not declared", f.Status)})

		return reply{status: f.Status, set: true}
	}

	x := reply{status: f.Status, ct: st.ct, set: true, allow: st.headers}
	if st.body != nil {
		x.body = st.body(c.ctx, *c.op.clone(), f)
	}

	return x
}

// settle fills the class of a failure from classify and its status
// from the class, when they are not set.
func (c *call) settle(f Failure) Failure {
	if f.Class == 0 {
		f.Class = c.m.classify(f.Err)
	}

	if f.Status == 0 {
		_, f.Status, _ = pickFail(c.rt.fails, f.Class)
	}

	return f
}

func (c *call) fail(w http.ResponseWriter, e Event) {
	e.Writer = w
	c.emit(e)
	c.failed(Internal, e.Err)
	c.status, c.body, c.sent = http.StatusInternalServerError, nil, nil
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// failed keeps the first failure of the request for EventDone.
func (c *call) failed(class Class, err error) {
	if c.err == nil {
		c.class, c.err = class, err
	}
}

// encodeBody writes the body by the kind of its content type. JSON and XML
// are encoded; other kinds take bytes or a string as they are, and text
// also takes a value that fmt prints. lax keeps the rules of v1.
func encodeBody(x reply, lax bool) ([]byte, error) {
	if lax {
		return encodeV1(x.ct, x.body)
	}

	if b, ok := bytesOf(x.body); ok && x.asIs {
		return b, nil
	}

	kind := media.Of(x.ct)
	switch kind {
	case media.JSON:
		out, err := json.Marshal(x.body)
		if err == nil && x.empty != "" && string(out) == "null" {
			return []byte(x.empty), nil
		}

		return out, err
	case media.XML:
		return xml.Marshal(x.body)
	}

	if b, ok := bytesOf(x.body); ok {
		return b, nil
	}

	if s, ok := x.body.(string); ok {
		return []byte(s), nil
	}

	if kind == media.Text {
		return fmt.Append(nil, x.body), nil
	}

	return nil, fmt.Errorf("%s body is not bytes or a string", x.ct)
}

// bytesOf is the body as bytes when it is bytes: a []byte, or a Base64,
// which a value of format byte is in a spec with XML.
func bytesOf(body any) ([]byte, bool) {
	if b, ok := body.(Base64); ok {
		return b, true
	}

	b, ok := body.([]byte)

	return b, ok
}

// wireType is the Content-Type of the response. A range such as */* is not
// a type a client can read, so it goes out as the type the body has.
func (m *Mux) wireType(x reply) string {
	switch {
	case m.laxBody || !media.Wildcard(x.ct):
		return x.ct
	case x.asIs && media.Of(x.ct) == media.Text:
		return "text/plain"
	case x.asIs:
		return "application/octet-stream"
	default:
		return "application/json"
	}
}

// encodeV1 is how v1 wrote a body: only these exact content types, JSON for
// the rest.
func encodeV1(ct string, body any) ([]byte, error) {
	switch ct {
	case "application/xml":
		return xml.Marshal(body)
	case "application/octet-stream":
		b, ok := body.([]byte)
		if !ok {
			return nil, errors.New("body is not []byte")
		}

		return b, nil
	case "text/html":
		return fmt.Append(nil, body), nil
	default:
		return json.Marshal(body)
	}
}

// isStatus is true for the codes that OpenAPI can declare, 1XX to 5XX.
// isStatus tells whether a handler can end a request with code. net/http
// sends a 1xx before the response and then 200, and 101 needs the
// connection, which a handler does not get.
func isStatus(code int) bool {
	return code >= 200 && code <= 599
}

func isRedirect(status int) bool {
	switch status {
	case 301, 302, 303, 307, 308:
		return true
	default:
		return false
	}
}

// badRequest is the failure of a request that did not parse or did not
// pass security. Its error keeps the text of go-oas3 v1.
func badRequest(res RequestProcessingResult) Failure {
	f := Failure{Class: Invalid, In: res.In(), Field: res.Field(), Err: res.Err()}
	if res.Type() == SecurityParseFailed || res.Type() == SecurityCheckFailed {
		f.Class = Unauthorized
	}

	return f
}

// failed is a reply that answers failures.
func failed(fs ...Failure) reply {
	return reply{set: true, fails: fs}
}

// clone copies the operation with its slices and maps. Every request
// shares the operation of its route, so service code gets a copy: a change
// to it changes nothing for the route or for other requests.
func (o *Operation) clone() *Operation {
	out := *o
	out.Tags = slices.Clone(o.Tags)
	out.Security = slices.Clone(o.Security)
	for i := range out.Security {
		out.Security[i] = slices.Clone(out.Security[i])
	}

	out.Scopes = cloneValues(o.Scopes)
	out.Extensions = cloneValues(o.Extensions)

	return &out
}

// cloneValues copies a map and each slice in it.
func cloneValues[M ~map[K]S, K comparable, S ~[]E, E any](m M) M {
	out := maps.Clone(m)
	for k, v := range out {
		out[k] = slices.Clone(v)
	}

	return out
}
