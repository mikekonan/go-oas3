package migrate

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMovedNamesAreInOAS: every name that migrate moves to oas is declared
// there.
func TestMovedNamesAreInOAS(t *testing.T) {
	files, _ := filepath.Glob("../../oas/*.go")
	names := map[string]bool{}
	for _, name := range files {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}

		for n := range topLevel(f) {
			names[n] = true
		}
	}

	for _, name := range moved {
		if !names[name] {
			t.Errorf("oas does not declare %s", name)
		}
	}
}

// TestRun: what migrate rewrites, what it leaves for a person, and that a
// second run changes nothing.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module shop\n")
	write(t, dir, "gen/routes_gen.go", `package gen

func Mount() {}

type (
	GetARequest  int
	GetAResponse int
	GetBResponse int
	GetCResponse int
)

var GetA200, GetA404, GetC200Json, GetC200Xml int
`)
	write(t, dir, "app/a.go", `package app

import (
	"context"

	"shop/gen"
)

func (s) GetA(_ context.Context, req gen.GetARequest) gen.GetAResponse {
	b := gen.GetAResponseBuilder()
	use(b)
	if req.Bad {
		return b.StatusCode200().Build()
	}

	return gen.GetAResponseBuilder().StatusCode404().
		ApplicationJson().
		Body(1).Build()
}

func (s) GetB() gen.GetBResponse {
	return gen.GetBResponseBuilder().StatusCode500().Build()
}

func (s) GetC() gen.GetCResponse {
	return gen.GetCResponseBuilder().StatusCode200().ApplicationXml().Body(gen.Gone).Build()
}
`)
	write(t, dir, "app/hooks.go", `package app

import "shop/gen"

import "github.com/mikekonan/go-oas3/v2/oas"

var hooks gen.Hooks
`)

	report, err := Run(filepath.Join(dir, "gen"), []string{filepath.Join(dir, "app")})
	if err != nil {
		t.Fatal(err)
	}

	var manual []string
	for _, m := range report.Manual {
		manual = append(manual, m[strings.Index(m, "app/"):])
	}

	want := []string{
		"app/a.go:10:2: b is used outside a response chain; rewrite it by hand",
		"app/a.go:22:9: gen.GetB500 is not in the v2 package",
		"app/a.go:26:73: gen.Gone is not in the v2 package; see MIGRATION.md",
	}
	if !slices.Equal(manual, want) {
		t.Errorf("manual:\n%s", strings.Join(manual, "\n"))
	}

	a := read(t, dir, "app/a.go")
	for _, s := range []string{
		"return gen.GetA200\n",
		"return gen.GetA404.\n\t\tBody(1)\n",
		"return gen.GetC200Xml.Body(gen.Gone)\n",
	} {
		if !strings.Contains(a, s) {
			t.Errorf("a.go has no %q:\n%s", s, a)
		}
	}

	if hooks := read(t, dir, "app/hooks.go"); strings.Contains(hooks, "shop/gen") || !strings.Contains(hooks, "var hooks oas.Hooks") {
		t.Errorf("hooks.go:\n%s", hooks)
	}

	again, err := Run(filepath.Join(dir, "gen"), []string{filepath.Join(dir, "app")})
	if err != nil || len(again.Changed) != 0 || len(again.Manual) != len(want) {
		t.Errorf("second run: %v, %v", again, err)
	}
}

func write(t *testing.T, dir string, name string, text string) {
	t.Helper()
	name = filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir string, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}
