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

// TestInitialisms: a typed name writes each initialism in upper case, as
// stylecheck wants, -compat keeps the v1 name, and the name an operation
// holds at run time keeps the v1 spelling.
func TestInitialisms(t *testing.T) {
	typed, compat := NewNormalizer(true), NewNormalizer(false)
	for in, want := range map[string]string{
		"shelfIdBookId": "ShelfIDBookID",
		"identity":      "Identity",
		"ids":           "Ids",
		"ip-range":      "IPRange",
		"racksUuid4":    "RacksUUID4",
		"getHttpUrlApi": "GetHTTPURLAPI",
	} {
		if got := typed.normalize(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}

	if got := compat.normalize("shelfIdBookId"); got != "ShelfIdBookID" {
		t.Errorf("compat normalize = %q", got)
	}

	if got := typed.contentType("application/json"); got != "ApplicationJSON" {
		t.Errorf("contentType = %q", got)
	}

	if name, wire := typed.operationName("/items/{itemId}/rev", "get"); name != "GetItemsItemIDRev" || wire != "GetItemsItemIdRev" {
		t.Errorf("operationName = %q, %q", name, wire)
	}
}
