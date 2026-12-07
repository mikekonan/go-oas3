package generator

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"

	"github.com/mikekonan/go-oas3/v2/internal/media"
)

const (
	oasPkg      = "github.com/mikekonan/go-oas3/v2/oas"
	chiPkg      = "github.com/go-chi/chi/v5"
	httpPkg     = "net/http"
	castPkg     = "github.com/spf13/cast"
	ozzoPkg     = "github.com/go-ozzo/ozzo-validation/v4"
	currencyPkg = "github.com/mikekonan/go-types/v2/currency"
	countryPkg  = "github.com/mikekonan/go-types/v2/country"
	octetStream = "application/octet-stream"
)

// codeParsers are the parse helpers of the go-types codes, by format: fn
// finds the entry of the raw text with by, and the entry gives its code of
// type name.
var codeParsers = map[string]struct{ fn, pkg, name, by string }{
	"iso4217-currency-code": {"parseCurrencyCode", currencyPkg, "Code", "ByCodeStrErr"},
	"iso3166-alpha-2":       {"parseAlpha2Code", countryPkg, "Alpha2Code", "ByAlpha2CodeStrErr"},
	"iso3166-alpha-3":       {"parseAlpha3Code", countryPkg, "Alpha3Code", "ByAlpha3CodeStrErr"},
}

// operation is one operation of the spec with the names the generated code
// gives it.
type operation struct {
	name     string
	wire     string // the name Operation.Name holds: the v1 spelling
	response string
	tag      string
	method   string
	path     string
	audience string
	op       *openapi3.Operation
	security *openapi3.SecurityRequirements
	steps    []stepUse
}

// variant is one request shape of an operation: one per request content
// type, or a single one without a body.
type variant struct {
	name string
	wire string
	ct   string
	body *openapi3.SchemaRef
}

// paramGroup is the parameters of one location, in spec order.
type paramGroup struct {
	in     string
	params []*openapi3.Parameter
}

// routes is everything of routes_gen.go except the regex variables.
func (generator *Generator) routes(swagger *openapi3.T) jen.Code {
	generator.declared = map[string]string{}
	generator.parseHelpers = map[string]bool{}
	if generator.sharedPackage() {
		for name := range swagger.Components.Schemas {
			generator.declare(generator.normalizer.normalize(name), "schema "+name)
		}
	}

	ops := generator.operations(swagger)
	tags := map[string][]operation{}
	for _, o := range ops {
		tags[o.tag] = append(tags[o.tag], o)
	}

	secured := slices.ContainsFunc(ops, operation.secured)
	guarded := map[string]bool{}
	for _, o := range ops {
		guarded[o.tag] = guarded[o.tag] || (o.secured() && generator.typed())
	}

	bodies := generator.errorBodies(ops)
	generator.inputs, generator.steps = nil, nil
	if generator.typed() {
		generator.inputs = generator.schemeInputs(swagger, ops)
		generator.steps = generator.usedSteps(swagger, ops)
	}

	steppedTags := map[string]bool{}
	for tag, list := range tags {
		steppedTags[tag] = stepped(list)
	}

	transforms, transformed := generator.transformsOf(swagger, ops)
	code := []jen.Code{
		generator.mount(sortedMapKeys(tags), secured, guarded, len(bodies) > 0, transformed, steppedTags),
		generator.failuresInterface(bodies),
	}

	if generator.typed() {
		code = append(code, generator.operationNames(ops))
	}

	if len(generator.steps) > 0 {
		code = append(code, generator.stepsCode())
	}

	if len(transforms) > 0 {
		generator.declare("Transforms", "x-log and x-trace transforms")
		code = append(code, generator.transformsInterface(transforms))
	}

	switch {
	case len(swagger.Components.SecuritySchemes) == 0:
	case generator.typed():
		code = append(code, generator.guards(swagger.Components.SecuritySchemes))
	default:
		code = append(code, generator.security(swagger.Components.SecuritySchemes))
	}

	for _, tag := range sortedMapKeys(tags) {
		code = append(code, generator.service(swagger, tag, tags[tag], len(bodies) > 0, transformed[tag], steppedTags[tag]))
	}

	for _, o := range ops {
		code = append(code, generator.response(o))
		for _, v := range generator.variants(o) {
			code = append(code, generator.request(o, v))
		}
	}

	for _, format := range slices.Sorted(maps.Keys(generator.parseHelpers)) {
		code = append(code, parseHelper(codeParsers[format]))
	}

	return jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(code...)...)
}

func (generator *Generator) operations(swagger *openapi3.T) []operation {
	var ops []operation
	for _, pathEntry := range sortedMapEntries(swagger.Paths.Map()) {
		for _, opEntry := range sortedMapEntries(pathEntry.Value.Operations()) {
			tag := "default"
			if len(opEntry.Value.Tags) > 0 {
				tag = opEntry.Value.Tags[0]
			}

			name, wire := generator.normalizer.operationName(pathEntry.Key, opEntry.Key)
			audience, _ := generator.audience(swagger, pathEntry.Value, opEntry.Value)
			// stepRules reports a broken list; here it binds nothing.
			steps, _ := stepsOf(swagger, opEntry.Value)
			ops = append(ops, operation{
				steps:    steps,
				security: generator.securityOf(swagger, opEntry.Value),
				name:     name,
				wire:     wire,
				response: generator.responseName(name),
				tag:      title(generator.normalizer.normalize(tag)),
				method:   strings.ToUpper(opEntry.Key),
				path:     pathEntry.Key,
				audience: audience,
				op:       opEntry.Value,
			})
		}
	}

	return ops
}

// responseName is <Op>Response. v1 did not declare that name for
// x-go-generics operations, so specs often give it to the body schema; the
// operation then takes <Op>Result.
func (generator *Generator) responseName(op string) string {
	if _, taken := generator.declared[op+"Response"]; taken {
		return op + "Result"
	}

	return op + "Response"
}

// flattenParamAllOf replaces a parameter schema that is an allOf of one $ref
// and words by the referenced schema, as v1 did before generating anything
// for it, and so the items of a list. Without -compat a response header
// gets the same. Any other allOf stops generation: v1 took the first $ref
// and lost the rules of the other parts.
func (generator *Generator) flattenParamAllOf(ops []operation) []error {
	var errs []error
	for _, o := range ops {
		for _, p := range o.op.Parameters {
			errs = append(errs, generator.flattenValue(fmt.Sprintf("%s %s: parameter %s", o.method, o.path, p.Value.Name), &p.Value.Schema)...)
		}

		if !generator.typed() || o.op.Responses == nil {
			// -compat writes a response header as v1 did.
			continue
		}

		for _, status := range sortedMapKeys(o.op.Responses.Map()) {
			resp := o.op.Responses.Value(status)
			if resp == nil || resp.Value == nil {
				continue
			}

			for _, name := range sortedMapKeys(resp.Value.Headers) {
				h := resp.Value.Headers[name]
				if h == nil || h.Value == nil || h.Value.Schema == nil || h.Value.Schema.Value == nil {
					continue
				}

				errs = append(errs, generator.flattenValue(fmt.Sprintf("%s %s: response %s: header %s", o.method, o.path, status, name), &h.Value.Schema)...)
			}
		}
	}

	return errs
}

