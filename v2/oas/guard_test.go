package oas_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// The types below are what the generator writes for POST /signed under
// [[Bearer, Key], [Session]]: the request implements the input of each
// scheme, and Security holds what each guard learned.

type opSign struct{}

type signHeaders struct{ Signature string }

type signRequest struct {
	oas.Request[opSign]
	Header   thingHeader
	Query    thingQuery
	Body     thingBody
	Security struct {
		Bearer  *caller
		Key     *caller
		Session *caller
	}
}

type signResponse = oas.Response[opSign]

// bearerInput is the generated input of Bearer: what every operation under
// it shares.
type bearerInput interface {
	oas.Input
	GetID() string
}

// signed is what the reusable guard needs. It is not a generated type, so
// one guard serves any package whose input has these methods.
type signed interface {
	oas.Input
	GetID() string
}

type caller struct {
	Name string
	Key  string
}

// signature is a guard of the kind a service writes once per scheme: an
// ordinary type with its own dependencies. It checks that x-id signs the
// raw body and signs the response with the same key.
type signature[In signed] struct {
	keys   map[string]string
	scopes []string
	seen   *signed
}

type signCase struct {
	op        oas.Operation
	opts      []oas.Option
	guards    guards
	responder oas.FailureResponder
	fails     []oas.FailStatus
	reply     func(req signRequest) signResponse
	// more are served after the request on the same mux; serve returns the
	// last response.
	more []*http.Request
}

type guards struct {
	bearer, key, session oas.Guard[bearerInput, caller]
}

var (
	errBadKey   = errors.New("unknown key")
	errForged   = errors.New("x-id does not sign the body")
	errNoScope  = errors.New("scope is missing")
	errTooLong  = errors.New("the value is too long")
	errUnsigned = errors.New("the response cannot be signed")

	sign200 = oas.Reply[oas.Headers[signHeaders, oas.Content[opSign, thingBody]]](200, "application/json")

	signOp = oas.Operation{
		Name:        "PostSigned",
		Method:      http.MethodPost,
		Pattern:     "/signed",
		ContentType: "application/json",
		Security:    [][]oas.SecurityScheme{{"Bearer", "Key"}, {"Session"}},
		Scopes:      map[oas.SecurityScheme][]string{"Bearer": {"things:write"}},
	}

	byScope = oas.Classify(oas.ClassifierFunc(func(err error) oas.Class {
		if errors.Is(err, errNoScope) {
			return oas.Forbidden
		}

		return 0
	}))
)

func (h signHeaders) Apply(dst http.Header) {
	dst.Set("X-Signature", h.Signature)
}

func (r *signRequest) GetID() string { return r.Header.ID }

func (r *signRequest) parse(p *oas.Parser) {
	p.Header("x-id", &r.Header.ID, oas.Str, oas.Required, oas.Match(reHex))
	p.Validate(oas.InHeader, &r.Header, func() error { return atMost(r.Header.ID, 64) })
	p.Query("status", &r.Query.Status, oas.Enum, oas.Optional)
	p.Body(&r.Body, oas.JSON)
	p.Validate(oas.InBody, &r.Body, func() error { return atMost(r.Body.Title, 5) })
}

// atMost is a schema rule of signRequest, as a generated Validate has.
func atMost(text string, n int) error {
	if len(text) > n {
		return errTooLong
	}

	return nil
}

func (s signature[In]) Check(_ context.Context, in In, cred oas.Credential) (caller, error) {
	if s.seen != nil {
		*s.seen = in
	}

	name, ok := s.keys[cred.Value]
	switch {
	case !ok:
		return caller{}, oas.Deny(errBadKey)
	case !slices.Equal(cred.Scopes, s.scopes):
		// Not marked: the classifier of the service gives its class.
		return caller{}, errNoScope
	case in.GetID() != digest(cred.Value, in.RawBody()):
		return caller{}, oas.Deny(errForged)
	}

	return caller{Name: name, Key: cred.Value}, nil
}

// Finish signs the exact bytes that go to the client.
func (s signature[In]) Finish(_ context.Context, who caller, out *oas.Outgoing) error {
	if who.Name == "mute" {
		return errUnsigned
	}

	return out.Set("X-Signature", digest(who.Key, out.Body))
}

func digest(key string, body []byte) string {
	sum := sha256.Sum256(append([]byte(key), body...))

	return hex.EncodeToString(sum[:])
}

