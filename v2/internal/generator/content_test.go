package generator

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

// TestCompatOctetStreamBytes: with -compat an octet-stream body whose
// schema is an object is []byte, so the reader and the writer of bytes
// compile.
func TestCompatOctetStreamBytes(t *testing.T) {
	spec := `{"openapi": "3.0.0", "info": {"title": "t", "version": "1"},
		"paths": {"/files": {"post": {
			"requestBody": {"content": {"application/octet-stream": {"schema": {"$ref": "#/components/schemas/Stream"}}}},
			"responses": {"200": {"description": "a file", "content": {"application/octet-stream": {"schema": {"$ref": "#/components/schemas/Stream"}}}}}}}},
		"components": {"schemas": {"Stream": {"type": "object"}}}}`
	swagger, err := openapi3.NewLoader().LoadFromData([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}

	cfg := &configurator.Config{Package: "p", ComponentsPackage: "p", Compat: true}
	n := NewNormalizer(false)
	g := New(n, NewType(n, cfg), cfg)
	g.declared = map[string]string{}
	o := g.operations(swagger)[0]
	got := fmt.Sprintf("%#v", jen.Add(g.request(o, g.variants(o)[0])))
	if !strings.Contains(got, "Body []byte") {
		t.Errorf("request: %s", got)
	}

	resp := o.op.Responses.Value("200").Value
	if got := fmt.Sprintf("%#v", g.responseBodyType(o, "200", octetStream, resp)); got != "[]byte" {
		t.Errorf("response: %s", got)
	}
}
