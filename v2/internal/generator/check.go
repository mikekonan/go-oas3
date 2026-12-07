package generator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
)

const (
	xAudience = "x-audience"
	xScopes   = "x-scopes"
)

// ownTypeFormats are the string formats with a Go type that is not a
// string, or that checks the text while decoding.
var ownTypeFormats = []string{"byte", "binary", "uuid", "json", "iso4217-currency-code", "iso3166-alpha-2", "iso3166-alpha-3"}

// pathVar is a {name} of a path template.
var pathVar = regexp.MustCompile(`{([^{}]*)}`)

// audiences are the values of rule #219 of the Zalando RESTful API
// Guidelines.
var audiences = []string{"component-internal", "business-unit-internal", "company-internal", "external-partner", "external-public"}

// Check finds the mistakes of the spec that generation must not pass on to
// the service. Each error names the operation and the rule; nothing is
// generated when there is one. Check also brings the spec to the form that
// Generate reads, so both see the same schemas: empty components when the
// spec has none, and parameter schemas without the allOf around a $ref.
// Generate needs a spec that Check passed.
func (generator *Generator) Check(swagger *openapi3.T) error {
	// kin-openapi keeps a key that it does not know as an extension, so a
	// rule in the wrong place, such as security on a path item, or with a
	// typo was lost without a word, and the operation was open. Validate
	// fails on such a key; a description or a summary beside a $ref is only
	// text. Examples are not read, and the other checks read defaults and
	// patterns themselves. OpenAPI 3.1 reads some keywords of 3.0 in
	// another way, so it stops too.
	if generator.typed() {
		if !strings.HasPrefix(swagger.OpenAPI, "3.0.") {
			return fmt.Errorf("openapi %q: only OpenAPI 3.0 is read", swagger.OpenAPI)
		}

		err := swagger.Validate(context.Background(), openapi3.DisableExamplesValidation(), openapi3.DisableSchemaDefaultsValidation(),
			openapi3.DisableSchemaPatternValidation(), openapi3.AllowExtensionsWithRef(), openapi3.AllowExtraSiblingFields("description", "summary"))
		if err != nil {
			return fmt.Errorf("the spec is not valid OpenAPI: %w", err)
		}
	}

	if swagger.Components == nil {
		swagger.Components = &openapi3.Components{}
	}

	pathParams(swagger)
	ops := generator.operations(swagger)
	// The other checks read the extensions as their types, and the schema
	// of each parameter.
	errs := append(extRules(swagger, ops), generator.paramRules(ops)...)
	var parts map[*openapi3.Schema]bool
	if generator.typed() {
		errs = append(errs, generator.foreignRefs(swagger, ops)...)
		errs = append(errs, siblingRules(swagger, ops)...)
		errs = append(errs, generator.typeRules(swagger, ops)...)
		parts = allOfParts(eachSchema(swagger, ops))
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	if generator.typed() {
		generator.noBody(ops)
	}

	errs = generator.flattenAllOf(swagger, ops)
	if generator.typed() {
		errs = append(errs, generator.requiredRules(swagger, ops, parts)...)
	}

	errs = append(errs, generator.pathRules(ops)...)
	errs = append(errs, generator.contentRules(ops)...)
	errs = append(errs, generator.xmlRules(ops)...)
	errs = append(errs, generator.flattenParamAllOf(ops)...)
	errs = append(errs, generator.paramValueRules(ops)...)
	errs = append(errs, generator.nestTypes(swagger)...)
	generator.breakLoops(swagger)
	errs = append(errs, fieldMarksRules(swagger, ops)...)
	errs = append(errs, generator.telemetryRules(swagger, ops)...)
	errs = append(errs, generator.stepRules(swagger, ops)...)
	errs = append(errs, generator.nameRules(swagger, ops)...)
	errs = append(errs, generator.enumRules(swagger, ops)...)
	errs = append(errs, generator.formatRules(swagger, ops)...)
	errs = append(errs, generator.defaultRules(swagger, ops)...)
	errs = append(errs, generator.choiceRules(ops)...)
	for _, o := range ops {
		if _, err := generator.audience(swagger, swagger.Paths.Value(o.path), o.op); err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", o.method, o.path, err))
		}

		errs = append(errs, generator.statusRules(o)...)
		for _, p := range o.op.Parameters {
			if p.Value != nil && p.Value.In == openapi3.ParameterInCookie {
				errs = append(errs, fmt.Errorf("%s %s: parameter %s: in: cookie is not supported, read the cookie from the raw request", o.method, o.path, p.Value.Name))
			}
		}

		if !generator.typed() {
			if len(swagger.Security) > 0 && o.op.Security == nil {
				errs = append(errs, fmt.Errorf("%s %s: -compat does not apply the security of the spec, as v1 did not, so the operation would be open: "+
					"declare security on the operation, security: [] for an open one, or generate without -compat", o.method, o.path))
			}

			continue
		}

		if err := securityRules(o, swagger.Components.SecuritySchemes); err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", o.method, o.path, err))
		}
	}

	return errors.Join(errs...)
}

