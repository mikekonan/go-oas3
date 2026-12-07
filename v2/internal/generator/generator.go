package generator

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/tdewolff/minify/v2/minify"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
)

type Generator struct {
	normalizer *Normalizer
	typee      *Type
	config     *configurator.Config
	// nestedTypes are the objects written in place, in the order of their
	// structs in components_gen.go.
	nestedTypes []nestedType

	// errVars dedupes runtime error messages of components_gen.go into
	// package-level vars so each unique message allocates once, not per call.
	errVars map[string]string

	// declared maps each top-level name of routes_gen.go to the part of the
	// spec it came from, to report collisions.
	declared map[string]string
	// errs are the mistakes of the spec that only generation finds, such
	// as two parts of the spec with one Go name.
	errs []error
	// parseHelpers are the formats whose parse helper is used.
	parseHelpers map[string]bool
	// inputs are the security schemes in use without -compat, by spec key.
	inputs map[string]*schemeInput
	// steps are the steps of x-go-steps that operations use, by name.
	steps map[string]*stepDecl
	// written put back what Check changed, see keep.
	written []func()
	// flattening are the schemas that flatten works on now, to find an
	// allOf that is its own part.
	flattening map[*openapi3.Schema]bool
}

// errVar returns the identifier for the package-level error variable
// matching msg, registering a new one on first sight.
func (generator *Generator) errVar(msg string) string {
	if generator.errVars == nil {
		generator.errVars = map[string]string{}
	}

	m := generator.errVars
	if name, ok := m[msg]; ok {
		return name
	}

	base := buildErrVarName(msg, len(m))
	// Different messages can normalize to the same identifier ("x is required"
	// vs "x_is_required"). Walk an incrementing suffix until we find one no
	// other entry claims — a single check isn't enough because the chosen
	// suffix itself can collide with an earlier <name><digits> entry.
	used := make(map[string]struct{}, len(m))
	for _, existing := range m {
		used[existing] = struct{}{}
	}

	name := base
	for i := 1; ; i++ {
		if _, taken := used[name]; !taken {
			break
		}

		name = fmt.Sprintf("%s%d", base, i)
	}

	m[msg] = name

	return name
}

