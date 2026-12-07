package generator

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// importPath is the form of a Go import path in an x-go-type value.
var importPath = regexp.MustCompile(`^[A-Za-z0-9_.~+-]+(/[A-Za-z0-9_.~+-]+)*$`)

// schemaVisit is one schema of the spec: where it is first used, and
// whether its value is seen for the first time. A $ref has its own
// extensions next to the shared value.
type schemaVisit struct {
	where string
	ref   *openapi3.SchemaRef
	fresh bool
}

// eachSchema lists every schema of the spec once per reference, nested
// ones included; the value behind several references is fresh only once.
// A schema that contains itself does not loop.
func eachSchema(swagger *openapi3.T, ops []operation) []schemaVisit {
	var out []schemaVisit
	refs := map[*openapi3.SchemaRef]bool{}
	values := map[*openapi3.Schema]bool{}

	var visit func(where string, ref *openapi3.SchemaRef)
	visit = func(where string, ref *openapi3.SchemaRef) {
		if ref == nil || refs[ref] {
			return
		}

		refs[ref] = true
		fresh := ref.Value != nil && !values[ref.Value]
		out = append(out, schemaVisit{where: where, ref: ref, fresh: fresh})
		if !fresh {
			return
		}

		s := ref.Value
		values[s] = true
		for _, name := range sortedMapKeys(s.Properties) {
			visit(where+".properties."+name, s.Properties[name])
		}

		visit(where+".items", s.Items)
		visit(where+".additionalProperties", s.AdditionalProperties.Schema)
		visit(where+".not", s.Not)
		for i, item := range s.AllOf {
			visit(fmt.Sprintf("%s.allOf[%d]", where, i), item)
		}

		for i, item := range s.OneOf {
			visit(fmt.Sprintf("%s.oneOf[%d]", where, i), item)
		}

		for i, item := range s.AnyOf {
			visit(fmt.Sprintf("%s.anyOf[%d]", where, i), item)
		}
	}

	content := func(where string, c openapi3.Content) {
		for _, ct := range sortedMapKeys(c) {
			if c[ct] != nil {
				visit(where+" "+ct, c[ct].Schema)
			}
		}
	}
	param := func(where string, p *openapi3.ParameterRef) {
		if p != nil && p.Value != nil {
			visit(where+" parameter "+p.Value.Name, p.Value.Schema)
			content(where+" parameter "+p.Value.Name, p.Value.Content)
		}
	}
	headers := func(where string, hs openapi3.Headers) {
		for _, name := range sortedMapKeys(hs) {
			if h := hs[name]; h != nil && h.Value != nil {
				visit(where+" header "+name, h.Value.Schema)
			}
		}
	}
	response := func(where string, r *openapi3.ResponseRef) {
		if r != nil && r.Value != nil {
			content(where, r.Value.Content)
			headers(where, r.Value.Headers)
		}
	}

	c := swagger.Components
	for _, name := range sortedMapKeys(c.Schemas) {
		visit("components.schemas."+name, c.Schemas[name])
	}

	for _, name := range sortedMapKeys(c.Parameters) {
		param("components.parameters."+name, c.Parameters[name])
	}

	for _, name := range sortedMapKeys(c.RequestBodies) {
		if b := c.RequestBodies[name]; b != nil && b.Value != nil {
			content("components.requestBodies."+name, b.Value.Content)
		}
	}

	for _, name := range sortedMapKeys(c.Responses) {
		response("components.responses."+name, c.Responses[name])
	}

	headers("components", c.Headers)
	for _, o := range ops {
		where := o.method + " " + o.path
		for _, p := range o.op.Parameters {
			param(where, p)
		}

		if b := o.op.RequestBody; b != nil && b.Value != nil {
			content(where+" request", b.Value.Content)
		}

		if o.op.Responses != nil {
			for _, status := range sortedMapKeys(o.op.Responses.Map()) {
				response(where+" response "+status, o.op.Responses.Value(status))
			}
		}
	}

	return out
}