// flattenValue flattens the allOf at *ref, and at the items of a list
// written in place. The items of a list of components are flattenAllOf's.
func (generator *Generator) flattenValue(where string, ref **openapi3.SchemaRef) []error {
	if errs := generator.flattenWrapper(where, ref); len(errs) > 0 {
		return errs
	}

	if s := (*ref).Value; (*ref).Ref == "" && s.Items != nil && s.Items.Value != nil {
		return generator.flattenWrapper(where+": items", &s.Items)
	}

	return nil
}

// flattenWrapper puts the schema of the $ref in place of an allOf of one
// $ref and words at *ref. x-log and x-trace of the replaced schema would
// be lost, so they are an error: they belong on the parameter.
func (generator *Generator) flattenWrapper(where string, ref **openapi3.SchemaRef) []error {
	s := (*ref).Value
	if len(s.AllOf) == 0 {
		return nil
	}

	inner := generator.wrapper(s)
	if inner == nil {
		return []error{fmt.Errorf("%s: only an allOf of one $ref and words is supported: write its rules in one schema", where)}
	}

	var errs []error
	for _, ext := range extensions {
		if _, ok := s.Extensions[ext]; ok {
			errs = append(errs, fmt.Errorf("%s has %s on its allOf schema: put it on the parameter", where, ext))
		}
	}

	keep(generator, ref)
	if generator.typed() {
		// The rules of the $ref, and the marks of the words.
		*ref = &openapi3.SchemaRef{Ref: inner.Ref, Value: view(s)}
	} else {
		*ref = &openapi3.SchemaRef{Ref: inner.Ref, Value: inner.Value}
	}

	return errs
}

func (generator *Generator) variants(o operation) []variant {
	if o.op.RequestBody == nil || len(o.op.RequestBody.Value.Content) == 0 {
		return []variant{{name: o.name, wire: o.wire}}
	}

	content := o.op.RequestBody.Value.Content
	if len(content) == 1 {
		ct := sortedMapKeys(content)[0]

		return []variant{{name: o.name, wire: o.wire, ct: ct, body: content[ct].Schema}}
	}

	result := make([]variant, 0, len(content))
	for _, entry := range sortedMapEntries(content) {
		result = append(result, variant{
			name: o.name + generator.normalizer.contentType(entry.Key),
			wire: o.wire + contentTypeName(entry.Key),
			ct:   entry.Key,
			body: entry.Value.Schema,
		})
	}

	return result
}

// declare reserves a top-level name of the generated package. Two parts of
// the spec that map to one Go name stop generation with both sources named.
func (generator *Generator) declare(name string, source string) {
	if prev, ok := generator.declared[name]; ok {
		generator.errs = append(generator.errs, fmt.Errorf("generated name %s is used by both %s and %s", name, prev, source))

		return
	}

	generator.declared[name] = source
}

// mount is Services and Mount. With -compat, Mount passes bad requests to
// the services, as v1 did.
func (generator *Generator) mount(tags []string, secured bool, guarded map[string]bool, errorBodies bool, transformed map[string]bool, stepped map[string]bool) jen.Code {
	opts := jen.Id("opts").Op("...")
	if generator.config.Compat {
		v1 := []jen.Code{jen.Qual(oasPkg, "PassBadRequests").Call(), jen.Qual(oasPkg, "LaxBody").Call()}
		opts = jen.Append(jen.Index().Qual(oasPkg, "Option").Values(v1...), jen.Id("opts").Op("...")).Op("...")
	}

	fields := make([]jen.Code, 0, len(tags)+2)
	calls := make([]jen.Code, 0, len(tags)+4)
	calls = append(calls,
		jen.Id("m").Op(":=").Qual(oasPkg, "NewMux").Call(jen.Id("r"), jen.Qual(chiPkg, "URLParam"), jen.Id("f"), opts),
		jen.Id("m").Dot("Require").Call(jen.Lit("Failures"), jen.Id("f").Op("!=").Nil()),
	)
	if secured {
		fields = append(fields, jen.Id("SecuritySchemas").Id("SecuritySchemas"))
		calls = append(calls, jen.Id("mountSecurity").Call(jen.Id("m"), jen.Id("s").Dot("SecuritySchemas")))
	}

	if len(transformed) > 0 {
		fields = append(fields, jen.Id("Transforms").Id("Transforms"))
	}

	if len(generator.steps) > 0 {
		fields = append(fields, jen.Id("Steps").Id("Steps"))
	}

	for _, tag := range tags {
		fields = append(fields, jen.Id(tag).Id(tag+"Service"))
		args := []jen.Code{jen.Id("m"), jen.Id("s").Dot(tag)}
		if errorBodies {
			args = append(args, jen.Id("f"))
		}

		if guarded[tag] {
			args = append(args, jen.Id("s").Dot("SecuritySchemas"))
		}

		if transformed[tag] {
			args = append(args, jen.Id("s").Dot("Transforms"))
		}

		if stepped[tag] {
			args = append(args, jen.Id("s").Dot("Steps"))
		}

		calls = append(calls, jen.Id("mount"+tag).Call(args...))
	}

	calls = append(calls, jen.Line().Return(jen.Id("m").Dot("Done").Call()))

	return jen.Comment("Services are the implementations Mount serves.").Line().
		Type().Id("Services").Struct(fields...).Line().Line().
		Comment("Mount registers every operation of the spec on r; f answers failed requests.").Line().
		Comment("When f, a service, a security scheme or Transforms is missing, it registers").Line().
		Comment("nothing and returns an error.").Line().
		Func().Id("Mount").
		Params(jen.Id("r").Qual(oasPkg, "Router"), jen.Id("s").Id("Services"), jen.Id("f").Id("Failures"), jen.Id("opts").Op("...").Qual(oasPkg, "Option")).
		Error().
		Block(calls...)
}