// errVarsBlock emits the `var (...)` block of registered errors.
func (generator *Generator) errVarsBlock() jen.Code {
	m := generator.errVars
	if len(m) == 0 {
		return jen.Null()
	}

	type entry struct{ name, msg string }
	entries := make([]entry, 0, len(m))
	for msg, name := range m {
		entries = append(entries, entry{name, msg})
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	defs := make([]jen.Code, 0, len(entries))
	for _, e := range entries {
		defs = append(defs, jen.Id(e.name).Op("=").Qual("errors", "New").Call(jen.Lit(e.msg)))
	}
	return jen.Var().Defs(defs...).Line()
}

// commonInitialisms — words emitted all-caps when standalone in an identifier.
var commonInitialisms = map[string]string{
	"id":    "ID",
	"uuid":  "UUID",
	"http":  "HTTP",
	"https": "HTTPS",
	"url":   "URL",
	"uri":   "URI",
	"api":   "API",
	"json":  "JSON",
	"xml":   "XML",
	"html":  "HTML",
	"sql":   "SQL",
	"ip":    "IP",
}

// buildErrVarName turns a message into an err-prefixed Go identifier.
// Non-alphanumeric runes split words; initialisms render all-caps.
// Falls back to errN when normalization yields nothing.
func buildErrVarName(msg string, idx int) string {
	var sb strings.Builder
	sb.WriteString("err")
	var word strings.Builder
	flush := func() {
		if word.Len() == 0 {
			return
		}
		w := word.String()
		if up, ok := commonInitialisms[strings.ToLower(w)]; ok {
			sb.WriteString(up)
		} else {
			sb.WriteString(strings.ToUpper(w[:1]))
			sb.WriteString(w[1:])
		}
		word.Reset()
	}
	for _, r := range msg {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			word.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	if sb.Len() == 3 {
		return fmt.Sprintf("err%d", idx)
	}
	return sb.String()
}

type Result struct {
	ComponentsCode *jen.File
	RouterCode     *jen.File
	SpecCode       *jen.File
}

func New(normalizer *Normalizer, typee *Type, config *configurator.Config) *Generator {
	return &Generator{
		normalizer: normalizer,
		typee:      typee,
		config:     config,
	}
}

// NewNormalizer with initialisms writes ID, JSON, URL and the like in upper
// case anywhere in a name; without, it keeps the v1 names.
func NewNormalizer(initialisms bool) *Normalizer { return &Normalizer{initialisms: initialisms} }

func NewType(normalizer *Normalizer, config *configurator.Config) *Type {
	return &Type{normalizer: normalizer, config: config}
}

// inlineResponseBodyTypeName builds the Go identifier for an inline response
// body schema. The status code MUST be part of the name: an operation can
// legally declare different inline schemas under the same content-type for
// different status codes (e.g. 200/application/json and 400/application/json),
// and dropping the status would silently coalesce them in components_gen.go.
// Every place that names such a body uses this helper, so the emitted
// struct and the type that the routes, the failures and the telemetry
// refer to always agree.
func (generator *Generator) inlineResponseBodyTypeName(operationName, statusCode, contentType string) string {
	return operationName + statusCode + title(generator.normalizer.normalize(contentType))
}

// sortedMapKeys returns sorted keys from any map to ensure deterministic iteration
func sortedMapKeys[K ~string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// sortedKeyValue represents a key-value pair for sorted map iteration
type sortedKeyValue[K comparable, V any] struct {
	Key   K
	Value V
}

// mustParseStatusCode reads a status that Check passed: "100".."599". It
// panics on anything else, as that is a bug of the generator.
func mustParseStatusCode(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		panic(fmt.Sprintf("status code %q is not an integer: %v", s, err))
	}
	return n
}

// sortedMapEntries returns sorted key-value pairs from any map to ensure deterministic iteration
func sortedMapEntries[K ~string, V any](m map[K]V) []sortedKeyValue[K, V] {
	keys := sortedMapKeys(m)
	entries := make([]sortedKeyValue[K, V], len(keys))
	for i, k := range keys {
		entries[i] = sortedKeyValue[K, V]{Key: k, Value: m[k]}
	}
	return entries
}

func (generator *Generator) file(from jen.Code, importPath, packageName string) *jen.File {
	file := jen.NewFilePathName(importPath, packageName)
	file.HeaderComment("Code generated by go-oas3. DO NOT EDIT.")
	file.ImportAlias("github.com/mikekonan/go-types/v2/country", "countries")
	file.ImportAlias("github.com/mikekonan/go-types/v2/currency", "currency")
	file.ImportAlias("github.com/go-ozzo/ozzo-validation/v4", "validation")
	file.ImportAlias("github.com/go-chi/chi/v5", "chi")

	file.Add(from)

	return file
}

// Generate writes the code of a spec that Check passed. An error means a
// mistake of the spec that only generation finds; the result is not usable
// then.
func (generator *Generator) Generate(swagger *openapi3.T) (*Result, error) {
	generator.errs = nil

	// Generate the body first so errVar registrations are complete before
	// errVarsBlock emits the var declarations.
	componentsBody := generator.components(swagger)
	routesBody := generator.routes(swagger)

	componentsCode := jen.Null().
		Add(generator.errVarsBlock()).
		Add(componentsBody)
	routerCode := jen.Null().
		Add(routesBody)

	// `package X` follows the directory basename, not the import-path basename
	// — `api/v1/gen` directory is `package gen`, even though Qual imports it
	// as `api/v1/gen`.
	routerPkgName := generator.trimPackagePath(generator.config.Path)
	componentsPkgName := generator.trimPackagePath(generator.config.ComponentsPath)

	return &Result{
		ComponentsCode: generator.file(componentsCode, generator.config.ComponentsPackage, componentsPkgName),
		RouterCode:     generator.file(routerCode, generator.config.Package, routerPkgName),
		SpecCode:       generator.file(generator.specCode(swagger), generator.config.Package, routerPkgName),
	}, errors.Join(generator.errs...)
}

func (generator *Generator) components(swagger *openapi3.T) jen.Code {
	var componentsResult []jen.Code

	// Sort schema names to ensure deterministic component generation order
	var schemaNames []string
	for schemaName, schemaRef := range swagger.Components.Schemas {
		if len(schemaRef.Value.Enum) == 0 { // filter enums
			schemaNames = append(schemaNames, schemaName)
		}
	}
	slices.Sort(schemaNames)

	for _, schemaName := range schemaNames {
		schemaRef := swagger.Components.Schemas[schemaName]
		componentsResult = append(componentsResult, generator.componentFromSchema(schemaName, schemaRef))
	}

	// Inline request-body components: one struct per operation that has an
	// inline (non-$ref) content entry. Single-content-type → <Op>RequestBody;
	// multi-content-type → <Op><ContentType>RequestBody per entry. Dedupe by
	// name before emitting so duplicates produce one declaration.
	componentsByName := map[string]jen.Code{}
	for _, pathEntry := range sortedMapEntries(swagger.Paths.Map()) {
		path := pathEntry.Key
		for _, opEntry := range sortedMapEntries(pathEntry.Value.Operations()) {
			operation := opEntry.Value
			if operation.RequestBody == nil || len(operation.RequestBody.Value.Content) == 0 {
				continue
			}
			hasInline := false
			for _, mt := range operation.RequestBody.Value.Content {
				if mt.Schema.Ref == "" {
					hasInline = true
					break
				}
			}
			if !hasInline {
				continue
			}

			baseName := generator.normalizer.normalizeOperationName(path, opEntry.Key)
			if len(operation.RequestBody.Value.Content) == 1 {
				name := baseName + "RequestBody"
				schema := sortedMapEntries(operation.RequestBody.Value.Content)[0].Value.Schema
				componentsByName[name] = generator.componentFromSchema(name, schema)
				continue
			}
			for _, ctEntry := range sortedMapEntries(operation.RequestBody.Value.Content) {
				objName := baseName + generator.normalizer.contentType(ctEntry.Key+"RequestBody")
				componentsByName[objName] = generator.componentFromSchema(objName, ctEntry.Value.Schema)
			}
		}
	}

	componentsFromPathsResult := make([]jen.Code, 0, len(componentsByName))
	for _, entry := range sortedMapEntries(componentsByName) {
		componentsFromPathsResult = append(componentsFromPathsResult, entry.Value)
	}

	// Inline response-body components: dedupe by name and emit in sorted order.
	inlineByName := map[string]jen.Code{}
	for _, pathEntry := range sortedMapEntries(swagger.Paths.Map()) {
		for _, opEntry := range sortedMapEntries(pathEntry.Value.Operations()) {
			operation := opEntry.Value
			if operation.Responses == nil || operation.Responses.Len() == 0 {
				continue
			}
			operationName := generator.normalizer.normalizeOperationName(pathEntry.Key, opEntry.Key)
			for _, respEntry := range sortedMapEntries(operation.Responses.Map()) {
				if len(respEntry.Value.Value.Content) == 0 {
					continue
				}
				for _, ctEntry := range sortedMapEntries(respEntry.Value.Value.Content) {
					if ctEntry.Value.Schema.Ref != "" {
						continue
					}
					objName := generator.inlineResponseBodyTypeName(operationName, respEntry.Key, ctEntry.Key)
					inlineByName[objName] = generator.componentFromSchema(objName, ctEntry.Value.Schema)
				}
			}
		}
	}
	for _, entry := range sortedMapEntries(inlineByName) {
		componentsFromPathsResult = append(componentsFromPathsResult, entry.Value)
	}

	for _, t := range generator.nestedTypes {
		componentsFromPathsResult = append(componentsFromPathsResult, generator.componentFromSchema(t.name, t.ref))
		if enums := generator.propertyEnums(t.name, t.ref.Value); enums != nil {
			componentsFromPathsResult = append(componentsFromPathsResult, enums)
		}
	}

	componentsResult = generator.normalizer.doubleLineAfterEachElement(componentsResult...)

	componentsFromPathsResult = generator.normalizer.doubleLineAfterEachElement(componentsFromPathsResult...)

	return jen.Null().
		Add(componentsResult...).
		Add(jen.Line()).
		Add(componentsFromPathsResult...).
		Add(jen.Line()).
		Add(generator.enums(swagger)).
		Add(jen.Line())
}

// sharedPackage reports whether components and routes are one Go package.
func (generator *Generator) sharedPackage() bool {
	return generator.config.ComponentsPath == generator.config.Path && generator.config.ComponentsPackage == generator.config.Package
}

func (generator *Generator) enumFromSchema(name string, schema *openapi3.SchemaRef) jen.Code {
	if len(schema.Ref) > 0 {
		return jen.Null()
	}

	name = generator.normalizer.normalize(name)
	v := schema.Value

	// Check if this enum should be aliased to an external type instead of generating constants
	if generator.shouldUseExternalTypeAlias(v) {
		return generator.generateExternalTypeAlias(name, schema)
	}

	enumValues := make([]jen.Code, 0, len(schema.Value.Enum))
	enumNames := []jen.Code{jen.Id("enum"), jen.Id(generator.errVar(fmt.Sprintf("invalid %s enum value", name)))}
	for _, raw := range schema.Value.Enum {
		// Check let only strings and null through; null has no constant.
		value, ok := raw.(string)
		if !ok {
			continue
		}

		valName := name + generator.normalizer.normalize(title(value))
		enumValues = append(enumValues, jen.Id(valName).Id(name).Op("=").Lit(value))
		enumNames = append(enumNames, jen.Id(valName))
	}

	result := []jen.Code{
		jen.Type().Id(name).String(),
		jen.Var().Defs(enumValues...),
		jen.Func().Params(jen.Id("enum").Id(name)).Id("Check").Params().Error().Block(
			jen.Return(jen.Qual(oasPkg, "OneOf").Call(enumNames...))),
		jen.Func().Params(jen.Id("enum").Op("*").Id(name)).Id("UnmarshalJSON").Params(jen.Id("data").Index().Byte()).Error().Block(
			generator.nullEnum(v),
			jen.Return(jen.Qual(oasPkg, "DecodeEnum").Call(jen.Id("data"), jen.Id("enum")))),
	}

	// encoding/xml checks the value through UnmarshalText; v1 did not.
	if generator.typed() {
		result = append(result, jen.Func().Params(jen.Id("enum").Op("*").Id(name)).Id("UnmarshalText").Params(jen.Id("text").Index().Byte()).Error().Block(
			jen.Return(jen.Qual(oasPkg, "TextEnum").Call(jen.Id("text"), jen.Id("enum")))))
	}

	// The zero of a nullable enum is null. v1 wrote "", which is not a value,
	// and a required property cannot leave it out.
	if generator.typed() && (v.Nullable || slices.Contains(v.Enum, nil)) && !slices.Contains(v.Enum, any("")) {
		result = append(result, jen.Func().Params(jen.Id("enum").Id(name)).Id("MarshalJSON").Params().Params(jen.Index().Byte(), jen.Error()).Block(
			jen.Return(jen.Qual(oasPkg, "EncodeEnum").Call(jen.Id("enum")))))
	}

	return jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(result...)...)
}

// nullEnum lets JSON null leave a nullable enum as it is, as encoding/json
// does for other types. v1 failed null for every enum.
func (generator *Generator) nullEnum(v *openapi3.Schema) jen.Code {
	if !v.Nullable && !slices.Contains(v.Enum, nil) {
		return jen.Null()
	}

	return jen.If(jen.String().Call(jen.Id("data")).Op("==").Lit("null")).Block(jen.Return(jen.Nil())).Line()
}

// regex is the check of a string by a regular expression: x-go-regex, or
// the pattern of the schema without -compat, as v1 ignored pattern. An
// expression that Go cannot compile stops generation.
func (generator *Generator) regex(v *openapi3.Schema) jen.Code {
	expr := generator.pattern(v)
	if expr == "" {
		return nil
	}

	if _, err := regexp.Compile(expr); err != nil {
		err = fmt.Errorf("regular expression %q: %w; give its RE2 form in x-go-regex or turn the check off with x-go-skip-validation", expr, err)
		if !slices.ContainsFunc(generator.errs, func(e error) bool { return e.Error() == err.Error() }) {
			generator.errs = append(generator.errs, err)
		}
	}

	return jen.Qual(oasPkg, "Regexp").Call(jen.Lit(expr))
}

// pattern is the expression a string of v must match: x-go-regex, else
// pattern without -compat. It is "" when there is none or the check is off.
func (generator *Generator) pattern(v *openapi3.Schema) string {
	expr := getXGoRegexFromSchema(v)
	if expr == "" && v != nil && !generator.config.Compat {
		expr = v.Pattern
	}

	if generator.typee.getXGoSkipValidation(v) {
		return ""
	}

	return expr
}

// emptyFails: "" is not a valid string of v, by minLength or, without
// -compat, by a pattern that does not match it. ozzo skips "" in both
// RuneLength and Match, so such a value needs Required.
func (generator *Generator) emptyFails(v *openapi3.Schema, minLength int) bool {
	if minLength > 0 {
		return true
	}

	if generator.formatRule(v) != nil {
		return true
	}

	re, err := regexp.Compile(generator.pattern(v))

	return generator.typed() && err == nil && !re.MatchString("")
}

// getXGoRegexFromSchema reads the x-go-regex extension directly off a Schema
// value, bypassing the SchemaRef wrapper. Useful in code paths that already
// hold the unwrapped Schema (e.g. fieldValidationRuleFromSchema).
func getXGoRegexFromSchema(schema *openapi3.Schema) string {
	if schema == nil {
		return ""
	}
	if len(schema.Extensions) > 0 && schema.Extensions[goRegex] != nil {
		return parseExtensionString(schema.Extensions[goRegex])
	}
	return ""
}

func (generator *Generator) getXGoStringTrimmable(schema *openapi3.SchemaRef) bool {
	if len(schema.Value.Extensions) > 0 && schema.Value.Extensions[goStringTrimmable] != nil {
		return parseExtensionBool(schema.Value.Extensions[goStringTrimmable])
	}

	return false
}

func (generator *Generator) validationFuncFromRules(receiverName string, name string, rules []jen.Code, schema *openapi3.Schema) jen.Code {
	if schema != nil && generator.typee.getXGoSkipValidation(schema) {
		return nil
	}

	block := jen.Return().Id("nil")
	if len(rules) > 0 {
		params := append([]jen.Code{jen.Op("&").Id(receiverName)}, rules...)
		block = jen.Return().Qual("github.com/go-ozzo/ozzo-validation/v4", "ValidateStruct").Call(params...)
	}

	return jen.Func().Params(
		jen.Id(receiverName).Id(name)).Id("Validate").Params().Params(
		jen.Id("error")).Block(block)
}

func (generator *Generator) fieldValidationRuleFromSchema(receiverName string, propertyName string, schema *openapi3.SchemaRef, required bool) jen.Code {
	if generator.typee.getXGoSkipValidation(schema.Value) {
		return nil
	}

	field := jen.Id(receiverName).Dot(propertyName)
	rules := generator.valueRules(field, schema, required)
	if len(rules) == 0 {
		return nil
	}

	return jen.Qual(ozzoPkg, "Field").Call(append([]jen.Code{jen.Op("&").Add(field)}, rules...)...)
}

// valueRules are the ozzo rules of the value at field by its schema. A
// value that holds generated structs gets a rule even when it has no
// other, so ozzo walks into them.
func (generator *Generator) valueRules(field *jen.Statement, schema *openapi3.SchemaRef, required bool) []jen.Code {
	v := schema.Value
	var rules []jen.Code
	switch {
	case isSchemaType(v.Type, "string"):
		rules = generator.stringRules(field, v, required)
	case isSchemaType(v.Type, "integer") || isSchemaType(v.Type, "number"):
		rules = generator.numberRules(v, required)
	case isSchemaType(v.Type, "array"):
		rules = generator.arrayRules(field, v, required)
	case isSchemaType(v.Type, "object"):
		rules = generator.mapRules(field, v, required)
	}

	// The structs inside the value check themselves when ozzo reaches them.
	// An optional struct without x-go-pointer is absent when it is zero: zero
	// and "not set" look the same. reflect stays in the generated code, the
	// oas package does without it.
	if walk, holds, direct := generator.structWalk(schema, 0); holds && generator.typed() {
		skip := skipZero(field)
		// stringRules puts the same Skip first for a type of the service.
		first := len(rules) > 0 && fmt.Sprintf("%#v", rules[0]) == fmt.Sprintf("%#v", skip)
		if direct && !required && !generator.typee.getXGoPointer(v) && !first {
			rules = append(rules, skip)
		}

		rules = append(rules, walk...)
		if len(rules) == 0 {
			rules = append(rules, jen.Null())
		}
	}

	return rules
}

// skipZero skips the rules after it, and the Validate of the value, when
// the value is zero: an optional value that is not set.
func skipZero(field *jen.Statement) *jen.Statement {
	return jen.Qual(ozzoPkg, "Skip").Dot("When").Call(jen.Qual("reflect", "ValueOf").Call(field.Clone()).Dot("IsZero").Call())
}

// stringRules are the rules of the length and the pattern of a string.
// ozzo skips an empty value and a nil pointer in both, so an optional value
// that is not set passes. ozzo also calls the Validate of the value, such as
// the one of currency.Code, unless Skip stops it: an optional value that is
// not set skips it.
func (generator *Generator) stringRules(field *jen.Statement, v *openapi3.Schema, required bool) []jen.Code {
	custom := generator.typee.hasXGoType(v)
	if v.Format == "uuid" && !custom {
		// uuid.UUID keeps 16 bytes, not the text: ozzo counts 16 and Match
		// never matches. Its parser checks the form of the text.
		return nil
	}

	regex := generator.regex(v)
	enum := generator.formatEnum(v)
	format := generator.formatRule(v)
	if v.MaxLength == nil && v.MinLength == 0 && regex == nil && enum == nil && format == nil {
		return nil
	}

	minLength, maxLength := int(v.MinLength), 0
	if v.MaxLength != nil {
		maxLength = int(*v.MaxLength)
	}

	if v.Format == "byte" && !custom && generator.typed() {
		// The bounds are of the base64 text; the value holds the decoded
		// bytes.
		minLength, maxLength = base64Bounds(minLength, maxLength)
	}

	var rules []jen.Code
	switch {
	case generator.emptyFails(v, minLength) && (required || generator.presentZero(v)):
		rules = append(rules, generator.notEmpty(required))
	case required || generator.typee.getXGoPointer(v):
		// ozzo does not call Validate through a nil pointer.
	case custom:
		rules = append(rules, skipZero(field))
	case !generator.typee.zeroIsNull(v):
		// Not bytes: the value is a string or a type of string.
		rules = append(rules, jen.Qual(ozzoPkg, "Skip").Dot("When").Call(field.Clone().Op("==").Lit("")))
	}

	switch {
	case v.MaxLength != nil && maxLength == 0 && generator.typed():
		// Only "" is short enough, as 0 is no limit in ozzo. v1 had no limit.
		rules = append(rules, jen.Qual(ozzoPkg, "Empty"))
	case v.MaxLength != nil || minLength > 0:
		rules = append(rules, jen.Qual(ozzoPkg, "RuneLength").Call(jen.Lit(minLength), jen.Lit(maxLength)))
	}

	if regex != nil {
		rules = append(rules, jen.Qual(ozzoPkg, "Match").Call(regex))
	}

	if enum != nil {
		rules = append(rules, enum)
	}

	if format != nil {
		rules = append(rules, format)
	}

	return rules
}

// checkedFormats are the string formats whose text the request check
// parses. Other formats, such as hostname, are not checked.
var checkedFormats = []string{"date", "date-time", "email", "uri"}

// formatRule checks the text of a checked format. The value stays a
// string. v1 took any text, so -compat does too.
func (generator *Generator) formatRule(v *openapi3.Schema) jen.Code {
	if !generator.typed() || generator.typee.hasXGoType(v) {
		return nil
	}

	switch v.Format {
	case "date":
		return jen.Qual(ozzoPkg, "Date").Call(jen.Qual("time", "DateOnly"))
	case "date-time":
		return jen.Qual(ozzoPkg, "Date").Call(jen.Qual("time", "RFC3339"))
	case "email":
		return jen.Qual(ozzoPkg, "NewStringRule").Call(jen.Qual(oasPkg, "IsEmail"), jen.Lit("must be a valid email address"))
	case "uri":
		return jen.Qual(ozzoPkg, "NewStringRule").Call(jen.Qual(oasPkg, "IsURI"), jen.Lit("must be a valid URI"))
	default:
		return nil
	}
}

// formatEnum is the In rule of an enum whose format gives it a type of
// go-types: its type is an alias of that type, which keeps no list of
// values. v1 let every code through.
func (generator *Generator) formatEnum(v *openapi3.Schema) jen.Code {
	if !generator.typed() || len(v.Enum) == 0 || generator.typee.hasXGoType(v) || !generator.shouldUseExternalTypeAlias(v) {
		return nil
	}

	var values []jen.Code
	for _, raw := range v.Enum {
		if value, ok := raw.(string); ok {
			values = append(values, jen.Lit(value))
		}
	}

	// ozzo compares the text that the Value of a go-types code gives.
	return jen.Qual(ozzoPkg, "In").Call(values...)
}

// base64Bounds turn the bounds of a padded base64 text into the bounds of
// the bytes it holds: n bytes are 4*ceil(n/3) characters.
func base64Bounds(minLength int, maxLength int) (int, int) {
	if minLength > 0 {
		minLength = 3*((minLength+3)/4) - 2
	}

	return minLength, 3 * (maxLength / 4)
}

// presentZero: without -compat, an optional x-go-pointer value that is
// present but zero still has to pass the bounds. ozzo skips it, as it skips
// the zero of a value without a pointer, which cannot tell zero from not
// set.
func (generator *Generator) presentZero(v *openapi3.Schema) bool {
	return generator.typed() && generator.typee.getXGoPointer(v)
}

// notEmpty fails an empty value: any one for a required value, a present
// one for an optional pointer.
func (generator *Generator) notEmpty(required bool) jen.Code {
	if required {
		return jen.Qual(ozzoPkg, "Required")
	}

	return jen.Qual(ozzoPkg, "NilOrNotEmpty")
}

func (generator *Generator) numberRules(v *openapi3.Schema, required bool) []jen.Code {
	rules := append(generator.bounds(v), generator.multipleRule(v)...)

	// ozzo skips zero in Min and Max. A required value is always set, so
	// Required makes a zero that the bounds exclude fail. An optional
	// value without x-go-pointer cannot tell zero from absent, so a zero
	// there still passes.
	if (required && !generator.config.Compat || generator.presentZero(v)) && excludesZero(v) {
		rules = append([]jen.Code{generator.notEmpty(required)}, rules...)
	}

	return rules
}

// multipleRule checks multipleOf. v1 did not check it, so -compat leaves
// the rule out. A type from x-go-type keeps its own rules. Zero is a
// multiple of any base, so an optional value that is not set passes.
func (generator *Generator) multipleRule(v *openapi3.Schema) []jen.Code {
	if !generator.typed() || v.MultipleOf == nil || generator.typee.hasXGoType(v) {
		return nil
	}

	base := strconv.FormatFloat(*v.MultipleOf, 'g', -1, 64)

	return []jen.Code{jen.Qual(ozzoPkg, "By").Call(jen.Qual(oasPkg, "MultipleOf").Call(jen.Lit(base)))}
}

// bounds are the Min and Max rules of a number. The Go type of an int32 is
// int, so without -compat an int32 also keeps to the int32 range: a service
// that turns a larger value into int32 would get another number. A type
// from x-go-type keeps its own range.
func (generator *Generator) bounds(v *openapi3.Schema) []jen.Code {
	low, high := v.Min, v.Max
	lowEx, highEx := v.ExclusiveMin.IsTrue(), v.ExclusiveMax.IsTrue()
	if generator.typed() && isSchemaType(v.Type, "integer") && v.Format == "int32" && !generator.typee.hasXGoType(v) {
		if low == nil || *low < math.MinInt32 {
			low, lowEx = new(float64(math.MinInt32)), false
		}

		if high == nil || *high > math.MaxInt32 {
			high, highEx = new(float64(math.MaxInt32)), false
		}
	}

	return slices.DeleteFunc([]jen.Code{
		generator.bound(v, "Min", low, lowEx),
		generator.bound(v, "Max", high, highEx),
	}, func(rule jen.Code) bool { return rule == nil })
}

// bound is the Min or Max rule of a number, or nil when it has none. The Go
// type of an integer is int, so an integer bound is an int: a float beyond
// int64 has no int, and int() of it differs by CPU, so such a bound lets
// every value in or none. Without -compat, a bound that is not whole rounds
// inward, as the spec means; v1 cut it toward zero, so minimum 2.5 let 2 in.
func (generator *Generator) bound(v *openapi3.Schema, name string, limit *float64, exclusive bool) jen.Code {
	if limit == nil {
		return nil
	}

	lit := jen.Lit(*limit)
	if isSchemaType(v.Type, "integer") {
		r := math.Trunc(*limit)
		if generator.typed() {
			r = math.Floor(*limit)
			if name == "Min" {
				r = math.Ceil(*limit)
			}

			exclusive = exclusive && r == *limit
		}

		// float64(math.MaxInt64) is 2^63, the first float beyond int64.
		switch {
		case name == "Max" && r >= math.MaxInt64, name == "Min" && r < math.MinInt64:
			return nil
		case r >= math.MaxInt64:
			lit, exclusive = jen.Qual("math", "MaxInt64"), true
		case r < math.MinInt64:
			lit, exclusive = jen.Qual("math", "MinInt64"), true
		default:
			lit = jen.Lit(int(r))
		}
	}

	rule := jen.Qual(ozzoPkg, name).Call(lit)
	if exclusive {
		rule.Dot("Exclusive").Call()
	}

	return rule
}

// arrayRules: ozzo's Length passes an empty list, so a required list with
// minItems pairs it with Required. An optional list may be absent (nil),
// but a present empty one still respects minItems.
func (generator *Generator) arrayRules(field *jen.Statement, v *openapi3.Schema, required bool) []jen.Code {
	each := generator.eachRule(v.Items)
	unique := generator.uniqueRule(v)
	if v.MinItems == 0 && v.MaxItems == nil && each == nil && unique == nil {
		return nil
	}

	rules := generator.countRules(field, v.MinItems, v.MaxItems, required)
	if unique != nil {
		rules = append(rules, unique)
	}

	if each != nil {
		rules = append(rules, each)
	}

	return rules
}

// countRules are the rules of minItems and maxItems of a list, and of
// minProperties and maxProperties of a map. ozzo's Length takes 0 as no
// limit, so without -compat a limit of 0 is Empty; v1 had no limit there.
func (generator *Generator) countRules(field *jen.Statement, low uint64, high *uint64, required bool) []jen.Code {
	if generator.typed() && high != nil && *high == 0 {
		return []jen.Code{jen.Qual(ozzoPkg, "Empty")}
	}

	var rules []jen.Code
	if low > 0 && required {
		rules = append(rules, jen.Qual(ozzoPkg, "Required"))
	} else if low > 0 {
		rules = append(rules,
			jen.Qual(ozzoPkg, "Skip").Dot("When").Call(field.Clone().Op("==").Nil()),
			jen.Qual(ozzoPkg, "Required"))
	}

	if low > 0 || high != nil {
		var most uint64
		if high != nil {
			most = *high
		}

		rules = append(rules, jen.Qual(ozzoPkg, "Length").Call(jen.Lit(int(low)), jen.Lit(int(most))))
	}

	return rules
}

// mapRules are the rules of minProperties, maxProperties and required of
// a map, and the rules of its values. v1 did not check them, so -compat
// leaves them out. Only a schema without
// properties is a map in every place; a type from x-go-type keeps its own
// rules. An object without properties and with additionalProperties false
// is the empty map only.
func (generator *Generator) mapRules(field *jen.Statement, v *openapi3.Schema, required bool) []jen.Code {
	if !generator.typed() || !openMap(v) && !generator.typee.anyObject(v) || len(v.Properties) > 0 || generator.typee.hasXGoType(v) {
		return nil
	}

	most := v.MaxProps
	if closedMap(v) {
		most = new(uint64(0))
	}

	rules := generator.countRules(field, v.MinProps, most, required)
	if len(v.Required) > 0 {
		keys := make([]jen.Code, 0, len(v.Required))
		for _, key := range v.Required {
			keys = append(keys, jen.Lit(key))
		}

		rules = append(rules, jen.Qual(ozzoPkg, "By").Call(jen.Qual(oasPkg, "Has").Call(keys...)))
	}

	if each := generator.eachRule(v.AdditionalProperties.Schema); each != nil {
		rules = append(rules, each)
	}

	return rules
}

// uniqueRule checks uniqueItems. v1 did not check it, so -compat leaves
// the rule out. A type from x-go-type is the service's own and keeps its
// own rules.
func (generator *Generator) uniqueRule(v *openapi3.Schema) jen.Code {
	if !generator.typed() || !v.UniqueItems || generator.typee.hasXGoType(v) {
		return nil
	}

	return jen.Qual(ozzoPkg, "By").Call(jen.Qual(oasPkg, "Unique"))
}

// eachRule checks every item of a list against the item schema. v1 did not
// check items, so -compat leaves the rule out.
func (generator *Generator) eachRule(items *openapi3.SchemaRef) jen.Code {
	if generator.config.Compat || items == nil || generator.typee.getXGoSkipValidation(items.Value) {
		return nil
	}

	rules := generator.itemRules(items.Value)
	if len(rules) == 0 {
		return nil
	}

	return jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Each").Call(rules...)
}

// itemRules are the rules of one list item. An item is always present, so
// an empty value that the bounds exclude fails through Required: ozzo skips
// empty values in RuneLength and Min.
func (generator *Generator) itemRules(v *openapi3.Schema) []jen.Code {
	const ozzo = "github.com/go-ozzo/ozzo-validation/v4"

	var rules []jen.Code
	switch {
	case isSchemaType(v.Type, "string") && (len(v.Enum) == 0 || generator.formatEnum(v) != nil):
		rules = generator.stringRules(nil, v, true)
	case isSchemaType(v.Type, "integer") || isSchemaType(v.Type, "number"):
		if excludesZero(v) {
			rules = append(rules, jen.Qual(ozzo, "Required"))
		}

		rules = append(rules, generator.bounds(v)...)
		rules = append(rules, generator.multipleRule(v)...)
	case isSchemaType(v.Type, "array"):
		rules = generator.countRules(nil, v.MinItems, v.MaxItems, true)
		if unique := generator.uniqueRule(v); unique != nil {
			rules = append(rules, unique)
		}

		if each := generator.eachRule(v.Items); each != nil {
			rules = append(rules, each)
		}
	case isSchemaType(v.Type, "object"):
		rules = generator.mapRules(nil, v, true)
	}

	return rules
}

// componentFromSchema declares the type of a schema of components. The
// type is the value: x-go-pointer on the schema makes the fields that use
// it pointers, not the type itself (type Flag *bool made them **bool).
func (generator *Generator) componentFromSchema(name string, parentSchema *openapi3.SchemaRef) jen.Code {
	name = generator.normalizer.normalize(name)

	typeDeclaration := jen.Type().Id(name)

	if generator.config.PrioritizeXGoType && generator.typee.hasXGoType(parentSchema.Value) {
		generator.typee.fillValueType(typeDeclaration, "", name, parentSchema, true)

		return typeDeclaration
	}

	if len(parentSchema.Value.Properties) == 0 {
		// Without -compat an allOf of one $ref and words is an alias of the
		// type of the $ref, so it keeps the methods of that type: Validate
		// and the JSON decoder among them. v1 declared a new type without
		// them, so its values were not checked.
		if generator.typed() && !generator.typee.hasXGoType(parentSchema.Value) && generator.wrapper(parentSchema.Value) != nil {
			generator.typee.fillValueType(typeDeclaration.Op("="), "", name, parentSchema, false)

			return typeDeclaration
		}

		// An enum written in place is an enum type under this name.
		if len(parentSchema.Value.Enum) > 0 && parentSchema.Ref == "" {
			return generator.enumFromSchema(name, parentSchema)
		}

		if len(parentSchema.Value.Enum) > 0 {
			generator.typee.fillValueType(typeDeclaration, "", name+"Enum", parentSchema, false)
			return typeDeclaration
		}

		//validateFunc := generator.validationFuncFromRules("body", name, nil)
		generator.typee.fillValueType(typeDeclaration, "", name, parentSchema, true)

		//return typeDeclaration.Add(jen.Line(), validateFunc)
		return typeDeclaration
	}

	// Rules of the optional properties first, then of the required ones, each
	// in name order.
	var fieldValidationRules, shadows, xmlShadows, required, jsonRequired, trims []jen.Code
	var defaults decodeDefaults
	var writeOnly []string
	var empty, fill []zeroField
	fields := generator.typeProperties(name, parentSchema.Value)
	if x := parentSchema.Value.XML; generator.typee.xml && x != nil && x.Name != "" {
		// The root element of the type, and the check of its name. The
		// decoding twin has its own: encoding/xml panics on the one of the
		// unexported embedded type.
		xmlName := func() jen.Code {
			return jen.Id("XMLName").Qual("encoding/xml", "Name").Tag(map[string]string{"json": "-", "xml": x.Name})
		}
		fields = append([]jen.Code{xmlName()}, fields...)
		shadows = append(shadows, xmlName())
		xmlShadows = append(xmlShadows, xmlName())
	}

	if generator.typed() && generator.typee.xml && slices.ContainsFunc(slices.Collect(maps.Values(parentSchema.Value.Properties)), xmlAttribute) {
		required = append(required, jen.Qual(oasPkg, "Attrs").Call(jen.Id("start")))
	}

	componentStruct := typeDeclaration.Struct(fields...)
	for _, isRequired := range []bool{false, true} {
		for _, property := range slices.Sorted(maps.Keys(parentSchema.Value.Properties)) {
			if slices.Contains(parentSchema.Value.Required, property) != isRequired {
				continue
			}

			schema := parentSchema.Value.Properties[property]
			field := title(generator.normalizer.normalize(property))
			pointer := generator.typee.getXGoPointer(schema.Value)
			// The decoder and Validate read requests only. A readOnly
			// property is required in responses only, so a request may
			// leave it off; its field stays, so a response always has it.
			mustSend := isRequired && !(generator.typed() && view(schema.Value).ReadOnly)
			// A nil pointer is null, which a nullable property may be.
			mustSet := mustSend && !(schema.Value.Nullable && pointer)
			if rule := generator.fieldValidationRuleFromSchema("body", field, schema, mustSet); rule != nil {
				fieldValidationRules = append(fieldValidationRules, jen.Line().Add(rule))
			}

			if generator.getXGoStringTrimmable(schema) {
				at := jen.Op("&").Id("body").Dot(field)
				if pointer {
					at = jen.Id("body").Dot(field)
				}

				trims = append(trims, jen.Qual(oasPkg, "Trim").Call(at))
			}

			switch {
			case generator.typed() && view(schema.Value).WriteOnly:
				writeOnly = append(writeOnly, field)
			case isRequired && generator.fillsNil(schema.Value):
				fill = append(fill, zeroField{field: field, typ: generator.propertyValueType(name, property, schema)})
			}

			if omit := generator.typee.xmlOmit(schema, !isRequired); omit != "" {
				empty = append(empty, zeroField{field: field, typ: generator.propertyValueType(name, property, schema), tag: xmlTag(schema.Value, property) + ",omitempty", empty: omit == "empty"})
			}

			if !isRequired {
				// A bad default stops generation in Check.
				value, _ := generator.propertyDefault(schema, func() *jen.Statement {
					return generator.propertyValueType(name, property, schema)
				})
				defaults.add(name, field, property, schema, value, pointer)
			}

			// encoding/xml keeps the last of a repeated element. Without
			// -compat the XML twin reads an element that is not a list into
			// a list, and Once fails a repeat.
			once := generator.typed() && generator.typee.xml && !xmlAttribute(schema) && !isSchemaType(view(schema.Value).Type, "array")
			at := jen.Id("value").Dot(plainName(name)).Dot(field)
			if once {
				missing := jen.Nil()
				if mustSend {
					missing = jen.Id(generator.errVar(property + " is required"))
				}

				list := jen.Id(field).Index()
				generator.typee.fillGoType(list, name, generator.propertyTypeName(name, property, schema), schema, false, false)
				xmlShadows = append(xmlShadows, list.Tag(map[string]string{"xml": xmlTag(schema.Value, property)}))
				required = append(required, jen.Qual(oasPkg, "Once").Call(jen.Id("value").Dot(field), jen.Op("&").Add(at), jen.Lit(property), missing))
			}

			if !mustSend {
				continue
			}

			missing := jen.Id(generator.errVar(property + " is required"))
			var check jen.Code
			if pointer {
				// The field is a pointer already: nil is not set.
				check = jen.Qual(oasPkg, "Given").Call(at, missing)
			} else {
				shadows = append(shadows, generator.propertyField(name, property, schema, true, false))
				if !once {
					xmlShadows = append(xmlShadows, generator.propertyField(name, property, schema, true, false))
				}

				check = jen.Qual(oasPkg, "Take").Call(jen.Id("value").Dot(field), jen.Op("&").Add(at), missing)
			}

			if !once {
				required = append(required, check)
			}

			if !schema.Value.Nullable {
				jsonRequired = append(jsonRequired, check)
				continue
			}

			// JSON null is a value of a nullable property: the key is
			// enough. XML has no null.
			decoded := jen.Id("value").Dot(field)
			if pointer {
				decoded = at
			}

			missing = jen.Qual(oasPkg, "GivenOrNull").Call(decoded, jen.Id("data"), jen.Lit(property), missing)
			if pointer {
				jsonRequired = append(jsonRequired, missing)
				continue
			}

			jsonRequired = append(jsonRequired, jen.Qual(oasPkg, "Take").Call(jen.Id("value").Dot(field), jen.Op("&").Add(at), missing))
		}
	}

	keys := generator.keysCheck(parentSchema.Value)
	if keys != nil {
		jsonRequired = append([]jen.Code{keys}, jsonRequired...)
	}

	code := jen.Add(componentStruct).Line().Line()
	// With nothing to check, trim or default while decoding, encoding/json
	// does it all.
	if len(required) > 0 || len(trims) > 0 || len(defaults) > 0 || keys != nil {
		code.Add(generator.unmarshalFunc(name, shadows, defaults, jsonRequired, trims, false)).Line().Line()
	}

	if generator.typee.xml && (len(required) > 0 || len(trims) > 0 || len(defaults) > 0) {
		code.Add(generator.unmarshalFunc(name, xmlShadows, defaults, required, trims, true)).Line().Line()
	}

	if len(writeOnly)+len(fill) > 0 {
		code.Add(marshalFunc(name, writeOnly, fill, nil, nil)).Line().Line()
	}

	if generator.typee.xml && len(writeOnly)+len(empty) > 0 {
		code.Add(marshalFunc(name, writeOnly, nil, empty, cmp.Or(parentSchema.Value.XML, &openapi3.XML{}))).Line().Line()
	}

	return code.Add(generator.validationFuncFromRules("body", name, fieldValidationRules, parentSchema.Value))
}

// keysCheck is the check of the keys of a JSON object of s, or nil:
// additionalProperties false allows no key but the properties, and
// minProperties and maxProperties count the keys sent. encoding/json
// decodes a struct by its fields and drops the other keys, and it takes a
// key in any case for a property, so a key such as "TITLE" fails. v1 did
// not check them, so -compat does not either.
func (generator *Generator) keysCheck(s *openapi3.Schema) jen.Code {
	closed := closedMap(s)
	if !generator.typed() || !closed && len(s.Properties) == 0 && s.MinProps == 0 && s.MaxProps == nil {
		return nil
	}

	// No body has 2^31 keys, and the literal fits an int of any platform.
	most := -1
	if s.MaxProps != nil {
		most = int(min(*s.MaxProps, math.MaxInt32))
	}

	args := []jen.Code{jen.Id("data"), jen.Lit(int(min(s.MinProps, math.MaxInt32))), jen.Lit(most), jen.Lit(closed)}
	for _, name := range sortedMapKeys(s.Properties) {
		args = append(args, jen.Lit(name))
	}

	return jen.Qual(oasPkg, "Keys").Call(args...)
}

// zeroField is a field whose xml tag says omitempty, but whose zero value
// encoding/xml writes even then, see xmlOmit. empty leaves out an empty
// list, else a zero value is left out.
type zeroField struct {
	field string
	typ   jen.Code
	tag   string
	empty bool
}

// marshalFunc is the MarshalJSON, or with the xml of the schema the
// MarshalXML, of a schema type with writeOnly properties, or with required
// fields to fill. The generated code writes responses only, and a response
// does not send a writeOnly property, so they go out as their zero, which
// their tags leave off. A nil field of fill goes out empty, not as null. In
// XML, a zero field of empty is not written: a pointer that stays nil
// shadows it.
func marshalFunc(name string, writeOnly []string, fill []zeroField, empty []zeroField, xml *openapi3.XML) jen.Code {
	plain := plainName(name)
	body := []jen.Code{jen.Type().Id(plain).Id(name)}
	if len(writeOnly) > 0 {
		body = append(body, jen.Var().Id("zero").Id(name))
	}

	for _, field := range writeOnly {
		body = append(body, jen.Id("body").Dot(field).Op("=").Id("zero").Dot(field))
	}

	for _, f := range fill {
		at := jen.Id("body").Dot(f.field)
		body = append(body, jen.If(at.Clone().Op("==").Nil()).Block(at.Clone().Op("=").Add(f.typ).Values()), jen.Line())
	}

	value := jen.Id(plain).Call(jen.Id("body"))
	if len(empty) > 0 {
		fields := []jen.Code{jen.Id(plain)}
		for _, f := range empty {
			fields = append(fields, jen.Id(f.field).Op("*").Add(f.typ).Tag(map[string]string{"xml": f.tag}))
		}

		body = append(body, jen.Type().Id("written").Struct(fields...), jen.Id("value").Op(":=").Id("written").Values(jen.Dict{jen.Id(plain): value}))
		for _, f := range empty {
			set := jen.Op("!").Qual("reflect", "ValueOf").Call(jen.Id("body").Dot(f.field)).Dot("IsZero").Call()
			if f.empty {
				set = jen.Len(jen.Id("body").Dot(f.field)).Op(">").Lit(0)
			}

			body = append(body, jen.If(set).Block(jen.Id("value").Dot(f.field).Op("=").Op("&").Id("body").Dot(f.field)), jen.Line())
		}

		value = jen.Id("value")
	}

	if xml != nil {
		// encoding/xml names the root of a Marshaler after its Go type,
		// not after the tag of its XMLName.
		if xml.Name != "" {
			body = append(body, jen.Id("start").Dot("Name").Op("=").Qual("encoding/xml", "Name").Values(jen.Dict{jen.Id("Local"): jen.Lit(xml.Name)}))
		}

		return jen.Func().Params(jen.Id("body").Id(name)).Id("MarshalXML").
			Params(jen.Id("e").Op("*").Qual("encoding/xml", "Encoder"), jen.Id("start").Qual("encoding/xml", "StartElement")).Error().
			Block(append(body, jen.Line().Return(jen.Id("e").Dot("EncodeElement").Call(value, jen.Id("start"))))...)
	}

	return jen.Func().Params(jen.Id("body").Id(name)).Id("MarshalJSON").Params().Params(jen.Index().Byte(), jen.Error()).
		Block(append(body, jen.Line().Return(jen.Qual("encoding/json", "Marshal").Call(value)))...)
}

// fillsNil: a required list, map or bytes property that is not nullable
// goes out as [], {} or "" when its field is nil, as null is not a value of
// it. v1 sent null.
func (generator *Generator) fillsNil(s *openapi3.Schema) bool {
	switch {
	case !generator.typed() || s.Nullable || generator.typee.getXGoPointer(s) || generator.typee.hasXGoType(s):
		return false
	case isSchemaType(s.Type, "array"):
		return true
	case isSchemaType(s.Type, "object"):
		return len(s.Properties) == 0 && (openMap(s) || generator.typee.anyObject(s))
	default:
		return isSchemaType(s.Type, "string") && s.Format == "byte"
	}
}

// unmarshalFunc is the UnmarshalJSON, or with xml the UnmarshalXML, of a
// schema type with required or trimmed properties, defaults or a check of
// its keys. One pass decodes all
// properties: pointers to the required ones shadow their fields of the
// embedded plain type, and oas.Take takes each one or gives its error. The
// first error in the order of required wins, and the body does not change
// on an error. The decoded type has the name of the v1 helper type, so
// decoding errors read the same.
func (generator *Generator) unmarshalFunc(name string, shadows []jen.Code, defaults decodeDefaults, required []jen.Code, trims []jen.Code, xml bool) jen.Code {
	plain, twin := plainName(name), generator.normalizer.decapitalize(name)
	decode := jen.Qual("encoding/json", "Unmarshal").Call(jen.Id("data"), jen.Op("&").Id("value"))
	method, params := "UnmarshalJSON", []jen.Code{jen.Id("data").Index().Byte()}
	if xml {
		decode = jen.Id("d").Dot("DecodeElement").Call(jen.Op("&").Id("value"), jen.Op("&").Id("start"))
		method, params = "UnmarshalXML", []jen.Code{jen.Id("d").Op("*").Qual("encoding/xml", "Decoder"), jen.Id("start").Qual("encoding/xml", "StartElement")}
	}

	before, after, read := defaults.code(xml)
	body := []jen.Code{
		jen.Type().Id(plain).Id(name),
		jen.Type().Id(twin).Struct(slices.Concat([]jen.Code{jen.Id(plain)}, shadows, read)...).Line(),
		jen.Var().Id("value").Id(twin),
	}
	body = append(body, before...)
	body = append(body, jen.If(jen.Err().Op(":=").Add(decode), jen.Err().Op("!=").Nil()).Block(jen.Return(jen.Err())).Line())
	switch len(required) {
	case 0:
	case 1:
		body = append(body, jen.If(jen.Err().Op(":=").Add(required[0]), jen.Err().Op("!=").Nil()).Block(jen.Return(jen.Err())).Line())
	default:
		var args []jen.Code
		for _, r := range required {
			args = append(args, jen.Line().Add(r))
		}

		body = append(body, jen.If(jen.Err().Op(":=").Qual("cmp", "Or").Call(append(args, jen.Line())...), jen.Err().Op("!=").Nil()).Block(jen.Return(jen.Err())).Line())
	}

	body = append(body, after...)
	body = append(body, jen.Op("*").Id("body").Op("=").Id(name).Call(jen.Id("value").Dot(plain)))
	body = append(body, trims...)

	return jen.Func().Params(jen.Id("body").Op("*").Id(name)).Id(method).Params(params...).Error().Block(
		append(body, jen.Line().Return(jen.Nil()))...)
}

func (generator *Generator) typeProperties(typeName string, schema *openapi3.Schema) (parameters []jen.Code) {
	for _, originName := range slices.Sorted(maps.Keys(schema.Properties)) {
		optional := !slices.Contains(schema.Required, originName)
		parameters = append(parameters, generator.propertyField(typeName, originName, schema.Properties[originName], false, optional))
	}

	return
}

// propertyField is the field of a property in the type typeName; asPointer
// makes it a pointer, and an optional property may leave its zero off the
// wire, see fillTags.
func (generator *Generator) propertyField(typeName string, originName string, schemaRef *openapi3.SchemaRef, asPointer bool, optional bool) jen.Code {
	parameter := jen.Id(generator.normalizer.normalize(originName))
	generator.typee.fillGoType(parameter, typeName, generator.propertyTypeName(typeName, originName, schemaRef), schemaRef, asPointer, false)
	generator.typee.fillTags(parameter, schemaRef, originName, optional)

	return parameter
}

// propertyValueType is the Go type of a property field without the pointer
// of x-go-pointer.
func (generator *Generator) propertyValueType(typeName string, originName string, schemaRef *openapi3.SchemaRef) *jen.Statement {
	typ := jen.Null()
	generator.typee.fillValueType(typ, typeName, generator.propertyTypeName(typeName, originName, schemaRef), schemaRef, false)

	return typ
}

// propertyTypeName is the name of the type of a property: its enum type
// has the name of its $ref, or one of its own.
func (generator *Generator) propertyTypeName(typeName string, originName string, schemaRef *openapi3.SchemaRef) string {
	name := generator.normalizer.normalize(originName)
	switch {
	case len(schemaRef.Value.Enum) == 0:
		return name
	case schemaRef.Ref != "":
		return generator.normalizer.extractNameFromRef(schemaRef.Ref)
	}

	return title(typeName) + title(name) + "Enum"
}

// plainName is the local copy of the type name without its methods. It is
// "plain" unless the helper type of v1 has that name.
func plainName(name string) string {
	if name == "Plain" {
		return "plainFields"
	}

	return "plain"
}

func (generator *Generator) enums(swagger *openapi3.T) jen.Code {
	var pathsResult []jen.Code

	// Sort paths to ensure deterministic path enum generation order
	var pathNames []string
	for pathName := range swagger.Paths.Map() {
		pathNames = append(pathNames, pathName)
	}
	slices.Sort(pathNames)

	for _, path := range pathNames {
		pathItem := swagger.Paths.Value(path)

		// Sort operations to ensure deterministic operation enum generation order
		var operationMethods []string
		for method := range pathItem.Operations() {
			operationMethods = append(operationMethods, method)
		}
		slices.Sort(operationMethods)

		for _, method := range operationMethods {
			operation := pathItem.Operations()[method]
			name := generator.normalizer.normalizeOperationName(path, method)

			for _, p := range operation.Parameters {
				if p.Value.Schema.Ref == "" && len(p.Value.Schema.Value.Enum) > 0 {
					pathsResult = append(pathsResult, generator.enumFromSchema(generator.paramTypeName(name, p.Value), p.Value.Schema))
				}
			}
		}
	}

	// The enums of the properties of a body written in place, under the
	// name of the body type. A body that is an enum is declared by
	// components().
	for _, b := range generator.inlineBodies(swagger) {
		if b.ref == nil || b.ref.Ref != "" || b.ref.Value == nil {
			continue
		}

		if enums := generator.propertyEnums(b.name, b.ref.Value); enums != nil {
			pathsResult = append(pathsResult, enums)
		}
	}

	var componentsResult []jen.Code

	// Sort schema names to ensure deterministic component enum generation order
	var schemaNames []string
	for schemaName := range swagger.Components.Schemas {
		schemaNames = append(schemaNames, schemaName)
	}
	slices.Sort(schemaNames)

	for _, schemaName := range schemaNames {
		schema := swagger.Components.Schemas[schemaName]
		namePrefix := generator.normalizer.normalize(schemaName)

		if len(schema.Value.Enum) > 0 {
			componentsResult = append(componentsResult, generator.enumFromSchema(namePrefix, schema))
			continue
		}

		if enums := generator.propertyEnums(namePrefix, schema.Value); enums != nil {
			componentsResult = append(componentsResult, enums)
		}
	}

	return jen.Null().Add(generator.normalizer.lineAfterEachElement(pathsResult...)...).Add(generator.normalizer.lineAfterEachElement(componentsResult...)...)
}

// propertyEnums are the enum types of the properties of the type prefix;
// nil when there are none.
func (generator *Generator) propertyEnums(prefix string, schema *openapi3.Schema) jen.Code {
	var result []jen.Code
	for _, propName := range sortedMapKeys(schema.Properties) {
		propSchema := schema.Properties[propName]
		if len(propSchema.Value.Enum) == 0 {
			continue
		}

		enumName := generator.normalizer.normalize(prefix + generator.normalizer.normalize(title(propName)) + "Enum")
		result = append(result, generator.enumFromSchema(enumName, propSchema))
	}

	if len(result) == 0 {
		return nil
	}

	return jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(result...)...)
}

