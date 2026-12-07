package generator

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"dario.cat/mergo"
	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

const (
	goType              = "x-go-type"
	goMapType           = "x-go-map-type"
	goTypeStringParse   = "x-go-type-string-parse"
	goPointer           = "x-go-pointer"
	goRegex             = "x-go-regex"
	goStringTrimmable   = "x-go-string-trimmable"
	goOmitempty         = "x-go-omitempty"
	goSkipValidation    = "x-go-skip-validation"
	goSkipSecurityCheck = "x-go-skip-security-check"
	goGenerics          = "x-go-generics"
)

// isSchemaType safely checks if schema type matches the given type string.
// Handles nil Type pointer (returns false if nil).
func isSchemaType(t *openapi3.Types, typ string) bool {
	return t != nil && t.Is(typ)
}

// parseExtensionString parses an extension value as a string.
// Handles both json.RawMessage (old kin-openapi) and native string (new kin-openapi).
func parseExtensionString(ext any) string {
	switch v := ext.(type) {
	case json.RawMessage:
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			panic(err)
		}
		return s
	case string:
		return v
	default:
		panic(fmt.Sprintf("unexpected extension type for string value: %T", ext))
	}
}

// parseExtensionBool parses an extension value as a bool.
// Handles both json.RawMessage (old kin-openapi) and native bool (new kin-openapi).
func parseExtensionBool(ext any) bool {
	switch v := ext.(type) {
	case json.RawMessage:
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			panic(err)
		}
		return b
	case bool:
		return v
	default:
		panic(fmt.Sprintf("unexpected extension type for bool value: %T", ext))
	}
}

type Type struct {
	normalizer *Normalizer
	config     *configurator.Config
	// xml: a body of the spec is XML, so the structs get xml tags.
	xml bool
	// nested are the type names of the objects written in place; see
	// nestTypes.
	nested map[*openapi3.Schema]string
}

// fillTags: the key on the wire is the name of the spec. v1 lowered its
// first letter, so -compat does too. When a body of the spec is XML, the
// field also gets its element or attribute, see xmlTag.
func (typ *Type) fillTags(into *jen.Statement, schemaRef *openapi3.SchemaRef, name string, optional bool) {
	tag := name
	if typ.config.Compat {
		tag = formatTagName(name)
	}

	tags := map[string]string{"json": tag}
	if typ.xml {
		tags["xml"] = xmlTag(schemaRef.Value, name)
	}

	// Check for x-go-omitempty in SchemaRef.Extensions (for $ref with extensions)
	// or in Schema.Extensions (for inline schemas)
	switch {
	case !typ.config.Compat && view(schemaRef.Value).WriteOnly:
		// A response leaves a writeOnly property out: MarshalJSON and
		// MarshalXML set it to zero.
		tags["json"] += ",omitzero"
		if _, ok := tags["xml"]; ok {
			tags["xml"] += ",omitempty"
		}
	case typ.getXGoOmitemptyFromSchemaRef(schemaRef):
		for k := range tags {
			tags[k] += ",omitempty"
		}
	case optional && !typ.config.Compat && typ.omitZero(schemaRef.Value):
		tags["json"] += ",omitzero"
		if _, ok := tags["xml"]; ok {
			tags["xml"] += ",omitempty"
		}
	}

	into.Tag(tags)
}

// xmlOmit is how MarshalXML leaves out a property whose zero value
// encoding/xml writes despite omitempty, a struct or the wrapper element
// of a list, so the XML leaves out what the JSON does: "zero" a zero value,
// as omitzero does, and "empty" an empty list, as omitempty does. ""
// keeps what encoding/xml writes; -compat keeps v1.
func (typ *Type) xmlOmit(schemaRef *openapi3.SchemaRef, optional bool) string {
	s := view(schemaRef.Value)
	wrapped := isSchemaType(s.Type, "array") && s.XML != nil && s.XML.Wrapped
	switch {
	case !typ.xml || typ.config.Compat || typ.hasXGoType(s) || typ.getXGoPointer(s):
		return ""
	case !wrapped && (!isSchemaType(s.Type, "object") || len(s.Properties) == 0):
		// A map stays a map: encoding/xml leaves out an empty one, and
		// cannot write any other.
		return ""
	case s.WriteOnly:
		return "zero"
	case typ.getXGoOmitemptyFromSchemaRef(schemaRef) && wrapped:
		return "empty"
	case typ.getXGoOmitemptyFromSchemaRef(schemaRef):
		// encoding/json writes a struct despite omitempty.
		return ""
	case optional && typ.omitZero(schemaRef.Value):
		return "zero"
	default:
		return ""
	}
}

