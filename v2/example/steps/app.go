package steps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/mikekonan/go-oas3/v2/oas"
)

var (
	errBusy    = errors.New("shelf is held")
	errJammed  = errors.New("shelf is jammed")
	errStuck   = errors.New("shelf is stuck")
	errUnknown = errors.New("unknown token")
)

// byErr is the classifier of the service: a held shelf is a conflict.
var byErr = oas.ClassifierFunc(func(err error) oas.Class {
	if errors.Is(err, errBusy) {
		return oas.Conflict
	}

	return 0
})

// tokens is the guard of Token.
var tokens = oas.GuardFunc[TokenInput, Reader](func(_ context.Context, _ TokenInput, cred oas.Credential) (Reader, error) {
	if cred.Value != "t-alice" {
		return Reader{}, errUnknown
	}

	return Reader{Name: "alice"}, nil
})

type (
	// Reader is who a Token belongs to: the x-go-type of the scheme.
	Reader struct {
		Name string
	}
	// journal is what the steps did, in order.
	journal struct {
		mu    sync.Mutex
		lines []string
	}
	// trail writes a line before and after every request it runs on.
	trail struct {
		j *journal
	}
	// hold keeps a shelf for one request: another request for the shelf gets
	// 409 meanwhile. Finish lets the shelf go whatever the response is.
	hold struct {
		j    *journal
		mu   sync.Mutex
		held map[string]bool
	}
	// cache answers a book it has seen without the guard and the handler: it
	// runs before security.
	cache struct {
		mu   sync.Mutex
		seen map[string]entry
	}
	entry struct {
		status int
		header http.Header
		body   []byte
	}
	booksService struct {
		calls *atomic.Int32
	}
	healthService  struct{}
	shelvesService struct{}
	failures       struct{}
)

func (j *journal) add(format string, args ...any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.lines = append(j.lines, fmt.Sprintf(format, args...))
}

func (t trail) Before(_ context.Context, in TrailStepInput, _ []string) (struct{}, error) {
	t.j.add("trail %s", in.Operation().Name)

	return struct{}{}, nil
}

func (t trail) Finish(_ context.Context, _ struct{}, out *oas.Outgoing) error {
	t.j.add("trail done %d", out.Status)

	return nil
}

// Before holds the shelf under the name the spec gives in args.
func (h *hold) Before(_ context.Context, in HoldStepInput, args []string) (string, error) {
	who, _ := in.SecurityToken()
	id := args[0] + "/" + in.GetShelf()
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case in.GetShelf() == "jam":
		return "", errJammed
	case h.held[id]:
		return "", errBusy
	}

	h.held[id] = true
	h.j.add("hold %s by %s", id, who.Name)

	return id, nil
}

func (h *hold) Finish(_ context.Context, id string, out *oas.Outgoing) error {
	h.mu.Lock()
	delete(h.held, id)
	h.mu.Unlock()
	h.j.add("release %s at %d", id, out.Status)
	if id == "shelves/stuck" {
		return errStuck
	}

	return nil
}

// Before answers from the cache, or gives the handler the key.
func (c *cache) Before(_ context.Context, in CacheStepInput, _ []string) (string, error) {
	key := fmt.Sprintf("book-%d", in.GetID())
	c.mu.Lock()
	e, ok := c.seen[key]
	c.mu.Unlock()
	if ok {
		return "", oas.Answer(e.status, e.header, e.body)
	}

	return key, nil
}

// Finish keeps a 200 for the next request.
func (c *cache) Finish(_ context.Context, key string, out *oas.Outgoing) error {
	if out.Status != http.StatusOK {
		return nil
	}

	c.mu.Lock()
	c.seen[key] = entry{status: http.StatusOK, header: http.Header{"X-Cache": {"hit"}}, body: bytes.Clone(out.Body)}
	c.mu.Unlock()

	return out.Set("x-cache", "miss")
}

func (b booksService) GetBooksID(_ context.Context, req GetBooksIDRequest) GetBooksIDResponse {
	b.calls.Add(1)
	if req.Path.ID == 404 {
		return GetBooksID404.Body(Problem{Error: "no such book"})
	}

	return GetBooksID200.Headers(GetBooksID200Headers{}).Body(Seen{Op: fmt.Sprintf("get %d", req.Path.ID), Key: req.Steps.Cache})
}

func (healthService) GetHealth(context.Context, GetHealthRequest) GetHealthResponse {
	return GetHealth204
}

// PutShelvesShelf answers with what the steps gave it. The shelf "none"
// gets no response, a plain 500; "boom" panics.
func (shelvesService) PutShelvesShelf(_ context.Context, req PutShelvesShelfRequest) PutShelvesShelfResponse {
	switch req.Path.Shelf {
	case "none":
		return PutShelvesShelfResponse{}
	case "boom":
		panic("the shelf fell")
	}

	return PutShelvesShelf200.Body(Seen{Op: "put " + req.Security.Token.Name, Hold: req.Steps.Hold})
}

// Respond shows the cause.
func (failures) Respond(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
	f := fs[0]
	f.Message = http.StatusText(f.Status)
	if f.Err != nil {
		f.Message = f.Err.Error()
	}

	return f
}

func (failures) Problem(_ context.Context, _ oas.Operation, f oas.Failure) Problem {
	return Problem{Error: f.Message}
}
