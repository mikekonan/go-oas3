package writer

import (
	"os"
	"path/filepath"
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
