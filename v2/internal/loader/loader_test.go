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

// TestCheck: kin-openapi matched keys without case and did not read query
// or additionalOperations. A spec that relied on the old reading stops
// instead of making other code.
func TestCheck(t *testing.T) {
	const head = "openapi: 3.0.3\ninfo: {title: t, version: 1.0.0}\n"
	tests := []struct {
		name string
		spec string
		want string
	}{
		{
			name: "schema key in another case",
			spec: "paths: {}\ncomponents:\n  schemas:\n    Parcel:\n      type: object\n" +
				"      properties:\n        code: {type: string, MaxLength: 3}\n",
			want: "components.schemas.Parcel.properties.code: write maxLength, not MaxLength",
		},
		{
			name: "parameter key in another case",
			spec: "paths:\n  /parcels:\n    get:\n      parameters:\n" +
				"        - {name: page, In: query, schema: {type: integer}}\n" +
				"      responses: {\"200\": {description: ok}}\n",
			want: "paths./parcels.get.parameters.0: write in, not In",
		},
		{
			name: "query operation",
			spec: "paths:\n  /parcels:\n    query:\n      responses: {\"200\": {description: ok}}\n",
			want: "paths./parcels: query and additionalOperations are OpenAPI 3.2",
		},
		{
			name: "property named like a key",
			spec: "paths: {}\ncomponents:\n  schemas:\n    Parcel:\n      type: object\n" +
				"      properties:\n        MaxLength: {type: integer}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "spec.yaml")
			if err := os.WriteFile(path, []byte(head+tt.spec), 0o600); err != nil {
				t.Fatal(err)
			}

			_, err := New(&configurator.Config{SwaggerAddr: path}).Load()
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("Load() = %v, want no error", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("Load() = %v, want %q", err, tt.want)
			}
		})
	}
}
