package generator

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

// TestFlattenAllOf: the parts of an allOf merge into one object whatever
// the order of the schemas, a property in two parts keeps the rules and
// the marks of both, and parts that cannot merge stop generation.
func TestFlattenAllOf(t *testing.T) {
	cases := []struct {
		name    string
		schemas string
		err     string
		check   func(s openapi3.Schemas) bool
	}{{
		// Shelf.top extends Box while the walk is still in Box.
		name: "part not walked yet",
		schemas: `
Base: {properties: {id: {type: string}}}
Box: {allOf: [{$ref: '#/components/schemas/Base'}, {properties: {shelf: {$ref: '#/components/schemas/Shelf'}}}]}
Shelf: {properties: {top: {allOf: [{$ref: '#/components/schemas/Box'}, {properties: {label: {type: string}}}]}}}`,
		check: func(s openapi3.Schemas) bool {
			top := s["Shelf"].Value.Properties["top"].Value
			return top.AllOf == nil && top.Properties["id"] != nil && top.Properties["label"] != nil
		},
	}, {
		// A tree: a property refers back to the allOf, which is no cycle.
		name: "recursive property",
		schemas: `
Base: {properties: {id: {type: string}}}
Node: {allOf: [{$ref: '#/components/schemas/Base'}, {properties: {kids: {type: array, items: {$ref: '#/components/schemas/Node'}}}}]}`,
		check: func(s openapi3.Schemas) bool {
			node := s["Node"].Value
			return node.AllOf == nil && node.Properties["id"] != nil && node.Properties["kids"].Value.Items.Value == node
		},
	}, {
		name: "cycle",
		schemas: `
A: {allOf: [{$ref: '#/components/schemas/B'}, {properties: {a: {type: string}}}]}
B: {allOf: [{$ref: '#/components/schemas/A'}, {properties: {b: {type: string}}}]}`,
		err: "the parts refer to each other",
	}, {
		name: "same rules",
		schemas: `
Box: {allOf: [{properties: {at: {type: string, format: date-time}}}, {properties: {at: {type: string, format: date-time, readOnly: true}}}]}`,
		check: func(s openapi3.Schemas) bool {
			return s["Box"].Value.Properties["at"].Value.Format == "date-time"
		},
	}, {
		name: "writeOnly kept",
		schemas: `
Login: {properties: {password: {type: string}}}
Box: {allOf: [{$ref: '#/components/schemas/Login'}, {properties: {password: {writeOnly: true, description: a secret}}}]}`,
		check: func(s openapi3.Schemas) bool {
			box := s["Box"].Value.Properties["password"].Value
			login := s["Login"].Value.Properties["password"].Value
			return box.WriteOnly && isSchemaType(box.Type, "string") && !login.WriteOnly
		},
	}, {
		name: "objects merge",
		schemas: `
Box: {allOf: [{properties: {size: {properties: {w: {type: integer}}}}}, {properties: {size: {required: [h], properties: {h: {type: integer}}}}}]}`,
		check: func(s openapi3.Schemas) bool {
			size := s["Box"].Value.Properties["size"].Value
			return size.Properties["w"] != nil && size.Properties["h"] != nil && slices.Equal(size.Required, []string{"h"})
		},
	}, {
		name: "other rules",
		schemas: `
Box: {allOf: [{properties: {id: {type: string}}}, {properties: {id: {type: integer}}}]}`,
		err: "property id is in another part too",
	}}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := "openapi: 3.0.0\ninfo: {title: t, version: '1'}\npaths: {}\ncomponents:\n  schemas:" +
				strings.ReplaceAll(c.schemas, "\n", "\n    ")
			swagger, err := openapi3.NewLoader().LoadFromData([]byte(spec))
			if err != nil {
				t.Fatal(err)
			}

			cfg := &configurator.Config{Package: "p", ComponentsPackage: "p"}
			n := NewNormalizer(false)
			err = errors.Join(New(n, NewType(n, cfg), cfg).flattenAllOf(swagger, nil)...)
			switch {
			case c.err == "" && err != nil:
				t.Fatal(err)
			case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
				t.Fatalf("got %v, want %q", err, c.err)
			case c.check != nil && !c.check(swagger.Components.Schemas):
				t.Error("the merged schema is wrong")
			}
		})
	}
}
