package generator

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/types"
	"maps"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
)

// nestedType is an object written in place inside another schema, or an
// enum of list items or map values. It gets a type of its own, as a schema
// of components does.
type nestedType struct {
	name  string
	ref   *openapi3.SchemaRef
	where string
}

// openMap: the object is a Go map, as additionalProperties asks.
func openMap(s *openapi3.Schema) bool {
	return s.AdditionalProperties.Schema != nil || (s.AdditionalProperties.Has != nil && *s.AdditionalProperties.Has)
}

// anyObject: s is an object without properties, which takes any keys, or
// none with additionalProperties false. Without -compat its Go type is a
// map, so a string or a list does not pass for it; v1 made it an
// interface{}, which took any JSON value.
func (typ *Type) anyObject(s *openapi3.Schema) bool {
	return !typ.config.Compat && isSchemaType(s.Type, "object") && len(s.Properties) == 0 && !openMap(s) &&
		len(s.AllOf) == 0 && s.OneOf == nil && s.AnyOf == nil && s.Not == nil && len(s.Enum) == 0 && !typ.hasXGoType(s)
}

// closedMap: s allows no property but its own, as additionalProperties
// false says.
func closedMap(s *openapi3.Schema) bool {
	return s.AdditionalProperties.Has != nil && !*s.AdditionalProperties.Has
}

// inlineObject: s is an object with properties that has no Go type of its
// own: it is not under components, and no extension names a type for it.
// Without -compat one with additionalProperties too is a struct, as it is
// under components; v1 made it a map, which lost the properties.
func (typ *Type) inlineObject(s *openapi3.Schema) bool {
	return s != nil && len(s.Properties) > 0 && s.AnyOf == nil && s.OneOf == nil && len(s.AllOf) == 0 &&
		len(s.Enum) == 0 && !typ.hasXGoType(s) && (!openMap(s) || !typ.config.Compat) && isSchemaType(s.Type, "object")
}

// nestTypes names the objects written in place: the parent type and the
// property, then Item for a list item and Value for a map value, such as
// ParcelSize or ParcelSizesItem. The parents are the types components()
// makes: the schemas of components and the bodies written in place. An
// enum of list items or map values is named the same way; so are the enum
// of the items of a list parameter and the enum of a response header.
// A name that another type has already stops generation.
func (generator *Generator) nestTypes(swagger *openapi3.T) []error {
	typ, n := generator.typee, generator.normalizer
	typ.nested = map[*openapi3.Schema]string{}
	generator.nestedTypes = nil

	var errs []error
	owners := map[string]string{}
	for name := range swagger.Components.Schemas {
		owners[n.normalize(name)] = "schema " + name
	}

	var walk func(name string, s *openapi3.Schema, where string)
	// enum: an enum here has no other name. The enum of a property or a
	// parameter has the name that enums() gives it.
	nest := func(name string, ref *openapi3.SchemaRef, where string, enum bool) {
		// A $ref has its type under its own name.
		if ref == nil || ref.Ref != "" || ref.Value == nil {
			return
		}

		name = n.normalize(name)
		if typ.inlineObject(ref.Value) || enum && len(ref.Value.Enum) > 0 && !typ.hasXGoType(ref.Value) {
			if _, ok := typ.nested[ref.Value]; ok {
				return
			}

			if prev, ok := owners[name]; ok {
				errs = append(errs, fmt.Errorf("generated name %s is used by both %s and %s", name, prev, where))

				return
			}

			owners[name] = where
			typ.nested[ref.Value] = name
			generator.nestedTypes = append(generator.nestedTypes, nestedType{name: name, ref: ref})
		}

		walk(name, ref.Value, where)
	}

	walk = func(name string, s *openapi3.Schema, where string) {
		for _, p := range sortedMapKeys(s.Properties) {
			nest(name+title(n.normalize(p)), s.Properties[p], where+".properties."+p, false)
		}

		nest(name+"Item", s.Items, where+".items", true)
		nest(name+"Value", s.AdditionalProperties.Schema, where+".additionalProperties", true)
	}

	root := func(name string, ref *openapi3.SchemaRef, where string) {
		if ref != nil && ref.Ref == "" && ref.Value != nil {
			owners[n.normalize(name)] = where
			walk(n.normalize(name), ref.Value, where)
		}
	}

	for _, name := range sortedMapKeys(swagger.Components.Schemas) {
		root(name, swagger.Components.Schemas[name], "components.schemas."+name)
	}

	for _, b := range generator.inlineBodies(swagger) {
		root(b.name, b.ref, b.where)
	}

	// The enum of the items of a list parameter, <Op><In><Param>Item, and
	// the enum of a response header, <Op><Status>Headers<Header>.
	for _, pathEntry := range sortedMapEntries(swagger.Paths.Map()) {
		for _, opEntry := range sortedMapEntries(pathEntry.Value.Operations()) {
			opName := n.normalizeOperationName(pathEntry.Key, opEntry.Key)
			where := opEntry.Key + " " + pathEntry.Key
			for _, p := range opEntry.Value.Parameters {
				if p.Value != nil && p.Value.Schema != nil && p.Value.Schema.Ref == "" && p.Value.Schema.Value != nil {
					name := opName + title(p.Value.In) + n.normalize(p.Value.Name) + "Item"
					nest(name, p.Value.Schema.Value.Items, where+" parameter "+p.Value.Name+".items", true)
				}
			}

			if opEntry.Value.Responses == nil {
				continue
			}

			for _, status := range sortedMapKeys(opEntry.Value.Responses.Map()) {
				resp := opEntry.Value.Responses.Value(status)
				if resp == nil || resp.Value == nil {
					continue
				}

				statusName := status
				if status == "default" {
					statusName = "Default"
				}

				for _, h := range sortedMapKeys(resp.Value.Headers) {
					if ref := resp.Value.Headers[h]; ref != nil && ref.Value != nil {
						name := opName + statusName + "Headers" + n.normalize(h)
						nest(name, ref.Value.Schema, where+" response "+status+" header "+h, true)
					}
				}
			}
		}
	}

	return errs
}