// service is the interface of a tag, its v1-style Handler and the mount
// function that Mount and the Handler share.
func (generator *Generator) service(swagger *openapi3.T, tag string, ops []operation, errorBodies bool, transformed bool, steps bool) jen.Code {
	var methods, handles, passed []jen.Code
	secured, stepped := false, false
	for _, o := range ops {
		secured = secured || o.secured()
		stepped = stepped || len(o.steps) > 0
		for _, v := range generator.variants(o) {
			if len(o.steps) == 0 {
				passed = append(passed, jen.Lit(v.wire))
			}

			methods = append(methods, jen.Id(v.name).
				Params(jen.Id("ctx").Qual("context", "Context"), jen.Id("req").Id(v.name+"Request")).
				Id(o.response))
			handle := jen.Qual(oasPkg, "Handle").Call(append([]jen.Code{
				jen.Id("m"),
				generator.operationLiteral(o, v),
				jen.Parens(jen.Op("*").Id(v.name + "Request")).Dot("parse"),
				jen.Id("s").Dot(v.name),
			}, generator.failArgs(o)...)...)
			if generator.typed() {
				handle.Add(generator.secure(o, v.name+"Request")).Add(generator.stepChain(o, v.name+"Request"))
			}

			handles = append(handles, handle.Add(generator.answers(o)).Add(generator.telemetryChain(swagger, o, v)))
		}
	}

	params := []jen.Code{jen.Id("impl").Id(tag + "Service"), jen.Id("r").Qual(chiPkg, "Router"), jen.Id("hooks").Op("*").Qual(oasPkg, "Hooks")}
	// A bad request skips the steps, so it reaches the service only in an
	// operation without steps.
	v1 := []jen.Code{jen.Id("r"), jen.Qual(chiPkg, "URLParam"), jen.Nil(), jen.Qual(oasPkg, "PassBadRequests").Call()}
	if stepped {
		v1 = v1[:3]
		if len(passed) > 0 {
			v1 = append(v1, jen.Qual(oasPkg, "PassBadRequests").Call(passed...))
		}
	}

	if generator.config.Compat {
		v1 = append(v1, jen.Qual(oasPkg, "LaxBody").Call())
	}

	body := []jen.Code{jen.Id("m").Op(":=").Qual(oasPkg, "NewMux").Call(append(v1, jen.Qual(oasPkg, "Observe").Call(jen.Id("hooks")))...)}
	if secured {
		params = append(params, jen.Id("securitySchemas").Id("SecuritySchemas"))
		body = append(body, jen.Id("mountSecurity").Call(jen.Id("m"), jen.Id("securitySchemas")))
	}

	mountArgs := []jen.Code{jen.Id("m"), jen.Id("impl")}
	mountParams := []jen.Code{jen.Id("m").Op("*").Qual(oasPkg, "Mux"), jen.Id("s").Id(tag + "Service")}
	if errorBodies {
		mountArgs = append(mountArgs, jen.Nil())
		mountParams = append(mountParams, jen.Id("e").Id("Failures"))
	}

	if secured && generator.typed() {
		mountArgs = append(mountArgs, jen.Id("securitySchemas"))
		mountParams = append(mountParams, jen.Id("g").Id("SecuritySchemas"))
	}

	require := jen.Op("!").Id("m").Dot("Service").Call(jen.Lit(tag), jen.Id("s").Op("!=").Nil())
	if transformed {
		params = append(params, jen.Id("transforms").Id("Transforms"))
		mountArgs = append(mountArgs, jen.Id("transforms"))
		mountParams = append(mountParams, jen.Id("t").Id("Transforms"))
		require.Op("||").Op("!").Id("m").Dot("Require").Call(jen.Lit("Transforms"), jen.Id("t").Op("!=").Nil())
	}

	if steps {
		params = append(params, jen.Id("steps").Id("Steps"))
		mountArgs = append(mountArgs, jen.Id("steps"))
		mountParams = append(mountParams, jen.Id("st").Id("Steps"))
	}

	body = append(body,
		jen.Id("mount"+tag).Call(mountArgs...),
		jen.If(jen.Err().Op(":=").Id("m").Dot("Done").Call(), jen.Err().Op("!=").Nil()).Block(jen.Panic(jen.Err())),
		jen.Line().Return(jen.Id("r")),
	)

	mountBody := append(append([]jen.Code{
		jen.If(require).Block(jen.Return()),
		jen.Line(),
	}, generator.requireUsed(ops)...), handles...)

	doc := jen.Comment(fmt.Sprintf("%sHandler mounts the operations of %s on r and returns r. It serves as v1", tag, tag)).Line().
		Comment("did: bad requests reach the service, and Fail answers without a body. It").Line()
	if stepped {
		doc = jen.Comment(fmt.Sprintf("%sHandler mounts the operations of %s on r and returns r. It serves as v1", tag, tag)).Line().
			Comment("did: bad requests reach the service, but not in an operation with steps,").Line().
			Comment("whose steps they would skip. Fail answers without a body. It").Line()
	}

	return jen.Type().Id(tag+"Service").Interface(methods...).Line().Line().
		Add(doc).
		Comment("panics when a service, a security scheme or Transforms is missing. New code").Line().
		Comment("uses Mount.").Line().
		Func().Id(tag+"Handler").Params(params...).Qual(httpPkg, "Handler").Block(body...).Line().Line().
		Func().Id("mount" + tag).Params(mountParams...).Block(mountBody...)
}

// requireUsed requires the guards and the steps that the operations of a
// tag run, and no other: the Handler of a tag takes what the tag needs.
func (generator *Generator) requireUsed(ops []operation) []jen.Code {
	if !generator.typed() {
		return nil
	}

	used := map[string]jen.Code{}
	for _, o := range ops {
		for _, key := range o.schemes() {
			field := generator.normalizer.schemeName(key)
			used["SecuritySchemas."+field] = jen.Id("g").Dot(field)
		}

		for _, u := range o.steps {
			if u.idem != nil {
				used["Steps."+u.name+".Key"] = jen.Id("st").Dot(u.name).Dot("Key")
				used["Steps."+u.name+".Store"] = jen.Id("st").Dot(u.name).Dot("Store")

				continue
			}

			used["Steps."+u.name] = jen.Id("st").Dot(u.name)
		}
	}

	out := make([]jen.Code, 0, len(used)+1)
	for _, name := range sortedMapKeys(used) {
		out = append(out, jen.Id("m").Dot("Require").Call(jen.Lit(name), used[name].(*jen.Statement).Op("!=").Nil()))
	}

	if len(out) > 0 {
		out = append(out, jen.Line())
	}

	return out
}

// operationNames are the constants of Operation.Name, so a policy that
// compares names does not compile with a typo.
func (generator *Generator) operationNames(ops []operation) jen.Code {
	var defs []jen.Code
	for _, o := range ops {
		for _, v := range generator.variants(o) {
			generator.declare("Operation"+v.name, "the name of operation "+v.name)
			defs = append(defs, jen.Id("Operation"+v.name).Op("=").Lit(v.wire))
		}
	}

	return jen.Comment("The names of the operations, as Operation.Name holds them.").Line().Const().Defs(defs...)
}

