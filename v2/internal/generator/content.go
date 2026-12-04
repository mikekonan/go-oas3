package generator

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/media"
)

// bodyKind is how the generated code reads and writes a body of content
// type ct: by the kind of the type. XML or a range such as */* with a
// string schema goes as it is. -compat keeps v1: XML and octet-stream by
// their exact names, JSON for the rest.
func (generator *Generator) bodyKind(ct string, schema *openapi3.SchemaRef) media.Kind {
	if !generator.typed() {
		switch ct {
		case "application/xml":
			return media.XML
		case octetStream:
			return media.Binary
		default:
			return media.JSON
		}
	}

	kind := media.Of(ct)
	if (kind == media.XML || kind == media.JSON && media.Wildcard(ct)) && schema != nil && schema.Value != nil && isSchemaType(schema.Value.Type, "string") {
		return media.Binary
	}

	return kind
}

// asIs: the body goes out and comes in as it is, bytes or a string.
func (generator *Generator) asIs(ct string, schema *openapi3.SchemaRef) bool {
	kind := generator.bodyKind(ct, schema)

	return kind == media.Binary || kind == media.Text
}

// contentRules gives a content without a schema the schema of its kind: a
// string for text and XML, bytes for other types, any value for JSON. It
// stops what the generated code cannot read or write: form and multipart
// bodies, and a text or binary body whose schema is not a string. -compat
// reads them as v1 did, as JSON.
func (generator *Generator) contentRules(ops []operation) []error {
	var errs []error
	check := func(where string, content openapi3.Content) {
		for _, ct := range sortedMapKeys(content) {
			mt := content[ct]
			if mt == nil {
				continue
			}

			kind := media.Of(ct)
			if mt.Schema == nil {
				mt.Schema = defaultSchema(kind)
			}

			if !generator.typed() {
				continue
			}

			s := mt.Schema.Value
			switch {
			case kind == media.Form || kind == media.Multipart:
				errs = append(errs, fmt.Errorf("%s %s: form and multipart bodies are not supported; -compat reads them as v1 did, as JSON", where, ct))
			case (kind == media.Text || kind == media.Binary) && s != nil && !isSchemaType(s.Type, "string") && !generator.typee.hasXGoType(s):
				errs = append(errs, fmt.Errorf("%s %s: a text or binary body is written as it is, so its schema must be a string", where, ct))
			}
		}
	}

	for _, o := range ops {
		where := o.method + " " + o.path
		if b := o.op.RequestBody; b != nil && b.Value != nil {
			check(where+" request", b.Value.Content)
		}

		if o.op.Responses == nil {
			continue
		}

		for _, status := range sortedMapKeys(o.op.Responses.Map()) {
			if r := o.op.Responses.Value(status); r != nil && r.Value != nil {
				check(where+" response "+status, r.Value.Content)
			}
		}
	}

	return errs
}

func defaultSchema(kind media.Kind) *openapi3.SchemaRef {
	switch kind {
	case media.Text, media.XML:
		return openapi3.NewStringSchema().NewRef()
	case media.Binary:
		return openapi3.NewStringSchema().WithFormat("binary").NewRef()
	default:
		return openapi3.NewSchema().NewRef()
	}
}