// breakLoops makes a pointer of the property that closes a loop of
// structs held by value, such as Node.parent of a Node, so the Go type is
// finite. A list, a map and a pointer break a loop already. Of each loop
// the property met last, in name order, becomes the pointer.
func (generator *Generator) breakLoops(swagger *openapi3.T) {
	const (
		open = iota + 1
		done
	)

	state := map[*openapi3.Schema]int{}
	var visit func(s *openapi3.Schema)
	visit = func(s *openapi3.Schema) {
		state[s] = open
		props, cloned := s.Properties, false
		for _, name := range sortedMapKeys(props) {
			switch t := generator.held(props[name]); {
			case t == nil || state[t] == done:
			case state[t] == open:
				// A new map: the old one is the spec as written.
				if !cloned {
					keep(generator, &s.Properties)
					s.Properties, cloned = maps.Clone(props), true
				}

				s.Properties[name] = generator.pointer(props[name])
			default:
				visit(t)
			}
		}

		state[s] = done
	}

	for _, name := range sortedMapKeys(swagger.Components.Schemas) {
		if ref := swagger.Components.Schemas[name]; ref != nil && ref.Value != nil && state[ref.Value] == 0 {
			visit(ref.Value)
		}
	}
}

// held is the struct that a field of the schema holds by value, or nil: a
// pointer, a list, a map, an interface and a type of the service hold none.
// An allOf of one $ref and words holds what the $ref holds.
func (generator *Generator) held(ref *openapi3.SchemaRef) *openapi3.Schema {
	typ := generator.typee
	for range 16 {
		if ref == nil || ref.Value == nil {
			return nil
		}

		s := ref.Value
		switch {
		case typ.getXGoPointer(s), typ.hasXGoType(s), s.AnyOf != nil, s.OneOf != nil:
			return nil
		case len(s.Properties) > 0 && (ref.Ref != "" || typ.nested[s] != ""):
			return s
		}

		ref = refOnly(s)
	}

	return nil
}

