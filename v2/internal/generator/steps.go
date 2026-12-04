package generator

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
)

const (
	goSteps        = "x-go-steps"
	goIdempotency  = "x-go-idempotency"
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
	// earlier are the steps with a result that run before this one on every
	// operation that lists it; the step reads their results.
	earlier []string
	// idem is true for a group of x-go-idempotency.
	idem bool
}

// stepUse is a step in the list of an operation, with its arguments.
type stepUse struct {
	name string
	args []string
	idem *idemUse
}

// idemUse is the x-go-idempotency of an operation: the statuses of a busy
// key and of a key used for another request.
type idemUse struct {
	busy     int
	mismatch int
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
			if err := goTypeExpr(d.GoType); err != nil {
				errs = append(errs, fmt.Errorf("components.x-go-steps: step %s: x-go-type: %w", name, err))
			}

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

	idem, err := idemOf(op)
	if err != nil || idem == nil {
		return out, err
	}

	if slices.ContainsFunc(out, func(prev stepUse) bool { return prev.name == idem.name }) {
		return nil, fmt.Errorf("x-go-idempotency: %s is also a step of the operation", idem.name)
	}

	// The group runs last, right before the handler, so the response it
	// keeps is the one of the handler.
	return append(out, *idem), nil
}

// idemOf reads the x-go-idempotency of an operation: a group name, or
// {name, busy, mismatch}. The statuses default to the IETF
// Idempotency-Key draft: 409 and 422.
func idemOf(op *openapi3.Operation) (*stepUse, error) {
	v, ok := op.Extensions[goIdempotency]
	if !ok {
		return nil, nil
	}

	cfg := struct {
		Name     string `json:"name"`
		Busy     int    `json:"busy"`
		Mismatch int    `json:"mismatch"`
	}{Busy: 409, Mismatch: 422}
	if err := decodeStrict(v, &cfg.Name); err != nil {
		if err := decodeStrict(v, &cfg); err != nil {
			return nil, fmt.Errorf("x-go-idempotency is a group name or {name, busy, mismatch}: %w", err)
		}
	}

	switch {
	case !token.IsIdentifier(cfg.Name) || !token.IsExported(cfg.Name):
		return nil, fmt.Errorf("x-go-idempotency: group name %q is not an exported Go name", cfg.Name)
	case cfg.Busy < 400 || cfg.Busy > 599, cfg.Mismatch < 400 || cfg.Mismatch > 599:
		return nil, fmt.Errorf("x-go-idempotency: %s: busy %d and mismatch %d must be statuses from 400 to 599", cfg.Name, cfg.Busy, cfg.Mismatch)
	}

	return &stepUse{name: cfg.Name, idem: &idemUse{busy: cfg.Busy, mismatch: cfg.Mismatch}}, nil
}

// idemRules checks that the operation declares the statuses of its group,
// itself or through "default", and that the group is not a step.
func idemRules(o operation, u stepUse, decls map[string]*stepDecl) []error {
	var errs []error
	if _, ok := decls[u.name]; ok {
		errs = append(errs, fmt.Errorf("%s %s: x-go-idempotency: %s is also a step of components.x-go-steps", o.method, o.path, u.name))
	}

	for _, status := range []int{u.idem.busy, u.idem.mismatch} {
		if o.op.Responses.Value(strconv.Itoa(status)) == nil && o.op.Responses.Default() == nil {
			errs = append(errs, fmt.Errorf("%s %s: x-go-idempotency: %s answers with %d, and the operation declares neither %d nor default", o.method, o.path, u.name, status, status))
		}
	}

	return errs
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
			if u.idem != nil {
				errs = append(errs, idemRules(o, u, decls)...)

				continue
			}

			if _, ok := decls[u.name]; !ok {
				errs = append(errs, fmt.Errorf("%s %s: x-go-steps: step %s is not declared in components.x-go-steps", o.method, o.path, u.name))
			}
		}
	}

	if used && !generator.typed() {
		errs = append(errs, errors.New("x-go-steps and x-go-idempotency need typed security: generate without -compat"))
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
		if d == nil {
			d = &stepDecl{name: name, at: afterSecurity, idem: true}
		}

		d.shared = generator.sharedParams(list)
		d.earlier = earlierSteps(name, list, decls)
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
		types = append(types, generator.stepInput(input, d))
		if d.idem {
			fields = append(fields, jen.Id(name).Qual(oasPkg, "Idempotency").Types(jen.Id(input)))
			for _, f := range []string{"Key", "Store"} {
				requires = append(requires, jen.Id("m").Dot("Require").Call(jen.Lit("Steps."+name+"."+f), jen.Id("s").Dot(name).Dot(f).Op("!=").Nil()))
			}

			continue
		}

		fields = append(fields, jen.Id(name).Qual(oasPkg, "Step").Types(jen.Id(input), d.resultType()))
		requires = append(requires, jen.Id("m").Dot("Require").Call(jen.Lit("Steps."+name), jen.Id("s").Dot(name).Op("!=").Nil()))
	}

	generator.declare("Steps", "x-go-steps")

	return jen.Comment("Steps has the code of each step of x-go-steps and of each group of").Line().
		Comment("x-go-idempotency. It is written once and runs on every operation that").Line().
		Comment("lists it.").Line().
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
		methods = append(methods, jen.Id("Security"+schemeName(key)).Params().Params(generator.inputs[key].who, jen.Bool()))
	}

	for _, p := range generator.stepResults(d.earlier) {
		methods = append(methods, jen.Id(p.getter).Params().Add(p.typ))
	}

	kind := "the step "
	if d.idem {
		kind = "the idempotency group "
	}

	what := "the parameters they all have"
	if len(d.earlier) > 0 {
		what += ", the results of the steps before it"
	}

	if d.at == afterSecurity {
		what += " and what their guards learned"
	}

	return jen.Comment(name + " is what every operation with " + kind + d.name + " gives it:").Line().
		Comment(what + ".").Line().
		Comment("A step that needs more does not compile.").Line().
		Type().Id(name).Interface(methods...)
}