func (generator *Generator) specCode(swagger *openapi3.T) jen.Code {
	defer generator.asWritten()()

	specJson, err := json.Marshal(swagger)
	if err != nil {
		panic(err)
	}

	minifiedJson, err := minify.JSON(string(specJson))
	if err != nil {
		panic(err)
	}

	doc := jen.Null()
	if generator.typed() {
		doc = jen.Comment("Spec serves the spec as it is written, with the x-go-* keys that name the").Line().
			Comment("Go packages of the service.").Line().
			Comment("").Line().
			Comment("Deprecated: serve SpecFor to the readers of the spec.").Line()
	}

	return jen.Var().Id("spec").Op("=").Index().Id("byte").Call(jen.Lit(minifiedJson)).
		Line().Line().
		Add(doc).
		Func().Id("Spec").Params(
		jen.Id("w").Qual("net/http",
			"ResponseWriter"),
		jen.Id("_").Op("*").Qual("net/http",
			"Request")).Block(
		jen.Id("w").Dot("Header").Call().Dot("Add").Call(jen.Lit("Content-Type"),
			jen.Lit("application/json")),
		jen.Id("w").Dot("Write").Call(jen.Id("spec"))).
		Add(generator.specForCode(swagger))
}

// shouldUseExternalTypeAlias determines if an enum schema should use a type alias to an external type
func (generator *Generator) shouldUseExternalTypeAlias(schema *openapi3.Schema) bool {
	// Check if schema has x-go-type extension (explicit external type mapping)
	if generator.typee.hasXGoType(schema) {
		return true
	}

	// Check for well-known formats that map to external types
	if isSchemaType(schema.Type, "string") && schema.Format != "" {
		switch schema.Format {
		case "iso3166-alpha-2", "iso3166-alpha-3", "iso4217-currency-code":
			return true
		}
	}

	return false
}

