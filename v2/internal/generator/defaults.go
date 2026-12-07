package generator

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// paramDefault is the default of an optional parameter as the text a client
// would send, and an error when the default does not fit the schema. v1
// left an absent parameter at the zero value, so -compat has no default.
func (generator *Generator) paramDefault(p *openapi3.Parameter) (string, bool, error) {
	if !generator.typed() || p.Required {
		return "", false, nil
	}

	// A list default of [] is what an absent list gives anyway.
	values, ok, err := generator.schemaDefault(p.Schema.Value)
	if !ok || err != nil || len(values) == 0 {
		return "", false, err
	}

	texts := make([]string, len(values))
	for i, value := range values {
		switch v := value.(type) {
		case float64:
			texts[i] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			texts[i] = strconv.FormatBool(v)
		default:
			texts[i] = v.(string)
		}

		if len(values) > 1 && strings.Contains(texts[i], ",") {
			return "", false, fmt.Errorf("default item %q has a comma, which splits it in two", texts[i])
		}
	}

	return strings.Join(texts, ","), true, nil
}

// decodeDefaults are the defaults of the optional properties of a type, set
// by its decoders before decoding, so a sent value wins. encoding/xml
// appends to a list, so the XML decoder sets a list after decoding, when it
// is still nil. JSON null leaves a scalar as it is, so the JSON decoder
// reads a scalar that is not a pointer as sent, and sets the default after
// decoding when the key did not come: a sent null keeps the zero.
type decodeDefaults []decodeDefault

type decodeDefault struct {
	field  string
	key    string
	at     *jen.Statement
	value  jen.Code
	list   bool
	scalar bool
}

func (d *decodeDefaults) add(typeName string, field string, key string, ref *openapi3.SchemaRef, value jen.Code, pointer bool) {
	if value != nil {
		list := isSchemaType(ref.Value.Type, "array")
		*d = append(*d, decodeDefault{
			field:  field,
			key:    key,
			at:     jen.Id("value").Dot(plainName(typeName)).Dot(field),
			value:  value,
			list:   list,
			scalar: !list && !pointer,
		})
	}
}

// code is what the decoder sets before and after decoding, and the fields
// of the twin that read a scalar as sent.
func (d decodeDefaults) code(xml bool) (before []jen.Code, after []jen.Code, shadows []jen.Code) {
	for _, def := range d {
		set := def.at.Clone().Op("=").Add(def.value)
		switch {
		case !xml && def.scalar:
			shadows = append(shadows, jen.Id(def.field).Qual("encoding/json", "RawMessage").Tag(map[string]string{"json": def.key}))
			read := jen.Qual(oasPkg, "TakeOr").Call(jen.Id("value").Dot(def.field), jen.Op("&").Add(def.at.Clone()), def.value, jen.Lit(def.key))
			after = append(after, jen.If(jen.Err().Op(":=").Add(read), jen.Err().Op("!=").Nil()).Block(jen.Return(jen.Err())).Line())
		case xml && def.list:
			after = append(after, jen.If(def.at.Clone().Op("==").Nil()).Block(set).Line())
		default:
			before = append(before, set)
		}
	}

	return before, after, shadows
}

