package writer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dave/jennifer/jen"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
	"github.com/mikekonan/go-oas3/v2/internal/generator"
)

// TestWriteKeepsOldOutput: a file that does not render leaves every file of
// the previous output as it was.
func TestWriteKeepsOldOutput(t *testing.T) {
	dir := t.TempDir()
	routes := filepath.Join(dir, "routes_gen.go")
	if err := os.WriteFile(routes, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	broken := jen.NewFile("p")
	broken.Id("x").Op("=")
	result := &generator.Result{RouterCode: jen.NewFile("p"), SpecCode: jen.NewFile("p"), ComponentsCode: broken}
	if err := New(&configurator.Config{Path: dir, ComponentsPath: dir}).Write(result); err == nil {
		t.Fatal("broken code was written")
	}

	if got, _ := os.ReadFile(routes); string(got) != "old" {
		t.Errorf("routes_gen.go: got %q", got)
	}
}

// TestWriteMakesDirs: the output directories are made when they do not
// exist yet.
func TestWriteMakesDirs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out", "api")
	result := &generator.Result{RouterCode: jen.NewFile("api"), SpecCode: jen.NewFile("api"), ComponentsCode: jen.NewFile("api")}
	if err := New(&configurator.Config{Path: dir, ComponentsPath: dir}).Write(result); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "routes_gen.go")); err != nil {
		t.Fatal(err)
	}
}

// TestWriteStopsOnSameNames: names that Go does not compile stop the write,
// and names in two packages, or of a field and a method of two types, pass.
func TestWriteStopsOnSameNames(t *testing.T) {
	tests := []struct {
		name       string
		components func(f *jen.File)
		split      bool
		want       string
	}{
		{
			name: "type and constant",
			components: func(f *jen.File) {
				f.Type().Id("SizeSmall").Struct()
				f.Const().Id("SizeSmall").Op("=").Lit("small")
			},
			want: "the spec gives the Go name SizeSmall to two things",
		},
		{
			name: "field and method",
			components: func(f *jen.File) {
				f.Type().Id("Query").Struct(jen.Id("GetLimit").Int())
				f.Func().Params(jen.Id("q").Op("*").Id("Query")).Id("GetLimit").Params().Int().Block(jen.Return(jen.Lit(0)))
			},
			want: "the spec gives the Go name Query.GetLimit to two things",
		},
		{
			name:       "type in the router package",
			components: func(f *jen.File) { f.Type().Id("Mux").Struct() },
			want:       "the spec gives the Go name Mux to two things",
		},
		{
			name:       "type in another package",
			components: func(f *jen.File) { f.Type().Id("Mux").Struct() },
			split:      true,
		},
		{
			name: "one field name in two types",
			components: func(f *jen.File) {
				f.Type().Id("A").Struct(jen.Id("Limit").Int())
				f.Type().Id("B").Struct(jen.Id("Limit").Int())
				f.Func().Params(jen.Id("a").Id("A")).Id("B").Params().Block()
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			components := dir
			if tt.split {
				components = t.TempDir()
			}

			routes := jen.NewFile("p")
			routes.Type().Id("Mux").Struct()
			code := jen.NewFile("p")
			tt.components(code)
			result := &generator.Result{RouterCode: routes, SpecCode: jen.NewFile("p"), ComponentsCode: code}
			err := New(&configurator.Config{Path: dir, ComponentsPath: components}).Write(result)
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("got %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
}
