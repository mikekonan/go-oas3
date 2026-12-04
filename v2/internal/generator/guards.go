package generator

import (
	"fmt"
	"go/token"
	"slices"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
)

// schemeInput is a security scheme without -compat: what its guard learns
// and the parameters that every operation under it shares.
type schemeInput struct {
	key    string
	who    *jen.Statement
	shared []sharedParam
}

// sharedParam is a parameter that every operation under a scheme has with
// the same location, name and Go type. The input of the scheme reads it
// through a getter of the request.
type sharedParam struct {
	getter string
	group  string
	field  string
	typ    *jen.Statement
	key    string
}

// typed is true when security is checked by typed guards: always without
// -compat.
func (generator *Generator) typed() bool {
	return !generator.config.Compat
}

// security of an operation: its own, else the one of the spec. v1 read only
// the operation, so -compat does too.
func (generator *Generator) securityOf(swagger *openapi3.T, op *openapi3.Operation) *openapi3.SecurityRequirements {
	if op.Security != nil || !generator.typed() || swagger.Security == nil {
		return op.Security
	}

	return &swagger.Security
}

// schemeInputs are the schemes that some operation uses, by spec key.
func (generator *Generator) schemeInputs(swagger *openapi3.T, ops []operation) map[string]*schemeInput {
	under := map[string][]operation{}
	for _, o := range ops {
		for _, key := range o.schemes() {
			under[key] = append(under[key], o)
		}
	}

	inputs := make(map[string]*schemeInput, len(under))
	for key, scheme := range under {
		in := &schemeInput{key: key, who: jen.String(), shared: generator.sharedParams(scheme)}
		if s, ok := swagger.Components.SecuritySchemes[key]; ok && s.Value != nil {
			if v, ok := s.Value.Extensions[goType]; ok {
				in.who = qualified(parseExtensionString(v))
			}
		}

		inputs[key] = in
	}

	return inputs
}

// sharedParams are the parameters all ops have alike. Two of them with the
// same getter name are left out: the input could not tell them apart.
func (generator *Generator) sharedParams(ops []operation) []sharedParam {
	shared := generator.params(ops[0])
	for _, o := range ops[1:] {
		keys := map[string]bool{}
		for _, p := range generator.params(o) {
			keys[p.key] = true
		}

		shared = slices.DeleteFunc(shared, func(p sharedParam) bool { return !keys[p.key] })
	}

	return slices.DeleteFunc(slices.Clone(shared), func(p sharedParam) bool {
		return slices.ContainsFunc(shared, func(q sharedParam) bool { return q.getter == p.getter && q.key != p.key })
	})
}

func (generator *Generator) params(o operation) []sharedParam {
	out := make([]sharedParam, 0, len(o.op.Parameters))
	for _, ref := range o.op.Parameters {
		p := ref.Value
		field := generator.normalizer.normalize(p.Name)
		typ := jen.Null()
		generator.typee.fillGoType(typ, "", generator.paramTypeName(o.name, p), p.Schema, false, false)
		out = append(out, sharedParam{
			getter: "Get" + field,
			group:  title(p.In),
			field:  field,
			typ:    typ,
			key:    fmt.Sprintf("%s %s %#v", p.In, p.Name, typ),
		})
	}

	slices.SortFunc(out, func(a, b sharedParam) int { return strings.Compare(a.getter, b.getter) })

	return out
}

// schemeConst is the name of the oas.SecurityScheme constant of a scheme.
func (normalizer *Normalizer) schemeConst(key string) string {
	return "SecurityScheme" + normalizer.schemeName(key)
}

// schemeName is the Go name of a security scheme.
func (normalizer *Normalizer) schemeName(key string) string {
	return normalizer.goName(legacyScheme(key))
}

// legacyScheme is the v1 name of a security scheme: the key with its first
// letter up, or the key normalized when that is not a Go name. The key
// never goes into the code as it is.
func legacyScheme(key string) string {
	if name := title(key); token.IsIdentifier(name) {
		return name
	}

	if name := legacyName(key); token.IsIdentifier(name) {
		return name
	}

	// A key of digits only, or one that starts with a digit.
	return "Scheme" + new(Normalizer).normalize(key)
}

// guards is the security of a spec without -compat: one guard per scheme
// in SecuritySchemas, the input of each, and mountSecurity.
func (generator *Generator) guards(schemes openapi3.SecuritySchemes) jen.Code {
	var consts, fields, types []jen.Code
	registers := []jen.Code{}
	for _, entry := range sortedMapEntries(schemes) {
		name := generator.normalizer.schemeConst(entry.Key)
		generator.declare(name, "security scheme "+entry.Key)
		consts = append(consts, jen.Id(name).Qual(oasPkg, "SecurityScheme").Op("=").Lit(title(entry.Key)))

		in, ok := generator.inputs[entry.Key]
		if !ok {
			continue
		}

		field, input := generator.normalizer.schemeName(entry.Key), generator.normalizer.schemeName(entry.Key)+"Input"
		generator.declare(input, "input of security scheme "+entry.Key)
		fields = append(fields, jen.Id(field).Qual(oasPkg, "Guard").Types(jen.Id(input), jen.Null().Add(in.who)))
		types = append(types, generator.inputInterface(input, in))
		extract := generator.extractor(entry.Value.Value)
		if t := entry.Value.Value.Type; t == "oauth2" || t == "openIdConnect" {
			// Both send an access token as a bearer token.
			extract = generator.httpAuth("", "Bearer")
		}

		if extract != nil {
			registers = append(registers, jen.Id("m").Dot("Scheme").Call(jen.Id(name), extract, jen.Nil()))
		}
	}

	code := jen.Const().Defs(consts...)
	if len(fields) == 0 {
		return code
	}

	return code.Line().Line().
		Comment("SecuritySchemas has the guard of each security scheme. A guard is written").Line().
		Comment("once and checks every operation under its scheme.").Line().
		Type().Id("SecuritySchemas").Struct(fields...).Line().Line().
		Add(generator.normalizer.doubleLineAfterEachElement(types...)...).
		Func().Id("mountSecurity").Params(jen.Id("m").Op("*").Qual(oasPkg, "Mux"), jen.Id("s").Id("SecuritySchemas")).Block(registers...)
}

