package generator

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// flattenAllOf turns each allOf of objects in the bodies and the schemas of
// components into one object with the properties and the required names
// of all parts, so its Go type has them all. A part that only describes is
// left out, and an allOf of one $ref stays: its type is the type of the
// $ref. Any other allOf stops generation. The served spec keeps the allOf,
// see asWritten. Parameters are flattenParamAllOf's.
func (generator *Generator) flattenAllOf(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	seen := map[*openapi3.Schema]bool{}
	var walk func(where string, ref *openapi3.SchemaRef)
	walk = func(where string, ref *openapi3.SchemaRef) {
		if ref == nil || ref.Value == nil || seen[ref.Value] {
			return
		}

		s := ref.Value
		seen[s] = true
		// A component is named by its name, whichever path reached it first.
		if name, ok := strings.CutPrefix(ref.Ref, "#/components/schemas/"); ok {
			where = "schema " + name
		}

		// Parts first: a part may be an allOf itself.
		for i, part := range s.AllOf {
			walk(fmt.Sprintf("%s.allOf[%d]", where, i), part)
		}

		for _, name := range sortedMapKeys(s.Properties) {
			walk(where+".properties."+name, s.Properties[name])
		}

		walk(where+".items", s.Items)
		walk(where+".additionalProperties", s.AdditionalProperties.Schema)
		for i, part := range slices.Concat(s.OneOf, s.AnyOf) {
			walk(fmt.Sprintf("%s.oneOf[%d]", where, i), part)
		}

		if err := generator.flatten(s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}

		if generator.typed() {
			generator.unwrap(s)
		}
	}

	for _, name := range sortedMapKeys(swagger.Components.Schemas) {
		walk("schema "+name, swagger.Components.Schemas[name])
	}

	content := func(where string, c openapi3.Content) {
		for _, ct := range sortedMapKeys(c) {
			if c[ct] == nil {
				continue
			}

			root := generator.rootElement(c[ct].Schema)
			walk(where+" "+ct, c[ct].Schema)
			if root != "" && len(c[ct].Schema.Value.AllOf) == 0 {
				s := c[ct].Schema.Value
				keep(generator, &s.XML)
				x := openapi3.XML{Name: root}
				if s.XML != nil {
					x = *s.XML
					x.Name = root
				}

				s.XML = &x
			}

			if u := generator.unwrapped(c[ct].Schema); u != nil && generator.typed() {
				keep(generator, &c[ct].Schema)
				c[ct].Schema = u
			}
		}
	}

	for _, o := range ops {
		where := o.method + " " + o.path
		if b := o.op.RequestBody; b != nil && b.Value != nil {
			content(where+" request", b.Value.Content)
		}

		if o.op.Responses == nil {
			continue
		}

		for _, status := range sortedMapKeys(o.op.Responses.Map()) {
			if r := o.op.Responses.Value(status); r != nil && r.Value != nil {
				content(where+" response "+status, r.Value.Content)
			}
		}
	}

	return errs
}

// rootElement is the root element of an inline body that merges one $ref
// with more: the element of that $ref, as a body of the $ref alone has,
// not the Go name of the body type. It is "" for a body with its own
// xml.name, with no $ref or two of them, and with -compat, as v1 named the
// root after the body type.
func (generator *Generator) rootElement(ref *openapi3.SchemaRef) string {
	if !generator.typed() || ref == nil || ref.Ref != "" || ref.Value == nil || ref.Value.XML != nil && ref.Value.XML.Name != "" ||
		generator.wrapper(ref.Value) != nil {
		return ""
	}

	var name string
	for _, part := range ref.Value.AllOf {
		switch {
		case part == nil || part.Ref == "":
		case name != "":
			return ""
		case part.Value != nil && part.Value.XML != nil && part.Value.XML.Name != "":
			name = part.Value.XML.Name
		default:
			name = generator.normalizer.extractNameFromRef(part.Ref)
		}
	}

	return name
}

