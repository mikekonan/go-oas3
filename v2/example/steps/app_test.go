package steps

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mikekonan/go-oas3/v2/oas"
)

type (
	fixture struct {
		router http.Handler
		j      *journal
		hold   *hold
		calls  *atomic.Int32
		lent   *atomic.Int32
		store  *memStore
		obs    *observed
	}
	observed struct {
		events []oas.Event
	}
	stepCase struct {
		name    string
		method  string
		path    string
		token   string
		status  int
		body    string
		journal []string
		// failed is the step in EventStepFailed, "" when there is none.
		failed string
	}
)

// newFixture mounts the service. tune changes the idempotency group Loans.
func newFixture(t *testing.T, tune ...func(g *oas.Idempotency[LoansStepInput])) *fixture {
	t.Helper()
	f := &fixture{j: &journal{}, calls: &atomic.Int32{}, lent: &atomic.Int32{}, obs: &observed{}}
	f.store = &memStore{
		held: map[oas.IdempotencyKey]bool{{Scope: "alice", Key: "k-busy"}: true},
		kept: map[oas.IdempotencyKey]oas.Kept{},
	}
	f.hold = &hold{j: f.j, held: map[string]bool{"shelves/busy": true}}
	c := &cache{seen: map[string]entry{
		"book-8":  {status: http.StatusCreated, body: []byte(`{}`)},
		"book-9":  {status: http.StatusOK, header: http.Header{"X-Other": {"1"}}, body: []byte(`{}`)},
		"book-10": {status: http.StatusOK, header: http.Header{"Content-Type": {"text/plain"}}, body: []byte(`{}`)},
	}}
	group := loans(f.store)
	for _, fn := range tune {
		fn(&group)
	}

	router := chi.NewRouter()
	err := Mount(router, Services{
		SecuritySchemas: SecuritySchemas{Token: tokens},
		Steps:           Steps{Trail: trail{j: f.j}, Hold: f.hold, Note: note{}, Cache: c, Loans: group},
		Books:           booksService{calls: f.calls},
		Loans:           loansService{calls: f.lent},
		Health:          healthService{},
		Shelves:         shelvesService{},
	}, failures{}, oas.Classify(byErr), oas.Observe(f.obs))
	if err != nil {
		t.Fatalf("mount: %v", err)
	}

	f.router = router

	return f
}

// do serves the request in place, so everything the steps do after the
// response is written is done when it returns.
func (f *fixture) do(method string, path string, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)

	return rec
}

func (o *observed) Observe(_ context.Context, e oas.Event) {
	o.events = append(o.events, e)
}

func (o *observed) stepFailed() string {
	i := slices.IndexFunc(o.events, func(e oas.Event) bool { return e.Kind == oas.EventStepFailed })
	if i < 0 {
		return ""
	}

	return o.events[i].Field
}

