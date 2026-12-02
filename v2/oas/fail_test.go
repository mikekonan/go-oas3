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

// problem is the error body of PutThing, errorBodies what the generator
// writes for it and bodies what the service implements.
type problem struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

type errorBodies interface {
	Problem(f oas.Failure) problem
}

type bodies struct{}

type failCase struct {
	opts  []oas.Option
	fails []oas.FailStatus
	op    oas.Operation
	reply func(req putRequest) putResponse
}

var (
	errMissing = errors.New("thing is missing")
	errTaken   = errors.New("name is taken")
	errBadName = errors.New("name is bad")
	byErr      = oas.Classify(oas.ClassifierFunc(func(err error) oas.Class {
		switch {
		case errors.Is(err, errMissing):
			return oas.NotFound
		case errors.Is(err, errTaken):
			return oas.Conflict
		case errors.Is(err, errBadName):
			return oas.Invalid
		default:
			return 0
		}
	}))
)

func (bodies) Problem(f oas.Failure) problem {
	return problem{Status: f.Status, Message: f.Message, Field: f.Field}
}

// failsOf are the failure statuses: each with the problem body, 0 is
// "default".
func failsOf(statuses ...int) []oas.FailStatus {
	var e errorBodies = bodies{}
	out := make([]oas.FailStatus, 0, len(statuses))
	for _, s := range statuses {
		out = append(out, oas.Fails(s).Body("application/json", e, errorBodies.Problem))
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
	m := oas.NewMux(stdRouter{mux}, (*http.Request).PathValue, opts...)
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

// TestT02ClassToStatus: the classifier gives the class, the class the first
// declared status, then "default", then an undeclared 500.
func TestT02ClassToStatus(t *testing.T) {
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
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := failCase{opts: []oas.Option{byErr}, fails: tt.fails, op: internal, reply: failWith(tt.err)}
			w, _, events := fc.serve(t, goodRequest())
			if w.Code != tt.status {
				t.Fatalf("status %d, want %d", w.Code, tt.status)
			}

			p := readProblem(t, w)
			if p.Status != tt.status || p.Message != tt.err.Error() {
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
		if w.Code != 500 || w.Body.String() != "internal server error\n" {
			t.Fatalf("response %d %q", w.Code, w.Body.String())
		}

		failed, _ := lastEvent(events, oas.EventFailed)
		undeclared, ok := lastEvent(events, oas.EventUndeclared)
		if failed.Status != 500 || !ok || undeclared.Status != 409 {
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

// TestT03BadRequest: a request that does not parse or does not pass
// security never reaches the service, unless PassBadRequests names it.
func TestT03BadRequest(t *testing.T) {
	internal := putOp
	internal.Audience = oas.ComponentInternal
	fails := append(failsOf(400), oas.Fails(401))

	t.Run("parse failure", func(t *testing.T) {
		r := goodRequest(func(r *http.Request) { r.URL.RawQuery = "status=bad&tag=ab" })
		w, calls, events := failCase{fails: fails, op: internal, reply: echo}.serve(t, r)
		if calls != 0 || w.Code != 400 {
			t.Fatalf("calls %d, status %d", calls, w.Code)
		}

		if p := readProblem(t, w); p.Message != `invalid status "bad"` || p.Field != "status" {
			t.Fatalf("body %+v", p)
		}

		e, _ := lastEvent(events, oas.EventFailed)
		if e.Class != oas.Invalid || e.Err.Error() != `invalid status "bad"` {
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
		m := oas.NewMux(stdRouter{http.NewServeMux()}, (*http.Request).PathValue, oas.PassBadRequests("Nope"))
		if err := m.Done(); err == nil || !strings.Contains(err.Error(), "Nope") {
			t.Fatalf("Done: %v", err)
		}
	})
}

// TestT05Audience: an external operation shows the status text only, an
// internal one the cause; the observer always gets the cause.
func TestT05Audience(t *testing.T) {
	r := func() *http.Request {
		return goodRequest(func(r *http.Request) { r.URL.RawQuery = "status=bad&tag=ab" })
	}
	op := func(a oas.Audience) oas.Operation {
		o := putOp
		o.Audience = a

		return o
	}

	tests := []struct {
		name    string
		op      oas.Operation
		opts    []oas.Option
		message string
		field   string
	}{
		{"external hides", op(oas.ExternalPublic), nil, "Bad Request", ""},
		{"partner hides", op(oas.ExternalPartner), nil, "Bad Request", ""},
		{"no audience hides", op(""), nil, "Bad Request", ""},
		{"internal shows", op(oas.CompanyInternal), nil, `invalid status "bad"`, "status"},
		{"policy by operation", op(oas.ExternalPublic), []oas.Option{oas.PolicyBy(func(oas.Operation) oas.Policy { return oas.Show{} })},
			`invalid status "bad"`, "status"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _, events := failCase{opts: tt.opts, fails: failsOf(400), op: tt.op, reply: echo}.serve(t, r())
			if p := readProblem(t, w); w.Code != 400 || p.Message != tt.message || p.Field != tt.field {
				t.Fatalf("response %d %+v", w.Code, p)
			}

			if e, _ := lastEvent(events, oas.EventFailed); e.Err == nil || e.Err.Error() != `invalid status "bad"` {
				t.Fatalf("event %+v", e)
			}
		})
	}
}