// flatten merges the allOf of s into s, see flattenAllOf.
func (generator *Generator) flatten(s *openapi3.Schema) error {
	if s == nil || len(s.AllOf) == 0 || generator.typee.hasXGoType(s) || generator.wrapper(s) != nil {
		return nil
	}

	if generator.flattening[s] {
		return errors.New("the parts refer to each other")
	}

	if generator.flattening == nil {
		generator.flattening = map[*openapi3.Schema]bool{}
	}

	generator.flattening[s] = true
	defer delete(generator.flattening, s)
	switch {
	case s.Type != nil && !isSchemaType(s.Type, "object"):
		return fmt.Errorf("the schema is a %[1]s: allOf merges objects only; write the rules of a %[1]s in one schema", s.Type.Slice()[0])
	case s.OneOf != nil || s.AnyOf != nil || openMap(s):
		return fmt.Errorf("allOf beside oneOf, anyOf or additionalProperties is not supported")
	}

	properties := openapi3.Schemas{}
	for name, p := range s.Properties {
		properties[name] = p
	}

	required := slices.Clone(s.Required)
	// Each part checks the whole object: the merged object has the most
	// of the least counts and the least of the most, and a part with
	// additionalProperties false allows its own properties only.
	least, most, closed := s.MinProps, s.MaxProps, map[string][]string{}
	if closedMap(s) {
		closed["the schema beside allOf"] = sortedMapKeys(s.Properties)
	}

	for i, part := range s.AllOf {
		if part.Value == nil || part.Ref == "" && describes(part.Value) {
			continue
		}

		o, err := generator.objectPart(part)
		if err != nil {
			return fmt.Errorf("allOf[%d]: %w", i, err)
		}

		least = max(least, o.MinProps)
		if o.MaxProps != nil && (most == nil || *o.MaxProps < *most) {
			most = o.MaxProps
		}

		if closedMap(o) {
			closed[fmt.Sprintf("allOf[%d]", i)] = sortedMapKeys(o.Properties)
		}

		for _, name := range sortedMapKeys(o.Properties) {
			p := o.Properties[name]
			if prev, ok := properties[name]; ok {
				if p, err = generator.bothParts(prev, p); err != nil {
					return fmt.Errorf("allOf[%d]: property %s is in another part too: %w", i, name, err)
				}
			}

			properties[name] = p
		}

		for _, name := range o.Required {
			if !slices.Contains(required, name) {
				required = append(required, name)
			}
		}
	}

	for _, where := range sortedMapKeys(closed) {
		for _, name := range sortedMapKeys(properties) {
			if generator.typed() && !slices.Contains(closed[where], name) {
				return fmt.Errorf("%s has additionalProperties: false, which allows its own properties only, so no object with %s is valid: "+
					"declare %s there too, or drop additionalProperties: false", where, name, name)
			}
		}
	}

	keep(generator, s)
	s.AllOf, s.Properties, s.Required = nil, properties, required
	s.MinProps, s.MaxProps = least, most
	if len(closed) > 0 {
		s.AdditionalProperties = openapi3.AdditionalProperties{Has: new(false)}
	}
	if s.Type == nil {
		s.Type = &openapi3.Types{openapi3.TypeObject}
	}

	return nil
}

// bothParts is the schema of a property that two parts of an allOf
// describe: one of the two when the other only describes or both have the
// same rules, else the allOf of both, flattened as any other: two objects
// give one with the properties of both. The one kept takes the marks of the
// other, see withMarks.
func (generator *Generator) bothParts(a *openapi3.SchemaRef, b *openapi3.SchemaRef) (*openapi3.SchemaRef, error) {
	// Compare and copy flat schemas: a copy of an allOf stays an allOf.
	for _, s := range []*openapi3.Schema{a.Value, b.Value} {
		if err := generator.flatten(s); err != nil {
			return nil, err
		}
	}

	keep, other := a, b
	switch {
	case a.Value == b.Value:
		return a, nil
	case b.Ref == "" && describes(b.Value):
	case a.Ref == "" && describes(a.Value):
		keep, other = b, a
	case sameRules(a.Value, b.Value):
		if a.Ref == "" {
			keep, other = b, a
		}
	default:
		s := &openapi3.Schema{AllOf: openapi3.SchemaRefs{a, b}}
		if err := generator.flatten(s); err != nil {
			return nil, fmt.Errorf("the parts give it other rules: %w", err)
		}

		return &openapi3.SchemaRef{Value: s}, nil
	}

	return withMarks(keep, other.Value), nil
}