// omitZero: the zero value of an optional property is never a value the
// service means to send, so it stays off the wire. Its Go type goes out as
// null, which only a nullable schema allows, or the schema rejects zero,
// such as an enum. Any other zero, such as "" or 0, is a value and goes out.
func (typ *Type) omitZero(s *openapi3.Schema) bool {
	return typ.zeroIsNull(s) && !s.Nullable || !typ.hasXGoType(s) && zeroInvalid(s)
}

// zeroIsNull: the zero value of the Go type that fillGoType gives s goes
// out as JSON null: a pointer, a list, a map, bytes or a value of any type.
// It is false when unsure, so the zero goes out as before.
func (typ *Type) zeroIsNull(s *openapi3.Schema) bool {
	open := s.AdditionalProperties.Schema != nil || s.AdditionalProperties.Has != nil && *s.AdditionalProperties.Has
	switch {
	case typ.getXGoPointer(s):
		return true
	case typ.hasXGoType(s):
		return open && isSchemaType(s.Type, "object")
	case typ.nested[s] != "", len(s.AllOf) > 0, len(s.Enum) > 0:
		return false
	case s.AnyOf != nil || s.OneOf != nil, isSchemaType(s.Type, "array"):
		return true
	case isSchemaType(s.Type, "object"):
		return open || len(s.Properties) == 0
	case isSchemaType(s.Type, "string"):
		return s.Format == "byte" || s.Format == "binary" || s.Format == "json"
	default:
		return s.Type == nil || len(*s.Type) == 0
	}
}

// xmlTag is the element of a property: the xml name of its schema, else
// the property name; an attribute when the spec says so. A list repeats the
// element of its items, named the same way, inside a wrapper element when
// the spec asks for one.
func xmlTag(s *openapi3.Schema, name string) string {
	s = view(s)
	own := xmlName(s, name)
	switch {
	case s.XML != nil && s.XML.Attribute:
		return own + ",attr"
	case !isSchemaType(s.Type, "array") || s.Items == nil || s.Items.Value == nil:
		return own
	case s.XML != nil && s.XML.Wrapped:
		return own + ">" + xmlName(view(s.Items.Value), name)
	default:
		return xmlName(view(s.Items.Value), name)
	}
}

// xmlAttribute is true for a property that is an XML attribute.
func xmlAttribute(ref *openapi3.SchemaRef) bool {
	s := view(ref.Value)

	return s.XML != nil && s.XML.Attribute
}

// xmlName is the xml name of s, else name.
func xmlName(s *openapi3.Schema, name string) string {
	if s.XML != nil && s.XML.Name != "" {
		return s.XML.Name
	}

	return name
}

// getXGoOmitemptyFromSchemaRef checks for x-go-omitempty extension in both
// SchemaRef.Extensions (for $ref with sibling extensions) and Schema.Extensions.
func (typ *Type) getXGoOmitemptyFromSchemaRef(schemaRef *openapi3.SchemaRef) bool {
	// First check SchemaRef.Extensions (for extensions placed alongside $ref)
	if len(schemaRef.Extensions) > 0 && schemaRef.Extensions[goOmitempty] != nil {
		return parseExtensionBool(schemaRef.Extensions[goOmitempty])
	}
	// Fallback to Schema.Extensions (for inline schemas)
	if schemaRef.Value != nil {
		return typ.getXGoOmitempty(schemaRef.Value)
	}
	return false
}

func (typ *Type) fillAdditionalProperties(into *jen.Statement, schema *openapi3.Schema) {
	// Sort property names to ensure deterministic ordering
	var propNames []string
	for propName := range schema.Properties {
		propNames = append(propNames, propName)
	}
	slices.Sort(propNames)

	for _, propName := range propNames {
		propSchema := schema.Properties[propName]
		fieldName := typ.normalizer.normalize(propName)
		field := jen.Id(fieldName)

		typ.fillGoType(field, "", fieldName, propSchema, false, false)
		typ.fillTags(field, propSchema, propName, !slices.Contains(schema.Required, propName))
		into.Line().Add(field)
	}
}

func (typ *Type) fillGoType(into *jen.Statement, parentTypeName string, typeName string, schemaRef *openapi3.SchemaRef, asPointer bool, needAliasing bool) {
	if asPointer || typ.getXGoPointer(schemaRef.Value) {
		into.Op("*")
	}

	typ.fillValueType(into, parentTypeName, typeName, schemaRef, needAliasing)
}

