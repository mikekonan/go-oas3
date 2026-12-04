package oas

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
)

var (
	// ErrBusy is the cause of the busy status of x-go-idempotency: another
	// request with the same key still runs.
	ErrBusy = errors.New("a request with this idempotency key is in progress")
	// ErrMismatch is the cause of the mismatch status of x-go-idempotency:
	// the key was used for another request.
	ErrMismatch = errors.New("the idempotency key was used for another request")
	// errNoScope: a key without Scope on an operation with security would
	// give one caller the kept response of another.
	errNoScope = errors.New("the idempotency key has no Scope on an operation with security, so two callers would share responses: set Scope")
)

// Idempotency is the code of the service for one group of
// x-go-idempotency (Strategy). The mux calls it after the guards and the
// steps, right before the handler. Key and Store are required; the other
// fields have the defaults of the IETF Idempotency-Key draft.
//
// A request whose response is kept gets that response again: the same
// status, the headers the status declares and the body; the handler does
// not run. The finishers of the guards see it, so they sign it again.
type Idempotency[In Input] struct {
	// Key names the request: whose key it is and the key itself, such as
	// the caller and the Idempotency-Key header. An empty Key.Key turns
	// idempotency off for the request. On an operation with security an
	// empty Scope fails the request: the handler does not run.
	Key func(ctx context.Context, in In) (IdempotencyKey, error)
	// Same is the fingerprint of the request. The same key with another
	// fingerprint gets the mismatch status. Default: SHA-256 of the name of
	// the operation, the path with the query, and the body, so a key reused
	// on another operation or another path is a mismatch too. Header
	// parameters are not part of it; add one through its getter on In when
	// it changes what the request does.
	Same func(ctx context.Context, in In) (string, error)
	// Busy decides what a request does while another one holds its key: it
	// may wait and return true to try again, or return false to answer
	// with the busy status. attempt counts from 1. Default: answer at once.
	Busy func(ctx context.Context, key IdempotencyKey, attempt int) bool
	// Store keeps the responses of the group.
	Store IdempotencyStore
	// Keep decides whether to keep a response. Default: every response
	// after the handler started, even when the client went away or the
	// handler panicked, so a retry never runs the handler again.
	Keep func(ctx context.Context, out *Outgoing) bool
}

// IdempotencyKey is the key of a request in its group.
type IdempotencyKey struct {
	// Scope is whose key it is, such as the caller, so two callers with the
	// same key do not share a response. It is required on an operation with
	// security; a service whose keys are unique across callers sets a
	// constant.
	Scope string
	Key   string
}

// IdempotencyStore keeps the responses of a group (Repository). It decides
// how long it keeps them.
type IdempotencyStore interface {
	// Lock takes the key for one request. ok is false when another request
	// holds it. unlock lets the key go; the mux calls it once.
	Lock(ctx context.Context, key IdempotencyKey) (unlock func(ctx context.Context) error, ok bool, err error)
	// Get reads the response kept for the key; ok is false when there is
	// none.
	Get(ctx context.Context, key IdempotencyKey) (k Kept, ok bool, err error)
	// Put keeps the response for the key.
	Put(ctx context.Context, key IdempotencyKey, k Kept) error
}

// Kept is a response that a group keeps, with the fingerprint of its
// request.
type Kept struct {
	Fingerprint string
	Status      int
	// Header has the Content-Type and the headers the status declares.
	Header http.Header
	Body   []byte
}

// failWith is a failure with a status the spec chose.
type failWith struct {
	status int
	err    error
}

// report is an error of a finisher that must not change the response: the
// observer gets it, the client gets the response.
type report struct {
	err error
}

// Idempotent binds a group of x-go-idempotency. busy and mismatch are the
// statuses the spec chose for the operation.
func (r *Route[P]) Idempotent[In Input](name string, g Idempotency[In], busy int, mismatch int, bind func(req P) In) *Route[P] {
	r.addStep(routeStep[P]{name: name, at: AfterSecurity, run: func(ctx context.Context, req P) (pass, error) {
		return g.before(ctx, name, bind(req), busy, mismatch)
	}})

	return r
}