// TestStepsAroundHandler: Trail comes from the root of the spec, Hold from
// the operation, in that order; their Finish runs in the reverse order,
// once, on every response a passed Before leads to. A Before error gets its
// class from the classifier, Internal without one.
func TestStepsAroundHandler(t *testing.T) {
	for _, sc := range []stepCase{
		{
			// Note reads the result of Hold and sorts its copy of the labels:
			// the handler gets them as they came.
			"passes", http.MethodPut, "/shelves/aa?labels=b&labels=a", "t-alice", 200,
			`{"hold":"shelves/aa","key":"held shelves/aa, labels a,b","op":"put alice b,a"}`,
			[]string{"trail PutShelvesShelf", "hold shelves/aa by alice", "release shelves/aa at 200", "trail done 200"}, "",
		},
		{
			"held: conflict", http.MethodPut, "/shelves/busy", "t-alice", 409, `{"error":"shelf is held"}`,
			[]string{"trail PutShelvesShelf", "trail done 409"}, "Hold",
		},
		{
			"unclassified: internal", http.MethodPut, "/shelves/jam", "t-alice", 500, `{"error":"shelf is jammed"}`,
			[]string{"trail PutShelvesShelf", "trail done 500"}, "Hold",
		},
		{
			"finish fails, later finishers see the failure", http.MethodPut, "/shelves/stuck", "t-alice", 500, `{"error":"step Hold: shelf is stuck"}`,
			[]string{"trail PutShelvesShelf", "hold shelves/stuck by alice", "release shelves/stuck at 200", "trail done 500"}, "Hold",
		},
		{
			"no response: finishers still run", http.MethodPut, "/shelves/none", "t-alice", 500, "internal server error",
			[]string{"trail PutShelvesShelf", "hold shelves/none by alice", "release shelves/none at 500", "trail done 500"}, "",
		},
		{
			"guard rejects: no step runs", http.MethodPut, "/shelves/aa", "t-eve", 401, `{"error":"unknown token"}`,
			nil, "",
		},
		{
			"root step on an operation without security", http.MethodGet, "/health", "", 204, "",
			[]string{"trail GetHealth", "trail done 204"}, "",
		},
	} {
		t.Run(sc.name, func(t *testing.T) {
			f := newFixture(t)
			rec := f.do(sc.method, sc.path, sc.token)
			if body := strings.TrimSpace(rec.Body.String()); rec.Code != sc.status || body != sc.body {
				t.Fatalf("got %d %s, want %d %s", rec.Code, body, sc.status, sc.body)
			}

			if !slices.Equal(f.j.lines, sc.journal) {
				t.Fatalf("journal %q, want %q", f.j.lines, sc.journal)
			}

			if got := f.obs.stepFailed(); got != sc.failed {
				t.Fatalf("step failed %q, want %q", got, sc.failed)
			}

			if len(f.hold.held) != 1 {
				t.Fatalf("held %v: a hold was not let go", f.hold.held)
			}
		})
	}
}

// TestStepFinishAfterPanic: a panic of the handler still lets the shelf go.
func TestStepFinishAfterPanic(t *testing.T) {
	f := newFixture(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no panic")
			}
		}()

		f.do(http.MethodPut, "/shelves/boom", "t-alice")
	}()

	want := []string{"trail PutShelvesShelf", "hold shelves/boom by alice", "release shelves/boom at 500", "trail done 500"}
	if !slices.Equal(f.j.lines, want) || f.hold.held["shelves/boom"] {
		t.Fatalf("journal %q, held %v", f.j.lines, f.hold.held)
	}
}

// TestStepAnswers: Cache runs before security and answers a book it has
// seen with the stored response, so neither the guard nor the handler
// runs. An answer must have a status, headers and a content type that the
// operation declares, else the client gets 500.
func TestStepAnswers(t *testing.T) {
	f := newFixture(t)
	for _, sc := range []struct {
		name   string
		path   string
		token  string
		status int
		cache  string
		body   string
		calls  int32
		failed string
	}{
		{"miss", "/books/3", "t-alice", 200, "miss", `{"hold":"","key":"book-3","op":"get 3"}`, 1, ""},
		{"hit", "/books/3", "t-alice", 200, "hit", `{"hold":"","key":"book-3","op":"get 3"}`, 1, ""},
		{"hit skips the guard: a wrong token gets it", "/books/3", "t-eve", 200, "hit", `{"hold":"","key":"book-3","op":"get 3"}`, 1, ""},
		{"404 is not kept", "/books/404", "t-alice", 404, "", `{"error":"no such book"}`, 2, ""},
		{"404 again", "/books/404", "t-alice", 404, "", `{"error":"no such book"}`, 3, ""},
		{"undeclared status", "/books/8", "t-alice", 500, "", "internal server error", 3, ""},
		{"undeclared header", "/books/9", "t-alice", 500, "", "internal server error", 3, "Cache"},
		{"undeclared content type", "/books/10", "t-alice", 500, "", "internal server error", 3, "Cache"},
	} {
		f.obs.events = nil
		rec := f.do(http.MethodGet, sc.path, sc.token)
		body := strings.TrimSpace(rec.Body.String())
		if rec.Code != sc.status || body != sc.body || rec.Header().Get("X-Cache") != sc.cache {
			t.Fatalf("%s: got %d %s x-cache %q, want %d %s %q", sc.name, rec.Code, body, rec.Header().Get("X-Cache"), sc.status, sc.body, sc.cache)
		}

		if sc.status == 200 && rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: content type %q", sc.name, rec.Header().Get("Content-Type"))
		}

		if got := f.calls.Load(); got != sc.calls {
			t.Fatalf("%s: handler ran %d times, want %d", sc.name, got, sc.calls)
		}

		if got := f.obs.stepFailed(); got != sc.failed {
			t.Fatalf("%s: step failed %q, want %q", sc.name, got, sc.failed)
		}
	}

	if len(f.j.lines) != 0 {
		t.Fatalf("Trail ran where the operation turns it off: %q", f.j.lines)
	}
}