func (generator *Generator) operationLiteral(o operation, v variant) jen.Code {
	name := jen.Lit(v.wire)
	if generator.typed() {
		name = jen.Id("Operation" + v.name)
	}

	fields := jen.Dict{
		jen.Id("Name"):    name,
		jen.Id("Method"):  jen.Lit(o.method),
		jen.Id("Pattern"): jen.Lit(o.path),
	}
	if len(o.op.Tags) > 0 {
		tags := make([]jen.Code, 0, len(o.op.Tags))
		for _, t := range o.op.Tags {
			tags = append(tags, jen.Lit(t))
		}

		fields[jen.Id("Tags")] = jen.Index().String().Values(tags...)
	}

	if v.ct != "" {
		fields[jen.Id("ContentType")] = jen.Lit(v.ct)
		if o.op.RequestBody.Value.Required {
			fields[jen.Id("BodyRequired")] = jen.True()
		}

		if v.body != nil && generator.asIs(v.ct, v.body) {
			fields[jen.Id("BodyAsIs")] = jen.True()
		}
	}

	if o.audience != "" {
		fields[jen.Id("Audience")] = audienceConst(o.audience)
	}

	if ext := operationExtensions(o.op); ext != nil {
		fields[jen.Id("Extensions")] = ext
	}

	if o.secured() {
		if scopes := generator.scopesOf(o); scopes != nil {
			fields[jen.Id("Scopes")] = scopes
		}

		requirements := slices.Clone(*o.security)
		if generator.typed() {
			// The first branch that passes wins, and an empty one always
			// passes. Last, it still lets anyone in, and a caller with the
			// credentials of another branch is known to the handler.
			slices.SortStableFunc(requirements, func(a openapi3.SecurityRequirement, b openapi3.SecurityRequirement) int {
				return min(len(b), 1) - min(len(a), 1)
			})
		}

		branches := make([]jen.Code, 0, len(requirements))
		for _, requirement := range requirements {
			schemes := make([]jen.Code, 0, len(requirement))
			for _, key := range sortedMapKeys(requirement) {
				schemes = append(schemes, jen.Id(generator.normalizer.schemeConst(key)))
			}

			branches = append(branches, jen.Values(schemes...))
		}

		fields[jen.Id("Security")] = jen.Index().Index().Qual(oasPkg, "SecurityScheme").Values(branches...)
		if generator.typee.getXGoSkipSecurityCheck(o.op) {
			fields[jen.Id("SkipSecurityCheck")] = jen.True()
		}
	}

	if !hasResponseContent(o.op) {
		fields[jen.Id("NoContent")] = jen.True()
	}

	return jen.Qual(oasPkg, "Operation").Values(fields)
}

func (generator *Generator) security(schemes openapi3.SecuritySchemes) jen.Code {
	consts := make([]jen.Code, 0, len(schemes))
	methods := make([]jen.Code, 0, len(schemes))
	registers := []jen.Code{
		jen.If(jen.Op("!").Id("m").Dot("Require").Call(jen.Lit("SecuritySchemas"), jen.Id("s").Op("!=").Nil())).Block(jen.Return()),
		jen.Line(),
	}
	for _, entry := range sortedMapEntries(schemes) {
		name := generator.normalizer.schemeConst(entry.Key)
		generator.declare(name, "security scheme "+entry.Key)
		consts = append(consts, jen.Id(name).Qual(oasPkg, "SecurityScheme").Op("=").Lit(title(entry.Key)))
		methods = append(methods, jen.Id(name).Params(
			jen.Id("r").Op("*").Qual(httpPkg, "Request"),
			jen.Id("scheme").Qual(oasPkg, "SecurityScheme"),
			jen.Id("name").String(),
			jen.Id("value").String(),
		).Error())

		if extract := generator.extractor(entry.Value.Value); extract != nil {
			registers = append(registers, jen.Id("m").Dot("Scheme").Call(jen.Id(name), extract, jen.Id("s").Dot(name)))
		}
	}

	return jen.Const().Defs(consts...).Line().Line().
		Comment("SecuritySchemas checks the credentials of each security scheme.").Line().
		Type().Id("SecuritySchemas").Interface(methods...).Line().Line().
		Func().Id("mountSecurity").Params(jen.Id("m").Op("*").Qual(oasPkg, "Mux"), jen.Id("s").Id("SecuritySchemas")).Block(registers...)
}

// httpAuth reads the http scheme of that name from the Authorization
// header: in any case, or with -compat, as v1 did, in this case only.
func (generator *Generator) httpAuth(name string, scheme string) jen.Code {
	if generator.typed() {
		return jen.Qual(oasPkg, "HTTPScheme").Call(jen.Lit(name), jen.Lit(scheme))
	}

	return jen.Qual(oasPkg, "HTTPAuth").Call(jen.Lit(name), jen.Lit(scheme+" "))
}

// extractor reads the credential of a scheme. Schemes without one (oauth2,
// openIdConnect) are left unregistered, so Done reports the operations that
// use them.
func (generator *Generator) extractor(s *openapi3.SecurityScheme) jen.Code {
	switch {
	case s.Type == "http":
		// The scheme by its own name. v1 read any scheme but "bearer", in
		// this case only, as basic.
		return generator.httpAuth(s.Name, title(strings.ToLower(cmp.Or(s.Scheme, "basic"))))
	case s.Type == "apiKey" && s.In == "header":
		return jen.Qual(oasPkg, "APIKeyHeader").Call(jen.Lit(s.Name))
	case s.Type == "apiKey" && s.In == "cookie":
		return jen.Qual(oasPkg, "APIKeyCookie").Call(jen.Lit(s.Name))
	case s.Type == "apiKey" && s.In == "query":
		return jen.Qual(oasPkg, "APIKeyQuery").Call(jen.Lit(s.Name))
	default:
		return nil
	}
}

func (generator *Generator) response(o operation) jen.Code {
	marker := "op" + o.name
	generator.declare(marker, "operation "+o.method+" "+o.path)
	generator.declare(o.response, "operation "+o.method+" "+o.path)

	var vars, headerTypes []jen.Code
	if o.op.Responses != nil {
		for _, entry := range sortedMapEntries(o.op.Responses.Map()) {
			v, h := generator.replies(o, entry.Key, entry.Value.Value)
			vars = append(vars, v...)
			headerTypes = append(headerTypes, h)
		}
	}

	if generator.useGenerics(o.op) {
		generator.declare(o.name+"Custom", "x-go-generics of "+o.name)
		vars = append(vars, jen.Id(o.name+"Custom").Op("=").Qual(oasPkg, "NewResponse").Types(jen.Id(marker)).Call())
	}

	code := []jen.Code{
		jen.Type().Id(marker).Struct(),
		jen.Type().Id(o.response).Op("=").Qual(oasPkg, "Response").Types(jen.Id(marker)),
	}
	if len(vars) > 0 {
		code = append(code, jen.Var().Defs(vars...))
	}

	return jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(append(code, headerTypes...)...)...)
}