func (f *failWith) Error() string {
	return f.err.Error()
}

func (f *failWith) Unwrap() error {
	return f.err
}

func (r *report) Error() string {
	return r.err.Error()
}

func (r *report) Unwrap() error {
	return r.err
}

// before answers with the kept response, fails, or holds the key for the
// handler. The key is let go in the finisher.
func (g Idempotency[In]) before(ctx context.Context, name string, in In, busy int, mismatch int) (pass, error) {
	none := pass{commit: func() {}}
	key, err := g.Key(ctx, in)
	if err != nil || key.Key == "" {
		return none, err
	}

	if key.Scope == "" && slices.ContainsFunc(in.Operation().Security, func(branch []SecurityScheme) bool { return len(branch) > 0 }) {
		return none, errNoScope
	}

	fp, err := g.fingerprint(ctx, in)
	if err != nil {
		return none, err
	}

	unlock, err := g.lock(ctx, key, busy)
	if err != nil {
		return none, err
	}

	kept, ok, err := g.Store.Get(ctx, key)
	if err != nil || ok {
		err = errors.Join(err, unlock(context.WithoutCancel(ctx)))
		switch {
		case err != nil:
			return none, err
		case kept.Fingerprint != fp:
			return none, &failWith{status: mismatch, err: ErrMismatch}
		default:
			return none, Answer(kept.Status, kept.Header, kept.Body)
		}
	}

	return pass{commit: func() {}, step: name, finish: func(ctx context.Context, out *Outgoing) error {
		return g.finish(ctx, key, fp, unlock, out)
	}}, nil
}

func (g Idempotency[In]) fingerprint(ctx context.Context, in In) (string, error) {
	if g.Same != nil {
		return g.Same(ctx, in)
	}

	head := in.Operation().Name + "\x00" + in.Raw().URL.RequestURI() + "\x00"
	sum := sha256.Sum256(append([]byte(head), in.RawBody()...))

	return hex.EncodeToString(sum[:]), nil
}

// lock takes the key, asking Busy while another request holds it.
func (g Idempotency[In]) lock(ctx context.Context, key IdempotencyKey, busy int) (func(ctx context.Context) error, error) {
	for attempt := 1; ; attempt++ {
		unlock, ok, err := g.Store.Lock(ctx, key)
		switch {
		case err != nil:
			return nil, err
		case ok:
			return unlock, nil
		case g.Busy == nil || ctx.Err() != nil || !g.Busy(ctx, key, attempt):
			return nil, &failWith{status: busy, err: ErrBusy}
		}
	}
}

// finish keeps the response and lets the key go. Neither error changes the
// response: the handler has done its work.
func (g Idempotency[In]) finish(ctx context.Context, key IdempotencyKey, fp string, unlock func(ctx context.Context) error, out *Outgoing) error {
	keep := true
	if g.Keep != nil {
		keep = g.Keep(ctx, out)
	}

	bg := context.WithoutCancel(ctx)
	var err error
	if keep {
		err = g.Store.Put(bg, key, Kept{Fingerprint: fp, Status: out.Status, Header: out.kept(), Body: bytes.Clone(out.Body)})
	}

	if err = errors.Join(err, unlock(bg)); err != nil {
		return &report{err: fmt.Errorf("keep %s/%s: %w", key.Scope, key.Key, err)}
	}

	return nil
}

// kept are the headers of the response that a replay may send: the
// Content-Type and the declared ones that are set.
func (o *Outgoing) kept() http.Header {
	h := http.Header{}
	if o.ct != "" {
		h.Set("Content-Type", o.ct)
	}

	for k := range o.declared {
		if vs := o.header.Values(k); len(vs) > 0 {
			h[k] = slices.Clone(vs)
		}
	}

	return h
}

// classOf is the class whose statuses have the status.
func classOf(status int) Class {
	for c := Internal; c <= Unavailable; c++ {
		for _, s := range c.statuses() {
			if s == status {
				return c
			}
		}
	}

	return Internal
}
