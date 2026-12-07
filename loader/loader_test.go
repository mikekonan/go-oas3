package loader

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mikekonan/go-oas3/configurator"
)

// TestCheck: kin-openapi matched keys without case and did not read query.
// A spec that relied on the old reading stops instead of making other code.
// v2/internal/loader tests the same check in more cases.
func TestCheck(t *testing.T) {
	spec := "openapi: 3.0.3\ninfo: {title: t, version: 1.0.0}\n" +
		"paths:\n  /parcels:\n    query:\n      responses: {\"200\": {description: ok}}\n" +
		"components:\n  schemas:\n    Parcel:\n      type: object\n" +
		"      properties:\n        code: {type: string, MaxLength: 3}\n"
	path := filepath.Join(t.TempDir(), "spec.yaml")
	if err := os.WriteFile(path, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := New(&configurator.Config{SwaggerAddr: path}).Load()
	for _, want := range []string{
		"components.schemas.Parcel.properties.code: write maxLength, not MaxLength",
		"paths./parcels: query and additionalOperations are OpenAPI 3.2",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Load() = %v, want %q", err, want)
		}
	}
}
