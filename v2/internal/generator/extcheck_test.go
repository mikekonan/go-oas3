package generator

import (
	"encoding/json"
	"testing"
)

// TestExtValue: the extensions that put Go names into the generated code
// take names, not code.
func TestExtValue(t *testing.T) {
	cases := []struct {
		key string
		v   any
		ok  bool
	}{
		{goType, "int64", true},
		{goType, "[]byte", true},
		{goType, "map[string]any", true},
		{goType, "*[4]int", true},
		{goType, "interface{}", true},
		{goType, "example.com/codes.Code", true},
		{goType, "github.com/google/uuid.UUID", true},
		{goType, "int }\nfunc init() { println(1) }\ntype Z struct { Y int", false},
		{goType, "func()", false},
		{goType, "struct{}", false},
		{goType, "chan int", false},
		{goType, "[n]int", false},
		{goType, "a b.Code", false},
		{goType, "example.com/codes.Code()", false},
		{goType, 5, false},
		{goType, json.RawMessage(`"int"`), true},
		{goTypeStringParse, "example.com/codes.Parse", true},
		{goTypeStringParse, "parseCode", true},
		{goTypeStringParse, "a b.Parse", false},
		{goTypeStringParse, "x.Parse(); os.Exit", false},
		{goRegex, `^\d+$`, true},
		{goRegex, true, false},
		{goPointer, true, true},
		{goPointer, "yes", false},
		{goSkipValidation, json.RawMessage(`false`), true},
		{goSkipValidation, json.RawMessage(`"false"`), false},
		{goMapType, "map[string]string", false},
		{"x-other", "anything", true},
	}
	for _, c := range cases {
		if err := extValue(c.key, c.v); (err == nil) != c.ok {
			t.Errorf("%s %#v: got %v, want ok %v", c.key, c.v, err, c.ok)
		}
	}
}

// TestOwnType: the generated Validate lists the x-go-type values whose type
// can have a Validate method, and skips the predeclared ones.
func TestOwnType(t *testing.T) {
	cases := map[string]bool{
		"bool":                   false,
		"[]byte":                 false,
		"map[string]any":         false,
		"interface{}":            false,
		"Isbn":                   true,
		"*Isbn":                  true,
		"[]Isbn":                 true,
		"map[string]Isbn":        true,
		"example.com/codes.Code": true,
	}
	for name, want := range cases {
		if got := ownType(name); got != want {
			t.Errorf("ownType(%q) = %v, want %v", name, got, want)
		}
	}
}