// pathParams moves the parameters of a path into each of its operations,
// so the rest of the generator and the served spec read one list. A
// parameter of the operation with the same name and location wins, as
// OpenAPI defines.
func pathParams(swagger *openapi3.T) {
	for _, item := range swagger.Paths.Map() {
		for _, op := range item.Operations() {
			for _, p := range item.Parameters {
				if p.Value != nil && op.Parameters.GetByInAndName(p.Value.In, p.Value.Name) == nil {
					op.Parameters = append(op.Parameters, p)
				}
			}
		}

		item.Parameters = nil
	}
}

// paramRules: a parameter and a response header have a schema. The
// generated code cannot read or write one by its content, such as JSON in
// a query parameter.
func (generator *Generator) paramRules(ops []operation) []error {
	var errs []error
	for _, o := range ops {
		for _, p := range o.op.Parameters {
			if p.Value != nil && (p.Value.Schema == nil || p.Value.Schema.Value == nil) {
				errs = append(errs, fmt.Errorf("%s %s: parameter %s: describe it with schema, content is not supported", o.method, o.path, p.Value.Name))
			}
		}

		if o.op.Responses == nil {
			continue
		}

		for _, status := range sortedMapKeys(o.op.Responses.Map()) {
			resp := o.op.Responses.Value(status)
			if resp == nil || resp.Value == nil {
				continue
			}

			for _, name := range sortedMapKeys(resp.Value.Headers) {
				h := resp.Value.Headers[name]
				switch {
				case h == nil || h.Value == nil, strings.EqualFold(name, "set-cookie"), strings.EqualFold(name, "content-encoding"):
				case h.Value.Schema == nil || h.Value.Schema.Value == nil:
					errs = append(errs, fmt.Errorf("%s %s: response %s: header %s: describe it with schema, content is not supported", o.method, o.path, status, name))
				}
			}
		}
	}

	return errs
}

// pathRules: each {name} of the path is a parameter in: path, once, and
// each such parameter is in the path. The router has no value for a
// parameter that the path lacks, so the request always failed as a bad
// one, and it stops at a name twice; v1 did the same, so these hold with
// -compat. A {name} without a parameter worked in v1, the service read it
// from the raw request, so it stops generation only without -compat.
func (generator *Generator) pathRules(ops []operation) []error {
	var errs []error
	for _, o := range ops {
		names := map[string]bool{}
		for _, m := range pathVar.FindAllStringSubmatch(o.path, -1) {
			if names[m[1]] {
				errs = append(errs, fmt.Errorf("%s %s: the path has {%s} twice", o.method, o.path, m[1]))
			}

			names[m[1]] = true
		}

		declared := map[string]bool{}
		for _, p := range o.op.Parameters {
			if p.Value == nil || p.Value.In != openapi3.ParameterInPath {
				continue
			}

			declared[p.Value.Name] = true
			if !names[p.Value.Name] {
				errs = append(errs, fmt.Errorf("%s %s: parameter %s is in: path, but the path has no {%s}", o.method, o.path, p.Value.Name, p.Value.Name))
			}
		}

		for _, name := range sortedMapKeys(names) {
			if generator.typed() && !declared[name] {
				errs = append(errs, fmt.Errorf("%s %s: {%s} of the path is not declared: add a parameter in: path named %s", o.method, o.path, name, name))
			}
		}
	}

	return errs
}