func (generator *Generator) inputInterface(name string, in *schemeInput) jen.Code {
	methods := []jen.Code{jen.Qual(oasPkg, "Input")}
	for _, p := range in.shared {
		methods = append(methods, jen.Id(p.getter).Params().Add(p.typ))
	}

	return jen.Comment(name + " is what every operation under " + generator.normalizer.schemeName(in.key) + " gives its guard: the").Line().
		Comment("parameters they all have. A guard that needs more does not compile.").Line().
		Type().Id(name).Interface(methods...)
}

// securityField is the Security field of a request: what each guard of the
// operation learned. A scheme that is not in every branch may not have run,
// so its field is a pointer.
func (generator *Generator) securityField(o operation) jen.Code {
	fields := make([]jen.Code, 0, len(o.schemes()))
	for _, key := range o.schemes() {
		typ := jen.Null()
		if !generator.requires(o, key) {
			typ.Op("*")
		}

		fields = append(fields, jen.Id(generator.normalizer.schemeName(key)).Add(typ.Add(generator.inputs[key].who)))
	}

	return jen.Id("Security").Struct(fields...)
}

// getters let the request implement the input of each of its schemes and
// steps. A slice or a map is a copy, so a guard or a step that changes it
// changes nothing for the handler.
func (generator *Generator) getters(o operation, request string) []jen.Code {
	var lists [][]sharedParam
	for _, key := range o.schemes() {
		lists = append(lists, generator.inputs[key].shared)
	}

	for _, u := range o.steps {
		d := generator.steps[u.name]
		lists = append(lists, d.shared, generator.stepResults(d.earlier))
	}

	seen := map[string]string{}
	var code []jen.Code
	for _, list := range lists {
		for _, p := range list {
			if prev, ok := seen[p.getter]; ok {
				if prev != p.key {
					generator.errs = append(generator.errs, fmt.Errorf("operation %s: %s reads both %s and %s", o.name, p.getter, prev, p.key))
				}

				continue
			}

			seen[p.getter] = p.key
			code = append(code, jen.Func().Params(jen.Id("r").Op("*").Id(request)).Id(p.getter).Params().Add(p.typ).
				Block(jen.Return(copied(p.typ, jen.Id("r").Dot(p.group).Dot(p.field)))))
		}
	}

	return code
}

// secure binds the guard of each scheme of the operation to its route.
func (generator *Generator) secure(o operation, request string) *jen.Statement {
	chain := jen.Null()
	for _, key := range o.schemes() {
		field := generator.normalizer.schemeName(key)
		method, who := "Secure", jen.Op("*").Add(generator.inputs[key].who)
		if !generator.requires(o, key) {
			method, who = "SecureOptional", jen.Op("**").Add(generator.inputs[key].who)
		}

		chain.Op(".").Line().Id(method).Call(
			jen.Id("SecurityScheme"+field),
			jen.Id("g").Dot(field),
			jen.Func().Params(jen.Id("r").Op("*").Id(request)).Params(jen.Id(field+"Input"), who).
				Block(jen.Return(jen.Id("r"), jen.Op("&").Id("r").Dot("Security").Dot(field))),
		)
	}

	return chain
}

// schemes are the keys of the security schemes of an operation, sorted.
func (o operation) schemes() []string {
	if o.security == nil {
		return nil
	}

	var keys []string
	for _, requirement := range *o.security {
		for key := range requirement {
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}

	slices.Sort(keys)

	return keys
}

// requires is true when every branch has the scheme, so its guard always
// ran when the handler is called. x-go-skip-security-check lets any guard
// fail.
func (generator *Generator) requires(o operation, key string) bool {
	if generator.typee.getXGoSkipSecurityCheck(o.op) {
		return false
	}

	for _, requirement := range *o.security {
		if _, ok := requirement[key]; !ok {
			return false
		}
	}

	return true
}

func (o operation) secured() bool {
	return o.security != nil && len(*o.security) > 0
}

// qualified is the Go type of an x-go-type value: path/to/pkg.Type, or a
// type of the generated package.
func qualified(goType string) *jen.Statement {
	i := strings.LastIndex(goType, ".")
	if i < 0 {
		return jen.Id(goType)
	}

	return jen.Qual(goType[:i], goType[i+1:])
}

// copied is v, or a copy of it when typ is a slice or a map. A value of a
// named type keeps its slices and maps shared.
func copied(typ *jen.Statement, v *jen.Statement) *jen.Statement {
	switch t := fmt.Sprintf("%#v", typ); {
	case strings.HasPrefix(t, "[]"):
		return jen.Qual("slices", "Clone").Call(v)
	case strings.HasPrefix(t, "map["):
		return jen.Qual("maps", "Clone").Call(v)
	}

	return v
}
