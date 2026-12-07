package ext_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mikekonan/go-oas3/v2/internal/ext"
)

func TestStrip(t *testing.T) {
	doc := `{
		"x-top": 1,
		"paths": {"/a": {"get": {
			"x-op": 1,
			"security": [{"x-key": []}],
			"responses": {"200": {"x-r": 1, "headers": {"x-id": {"x-h": 1}}}}
		}}},
		"components": {
			"x-c": 1,
			"schemas": {"x-name": {
				"x-s": 1,
				"example": {"x-data": 1},
				"properties": {"x-field": {"x-f": 1, "default": {"x-data": 2}}}
			}}
		}
	}`
	want := `{"components":{"schemas":{"x-name":{"example":{"x-data":1},` +
		`"properties":{"x-field":{"default":{"x-data":2}}}}}},` +
		`"paths":{"/a":{"get":{"responses":{"200":{"headers":{"x-id":{}}}},"security":[{"x-key":[]}]}}}}`

	var v any
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}

	ext.Strip(v, func(key string) bool { return strings.HasPrefix(key, "x-") })
	got, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
