package oas_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// problem is the error body of PutThing, failures what the generator
// writes for it and show what the service implements.
type problem struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
	Op      string `json:"op"`
}

type failures interface {
	oas.FailureResponder
	Problem(ctx context.Context, op oas.Operation, f oas.Failure) problem
}

// show answers with the first failure and shows its cause.
type show struct{}

// respondFunc is a responder of one test.
type respondFunc func(ctx context.Context, op oas.Operation, fs []oas.Failure) oas.Failure

type failCase struct {
	opts      []oas.Option
	fails     []oas.FailStatus
	op        oas.Operation
	responder oas.FailureResponder
	reply     func(req putRequest) putResponse
}

var (
	errMissing = errors.New("thing is missing")
	errTaken   = errors.New("name is taken")
	errBadName = errors.New("name is bad")
	errSlow    = errors.New("store is slow")
	byErr      = oas.Classify(oas.ClassifierFunc(func(err error) oas.Class {
		switch {
		case errors.Is(err, errMissing):
			return oas.NotFound
		case errors.Is(err, errTaken):
			return oas.Conflict
		case errors.Is(err, errBadName):
			return oas.Invalid
		case errors.Is(err, errSlow):
			return oas.Timeout
		default:
			return 0
		}
	}))
)

func (show) Respond(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
	f := fs[0]
	if f.Err != nil {
		f.Message = f.Err.Error()
	}

	return f
}

func (show) Problem(_ context.Context, op oas.Operation, f oas.Failure) problem {
	return problem{Status: f.Status, Message: f.Message, Field: f.Field, Op: op.Name}
}

func (r respondFunc) Respond(ctx context.Context, op oas.Operation, fs []oas.Failure) oas.Failure {
	return r(ctx, op, fs)
}

func (respondFunc) Problem(ctx context.Context, op oas.Operation, f oas.Failure) problem {
	return show{}.Problem(ctx, op, f)
}

// failsOf are the failure statuses: each with the problem body, 0 is
// "default".
func failsOf(statuses ...int) []oas.FailStatus {
	var e failures = show{}
	out := make([]oas.FailStatus, 0, len(statuses))
	for _, s := range statuses {
		out = append(out, oas.Fails(s).Body("application/json", e, failures.Problem))
	}

	return out
}

// serve runs one request against PutThing and returns the response, the
// number of service calls and the events.
func (fc failCase) serve(t *testing.T, r *http.Request) (*httptest.ResponseRecorder, int, []oas.Event) {
	t.Helper()

	var events []oas.Event
	calls := 0
	op := fc.op
	if op.Name == "" {
		op = putOp
	}

	mux := http.NewServeMux()
	opts := append(slices.Clone(fc.opts), oas.Observe(oas.ObserverFunc(func(_ context.Context, e oas.Event) {
		events = append(events, e)
	})))
	responder := fc.responder
	if responder == nil {
		responder = show{}
	}

	m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, responder, opts...)
	m.Scheme("Bearer", oas.HTTPAuth("Authorization", "Bearer "), checkScheme("good"))
	m.Scheme("Key", oas.APIKeyHeader("X-Key"), checkScheme("k1"))
	oas.Handle(m, op, (*putRequest).parse, func(_ context.Context, req putRequest) putResponse {
		calls++

		return fc.reply(req)
	}, fc.fails...)
	if err := m.Done(); err != nil {
		t.Fatalf("Done: %v", err)
	}

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)

	return w, calls, events
}

func failWith(err error) func(req putRequest) putResponse {
	return func(req putRequest) putResponse {
		return req.Fail(err)
	}
}

func readProblem(t *testing.T, w *httptest.ResponseRecorder) problem {
	t.Helper()

	var p problem
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}

	return p
}

func lastEvent(events []oas.Event, kind oas.EventKind) (oas.Event, bool) {
	i := slices.IndexFunc(events, func(e oas.Event) bool { return e.Kind == kind })
	if i < 0 {
		return oas.Event{}, false
	}

	return events[i], true
}

