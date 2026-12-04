package oas

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Point is where the Before of a step runs. The spec sets it in
// components.x-go-steps.
type Point uint8

const (
	// BeforeSecurity: on the parsed parameters, before the guards. The
	// body is not read yet: it is read and decoded after the guards. The
	// step does not know the caller.
	BeforeSecurity Point = iota + 1
	// AfterSecurity: after the guards let the request in. The step reads
	// what they learned through its input.
	AfterSecurity
)

// Step is code of the service around the handler (Interceptor). The spec
// binds it to operations with x-go-steps; the service writes it once.
//
// Before runs at the point the spec declares, steps in the order of the
// spec: on the parsed parameters before the guards, on the whole parsed
// request after them. In is what all the operations under the step
// share, so a step that needs more does not compile. args are what the
// operation gives the step in the spec, a copy for each call. Before ends
// in one of three ways:
//
//   - return r, nil: the request goes on; the handler reads r in req.Steps.
//   - return zero, err: the request fails. The classifier of Mount gives
//     the class, Internal when it gives none, and the observer gets
//     EventStepFailed.
//   - return zero, Answer(...): the step answers instead of the handler.
//
// A step that also implements Finisher[R] sees the response before it goes
// out, failures too, with the r of its Before. Its Finish runs once for
// every Before that passed, the last step first, even when the response
// turned into a 500. The handler, later steps and Finish get the same r, so
// a slice or a map in it is shared.
type Step[In any, R any] interface {
	Before(ctx context.Context, in In, args []string) (R, error)
}

// StepFunc is a Step written as a function.
type StepFunc[In any, R any] func(ctx context.Context, in In, args []string) (R, error)

// answer is the ready response of a step.
type answer struct {
	status int
	header http.Header
	body   []byte
}

// statusSpec is a status of an operation with what it declares.
type statusSpec struct {
	status  int
	cts     []string
	headers []string
	cookies bool
}

// StatusSpec is a status that an operation declares: its content types and
// headers. A step may answer only with them.
type StatusSpec struct {
	s statusSpec
}

type routeStep[P any] struct {
	name string
	at   Point
	run  func(ctx context.Context, req P) (pass, error)
}

// Before calls f.
func (f StepFunc[In, R]) Before(ctx context.Context, in In, args []string) (R, error) {
	return f(ctx, in, args)
}

// Answer ends the request in a step with a ready response: one stored
// before, such as a cached or an idempotent one, or one from another
// service. The status, the headers and the Content-Type must be ones the
// operation declares for that status, otherwise the client gets 500 and the
// observer EventUndeclared. Without a Content-Type the response gets the
// one the status declares, when it declares one.
func Answer(status int, header http.Header, body []byte) error {
	return &answer{status: status, header: header, body: body}
}

func (a *answer) Error() string {
	return fmt.Sprintf("answer with status %d", a.status)
}

// Status declares a status of an operation for the answers of its steps:
// 0 is "default". cts are its content types.
func Status(code int, cts ...string) StatusSpec {
	return StatusSpec{statusSpec{status: code, cts: cts}}
}

// Headers are the headers the status declares.
func (s StatusSpec) Headers(names ...string) StatusSpec {
	s.s.headers = names

	return s
}

// Cookies says the status declares Set-Cookie, so the free response of
// x-go-generics may set cookies.
func (s StatusSpec) Cookies() StatusSpec {
	s.s.cookies = true

	return s
}

// Step binds a step of x-go-steps. bind gives the input of the step and the
// field of req.Steps for its result, nil when the spec gives it no type.
func (r *Route[P]) Step[In any, R any](name string, at Point, args []string, s Step[In, R], bind func(req P) (In, *R)) *Route[P] {
	finisher, _ := s.(Finisher[R])
	r.addStep(routeStep[P]{name: name, at: at, run: func(ctx context.Context, req P) (pass, error) {
		in, dst := bind(req)
		res, err := s.Before(ctx, in, slices.Clone(args))
		if err != nil {
			return pass{}, err
		}

		p := pass{commit: func() {
			if dst != nil {
				*dst = res
			}
		}}
		if finisher != nil {
			p.finish = func(ctx context.Context, out *Outgoing) error {
				err := finisher.Finish(ctx, res, out)
				if err != nil {
					err = fmt.Errorf("step %s: %w", name, err)
				}

				return err
			}
			p.step = name
		}

		return p, nil
	}})

	return r
}

