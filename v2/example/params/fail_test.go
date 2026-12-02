package params

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/mikekonan/go-oas3/v2/oas"
)

type failCase struct {
	name   string
	path   string
	status int
	body   string
}

// observed collects the events of the requests.
type observed struct{ events []oas.Event }

func (o *observed) Observe(_ context.Context, e oas.Event) {
	o.events = append(o.events, e)
}

func (o *observed) kind(kind oas.EventKind) (oas.Event, bool) {
	i := slices.IndexFunc(o.events, func(e oas.Event) bool { return e.Kind == kind })
	if i < 0 {
		return oas.Event{}, false
	}

	return o.events[i], true
}

func (fc failCase) run(t *testing.T) *observed {
	t.Helper()

	obs := &observed{}
	srv := newServer(t, oas.Observe(obs))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+fc.path, nil)
	if status, body := do(t, req); status != fc.status || body != fc.body {
		t.Fatalf("got %d %s, want %d %s", status, body, fc.status, fc.body)
	}

	return obs
}

// TestT02FailByClass: the service returns its error, the classifier gives
// the class and the operation the status. A class without a declared
// status gives 500 and an undeclared event.
func TestT02FailByClass(t *testing.T) {
	t.Run("declared status", func(t *testing.T) {
		obs := failCase{path: "/books/404", status: 404, body: `{"error":"Not Found"}`}.run(t)
		if e, _ := obs.kind(oas.EventFailed); e.Class != oas.NotFound || !errors.Is(e.Err, errNoBook) {
			t.Fatalf("event %+v", e)
		}
	})

	t.Run("no status for the class", func(t *testing.T) {
		obs := failCase{path: "/books/500", status: 500, body: "internal server error"}.run(t)
		if e, ok := obs.kind(oas.EventUndeclared); !ok || e.Status != 500 {
			t.Fatalf("event %+v", e)
		}
	})
}

// TestT03BadRequestNotServed: a path that does not parse or check gets the
// declared 400 from Mount; the service and the parsed event never happen.
func TestT03BadRequestNotServed(t *testing.T) {
	for _, fc := range []failCase{
		{"not a number", "/books/x", 400, `{"error":"Bad Request"}`},
		{"below minimum", "/books/0", 400, `{"error":"Bad Request"}`},
	} {
		t.Run(fc.name, func(t *testing.T) {
			obs := fc.run(t)
			if _, parsed := obs.kind(oas.EventParsed); parsed {
				t.Fatal("the request reached the service")
			}

			if e, _ := obs.kind(oas.EventFailed); e.Class != oas.Invalid || e.Err == nil {
				t.Fatalf("event %+v", e)
			}
		})
	}
}

// TestT05AudienceOfOperation: info makes GetBooks company-internal, so the
// client sees the cause; GetBooksID is external-public, so the client sees
// the status text and the observer still gets the cause.
func TestT05AudienceOfOperation(t *testing.T) {
	failCase{path: "/books?page=1", status: 400, body: `{"error":"names is empty"}`}.run(t)

	obs := failCase{path: "/books/x", status: 400, body: `{"error":"Bad Request"}`}.run(t)
	if e, _ := obs.kind(oas.EventFailed); e.Err == nil || e.Err.Error() == "Bad Request" {
		t.Fatalf("event %+v", e)
	}
}