// withMarks is ref with the readOnly, the writeOnly, the XML name and the
// extensions of other, so a value that the server sets is not asked of a
// request, a secret stays a secret for the logs, an element keeps its name
// and x-log stays. Those of ref win. A copy has no $ref, so its Go type is
// its own.
func withMarks(ref *openapi3.SchemaRef, other *openapi3.Schema) *openapi3.SchemaRef {
	s := ref.Value
	ext := maps.Clone(other.Extensions)
	if ext == nil {
		ext = map[string]any{}
	}

	maps.Copy(ext, s.Extensions)
	if (s.ReadOnly || !other.ReadOnly) && (s.WriteOnly || !other.WriteOnly) && (s.XML != nil || other.XML == nil) && len(ext) == len(s.Extensions) {
		return ref
	}

	c := *s
	c.ReadOnly, c.WriteOnly, c.Extensions = s.ReadOnly || other.ReadOnly, s.WriteOnly || other.WriteOnly, ext
	if c.XML == nil {
		c.XML = other.XML
	}

	return &openapi3.SchemaRef{Value: &c}
}

// sameRules: a and b differ only in words and in marks that withMarks
// keeps or that the generated code does not read.
func sameRules(a *openapi3.Schema, b *openapi3.Schema) bool {
	ra, rb := rulesOf(a), rulesOf(b)
	for _, c := range []*openapi3.Schema{&ra, &rb} {
		c.ReadOnly, c.WriteOnly, c.Default, c.XML = false, false, nil, nil
	}

	return reflect.DeepEqual(ra, rb)
}

// objectPart is the object that an allOf part stands for: an object in
// place, or a $ref to one, through allOf wrappers of one $ref.
func (generator *Generator) objectPart(part *openapi3.SchemaRef) (*openapi3.Schema, error) {
	s := part.Value
	for range 16 {
		ref := generator.wrapper(s)
		if ref == nil {
			break
		}

		s = ref.Value
	}

	// A part that the walk has not reached yet, or is still in, is
	// flattened here, so the order of the schemas does not matter.
	if err := generator.flatten(s); err != nil {
		return nil, err
	}

	switch {
	case generator.typee.hasXGoType(s):
		return nil, fmt.Errorf("a part with x-go-type cannot be merged into an object")
	case s.Type != nil && !isSchemaType(s.Type, "object"):
		return nil, fmt.Errorf("a part is a %[1]s: allOf merges objects only; write the rules of a %[1]s in one schema", s.Type.Slice()[0])
	case s.OneOf != nil || s.AnyOf != nil || openMap(s) || len(s.Enum) > 0 || s.Items != nil || s.Not != nil:
		return nil, fmt.Errorf("a part is not a plain object: allOf is supported for objects with properties only")
	case len(s.AllOf) > 0:
		return nil, fmt.Errorf("the parts refer to each other")
	}

	return s, nil
}

// refOnly is the one $ref of an allOf whose other parts only describe, as
// in an allOf that puts a description beside a $ref, or nil. The schema
// itself may have rules too, see wrapper.
func refOnly(s *openapi3.Schema) *openapi3.SchemaRef {
	if len(s.Properties) > 0 {
		return nil
	}

	var ref *openapi3.SchemaRef
	for _, part := range s.AllOf {
		switch {
		case part.Value == nil:
		case part.Ref != "" && ref == nil:
			ref = part
		case part.Ref != "" || !describes(part.Value):
			return nil
		}
	}

	return ref
}

// wrapper is refOnly. Without -compat a rule beside the allOf, such as a
// maxLength or a required name, makes it an allOf of the $ref and that
// rule, so flatten merges it or stops; v1 lost the rule. A type that
// agrees with the $ref and the x-go extensions are not rules here, see
// view.
func (generator *Generator) wrapper(s *openapi3.Schema) *openapi3.SchemaRef {
	ref := refOnly(s)
	if ref == nil || !generator.typed() {
		return ref
	}

	own := *s
	own.AllOf, own.Extensions = nil, nil
	if t := ref.Value.Type; t == nil || own.Type != nil && slices.Equal(own.Type.Slice(), t.Slice()) {
		own.Type = nil
	}

	if !describes(&own) {
		return nil
	}

	return ref
}