// replies declares one variable per content type of a status, or one for a
// status without content. Its type is the chain the service must walk:
// redirect target or status, headers, cookies, body.
func (generator *Generator) replies(o operation, status string, resp *openapi3.Response) ([]jen.Code, jen.Code) {
	statusName, code := status, 0
	if status == "default" {
		statusName = "Default"
	} else {
		code = mustParseStatusCode(status)
	}

	headers := map[string]*openapi3.HeaderRef{}
	cookies := false
	for name, h := range resp.Headers {
		switch strings.ToLower(name) {
		case "set-cookie":
			cookies = true
		case "content-encoding":
		default:
			headers[name] = h
		}
	}

	headersName := ""
	var headersType jen.Code = jen.Null()
	if len(headers) > 0 {
		headersName = o.name + statusName + "Headers"
		generator.declare(headersName, "headers of "+o.name+" "+status)
		headersType = generator.headersStruct(headersName, headers)
	}

	cts := sortedMapKeys(resp.Content)
	if len(cts) == 0 {
		cts = []string{""}
	}

	vars := make([]jen.Code, 0, len(cts))
	for _, ct := range cts {
		name := o.name + statusName
		if len(cts) > 1 {
			_, subtype, _ := strings.Cut(ct, "/")
			name += generator.normalizer.contentType(subtype)
		}

		generator.declare(name, fmt.Sprintf("response %s %s %s", o.name, status, ct))

		var step *jen.Statement
		switch {
		case ct == "":
			step = jen.Qual(oasPkg, "Response").Types(jen.Id("op" + o.name))
		case generator.asIs(ct, resp.Content[ct].Schema):
			step = jen.Qual(oasPkg, "Binary").Types(jen.Id("op"+o.name), generator.responseBodyType(o, status, ct, resp))
		default:
			step = jen.Qual(oasPkg, "Content").Types(jen.Id("op"+o.name), generator.responseBodyType(o, status, ct, resp))
		}

		if cookies {
			step = jen.Qual(oasPkg, "Cookies").Types(step)
		}

		if headersName != "" {
			step = jen.Qual(oasPkg, "Headers").Types(jen.Id(headersName), step)
		}

		switch {
		case status == "default":
			step = jen.Qual(oasPkg, "AnyStatus").Types(step)
		case ct == "" && slices.Contains([]string{"301", "302", "303", "307", "308"}, status):
			step = jen.Qual(oasPkg, "Redirect").Types(step)
		}

		start := jen.Qual(oasPkg, "Reply").Types(step).Call(jen.Lit(code), jen.Lit(ct))
		if status == "default" {
			start = jen.Qual(oasPkg, "Default").Types(step).Call(append([]jen.Code{jen.Lit(ct)}, declaredStatuses(o.op)...)...)
		}

		if empty := generator.emptyBody(ct, resp); empty != "" {
			start = jen.Qual(oasPkg, "NotNull").Call(start, jen.Lit(empty))
		}

		vars = append(vars, jen.Id(name).Op("=").Add(start))
	}

	return vars, headersType
}

// emptyBody is what a nil JSON body goes out as when its schema is a list,
// a map or bytes that is not nullable: [], {} or "". null is not a value
// of such a schema.
func (generator *Generator) emptyBody(ct string, resp *openapi3.Response) string {
	mt := resp.Content[ct]
	if mt == nil || mt.Schema == nil || media.Of(ct) != media.JSON || !generator.fillsNil(mt.Schema.Value) {
		return ""
	}

	switch {
	case isSchemaType(mt.Schema.Value.Type, "array"):
		return "[]"
	case isSchemaType(mt.Schema.Value.Type, "object"):
		return "{}"
	default:
		return `""`
	}
}

// declaredStatuses are the statuses that an operation declares one by one.
func declaredStatuses(op *openapi3.Operation) []jen.Code {
	var out []jen.Code
	for _, status := range sortedMapKeys(op.Responses.Map()) {
		if code, err := strconv.Atoi(status); err == nil {
			out = append(out, jen.Lit(code))
		}
	}

	return out
}

func (generator *Generator) responseBodyType(o operation, status string, ct string, resp *openapi3.Response) jen.Code {
	if generator.rawBytes(ct, resp.Content[ct].Schema) {
		return jen.Index().Byte()
	}

	if ref := resp.Content[ct].Schema.Ref; ref != "" {
		return jen.Qual(generator.config.ComponentsPackage, generator.normalizer.extractNameFromRef(ref))
	}

	return jen.Qual(generator.config.ComponentsPackage, generator.inlineResponseBodyTypeName(o.name, status, ct))
}

// headersStruct is the typed headers of a response. Apply writes every
// field through cast.ToString, as v1 did, and a list of values as its items
// joined by commas, where v1 wrote an empty value. Without -compat a nil
// x-go-pointer is not sent, and neither is a zero optional header with
// x-go-omitempty or with a schema that rejects zero, such as an enum: a zero
// there is never a value the service means to send.
func (generator *Generator) headersStruct(name string, headers map[string]*openapi3.HeaderRef) jen.Code {
	entries := sortedMapEntries(headers)
	fields := make([]jen.Code, 0, len(entries))
	sets := make([]jen.Code, 0, len(entries))
	for _, entry := range entries {
		h := entry.Value.Value
		fieldName := generator.normalizer.normalize(entry.Key)
		field := jen.Id(fieldName)
		generator.typee.fillGoType(field, "", fieldName, h.Schema, false, false)
		fields = append(fields, field)

		value, guard := jen.Id("h").Dot(fieldName), jen.Code(nil)
		switch {
		case !generator.typed():
		case generator.typee.getXGoPointer(h.Schema.Value):
			guard = jen.Id("h").Dot(fieldName).Op("!=").Nil()
			value = jen.Op("*").Id("h").Dot(fieldName)
		case !h.Required && (generator.typee.getXGoOmitemptyFromSchemaRef(h.Schema) || !generator.typee.hasXGoType(h.Schema.Value) && zeroInvalid(h.Schema.Value)):
			guard = jen.Op("!").Qual("reflect", "ValueOf").Call(jen.Id("h").Dot(fieldName)).Dot("IsZero").Call()
		}

		str := jen.Qual(castPkg, "ToString").Call(value)
		if isSchemaType(h.Schema.Value.Type, "array") && !generator.typee.hasXGoType(h.Schema.Value) && generator.headerValue(h.Schema.Value, true) {
			str = jen.Qual(oasPkg, "HeaderList").Call(value, jen.Qual(castPkg, "ToString"))
		}

		set := jen.Id("dst").Dot("Set").Call(jen.Lit(entry.Key), str)
		if guard != nil {
			// A nil value declares the header without sending it, so a
			// finisher may still set it.
			set = jen.If(guard).Block(set).Else().Block(jen.Id("dst").Index(jen.Lit(http.CanonicalHeaderKey(entry.Key))).Op("=").Nil())
		}

		sets = append(sets, set)
	}

	return jen.Type().Id(name).Struct(fields...).Line().Line().
		Func().Params(jen.Id("h").Id(name)).Id("Apply").Params(jen.Id("dst").Qual(httpPkg, "Header")).Block(sets...)
}