// paramValueRules: the generated code reads each parameter as the spec says,
// once flattenParamAllOf has put the schema of the $ref in place. Without
// -compat a response header is a value that cast.ToString can write, or a
// list of them; v1 sent an empty value for anything else.
func (generator *Generator) paramValueRules(ops []operation) []error {
	var errs []error
	for _, o := range ops {
		for _, p := range o.op.Parameters {
			if err := generator.paramRule(p.Value); err != nil {
				errs = append(errs, fmt.Errorf("%s %s: parameter %s: %w", o.method, o.path, p.Value.Name, err))
			}
		}

		if !generator.typed() || o.op.Responses == nil {
			continue
		}

		for _, status := range sortedMapKeys(o.op.Responses.Map()) {
			resp := o.op.Responses.Value(status)
			if resp == nil || resp.Value == nil {
				continue
			}

			for _, name := range sortedMapKeys(resp.Value.Headers) {
				h := resp.Value.Headers[name]
				switch {
				case h == nil || h.Value == nil || h.Value.Schema == nil || h.Value.Schema.Value == nil:
				case strings.EqualFold(name, "set-cookie"), strings.EqualFold(name, "content-encoding"):
				case !generator.headerValue(h.Value.Schema.Value, true):
					errs = append(errs, fmt.Errorf("%s %s: response %s: header %s: a header is a string, a number, a boolean or a list of them", o.method, o.path, status, name))
				case generator.byteValue(h.Value.Schema.Value):
					errs = append(errs, fmt.Errorf("%s %s: response %s: header %s: format byte is not written to a header as base64: drop the format and set the base64 text", o.method, o.path, status, name))
				}
			}
		}
	}

	return errs
}

// paramRule: a parameter is a value that the code converts from text, or a
// list of them; v1 wrote code that did not compile for anything else.
// Without -compat it stops on what v1 read in another way: a style other
// than simple in a path or a header and form in a query, and a value whose
// format v1 did not read at all.
func (generator *Generator) paramRule(p *openapi3.Parameter) error {
	switch {
	case p == nil:
		return nil
	case !generator.headerValue(p.Schema.Value, true):
		return errors.New("a parameter is a string, a number, a boolean or a list of them")
	case !generator.typed():
		return nil
	case p.Style != "" && p.Style != defaultStyle(p.In):
		return fmt.Errorf("style %s is not supported: the code reads style simple in a path or a header, and form in a query", p.Style)
	}

	s := p.Schema.Value
	if isSchemaType(s.Type, "array") {
		s = s.Items.Value
	}

	if isSchemaType(s.Type, "string") && slices.Contains([]string{"byte", "binary", "json"}, s.Format) && !generator.typee.hasXGoTypeStringParse(s) {
		return fmt.Errorf("format %s is not read from a parameter: drop the format, or name a parser in x-go-type-string-parse", s.Format)
	}

	_, _, err := generator.paramDefault(p)

	return err
}

// byteValue: s, or each item of it, is format byte. cast.ToString writes the
// bytes of such a value, or nothing for oas.Base64, but not base64.
func (generator *Generator) byteValue(s *openapi3.Schema) bool {
	if isSchemaType(s.Type, "array") && s.Items != nil && s.Items.Value != nil {
		s = s.Items.Value
	}

	return isSchemaType(s.Type, "string") && s.Format == "byte" && !generator.typee.hasXGoType(s)
}

// defaultStyle is the style of a parameter in: in that declares none.
func defaultStyle(in string) string {
	if in == openapi3.ParameterInQuery {
		return "form"
	}

	return "simple"
}

// headerValue: cast.ToString writes s, or each item of it when list is
// true and s is a list.
func (generator *Generator) headerValue(s *openapi3.Schema, list bool) bool {
	switch {
	case generator.typee.hasXGoType(s), len(s.Enum) > 0:
		return true
	case isSchemaType(s.Type, "array"):
		return list && s.Items != nil && s.Items.Value != nil && generator.headerValue(s.Items.Value, false)
	default:
		return isSchemaType(s.Type, "string") || isSchemaType(s.Type, "integer") || isSchemaType(s.Type, "number") || isSchemaType(s.Type, "boolean")
	}
}