// view is s as the generated code reads it. The Go type of an allOf of
// one $ref and words is the type of the $ref, so its rules are the rules
// of the $ref. Its marks are of all: nullable, readOnly and writeOnly of
// any, and the xml and the extensions, such as x-log, of the outer first.
func view(s *openapi3.Schema) *openapi3.Schema {
	var marks []*openapi3.Schema
	for range 16 {
		ref := refOnly(s)
		if ref == nil {
			break
		}

		marks = append(marks, s)
		for _, part := range s.AllOf {
			if part.Ref == "" && part.Value != nil {
				marks = append(marks, part.Value)
			}
		}

		s = ref.Value
	}

	if len(marks) == 0 {
		return s
	}

	c := *s
	var x *openapi3.XML
	if s.XML != nil {
		x = new(*s.XML)
	}

	c.Extensions = maps.Clone(s.Extensions)
	// The outer marks last, so they win.
	for _, m := range slices.Backward(marks) {
		c.Nullable, c.ReadOnly, c.WriteOnly = c.Nullable || m.Nullable, c.ReadOnly || m.ReadOnly, c.WriteOnly || m.WriteOnly
		if len(m.Extensions) > 0 && c.Extensions == nil {
			c.Extensions = map[string]any{}
		}

		maps.Copy(c.Extensions, m.Extensions)

		if m.XML != nil {
			if x == nil {
				x = &openapi3.XML{}
			}

			x.Name, x.Namespace, x.Prefix = cmp.Or(m.XML.Name, x.Name), cmp.Or(m.XML.Namespace, x.Namespace), cmp.Or(m.XML.Prefix, x.Prefix)
			x.Attribute, x.Wrapped = x.Attribute || m.XML.Attribute, x.Wrapped || m.XML.Wrapped
		}
	}

	c.XML = x

	return &c
}

// unwrap puts the view of each property, items and map value of s that is
// an allOf of one $ref and words in its place, so the rules of the $ref
// apply to it. The $ref stays, so the Go type stays. An object checks
// itself, see componentFromSchema, so only the other values change.
func (generator *Generator) unwrap(s *openapi3.Schema) {
	props, cloned := s.Properties, false
	for name, p := range props {
		u := generator.unwrapped(p)
		if u == nil {
			continue
		}

		// A new map: the old one is the spec as written.
		if !cloned {
			keep(generator, &s.Properties)
			s.Properties, cloned = maps.Clone(props), true
		}

		s.Properties[name] = u
	}

	for _, p := range []**openapi3.SchemaRef{&s.Items, &s.AdditionalProperties.Schema} {
		if u := generator.unwrapped(*p); u != nil {
			keep(generator, p)
			*p = u
		}
	}
}

// unwrapped is ref with its view, or nil when ref is not an allOf of one
// $ref and words, or the $ref is an object or not a schema of components.
func (generator *Generator) unwrapped(ref *openapi3.SchemaRef) *openapi3.SchemaRef {
	if ref == nil || ref.Value == nil || generator.typee.hasXGoType(ref.Value) {
		return nil
	}

	inner := generator.wrapper(ref.Value)
	if inner == nil {
		return nil
	}

	v := view(ref.Value)
	name, ok := strings.CutPrefix(cmp.Or(ref.Ref, inner.Ref), "#/components/schemas/")
	if !ok || strings.Contains(name, "/") || v.Type == nil || isSchemaType(v.Type, "object") {
		return nil
	}

	u := *ref
	u.Ref, u.Value = cmp.Or(ref.Ref, inner.Ref), v

	return &u
}

// describes: s has no type and no rule, only words, or marks that the
// generated code does not read inside an allOf: nullable, readOnly,
// writeOnly, default and xml.
func describes(s *openapi3.Schema) bool {
	c := rulesOf(s)
	c.Nullable, c.ReadOnly, c.WriteOnly, c.Default, c.XML = false, false, false, nil, nil

	return reflect.ValueOf(c).IsZero()
}

// rulesOf is s without its words: what the generated code reads. Of the
// extensions it reads the x-go ones only.
func rulesOf(s *openapi3.Schema) openapi3.Schema {
	c := *s
	c.Origin, c.Title, c.Description, c.Example, c.ExternalDocs, c.Deprecated = nil, "", "", nil, nil, false
	c.Extensions = nil
	for k, v := range s.Extensions {
		if strings.HasPrefix(k, "x-go-") {
			if c.Extensions == nil {
				c.Extensions = map[string]any{}
			}

			c.Extensions[k] = v
		}
	}

	return c
}

// keep records *p as the spec wrote it, for asWritten.
func keep[T any](generator *Generator, p *T) {
	v := *p
	generator.written = append(generator.written, func() { *p, v = v, *p })
}

// asWritten puts what Check changed back as the spec wrote it, for the
// served spec, and returns the func that changes it again.
func (generator *Generator) asWritten() func() {
	for _, swap := range slices.Backward(generator.written) {
		swap()
	}

	return func() {
		for _, swap := range generator.written {
			swap()
		}
	}
}