// key and session check the credential only.
func plain(want string) oas.Guard[bearerInput, caller] {
	return oas.GuardFunc[bearerInput, caller](func(_ context.Context, _ bearerInput, cred oas.Credential) (caller, error) {
		if cred.Value != want {
			return caller{}, oas.Deny(errBadKey)
		}

		return caller{Name: string(cred.Scheme)}, nil
	})
}

func defaultGuards() guards {
	return guards{
		bearer:  signature[bearerInput]{keys: map[string]string{"k1": "alice", "k2": "mute"}, scopes: []string{"things:write"}},
		key:     plain("good"),
		session: plain("s1"),
	}
}

func signedBody(req signRequest) signResponse {
	return sign200.Headers(signHeaders{}).Body(req.Body)
}

// serve runs one request and returns the response, what the handler got
// and the events.
func (sc signCase) serve(t *testing.T, r *http.Request) (*httptest.ResponseRecorder, *signRequest, []oas.Event) {
	t.Helper()

	if sc.op.Name == "" {
		sc.op = signOp
	}

	if sc.guards == (guards{}) {
		sc.guards = defaultGuards()
	}

	if sc.reply == nil {
		sc.reply = signedBody
	}

	var got *signRequest
	var events []oas.Event
	mux := http.NewServeMux()
	opts := append(slices.Clone(sc.opts), oas.Observe(oas.ObserverFunc(func(_ context.Context, e oas.Event) {
		events = append(events, e)
	})))
	if sc.responder == nil {
		sc.responder = show{}
	}

	if sc.fails == nil {
		sc.fails = signedFails()
	}

	m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, sc.responder, opts...)
	m.Scheme("Bearer", oas.HTTPAuth("", "Bearer "), nil)
	m.Scheme("Key", oas.APIKeyHeader("X-Key"), nil)
	m.Scheme("Session", oas.APIKeyCookie("sid"), nil)
	oas.Handle(m, sc.op, (*signRequest).parse, func(_ context.Context, req signRequest) signResponse {
		got = &req

		return sc.reply(req)
	}, sc.fails...).
		SecureOptional("Bearer", sc.guards.bearer, func(r *signRequest) (bearerInput, **caller) { return r, &r.Security.Bearer }).
		SecureOptional("Key", sc.guards.key, func(r *signRequest) (bearerInput, **caller) { return r, &r.Security.Key }).
		SecureOptional("Session", sc.guards.session, func(r *signRequest) (bearerInput, **caller) { return r, &r.Security.Session })
	if err := m.Done(); err != nil {
		t.Fatalf("Done: %v", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	for _, r := range sc.more {
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, r)
	}

	return w, got, events
}

// signedFails are the failure statuses of PostSigned. Each one declares
// X-Signature, so the guard signs failures too.
func signedFails() []oas.FailStatus {
	fails := append(failsOf(400, 401, 403), oas.Fails(500))
	for i := range fails {
		fails[i] = fails[i].Headers("X-Signature")
	}

	return fails
}

