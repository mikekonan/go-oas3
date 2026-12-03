package params

import (
	"encoding/json"
	"testing"
)

// TestDecodeTrims: a type with no required property still trims.
func TestDecodeTrims(t *testing.T) {
	var n Note
	if err := json.Unmarshal([]byte(`{"text":"  a b  "}`), &n); err != nil || n.Text != "a b" {
		t.Errorf("got %q, %v", n.Text, err)
	}
}
