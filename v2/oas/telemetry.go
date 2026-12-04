package oas

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"time"
)

// Sink is where a marked value goes. The generator sets it from x-log and
// x-trace; one value may go to several sinks.
type Sink uint8

const (
	// LogEvery puts the value in every log line written with the context
	// of the request, from the handler down, and in the final line.
	LogEvery Sink = 1 << iota
	// LogFinal puts the value in the final line of the request only.
	LogFinal
	// TraceAttr puts the value on the span of the operation.
	TraceAttr
)

// Tracer starts the span of an operation. An adapter to a tracing library
// implements it outside this package. The context it returns carries the
// span: the handler, its logger and its clients get that context.
type Tracer interface {
	Start(ctx context.Context, name string) (context.Context, Span)
}

// Span is the span of one request.
type Span interface {
	// SetAttributes adds the values marked by x-trace.
	SetAttributes(attrs ...slog.Attr)
	// End ends the span with the final event of the request: EventDone.
	End(done Event)
}

// Field is one field of R and what the spec marks on it.
type Field[R any] struct {
	at   part
	take func(r R, s *values)
}

// part is when a field of the request is read: a parameter once the
// parameters parse, a field of the body once the body decodes, after the
// guards, and the raw request when the request is over.
type part uint8

const (
	inParams part = iota
	inBody
	inRaw
)

// Mark is one flag of a field of type T: a value under a key in some sinks.
// The constructors bind each flag to the types it fits, so a flag that does
// not fit the field does not compile.
type Mark[T any] struct {
	key  string
	to   Sink
	flag flag[T]
}

// flag takes one value from a field. ok is false when the field is absent;
// a flag returns false to leave the value out.
type flag[T any] interface {
	value(v T, ok bool) (slog.Value, bool)
}

type (
	whole[T any]                          struct{}
	text[T ~string]                       struct{ max, mask int }
	length[T ~string | ~[]byte]           struct{}
	count[S ~[]E, E any]                  struct{}
	keys[M ~map[K]V, K comparable, V any] struct{}
	hash[T any]                           struct{}
	present[T any]                        struct{}
	transform[T any]                      func(v T) slog.Value
)

// values are what the marks of one request took. every is complete before
// the handler runs and does not change after that, so the goroutines of the
// handler may read it.
type values struct {
	every, final, trace []slog.Attr
	span                Span
}

type fieldsKey struct{}

// On binds the marks to the field that get reads. get returns false when
// the field is absent. The field is read once the parameters parse.
func On[R any, T any](get func(r R) (T, bool), marks ...Mark[T]) Field[R] {
	return Field[R]{take: func(r R, s *values) {
		v, ok := get(r)
		for _, m := range marks {
			if val, keep := m.flag.value(v, ok); keep {
				s.add(m.to, slog.Attr{Key: m.key, Value: val})
			}
		}
	}}
}

// OnBody is On for a field of the request body. It is read once the body
// decodes, which is after the guards: a request they turn away has none.
func OnBody[R any, T any](get func(r R) (T, bool), marks ...Mark[T]) Field[R] {
	f := On(get, marks...)
	f.at = inBody

	return f
}

// OnRaw is On for a field of the raw request, such as the size of the
// body. It is read when the request is over, so it goes out even for a
// request that did not parse. RawBody is nil then for a body that was
// never read.
func OnRaw[R any, T any](get func(r R) (T, bool), marks ...Mark[T]) Field[R] {
	f := On(get, marks...)
	f.at = inRaw

	return f
}

// Whole is the value as it is. A number stays a number.
func Whole[T any](key string, to Sink) Mark[T] {
	return Mark[T]{key: key, to: to, flag: whole[T]{}}
}

// Text is a string masked and cut. mask runes stay at each end and ***
// replaces the rest; a string of 2*mask runes or less becomes ***. Then
// the result is cut to max runes. Zero turns either step off.
func Text[T ~string](key string, to Sink, max int, mask int) Mark[T] {
	return Mark[T]{key: key, to: to, flag: text[T]{max: max, mask: mask}}
}

// Length is the length of a string or a byte slice, in bytes.
func Length[T ~string | ~[]byte](key string, to Sink) Mark[T] {
	return Mark[T]{key: key, to: to, flag: length[T]{}}
}

