package generator

import (
	"fmt"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/media"
)

// bodyKind is how the generated code reads and writes a body of content
// type ct: by the kind of the type, and a range such as */* with a string
// schema as it is. -compat keeps v1: XML and octet-stream by their exact
// names, JSON for the rest.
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
	if kind == media.JSON && media.Wildcard(ct) && schema != nil && schema.Value != nil && isSchemaType(schema.Value.Type, "string") {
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
// string for text, bytes for other types, any value for JSON and XML. It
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
	case media.Text:
		return openapi3.NewStringSchema().NewRef()
	case media.Binary:
		return openapi3.NewStringSchema().WithFormat("binary").NewRef()
	default:
		return openapi3.NewSchema().NewRef()
	}
}
