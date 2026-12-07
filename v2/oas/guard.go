package oas

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
)

// Credential is what a request carries for one security scheme of an
// operation.
type Credential struct {
	Scheme SecurityScheme
	// Name is the header, cookie or query parameter of an apiKey scheme.
	Name string
	// Value is the API key, or the token of an http scheme without its
	// scheme name, such as "Bearer ".
	Value string
	// Scopes are the scopes the operation requires of the scheme.
	Scopes []string
}

// Input is what every generated request gives a guard besides its own
// parameters.
type Input interface {
	Operation() Operation
	Raw() *http.Request
	RawBody() []byte
}

// Guard checks one security scheme. The service writes it once per scheme
// as an ordinary type. In is what all the operations under the scheme
// share, so a guard that needs a field one of them lacks does not compile.
// Who is what the check learns about the caller; the handler gets it in
// req.Security. The handler and the finisher get the same value, so a slice
// or a map in it is shared. An error rejects the requirement branch. A
// refusal is an error marked with Deny or Forbid; any other error means the
// guard could not check, such as a database that is down: the classifier
// of Mount gives its class, Internal when it gives none.
type Guard[In any, Who any] interface {
	Check(ctx context.Context, in In, cred Credential) (Who, error)
}

// GuardFunc is a Guard written as a function.
type GuardFunc[In any, Who any] func(ctx context.Context, in In, cred Credential) (Who, error)

// Finisher is a Guard that also works on the response of a request it let
// in, such as signing the body with the key of the caller. Handle finds it
// on the guard. An error turns the response into a failure.
type Finisher[Who any] interface {
	Finish(ctx context.Context, who Who, out *Outgoing) error
}

// Outgoing is the response as it goes to the client. Status and Body are
// copies for one finisher; Set is the only way to change the response.
type Outgoing struct {
	// Status is the status on the wire.
	Status int
	// Body is the exact body on the wire.
	Body []byte

	header   http.Header
	declared http.Header
	ct       string
}

// Route is an operation that Handle registered. Its methods bind the guards
// of the security schemes of the operation; the generated code calls them.
type Route[P any] struct {
	rt     *route
	guards []guard[P]
	steps  []routeStep[P]
	in     []Field[P]
}

type guard[P any] struct {
	scheme SecurityScheme
	check  func(ctx context.Context, req P, cred Credential) (pass, error)
}

// pass is what a guard or a step leaves when it passed: how to store its
// result in the request, the finisher that sees the response, the
// credential for SecurityCheckResults and the name of the step.
type pass struct {
	commit func()
	finish func(ctx context.Context, out *Outgoing) error
	scheme SecurityScheme
	value  string
	step   string
}

// refusal is an error marked with Deny or Forbid.
type refusal struct {
	class Class
	err   error
}

// ErrNoCredentials is the Err of the failure of a request that carries all
// the credentials of no security branch, so that no guard ran. A
// FailureResponder tells it from a credential that a guard refused.
var ErrNoCredentials = errors.New("no credentials")

var errRefused = errors.New("refused")

// Deny marks err as a refusal with the class Unauthorized, such as a token
// that is unknown or expired. The mark wins over the classifier, and errors.Is
// still finds err. A guard returns it, and so may a step, a finisher or a
// handler through Fail. Deny(nil) refuses too.
func Deny(err error) error {
	return refuse(Unauthorized, err)
}

// Forbid is Deny with the class Forbidden: the caller is known but may not
// do this, such as a scope or an address that is not allowed.
func Forbid(err error) error {
	return refuse(Forbidden, err)
}

// Check calls f.
func (f GuardFunc[In, Who]) Check(ctx context.Context, in In, cred Credential) (Who, error) {
	return f(ctx, in, cred)
}

// Set sets a header that the status declares. Any other name is an error.
func (o *Outgoing) Set(name string, value string) error {
	key := http.CanonicalHeaderKey(name)
	if _, ok := o.declared[key]; !ok {
		return fmt.Errorf("header %s is not declared for status %d", name, o.Status)
	}

	o.header.Set(key, value)

	return nil
}

// Declares is true when the status declares the header, so Set may set it.
func (o *Outgoing) Declares(name string) bool {
	_, ok := o.declared[http.CanonicalHeaderKey(name)]

	return ok
}

// Get reads a header of the response.
func (o *Outgoing) Get(name string) string {
	return o.header.Get(name)
}