func (generator *Generator) request(o operation, v variant) jen.Code {
	name := v.name + "Request"
	generator.declare(name, "request of "+v.name)

	fields := []jen.Code{jen.Qual(oasPkg, "Request").Types(jen.Id("op" + o.name))}
	if v.body != nil {
		body := jen.Qual(generator.config.ComponentsPackage, generator.requestBodyType(o, v))
		if generator.rawBytes(v.ct, v.body) {
			body = jen.Index().Byte()
		}

		fields = append(fields, jen.Id("Body").Add(body))
	}

	var code []jen.Code
	if o.secured() && generator.typed() {
		fields = append(fields, generator.securityField(o))
	}

	if generator.typed() {
		code = append(code, generator.getters(o, name)...)
		code = append(code, generator.securityGetters(o, name)...)
	}

	if f := generator.stepsField(o); f != nil {
		fields = append(fields, f)
	}

	groups := paramGroups(o.op)
	for _, g := range groups {
		groupName := name + title(g.in)
		generator.declare(groupName, g.in+" parameters of "+v.name)
		fields = append(fields, jen.Id(title(g.in)).Id(groupName))
		code = append(code, generator.paramGroupStruct(o.name, groupName, g))
	}

	code = append(code,
		jen.Type().Id(name).Struct(fields...),
		jen.Func().Params(jen.Id("r").Op("*").Id(name)).Id("parse").Params(jen.Id("p").Op("*").Qual(oasPkg, "Parser")).
			Block(generator.parseCalls(v, groups)...),
	)

	return jen.Null().Add(generator.normalizer.doubleLineAfterEachElement(code...)...)
}

// rawBytes: with -compat an octet-stream body is read and written as bytes,
// as v1 did. A schema that is not a string, such as an object without
// properties, gives a Go type that cannot hold them, so the body is []byte.
// v1 used that type, which compiled only when it was an interface, and
// wrote only a []byte in it.
func (generator *Generator) rawBytes(ct string, schema *openapi3.SchemaRef) bool {
	s := schema.Value
	return !generator.typed() && ct == octetStream && !isSchemaType(s.Type, "string") && !generator.typee.hasXGoType(s)
}

func (generator *Generator) requestBodyType(o operation, v variant) string {
	if name := generator.normalizer.extractNameFromRef(v.body.Ref); name != "" {
		return name
	}

	// One content type: <Op>RequestBody; several: <Op><Ct>RequestBody, the
	// names components() gives the inline schemas.
	return v.name + "RequestBody"
}

// paramGroups splits the parameters by location. Locations are sorted, the
// parameters keep spec order: that is the order v1 parsed them in.
func paramGroups(op *openapi3.Operation) []paramGroup {
	byIn := map[string][]*openapi3.Parameter{}
	for _, p := range op.Parameters {
		byIn[p.Value.In] = append(byIn[p.Value.In], p.Value)
	}

	groups := make([]paramGroup, 0, len(byIn))
	for _, entry := range sortedMapEntries(byIn) {
		groups = append(groups, paramGroup{in: entry.Key, params: entry.Value})
	}

	return groups
}

// paramGroupStruct is the struct of one location with a getter per field
// and Validate, as in v1. Fields are sorted by name.
func (generator *Generator) paramGroupStruct(opName string, groupName string, g paramGroup) jen.Code {
	params := slices.SortedFunc(slices.Values(g.params), func(a, b *openapi3.Parameter) int {
		return strings.Compare(a.Name, b.Name)
	})

	fields := make([]jen.Code, 0, len(params))
	getters := make([]jen.Code, 0, len(params))
	var rules []jen.Code
	for _, p := range params {
		pName := generator.normalizer.normalize(p.Name)
		typeName := generator.paramTypeName(opName, p)
		field := jen.Id(pName)
		generator.typee.fillGoType(field, "", typeName, p.Schema, false, false)
		// The json tag makes ozzo-validation name the parameter as sent.
		// v1 tagged only headers, so -compat does too.
		if generator.typed() || p.In == "header" && (len(p.Schema.Value.Enum) == 0 || p.Schema.Ref == "") {
			generator.typee.fillTags(field, p.Schema, p.Name, false)
		}

		fields = append(fields, field)

		if rule := generator.fieldValidationRuleFromSchema(p.In, pName, p.Schema, p.Required); rule != nil {
			rules = append(rules, jen.Line().Add(rule))
		}

		returnType := jen.Null()
		generator.typee.fillGoType(returnType, "", typeName, p.Schema, false, false)
		getters = append(getters, jen.Func().Params(jen.Id(p.In).Id(groupName)).Id("Get"+pName).Params().
			Params(returnType).Block(jen.Return().Id(p.In).Dot(pName)))
	}

	return jen.Type().Id(groupName).Struct(fields...).Line().Line().
		Add(generator.normalizer.doubleLineAfterEachElement(getters...)...).
		Add(generator.validationFuncFromRules(g.in, groupName, rules, nil))
}

// paramTypeName is the type name fillGoType needs for an enum parameter:
// the referenced schema, or <Op><In><Param>Enum that enums() declares for
// an inline enum. Other parameters do not use it.
func (generator *Generator) paramTypeName(opName string, p *openapi3.Parameter) string {
	pName := generator.normalizer.normalize(p.Name)
	switch {
	case len(p.Schema.Value.Enum) == 0:
		return pName
	case p.Schema.Ref != "":
		return generator.normalizer.extractNameFromRef(p.Schema.Ref)
	default:
		return generator.normalizer.normalize(opName + title(p.In) + pName + "Enum")
	}
}