// generateExternalTypeAlias generates a type alias to an external type
func (generator *Generator) generateExternalTypeAlias(name string, schema *openapi3.SchemaRef) jen.Code {
	if schema == nil || schema.Value == nil {
		return jen.Null()
	}

	v := schema.Value
	typeAlias := jen.Type().Id(name).Op("=")

	// Check if there's an explicit x-go-type mapping
	if pkg, typeName, ok := generator.typee.getXGoType(v); ok {
		if pkg == "" {
			typeAlias.Id(typeName)
		} else {
			typeAlias.Qual(pkg, typeName)
		}
		return typeAlias
	}

	// Handle well-known formats
	if isSchemaType(v.Type, "string") && v.Format != "" {
		switch v.Format {
		case "iso3166-alpha-2":
			typeAlias.Qual("github.com/mikekonan/go-types/v2/country", "Alpha2Code")
		case "iso3166-alpha-3":
			typeAlias.Qual("github.com/mikekonan/go-types/v2/country", "Alpha3Code")
		case "iso4217-currency-code":
			typeAlias.Qual("github.com/mikekonan/go-types/v2/currency", "Code")
		default:
			// Fallback to string if format is unknown
			typeAlias.String()
		}
		return typeAlias
	}

	// Fallback - shouldn't reach here if shouldUseExternalTypeAlias returned true
	typeAlias.String()
	return typeAlias
}

