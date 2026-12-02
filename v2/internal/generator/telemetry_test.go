package generator

import "testing"

// TestKeyName: a key is camelCase, and an initialism at the start is lower
// case as a whole.
func TestKeyName(t *testing.T) {
	for in, want := range map[string]string{"ID": "id", "XRequestID": "xRequestID", "URLPath": "urlPath", "Email": "email", "Member": "member", "A": "a"} {
		if got := keyName(in); got != want {
			t.Errorf("keyName(%q) = %q, want %q", in, got, want)
		}
	}
}