// signedRequest carries a Bearer key and an x-id that signs the body with it.
func signedRequest(key string, mods ...func(r *http.Request)) *http.Request {
	body := `{"title":"t"}`
	r := httptest.NewRequest(http.MethodPost, "/signed", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("X-Key", "good")
	r.Header.Set("x-id", digest(key, []byte(body)))
	for _, mod := range mods {
		mod(r)
	}

	return r
}

func kinds(events []oas.Event) []oas.EventKind {
	out := make([]oas.EventKind, 0, len(events))
	for _, e := range events {
		out = append(out, e.Kind)
	}

	return out
}

// TestGuardSeesTypedRequest: the guard gets the typed input, the raw
// body, the operation and the scopes; the handler gets Who without a map.
func TestGuardSeesTypedRequest(t *testing.T) {
	var seen signed
	g := defaultGuards()
	g.bearer = signature[bearerInput]{keys: map[string]string{"k1": "alice"}, scopes: []string{"things:write"}, seen: &seen}
	w, got, _ := signCase{guards: g}.serve(t, signedRequest("k1"))
	if w.Code != 200 || got == nil {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}

	if *got.Security.Bearer != (caller{Name: "alice", Key: "k1"}) || got.Security.Key == nil || got.Security.Session != nil {
		t.Fatalf("security %+v", got.Security)
	}

	// v1 handlers keep reading the credentials of the branch that passed.
	if r := got.SecurityCheckResults; len(r) != 2 || r["Bearer"] != "k1" || r["Session"] != "" {
		t.Fatalf("results %v", r)
	}

	if seen.Operation().Name != "PostSigned" || string(seen.RawBody()) != `{"title":"t"}` {
		t.Fatalf("input %v %q", seen.Operation().Name, seen.RawBody())
	}
}

// TestRejected: a failed guard never reaches the handler; the class
// comes from Deny, Forbid or the classifier. Without credentials
// the request is turned away before parsing. The body of a rejected
// request is never decoded, though the guard read it for the signature.
func TestRejected(t *testing.T) {
	tests := []struct {
		name   string
		opts   []oas.Option
		r      *http.Request
		status int
	}{
		{"forged signature", nil, signedRequest("k1", func(r *http.Request) { r.Header.Set("x-id", "ab") }), 401},
		{"unknown key", nil, signedRequest("k9"), 401},
		{"no credentials, bad query", nil, signedRequest("k1", func(r *http.Request) {
			r.Header.Del("Authorization")
			r.URL.RawQuery = "status=bad"
		}), 401},
		{"scope by classifier", []oas.Option{byScope}, signedRequest("k1"), 403},
		{"passed bad requests still checked", []oas.Option{oas.PassBadRequests("PostSigned")}, signedRequest("k9"), 401},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := defaultGuards()
			if tt.status == 403 {
				g.bearer = signature[bearerInput]{keys: map[string]string{"k1": "alice"}, scopes: []string{"other"}}
			}

			w, got, events := signCase{opts: tt.opts, guards: g}.serve(t, tt.r)
			if w.Code != tt.status || got != nil {
				t.Fatalf("status %d, served %v", w.Code, got != nil)
			}

			body := slices.ContainsFunc(events, func(e oas.Event) bool { return e.Kind == oas.EventPartParsed && e.In == oas.InBody })
			if body || slices.Contains(kinds(events), oas.EventParsed) {
				t.Fatalf("body decoded, events %v", kinds(events))
			}
		})
	}
}

// TestGuardErrors: a guard marks a refusal with Deny or Forbid, and the
// mark wins over the classifier. Any other error is a failure of the
// service: the classifier gives its class, Internal when it gives none, so
// a guard whose database is down does not answer 401. When one branch
// refuses and another fails, the failure wins: the caller might have
// passed the other branch.
func TestGuardErrors(t *testing.T) {
	errDown := errors.New("database is down")
	fixed := func(err error) oas.Guard[bearerInput, caller] {
		return oas.GuardFunc[bearerInput, caller](func(context.Context, bearerInput, oas.Credential) (caller, error) {
			return caller{}, err
		})
	}
	forbidDown := oas.Classify(oas.ClassifierFunc(func(err error) oas.Class {
		if errors.Is(err, errDown) || errors.Is(err, errBadKey) {
			return oas.Forbidden
		}

		return 0
	}))
	withSession := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "sid", Value: "s1"}) }

	tests := []struct {
		name    string
		opts    []oas.Option
		bearer  error
		session error
		r       *http.Request
		status  int
		cause   error
	}{
		{"deny", nil, oas.Deny(errBadKey), nil, signedRequest("k1"), 401, errBadKey},
		{"deny wrapped", nil, fmt.Errorf("bearer: %w", oas.Deny(errBadKey)), nil, signedRequest("k1"), 401, errBadKey},
		{"deny without a cause", nil, oas.Deny(nil), nil, signedRequest("k1"), 401, nil},
		{"forbid", nil, oas.Forbid(errNoScope), nil, signedRequest("k1"), 403, errNoScope},
		{"unmarked", nil, errDown, nil, signedRequest("k1"), 500, errDown},
		{"unmarked, classified", []oas.Option{forbidDown}, errDown, nil, signedRequest("k1"), 403, errDown},
		{"mark wins over the classifier", []oas.Option{forbidDown}, oas.Deny(errBadKey), nil, signedRequest("k1"), 401, errBadKey},
		{"refused, then failed", nil, oas.Deny(errBadKey), errDown, signedRequest("k1", withSession), 500, errDown},
		{"failed, then refused", nil, errDown, oas.Deny(errBadKey), signedRequest("k1", withSession), 500, errDown},
		{"refused twice", nil, oas.Deny(errBadKey), oas.Forbid(errNoScope), signedRequest("k1", withSession), 401, errBadKey},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := defaultGuards()
			g.bearer = fixed(tt.bearer)
			if tt.session != nil {
				g.session = fixed(tt.session)
			}

			var seen []oas.Failure
			r := respondFunc(func(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
				seen = fs

				return fs[0]
			})
			w, got, _ := signCase{opts: tt.opts, guards: g, responder: r}.serve(t, tt.r)
			if w.Code != tt.status || got != nil {
				t.Fatalf("status %d, served %v", w.Code, got != nil)
			}

			if len(seen) != 1 || seen[0].Err == nil || tt.cause != nil && !errors.Is(seen[0].Err, tt.cause) {
				t.Fatalf("failures %v, want the cause %v", seen, tt.cause)
			}
		})
	}
}

