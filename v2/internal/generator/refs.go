package generator

import (
	"fmt"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// foreignRefs points each $ref into another document at the component of
// the spec that it means. The Go type of a $ref is named by its last
// segment, so a $ref such as shared.yaml#/types/time, or #/types/time
// written inside shared.yaml, had the type of the component Time, while
// its rules came from its own schema: a time.Time was checked as a string.
// A $ref to a schema that has a component under another name had a type
// that did not exist.
//
// Without -compat such a $ref takes the component that holds the same
// schema or is a $ref to the same place, or else the component of the
// same name and type, with the Go type and the rules of that component:
// the spec decides the Go type of a shared type. A $ref with neither stops
// generation, as its type would not exist. A $ref whose schema names its
// Go type in x-go-type keeps it. A component that is itself such a $ref is
// declared from its schema. The served spec keeps the $refs as they were
// written.
//
// A $ref that starts with #/components/schemas/ is read as one of the
// spec, wherever it is written; a shared document with components of its
// own is not told apart.
func (generator *Generator) foreignRefs(swagger *openapi3.T, ops []operation) []error {
	const prefix = "#/components/schemas/"
	n, comps := generator.normalizer, swagger.Components.Schemas
	own := map[*openapi3.SchemaRef]bool{}
	byValue := map[*openapi3.Schema]string{}
	byPath := map[string]string{}
	byName := map[string]string{}
	for _, name := range sortedMapKeys(comps) {
		c := comps[name]
		if c == nil || c.Value == nil {
			continue
		}

		own[c] = true
		byName[n.normalize(name)] = name
		if _, ok := byValue[c.Value]; !ok {
			byValue[c.Value] = name
		}

		if _, ok := byPath[refPath(c)]; !ok && c.Ref != "" {
			byPath[refPath(c)] = name
		}
	}

	var errs []error
	for _, v := range eachSchema(swagger, ops) {
		ref := v.ref
		if ref.Ref == "" || ref.Value == nil || strings.HasPrefix(ref.Ref, prefix) {
			continue
		}

		if own[ref] {
			keep(generator, ref)
			ref.Ref = ""

			continue
		}

		if generator.typee.hasXGoType(ref.Value) {
			continue
		}

		name, ok := byValue[ref.Value]
		if !ok {
			name, ok = byPath[refPath(ref)]
		}

		if !ok {
			name, ok = byName[n.extractNameFromRef(ref.Ref)]
			if !ok {
				errs = append(errs, fmt.Errorf("%s: $ref %s has no component in the spec, so its Go type would not exist: "+
					"add a component %s for it, or give its schema x-go-type", v.where, ref.Ref, n.extractNameFromRef(ref.Ref)))

				continue
			}

			if a, b := ref.Value.Type, comps[name].Value.Type; a != nil && b != nil && !slices.Equal(*a, *b) {
				errs = append(errs, fmt.Errorf("%s: $ref %s would take the component %s by its name, but the types differ: %v and %v; "+
					"refer to a component of its type, or give its schema x-go-type", v.where, ref.Ref, name, *a, *b))

				continue
			}
		}

		keep(generator, ref)
		ref.Ref, ref.Value = prefix+name, comps[name].Value
	}

	return errs
}

// refPath is the place a $ref points at, the same wherever it is written.
func refPath(ref *openapi3.SchemaRef) string {
	if u := ref.RefPath(); u != nil {
		return u.String()
	}

	return ""
}
