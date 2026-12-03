package generator

import (
	"slices"
	"strings"

	"github.com/dave/jennifer/jen"
)

// failStatus is a status from 400 up, or "default" (code 0), that a
// failure of an operation can take. body is the Go type of its body, or ""
// when the status has none; headers are the headers it declares, which a
// finisher may set.
type failStatus struct {
	code    int
	ct      string
	body    string
	headers []string
}

// failStatuses lists the failure statuses of o in spec order. A status with
// several content types uses application/json when it has it, else the
// first one. A byte body is not built from a failure: the status goes
// without a body.
func (generator *Generator) failStatuses(o operation) []failStatus {
	if o.op.Responses == nil {
		return nil
	}

	var out []failStatus
	for _, entry := range sortedMapEntries(o.op.Responses.Map()) {
		code := 0
		if entry.Key != "default" {
			code = mustParseStatusCode(entry.Key)
			if code < 400 {
				continue
			}
		}

		fs := failStatus{code: code}
		resp := entry.Value.Value
		for _, name := range sortedMapKeys(resp.Headers) {
			if l := strings.ToLower(name); l != "set-cookie" && l != "content-encoding" {
				fs.headers = append(fs.headers, name)
			}
		}

		cts := sortedMapKeys(resp.Content)
		if slices.Contains(cts, "application/json") {
			cts = []string{"application/json"}
		}

		if len(cts) > 0 && cts[0] != octetStream {
			fs.ct = cts[0]
			if ref := resp.Content[fs.ct].Schema.Ref; ref != "" {
				fs.body = generator.normalizer.extractNameFromRef(ref)
			} else {
				fs.body = generator.inlineResponseBodyTypeName(o.name, entry.Key, fs.ct)
			}
		}

		out = append(out, fs)
	}

	return out
}

// errorBodies is the sorted set of body types of all failure statuses.
func (generator *Generator) errorBodies(ops []operation) []string {
	var names []string
	for _, o := range ops {
		for _, fs := range generator.failStatuses(o) {
			if fs.body != "" && !slices.Contains(names, fs.body) {
				names = append(names, fs.body)
			}
		}
	}

	slices.Sort(names)

	return names
}

// failuresInterface is the strategy of the service for failed requests:
// Respond picks the failure, and one method per body type builds the body,
// so a body type the service does not build does not compile.
func (generator *Generator) failuresInterface(names []string) jen.Code {
	generator.declare("Failures", "the failure responder of the spec")
	methods := make([]jen.Code, 0, len(names)+1)
	methods = append(methods, jen.Qual(oasPkg, "FailureResponder"))
	for _, name := range names {
		methods = append(methods, jen.Id(name).Params(
			jen.Id("ctx").Qual("context", "Context"),
			jen.Id("op").Qual(oasPkg, "Operation"),
			jen.Id("f").Qual(oasPkg, "Failure"),
		).Qual(generator.config.ComponentsPackage, name))
	}

	return jen.Comment("Failures answers failed requests. Respond picks the failure the client").Line().
		Comment("gets and what it shows; one method per error body type of the spec").Line().
		Comment("builds the body.").Line().
		Type().Id("Failures").Interface(methods...)
}

// failArgs are the failure statuses of o as arguments of oas.Handle.
func (generator *Generator) failArgs(o operation) []jen.Code {
	statuses := generator.failStatuses(o)
	args := make([]jen.Code, 0, len(statuses))
	for _, fs := range statuses {
		arg := jen.Qual(oasPkg, "Fails").Call(jen.Lit(fs.code))
		if fs.body != "" {
			arg = arg.Dot("Body").Call(jen.Lit(fs.ct), jen.Id("e"), jen.Id("Failures").Dot(fs.body))
		}

		if len(fs.headers) > 0 {
			names := make([]jen.Code, 0, len(fs.headers))
			for _, name := range fs.headers {
				names = append(names, jen.Lit(name))
			}

			arg = arg.Dot("Headers").Call(names...)
		}

		args = append(args, arg)
	}

	return args
}

// audienceConst is the oas constant of an x-audience value:
// component-internal is oas.ComponentInternal.
func audienceConst(audience string) jen.Code {
	parts := strings.Split(audience, "-")
	for i, p := range parts {
		parts[i] = strings.Title(p)
	}

	return jen.Qual(oasPkg, strings.Join(parts, ""))
}