// stepResults are getters of the results of the steps, for the input of a
// step that runs after them.
func (generator *Generator) stepResults(names []string) []sharedParam {
	out := make([]sharedParam, 0, len(names))
	for _, name := range names {
		out = append(out, sharedParam{getter: "Step" + name, group: "Steps", field: name, typ: generator.steps[name].result, key: "step " + name})
	}

	return out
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
		field := schemeName(key)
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
// shape.
func (generator *Generator) stepChain(o operation, request string) *jen.Statement {
	chain := jen.Null()
	if len(o.steps) == 0 {
		return chain
	}

	for _, u := range o.steps {
		d := generator.steps[u.name]
		if u.idem != nil {
			chain.Op(".").Line().Id("Idempotent").Call(
				jen.Lit(u.name),
				jen.Id("st").Dot(u.name),
				jen.Lit(u.idem.busy),
				jen.Lit(u.idem.mismatch),
				jen.Func().Params(jen.Id("r").Op("*").Id(request)).Id(u.name+"StepInput").Block(jen.Return(jen.Id("r"))),
			)

			continue
		}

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

	return chain
}

// answers declares the statuses of the operation for the answers of its
// steps and for the free response of x-go-generics. With -compat the free
// response may send the rest too, as v1 did.
func (generator *Generator) answers(o operation) *jen.Statement {
	free := generator.useGenerics(o.op)
	if len(o.steps) == 0 && !free {
		return jen.Null()
	}

	chain := jen.Op(".").Line().Id("Answers").Call(generator.answerStatuses(o)...)
	if free && generator.config.Compat {
		chain.Op(".").Line().Id("Free").Call()
	}

	return chain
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

		if slices.ContainsFunc(sortedMapKeys(entry.Value.Value.Headers), func(name string) bool { return strings.EqualFold(name, "Set-Cookie") }) {
			s.Dot("Cookies").Call()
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

// earlierSteps are the steps with a result that run before the step on
// every operation that lists it, so its input may read their results.
func earlierSteps(name string, ops []operation, decls map[string]*stepDecl) []string {
	var out []string
	for i, o := range ops {
		var before []string
		for _, u := range runOrder(o, decls) {
			if u.name == name {
				break
			}

			if d := decls[u.name]; d != nil && d.result != nil {
				before = append(before, u.name)
			}
		}

		if i == 0 {
			out = before

			continue
		}

		out = slices.DeleteFunc(out, func(n string) bool { return !slices.Contains(before, n) })
	}

	slices.Sort(out)

	return out
}

// runOrder is the order in which the steps of an operation run: the steps
// at beforeSecurity, then the others, each in the order of the list.
func runOrder(o operation, decls map[string]*stepDecl) []stepUse {
	rank := func(u stepUse) int {
		if d := decls[u.name]; d != nil && d.at == beforeSecurity {
			return 0
		}

		return 1
	}

	out := slices.Clone(o.steps)
	slices.SortStableFunc(out, func(a, b stepUse) int { return rank(a) - rank(b) })

	return out
}