// propertyDefault is what an absent optional property of a request starts
// as: its default as a Go literal, for a scalar or a list of scalars of a
// type of the generator. fieldType is the Go type of the field without
// x-go-pointer. It is nil when there is none to set: v1 set none,
// and an object or a type of its own, such as x-go-type or a uuid, has no
// literal. An error is a default that does not fit the schema.
func (generator *Generator) propertyDefault(ref *openapi3.SchemaRef, fieldType func() *jen.Statement) (jen.Code, error) {
	s := ref.Value
	items := s
	if isSchemaType(s.Type, "array") && s.Items != nil {
		items = s.Items.Value
	}

	scalar := isSchemaType(items.Type, "string") || isSchemaType(items.Type, "integer") ||
		isSchemaType(items.Type, "number") || isSchemaType(items.Type, "boolean")
	ownType := generator.typee.hasXGoType(s) || generator.typee.hasXGoType(items) ||
		isSchemaType(items.Type, "string") && slices.Contains(ownTypeFormats, items.Format)
	if !generator.typed() || view(s).ReadOnly || !scalar || ownType {
		return nil, nil
	}

	values, ok, err := generator.schemaDefault(s)
	if !ok || err != nil {
		return nil, err
	}

	lits := make([]jen.Code, len(values))
	for i, value := range values {
		lits[i] = jen.Lit(value)
		if isSchemaType(items.Type, "integer") {
			lits[i] = jen.Lit(int(value.(float64)))
		}
	}

	// A list may have the default []: it has no first item.
	var value jen.Code
	switch {
	case isSchemaType(s.Type, "array"):
		value = fieldType().Values(lits...)
	case generator.typee.getXGoPointer(s):
		value = fieldType().Call(lits[0])
	default:
		value = lits[0]
	}

	if generator.typee.getXGoPointer(s) {
		return jen.New(value), nil
	}

	return value, nil
}

// schemaDefault is the default of a scalar schema, or the items of the
// default of a list of scalars, as JSON values of the schema type. ok is
// false when the schema has no default, or null. A number or a boolean may
// come as text, such as "20", as many specs write it. A default that the
// format check of a request turns away is an error, as the default of an
// absent value would fail every request.
func (generator *Generator) schemaDefault(s *openapi3.Schema) ([]any, bool, error) {
	if s.Default == nil {
		return nil, false, nil
	}

	defaults, items := []any{s.Default}, s
	if isSchemaType(s.Type, "array") {
		list, ok := s.Default.([]any)
		if !ok {
			return nil, false, fmt.Errorf("default %v is not a list", s.Default)
		}

		defaults, items = list, s.Items.Value
	}

	values := make([]any, len(defaults))
	for i, d := range defaults {
		v, err := defaultValue(items, d)
		if err != nil {
			return nil, false, err
		}

		values[i] = v
	}

	var value any = values
	if !isSchemaType(s.Type, "array") {
		value = values[0]
	}

	// The format first: kin-openapi checks some formats too, with a text
	// that changes between its versions.
	if generator.formatRule(items) != nil {
		for _, v := range values {
			// The rule skips "", as every rule of ozzo does.
			if text, _ := v.(string); text != "" && !formatOK(items.Format, text) {
				return nil, false, fmt.Errorf("default %q is not a valid %s", text, items.Format)
			}
		}
	}

	if err := s.VisitJSON(value); err != nil {
		// The error of kin-openapi prints the whole schema and value.
		if e, ok := errors.AsType[*openapi3.SchemaError](err); ok {
			err = errors.New(e.Reason)
		}

		return nil, false, fmt.Errorf("default %v does not fit the schema: %w", s.Default, err)
	}

	return values, true, nil
}

// formatOK parses the text of a checked format as the rule of formatRule
// does.
func formatOK(format string, text string) bool {
	switch format {
	case "date":
		_, err := time.Parse(time.DateOnly, text)
		return err == nil
	case "date-time":
		_, err := time.Parse(time.RFC3339, text)
		return err == nil
	case "email":
		return oas.IsEmail(text)
	case "uri":
		return oas.IsURI(text)
	default:
		return true
	}
}

// defaultValue is one default value as JSON of the schema type.
func defaultValue(s *openapi3.Schema, value any) (any, error) {
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case float64:
		text = strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		text = strconv.FormatBool(v)
	default:
		return nil, fmt.Errorf("default %v is not a string, a number or a boolean", value)
	}

	switch {
	case isSchemaType(s.Type, "integer"):
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("default %q is not an integer", text)
		}

		return float64(n), nil
	case isSchemaType(s.Type, "number"):
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("default %q is not a number", text)
		}

		return f, nil
	case isSchemaType(s.Type, "boolean"):
		b, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("default %q is not a boolean", text)
		}

		return b, nil
	}

	return text, nil
}