func (generator *Generator) parseCalls(v variant, groups []paramGroup) []jen.Code {
	var calls []jen.Code
	for _, g := range groups {
		for _, p := range g.params {
			calls = append(calls, generator.parseParam(p))
		}

		in := title(g.in)
		calls = append(calls, jen.Id("p").Dot("Validate").Call(jen.Qual(oasPkg, "In"+in), jen.Op("&").Id("r").Dot(in), jen.Id("r").Dot(in).Dot("Validate")))
	}

	if v.body == nil {
		return calls
	}

	decode := "JSON"
	kind := generator.bodyKind(v.ct, v.body)
	switch kind {
	case media.XML:
		decode = "XML"
	case media.Binary, media.Text:
		decode = "Bytes"
	}

	calls = append(calls, jen.Id("p").Dot("Body").Call(jen.Op("&").Id("r").Dot("Body"), jen.Qual(oasPkg, decode)))
	// Bytes have nothing to check; v1 checked no octet-stream body at all.
	bytes := kind == media.Binary && (!generator.typed() || v.body.Value.Format == "binary")
	check := generator.bodyCheck(v.body)
	if decode == "Bytes" && len(v.body.Value.Enum) > 0 && !generator.shouldUseExternalTypeAlias(v.body.Value) {
		// Bytes only converts the text; the enum checks it here.
		check = jen.Id("r").Dot("Body").Dot("Check")
	}

	if !bytes && !generator.typee.getXGoSkipValidation(v.body.Value) {
		calls = append(calls, jen.Id("p").Dot("Validate").Call(jen.Qual(oasPkg, "InBody"), jen.Op("&").Id("r").Dot("Body"), check))
	}

	return calls
}

// bodyCheck is the check of the body. A generated struct has a Validate
// with all its rules. Other types get the rules of the schema, then the
// Validate of the type, which ozzo calls when the type has one. A body
// without rules goes by pointer, so a Validate with a pointer receiver runs
// as well.
func (generator *Generator) bodyCheck(schema *openapi3.SchemaRef) jen.Code {
	body := jen.Id("r").Dot("Body")
	s := schema.Value
	if len(s.Properties) > 0 && !(generator.config.PrioritizeXGoType && generator.typee.hasXGoType(s)) {
		return body.Dot("Validate")
	}

	rules := generator.valueRules(body, schema, true)
	value := jen.Op("&").Add(body.Clone())
	if len(rules) > 0 {
		value = body.Clone()
	}

	return jen.Func().Params().Error().Block(jen.Return(jen.Qual(ozzoPkg, "Validate").Call(append([]jen.Code{value}, rules...)...)))
}

// parseParam is one line of parse: where the parameter is, where it goes,
// how its text becomes the field type, and the checks before that.
func (generator *Generator) parseParam(p *openapi3.Parameter) jen.Code {
	method, ok := map[string]string{"header": "Header", "path": "Path", "query": "Query"}[p.In]
	if !ok {
		panic(fmt.Sprintf("parameter %s: parameters in %s are not supported", p.Name, p.In))
	}

	in := jen.Qual(oasPkg, "In"+title(p.In))
	dst := jen.Op("&").Id("r").Dot(title(p.In)).Dot(generator.normalizer.normalize(p.Name))
	schema := p.Schema.Value

	if isSchemaType(schema.Type, "array") && schema.Items != nil {
		conv := generator.itemConv(p.Name, schema.Items)
		if conv == nil {
			return jen.Null()
		}

		check := jen.Qual(oasPkg, "Optional")
		if p.Required {
			check = jen.Qual(oasPkg, "Required")
		} else if text, ok, _ := generator.paramDefault(p); ok {
			check = jen.Qual(oasPkg, "OrDefault").Call(jen.Lit(text))
		}

		if p.In == "query" && (p.Explode == nil || *p.Explode) {
			return jen.Id("p").Dot("QueryAll").Call(jen.Lit(p.Name), dst, conv, check)
		}

		return jen.Id("p").Dot("List").Call(in, jen.Lit(p.Name), dst, conv, check)
	}

	conv, skipEmpty := generator.valueConv(p.Name, p.Schema)
	if conv == nil {
		return jen.Null()
	}

	pointer := generator.typee.getXGoPointer(schema)

	// Values that cannot be empty skip an empty optional parameter; strings
	// and integers are converted even when empty and fail only when
	// required, as in v1. A pointer stays nil when the parameter is absent.
	// A converter may take "", as an x-go-type-string-parse may, so
	// without -compat a required parameter is checked whatever converts it.
	// v1 left that to the converter.
	var checks []jen.Code
	text, hasDefault, _ := generator.paramDefault(p)
	switch {
	case hasDefault:
		checks = append(checks, jen.Qual(oasPkg, "OrDefault").Call(jen.Lit(text)))
	case !p.Required && (skipEmpty || pointer):
		checks = append(checks, jen.Qual(oasPkg, "Optional"))
	case p.Required && (!skipEmpty || generator.typed()):
		checks = append(checks, jen.Qual(oasPkg, "Required"))
	}

	// -compat matches the text while parsing, as v1 did, "" too. Without
	// it the Validate of the group matches the pattern after the length,
	// so a long value fails on its length before a regex reads it.
	if !generator.typed() && isSchemaType(schema.Type, "string") && len(schema.Enum) == 0 && !generator.typee.isCustomType(schema) {
		if re := generator.regex(schema); re != nil {
			checks = append(checks, jen.Qual(oasPkg, "Match").Call(re))
		}
	}

	// The rules skip a zero, as they cannot tell it from a value that is
	// not sent; the parser can, so a sent 0 that the bounds reject fails.
	number := isSchemaType(schema.Type, "integer") || isSchemaType(schema.Type, "number")
	if number && generator.typed() && !p.Required && !pointer && len(schema.Enum) == 0 && !generator.typee.isCustomType(schema) && excludesZero(schema) {
		checks = append(checks, jen.Qual(oasPkg, "NonZero"))
	}

	if pointer {
		return jen.Id("p").Dot("Ptr").Call(append([]jen.Code{in, jen.Lit(p.Name), dst, conv}, checks...)...)
	}

	return jen.Id("p").Dot(method).Call(append([]jen.Code{jen.Lit(p.Name), dst, conv}, checks...)...)
}