// nameRules: each property and parameter gets an exported Go field of its
// own, which is not a method of the generated type. Without -compat the
// name of a property is its key on the wire, so encoding/json must be able
// to use it: it takes the field name instead of a key with a quote, a
// backslash or another such character, and a comma starts the options.
func (generator *Generator) nameRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	exported := func(where string, name string, goName string) bool {
		if first, _ := utf8.DecodeRuneInString(goName); !unicode.IsUpper(first) {
			errs = append(errs, fmt.Errorf("%s: %q gives the Go name %q, which is not an exported Go name", where, name, goName))

			return false
		}

		return true
	}

	fields := func(where string, names []string, keys bool) {
		seen := map[string]string{}
		for _, name := range names {
			field := generator.normalizer.normalize(name)
			switch {
			case !exported(where, name, field):
			case field == "Validate" || field == "UnmarshalJSON":
				errs = append(errs, fmt.Errorf("%s: %q gives the Go name %s, which is a method of the generated type", where, name, field))
			case seen[field] != "":
				errs = append(errs, fmt.Errorf("%s: %q and %q give one Go name %s", where, seen[field], name, field))
			default:
				seen[field] = name
			}

			if keys && generator.typed() && !jsonKey(name) {
				errs = append(errs, fmt.Errorf("%s: encoding/json cannot use %q as a key", where, name))
			}
		}
	}

	for _, name := range sortedMapKeys(swagger.Components.Schemas) {
		exported("components.schemas", name, generator.normalizer.normalize(name))
	}

	for _, v := range eachSchema(swagger, ops) {
		if v.fresh && len(v.ref.Value.Properties) > 0 {
			fields(v.where, sortedMapKeys(v.ref.Value.Properties), true)
		}
	}

	tags := map[string]bool{}
	for _, o := range ops {
		if len(o.op.Tags) > 0 && !tags[o.op.Tags[0]] {
			tags[o.op.Tags[0]] = true
			exported(fmt.Sprintf("%s %s: tag", o.method, o.path), o.op.Tags[0], o.tag)
		}

		if o.op.Responses == nil {
			continue
		}

		for _, status := range sortedMapEntries(o.op.Responses.Map()) {
			if status.Value == nil || status.Value.Value == nil {
				continue
			}

			for _, name := range sortedMapKeys(status.Value.Value.Headers) {
				exported(fmt.Sprintf("%s %s: response %s: header", o.method, o.path, status.Key), name, generator.normalizer.normalize(name))
			}
		}
	}

	for _, o := range ops {
		byIn := map[string][]string{}
		for _, p := range o.op.Parameters {
			if p.Value != nil {
				byIn[p.Value.In] = append(byIn[p.Value.In], p.Value.Name)
			}
		}

		for _, in := range sortedMapKeys(byIn) {
			fields(fmt.Sprintf("%s %s: %s parameters", o.method, o.path, in), slices.Sorted(slices.Values(byIn[in])), false)
		}
	}

	return errs
}

// enumRules: an enum becomes a string type with a constant for each value,
// so each value is a string, or null, and gives a constant name of its own.
// v1 panicked on other values and wrote code that did not compile on a
// clash, so the rules hold with -compat too. An enum with x-go-type or a
// format of its own type has no constants.
func (generator *Generator) enumRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	for _, v := range eachSchema(swagger, ops) {
		if !v.fresh || len(v.ref.Value.Enum) == 0 || generator.shouldUseExternalTypeAlias(v.ref.Value) {
			continue
		}

		if i := slices.IndexFunc(v.ref.Value.Enum, notString); i >= 0 {
			errs = append(errs, fmt.Errorf("%s: enum value %v is not a string: only string enums are supported, quote the value if it is a string", v.where, v.ref.Value.Enum[i]))
			continue
		}

		seen := map[string]string{}
		for _, raw := range v.ref.Value.Enum {
			value, ok := raw.(string)
			if !ok {
				continue
			}

			suffix := generator.normalizer.normalize(title(value))
			prev, clash := seen[suffix]
			switch {
			case suffix == "":
				errs = append(errs, fmt.Errorf("%s: enum value %q gives no Go name for its constant", v.where, value))
			case clash:
				errs = append(errs, fmt.Errorf("%s: enum values %q and %q give one constant name", v.where, prev, value))
			default:
				seen[suffix] = value
			}
		}
	}

	return errs
}

// formatRules: x-go-string-trimmable trims a string before the checks, so
// the value is a string, not a type that checks the text while decoding;
// v1 wrote code that did not compile for the others. A
// value of format byte holds the decoded bytes, so the pattern of its
// base64 text cannot be checked; v1 matched the bytes. A multipleOf divides
// the value, so it is above 0; v1 did not read it.
func (generator *Generator) formatRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	for _, v := range eachSchema(swagger, ops) {
		s := v.ref.Value
		// -compat does not validate the spec, and the bounds read only the
		// form of OpenAPI 3.0, so the bound would be lost without a word.
		if v.fresh && (s.ExclusiveMin.Value != nil || s.ExclusiveMax.Value != nil) {
			errs = append(errs, fmt.Errorf("%s: a number in exclusiveMinimum or exclusiveMaximum is OpenAPI 3.1: "+
				"write minimum or maximum with exclusiveMinimum or exclusiveMaximum: true", v.where))
		}

		if !v.fresh || generator.typee.hasXGoType(s) {
			continue
		}

		text := isSchemaType(s.Type, "string") && len(s.Enum) == 0 && !slices.Contains(ownTypeFormats, s.Format)
		if generator.getXGoStringTrimmable(v.ref) && !text {
			errs = append(errs, fmt.Errorf("%s: x-go-string-trimmable is for a string, not an enum, a list or a format with a Go type of its own", v.where))
		}

		if generator.typed() && isSchemaType(s.Type, "string") && s.Format == "byte" && generator.regex(s) != nil {
			errs = append(errs, fmt.Errorf("%s: a pattern of format byte is not checked, as the value holds the decoded bytes: drop the pattern", v.where))
		}
	}

	return errs
}

