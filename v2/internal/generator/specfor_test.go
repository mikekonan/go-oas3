package generator

import (
	"encoding/json"
	"testing"
)

// TestPruneRootSecurity: a scheme that only the root security names stays
// in the served spec.
func TestPruneRootSecurity(t *testing.T) {
	var doc map[string]any
	spec := `{"security":[{"Token":[]}],"paths":{},"components":{"securitySchemes":{"Token":{"type":"apiKey"},"Unused":{"type":"apiKey"}}}}`
	if err := json.Unmarshal([]byte(spec), &doc); err != nil {
		t.Fatal(err)
	}

	prune(doc)
	got, _ := json.Marshal(doc["components"])
	if want := `{"securitySchemes":{"Token":{"type":"apiKey"}}}`; string(got) != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