// TestClassToStatus: the classifier gives the class, the class the first
// declared status, then "default", then the status of the class without a
// body.
func TestClassToStatus(t *testing.T) {
	internal := oas.Operation{Name: "PutThing", Method: http.MethodPut, Pattern: "/things/{name}", Audience: oas.ComponentInternal}
	tests := []struct {
		name   string
		fails  []oas.FailStatus
		err    error
		status int
		class  oas.Class
	}{
		{"declared", failsOf(400, 404, 0), errMissing, 404, oas.NotFound},
		{"default takes the class status", failsOf(400, 404, 0), errTaken, 409, oas.Conflict},
		{"unknown error is internal", failsOf(400, 404, 0), errors.New("disk"), 500, oas.Internal},
		{"wrapped error", failsOf(404), errors.Join(errors.New("load"), errMissing), 404, oas.NotFound},
		{"422 when 400 is not declared", failsOf(422), errBadName, 422, oas.Invalid},
		{"400 before 422", failsOf(422, 400), errBadName, 400, oas.Invalid},
		{"timeout", failsOf(408, 504, 0), errSlow, 408, oas.Timeout},
		{"504 when 408 is not declared", failsOf(504, 0), errSlow, 504, oas.Timeout},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := failCase{opts: []oas.Option{byErr}, fails: tt.fails, op: internal, reply: failWith(tt.err)}
			w, _, events := fc.serve(t, goodRequest())
			if w.Code != tt.status {
				t.Fatalf("status %d, want %d", w.Code, tt.status)
			}

			p := readProblem(t, w)
			if p.Status != tt.status || p.Message != tt.err.Error() || p.Op != "PutThing" {
				t.Fatalf("body %+v", p)
			}

			e, ok := lastEvent(events, oas.EventFailed)
			if !ok || e.Class != tt.class || e.Status != tt.status || !errors.Is(e.Err, tt.err) {
				t.Fatalf("event %+v", e)
			}
		})
	}

	t.Run("no status for the class", func(t *testing.T) {
		fc := failCase{opts: []oas.Option{byErr}, fails: failsOf(400), op: internal, reply: failWith(errTaken)}
		w, _, events := fc.serve(t, goodRequest())
		if w.Code != 409 || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
			t.Fatalf("response %d %q %q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
		}

		failed, _ := lastEvent(events, oas.EventFailed)
		undeclared, ok := lastEvent(events, oas.EventUndeclared)
		if failed.Status != 409 || !ok || undeclared.Status != 409 || undeclared.Writer != nil {
			t.Fatalf("events %+v %+v", failed, undeclared)
		}
	})

	t.Run("direct call", func(t *testing.T) {
		resp := putRequest{}.Fail(errMissing)
		if !errors.Is(resp.Err(), errMissing) || resp.Status() != 0 {
			t.Fatalf("response %v %d", resp.Err(), resp.Status())
		}
	})
}

// TestBadRequest: a request that does not parse or does not pass
// security never reaches the service, unless PassBadRequests names it.
func TestBadRequest(t *testing.T) {
	internal := putOp
	internal.Audience = oas.ComponentInternal
	fails := append(failsOf(400), oas.Fails(401))

	t.Run("parse failure", func(t *testing.T) {
		r := goodRequest(func(r *http.Request) { r.URL.RawQuery = "status=bad&tag=ab" })
		w, calls, events := failCase{fails: fails, op: internal, reply: echo}.serve(t, r)
		if calls != 0 || w.Code != 400 {
			t.Fatalf("calls %d, status %d", calls, w.Code)
		}

		if p := readProblem(t, w); p.Message != `invalid status "..."` || p.Field != "status" {
			t.Fatalf("body %+v", p)
		}

		e, _ := lastEvent(events, oas.EventFailed)
		if e.Class != oas.Invalid || e.Err.Error() != `invalid status "..."` {
			t.Fatalf("event %+v", e)
		}
	})

	t.Run("security failure", func(t *testing.T) {
		r := goodRequest(func(r *http.Request) { r.Header.Set("Authorization", "Bearer bad") })
		w, calls, _ := failCase{fails: fails, op: internal, reply: echo}.serve(t, r)
		if calls != 0 || w.Code != 401 || w.Body.Len() != 0 {
			t.Fatalf("calls %d, response %d %q", calls, w.Code, w.Body.String())
		}
	})

	t.Run("passed by name", func(t *testing.T) {
		r := goodRequest(func(r *http.Request) { r.URL.RawQuery = "status=bad&tag=ab" })
		fc := failCase{opts: []oas.Option{oas.PassBadRequests("PutThing")}, fails: fails, op: internal, reply: echo}
		w, calls, _ := fc.serve(t, r)
		if calls != 1 || w.Code != 200 {
			t.Fatalf("calls %d, status %d", calls, w.Code)
		}
	})

	t.Run("unknown name", func(t *testing.T) {
		m := oas.NewMux(stdRouter{http.NewServeMux()}, (*http.Request).PathValue, show{}, oas.PassBadRequests("Nope"))
		if err := m.Done(); err == nil || !strings.Contains(err.Error(), "Nope") {
			t.Fatalf("Done: %v", err)
		}
	})
}