// defaultRules: the decoder sets the default of an absent optional
// property, so the default fits the schema of the property.
func (generator *Generator) defaultRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	for _, v := range eachSchema(swagger, ops) {
		if !v.fresh {
			continue
		}

		for _, name := range sortedMapKeys(v.ref.Value.Properties) {
			if slices.Contains(v.ref.Value.Required, name) {
				continue
			}

			if _, err := generator.propertyDefault(v.ref.Value.Properties[name], jen.Null); err != nil {
				errs = append(errs, fmt.Errorf("%s.properties.%s: %w", v.where, name, err))
			}
		}
	}

	return errs
}

// choiceRules: the generated code gives a value of oneOf or anyOf as any
// and checks none of oneOf, anyOf and not, so a request could carry any
// value there. A discriminator picks the schema of a value, but the value
// decodes into the schema that has the discriminator, so the fields and
// rules of the picked schema are lost. A type that x-go-type names is the
// service's own and checks the value while decoding. A response is the
// service's own value, so it may have them. v1 let any value in.
func (generator *Generator) choiceRules(ops []operation) []error {
	if !generator.typed() {
		return nil
	}

	var errs []error
	seen := map[*openapi3.Schema]bool{}
	var walk func(where string, ref *openapi3.SchemaRef)
	walk = func(where string, ref *openapi3.SchemaRef) {
		if ref == nil || ref.Value == nil || seen[ref.Value] || generator.typee.hasXGoType(ref.Value) {
			return
		}

		s := ref.Value
		seen[s] = true
		if s.OneOf != nil || s.AnyOf != nil || s.Not != nil {
			errs = append(errs, fmt.Errorf("%s: oneOf, anyOf and not are not checked in a request: "+
				"give the schema an x-go-type of your own type that checks the value while decoding", where))

			return
		}

		if s.Discriminator != nil {
			errs = append(errs, fmt.Errorf("%s: the discriminator %s picks the schema of a value, which a request does not check: "+
				"the handler would get the fields of this schema only; give the schema an x-go-type of your own type "+
				"that decodes and checks each kind, or drop the discriminator", where, s.Discriminator.PropertyName))

			return
		}

		for _, name := range sortedMapKeys(s.Properties) {
			walk(where+".properties."+name, s.Properties[name])
		}

		for i, part := range s.AllOf {
			walk(fmt.Sprintf("%s.allOf[%d]", where, i), part)
		}

		walk(where+".items", s.Items)
		walk(where+".additionalProperties", s.AdditionalProperties.Schema)
	}

	for _, o := range ops {
		where := o.method + " " + o.path
		for _, p := range o.op.Parameters {
			if p.Value != nil {
				walk(where+" parameter "+p.Value.Name, p.Value.Schema)
			}
		}

		if b := o.op.RequestBody; b != nil && b.Value != nil {
			for _, ct := range sortedMapKeys(b.Value.Content) {
				if mt := b.Value.Content[ct]; mt != nil && !generator.asIs(ct, mt.Schema) {
					walk(where+" request "+ct, mt.Schema)
				}
			}
		}
	}

	return errs
}

// notString reports an enum value that is not a string or null.
func notString(raw any) bool {
	_, ok := raw.(string)

	return !ok && raw != nil
}

// jsonKey is the isValidTag of encoding/json.
func jsonKey(name string) bool {
	if name == "" {
		return false
	}

	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", r) {
			return false
		}
	}

	return true
}