// fillValueType is fillGoType without the pointer of x-go-pointer.
func (typ *Type) fillValueType(into *jen.Statement, parentTypeName string, typeName string, schemaRef *openapi3.SchemaRef, needAliasing bool) {
	if pkg, typee, ok := typ.getXGoType(schemaRef.Value); ok && schemaRef.Value.AdditionalProperties.Has == nil && schemaRef.Value.AdditionalProperties.Schema == nil {
		if needAliasing {
			into.Op("=")
		}

		if pkg == "" {
			into.Id(typee)
			return
		}
		into.Qual(pkg, typee)
		return
	}

	schema := schemaRef.Value

	// Before $ref: a $ref may point inside a schema, at an object that has
	// its type under a nested name.
	if name, ok := typ.nested[schema]; ok {
		into.Qual(typ.config.ComponentsPackage, name)

		return
	}

	if schema.AnyOf != nil || schema.OneOf != nil {
		into.Interface()
		return
	}

	if schemaRef.Ref != "" {
		into.Qual(typ.config.ComponentsPackage, typ.normalizer.extractNameFromRef(schemaRef.Ref))
		return
	}

	if len(schema.AllOf) > 0 {
		var refSchema *openapi3.SchemaRef
		var inlineSchemas []*openapi3.SchemaRef

		for _, s := range schema.AllOf {
			if s.Ref != "" {
				if refSchema == nil {
					refSchema = s
				}
			} else {
				inlineSchemas = append(inlineSchemas, s)
			}
		}

		if refSchema != nil {
			typ.fillGoType(into, parentTypeName, typeName, refSchema, false, needAliasing)

			if len(inlineSchemas) > 0 {
				mergedInline := &openapi3.Schema{}
				for _, s := range inlineSchemas {
					if err := mergo.Merge(mergedInline, s.Value, mergo.WithOverride); err != nil {
						panic(err)
					}
				}
				typ.fillAdditionalProperties(into, mergedInline)
			}

			return
		}

		mergedSchema := &openapi3.Schema{}
		for _, s := range schema.AllOf {
			if s.Value == nil {
				continue
			}

			if err := mergo.Merge(mergedSchema, s.Value, mergo.WithOverride); err != nil {
				panic(err)
			}
		}
		typ.fillGoType(into, parentTypeName, typeName, &openapi3.SchemaRef{Value: mergedSchema}, false, needAliasing)
		return
	}

	if len(schema.Enum) > 0 {
		into.Qual(typ.config.ComponentsPackage, typeName)
		return
	}

	if isSchemaType(schema.Type, "object") {
		if schemaRef.Ref != "" {
			typeName := typ.normalizer.normalize(typ.normalizer.extractNameFromRef(schemaRef.Ref))
			into.Qual(typ.config.ComponentsPackage, typeName)
			return
		}

		// Open map only when the spec says so: a typed `additionalProperties`
		// schema, or `additionalProperties: true`. `additionalProperties:
		// false` keeps the closed-struct path below — emitting a map for
		// `false` would silently turn declared-shape objects into open-ended
		// maps, the opposite of what the spec demands.
		hasOpenMap := schema.AdditionalProperties.Schema != nil ||
			(schema.AdditionalProperties.Has != nil && *schema.AdditionalProperties.Has)
		if hasOpenMap {
			keyCode := jen.Null()

			keyPkg, keyValue, ok := typ.getXGoType(schemaRef.Value)
			if ok {
				if keyPkg == "" {
					keyCode.Id(keyValue)
				} else {
					keyCode.Qual(keyPkg, keyValue)
				}
			} else {
				keyCode.String()
			}

			into.Map(keyCode)

			// `additionalProperties: true` leaves Schema nil — recursing
			// into fillGoType with nil NPEs, so emit `interface{}` here.
			if schema.AdditionalProperties.Schema == nil {
				into.Interface()
				return
			}

			typ.fillGoType(into, parentTypeName, typeName, schema.AdditionalProperties.Schema, false, false)

			return
		}

		if typ.anyObject(schema) {
			into.Map(jen.String()).Interface()
			return
		}

		if len(schema.Properties) == 0 {
			into.Interface()
			return
		}
		return
	} else if isSchemaType(schema.Type, "array") {
		if needAliasing {
			into.Op("=")
		}
		into.Index()

		typ.fillGoType(into, parentTypeName, typeName, schema.Items, false, false)
		return
	} else if isSchemaType(schema.Type, "integer") {
		into.Int()
		return
	} else if isSchemaType(schema.Type, "number") {
		into.Float64()
		return
	} else if isSchemaType(schema.Type, "boolean") {
		into.Bool()
		return
	} else if isSchemaType(schema.Type, "string") {
		if needAliasing {
			into.Op("=")
		}

		switch schema.Format {
		case "byte":
			if typ.xml && !typ.config.Compat {
				// encoding/xml takes the text of a []byte as it is.
				into.Qual(oasPkg, "Base64")
				return
			}

			into.Index().Byte()
			return
		case "binary":
			into.Index().Byte()
			return
		case "email":
			into.String()
			return
		case "date":
			into.String()
			return
		case "date-time":
			into.String()
			return
		case "iso4217-currency-code":
			into.Qual("github.com/mikekonan/go-types/v2/currency", "Code")
			return
		case "iso3166-alpha-2":
			into.Qual("github.com/mikekonan/go-types/v2/country", "Alpha2Code")
			return
		case "iso3166-alpha-3":
			into.Qual("github.com/mikekonan/go-types/v2/country", "Alpha3Code")
			return
		case "uuid":
			into.Qual("github.com/google/uuid", "UUID")
			return
		case "json":
			into.Qual("encoding/json", "RawMessage")
			return
		default:
			into.String()
			return
		}
	}

	into.Interface()
}

