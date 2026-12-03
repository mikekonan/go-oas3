package loader

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

const spec = `openapi: 3.0.0
info: {title: t, version: 1.0.0}
paths: {}
components:
  schemas:
    Local: {type: string}
    Other: {$ref: '%s/other.yaml#/Box'}
    Moved: {$ref: 'moved.yaml#/Box'}
`

// TestHeadersStayOnSpecHost: the -authorization headers go to the host of
// the spec, not to the host of a $ref or of a redirect.
func TestHeadersStayOnSpecHost(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	record := func(host string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen[host+r.URL.Path] = r.Header.Get("Authorization")
	}

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("other", r)
		fmt.Fprint(w, "Box: {type: string}\n")
	}))
	t.Cleanup(other.Close)

	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("main", r)
		if r.URL.Path == "/moved.yaml" {
			http.Redirect(w, r, other.URL+"/moved.yaml", http.StatusFound)

			return
		}

		fmt.Fprintf(w, spec, other.URL)
	}))
	t.Cleanup(main.Close)

	cfg := &configurator.Config{SwaggerAddr: main.URL + "/spec.yaml", Authorization: "Authorization:Bearer secret"}
	if _, err := New(cfg).Load(); err != nil {
		t.Fatalf("load: %v", err)
	}

	want := map[string]string{
		"main/spec.yaml":   "Bearer secret",
		"main/moved.yaml":  "Bearer secret",
		"other/other.yaml": "",
		"other/moved.yaml": "",
	}
	for k, v := range want {
		if got, ok := seen[k]; !ok || got != v {
			t.Errorf("%s: got %q (requested %v), want %q", k, got, ok, v)
		}
	}
}

// TestRemoteSpecReadsNoFiles: a spec read over HTTP cannot read a local
// file through a $ref.
func TestRemoteSpecReadsNoFiles(t *testing.T) {
	local := filepath.Join(t.TempDir(), "local.yaml")
	if err := os.WriteFile(local, []byte("Box: {type: string}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved.yaml" {
			fmt.Fprint(w, "Box: {type: string}\n")

			return
		}

		fmt.Fprint(w, strings.Replace(spec, "'%s/other.yaml#/Box'", "'file://"+filepath.ToSlash(local)+"#/Box'", 1))
	}))
	t.Cleanup(srv.Close)

	_, err := New(&configurator.Config{SwaggerAddr: srv.URL + "/spec.yaml"}).Load()
	if err == nil || !strings.Contains(err.Error(), "cannot read local files") {
		t.Fatalf("got %v", err)
	}
}