// TestBodyAfterGuards: the body is read only when a guard asks for it or
// the guards let the request in. A caller without a good credential does
// not make the service read a body, even one over the limit.
func TestBodyAfterGuards(t *testing.T) {
	noCredentials := func(r *http.Request) {
		r.Header.Del("Authorization")
		r.Header.Del("X-Key")
	}
	overLimit := func(r *http.Request) {
		noCredentials(r)
		r.ContentLength = 1 << 20
	}

	tests := []struct {
		name   string
		r      *http.Request
		status int
		read   bool
	}{
		{"unknown key", signedRequest("k9"), 401, false},
		{"no credentials", signedRequest("k1", noCredentials), 401, false},
		{"no credentials, body over the limit", signedRequest("k1", overLimit), 401, false},
		{"session, body over the limit", signedRequest("k1", overLimit, func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "sid", Value: "s1"})
		}), 400, false},
		{"good key", signedRequest("k1"), 200, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			read := false
			tt.r.Body = io.NopCloser(readSpy{tt.r.Body, &read})
			w, _, _ := signCase{opts: []oas.Option{oas.BodyLimit(1 << 10)}}.serve(t, tt.r)
			if w.Code != tt.status || read != tt.read {
				t.Fatalf("status %d, body read %v", w.Code, read)
			}
		})
	}
}

type readSpy struct {
	r    io.Reader
	read *bool
}

func (s readSpy) Read(p []byte) (int, error) {
	*s.read = true

	return s.r.Read(p)
}

// TestNoCredentialsIsKnown: Respond tells a request without credentials
// from one whose credential a guard refused.
func TestNoCredentialsIsKnown(t *testing.T) {
	var none []bool
	r := respondFunc(func(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
		none = append(none, errors.Is(fs[0].Err, oas.ErrNoCredentials))

		return fs[0]
	})
	noCredentials := func(r *http.Request) {
		r.Header.Del("Authorization")
		r.Header.Del("X-Key")
	}
	for _, req := range []*http.Request{signedRequest("k1", noCredentials), signedRequest("k9")} {
		signCase{responder: r}.serve(t, req)
	}

	if !slices.Equal(none, []bool{true, false}) {
		t.Fatalf("no credentials seen as %v, want [true false]", none)
	}
}

// TestBranchWithoutCredentials: a branch whose credentials are not all
// sent runs none of its guards; the next branch lets the request in.
func TestBranchWithoutCredentials(t *testing.T) {
	var seen signed
	g := defaultGuards()
	g.bearer = signature[bearerInput]{keys: map[string]string{"k1": "alice"}, scopes: []string{"things:write"}, seen: &seen}
	w, got, _ := signCase{guards: g}.serve(t, signedRequest("k1", func(r *http.Request) {
		r.Header.Del("X-Key")
		r.AddCookie(&http.Cookie{Name: "sid", Value: "s1"})
	}))
	if w.Code != 200 || got == nil || got.Security.Session == nil || seen != nil {
		t.Fatalf("status %d, served %v, bearer guard ran %v", w.Code, got != nil, seen != nil)
	}
}