// Count is the number of items of a slice.
func Count[S ~[]E, E any](key string, to Sink) Mark[S] {
	return Mark[S]{key: key, to: to, flag: count[S, E]{}}
}

// CountKeys is the number of keys of a map.
func CountKeys[M ~map[K]V, K comparable, V any](key string, to Sink) Mark[M] {
	return Mark[M]{key: key, to: to, flag: keys[M, K, V]{}}
}

// Hash lets two values be compared without showing them: the first 8
// bytes of the SHA-256 of the value, in hex. A value with few variants,
// such as a PIN, is found by trying them all; use a transform with a keyed
// hash for such a value.
func Hash[T any](key string, to Sink) Mark[T] {
	return Mark[T]{key: key, to: to, flag: hash[T]{}}
}

// Present is true when the field is there.
func Present[T any](key string, to Sink) Mark[T] {
	return Mark[T]{key: key, to: to, flag: present[T]{}}
}

// Transform is a transform of the service: the spec names it, the
// generated Transforms interface declares it, the service implements it.
func Transform[T any](key string, to Sink, f func(v T) slog.Value) Mark[T] {
	return Mark[T]{key: key, to: to, flag: transform[T](f)}
}

// Trace starts a span for every request with the tracer. The span is named
// after the method and the pattern of the operation, never the path.
func Trace(t Tracer) Option {
	return func(m *Mux) {
		m.tracer = t
	}
}

// LogFields are the values marked LogEvery for the request of ctx. An
// adapter to a logging library adds them to each line, as LogHandler does.
func LogFields(ctx context.Context) []slog.Attr {
	if s, _ := ctx.Value(fieldsKey{}).(*values); s != nil {
		return s.every
	}

	return nil
}

// NotZero is false for the zero value of a type: an optional field of a
// type the generator does not know, such as a uuid, that the request left
// out.
func NotZero[T any](v T) bool {
	return !reflect.ValueOf(&v).Elem().IsZero()
}

// LogHandler adds the values marked LogEvery to every record logged with
// the context of a request.
func LogHandler(h slog.Handler) slog.Handler {
	return logHandler{h}
}

// LogDone writes the final line of each request from EventDone: the
// operation, the status on the wire, the duration, the class and the cause
// of a failure, and the values marked by x-log. A status of 500 and above
// is an error.
func LogDone(l *slog.Logger) Observer {
	return ObserverFunc(func(ctx context.Context, e Event) {
		if e.Kind != EventDone {
			return
		}

		level := slog.LevelInfo
		if e.Status >= http.StatusInternalServerError {
			level = slog.LevelError
		}

		attrs := append([]slog.Attr{
			slog.String("op", e.Op.Name),
			slog.Int("status", e.Status),
			slog.Duration("duration", e.Duration),
		}, e.Fields...)
		if e.Err != nil {
			attrs = append(attrs, slog.String("class", e.Class.String()), slog.String("err", e.Err.Error()))
		}

		// The line has the marked values already; LogHandler must not add
		// them again.
		l.LogAttrs(context.WithValue(ctx, fieldsKey{}, (*values)(nil)), level, "request done", attrs...)
	})
}

// Fields adds the marked fields of the request.
func (r *Route[P]) Fields(fields ...Field[P]) *Route[P] {
	r.in = append(r.in, fields...)
	r.rt.marked = true

	return r
}

// Sent adds the marked fields of the response as it went out: its size
// and headers.
func (r *Route[P]) Sent(fields ...Field[*Outgoing]) *Route[P] {
	r.rt.sent = append(r.rt.sent, fields...)
	r.rt.marked = true

	return r
}

// Body adds the marked fields of a response body of type B. They are read
// from the body the service returned, for any status whose body is a B.
func (r *Route[P]) Body[B any](fields ...Field[B]) *Route[P] {
	r.rt.bodies = append(r.rt.bodies, func(body any, s *values) {
		b, ok := body.(B)
		if !ok {
			return
		}

		for _, f := range fields {
			f.take(b, s)
		}
	})
	r.rt.marked = true

	return r
}