// xmlRules: encoding/xml writes a body by the tags of its type and reads it
// back the same way, so an XML body is a string, which goes as it is, or an
// object of the shapes it can read back: objects, simple values, and lists
// of them. A map, a free value, a list of lists, oneOf or anyOf would be
// lost or written so that nothing can read it, and stop generation. A type
// that x-go-type names is the service's own. When there is an XML object,
// the structs get xml tags.
func (generator *Generator) xmlRules(ops []operation) []error {
	if !generator.typed() {
		return nil
	}

	var errs []error
	// Requests go first, so a schema of both is seen as one of a request.
	seen, request := map[*openapi3.Schema]bool{}, true
	var walk func(where string, ref *openapi3.SchemaRef)
	walk = func(where string, ref *openapi3.SchemaRef) {
		s := ref.Value
		if s == nil || seen[s] || generator.typee.hasXGoType(s) {
			return
		}

		seen[s] = true
		if err := xmlShape(view(s)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
			return
		}

		if request && (closedMap(s) || s.MinProps > 0 || s.MaxProps != nil) {
			errs = append(errs, fmt.Errorf("%s: additionalProperties, minProperties and maxProperties are checked in JSON only: "+
				"encoding/xml drops the elements that the type does not have, so drop the keywords or take JSON", where))
		}

		for _, name := range sortedMapKeys(s.Properties) {
			p := s.Properties[name]
			if tag := xmlTag(p.Value, name); !validXMLTag(tag) {
				errs = append(errs, fmt.Errorf("%s.properties.%s: the XML name %q is not an XML name", where, name, tag))
			}

			walk(where+".properties."+name, p)
		}

		if err := xmlClash(s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}

		// A part with words only has no shape of its own: its xml is in
		// view.
		for i, part := range s.AllOf {
			if part.Value == nil || part.Ref != "" || !describes(part.Value) {
				walk(fmt.Sprintf("%s.allOf[%d]", where, i), part)
			}
		}

		if s.Items != nil {
			walk(where+".items", s.Items)
		}
	}

	check := func(where string, content openapi3.Content) {
		for _, ct := range sortedMapKeys(content) {
			mt := content[ct]
			if mt == nil || media.Of(ct) != media.XML || generator.asIs(ct, mt.Schema) {
				continue
			}

			generator.typee.xml = true
			if s := mt.Schema.Value; s != nil && !generator.typee.hasXGoType(s) && len(s.Properties) == 0 && len(s.AllOf) == 0 {
				errs = append(errs, fmt.Errorf("%s %s: an XML body is an object with properties or a string", where, ct))
				continue
			}

			walk(where+" "+ct, mt.Schema)
		}
	}

	for _, o := range ops {
		if b := o.op.RequestBody; b != nil && b.Value != nil {
			check(o.method+" "+o.path+" request", b.Value.Content)
		}
	}

	request = false
	for _, o := range ops {
		where := o.method + " " + o.path
		if o.op.Responses == nil {
			continue
		}

		for _, status := range sortedMapKeys(o.op.Responses.Map()) {
			if r := o.op.Responses.Value(status); r != nil && r.Value != nil {
				check(where+" response "+status, r.Value.Content)
			}
		}
	}

	return errs
}

// xmlShape is the reason encoding/xml cannot carry s, or nil.
func xmlShape(s *openapi3.Schema) error {
	switch {
	case s.OneOf != nil || s.AnyOf != nil:
		return fmt.Errorf("oneOf and anyOf cannot be read back from XML")
	case openMap(s):
		return fmt.Errorf("a map cannot be written as XML")
	case s.XML != nil && (s.XML.Namespace != "" || s.XML.Prefix != ""):
		return fmt.Errorf("XML namespaces are not supported")
	case isSchemaType(s.Type, "array") && s.Items != nil && s.Items.Value != nil && isSchemaType(s.Items.Value.Type, "array"):
		return fmt.Errorf("a list of lists cannot be read back from XML")
	case (s.Type == nil || isSchemaType(s.Type, "object")) && len(s.Properties) == 0 && len(s.AllOf) == 0:
		return fmt.Errorf("a value of any type cannot be read back from XML")
	}

	return nil
}

// xmlClash: encoding/xml fails on every value of a type in which two
// elements, or two attributes, have the same name, or one element is the
// wrapper of a list that another element is in. So such a type stops
// generation.
func xmlClash(s *openapi3.Schema) error {
	names := sortedMapKeys(s.Properties)
	for i, a := range names {
		for _, b := range names[i+1:] {
			ta, tb := xmlTag(s.Properties[a].Value, a), xmlTag(s.Properties[b].Value, b)
			attr := strings.HasSuffix(ta, ",attr")
			if attr != strings.HasSuffix(tb, ",attr") {
				continue
			}

			pa, pb := strings.Split(strings.TrimSuffix(ta, ",attr"), ">"), strings.Split(strings.TrimSuffix(tb, ",attr"), ">")
			if n := min(len(pa), len(pb)); slices.Equal(pa[:n], pb[:n]) {
				return fmt.Errorf("properties %s and %s take the same XML name %q, so encoding/xml fails on every value of the type: give one another xml.name", a, b, strings.Join(pa[:n], ">"))
			}
		}
	}

	return nil
}

// validXMLTag: each name of the tag of xmlTag is an XML name that
// encoding/xml reads as one name, with no namespace or path in it.
func validXMLTag(tag string) bool {
	tag = strings.TrimSuffix(tag, ",attr")
	for name := range strings.SplitSeq(tag, ">") {
		if name == "" {
			return false
		}

		for i, r := range name {
			if !unicode.IsLetter(r) && r != '_' && (i == 0 || !unicode.IsDigit(r) && r != '-' && r != '.') {
				return false
			}
		}
	}

	return true
}