// TestParseAndGuard: a request that does not parse still meets its
// guards, and the responder gets both failures in order. It decides which
// one the client sees.
func TestParseAndGuard(t *testing.T) {
	var got [][]oas.Class
	tokenFirst := respondFunc(func(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
		classes := make([]oas.Class, 0, len(fs))
		for _, f := range fs {
			classes = append(classes, f.Class)
		}

		got = append(got, classes)
		if i := slices.IndexFunc(fs, func(f oas.Failure) bool { return f.Class == oas.Unauthorized }); i >= 0 {
			return fs[i]
		}

		return fs[0]
	})
	badQuery := func(r *http.Request) { r.URL.RawQuery = "status=bad" }

	tests := []struct {
		name    string
		r       *http.Request
		status  int
		classes []oas.Class
	}{
		{"bad query, unknown key", signedRequest("k9", badQuery), 401, []oas.Class{oas.Invalid, oas.Unauthorized}},
		{"bad query, good key", signedRequest("k1", badQuery), 400, []oas.Class{oas.Invalid}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got = nil
			w, served, _ := signCase{responder: tokenFirst}.serve(t, tt.r)
			if w.Code != tt.status || served != nil || len(got) != 1 || !slices.Equal(got[0], tt.classes) {
				t.Fatalf("status %d, served %v, classes %v", w.Code, served != nil, got)
			}
		})
	}
}

// TestGuardSeesNoBrokenValue: a group that breaks its rules reaches the
// guards as its zero value, so a guard never works with it. The raw request
// still has what was sent. PassBadRequests hands the request on as read.
func TestGuardSeesNoBrokenValue(t *testing.T) {
	longID := strings.Repeat("a", 65)
	long := func(r *http.Request) { r.Header.Set("x-id", longID) }
	longTitle := func(r *http.Request) {
		body := `{"title":"too long"}`
		r.Body = io.NopCloser(strings.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Set("x-id", digest("k1", []byte(body)))
	}

	tests := []struct {
		name   string
		r      *http.Request
		opts   []oas.Option
		status int
		id     string
		title  string
	}{
		{"header breaks its rule", signedRequest("k1", long), nil, 400, "", ""},
		{"body breaks its rule", signedRequest("k1", longTitle), nil, 400, digest("k1", []byte(`{"title":"too long"}`)), ""},
		{"passed on", signedRequest("k1", long), []oas.Option{oas.PassBadRequests("PostSigned")}, 401, longID, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var seen signed
			g := defaultGuards()
			g.bearer = signature[bearerInput]{keys: map[string]string{"k1": "alice"}, scopes: []string{"things:write"}, seen: &seen}
			w, _, _ := signCase{guards: g, opts: tt.opts}.serve(t, tt.r)
			got, ok := seen.(*signRequest)
			if !ok || w.Code != tt.status || got.Header.ID != tt.id || got.Body.Title != tt.title || len(got.RawBody()) == 0 {
				t.Fatalf("status %d, seen %+v", w.Code, seen)
			}
		})
	}
}

// TestBranches: the first branch whose every guard passes wins; a branch
// that fails half way leaves nothing in the request.
func TestBranches(t *testing.T) {
	session := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "sid", Value: "s1"}) }
	badKey := func(r *http.Request) { r.Header.Set("X-Key", "bad") }
	w, got, _ := signCase{}.serve(t, signedRequest("k1", badKey, session))
	if w.Code != 200 || got.Security.Bearer != nil || got.Security.Key != nil || got.Security.Session == nil {
		t.Fatalf("status %d, security %+v", w.Code, got.Security)
	}

	t.Run("skip check", func(t *testing.T) {
		op := signOp
		op.SkipSecurityCheck = true
		w, got, _ := signCase{op: op}.serve(t, signedRequest("k1", badKey, func(r *http.Request) { r.Header.Del("Authorization") }))
		// The rejected key is not among the results either.
		if w.Code != 200 || got.Security.Bearer != nil || got.Security.Key != nil || len(got.SecurityCheckResults) != 0 {
			t.Fatalf("status %d, security %+v, results %v", w.Code, got.Security, got.SecurityCheckResults)
		}

		_, got, _ = signCase{op: op}.serve(t, signedRequest("k1"))
		if got.SecurityCheckResults["Key"] != "good" {
			t.Fatalf("results %v", got.SecurityCheckResults)
		}
	})
}

// TestGuardRequired: an operation under a scheme without a guard does
// not mount.
func TestGuardRequired(t *testing.T) {
	m := oas.NewMux(stdRouter{http.NewServeMux()}, (*http.Request).PathValue, show{})
	m.Scheme("Bearer", oas.HTTPAuth("", "Bearer "), nil)
	m.Scheme("Key", oas.APIKeyHeader("X-Key"), nil)
	m.Scheme("Session", oas.APIKeyCookie("sid"), nil)
	oas.Handle(m, signOp, (*signRequest).parse, func(_ context.Context, req signRequest) signResponse { return signedBody(req) }).
		SecureOptional("Bearer", defaultGuards().bearer, func(r *signRequest) (bearerInput, **caller) { return r, &r.Security.Bearer })
	if err := m.Done(); err == nil || !strings.Contains(err.Error(), "security scheme Key has no guard") {
		t.Fatalf("Done: %v", err)
	}
}