// statusRules: a response is "default" or one status from 100 to 599, as
// the generated code names a variable after it. Without -compat a 1xx
// stops generation, as a handler cannot end a request with it.
// noBody leaves out the content of a status that HTTP sends without a
// body: 1xx, 204 and 304. net/http drops such a body, so the service gets
// no Body step that writes nothing, and the response no Content-Type. The
// served spec keeps the content.
func (generator *Generator) noBody(ops []operation) {
	for _, o := range ops {
		if o.op.Responses == nil {
			continue
		}

		for code, ref := range o.op.Responses.Map() {
			n, err := strconv.Atoi(code)
			if err != nil || ref == nil || ref.Value == nil || len(ref.Value.Content) == 0 || n >= 200 && n != 204 && n != 304 {
				continue
			}

			// The response may be a $ref that other statuses share.
			keep(generator, &ref.Value)
			resp := *ref.Value
			resp.Content = nil
			ref.Value = &resp
		}
	}
}

func (generator *Generator) statusRules(o operation) []error {
	if o.op.Responses == nil {
		return nil
	}

	var errs []error
	for _, code := range sortedMapKeys(o.op.Responses.Map()) {
		n, err := strconv.Atoi(code)
		switch {
		case code == "default":
		case err != nil || n < 100 || n > 599:
			errs = append(errs, fmt.Errorf("%s %s: response %s: declare each status from 100 to 599, or default", o.method, o.path, code))
		case n < 200 && generator.typed():
			errs = append(errs, fmt.Errorf("%s %s: response %s: a handler cannot end a request with a 1xx status: "+
				"net/http sends it before the response and then 200, and 101 needs the connection, which a handler does not get; drop the response",
				o.method, o.path, code))
		}
	}

	return errs
}

// securityRules: an external operation states its security, even when it is
// open (security: []), a scheme asks for the same scopes in every branch,
// because Credential.Scopes has one list per scheme, and a scope is one the
// scheme declares, so a typo does not turn into a denial at run time.
func securityRules(o operation, schemes openapi3.SecuritySchemes) error {
	if o.security == nil {
		if strings.HasPrefix(o.audience, "external-") {
			return fmt.Errorf("x-audience %s needs security: declare it, or security: [] for an open operation", o.audience)
		}

		return nil
	}

	scopes := map[string][]string{}
	for _, requirement := range *o.security {
		for _, entry := range sortedMapEntries(requirement) {
			if prev, ok := scopes[entry.Key]; ok && !slices.Equal(prev, entry.Value) {
				return fmt.Errorf("security scheme %s asks for scopes %v and %v in two branches", entry.Key, prev, entry.Value)
			}

			scopes[entry.Key] = entry.Value
			declared, ok := declaredScopes(schemes[entry.Key])
			for _, scope := range entry.Value {
				if ok && !declared[scope] {
					return fmt.Errorf("security scheme %s does not declare scope %s: add it to the flows or to x-scopes of the scheme", entry.Key, scope)
				}
			}
		}
	}

	return nil
}

// declaredScopes are the scopes of the flows of an oauth2 scheme, or the
// x-scopes list of any scheme. ok is false when the scheme declares none,
// as a scheme other than oauth2 does without x-scopes.
func declaredScopes(ref *openapi3.SecuritySchemeRef) (map[string]bool, bool) {
	if ref == nil || ref.Value == nil {
		return nil, false
	}

	declared := map[string]bool{}
	if list, ok := ref.Value.Extensions[xScopes].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				declared[s] = true
			}
		}

		return declared, true
	}

	if f := ref.Value.Flows; ref.Value.Type == "oauth2" && f != nil {
		for _, flow := range []*openapi3.OAuthFlow{f.Implicit, f.Password, f.ClientCredentials, f.AuthorizationCode} {
			if flow != nil {
				for scope := range flow.Scopes {
					declared[scope] = true
				}
			}
		}

		return declared, true
	}

	return nil, false
}

// audience is the x-audience of the operation, else of its path item, else
// of info. It is required without -compat.
func (generator *Generator) audience(swagger *openapi3.T, item *openapi3.PathItem, op *openapi3.Operation) (string, error) {
	v, ok := op.Extensions[xAudience]
	if !ok && item != nil {
		v, ok = item.Extensions[xAudience]
	}

	if !ok && swagger.Info != nil {
		v, ok = swagger.Info.Extensions[xAudience]
	}

	if !ok {
		if generator.config.Compat {
			return "", nil
		}

		return "", errors.New("x-audience is missing: set it on the operation, on its path or on info")
	}

	s, _ := v.(string)
	if !slices.Contains(audiences, s) {
		return "", fmt.Errorf("x-audience %v is not one of %v", v, audiences)
	}

	return s, nil
}