// extRules checks the values of the x-go-* extensions. The ones that name
// Go code go into the generated files as they are, so they must be Go
// names, not code: a spec, or a document it refers to, could put a func
// init into every service that imports the package.
func extRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	check := func(where string, exts map[string]any) {
		for _, key := range sortedMapKeys(exts) {
			if err := extValue(key, exts[key]); err != nil {
				errs = append(errs, fmt.Errorf("%s: %s: %w", where, key, err))
			}
		}
	}

	for _, v := range eachSchema(swagger, ops) {
		check(v.where, v.ref.Extensions)
		if v.fresh {
			check(v.where, v.ref.Value.Extensions)
		}
	}

	for _, name := range sortedMapKeys(swagger.Components.SecuritySchemes) {
		if s := swagger.Components.SecuritySchemes[name]; s != nil && s.Value != nil {
			check("components.securitySchemes."+name, s.Value.Extensions)
		}
	}

	for _, o := range ops {
		check(o.method+" "+o.path, o.op.Extensions)
	}

	return errs
}

// siblingRules: an extension that the generator reads, written beside a
// $ref, stops generation without -compat. OpenAPI ignores what stands
// beside a $ref, and so did v1: the mark, such as x-go-pointer or x-log,
// was lost without a word. An allOf of the $ref carries it. x-go-omitempty
// beside a $ref is read, as in v1.
func siblingRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	for _, v := range eachSchema(swagger, ops) {
		if v.ref.Ref == "" {
			continue
		}

		for _, key := range sortedMapKeys(v.ref.Extensions) {
			if key != goOmitempty && (strings.HasPrefix(key, "x-go-") || key == xLog || key == xTrace) {
				errs = append(errs, fmt.Errorf("%s: %s beside $ref is not read, as OpenAPI ignores what stands beside a $ref: "+
					"write allOf: [{$ref: '%s'}] and put %s beside the allOf", v.where, key, v.ref.Ref, key))
			}
		}
	}

	return errs
}

// typeRules: a schema without a type has the Go type any, so none of its
// rules was checked. Without -compat a schema with rules of an object only,
// such as properties or required, is an object, and one with rules of a
// list only is a list, as its author meant. A bound of a number, a rule of
// a string or a format without a type, or rules of two types, stop
// generation. An enum without a type is a string enum, as before. A schema
// of allOf, oneOf, anyOf or not, or with x-go-type, has its type from
// there, and a part of an allOf adds its rules to the type of the allOf.
func (generator *Generator) typeRules(swagger *openapi3.T, ops []operation) []error {
	visits := eachSchema(swagger, ops)
	parts := allOfParts(visits)
	var errs []error
	for _, v := range visits {
		s := v.ref.Value
		if !v.fresh || s == nil || parts[s] || s.Type != nil && len(*s.Type) > 0 || generator.typee.hasXGoType(s) ||
			len(s.AllOf)+len(s.OneOf)+len(s.AnyOf) > 0 || s.Not != nil {
			continue
		}

		object := len(s.Properties) > 0 || len(s.Required) > 0 || s.AdditionalProperties.Schema != nil ||
			s.AdditionalProperties.Has != nil || s.MinProps > 0 || s.MaxProps != nil
		list := s.Items != nil || s.MinItems > 0 || s.MaxItems != nil || s.UniqueItems
		scalar := s.Min != nil || s.Max != nil || s.MultipleOf != nil || s.ExclusiveMin.IsTrue() || s.ExclusiveMax.IsTrue() ||
			s.MinLength > 0 || s.MaxLength != nil || s.Pattern != "" || s.Format != ""
		switch {
		case object && !list && !scalar:
			keep(generator, &s.Type)
			s.Type = &openapi3.Types{openapi3.TypeObject}
		case list && !object && !scalar:
			keep(generator, &s.Type)
			s.Type = &openapi3.Types{openapi3.TypeArray}
		case object || list || scalar:
			errs = append(errs, fmt.Errorf("%s: a schema without a type checks none of its rules: set the type", v.where))
		}
	}

	return errs
}

// allOfParts are the schemas that are parts of an allOf. A part adds its
// rules to the type of the allOf, so it may lean on another part.
func allOfParts(visits []schemaVisit) map[*openapi3.Schema]bool {
	parts := map[*openapi3.Schema]bool{}
	for _, v := range visits {
		if v.fresh {
			for _, part := range v.ref.Value.AllOf {
				parts[part.Value] = true
			}
		}
	}

	return parts
}

