package steps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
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
	name, ok := strings.CutPrefix(cred.Value, "t-")
	if !ok || name == "eve" {
		return Reader{}, oas.Deny(errUnknown)
	}

	return Reader{Name: name}, nil
})

// loans is the idempotency group Loans: a reader names a request with the
// Idempotency-Key header.
func loans(store *memStore) oas.Idempotency[LoansStepInput] {
	return oas.Idempotency[LoansStepInput]{
		Key: func(_ context.Context, in LoansStepInput) (oas.IdempotencyKey, error) {
			who, _ := in.SecurityToken()

			return oas.IdempotencyKey{Scope: who.Name, Key: in.GetIdempotencyKey()}, nil
		},
		Store: store,
	}
}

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
	// note writes down the shelf that Hold took. It sorts the labels it
	// got, which changes nothing for the handler.
	note struct{}
	// cache answers a book it has seen without the guard and the handler: it
	// runs before security, so a wrong token gets the book too. Keep there
	// only what anyone may see.
	cache struct {
		mu   sync.Mutex
		seen map[string]entry
	}
	entry struct {
		status int
		header http.Header
		body   []byte
	}
	// memStore keeps responses in memory. Put fails for the key "k-full".
	memStore struct {
		mu   sync.Mutex
		held map[oas.IdempotencyKey]bool
		kept map[oas.IdempotencyKey]oas.Kept
	}
	booksService struct {
		calls *atomic.Int32
	}
	loansService struct {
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

func (note) Before(_ context.Context, in NoteStepInput, _ []string) (string, error) {
	labels := in.GetLabels()
	slices.Sort(labels)

	return fmt.Sprintf("held %s, labels %s", in.StepHold(), strings.Join(labels, ",")), nil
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

func (s *memStore) Lock(_ context.Context, key oas.IdempotencyKey) (func(context.Context) error, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[key] {
		return nil, false, nil
	}

	s.held[key] = true

	return func(context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.held, key)

		return nil
	}, true, nil
}

func (s *memStore) Get(_ context.Context, key oas.IdempotencyKey) (oas.Kept, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.kept[key]

	return k, ok, nil
}

func (s *memStore) Put(_ context.Context, key oas.IdempotencyKey, k oas.Kept) error {
	if key.Key == "k-full" {
		return errors.New("store is full")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept[key] = k

	return nil
}

// PostLoans lends the book under a new loan id, so a replay shows whether
// the handler ran again.
func (l loansService) PostLoans(_ context.Context, req PostLoansRequest) PostLoansResponse {
	id := int(l.calls.Add(1))

	return PostLoans201.Headers(PostLoans201Headers{XLoan: strconv.Itoa(id)}).Body(Loan{Book: req.Body.Book, ID: id})
}

func (l loansService) PostRenewals(_ context.Context, req PostRenewalsRequest) PostRenewalsResponse {
	return PostRenewals200.Body(Loan{Book: req.Body.Book, ID: int(l.calls.Add(1))})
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

	op := "put " + req.Security.Token.Name
	if len(req.Query.Labels) > 0 {
		op += " " + strings.Join(req.Query.Labels, ",")
	}

	return PutShelvesShelf200.Body(Seen{Op: op, Hold: req.Steps.Hold, Key: req.Steps.Note})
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