// TestStepsRequired: Mount refuses a service without the code of a step.
func TestStepsRequired(t *testing.T) {
	err := Mount(chi.NewRouter(), Services{
		SecuritySchemas: SecuritySchemas{Token: tokens},
		Steps:           Steps{Trail: trail{j: &journal{}}},
		Books:           booksService{calls: &atomic.Int32{}},
		Loans:           loansService{calls: &atomic.Int32{}},
		Health:          healthService{},
		Shelves:         shelvesService{},
	}, failures{})
	if err == nil || !strings.Contains(err.Error(), "Steps.Hold") || !strings.Contains(err.Error(), "Steps.Cache") ||
		!strings.Contains(err.Error(), "Steps.Loans.Key") || !strings.Contains(err.Error(), "Steps.Loans.Store") {
		t.Fatalf("mount: %v", err)
	}
}

// TestHandlerTakesItsSteps: the Handler of a tag needs the steps of its
// operations only. Health runs Trail, so Trail alone mounts it, and without
// Trail it panics naming Trail.
func TestHandlerTakesItsSteps(t *testing.T) {
	HealthHandler(healthService{}, chi.NewRouter(), nil, Steps{Trail: trail{j: &journal{}}})

	defer func() {
		if v := recover(); v == nil || !strings.Contains(fmt.Sprint(v), "Steps.Trail") || strings.Contains(fmt.Sprint(v), "Steps.Hold") {
			t.Fatalf("panic %v, want one naming Steps.Trail only", v)
		}
	}()

	HealthHandler(healthService{}, chi.NewRouter(), nil, Steps{})
}

// TestPassWithSteps: a bad request that PassBadRequests passes would reach
// the handler without the steps, so Mount refuses it for an operation with
// steps.
func TestPassWithSteps(t *testing.T) {
	err := Mount(chi.NewRouter(), Services{
		SecuritySchemas: SecuritySchemas{Token: tokens},
		Steps:           Steps{Trail: trail{j: &journal{}}, Hold: &hold{j: &journal{}}, Note: note{}, Cache: &cache{}, Loans: loans(&memStore{})},
		Books:           booksService{calls: &atomic.Int32{}},
		Loans:           loansService{calls: &atomic.Int32{}},
		Health:          healthService{},
		Shelves:         shelvesService{},
	}, failures{}, oas.PassBadRequests("GetBooksID"))
	if err == nil || !strings.Contains(err.Error(), "PassBadRequests: operation GetBooksID has steps (Cache)") {
		t.Fatalf("mount: %v", err)
	}
}