// Answers are the statuses of the operation, for the answers of its steps
// and for the free response of x-go-generics.
func (r *Route[P]) Answers(list ...StatusSpec) *Route[P] {
	for _, s := range list {
		r.rt.answers = append(r.rt.answers, s.s)
	}

	return r
}

// Free lets the free response of x-go-generics send what the operation
// does not declare, as v1 did; the observer still gets EventUndeclared.
// The generator calls it with -compat.
func (r *Route[P]) Free() *Route[P] {
	r.rt.free = true

	return r
}

// addStep adds a step and its name, which Mount checks against
// PassBadRequests.
func (r *Route[P]) addStep(s routeStep[P]) {
	r.steps = append(r.steps, s)
	r.rt.steps = append(r.rt.steps, s.name)
}

// steps runs the steps of one point. It is false when a step ended the
// request: it failed, or it answered.
func (r *Route[P]) stepsAt(c *call, w http.ResponseWriter, req P, at Point) bool {
	for _, s := range r.steps {
		if s.at != at {
			continue
		}

		p, err := s.run(c.ctx, req)
		if err == nil {
			c.keep(p)

			continue
		}

		if a, ok := errors.AsType[*answer](err); ok {
			c.respond(w, c.answered(s.name, *a))

			return false
		}

		if f, ok := errors.AsType[*failWith](err); ok {
			c.respond(w, failed(Failure{Status: f.status, Class: classOf(f.status), Err: f.err}))

			return false
		}

		c.emit(Event{Kind: EventStepFailed, Field: s.name, Err: err})
		c.respond(w, failed(Failure{Err: err}))

		return false
	}

	return true
}

// answered turns the answer of a step into a reply, or into an undeclared
// one when the operation does not declare what the answer has.
func (c *call) answered(name string, a answer) reply {
	x := reply{status: a.status, raw: a.body, set: true, ct: a.header.Get("Content-Type"), headers: http.Header{}}
	for k, vs := range a.header {
		if key := http.CanonicalHeaderKey(k); key != "Content-Type" {
			x.headers[key] = slices.Clone(vs)
		}
	}

	err := c.rt.admit(&x, len(a.body) > 0)
	if err != nil {
		if !errors.Is(err, errStatusUndeclared) {
			c.emit(Event{Kind: EventStepFailed, Field: name, Err: err})
		}

		return reply{status: a.status, set: true, undeclared: true}
	}

	return x
}

// admit checks a response against what the route declares for its status:
// the status, every header, and the content type of a body. The content
// type matches a declared one as a request body does: without its
// parameters, in any case, and within a range such as text/*. A response
// with a body and without a Content-Type gets the only one the status
// declares, unless that is a range. A response without a body sends no
// Content-Type. allow becomes the declared headers, so a finisher may set
// them.
func (rt *route) admit(x *reply, body bool) error {
	st, ok := rt.declared(x.status)
	if !ok {
		return fmt.Errorf("status %d: %w", x.status, errStatusUndeclared)
	}

	for key := range x.headers {
		if key == "Set-Cookie" && st.cookies {
			continue
		}

		if !slices.ContainsFunc(st.headers, func(h string) bool { return http.CanonicalHeaderKey(h) == key }) {
			return fmt.Errorf("header %s is not declared for status %d", key, x.status)
		}
	}

	if len(x.cookies) > 0 && !st.cookies {
		return fmt.Errorf("header Set-Cookie is not declared for status %d", x.status)
	}

	switch {
	case !body:
		x.ct = ""
	case x.ct == "" && len(st.cts) == 1 && !strings.HasSuffix(declared(st.cts[0]), "/*"):
		x.ct = st.cts[0]
	case slices.ContainsFunc(st.cts, func(ct string) bool { return accepts(ct, x.ct) }):
	default:
		return fmt.Errorf("content type %q is not declared for status %d", x.ct, x.status)
	}

	x.allow = st.headers

	return nil
}

// declared finds the status among the answers of the route: an exact match,
// else "default" for a status the route does not declare itself.
func (rt *route) declared(status int) (statusSpec, bool) {
	if !isStatus(status) {
		return statusSpec{}, false
	}

	var def *statusSpec
	for i, s := range rt.answers {
		switch s.status {
		case status:
			return s, true
		case 0:
			def = &rt.answers[i]
		}
	}

	if def == nil {
		return statusSpec{}, false
	}

	return *def, true
}
