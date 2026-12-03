package generator

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"slices"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
)

const (
	goSteps        = "x-go-steps"
	beforeSecurity = "beforeSecurity"
	afterSecurity  = "afterSecurity"
)

// stepDecl is a step of components.x-go-steps that some operation uses:
// where it runs, the Go type of its result and what its input reads.
type stepDecl struct {
	name   string
	at     string
	result *jen.Statement
	shared []sharedParam
	// schemes are the security schemes that every operation under an
	// afterSecurity step has; the step reads what their guards learned.
	schemes []string
}

// stepUse is a step in the list of an operation, with its arguments.
type stepUse struct {
	name string
	args []string
}

// stepDecls reads components.x-go-steps: name to {at, x-go-type}.
func stepDecls(swagger *openapi3.T) (map[string]*stepDecl, error) {
	v, ok := swagger.Components.Extensions[goSteps]
	if !ok {
		return nil, nil
	}

	var raw map[string]struct {
		At     string `json:"at"`
		GoType string `json:"x-go-type"`
	}
	if err := decodeStrict(v, &raw); err != nil {
		return nil, fmt.Errorf("components.x-go-steps maps a step name to {at, x-go-type}: %w", err)
	}

	out := make(map[string]*stepDecl, len(raw))
	var errs []error
	for _, name := range sortedMapKeys(raw) {
		d := raw[name]
		if !token.IsIdentifier(name) || !token.IsExported(name) {
			errs = append(errs, fmt.Errorf("components.x-go-steps: step name %q is not an exported Go name", name))

			continue
		}

		decl := &stepDecl{name: name, at: d.At}
		switch d.At {
		case "":
			decl.at = afterSecurity
		case beforeSecurity, afterSecurity:
		default:
			errs = append(errs, fmt.Errorf("components.x-go-steps: step %s: at is %q, not %s or %s", name, d.At, beforeSecurity, afterSecurity))
		}

		if d.GoType != "" {
			decl.result = qualified(d.GoType)
		}

		out[name] = decl
	}

	return out, errors.Join(errs...)
}

// stepsOf is the list of steps of an operation: the steps of the spec
// without the ones the operation turns off with false, then the steps of
// the operation.
func stepsOf(swagger *openapi3.T, op *openapi3.Operation) ([]stepUse, error) {
	root, _, err := stepList(swagger.Extensions[goSteps], false)
	if err != nil {
		return nil, fmt.Errorf("x-go-steps of the spec: %w", err)
	}

	own, off, err := stepList(op.Extensions[goSteps], true)
	if err != nil {
		return nil, fmt.Errorf("x-go-steps: %w", err)
	}

	for _, name := range off {
		if !slices.ContainsFunc(root, func(u stepUse) bool { return u.name == name }) {
			return nil, fmt.Errorf("x-go-steps: %s: false turns off a step of the spec, and the spec does not list it", name)
		}
	}

	out := slices.DeleteFunc(root, func(u stepUse) bool { return slices.Contains(off, u.name) })
	for _, u := range own {
		if slices.ContainsFunc(out, func(prev stepUse) bool { return prev.name == u.name }) {
			return nil, fmt.Errorf("x-go-steps: step %s is listed twice", u.name)
		}

		out = append(out, u)
	}

	return out, nil
}

// stepList reads one x-go-steps list. An entry is a name, or a map of one
// name to its arguments (a list of strings) or, on an operation, to false.
func stepList(v any, offAllowed bool) ([]stepUse, []string, error) {
	if v == nil {
		return nil, nil, nil
	}

	var entries []json.RawMessage
	if err := decodeStrict(v, &entries); err != nil {
		return nil, nil, fmt.Errorf("a list of step names: %w", err)
	}

	var uses []stepUse
	var off []string
	for _, raw := range entries {
		var name string
		if json.Unmarshal(raw, &name) == nil {
			uses = append(uses, stepUse{name: name})

			continue
		}

		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil || len(m) != 1 {
			return nil, nil, fmt.Errorf("entry %s is not a name or {name: [arguments]}", raw)
		}

		for name, arg := range m {
			var args []string
			switch {
			case string(arg) == "false" && offAllowed:
				off = append(off, name)
			case string(arg) == "false":
				return nil, nil, fmt.Errorf("step %s: false turns a step off only on an operation", name)
			case json.Unmarshal(arg, &args) == nil:
				uses = append(uses, stepUse{name: name, args: args})
			default:
				return nil, nil, fmt.Errorf("step %s: %s is not a list of strings or false", name, arg)
			}
		}
	}

	return uses, off, nil
}