// TestFinisherSignsWireBytes: the guard signs the exact body the client
// gets, and may set only a header the status declares.
func TestFinisherSignsWireBytes(t *testing.T) {
	w, _, _ := signCase{}.serve(t, signedRequest("k1"))
	if got := w.Header().Get("X-Signature"); w.Code != 200 || got != digest("k1", w.Body.Bytes()) {
		t.Fatalf("status %d, signature %q of %q", w.Code, got, w.Body.String())
	}

	t.Run("finisher error", func(t *testing.T) {
		w, _, events := signCase{}.serve(t, signedRequest("k2"))
		if w.Code != 500 || w.Header().Get("X-Signature") != "" {
			t.Fatalf("status %d, headers %v", w.Code, w.Header())
		}

		if e, _ := lastEvent(events, oas.EventFailed); !errors.Is(e.Err, errUnsigned) {
			t.Fatalf("event %+v", e)
		}
	})

	t.Run("failures are signed", func(t *testing.T) {
		badQuery := func(r *http.Request) { r.URL.RawQuery = "status=bad" }
		tests := []struct {
			name   string
			reply  func(req signRequest) signResponse
			r      *http.Request
			status int
		}{
			{"service failure", func(req signRequest) signResponse { return req.Fail(errors.New("disk")) }, signedRequest("k1"), 500},
			{"bad field, good key", nil, signedRequest("k1", badQuery), 400},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				w, _, _ := signCase{reply: tt.reply}.serve(t, tt.r)
				if got := w.Header().Get("X-Signature"); w.Code != tt.status || got != digest("k1", w.Body.Bytes()) {
					t.Fatalf("status %d, signature %q of %q", w.Code, got, w.Body.String())
				}
			})
		}
	})

	t.Run("failure without the header", func(t *testing.T) {
		fail := func(req signRequest) signResponse { return req.Fail(errors.New("disk")) }
		w, _, events := signCase{reply: fail, fails: append(failsOf(400), oas.Fails(500))}.serve(t, signedRequest("k1"))
		if w.Code != 500 || w.Header().Get("X-Signature") != "" || w.Body.Len() != 0 {
			t.Fatalf("response %d %v %q", w.Code, w.Header(), w.Body.String())
		}

		if !slices.ContainsFunc(events, func(e oas.Event) bool {
			return e.Kind == oas.EventFailed && e.Err != nil && strings.Contains(e.Err.Error(), "not declared for status 500")
		}) {
			t.Fatalf("events %v", kinds(events))
		}
	})

	t.Run("undeclared header", func(t *testing.T) {
		out := &oas.Outgoing{Status: 200}
		if err := out.Set("X-Other", "1"); err == nil || out.Declares("X-Other") {
			t.Fatal("an undeclared header was set")
		}
	})
}

// TestFinisherGetsACopy: a finisher that changes the status or the body
// changes nothing for the client or for the finisher after it.
func TestFinisherGetsACopy(t *testing.T) {
	g := defaultGuards()
	g.key = meddler{}
	w, _, _ := signCase{guards: g}.serve(t, signedRequest("k1"))
	if w.Code != 200 || w.Body.String() != `{"title":"t"}` || w.Header().Get("X-Signature") != digest("k1", w.Body.Bytes()) {
		t.Fatalf("response %d %q %v", w.Code, w.Body.String(), w.Header())
	}
}

// meddler passes every key and changes the response it finishes.
type meddler struct{}

func (meddler) Check(context.Context, bearerInput, oas.Credential) (caller, error) {
	return caller{}, nil
}

func (meddler) Finish(_ context.Context, _ caller, out *oas.Outgoing) error {
	out.Status = 599
	clear(out.Body)

	return nil
}

