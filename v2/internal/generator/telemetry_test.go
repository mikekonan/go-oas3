package generator

import (
	"testing"

	"github.com/dave/jennifer/jen"
)

// TestKeyName: a key is camelCase, and an initialism at the start is lower
// case as a whole.
func TestKeyName(t *testing.T) {
	for in, want := range map[string]string{"ID": "id", "XRequestID": "xRequestID", "URLPath": "urlPath", "Email": "email", "Member": "member", "A": "a"} {
		if got := keyName(in); got != want {
			t.Errorf("keyName(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDuplicates: two response bodies may use one key, because a response
// has one body; one body, or a body and the request, may not.
func TestDuplicates(t *testing.T) {
	field := func(path string, root string) node {
		n := node{path: path, name: "responseCode", root: root, body: jen.Id(root)}
		n.marks[0].flags = map[string]*flagSpec{"value": {}}

		return n
	}

	request := node{path: "query.responseCode", name: "responseCode", root: "in"}
	request.marks[0].flags = map[string]*flagSpec{"value": {}}
	for _, tt := range []struct {
		name  string
		nodes []node
		errs  int
	}{
		{"two bodies", []node{field("response.body.code", "body A"), field("response.body.code", "body B")}, 0},
		{"one body", []node{field("response.body.code", "body A"), field("response.body.x.code", "body A")}, 1},
		{"body and request", []node{field("response.body.code", "body A"), request}, 1},
	} {
		if errs := (telemetry{nodes: tt.nodes}).duplicates(); len(errs) != tt.errs {
			t.Errorf("%s: %v", tt.name, errs)
		}
	}
}
