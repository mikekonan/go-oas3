package params

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// tracer records the spans of the requests.
type tracer struct {
	spans []*span
}

type span struct {
	name  string
	attrs map[string]any
	done  oas.Event
	ended bool
}

func (t *tracer) Start(ctx context.Context, name string) (context.Context, oas.Span) {
	s := &span{name: name, attrs: map[string]any{}}
	t.spans = append(t.spans, s)

	return ctx, s
}

func (s *span) SetAttributes(attrs ...slog.Attr) {
	for _, a := range attrs {
		s.attrs[a.Key] = a.Value.Any()
	}
}

func (s *span) End(done oas.Event) {
	s.done, s.ended = done, true
}

// posted is one request to the members operation: the log lines it wrote,
// the first being the line of the handler and the last the final line, and
// its span.
type posted struct {
	status int
	lines  []map[string]any
	span   *span
}

const memberBody = `{"name":"Ann","email":"ann@example.com","password":"hunter2","notes":{"b":"1","a":"2"}}`

func postMember(t *testing.T, path string, body string) posted {
	t.Helper()

	var buf bytes.Buffer
	log := slog.New(oas.LogHandler(slog.NewJSONHandler(&buf, nil)))
	tr := &tracer{}
	s := services
	s.Members = membersService{log: log}
	router := chi.NewRouter()
	if err := Mount(router, s, oas.Classify(byErr), oas.Trace(tr), oas.Observe(oas.LogDone(log))); err != nil {
		t.Fatalf("mount: %v", err)
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("x-request-id", "r-7")
	router.ServeHTTP(w, r)

	m := posted{status: w.Code}
	for line := range bytes.Lines(buf.Bytes()) {
		var l map[string]any
		if err := json.Unmarshal(line, &l); err != nil {
			t.Fatalf("log line %s: %v", line, err)
		}

		m.lines = append(m.lines, l)
	}

	if len(tr.spans) != 1 || !tr.spans[0].ended {
		t.Fatalf("spans %+v", tr.spans)
	}

	m.span = tr.spans[0]

	return m
}

// has fails unless each key has its value, and none of the absent keys is
// there.
func has(t *testing.T, what string, got map[string]any, want map[string]any, absent ...string) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s: %s is %v (%v), want %v", what, k, g, ok, v)
		}
	}

	for _, k := range absent {
		if g, ok := got[k]; ok {
			t.Errorf("%s: %s = %v should not go out", what, k, g)
		}
	}
}

// TestT12Fields: the line of the handler carries the request fields that
// x-log marks, the final line adds the body, the headers and the response,
// and the span carries what x-trace marks. A field without a mark does not
// go out; the email goes out masked to the log and only as a hash to the
// span, because the operation swaps its value for a hash in x-trace. The
// name goes to both under one key, cut in the log and whole in the span,
// and the body size and the response field reach the span as well.
func TestT12Fields(t *testing.T) {
	m := postMember(t, "/members/m1?note=private", memberBody)
	if m.status != http.StatusOK || len(m.lines) != 2 {
		t.Fatalf("status %d, lines %v", m.status, m.lines)
	}

	request := map[string]any{"member": "m1", "xRequestID": "r-7", "name": "An", "email": "an***om", "emailLength": 15.0, "passwordLength": 7.0, "notesKeys": "a,b"}
	hidden := []string{"note", "password", "emailHash", "notes"}
	has(t, "handler line", m.lines[0], request, append(hidden, "bodyLength", "headersCount", "responseOp", "status")...)

	final := map[string]any{"msg": "request done", "op": "PostMembersMember", "status": 200.0, "bodyLength": float64(len(memberBody)),
		"headersCount": 2.0, "responseOp": "post m1"}
	for k, v := range request {
		final[k] = v
	}

	has(t, "final line", m.lines[1], final, hidden...)

	sum := sha256.Sum256([]byte("ann@example.com"))
	span := map[string]any{"member": "m1", "xRequestID": "r-7", "name": "Ann", "emailHash": hex.EncodeToString(sum[:8]),
		"bodyLength": int64(len(memberBody)), "responseOp": "post m1"}
	has(t, "span", m.span.attrs, span, "email", "emailLength", "passwordLength", "notesKeys", "headersCount", "note")
	if m.span.name != "POST /members/{member}" || m.span.done.Kind != oas.EventDone {
		t.Fatalf("span %q, done %v", m.span.name, m.span.done.Kind)
	}
}

// TestT12Done: the final event has the status on the wire, for a failure
// of the service and for a request that did not parse. The operation
// declares no 400, so a bad body gets an undeclared 500 of class invalid.
// The raw fields go out even then, to the log and to the span; the parsed
// ones do not.
func TestT12Done(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		body   string
		status int
		class  oas.Class
		absent []string
	}{
		{"service failure", "/members/gone", memberBody, http.StatusNotFound, oas.NotFound, []string{"responseOp"}},
		{"bad body", "/members/m1", `{"email":`, http.StatusInternalServerError, oas.Invalid, []string{"email", "emailLength", "responseOp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := postMember(t, tc.path, tc.body)
			if len(m.lines) != 1 {
				t.Fatalf("lines %v", m.lines)
			}

			want := map[string]any{"status": float64(m.status), "class": tc.class.String(), "bodyLength": float64(len(tc.body)), "headersCount": 2.0}
			has(t, "final line", m.lines[0], want, tc.absent...)
			has(t, "span", m.span.attrs, map[string]any{"bodyLength": int64(len(tc.body))}, tc.absent...)
			if m.status != tc.status || m.span.done.Status != m.status || m.span.done.Err == nil {
				t.Fatalf("wire %d, span %d %v", m.status, m.span.done.Status, m.span.done.Err)
			}
		})
	}
}
