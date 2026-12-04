package params

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mikekonan/go-oas3/v2/oas"
)

type shelfCase struct {
	name   string
	method string
	path   string
	token  string
	cookie string
	status int
	body   string
	parsed bool
}

// serve sends the case and returns the response and the events.
func (sc shelfCase) serve(t *testing.T) (*http.Response, string, *observed) {
	t.Helper()

	obs := &observed{}
	srv := newServer(t, oas.Observe(obs))
	req, _ := http.NewRequest(sc.method, srv.URL+sc.path, strings.NewReader(`{"copies":2}`))
	req.Header.Set("Content-Type", "application/json")
	if sc.token != "" {
		req.Header.Set("Authorization", "Bearer "+sc.token)
	}

	if sc.cookie != "" {
		req.AddCookie(&http.Cookie{Name: "sid", Value: sc.cookie})
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}

	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	return resp, string(raw), obs
}

// TestGuardOfScheme: the Token guard reads the shelf through TokenInput,
// the scopes of the operation through the credential, and gives the handler
// a Reader. A guard error gets its class from the classifier of the
// service; a request without credentials is turned away before parsing.
// body is the error body, or the op that the handler saw. parsed: the
// whole request parsed, which a request that a guard turns away never is.
func TestGuardOfScheme(t *testing.T) {
	for _, sc := range []shelfCase{
		{"own shelf", http.MethodGet, "/shelves/ab", "t-alice", "", 200, "get alice", true},
		{"unknown token", http.MethodGet, "/shelves/ab", "t-eve", "", 401, `{"error":"unknown token"}`, false},
		{"other shelf", http.MethodGet, "/shelves/ab", "t-bob", "", 403, `{"error":"not your shelf"}`, false},
		{"write scope", http.MethodPut, "/shelves/aa", "t-bob", "", 403, `{"error":"read-only token"}`, false},
		{"write", http.MethodPut, "/shelves/aa", "t-alice", "", 200, "put alice", true},
		{"session branch", http.MethodPut, "/shelves/aa", "t-bob", "s1", 200, "put session", true},
		{"no credentials, bad shelf", http.MethodGet, "/shelves/a", "", "", 401, `{"error":"no credentials"}`, false},
		{"bad shelf from the path parameters", http.MethodPut, "/shelves/a", "t-alice", "", 400, `{"error":"Shelf: the length must be no less than 2."}`, false},
	} {
		t.Run(sc.name, func(t *testing.T) {
			resp, body, obs := sc.serve(t)
			var seen Seen
			if resp.StatusCode == http.StatusOK && json.Unmarshal([]byte(body), &seen) == nil {
				body = seen.Op
			}

			if body = strings.TrimSpace(body); resp.StatusCode != sc.status || body != sc.body {
				t.Fatalf("got %d %s, want %d %s", resp.StatusCode, body, sc.status, sc.body)
			}

			if _, parsed := obs.kind(oas.EventParsed); parsed != sc.parsed {
				t.Fatalf("parsed %v", parsed)
			}
		})
	}
}

// TestSignedResponse: the Token guard is also a Finisher. It signs the
// exact bytes of a 200 for its reader; a response let in by Session is not
// signed.
func TestSignedResponse(t *testing.T) {
	resp, body, _ := shelfCase{method: http.MethodGet, path: "/shelves/aa", token: "t-bob"}.serve(t)
	if got := resp.Header.Get("x-sign"); got == "" || got != sign("bob", []byte(body)) {
		t.Fatalf("x-sign %q for %s", got, body)
	}

	resp, _, _ = shelfCase{method: http.MethodPut, path: "/shelves/aa", token: "t-bob", cookie: "s1"}.serve(t)
	if resp.StatusCode != 200 || resp.Header.Get("x-sign") != "" {
		t.Fatalf("status %d, x-sign %q", resp.StatusCode, resp.Header.Get("x-sign"))
	}

	// The 400 of PUT declares x-sign: a bad book from a good token is
	// signed too.
	srv := newServer(t)
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/shelves/aa", strings.NewReader(`{"copies":"many"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer t-alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}

	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if got := resp.Header.Get("x-sign"); resp.StatusCode != 400 || got != sign("alice", raw) {
		t.Fatalf("status %d, x-sign %q for %s", resp.StatusCode, got, raw)
	}
}