// TestResponder: the service decides what a failure shows and which
// status it gets; the observer always gets the cause.
func TestResponder(t *testing.T) {
	badStatus := func() *http.Request {
		return goodRequest(func(r *http.Request) { r.URL.RawQuery = "status=bad&tag=ab" })
	}
	op := func(a oas.Audience) oas.Operation {
		o := putOp
		o.Audience = a

		return o
	}
	// byAudience is what a service may write: the cause inside the
	// company, the status text outside.
	byAudience := respondFunc(func(ctx context.Context, op oas.Operation, fs []oas.Failure) oas.Failure {
		f := show{}.Respond(ctx, op, fs)
		if op.Audience.External() {
			f.Message, f.Field = http.StatusText(f.Status), ""
		}

		return f
	})
	with := func(change func(f *oas.Failure)) respondFunc {
		return func(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
			f := fs[0]
			change(&f)

			return f
		}
	}

	tests := []struct {
		name      string
		op        oas.Operation
		responder oas.FailureResponder
		fails     []oas.FailStatus
		status    int
		message   string
		field     string
	}{
		{"external hides", op(oas.ExternalPublic), byAudience, failsOf(400), 400, "Bad Request", ""},
		{"internal shows", op(oas.CompanyInternal), byAudience, failsOf(400), 400, `invalid status "..."`, "status"},
		{"nothing filled", op(oas.CompanyInternal), with(func(*oas.Failure) {}), failsOf(400), 400, "", "status"},
		{"another declared status", putOp, with(func(f *oas.Failure) { f.Status = 422 }), failsOf(400, 422), 422, "", "status"},
		{"status by class", putOp, with(func(f *oas.Failure) { f.Class, f.Status = oas.Conflict, 0 }), failsOf(400, 0), 409, "", "status"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := failCase{responder: tt.responder, fails: tt.fails, op: tt.op, reply: echo}
			w, _, events := fc.serve(t, badStatus())
			if p := readProblem(t, w); w.Code != tt.status || p.Status != tt.status || p.Message != tt.message || p.Field != tt.field {
				t.Fatalf("response %d %+v", w.Code, p)
			}

			if e, _ := lastEvent(events, oas.EventFailed); e.Status != tt.status || e.Err == nil || e.Err.Error() != `invalid status "..."` {
				t.Fatalf("event %+v", e)
			}
		})
	}

	// The responder chooses the status, also one the spec does not
	// declare, such as 404 to hide a resource. Only a status that is not a
	// failure is a bug: 500.
	for _, tt := range []struct {
		name   string
		status int
		want   int
	}{
		{"undeclared status", 404, 404},
		{"undeclared 500", 500, 500},
		{"not a failure status", 200, 500},
		{"redirect", 302, 500},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fc := failCase{responder: with(func(f *oas.Failure) { f.Status = tt.status }), fails: failsOf(400), reply: echo}
			w, _, events := fc.serve(t, badStatus())
			undeclared, ok := lastEvent(events, oas.EventUndeclared)
			if w.Code != tt.want || !ok || undeclared.Status != tt.status {
				t.Fatalf("response %d, event %+v", w.Code, undeclared)
			}

			if tt.want == tt.status && (w.Body.Len() != 0 || undeclared.Writer != nil) {
				t.Fatalf("body %q, writer %v", w.Body.String(), undeclared.Writer)
			}
		})
	}
}