// TestStepArgsPerCall: each call of a step gets its own copy of the args
// of the spec, so a step that changes them does not change them for the
// next request.
func TestStepArgsPerCall(t *testing.T) {
	var seen []string
	hold := oas.StepFunc[HoldStepInput, string](func(_ context.Context, _ HoldStepInput, args []string) (string, error) {
		seen = append(seen, args[0])
		args[0] = "changed"

		return "held", nil
	})
	router := chi.NewRouter()
	err := Mount(router, Services{
		SecuritySchemas: SecuritySchemas{Token: tokens},
		Steps:           Steps{Trail: trail{j: &journal{}}, Hold: hold, Note: note{}, Cache: &cache{}, Loans: loans(&memStore{})},
		Books:           booksService{calls: &atomic.Int32{}},
		Loans:           loansService{calls: &atomic.Int32{}},
		Health:          healthService{},
		Shelves:         shelvesService{},
	}, failures{})
	if err != nil {
		t.Fatalf("mount: %v", err)
	}

	for range 2 {
		req := httptest.NewRequest(http.MethodPut, "/shelves/aa", nil)
		req.Header.Set("Authorization", "Bearer t-alice")
		router.ServeHTTP(httptest.NewRecorder(), req)
	}

	if want := []string{"shelves", "shelves"}; !slices.Equal(seen, want) {
		t.Fatalf("args[0] per request %q, want %q", seen, want)
	}
}

// TestIdempotency: the group Loans keeps the response of the handler for a
// reader and a key. The same request gets it again without the handler; the
// same key with another body, or on another operation, gets the mismatch
// status; a key that another request holds gets the busy status. Each
// operation picks its statuses in the spec.
func TestIdempotency(t *testing.T) {
	f := newFixture(t)
	for _, sc := range []struct {
		name   string
		path   string
		token  string
		key    string
		body   string
		status int
		want   string
		loan   string
		lent   int32
		failed string
	}{
		{"first", "/loans", "t-alice", "k1", `{"book":1}`, 201, `{"book":1,"id":1}`, "1", 1, ""},
		{"replay", "/loans", "t-alice", "k1", `{"book":1}`, 201, `{"book":1,"id":1}`, "1", 1, ""},
		{"another body", "/loans", "t-alice", "k1", `{"book":2}`, 422, `{"error":"the idempotency key was used for another request"}`, "", 1, ""},
		{"another query", "/loans?copy=2", "t-alice", "k1", `{"book":1}`, 422, `{"error":"the idempotency key was used for another request"}`, "", 1, ""},
		{"another reader", "/loans", "t-bob", "k1", `{"book":1}`, 201, `{"book":1,"id":2}`, "2", 2, ""},
		{"busy", "/loans", "t-alice", "k-busy", `{"book":1}`, 409, `{"error":"a request with this idempotency key is in progress"}`, "", 2, ""},
		{"no key", "/loans", "t-alice", "", `{"book":1}`, 201, `{"book":1,"id":3}`, "3", 3, ""},
		{"no key again", "/loans", "t-alice", "", `{"book":1}`, 201, `{"book":1,"id":4}`, "4", 4, ""},
		{"store fails: response stays", "/loans", "t-alice", "k-full", `{"book":1}`, 201, `{"book":1,"id":5}`, "5", 5, "Loans"},
		{"nothing was kept", "/loans", "t-alice", "k-full", `{"book":1}`, 201, `{"book":1,"id":6}`, "6", 6, "Loans"},
		{"key of another operation", "/renewals", "t-alice", "k1", `{"book":1}`, 400, `{"error":"the idempotency key was used for another request"}`, "", 6, ""},
		{"busy status of the operation", "/renewals", "t-alice", "k-busy", `{"book":1}`, 429, `{"error":"a request with this idempotency key is in progress"}`, "", 6, ""},
	} {
		f.obs.events = nil
		req := httptest.NewRequest(http.MethodPost, sc.path, strings.NewReader(sc.body))
		req.Header.Set("Authorization", "Bearer "+sc.token)
		req.Header.Set("Content-Type", "application/json")
		if sc.key != "" {
			req.Header.Set("Idempotency-Key", sc.key)
		}

		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		body := strings.TrimSpace(rec.Body.String())
		if rec.Code != sc.status || body != sc.want || rec.Header().Get("X-Loan") != sc.loan {
			t.Fatalf("%s: got %d %s x-loan %q, want %d %s %q", sc.name, rec.Code, body, rec.Header().Get("X-Loan"), sc.status, sc.want, sc.loan)
		}

		if rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: content type %q", sc.name, rec.Header().Get("Content-Type"))
		}

		if got := f.lent.Load(); got != sc.lent {
			t.Fatalf("%s: handler ran %d times, want %d", sc.name, got, sc.lent)
		}

		if got := f.obs.stepFailed(); got != sc.failed {
			t.Fatalf("%s: step failed %q, want %q", sc.name, got, sc.failed)
		}

		if len(f.store.held) != 1 {
			t.Fatalf("%s: held %v: a key was not let go", sc.name, f.store.held)
		}
	}
}

