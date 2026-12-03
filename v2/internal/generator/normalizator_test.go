package generator

import "testing"

// TestTitle: title breaks words where strings.Title did.
func TestTitle(t *testing.T) {
	for in, want := range map[string]string{
		"application/json": "Application/Json",
		"x-request-id":     "X-Request-Id",
		"snake_case word":  "Snake_case Word",
		"2xx ok":           "2xx Ok",
		"élan vital":       "Élan Vital",
	} {
		if got := title(in); got != want {
			t.Errorf("title(%q) = %q, want %q", in, got, want)
		}
	}
}