// stepRules checks x-go-steps: every name is declared, and steps need typed
// security, since a step after security reads what the guards learned.
func (generator *Generator) stepRules(swagger *openapi3.T, ops []operation) []error {
	decls, err := stepDecls(swagger)
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}

	used := decls != nil || swagger.Extensions[goSteps] != nil
	for _, o := range ops {
		uses, err := stepsOf(swagger, o.op)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", o.method, o.path, err))

			continue
		}

		used = used || len(uses) > 0
		for _, u := range uses {
			if _, ok := decls[u.name]; !ok {
				errs = append(errs, fmt.Errorf("%s %s: x-go-steps: step %s is not declared in components.x-go-steps", o.method, o.path, u.name))
			}
		}
	}

	if used && !generator.typed() {
		errs = append(errs, errors.New("x-go-steps needs typed security: generate without -compat"))
	}

	return errs
}

// usedSteps are the declared steps that some operation lists, with the
// parameters and schemes all their operations share.
func (generator *Generator) usedSteps(swagger *openapi3.T, ops []operation) map[string]*stepDecl {
	decls, _ := stepDecls(swagger)
	under := map[string][]operation{}
	for _, o := range ops {
		for _, u := range o.steps {
			under[u.name] = append(under[u.name], o)
		}
	}

	out := map[string]*stepDecl{}
	for name, list := range under {
		d := decls[name]
		d.shared = generator.sharedParams(list)
		if d.at == afterSecurity {
			d.schemes = list[0].schemes()
			for _, o := range list[1:] {
				keys := o.schemes()
				d.schemes = slices.DeleteFunc(d.schemes, func(k string) bool { return !slices.Contains(keys, k) })
			}
		}

		out[name] = d
	}

	return out
}

// stepsCode is Steps, the input of each step and requireSteps.
func (generator *Generator) stepsCode() jen.Code {
	var fields, types, requires []jen.Code
	for _, name := range sortedMapKeys(generator.steps) {
		d := generator.steps[name]
		input := name + "StepInput"
		generator.declare(input, "input of step "+name)
		fields = append(fields, jen.Id(name).Qual(oasPkg, "Step").Types(jen.Id(input), d.resultType()))
		types = append(types, generator.stepInput(input, d))
		requires = append(requires, jen.Id("m").Dot("Require").Call(jen.Lit("Steps."+name), jen.Id("s").Dot(name).Op("!=").Nil()))
	}

	generator.declare("Steps", "x-go-steps")

	return jen.Comment("Steps has the code of each step of x-go-steps. A step is written once and").Line().
		Comment("runs on every operation that lists it.").Line().
		Type().Id("Steps").Struct(fields...).Line().Line().
		Add(generator.normalizer.doubleLineAfterEachElement(types...)...).
		Func().Id("requireSteps").Params(jen.Id("m").Op("*").Qual(oasPkg, "Mux"), jen.Id("s").Id("Steps")).Block(requires...)
}

func (generator *Generator) stepInput(name string, d *stepDecl) jen.Code {
	methods := []jen.Code{jen.Qual(oasPkg, "Input")}
	for _, p := range d.shared {
		methods = append(methods, jen.Id(p.getter).Params().Add(p.typ))
	}

	for _, key := range d.schemes {
		methods = append(methods, jen.Id("Security"+strings.Title(key)).Params().Params(generator.inputs[key].who, jen.Bool()))
	}

	what := "the parameters they all have"
	if d.at == afterSecurity {
		what += " and what their guards learned"
	}

	return jen.Comment(name + " is what every operation with the step " + d.name + " gives it:").Line().
		Comment(what + ".").Line().
		Comment("A step that needs more does not compile.").Line().
		Type().Id(name).Interface(methods...)
}

func (d *stepDecl) resultType() *jen.Statement {
	if d.result == nil {
		return jen.Struct()
	}

	return jen.Null().Add(d.result)
}