// post sends a loan request with an idempotency key.
func (f *fixture) post(ctx context.Context, key string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/loans", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer t-alice")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)

	return rec
}

// TestIdempotencyCallbacks: Same, Busy and Keep change what the defaults
// do; by default a response is kept even when the client went away.
func TestIdempotencyCallbacks(t *testing.T) {
	t.Run("client went away", func(t *testing.T) {
		f := newFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		f.post(ctx, "k1", `{"book":1}`)
		if f.lent.Load() != 1 {
			t.Fatalf("handler ran %d times, want 1", f.lent.Load())
		}

		rec := f.post(t.Context(), "k1", `{"book":1}`)
		if rec.Code != 201 || f.lent.Load() != 1 {
			t.Fatalf("got %d %s, handler ran %d times", rec.Code, rec.Body.String(), f.lent.Load())
		}
	})

	t.Run("Keep", func(t *testing.T) {
		f := newFixture(t, func(g *oas.Idempotency[LoansStepInput]) {
			g.Keep = func(context.Context, *oas.Outgoing) bool { return false }
		})
		f.post(t.Context(), "k1", `{"book":1}`)
		f.post(t.Context(), "k1", `{"book":1}`)
		if f.lent.Load() != 2 {
			t.Fatalf("handler ran %d times, want 2", f.lent.Load())
		}
	})

	t.Run("Same", func(t *testing.T) {
		f := newFixture(t, func(g *oas.Idempotency[LoansStepInput]) {
			g.Same = func(context.Context, LoansStepInput) (string, error) { return "any", nil }
		})
		f.post(t.Context(), "k1", `{"book":1}`)
		rec := f.post(t.Context(), "k1", `{"book":2}`)
		if rec.Code != 201 || strings.TrimSpace(rec.Body.String()) != `{"book":1,"id":1}` {
			t.Fatalf("got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("no Scope on an operation with security", func(t *testing.T) {
		f := newFixture(t, func(g *oas.Idempotency[LoansStepInput]) {
			g.Key = func(_ context.Context, in LoansStepInput) (oas.IdempotencyKey, error) {
				return oas.IdempotencyKey{Key: in.GetIdempotencyKey()}, nil
			}
		})
		rec := f.post(t.Context(), "k1", `{"book":1}`)
		if rec.Code != 500 || f.lent.Load() != 0 || f.obs.stepFailed() != "Loans" {
			t.Fatalf("got %d %s, handler ran %d times, step failed %q", rec.Code, rec.Body.String(), f.lent.Load(), f.obs.stepFailed())
		}
	})

	t.Run("Busy", func(t *testing.T) {
		var attempts []int
		var f *fixture
		f = newFixture(t, func(g *oas.Idempotency[LoansStepInput]) {
			g.Busy = func(_ context.Context, key oas.IdempotencyKey, attempt int) bool {
				attempts = append(attempts, attempt)
				f.store.mu.Lock()
				delete(f.store.held, key)
				f.store.mu.Unlock()

				return true
			}
		})
		rec := f.post(t.Context(), "k-busy", `{"book":1}`)
		if rec.Code != 201 || !slices.Equal(attempts, []int{1}) {
			t.Fatalf("got %d %s, attempts %v", rec.Code, rec.Body.String(), attempts)
		}
	})
}