// trimPackagePath is the package name: the name of the directory.
func (generator *Generator) trimPackagePath(from string) string {
	return filepath.Base(from)
}

// zeroInvalid tells whether v rejects the zero value of its Go type, so a
// zero is never a value the service means to send. An object rejects its
// zero when a required property does.
func zeroInvalid(v *openapi3.Schema) bool {
	return zeroInvalidAt(v, 0)
}

// zeroInvalidAt: depth stops a schema that requires itself.
func zeroInvalidAt(v *openapi3.Schema, depth int) bool {
	switch {
	case len(v.Enum) > 0:
		return !slices.Contains(v.Enum, any(""))
	case isSchemaType(v.Type, "string"):
		// The zero of uuid.UUID goes out as a full UUID of zeros.
		return v.Format != "uuid" && (v.MinLength > 0 || slices.Contains(checkedFormats, v.Format) || !matchesEmpty(cmp.Or(getXGoRegexFromSchema(v), v.Pattern)))
	case isSchemaType(v.Type, "array"):
		return v.MinItems > 0
	case isSchemaType(v.Type, "object"):
		return depth < 8 && slices.ContainsFunc(v.Required, func(name string) bool {
			p := v.Properties[name]

			return p != nil && p.Value != nil && p.Value.Extensions[goType] == nil && zeroInvalidAt(p.Value, depth+1)
		})
	default:
		return excludesZero(v)
	}
}

// matchesEmpty: "" matches the expression, or there is none. An expression
// that Go cannot compile stops generation elsewhere.
func matchesEmpty(expr string) bool {
	re, err := regexp.Compile(expr)

	return err != nil || re.MatchString("")
}

// excludesZero tells whether the numeric bounds of v reject zero.
func excludesZero(v *openapi3.Schema) bool {
	low := v.Min != nil && (*v.Min > 0 || *v.Min == 0 && v.ExclusiveMin.IsTrue())
	high := v.Max != nil && (*v.Max < 0 || *v.Max == 0 && v.ExclusiveMax.IsTrue())

	return low || high
}
