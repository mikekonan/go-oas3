package media

import "testing"

func TestOf(t *testing.T) {
	cases := []struct {
		ct   string
		want Kind
	}{
		{"application/json", JSON},
		{"application/json; charset=utf-8", JSON},
		{"Application/JSON", JSON},
		{"application/problem+json", JSON},
		{"text/json", JSON},
		{"*/*", JSON},
		{"application/*", JSON},
		{"application/xml", XML},
		{"text/xml", XML},
		{"application/atom+xml", XML},
		{"application/x-www-form-urlencoded", Form},
		{"multipart/form-data", Multipart},
		{"text/plain", Text},
		{"text/csv; charset=utf-8", Text},
		{"text/*", Text},
		{"application/octet-stream", Binary},
		{"image/png", Binary},
		{"image/*", Binary},
		{"application/pdf", Binary},
	}
	for _, c := range cases {
		if got := Of(c.ct); got != c.want {
			t.Errorf("Of(%q) = %v, want %v", c.ct, got, c.want)
		}
	}
}