// Secure binds the guard of a scheme that every requirement branch of the
// operation has, so the handler always gets Who. bind gives the input of the
// guard and the field for Who.
func (r *Route[P]) Secure[In any, Who any](scheme SecurityScheme, g Guard[In, Who], bind func(req P) (In, *Who)) *Route[P] {
	r.add(scheme, checkOf(g, bind, func(dst *Who, who Who) { *dst = who }))

	return r
}

// SecureOptional binds the guard of a scheme that only some branches have:
// the field stays nil when another branch let the request in.
func (r *Route[P]) SecureOptional[In any, Who any](scheme SecurityScheme, g Guard[In, Who], bind func(req P) (In, **Who)) *Route[P] {
	r.add(scheme, checkOf(g, bind, func(dst **Who, who Who) { *dst = &who }))

	return r
}

func (r *Route[P]) add(scheme SecurityScheme, check func(ctx context.Context, req P, cred Credential) (pass, error)) {
	r.guards = append(r.guards, guard[P]{scheme: scheme, check: check})
	r.rt.guarded = append(r.rt.guarded, scheme)
}

// present is false when no branch has all its credentials. Such a request
// is turned away before parsing, so a caller without credentials learns
// nothing about the parameters.
func (r *Route[P]) present(c *call) bool {
	if len(r.guards) == 0 || c.op.SkipSecurityCheck {
		return true
	}

	for _, branch := range c.op.Security {
		if r.carries(c, branch) {
			return true
		}
	}

	return false
}

func (r *Route[P]) carries(c *call, branch []SecurityScheme) bool {
	for _, name := range branch {
		if _, ok := c.m.credential(c, name); !ok {
			return false
		}
	}

	return true
}

// secure runs the branches in order on the parsed parameters; the body is
// not decoded yet. The first branch
// whose every guard passes stores its Who values and keeps its finishers;
// a branch that fails half way stores nothing. The error is the first one
// of the heaviest weight. With SkipSecurityCheck every guard runs on its own and a
// failure only goes to the observer. The results are the credentials for
// SecurityCheckResults that passed their guards: those of the branch that
// passed, or with SkipSecurityCheck each one whose guard passed. A handler
// that skips the check must not take a rejected credential for a good one.
func (r *Route[P]) secure(c *call, req P) (map[SecurityScheme]string, error) {
	if len(r.guards) == 0 {
		return nil, nil
	}

	if c.op.SkipSecurityCheck {
		results := map[SecurityScheme]string{}
		for _, g := range r.guards {
			if p, err := r.check(c, req, g.scheme); err == nil {
				c.keep(p)
				results[p.scheme] = p.value
			}
		}

		c.emit(Event{Kind: EventSecurityPassed})

		return results, nil
	}

	// A branch without all its credentials fails anyway, so none of its
	// guards runs: a guard may ask a database.
	failure := ErrNoCredentials
	for _, branch := range c.op.Security {
		if !r.carries(c, branch) {
			continue
		}

		passes, err := r.branch(c, req, branch)
		if err == nil {
			results := make(map[SecurityScheme]string, len(passes))
			for _, p := range passes {
				c.keep(p)
				results[p.scheme] = p.value
			}

			c.emit(Event{Kind: EventSecurityPassed})

			return results, nil
		}

		if weight(err) > weight(failure) {
			failure = err
		}
	}

	c.emit(Event{Kind: EventSecurityFailed, Err: failure})

	return nil, failure
}

func (r *Route[P]) branch(c *call, req P, branch []SecurityScheme) ([]pass, error) {
	passes := make([]pass, 0, len(branch))
	for _, name := range branch {
		p, err := r.check(c, req, name)
		if err != nil {
			return nil, err
		}

		passes = append(passes, p)
	}

	return passes, nil
}

func (r *Route[P]) check(c *call, req P, name SecurityScheme) (pass, error) {
	cred, ok := c.m.credential(c, name)
	if !ok {
		return pass{}, ErrNoCredentials
	}

	for _, g := range r.guards {
		if g.scheme != name {
			continue
		}

		p, err := g.check(c.ctx, req, cred)
		if err != nil {
			c.emit(Event{
				Kind:   EventSchemeFailed,
				Field:  string(name),
				Err:    err,
				Result: RequestProcessingResult{err: err, typ: SecurityCheckFailed, field: string(name)},
			})

			return pass{}, err
		}

		c.emit(Event{Kind: EventSchemePassed, Field: string(name)})
		p.scheme, p.value = name, cred.Value

		return p, nil
	}

	return pass{}, fmt.Errorf("security scheme %s has no guard", name)
}