func (typ *Type) hasXGoType(schema *openapi3.Schema) bool {
	if len(schema.Extensions) > 0 && schema.Extensions[goType] != nil {
		return true
	}

	return false
}

func (typ *Type) hasXGoPointer(schema *openapi3.Schema) bool {
	if len(schema.Extensions) > 0 && schema.Extensions[goPointer] != nil {
		return true
	}

	return false
}

func (typ *Type) hasXGoTypeStringParse(schema *openapi3.Schema) bool {
	if typ.hasXGoType(schema) && schema.Extensions[goTypeStringParse] != nil {
		return true
	}

	return false
}

func (typ *Type) getXGoTypeStringParse(schema *openapi3.Schema) (string, string, bool) {
	if typ.hasXGoTypeStringParse(schema) {
		customType := parseExtensionString(schema.Extensions[goTypeStringParse])
		index := strings.LastIndex(customType, ".")
		if index < 0 {
			return "", customType, true
		}

		return customType[:index], customType[index+1:], true
	}

	return "", "", false
}

func (typ *Type) hasXGoSkipValidation(schema *openapi3.Schema) bool {
	return schema != nil && len(schema.Extensions) > 0 && schema.Extensions[goSkipValidation] != nil
}

func (typ *Type) getXGoSkipValidation(schema *openapi3.Schema) bool {
	var value = false

	if typ.hasXGoSkipValidation(schema) {
		value = parseExtensionBool(schema.Extensions[goSkipValidation])
	}

	return value
}

func (typ *Type) getXGoType(schema *openapi3.Schema) (string, string, bool) {
	if typ.hasXGoType(schema) {
		customType := parseExtensionString(schema.Extensions[goType])

		index := strings.LastIndex(customType, ".")
		if index == -1 {
			return "", customType, true
		}

		return customType[:index], customType[index+1:], true
	}

	return "", "", false
}

func (typ *Type) getXGoPointer(schema *openapi3.Schema) bool {
	var value = false

	if typ.hasXGoPointer(schema) {
		value = parseExtensionBool(schema.Extensions[goPointer])
	}

	return value
}

func (typ *Type) hasXGoOmitempty(schema *openapi3.Schema) bool {
	if len(schema.Extensions) > 0 && schema.Extensions[goOmitempty] != nil {
		return true
	}

	return false
}

func (typ *Type) getXGoOmitempty(schema *openapi3.Schema) bool {
	var value = false

	if typ.hasXGoOmitempty(schema) {
		value = parseExtensionBool(schema.Extensions[goOmitempty])
	}

	return value
}

func (typ *Type) isCustomType(schema *openapi3.Schema) bool {
	return isSchemaType(schema.Type, "string") && (schema.Format != "" || typ.hasXGoTypeStringParse(schema))
}

func (typ *Type) hasXGoSkipSecurityCheck(operation *openapi3.Operation) bool {
	return operation != nil && len(operation.Extensions) > 0 && operation.Extensions[goSkipSecurityCheck] != nil
}

func (typ *Type) getXGoSkipSecurityCheck(operation *openapi3.Operation) bool {
	var value = false

	if typ.hasXGoSkipSecurityCheck(operation) {
		switch v := operation.Extensions[goSkipSecurityCheck].(type) {
		case json.RawMessage:
			if err := json.Unmarshal(v, &value); err != nil {
				panic(err)
			}
		case bool:
			value = v
		default:
			panic(fmt.Sprintf("unexpected type for %s extension: %T", goSkipSecurityCheck, v))
		}
	}

	return value
}

func formatTagName(name string) string {
	if name == strings.ToUpper(name) {
		return strings.ToLower(name)
	}

	return strings.ToLower(name[:1]) + name[1:]
}