// TestGuardWithoutHTTP: the guard is an ordinary type; a test calls it
// with its own input, no generated package and no server.
func TestGuardWithoutHTTP(t *testing.T) {
	g := signature[fakeInput]{keys: map[string]string{"k1": "alice"}}
	in := fakeInput{id: digest("k1", []byte("x")), body: []byte("x")}
	who, err := g.Check(t.Context(), in, oas.Credential{Value: "k1"})
	if err != nil || who.Name != "alice" {
		t.Fatalf("who %+v, err %v", who, err)
	}
}

type fakeInput struct {
	id   string
	body []byte
}

func (f fakeInput) Operation() oas.Operation { return oas.Operation{} }
func (f fakeInput) Raw() *http.Request       { return nil }
func (f fakeInput) RawBody() []byte          { return f.body }
func (f fakeInput) GetID() string            { return f.id }

// TestOperationNotShared: a guard and an observer that change the
// operation, the scopes and the body they got change nothing for the
// handler and for the next request.
func TestOperationNotShared(t *testing.T) {
	op := signOp
	op.Tags = []string{"things"}
	op.Extensions = map[string]json.RawMessage{"x-rate": json.RawMessage(`1`)}
	spoil := func(op *oas.Operation) {
		op.Name = "spoilt"
		op.Tags[0] = "spoilt"
		op.Security[0][0] = "spoilt"
		op.Scopes["Bearer"][0] = "spoilt"
		op.Extensions["x-rate"][0] = '9'
	}
	sig := defaultGuards().bearer
	g := defaultGuards()
	g.bearer = oas.GuardFunc[bearerInput, caller](func(ctx context.Context, in bearerInput, cred oas.Credential) (caller, error) {
		who, err := sig.Check(ctx, in, cred)
		o := in.Operation()
		spoil(&o)
		cred.Scopes[0] = "spoilt"
		in.RawBody()[0] = '['

		return who, err
	})
	observe := oas.Observe(oas.ObserverFunc(func(_ context.Context, e oas.Event) { spoil(e.Op) }))
	sc := signCase{op: op, guards: g, opts: []oas.Option{observe}, more: []*http.Request{signedRequest("k1")}}
	w, got, _ := sc.serve(t, signedRequest("k1"))
	if w.Code != 200 || got == nil {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}

	if o := got.Operation(); o.Name != "PostSigned" || o.Tags[0] != "things" || string(o.Extensions["x-rate"]) != "1" ||
		o.Security[0][0] != "Bearer" || o.Scopes["Bearer"][0] != "things:write" || string(got.RawBody()) != `{"title":"t"}` {
		t.Fatalf("handler got %+v %q", o, got.RawBody())
	}
}

// TestHTTPScheme: the scheme name matches in any case and may have
// more than one space after it, as RFC 9110 says.
func TestHTTPScheme(t *testing.T) {
	tests := []struct {
		header string
		value  string
		ok     bool
	}{
		{"Bearer t1", "t1", true},
		{"bearer t1", "t1", true},
		{"BEARER   t1", "t1", true},
		{"Bearer", "", false},
		{"Bearer ", "", false},
		{"Bearert1", "", false},
		{"Basic t1", "", false},
		{"", "", false},
	}

	extract := oas.HTTPScheme("Authorization", "Bearer")
	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", tt.header)
		if _, value, ok := extract(r); value != tt.value || ok != tt.ok {
			t.Errorf("%q: got %q, %v", tt.header, value, ok)
		}
	}
}

// TestCredentialSentTwice: a credential in two header lines or two query
// keys is none, as readers differ on which one counts; a cookie keeps the
// first.
func TestCredentialSentTwice(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/?key=k1&key=k2", nil)
	r.Header.Add("Authorization", "Bearer t1")
	r.Header.Add("Authorization", "Bearer t2")
	r.Header.Add("X-Key", "k1")
	r.Header.Add("X-Key", "k2")
	r.Header.Add("Cookie", "key=k1; key=k2")
	extractors := map[string]oas.Extractor{
		"http scheme": oas.HTTPScheme("Bearer", "Bearer"),
		"http auth":   oas.HTTPAuth("Bearer", "Bearer "),
		"header":      oas.APIKeyHeader("X-Key"),
		"query":       oas.APIKeyQuery("key"),
	}
	for name, extract := range extractors {
		if _, value, ok := extract(r); ok {
			t.Errorf("%s: got %q", name, value)
		}
	}

	if _, value, ok := oas.APIKeyCookie("key")(r); !ok || value != "k1" {
		t.Errorf("cookie: got %q, %v", value, ok)
	}
}