// credential reads the credential of a scheme from the request.
func (m *Mux) credential(c *call, name SecurityScheme) (Credential, bool) {
	s, ok := m.schemes[name]
	if !ok || s.extract == nil {
		return Credential{}, false
	}

	field, value, ok := s.extract(c.r)

	return Credential{Scheme: name, Name: field, Value: value, Scopes: slices.Clone(c.op.Scopes[name])}, ok
}

// keep stores the result of a guard or a step that passed and remembers its
// finisher.
func (c *call) keep(p pass) {
	p.commit()
	if p.finish != nil {
		c.finish = append(c.finish, p)
	}
}

// finished runs the finishers on the response about to go out, a failure
// too, the last one kept first. They see the status and the exact body and
// may set the headers the status declares. Each runs once: an error turns
// the response into a failure, and the finishers not run yet see that
// failure instead.
func (c *call) finished(w http.ResponseWriter, x reply, body []byte) bool {
	if len(c.finish) == 0 {
		return true
	}

	declared := x.headers
	if len(x.allow) > 0 {
		declared = make(http.Header, len(x.allow))
		for _, name := range x.allow {
			declared[http.CanonicalHeaderKey(name)] = nil
		}
	}

	out := &Outgoing{Status: x.status, Body: body, header: w.Header(), declared: declared, ct: c.m.wireType(x)}
	for len(c.finish) > 0 {
		if err := c.finishLast(out); err != nil {
			h := w.Header()
			for k := range declared {
				h.Del(k)
			}

			h.Del("Set-Cookie")
			c.respond(w, failed(Failure{Err: err}))

			return false
		}
	}

	return true
}

// finishLast runs the last finisher kept and drops it. The finisher gets
// its own copy of the status and the body, so it cannot change what the
// client or the next finisher gets; only Set reaches the response. An
// error that only reports goes to the observer and leaves the response as
// it is.
func (c *call) finishLast(out *Outgoing) error {
	p := c.finish[len(c.finish)-1]
	c.finish = c.finish[:len(c.finish)-1]
	view := *out
	view.Body = bytes.Clone(out.Body)
	err := p.finish(c.ctx, &view)
	if err != nil && p.step != "" {
		c.emit(Event{Kind: EventStepFailed, Field: p.step, Err: err})
	}

	if _, ok := errors.AsType[*report](err); ok {
		return nil
	}

	return err
}

// unwind runs the finishers that a response did not reach: it went out as
// a plain 500, or the service panicked. Steps clean up there, such as a
// lock; nothing can change the response any more.
func (c *call) unwind() {
	out := &Outgoing{Status: c.status, Body: c.sent, header: http.Header{}}
	for len(c.finish) > 0 {
		_ = c.finishLast(out)
	}
}

// checkOf turns a typed guard into the check of a route: it reads the input
// from the request, runs the guard and, when it passes, keeps how to store
// Who and how to finish the response.
func checkOf[P any, In any, Who any, D any](g Guard[In, Who], bind func(req P) (In, D), set func(dst D, who Who)) func(ctx context.Context, req P, cred Credential) (pass, error) {
	finisher, _ := g.(Finisher[Who])

	return func(ctx context.Context, req P, cred Credential) (pass, error) {
		in, dst := bind(req)
		who, err := g.Check(ctx, in, cred)
		if err != nil {
			return pass{}, err
		}

		p := pass{commit: func() { set(dst, who) }}
		if finisher != nil {
			p.finish = func(ctx context.Context, out *Outgoing) error {
				return finisher.Finish(ctx, who, out)
			}
		}

		return p, nil
	}
}

func (r *refusal) Error() string {
	return r.err.Error()
}

func (r *refusal) Unwrap() error {
	return r.err
}

func refuse(class Class, err error) error {
	if err == nil {
		err = errRefused
	}

	return &refusal{class: class, err: err}
}

// weight orders the errors of the branches of a request. A missing
// credential weighs least, then a refusal. Any other error weighs most: the
// guard could not check, and the caller might have passed that branch.
func weight(err error) int {
	_, refused := errors.AsType[*refusal](err)
	switch {
	case errors.Is(err, ErrNoCredentials):
		return 0
	case refused:
		return 1
	default:
		return 2
	}
}