// valueConv returns the converter of one parameter value and whether an
// empty optional value keeps the zero value instead of being converted.
func (generator *Generator) valueConv(name string, ref *openapi3.SchemaRef) (jen.Code, bool) {
	schema := ref.Value
	// The parser of an x-go-type reads the text of any schema type: a
	// number on the wire may be a struct in Go. v1 called it for a string
	// only, and wrote code that did not compile for other types.
	if pkg, fn, ok := generator.typee.getXGoTypeStringParse(schema); ok {
		// The parse function may take any instead of string, as
		// cast.ToTimeE does, so it is called the way v1 called it.
		fieldType := jen.Null()
		generator.typee.fillValueType(fieldType, "", generator.normalizer.normalize(name), ref, false)
		parse := jen.Qual(pkg, fn)
		if pkg == "" {
			// A function of the generated package.
			parse = jen.Id(fn)
		}

		return jen.Func().Params(jen.Id("raw").String()).Params(fieldType, jen.Error()).
			Block(jen.Return(parse.Call(jen.Id("raw")))), true
	}

	if generator.typee.isCustomType(schema) {
		switch schema.Format {
		case "uuid":
			return jen.Qual("github.com/google/uuid", "Parse"), true
		case "iso4217-currency-code", "iso3166-alpha-2", "iso3166-alpha-3":
			generator.parseHelpers[schema.Format] = true

			return jen.Id(codeParsers[schema.Format].fn), true
		case "byte", "binary", "json":
			return nil, false
		}
		// Other formats are plain strings. v1 dropped their value.
	}

	// The converters are generic, so a type of the spec such as Count, a
	// $ref to an integer, takes them too, and so does an x-go-type of that
	// kind. An x-go-type checks itself, as in a body, so its enum is not
	// read by oas.Enum, which needs the Check of a generated enum.
	custom := generator.typee.hasXGoType(schema)
	switch {
	case len(schema.Enum) > 0 && !custom:
		return jen.Qual(oasPkg, "Enum"), true
	case len(schema.Enum) > 0 && isSchemaType(schema.Type, "string"):
		return jen.Qual(oasPkg, "Str"), true
	case isSchemaType(schema.Type, "integer") && generator.typed():
		return jen.Qual(oasPkg, "Int"), true
	case isSchemaType(schema.Type, "integer") && (ref.Ref != "" || custom):
		// v1 did not compile: cast.ToInt into the type of the spec or
		// into the x-go-type.
		typ := jen.Null()
		generator.typee.fillValueType(typ, "", generator.normalizer.normalize(name), ref, false)
		lax := jen.Func().Params(jen.Id("v").Any()).Add(typ).Block(jen.Return(typ.Clone().Call(jen.Qual(castPkg, "ToInt").Call(jen.Id("v")))))

		return jen.Qual(oasPkg, "Lax").Call(lax), false
	case isSchemaType(schema.Type, "integer"):
		// v1 read a value that is not a number as 0.
		return jen.Qual(oasPkg, "Lax").Call(jen.Qual(castPkg, "ToInt")), false
	case isSchemaType(schema.Type, "number"):
		return jen.Qual(oasPkg, "Float"), true
	case isSchemaType(schema.Type, "boolean"):
		return jen.Qual(oasPkg, "Bool"), true
	}

	return jen.Qual(oasPkg, "Str"), false
}

// itemConv is the converter of one list item. v1 had no lists, so an item
// that is not a number fails instead of becoming zero.
func (generator *Generator) itemConv(name string, items *openapi3.SchemaRef) jen.Code {
	if isSchemaType(items.Value.Type, "integer") && len(items.Value.Enum) == 0 && !generator.typee.isCustomType(items.Value) {
		return jen.Qual(oasPkg, "Int")
	}

	conv, _ := generator.valueConv(name, items)

	return conv
}

func (generator *Generator) useGenerics(op *openapi3.Operation) bool {
	if v, ok := op.Extensions[goGenerics]; ok && v != nil {
		return parseExtensionBool(v)
	}

	return generator.config.DefaultGenerics
}

// scopesOf is the Scopes field of an operation, or nil when no scheme
// lists scopes. A scheme in several branches is one key. Without -compat
// Check has made sure it has the same scopes in every branch; with -compat,
// whose guards get no scopes, as in v1, a scheme with other scopes in
// another branch gets none.
func (generator *Generator) scopesOf(o operation) jen.Code {
	lists := map[string][]string{}
	mixed := map[string]bool{}
	for _, requirement := range *o.security {
		for key, list := range requirement {
			if prev, ok := lists[key]; ok && !slices.Equal(prev, list) {
				mixed[key] = true
			}

			lists[key] = list
		}
	}

	dict := jen.Dict{}
	for _, key := range sortedMapKeys(lists) {
		if len(lists[key]) == 0 || mixed[key] {
			continue
		}

		scopes := make([]jen.Code, 0, len(lists[key]))
		for _, s := range lists[key] {
			scopes = append(scopes, jen.Lit(s))
		}

		dict[jen.Id(generator.normalizer.schemeConst(key))] = jen.Values(scopes...)
	}

	if len(dict) == 0 {
		return nil
	}

	return jen.Map(jen.Qual(oasPkg, "SecurityScheme")).Index().String().Values(dict)
}

// hasResponseContent is false when no response declares a body; the body of
// such an operation is never written.
func hasResponseContent(op *openapi3.Operation) bool {
	if op.Responses == nil {
		return false
	}

	for _, resp := range op.Responses.Map() {
		if len(resp.Value.Content) > 0 {
			return true
		}
	}

	return false
}

// operationExtensions writes the x-* keys of op, except x-go-* and
// x-audience (it is Operation.Audience), as a map of JSON values, or nil when
// there are none.
func operationExtensions(op *openapi3.Operation) jen.Code {
	var values []jen.Code
	for _, key := range sortedMapKeys(op.Extensions) {
		// The keys the generator reads are in the generated code already.
		if !strings.HasPrefix(key, "x-") || strings.HasPrefix(key, "x-go-") || slices.Contains([]string{xAudience, xLog, xTrace}, key) {
			continue
		}

		raw, err := json.Marshal(op.Extensions[key])
		if err != nil {
			panic(fmt.Sprintf("operation extension %s: %v", key, err))
		}

		values = append(values, jen.Lit(key).Op(":").Qual("encoding/json", "RawMessage").Call(jen.Lit(string(raw))))
	}

	if len(values) == 0 {
		return nil
	}

	return jen.Map(jen.String()).Qual("encoding/json", "RawMessage").Values(values...)
}

// parseHelper is a parser of a go-types code. Qual, not text: the file
// imports the package only for a name it uses.
func parseHelper(p struct{ fn, pkg, name, by string }) jen.Code {
	return jen.Func().Id(p.fn).Params(jen.Id("raw").String()).Params(jen.Qual(p.pkg, p.name), jen.Error()).Block(
		jen.List(jen.Id("c"), jen.Err()).Op(":=").Qual(p.pkg, p.by).Call(jen.Id("raw")),
		jen.Line(),
		jen.Return(jen.Id("c").Dot(p.name).Call(), jen.Err()),
	)
}