// requiredRules: a struct has a field for each property only, so a name in
// required that is not a property was never checked, and no response could
// have it. Without -compat it stops generation. It runs after the allOf
// are merged, so a part may name a property of another part; parts are
// read before the merge. A map checks its required keys itself, see
// mapRules.
func (generator *Generator) requiredRules(swagger *openapi3.T, ops []operation, parts map[*openapi3.Schema]bool) []error {
	var errs []error
	for _, v := range eachSchema(swagger, ops) {
		s := v.ref.Value
		if !v.fresh || s == nil || parts[s] || len(s.Properties) == 0 || generator.typee.hasXGoType(s) ||
			len(s.AllOf)+len(s.OneOf)+len(s.AnyOf) > 0 || s.Not != nil {
			continue
		}

		var lost []string
		for _, name := range s.Required {
			if s.Properties[name] == nil {
				lost = append(lost, name)
			}
		}

		if len(lost) > 0 {
			errs = append(errs, fmt.Errorf("%s: required names that are not properties: %s; the type has no field for them, so they are never checked: "+
				"add the properties or drop the names", v.where, strings.Join(lost, ", ")))
		}
	}

	return errs
}

// extValue checks one extension value; keys that are not x-go-* or that
// other checks read pass.
func extValue(key string, v any) error {
	switch key {
	case goType:
		s, err := extString(v)
		if err != nil {
			return err
		}

		return goTypeExpr(s)
	case goTypeStringParse:
		s, err := extString(v)
		if err != nil {
			return err
		}

		return goFuncRef(s)
	case goRegex:
		_, err := extString(v)

		return err
	case goPointer, goOmitempty, goStringTrimmable, goSkipValidation, goSkipSecurityCheck, goGenerics:
		if raw, ok := v.(json.RawMessage); ok {
			var b bool
			if json.Unmarshal(raw, &b) == nil {
				return nil
			}
		}

		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%v is not true or false", v)
		}
	case goMapType:
		// v1 documented it but never read it: the map had string keys.
		return fmt.Errorf("is not supported: declare the map type in Go and name it in x-go-type, such as example.com/ids.Names")
	}

	return nil
}

func extString(v any) (string, error) {
	switch s := v.(type) {
	case string:
		return s, nil
	case json.RawMessage:
		var out string
		if json.Unmarshal(s, &out) == nil {
			return out, nil
		}
	}

	return "", fmt.Errorf("%v is not a string", v)
}

// goTypeExpr: an x-go-type is path/to/pkg.Type, or a type of predeclared
// and local names such as []byte or map[string]any.
func goTypeExpr(s string) error {
	if i := strings.LastIndex(s, "."); i >= 0 {
		if importPath.MatchString(s[:i]) && token.IsIdentifier(s[i+1:]) {
			return nil
		}

		return fmt.Errorf("%q is not path/to/pkg.Type", s)
	}

	if expr, err := parser.ParseExpr(s); err == nil && typeExpr(expr) {
		return nil
	}

	return fmt.Errorf("%q is not a Go type", s)
}

// typeExpr: names, pointers, slices, arrays, maps and interface{}.
func typeExpr(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		return true
	case *ast.StarExpr:
		return typeExpr(t.X)
	case *ast.ArrayType:
		if lit, ok := t.Len.(*ast.BasicLit); t.Len != nil && (!ok || lit.Kind != token.INT) {
			return false
		}

		return typeExpr(t.Elt)
	case *ast.MapType:
		return typeExpr(t.Key) && typeExpr(t.Value)
	case *ast.InterfaceType:
		return len(t.Methods.List) == 0
	}

	return false
}

// goFuncRef: an x-go-type-string-parse is path/to/pkg.Func, or a function
// of the generated package.
func goFuncRef(s string) error {
	pkg, fn := "", s
	if i := strings.LastIndex(s, "."); i >= 0 {
		pkg, fn = s[:i], s[i+1:]
	}

	if (pkg == "" || importPath.MatchString(pkg)) && token.IsIdentifier(fn) {
		return nil
	}

	return fmt.Errorf("%q is not path/to/pkg.Func", s)
}
