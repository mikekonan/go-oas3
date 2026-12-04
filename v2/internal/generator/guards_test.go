package generator

import (
	"fmt"
	"go/token"
	"strings"
	"testing"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

// TestEmptyBranchLast: the guards try an empty security requirement last,
// so a caller with a token is known to the handler.
func TestEmptyBranchLast(t *testing.T) {
	spec := `{"openapi": "3.0.0", "info": {"title": "t", "version": "1", "x-audience": "company-internal"},
		"paths": {"/things": {"get": {"security": [{}, {"Token": []}], "responses": {"204": {"description": "done"}}}}},
		"components": {"securitySchemes": {"Token": {"type": "http", "scheme": "bearer"}}}}`
	swagger, err := openapi3.NewLoader().LoadFromData([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}

	cfg := &configurator.Config{Package: "p", ComponentsPackage: "p"}
	n := NewNormalizer(false)
	g := New(n, NewType(n, cfg), cfg)
	o := g.operations(swagger)[0]
	got := fmt.Sprintf("%#v", jen.Add(g.operationLiteral(o, g.variants(o)[0])))
	if !strings.Contains(got, "{{SecuritySchemeToken}, {}}") {
		t.Fatalf("branches: %s", got)
	}
}

// TestSchemeName: a security scheme key becomes a Go name, whatever it is.
func TestSchemeName(t *testing.T) {
	for _, key := range []string{"Token", "api-key", "2fa", "tok }\nfunc init() {}"} {
		if name := NewNormalizer(true).schemeName(key); !token.IsIdentifier(name) {
			t.Errorf("%q: %q is not a Go name", key, name)
		}
	}
}

// TestScopesOnce: a scheme in several branches is one key of Scopes, and
// with -compat a scheme with other scopes in another branch has none.
func TestScopesOnce(t *testing.T) {
	tests := []struct {
		security string
		compat   bool
		want     int
	}{
		{`[{"Token": ["read"]}, {"Token": ["read"], "Key": []}]`, false, 1},
		{`[{"Token": ["read"]}, {"Token": ["write"]}]`, true, 0},
	}

	for _, tt := range tests {
		spec := `{"openapi": "3.0.0", "info": {"title": "t", "version": "1", "x-audience": "company-internal"},
			"paths": {"/things": {"get": {"security": ` + tt.security + `, "responses": {"204": {"description": "done"}}}}},
			"components": {"securitySchemes": {"Token": {"type": "http", "scheme": "bearer"},
				"Key": {"type": "apiKey", "in": "header", "name": "X-Key"}}}}`
		swagger, err := openapi3.NewLoader().LoadFromData([]byte(spec))
		if err != nil {
			t.Fatal(err)
		}

		cfg := &configurator.Config{Package: "p", ComponentsPackage: "p", Compat: tt.compat}
		n := NewNormalizer(false)
		g := New(n, NewType(n, cfg), cfg)
		o := g.operations(swagger)[0]
		got := fmt.Sprintf("%#v", jen.Add(g.operationLiteral(o, g.variants(o)[0])))
		if n := strings.Count(got, "SecuritySchemeToken:"); n != tt.want {
			t.Errorf("%s: %d keys in %s", tt.security, n, got)
		}
	}
}

// TestHTTPSchemeName: an http scheme is read by its own name in any case;
// v1 read "Bearer" and "digest" as basic.
func TestHTTPSchemeName(t *testing.T) {
	cfg := &configurator.Config{Package: "p", ComponentsPackage: "p", Compat: true}
	n := NewNormalizer(false)
	g := New(n, NewType(n, cfg), cfg)
	for scheme, want := range map[string]string{"bearer": `"Bearer "`, "Bearer": `"Bearer "`, "digest": `"Digest "`, "basic": `"Basic "`} {
		got := fmt.Sprintf("%#v", g.extractor(&openapi3.SecurityScheme{Type: "http", Scheme: scheme}))
		if !strings.Contains(got, want) {
			t.Errorf("%s: %s", scheme, got)
		}
	}
}