// pointer is ref with x-go-pointer: a $ref goes into an allOf of its own,
// as a spec writes it, so the other uses of the schema keep their type.
func (generator *Generator) pointer(ref *openapi3.SchemaRef) *openapi3.SchemaRef {
	if ref.Ref != "" {
		return &openapi3.SchemaRef{Value: &openapi3.Schema{AllOf: openapi3.SchemaRefs{ref}, Extensions: map[string]any{goPointer: true}}}
	}

	keep(generator, &ref.Value.Extensions)
	ref.Value.Extensions = maps.Clone(ref.Value.Extensions)
	if ref.Value.Extensions == nil {
		ref.Value.Extensions = map[string]any{}
	}

	ref.Value.Extensions[goPointer] = true

	return ref
}

// inlineBodies are the request and response bodies written in place, under
// the type names that components() gives them.
func (generator *Generator) inlineBodies(swagger *openapi3.T) []nestedType {
	var out []nestedType
	n := generator.normalizer
	for _, pathEntry := range sortedMapEntries(swagger.Paths.Map()) {
		for _, opEntry := range sortedMapEntries(pathEntry.Value.Operations()) {
			op := opEntry.Value
			opName := n.normalizeOperationName(pathEntry.Key, opEntry.Key)
			where := opEntry.Key + " " + pathEntry.Key
			if op.RequestBody != nil && op.RequestBody.Value != nil {
				content := op.RequestBody.Value.Content
				for _, ct := range sortedMapKeys(content) {
					name := opName + "RequestBody"
					if len(content) > 1 {
						name = opName + n.contentType(ct+"RequestBody")
					}

					out = append(out, nestedType{name: name, ref: content[ct].Schema, where: where + " request " + ct})
				}
			}

			if op.Responses == nil {
				continue
			}

			for _, status := range sortedMapKeys(op.Responses.Map()) {
				resp := op.Responses.Value(status)
				if resp == nil || resp.Value == nil {
					continue
				}

				for _, ct := range sortedMapKeys(resp.Value.Content) {
					name := generator.inlineResponseBodyTypeName(opName, status, ct)
					out = append(out, nestedType{name: name, ref: resp.Value.Content[ct].Schema, where: where + " response " + status + " " + ct})
				}
			}
		}
	}

	return out
}

// ownType: the x-go-type names a type that can have a Validate method, not
// only predeclared ones such as []byte or map[string]any.
func ownType(name string) bool {
	if strings.Contains(name, ".") {
		return true
	}

	expr, err := parser.ParseExpr(name)
	if err != nil {
		return false
	}

	own := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && types.Universe.Lookup(id.Name) == nil {
			own = true
		}

		return !own
	})

	return own
}

// structWalk is what ozzo needs to reach the generated structs, and the
// types that x-go-type names, in a value of the schema; holds is false when
// the value has none. ozzo calls the Validate of such a value, and of the
// items of a list or a map of them, on its own; a list of lists needs Each
// for each level down. direct: the value is one of them. A type of the
// service without a Validate method passes.
func (generator *Generator) structWalk(ref *openapi3.SchemaRef, depth int) (rules []jen.Code, holds bool, direct bool) {
	if ref == nil || ref.Value == nil || depth > 16 {
		return nil, false, false
	}

	s, typ := ref.Value, generator.typee
	var elem *openapi3.SchemaRef
	switch {
	case typ.hasXGoType(s) && !openMap(s):
		return nil, ownType(parseExtensionString(s.Extensions[goType])), true
	case s.AnyOf != nil, s.OneOf != nil, len(s.Enum) > 0:
		// An interface or an enum: nothing to walk.
		return nil, false, false
	case typ.nested[s] != "":
		return nil, true, true
	case len(s.AllOf) > 0:
		for _, part := range s.AllOf {
			if part.Ref != "" {
				return generator.structWalk(part, depth+1)
			}
		}

		return nil, false, false
	case ref.Ref != "" && len(s.Properties) > 0:
		return nil, true, true
	case openMap(s):
		elem = s.AdditionalProperties.Schema
	case isSchemaType(s.Type, "array"):
		elem = s.Items
	default:
		return nil, false, false
	}

	inner, holds, direct := generator.structWalk(elem, depth+1)
	switch {
	case !holds:
		return nil, false, false
	case direct:
		return nil, true, false
	default:
		return []jen.Code{jen.Qual(ozzoPkg, "Each").Call(inner...)}, true, false
	}
}
