package generator

import (
	"encoding/json"
	"fmt"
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

	// optimize code generator for regexp
	useRegex map[string]string

	// errVars dedupes runtime error messages of components_gen.go into
	// package-level vars so each unique message allocates once, not per call.
	errVars map[string]string

	// declared maps each top-level name of routes_gen.go to the part of the
	// spec it came from, to report collisions.
	declared map[string]string
	// parseHelpers are the go-types packages whose parse helper is used.
	parseHelpers map[string]bool
	// inputs are the security schemes in use without -compat, by spec key.
	inputs map[string]*schemeInput
	// steps are the steps of x-go-steps that operations use, by name.
	steps map[string]*stepDecl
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

func NewNormalizer() *Normalizer { return &Normalizer{} }

func NewType(normalizer *Normalizer, config *configurator.Config) *Type {
	return &Type{normalizer: normalizer, config: config}
}

// inlineResponseBodyTypeName builds the Go identifier for an inline response
// body schema. The status code MUST be part of the name: an operation can
// legally declare different inline schemas under the same content-type for
// different status codes (e.g. 200/application/json and 400/application/json),
// and dropping the status would silently coalesce them in components_gen.go.
// All three callers — components(), builders(), genericResponseBodyTypeName()
// — share this helper so the emitted struct and the type referenced from the
// service signature always agree.
func (generator *Generator) inlineResponseBodyTypeName(operationName, statusCode, contentType string) string {
	return operationName + statusCode + strings.Title(generator.normalizer.normalize(contentType))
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

// mustParseStatusCode panics on a non-integer status; the spec guarantees
// "100".."599" here and we'd rather fail loudly than emit 0.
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

func (generator *Generator) Generate(swagger *openapi3.T) *Result {
	componentsAdditionalVars, parametersAdditionalVars := generator.additionalConstants(swagger)

	// Generate the body first so errVar registrations are complete before
	// errVarsBlock emits the var declarations.
	componentsBody := generator.components(swagger)
	routesBody := generator.routes(swagger)

	componentsCode := jen.Null().
		Add(componentsAdditionalVars).
		Add(generator.errVarsBlock()).
		Add(componentsBody)
	routerCode := jen.Null().
		Add(parametersAdditionalVars...).Line().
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
	}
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

// variableForRegex declares the compiled regex of schema once per file. A
// regex keeps one name everywhere; declared tells whether this file already
// has it, so routes in another package than components get their own copy.
func (generator *Generator) variableForRegex(name string, schema *openapi3.SchemaRef, declared map[string]bool) jen.Code {
	for schema != nil && schema.Value != nil && isSchemaType(schema.Value.Type, "array") && schema.Value.Items != nil {
		schema = schema.Value.Items
	}

	if schema == nil || schema.Value == nil {
		return jen.Null()
	}

	hasGoRegexExtension := len(schema.Value.Extensions) > 0 && schema.Value.Extensions[goRegex] != nil

	if !hasGoRegexExtension || !isSchemaType(schema.Value.Type, "string") {
		return jen.Null()
	}

	regex := parseExtensionString(schema.Value.Extensions[goRegex])

	if generator.useRegex == nil {
		generator.useRegex = map[string]string{}
	}

	varName, ok := generator.useRegex[regex]
	if !ok {
		varName = generator.normalizer.decapitalize(name) + "Regex"
		generator.useRegex[regex] = varName
	}

	if declared[regex] {
		return jen.Empty()
	}

	declared[regex] = true

	return jen.Var().
		Id(varName).
		Op("=").
		Qual("regexp", "MustCompile").
		Call(jen.Lit(regex)).
		Line()
}

// sharedPackage reports whether components and routes are one Go package.
func (generator *Generator) sharedPackage() bool {
	return generator.config.ComponentsPath == generator.config.Path && generator.config.ComponentsPackage == generator.config.Package
}

func (generator *Generator) additionalConstants(swagger *openapi3.T) (jen.Code, []jen.Code) {
	var constantsComponentsCode []jen.Code
	componentsDeclared := map[string]bool{}
	routesDeclared := componentsDeclared
	if !generator.sharedPackage() {
		routesDeclared = map[string]bool{}
	}

	// Sort schema names to ensure deterministic constants generation order
	var schemaNames []string
	for schemaName := range swagger.Components.Schemas {
		schemaNames = append(schemaNames, schemaName)
	}
	slices.Sort(schemaNames)

	for _, schemaName := range schemaNames {
		schema := swagger.Components.Schemas[schemaName]

		// Sort property names to ensure deterministic property constants generation order
		var propNames []string
		for propName := range schema.Value.Properties {
			propNames = append(propNames, propName)
		}
		slices.Sort(propNames)

		for _, propName := range propNames {
			propSchema := schema.Value.Properties[propName]
			name := generator.normalizer.normalize(strings.Title(propName))
			constantsComponentsCode = append(constantsComponentsCode, generator.variableForRegex(name, propSchema, componentsDeclared))
		}
	}

	var componentsPathsCode []jen.Code

	// Sort paths to ensure deterministic path constants generation order
	var pathNames []string
	for pathName := range swagger.Paths.Map() {
		pathNames = append(pathNames, pathName)
	}
	slices.Sort(pathNames)

	for _, pathName := range pathNames {
		pathItem := swagger.Paths.Value(pathName)

		// Sort operations to ensure deterministic operation constants generation order
		var operationMethods []string
		for method := range pathItem.Operations() {
			operationMethods = append(operationMethods, method)
		}
		slices.Sort(operationMethods)

		for _, method := range operationMethods {
			operation := pathItem.Operations()[method]
			if operation.RequestBody == nil || len(operation.RequestBody.Value.Content) == 0 {
				continue
			}

			// Check if any content has inline schema (no ref)
			hasInlineSchema := false
			for _, mediaType := range operation.RequestBody.Value.Content {
				if mediaType.Schema.Ref == "" {
					hasInlineSchema = true
					break
				}
			}

			if !hasInlineSchema {
				continue
			}

			name := generator.normalizer.normalizeOperationName(pathName, method)
			name = generator.normalizer.decapitalize(name)

			// Sort content types to ensure deterministic content constants generation order
			var contentTypes []string
			for contentType := range operation.RequestBody.Value.Content {
				contentTypes = append(contentTypes, contentType)
			}
			slices.Sort(contentTypes)

			for _, contentType := range contentTypes {
				meType := operation.RequestBody.Value.Content[contentType]

				// Sort property names to ensure deterministic property constants generation order
				var propNames []string
				for propName := range meType.Schema.Value.Properties {
					propNames = append(propNames, propName)
				}
				slices.Sort(propNames)

				for _, propName := range propNames {
					propSchema := meType.Schema.Value.Properties[propName]
					name := generator.normalizer.normalize(strings.Title(propName))
					componentsPathsCode = append(componentsPathsCode, generator.variableForRegex(name, propSchema, componentsDeclared))
				}
			}
		}
	}

	componentsCode := jen.Null().
		Add(constantsComponentsCode...).
		Line().
		Add(componentsPathsCode...).
		Line()

	var parametersCode []jen.Code

	// Sort paths to ensure deterministic parameter constants generation order
	var pathNames2 []string
	for pathName := range swagger.Paths.Map() {
		pathNames2 = append(pathNames2, pathName)
	}
	slices.Sort(pathNames2)

	for _, pathName := range pathNames2 {
		pathItem := swagger.Paths.Value(pathName)

		// Sort operations to ensure deterministic operation parameter constants generation order
		var operationMethods2 []string
		for method := range pathItem.Operations() {
			operationMethods2 = append(operationMethods2, method)
		}
		slices.Sort(operationMethods2)

		for _, method := range operationMethods2 {
			operation := pathItem.Operations()[method]
			name := generator.normalizer.normalizeOperationName(pathName, method)
			name = generator.normalizer.decapitalize(name)

			for _, parameter := range operation.Parameters {
				parametersCode = append(parametersCode,
					generator.variableForRegex(generator.normalizer.normalize(strings.Title(parameter.Value.Name)), parameter.Value.Schema, routesDeclared))
			}
		}
	}

	return componentsCode, parametersCode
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

	var result []jen.Code
	result = append(result, jen.Type().Id(generator.normalizer.normalize(name)).String())

	enumValues := make([]jen.Code, 0, len(schema.Value.Enum))
	enumSwitchCases := make([]jen.Code, 0, len(schema.Value.Enum))
	for _, raw := range schema.Value.Enum {
		value := raw.(string)
		valName := name + generator.normalizer.normalize(strings.Title(value))
		enumValues = append(enumValues, jen.Var().Id(valName).Id(name).Op("=").Lit(value))
		enumSwitchCases = append(enumSwitchCases, jen.Id(valName))
	}

	result = append(result, enumValues...)

	result = append(result, jen.Func().Params(
		jen.Id("enum").Id(name)).Id("Check").Params().Params(
		jen.Id("error")).Block(
		jen.Switch(jen.Id("enum")).Block(
			jen.Case(enumSwitchCases...).Block(
				jen.Line().Return().Id("nil"))),
		jen.Line().Return().Id(generator.errVar(fmt.Sprintf("invalid %s enum value", name))),
	).Add(jen.Line()))

	result = append(result, jen.Func().Params(
		jen.Id("enum").Op("*").Id(name)).Id("UnmarshalJSON").Params(
		jen.Id("data").Index().Id("byte")).Params(
		jen.Id("error")).Block(
		jen.Var().Id("strValue").Id("string"),
		jen.If(jen.Id("err").Op(":=").Qual("encoding/json",
			"Unmarshal").Call(jen.Id("data"),
			jen.Op("&").Id("strValue")),
			jen.Id("err").Op("!=").Id("nil")).Block(
			jen.Line().Return().Id("err")),
		jen.Id("enumValue").Op(":=").Id(name).Call(jen.Id("strValue")),
		jen.If(jen.Id("err").Op(":=").Id("enumValue").Dot("Check").Call(),
			jen.Id("err").Op("!=").Id("nil")).Block(
			jen.Line().Return().Id("err")),
		jen.Op("*").Id("enum").Op("=").Id("enumValue"),
		jen.Line().Return().Id("nil"),
	))

	result = generator.normalizer.lineAfterEachElement(result...)

	return jen.Null().Add(result...).Add(jen.Line())
}

func (generator *Generator) getXGoRegex(schema *openapi3.SchemaRef) string {
	return getXGoRegexFromSchema(schema.Value)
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
	var fieldRule jen.Code
	v := schema.Value

	if generator.typee.getXGoSkipValidation(v) {
		return fieldRule
	}

	if isSchemaType(v.Type, "string") {
		regex := getXGoRegexFromSchema(v)
		hasLengthRule := v.MaxLength != nil || v.MinLength > 0
		if hasLengthRule || regex != "" {
			var maxLength uint64
			if v.MaxLength != nil {
				maxLength = *v.MaxLength
			}
			params := []jen.Code{jen.Op("&").Id(receiverName).Dot(propertyName)}
			if v.MinLength > 0 && required {
				params = append(params, jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Required"))
			} else if !required {
				// Optional fields: skip every subsequent rule when the value is
				// the zero string. ozzo's IsEmpty short-circuit already covers
				// RuneLength and Match individually, but emitting Skip.When
				// makes the intent obvious in the generated code and matches
				// the pre-existing length-only branch's behavior.
				params = append(params, jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Skip").Dot("When").Call(jen.Id(receiverName).Dot(propertyName).Op("==").Lit("")))
			}
			if hasLengthRule {
				params = append(params, jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "RuneLength").Call(jen.Lit(int(v.MinLength)), jen.Lit(int(maxLength))))
			}
			if regex != "" {
				// Regex belongs in Validate(), not UnmarshalJSON: schema
				// validation is a separate concern from JSON parsing. The
				// useRegex map registered the compiled regexp at codegen time,
				// so we just look up the variable and pass it to validation.Match.
				params = append(params, jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Match").Call(jen.Id(generator.useRegex[regex])))
			}
			fieldRule = jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Field").Call(params...)
		}
	} else if isSchemaType(v.Type, "integer") || isSchemaType(v.Type, "number") {
		var rules []jen.Code
		if v.Min != nil {
			min := jen.Lit(*v.Min)
			if isSchemaType(v.Type, "integer") {
				min = jen.Lit(int(*v.Min))
			}
			r := jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Min").Call(min)
			if v.ExclusiveMin {
				r.Dot("Exclusive").Call()
			}
			rules = append(rules, r)
		}
		if v.Max != nil {
			max := jen.Lit(*v.Max)
			if isSchemaType(v.Type, "integer") {
				max = jen.Lit(int(*v.Max))
			}
			r := jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Max").Call(max)
			if v.ExclusiveMax {
				r.Dot("Exclusive").Call()
			}
			rules = append(rules, r)
		}
		// ozzo skips zero in Min and Max. A required value is always set, so
		// Required makes a zero that the bounds exclude fail. An optional
		// value without x-go-pointer cannot tell zero from absent, so a zero
		// there still passes.
		if required && !generator.config.Compat && excludesZero(v) {
			rules = append([]jen.Code{jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Required")}, rules...)
		}

		if len(rules) > 0 {
			params := append([]jen.Code{jen.Op("&").Id(receiverName).Dot(propertyName)}, rules...)
			fieldRule = jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Field").Call(params...)
		}
	} else if isSchemaType(v.Type, "array") {
		// Arrays: ozzo's validation.Length checks slice length, but it short-
		// circuits on "empty" values — an empty/nil slice always passes
		// Length(min,max) regardless of min. To enforce minItems on a required
		// array we have to pair Length with validation.Required, which is the
		// rule that actually errors on empty input. Mirror the string handling
		// above so a required field with a positive lower bound rejects [].
		each := generator.eachRule(v.Items)
		if v.MinItems > 0 || v.MaxItems != nil || each != nil {
			params := []jen.Code{jen.Op("&").Id(receiverName).Dot(propertyName)}
			if v.MinItems > 0 && required {
				params = append(params, jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Required"))
			} else if v.MinItems > 0 {
				// Optional array: an absent field (nil slice) passes, but a
				// present-but-empty [] must still respect minItems. Unlike
				// strings, nil and empty are distinguishable for slices, so
				// skip when nil and require non-empty otherwise.
				params = append(params,
					jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Skip").Dot("When").Call(jen.Id(receiverName).Dot(propertyName).Op("==").Nil()),
					jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Required"))
			}
			if v.MinItems > 0 || v.MaxItems != nil {
				var maxItems uint64
				if v.MaxItems != nil {
					maxItems = *v.MaxItems
				}
				params = append(params, jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Length").Call(
					jen.Lit(int(v.MinItems)),
					jen.Lit(int(maxItems)),
				))
			}

			if each != nil {
				params = append(params, each)
			}

			fieldRule = jen.Qual("github.com/go-ozzo/ozzo-validation/v4", "Field").Call(params...)
		}
	}
	return fieldRule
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
	case isSchemaType(v.Type, "string") && len(v.Enum) == 0 && !generator.typee.isCustomType(v):
		if v.MinLength > 0 {
			rules = append(rules, jen.Qual(ozzo, "Required"))
		}

		if v.MinLength > 0 || v.MaxLength != nil {
			var maxLength uint64
			if v.MaxLength != nil {
				maxLength = *v.MaxLength
			}

			rules = append(rules, jen.Qual(ozzo, "RuneLength").Call(jen.Lit(int(v.MinLength)), jen.Lit(int(maxLength))))
		}

		if re := generator.useRegex[getXGoRegexFromSchema(v)]; re != "" {
			rules = append(rules, jen.Qual(ozzo, "Match").Call(jen.Id(re)))
		}
	case isSchemaType(v.Type, "integer") || isSchemaType(v.Type, "number"):
		bound := func(name string, limit float64, exclusive bool) jen.Code {
			lit := jen.Lit(limit)
			if isSchemaType(v.Type, "integer") {
				lit = jen.Lit(int(limit))
			}

			r := jen.Qual(ozzo, name).Call(lit)
			if exclusive {
				r.Dot("Exclusive").Call()
			}

			return r
		}

		if excludesZero(v) {
			rules = append(rules, jen.Qual(ozzo, "Required"))
		}

		if v.Min != nil {
			rules = append(rules, bound("Min", *v.Min, v.ExclusiveMin))
		}

		if v.Max != nil {
			rules = append(rules, bound("Max", *v.Max, v.ExclusiveMax))
		}
	case isSchemaType(v.Type, "array"):
		if v.MinItems > 0 || v.MaxItems != nil {
			var maxItems uint64
			if v.MaxItems != nil {
				maxItems = *v.MaxItems
			}

			rules = append(rules, jen.Qual(ozzo, "Length").Call(jen.Lit(int(v.MinItems)), jen.Lit(int(maxItems))))
		}

		if each := generator.eachRule(v.Items); each != nil {
			rules = append(rules, each)
		}
	}

	return rules
}

func (generator *Generator) componentFromSchema(name string, parentSchema *openapi3.SchemaRef) jen.Code {
	name = generator.normalizer.normalize(name)

	typeDeclaration := jen.Type().Id(name)

	if generator.config.PrioritizeXGoType && generator.typee.hasXGoType(parentSchema.Value) {
		generator.typee.fillGoType(typeDeclaration, "", name, parentSchema, false, true)

		return typeDeclaration
	}

	if len(parentSchema.Value.Properties) == 0 {
		if len(parentSchema.Value.Enum) > 0 {
			generator.typee.fillGoType(typeDeclaration, "", name+"Enum", parentSchema, false, false)
			return typeDeclaration
		}

		//validateFunc := generator.validationFuncFromRules("body", name, nil)
		generator.typee.fillGoType(typeDeclaration, "", name, parentSchema, false, true)

		//return typeDeclaration.Add(jen.Line(), validateFunc)
		return typeDeclaration
	}

	componentStruct := typeDeclaration.Struct(generator.typeProperties(name, parentSchema.Value, false)...)
	helperName := generator.normalizer.decapitalize(name)
	componentHelperStruct := jen.Type().Id(helperName).Struct(generator.typeProperties(helperName, parentSchema.Value, true)...)

	var fieldValidationRules []jen.Code
	var unmarshalNonRequiredAssignments []jen.Code

	// Process non-required properties in deterministic order
	var nonRequiredProps []string
	for propName := range parentSchema.Value.Properties {
		isRequired := slices.Contains(parentSchema.Value.Required, propName)
		if !isRequired {
			nonRequiredProps = append(nonRequiredProps, propName)
		}
	}
	slices.Sort(nonRequiredProps)

	for _, property := range nonRequiredProps {
		schema := parentSchema.Value.Properties[property]
		propertyName := strings.Title(generator.normalizer.normalize(property))

		// Regex validation happens inside Validate() via ozzo's validation.Match
		// (see fieldValidationRuleFromSchema) — UnmarshalJSON only handles
		// presence/absence and JSON well-formedness so a malformed payload and a
		// schema-invalid payload surface through different error paths.
		fvRule := generator.fieldValidationRuleFromSchema("body", propertyName, schema, false)
		if fvRule != nil {
			fieldValidationRules = append(fieldValidationRules, jen.Line().Add(fvRule))
		}

		isTrimmable := generator.getXGoStringTrimmable(schema)
		if isTrimmable {
			unmarshalNonRequiredAssignments = append(unmarshalNonRequiredAssignments,
				jen.Id("body").Dot(propertyName).Op("=").Qual("strings", "TrimSpace").Call(jen.Id("value").Dot(propertyName)).Line())
		} else {
			unmarshalNonRequiredAssignments = append(unmarshalNonRequiredAssignments,
				jen.Id("body").Dot(propertyName).Op("=").Id("value").Dot(propertyName).Line())
		}
	}

	var unmarshalRequiredAssignments []jen.Code

	// Process required properties in deterministic order
	var requiredProps []string
	for _, reqProp := range parentSchema.Value.Required {
		if _, exists := parentSchema.Value.Properties[reqProp]; exists {
			requiredProps = append(requiredProps, reqProp)
		}
	}
	slices.Sort(requiredProps)

	for _, property := range requiredProps {
		schema := parentSchema.Value.Properties[property]
		propertyName := strings.Title(generator.normalizer.normalize(property))

		// Regex validation happens inside Validate() via ozzo's validation.Match
		// (see fieldValidationRuleFromSchema) — UnmarshalJSON only handles
		// presence/absence and JSON well-formedness so a malformed payload and a
		// schema-invalid payload surface through different error paths.
		fvRule := generator.fieldValidationRuleFromSchema("body", propertyName, schema, true)
		if fvRule != nil {
			fieldValidationRules = append(fieldValidationRules, jen.Line().Add(fvRule))
		}

		code := jen.If(jen.Id("value").Dot(propertyName).Op("==").Id("nil")).
			Block(jen.Return().Id(generator.errVar(fmt.Sprintf("%s is required", property)))).
			Line().Line()

		isTrimmable := generator.getXGoStringTrimmable(schema)
		if isTrimmable {
			unmarshalRequiredAssignments = append(unmarshalRequiredAssignments,
				code.Id("body").Dot(propertyName).Op("=").Qual("strings", "TrimSpace").Call(jen.Op("*").Id("value").Dot(propertyName)).Line().Line())
		} else {
			unmarshalRequiredAssignments = append(unmarshalRequiredAssignments,
				code.Id("body").Dot(propertyName).Op("=").Op("*").Id("value").Dot(propertyName).Line().Line())
		}
	}

	unmarshalFunc := jen.Func().Params(
		jen.Id("body").Op("*").Id(name)).Id("UnmarshalJSON").Params(
		jen.Id("data").Index().Id("byte")).Params(
		jen.Id("error")).Block(
		jen.Var().Id("value").Id(helperName),
		jen.If(jen.Id("err").Op(":=").Qual("encoding/json",
			"Unmarshal").Call(jen.Id("data"),
			jen.Op("&").Id("value")),
			jen.Id("err").Op("!=").Id("nil")).Block(
			jen.Return().Id("err")).Line().Line().
			Add(unmarshalNonRequiredAssignments...).Line().Line().
			Add(unmarshalRequiredAssignments...).Line().Line().
			Add(jen.Return().Id("nil"))).Line()

	validateFunc := generator.validationFuncFromRules("body", name, fieldValidationRules, parentSchema.Value)

	return jen.Add(componentHelperStruct).
		Add(jen.Line().Line()).
		Add(componentStruct).
		Add(jen.Line().Line()).
		Add(unmarshalFunc).
		Add(validateFunc)
}

func (generator *Generator) typeProperties(typeName string, schema *openapi3.Schema, pointersForRequired bool) (parameters []jen.Code) {
	// Sort property names to ensure deterministic type property ordering
	var propNames []string
	for propName := range schema.Properties {
		propNames = append(propNames, propName)
	}
	slices.Sort(propNames)

	for _, originName := range propNames {
		schemaRef := schema.Properties[originName]
		name := generator.normalizer.normalize(originName)

		parameter := jen.Id(name)
		if len(schemaRef.Value.Enum) > 0 {
			if schemaRef.Ref != "" {
				name = generator.normalizer.extractNameFromRef(schemaRef.Ref)
			} else {
				name = strings.Title(typeName) + strings.Title(name) + "Enum"
			}
		}

		asPointer := pointersForRequired && slices.Contains(schema.Required, originName)

		generator.typee.fillGoType(parameter, typeName, name, schemaRef, asPointer, false)
		generator.typee.fillJsonTag(parameter, schemaRef, originName)
		parameters = append(parameters, parameter)
	}

	return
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
			var requestBodyResults []jen.Code

			name := generator.normalizer.normalizeOperationName(path, method)

			if operation.RequestBody != nil {
				// Sort content types to ensure deterministic request body enum generation order
				var contentTypes []string
				for contentType := range operation.RequestBody.Value.Content {
					contentTypes = append(contentTypes, contentType)
				}
				slices.Sort(contentTypes)

				for _, contentType := range contentTypes {
					mediaType := operation.RequestBody.Value.Content[contentType]
					schema := mediaType.Schema

					namePrefix := generator.normalizer.normalize(name + generator.normalizer.contentType(contentType))

					if len(schema.Value.Enum) > 0 {
						requestBodyResults = append(requestBodyResults, generator.enumFromSchema(namePrefix+"RequestBodyEnum", schema))
						continue
					}

					var result []jen.Code
					// Sort property names to ensure deterministic enum generation order
					var propNames []string
					for propName, propSchema := range schema.Value.Properties {
						if len(propSchema.Value.Enum) > 0 {
							propNames = append(propNames, propName)
						}
					}
					slices.Sort(propNames)

					for _, propName := range propNames {
						propSchema := schema.Value.Properties[propName]
						enumName := namePrefix + generator.normalizer.normalize(strings.Title(propName)) + "Enum"
						enumName = generator.normalizer.normalize(enumName)
						result = append(result, generator.enumFromSchema(enumName, propSchema))
					}

					if len(result) > 0 {
						requestBodyResults = append(requestBodyResults, jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(result...)...))
					}
				}
			}

			var responseResults []jen.Code
			// Sort response status codes to ensure deterministic response enum generation order
			var statusCodes []string
			for statusCode := range operation.Responses.Map() {
				statusCodes = append(statusCodes, statusCode)
			}
			slices.Sort(statusCodes)

			for _, statusCode := range statusCodes {
				response := operation.Responses.Map()[statusCode]

				// Sort content types to ensure deterministic response content enum generation order
				var contentTypes []string
				for contentType, mediaType := range response.Value.Content {
					if mediaType.Schema.Ref == "" { // only inline schemas
						contentTypes = append(contentTypes, contentType)
					}
				}
				slices.Sort(contentTypes)

				for _, contentType := range contentTypes {
					mediaType := response.Value.Content[contentType]
					schema := mediaType.Schema
					namePrefix := generator.normalizer.normalize(name + generator.normalizer.contentType(contentType))

					if len(schema.Value.Enum) > 0 {
						responseResults = append(responseResults, generator.enumFromSchema(namePrefix+"ResponseBodyEnum", schema))
						continue
					}

					var result []jen.Code
					// Sort property names to ensure deterministic response enum generation order
					var propNames []string
					for propName, propSchema := range schema.Value.Properties {
						if len(propSchema.Value.Enum) > 0 {
							propNames = append(propNames, propName)
						}
					}
					slices.Sort(propNames)

					for _, propName := range propNames {
						propSchema := schema.Value.Properties[propName]
						enumName := namePrefix + generator.normalizer.normalize(strings.Title(propName)) + "Enum"
						enumName = generator.normalizer.normalize(enumName)
						result = append(result, generator.enumFromSchema(enumName, propSchema))
					}

					if len(result) > 0 {
						responseResults = append(responseResults, jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(result...)...))
					}
				}
			}

			var paramResults []jen.Code
			for _, p := range operation.Parameters {
				if p.Value.Schema.Ref == "" && len(p.Value.Schema.Value.Enum) > 0 {
					paramResults = append(paramResults, generator.enumFromSchema(generator.paramTypeName(name, p.Value), p.Value.Schema))
				}
			}

			// Combine request body and response results for this operation
			var operationResults []jen.Code
			operationResults = append(operationResults, responseResults...)
			operationResults = append(operationResults, requestBodyResults...)
			operationResults = append(operationResults, paramResults...)
			pathsResult = append(pathsResult, operationResults...)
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

		var result []jen.Code
		// Sort property names to ensure deterministic component enum generation order
		var propNames []string
		for propName, propSchema := range schema.Value.Properties {
			if len(propSchema.Value.Enum) > 0 {
				propNames = append(propNames, propName)
			}
		}
		slices.Sort(propNames)

		for _, propName := range propNames {
			propSchema := schema.Value.Properties[propName]
			enumName := namePrefix + generator.normalizer.normalize(strings.Title(propName)) + "Enum"
			enumName = generator.normalizer.normalize(enumName)
			result = append(result, generator.enumFromSchema(enumName, propSchema))
		}

		if len(result) > 0 {
			componentsResult = append(componentsResult, jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(result...)...))
		}
	}

	return jen.Null().Add(generator.normalizer.lineAfterEachElement(pathsResult...)...).Add(generator.normalizer.lineAfterEachElement(componentsResult...)...)
}

func (generator *Generator) specCode(swagger *openapi3.T) jen.Code {
	specJson, err := json.Marshal(swagger)
	if err != nil {
		panic(err)
	}

	minifiedJson, err := minify.JSON(string(specJson))
	if err != nil {
		panic(err)
	}

	return jen.Var().Id("spec").Op("=").Index().Id("byte").Call(jen.Lit(minifiedJson)).
		Line().Line().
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

func (generator *Generator) trimPackagePath(from string) string {
	index := strings.LastIndex(from, "/")
	if index < 0 {
		return from
	}

	return from[index+1:]
}

// excludesZero tells whether the numeric bounds of v reject zero.
func excludesZero(v *openapi3.Schema) bool {
	low := v.Min != nil && (*v.Min > 0 || *v.Min == 0 && v.ExclusiveMin)
	high := v.Max != nil && (*v.Max < 0 || *v.Max == 0 && v.ExclusiveMax)

	return low || high
}