// stepsField is the Steps field of a request: the result of each step of
// the operation that has a type.
func (generator *Generator) stepsField(o operation) jen.Code {
	var fields []jen.Code
	for _, u := range o.steps {
		if d := generator.steps[u.name]; d.result != nil {
			fields = append(fields, jen.Id(u.name).Add(d.result))
		}
	}

	if len(fields) == 0 {
		return nil
	}

	return jen.Id("Steps").Struct(fields...)
}

// securityGetters let the request give an afterSecurity step what each
// guard learned, as a copy, and false when the guard did not run.
func (generator *Generator) securityGetters(o operation, request string) []jen.Code {
	if !slices.ContainsFunc(o.steps, func(u stepUse) bool { return generator.steps[u.name].at == afterSecurity }) {
		return nil
	}

	var code []jen.Code
	for _, key := range o.schemes() {
		field := strings.Title(key)
		who := generator.inputs[key].who
		get := jen.Id("r").Dot("Security").Dot(field)
		body := []jen.Code{jen.Return(get, jen.True())}
		if !generator.requires(o, key) {
			body = []jen.Code{
				jen.If(get.Clone().Op("==").Nil()).Block(
					jen.Var().Id("zero").Add(who),
					jen.Line().Return(jen.Id("zero"), jen.False()),
				),
				jen.Line().Return(jen.Op("*").Add(get.Clone()), jen.True()),
			}
		}

		code = append(code, jen.Func().Params(jen.Id("r").Op("*").Id(request)).Id("Security"+field).Params().Params(who, jen.Bool()).Block(body...))
	}

	return code
}

// stepChain binds the steps of the operation to the route of one request
// shape, and declares the statuses they may answer with.
func (generator *Generator) stepChain(o operation, request string) *jen.Statement {
	chain := jen.Null()
	if len(o.steps) == 0 {
		return chain
	}

	for _, u := range o.steps {
		d := generator.steps[u.name]
		at := "AfterSecurity"
		if d.at == beforeSecurity {
			at = "BeforeSecurity"
		}

		args := jen.Nil()
		if len(u.args) > 0 {
			lits := make([]jen.Code, len(u.args))
			for i, a := range u.args {
				lits[i] = jen.Lit(a)
			}

			args = jen.Index().String().Values(lits...)
		}

		dst := jen.Nil()
		if d.result != nil {
			dst = jen.Op("&").Id("r").Dot("Steps").Dot(u.name)
		}

		chain.Op(".").Line().Id("Step").Call(
			jen.Lit(u.name),
			jen.Qual(oasPkg, at),
			args,
			jen.Id("st").Dot(u.name),
			jen.Func().Params(jen.Id("r").Op("*").Id(request)).Params(jen.Id(u.name+"StepInput"), jen.Op("*").Add(d.resultType())).
				Block(jen.Return(jen.Id("r"), dst)),
		)
	}

	return chain.Op(".").Line().Id("Answers").Call(generator.answerStatuses(o)...)
}

// answerStatuses are the statuses of the operation with their content types
// and headers, as oas.Status values.
func (generator *Generator) answerStatuses(o operation) []jen.Code {
	if o.op.Responses == nil {
		return nil
	}

	var out []jen.Code
	for _, entry := range sortedMapEntries(o.op.Responses.Map()) {
		code := 0
		if entry.Key != "default" {
			code = mustParseStatusCode(entry.Key)
		}

		args := []jen.Code{jen.Lit(code)}
		for _, ct := range sortedMapKeys(entry.Value.Value.Content) {
			args = append(args, jen.Lit(ct))
		}

		s := jen.Qual(oasPkg, "Status").Call(args...)
		if names := declaredHeaders(entry.Value.Value); len(names) > 0 {
			lits := make([]jen.Code, len(names))
			for i, n := range names {
				lits[i] = jen.Lit(n)
			}

			s.Dot("Headers").Call(lits...)
		}

		out = append(out, s)
	}

	return out
}

// declaredHeaders are the headers a response declares that a finisher or a
// step answer may set. Set-Cookie and Content-Encoding stay with the
// handler.
func declaredHeaders(resp *openapi3.Response) []string {
	var out []string
	for _, name := range sortedMapKeys(resp.Headers) {
		if l := strings.ToLower(name); l != "set-cookie" && l != "content-encoding" {
			out = append(out, name)
		}
	}

	return out
}

// stepped is true when an operation of the tag has steps.
func stepped(ops []operation) bool {
	return slices.ContainsFunc(ops, func(o operation) bool { return len(o.steps) > 0 })
}