func (l logHandler) Handle(ctx context.Context, r slog.Record) error {
	r.AddAttrs(LogFields(ctx)...)

	return l.Handler.Handle(ctx, r)
}

func (l logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{l.Handler.WithAttrs(attrs)}
}

func (l logHandler) WithGroup(name string) slog.Handler {
	return logHandler{l.Handler.WithGroup(name)}
}

type logHandler struct {
	slog.Handler
}

func (s *values) add(to Sink, a slog.Attr) {
	if to&LogEvery != 0 {
		s.every = append(s.every, a)
	}

	if to&LogFinal != 0 {
		s.final = append(s.final, a)
	}

	if to&TraceAttr != 0 {
		s.trace = append(s.trace, a)
		if s.span != nil {
			s.span.SetAttributes(a)
		}
	}
}

// take reads the fields of r that belong to one part of the request.
func take[R any](s *values, r R, list []Field[R], at part) {
	for _, f := range list {
		if f.at == at {
			f.take(r, s)
		}
	}
}

func (whole[T]) value(v T, ok bool) (slog.Value, bool) {
	return slog.AnyValue(v), ok
}

func (t text[T]) value(v T, ok bool) (slog.Value, bool) {
	r := []rune(string(v))
	if t.mask > 0 {
		hidden := []rune("***")
		if len(r) > 2*t.mask {
			hidden = slices.Concat(r[:t.mask], hidden, r[len(r)-t.mask:])
		}

		r = hidden
	}

	if t.max > 0 && len(r) > t.max {
		r = r[:t.max]
	}

	return slog.StringValue(string(r)), ok
}

func (length[T]) value(v T, ok bool) (slog.Value, bool) {
	return slog.IntValue(len(v)), ok
}

func (count[S, E]) value(v S, ok bool) (slog.Value, bool) {
	return slog.IntValue(len(v)), ok
}

func (keys[M, K, V]) value(v M, ok bool) (slog.Value, bool) {
	return slog.IntValue(len(v)), ok
}

func (hash[T]) value(v T, ok bool) (slog.Value, bool) {
	sum := sha256.Sum256(fmt.Append(nil, v))

	return slog.StringValue(hex.EncodeToString(sum[:8])), ok
}

func (present[T]) value(_ T, ok bool) (slog.Value, bool) {
	return slog.BoolValue(ok), true
}

func (f transform[T]) value(v T, ok bool) (slog.Value, bool) {
	if !ok {
		return slog.Value{}, false
	}

	return f(v), true
}

// start begins a request: the span, and the marked fields in the context.
func (m *Mux) start(w http.ResponseWriter, r *http.Request, rt *route) *call {
	c := &call{ctx: r.Context(), r: r, op: &rt.op, rt: rt, m: m, w: w, began: time.Now()}
	if m.tracer != nil {
		c.ctx, c.span = m.tracer.Start(c.ctx, rt.op.Method+" "+rt.op.Pattern)
	}

	if rt.marked {
		c.f = &values{span: c.span}
		c.ctx = context.WithValue(c.ctx, fieldsKey{}, c.f)
	}

	if c.ctx != r.Context() {
		c.r = r.WithContext(c.ctx)
	}

	return c
}

// end is the one final event of a request. A panic of the service still
// ends the span and the log line, then goes on up.
func (c *call) end() {
	v := recover()
	if v != nil {
		c.failed(Internal, fmt.Errorf("panic: %v", v))
		if c.status == 0 {
			c.status = http.StatusInternalServerError
		}
	}

	c.unwind()
	c.in.seal()

	e := Event{Kind: EventDone, Status: c.status, Duration: time.Since(c.began), Class: c.class, Err: c.err}
	if c.f != nil {
		if c.takeRaw != nil {
			c.takeRaw()
		}

		for _, b := range c.rt.bodies {
			b(c.body, c.f)
		}

		out := &Outgoing{Status: c.status, Body: c.sent, header: c.w.Header()}
		for _, f := range c.rt.sent {
			f.take(out, c.f)
		}

		e.Fields = append(slices.Clone(c.f.every), c.f.final...)
	}

	c.emit(e)
	if c.span != nil {
		e.Op, e.Request = c.op.clone(), c.r
		c.span.End(e)
	}

	if v != nil {
		panic(v)
	}
}
