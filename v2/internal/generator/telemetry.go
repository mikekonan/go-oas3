package generator

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
)

const (
	xLog   = "x-log"
	xTrace = "x-trace"
)

// flagNames are the flags of x-log and x-trace in the order they are
// emitted. Each adds one value under its own key.
// lineKeys are the keys slog and LogDone put in a log line.
var lineKeys = []string{slog.TimeKey, slog.LevelKey, slog.MessageKey, slog.SourceKey, "op", "status", "duration", "class", "err"}

var flagNames = []string{"value", "length", "count", "hash", "present", "transform"}

// fits are the kinds of field each flag can take a value from.
var fits = map[string][]string{
	"value":     {"string", "integer", "number", "boolean", "custom"},
	"length":    {"string", "bytes", "body", "custom"},
	"count":     {"array", "map", "headers"},
	"hash":      {"string", "integer", "number", "boolean", "custom"},
	"present":   {"string", "integer", "number", "boolean", "custom", "bytes", "array", "map", "object", "any"},
	"transform": {"string", "integer", "number", "boolean", "custom", "bytes", "array", "map", "object", "any"},
}

// flagSpec is one flag of x-log or x-trace on a field.
type flagSpec struct {
	Key  string `json:"key"`
	Max  int    `json:"max"`
	Mask int    `json:"mask"`
	Name string `json:"name"`
}

// marks are the flags of a field for one extension. A nil flag was set to
// false: a narrower level removes the flag that a wider one set.
type marks struct {
	flags map[string]*flagSpec
	line  string
}

// sinks are the marks of a field: x-log, then x-trace.
type sinks [2]marks

// hop is one struct field on the way from the root to a marked field.
type hop struct {
	name string
	ptr  bool
}

// node is a field that x-log and x-trace can mark: a parameter, a field
// of a body at any depth, or the body and headers as a whole.
type node struct {
	path   string
	name   string
	kind   string
	typ    *jen.Statement
	root   string
	body   *jen.Statement
	get    []jen.Code
	secret string
	final  bool
	marks  sinks
}

// telemetry are the marked fields of one request shape.
type telemetry struct {
	nodes    []node
	resolved map[string]bool
}

var extensions = [2]string{xLog, xTrace}

// telemetryOf merges the marks of the spec, of the fields and of the
// operation, by flag, and checks them.
func (generator *Generator) telemetryOf(swagger *openapi3.T, o operation, v variant) (telemetry, []error) {
	var spec, op [2]map[string]marks
	for i, ext := range extensions {
		// telemetryRules reports a broken level once; here it marks nothing.
		spec[i], _ = pathMarks(ext, swagger.Extensions[ext])
		op[i], _ = pathMarks(ext, o.op.Extensions[ext])
	}

	t := telemetry{resolved: map[string]bool{}}
	var errs []error
	for _, n := range generator.nodes(swagger, o, v) {
		for i := range extensions {
			n.marks[i] = op[i][n.path].over(n.marks[i].over(spec[i][n.path]))
			if _, ok := spec[i][n.path]; ok {
				t.resolved["spec "+extensions[i]+" "+n.path] = true
			}

			if _, ok := op[i][n.path]; ok {
				t.resolved[extensions[i]+" "+n.path] = true
			}
		}

		if list := n.check(); len(list) > 0 {
			errs = append(errs, list...)

			continue
		}

		if len(n.marks[0].flags)+len(n.marks[1].flags) > 0 {
			t.nodes = append(t.nodes, n)
		}
	}

	return t, append(errs, t.duplicates()...)
}

// telemetryRules checks the marks of every operation. A path of an
// operation must be one of its fields; a path of the spec must be a field
// of some operation.
func (generator *Generator) telemetryRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	seen := map[string]bool{}
	// Each request shape of an operation is checked: an error they share
	// is reported once.
	report := func(where string, list ...error) {
		for _, err := range list {
			if err = fmt.Errorf("%s: %w", where, err); !seen[err.Error()] {
				seen[err.Error()] = true
				errs = append(errs, err)
			}
		}
	}

	resolved := map[string]bool{}
	types := map[string]string{}
	for _, o := range ops {
		where := o.method + " " + o.path
		opResolved := map[string]bool{}
		for _, v := range generator.variants(o) {
			t, list := generator.telemetryOf(swagger, o, v)
			maps.Copy(opResolved, t.resolved)
			report(where, list...)
			report(where, t.transforms(types)...)
		}

		maps.Copy(resolved, opResolved)
		for _, ext := range extensions {
			op, err := pathMarks(ext, o.op.Extensions[ext])
			if err != nil {
				report(where, err)
			}

			for _, path := range sortedMapKeys(op) {
				if !opResolved[ext+" "+path] {
					report(where, fmt.Errorf("%s field %s is not in the operation", ext, path))
				}
			}
		}
	}

	for _, ext := range extensions {
		spec, err := pathMarks(ext, swagger.Extensions[ext])
		if err != nil {
			report("spec", err)
		}

		for _, path := range sortedMapKeys(spec) {
			if !resolved["spec "+ext+" "+path] {
				report("spec", fmt.Errorf("%s field %s is in no operation", ext, path))
			}
		}
	}

	return errs
}

// transforms checks that a transform takes one Go type wherever the spec
// names it, since the service implements it once.
func (t telemetry) transforms(types map[string]string) []error {
	var errs []error
	for _, n := range t.nodes {
		for _, m := range n.marks {
			if f := m.flags["transform"]; f != nil {
				typ := fmt.Sprintf("%#v", n.typ)
				if prev, ok := types[f.Name]; ok && prev != typ {
					errs = append(errs, fmt.Errorf("transform %s takes %s at %s and %s elsewhere", f.Name, typ, n.path, prev))
				}

				types[f.Name] = typ
			}
		}
	}

	return errs
}

// check tells whether each flag fits the kind of the field, and stops a
// secret from going out whole.
func (n node) check() []error {
	var errs []error
	for i, m := range n.marks {
		for _, name := range sortedMapKeys(m.flags) {
			f := m.flags[name]
			switch {
			case !slices.Contains(fits[name], n.kind):
				errs = append(errs, fmt.Errorf("%s flag %s does not fit %s: it is %s", extensions[i], name, n.path, n.kind))
			case name == "value" && (f.Max > 0 || f.Mask > 0) && n.kind != "string" && n.kind != "custom":
				errs = append(errs, fmt.Errorf("%s flag value of %s: max and mask are for strings, it is %s", extensions[i], n.path, n.kind))
			case name == "value" && n.secret != "":
				errs = append(errs, fmt.Errorf("%s flag value of %s would send %s whole: use length, present or a transform", extensions[i], n.path, n.secret))
			case name == "hash" && n.secret != "":
				// SHA-256 has no key and is fast: a password or a short code
				// is found by hashing common values.
				errs = append(errs, fmt.Errorf("%s flag hash of %s would give away %s to anyone who hashes common values: use length, present or a transform with a keyed hash", extensions[i], n.path, n.secret))
			}
		}

		if m.line == "every" && n.root != "in" && n.root != "raw" {
			errs = append(errs, fmt.Errorf("x-log line of %s: a response field is known only after the handler, so it goes to the final line", n.path))
		}
	}

	return errs
}

// duplicates finds two values under one key in one sink. The log line and
// the span are separate sinks.
func (t telemetry) duplicates() []error {
	var errs []error
	for i := range extensions {
		type taker struct {
			n    node
			what string
		}

		seen := map[string]taker{}
		for _, n := range t.nodes {
			for _, name := range flagNames {
				f := n.marks[i].flags[name]
				if f == nil {
					continue
				}

				key, what := n.key(name, f), n.path+" flag "+name
				if i == 0 && slices.Contains(lineKeys, key) {
					errs = append(errs, fmt.Errorf("%s key %s of %s is taken by the log line itself: set another key", extensions[i], key, what))
				}

				// Fields of two response bodies never go out together:
				// a response has one body.
				prev, ok := seen[key]
				if ok && !(prev.n.body != nil && n.body != nil && prev.n.root != n.root) {
					errs = append(errs, fmt.Errorf("%s key %s is taken by both %s and %s: set key on one of them", extensions[i], key, prev.what, what))
				}

				seen[key] = taker{n: n, what: what}
			}
		}
	}

	return errs
}

// key is the key of a flag: set in the spec, or the name of the field and
// the flag.
func (n node) key(flag string, f *flagSpec) string {
	switch {
	case f.Key != "":
		return f.Key
	case flag == "value":
		return n.name
	case flag == "transform":
		return n.name + title(f.Name)
	case flag == "length":
		return n.name + "Len"
	default:
		return n.name + title(flag)
	}
}

// over is m on top of base: a flag of m replaces the flag of base, a false
// flag of m removes it.
func (m marks) over(base marks) marks {
	out := marks{flags: maps.Clone(base.flags), line: cmp.Or(m.line, base.line)}
	if out.flags == nil {
		out.flags = map[string]*flagSpec{}
	}

	maps.Copy(out.flags, m.flags)
	maps.DeleteFunc(out.flags, func(_ string, f *flagSpec) bool { return f == nil })

	return out
}

// pathMarks reads x-log or x-trace of an operation or of the spec: the
// marks of fields by path.
func pathMarks(ext string, v any) (map[string]marks, error) {
	if v == nil {
		return nil, nil
	}

	var level struct {
		Fields map[string]any `json:"fields"`
	}
	if err := decodeStrict(v, &level); err != nil {
		return nil, fmt.Errorf("%s of an operation or of the spec takes fields: a map of paths to flags: %w", ext, err)
	}

	out := make(map[string]marks, len(level.Fields))
	for path, flags := range level.Fields {
		m, err := fieldMarks(ext, flags)
		if err != nil {
			return nil, fmt.Errorf("%s field %s: %w", ext, path, err)
		}

		out[path] = m
	}

	return out, nil
}

// fieldMarks reads x-log or x-trace on a field: its flags and, for x-log,
// its line.
func fieldMarks(ext string, v any) (marks, error) {
	if v == nil {
		return marks{}, nil
	}

	var m map[string]json.RawMessage
	if err := decodeStrict(v, &m); err != nil {
		return marks{}, fmt.Errorf("%s takes a map of flags: %w", ext, err)
	}

	out := marks{flags: map[string]*flagSpec{}}
	for _, name := range sortedMapKeys(m) {
		switch {
		case name == "line" && ext == xLog:
			if json.Unmarshal(m[name], &out.line) != nil || out.line != "every" && out.line != "final" {
				return marks{}, fmt.Errorf("%s line is every or final", ext)
			}
		case slices.Contains(flagNames, name):
			f, err := parseFlag(name, m[name])
			if err != nil {
				return marks{}, fmt.Errorf("%s flag %s: %w", ext, name, err)
			}

			out.flags[name] = f
		default:
			return marks{}, fmt.Errorf("%s has no flag %s", ext, name)
		}
	}

	return out, nil
}

// parseFlag reads one flag: true, false, the name of a transform, or a map
// with its key and refinements. false gives nil.
func parseFlag(name string, raw json.RawMessage) (*flagSpec, error) {
	var on bool
	if json.Unmarshal(raw, &on) == nil {
		switch {
		case !on:
			return nil, nil
		case name == "transform":
			return nil, errors.New("give the name of the transform")
		}

		return &flagSpec{}, nil
	}

	f := &flagSpec{}
	if name != "transform" || json.Unmarshal(raw, &f.Name) != nil {
		if err := decodeStrict(raw, f); err != nil {
			return nil, err
		}
	}

	switch {
	case name != "value" && (f.Max != 0 || f.Mask != 0):
		return nil, errors.New("max and mask refine value only")
	case f.Max < 0 || f.Mask < 0:
		return nil, errors.New("max and mask are not negative")
	case name != "transform" && f.Name != "":
		return nil, errors.New("name is for transform only")
	case name == "transform" && !token.IsIdentifier(f.Name):
		return nil, fmt.Errorf("transform name %q is not a Go identifier", f.Name)
	}

	return f, nil
}

// decodeStrict reads an extension value into a Go value. An unknown key is
// an error.
func decodeStrict(v any, into any) error {
	raw, ok := v.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(v); err != nil {
			return err
		}
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	return dec.Decode(into)
}

// nodes are the fields of a request shape that the spec can mark, with
// the marks of the fields themselves.
func (generator *Generator) nodes(swagger *openapi3.T, o operation, v variant) []node {
	credentials := credentialParams(swagger)
	var out []node
	for _, ref := range o.op.Parameters {
		p := ref.Value
		field := generator.normalizer.normalize(p.Name)
		typ := &jen.Statement{}
		generator.typee.fillGoType(typ, "", generator.paramTypeName(o.name, p), p.Schema, false, false)
		n := generator.leaf(p.In+"."+p.Name, keyName(field), p.Schema, typ, p.Required,
			"in", "r", []hop{{name: title(p.In)}, {name: field, ptr: generator.typee.getXGoPointer(p.Schema.Value)}})
		if why := credentials[p.In+" "+strings.ToLower(p.Name)]; why != "" {
			n.secret = why
		}

		n.marks = fieldSinks(p.Schema.Value.Extensions, p.Extensions)
		out = append(out, n)
	}

	out = append(out, node{path: "headers", name: "headers", kind: "headers", typ: jen.Qual(httpPkg, "Header"), root: "raw", final: true,
		get: []jen.Code{jen.Return(jen.Id("r").Dot("Raw").Call().Dot("Header"), jen.True())}})
	if v.body != nil {
		out = append(out, node{path: "body", name: "body", kind: "body", typ: jen.Index().Byte(), root: "raw", final: true,
			// RawBody is nil for a body that was never read: a request
			// turned away before its body has no size.
			get: []jen.Code{jen.Id("b").Op(":=").Id("r").Dot("RawBody").Call(), jen.Return(jen.Id("b"), jen.Id("b").Op("!=").Nil())}})
		out = generator.walk(out, v.body, generator.requestBodyType(o, v), "body", "", "in", nil, "r", []hop{{name: "Body"}}, nil)
	}

	out = append(out,
		node{path: "response.headers", name: "responseHeaders", kind: "headers", typ: jen.Qual(httpPkg, "Header"), root: "sent", final: true,
			get: []jen.Code{jen.Return(jen.Id("o").Dot("Header").Call(), jen.True())}},
		node{path: "response.body", name: "responseBody", kind: "body", typ: jen.Index().Byte(), root: "sent", final: true,
			get: []jen.Code{jen.Return(jen.Id("o").Dot("Body"), jen.True())}})

	walked := map[string]bool{}
	if o.op.Responses != nil {
		for _, entry := range sortedMapEntries(o.op.Responses.Map()) {
			for _, ct := range sortedMapKeys(entry.Value.Value.Content) {
				schema := entry.Value.Value.Content[ct].Schema
				if schema == nil || generator.asIs(ct, schema) {
					continue
				}

				name := cmp.Or(generator.normalizer.extractNameFromRef(schema.Ref), generator.inlineResponseBodyTypeName(o.name, entry.Key, ct))
				if walked[name] {
					continue
				}

				walked[name] = true
				body := jen.Qual(generator.config.ComponentsPackage, name)
				out = generator.walk(out, schema, name, "response.body", "response", "body "+name, body, "b", nil, nil)
			}
		}
	}

	return out
}

// walk adds the properties of an object schema, and of the objects in it.
// Items of arrays are not fields: an array is marked as a whole. A schema
// that refers to itself is walked once on each path.
func (generator *Generator) walk(out []node, ref *openapi3.SchemaRef, structName string, path string, prefix string, root string, body *jen.Statement, recv string, hops []hop, seen []string) []node {
	if one := singleRef(ref.Value); one != nil {
		ref = one
	}

	s := ref.Value
	if s == nil || len(s.Properties) == 0 || len(s.AllOf) > 0 || slices.Contains(seen, ref.Ref) {
		return out
	}

	if ref.Ref != "" {
		seen = append(seen, ref.Ref)
		structName = generator.normalizer.extractNameFromRef(ref.Ref)
	}

	if name := generator.typee.nested[s]; name != "" {
		structName = name
	}

	for _, prop := range sortedMapKeys(s.Properties) {
		pref := s.Properties[prop]
		field := generator.normalizer.normalize(prop)
		// The type name as typeProperties gives it.
		typeName := field
		switch {
		case len(pref.Value.Enum) == 0:
		case pref.Ref != "":
			typeName = generator.normalizer.extractNameFromRef(pref.Ref)
		default:
			typeName = title(structName) + title(field) + "Enum"
		}

		typ := &jen.Statement{}
		generator.typee.fillGoType(typ, structName, typeName, pref, false, false)
		name := keyName(field)
		if prefix != "" {
			name = prefix + field
		}

		next := append(slices.Clip(hops), hop{name: field, ptr: generator.typee.getXGoPointer(pref.Value)})
		n := generator.leaf(path+"."+prop, name, pref, typ, slices.Contains(s.Required, prop), root, recv, next)
		// A field of the response is known only after the handler.
		n.body, n.final = body, body != nil
		n.marks = fieldSinks(pref.Value.Extensions, nil)
		out = append(out, n)
		// The fields of an x-go-type are read by the names its schema gives.
		if n.kind == "object" || n.kind == "custom" {
			out = generator.walk(out, pref, "", n.path, n.name, root, body, recv, next, seen)
		}
	}

	return out
}

// leaf is the node of one field with the getter that reads it. A nil
// pointer on the way makes the field absent; so does the zero value of a
// field that is not required.
func (generator *Generator) leaf(path string, name string, ref *openapi3.SchemaRef, typ *jen.Statement, required bool, root string, recv string, hops []hop) node {
	n := node{path: path, name: name, kind: generator.kindOf(ref), typ: typ, root: root, secret: secretOf(ref.Value, nil)}

	last := hops[len(hops)-1]
	if last.ptr {
		n.typ = jen.Add((*typ)[1:]...)
	}

	absent := jen.Return(jen.Op("*").New(n.typ.Clone()), jen.False())
	expr := jen.Id(recv)
	for _, h := range hops {
		expr = expr.Clone().Dot(h.name)
		if h.ptr {
			n.get = append(n.get, jen.If(expr.Clone().Op("==").Nil()).Block(absent), jen.Line())
		}
	}

	ok := jen.True()
	switch {
	case last.ptr:
		expr = jen.Op("*").Add(expr)
	case required:
	case slices.Contains([]string{"array", "map", "bytes"}, n.kind):
		ok = jen.Len(expr.Clone()).Op(">").Lit(0)
	case n.kind == "string":
		ok = expr.Clone().Op("!=").Lit("")
	case n.kind == "integer" || n.kind == "number":
		ok = expr.Clone().Op("!=").Lit(0)
	case n.kind == "boolean":
		ok = expr.Clone()
	case n.kind == "any":
		ok = expr.Clone().Op("!=").Nil()
	case n.kind == "custom":
		ok = jen.Qual(oasPkg, "NotZero").Call(expr.Clone())
	}

	n.get = append(n.get, jen.Return(expr, ok))

	return n
}

// kindOf is what a field holds, as far as the flags care.
func (generator *Generator) kindOf(ref *openapi3.SchemaRef) string {
	s := ref.Value
	if one := singleRef(s); one != nil && !generator.typee.hasXGoType(s) {
		return generator.kindOf(one)
	}
	openMap := s.AdditionalProperties.Schema != nil || s.AdditionalProperties.Has != nil && *s.AdditionalProperties.Has
	switch {
	case generator.typee.hasXGoType(s) && !openMap:
		return "custom"
	case s.AnyOf != nil || s.OneOf != nil:
		return "any"
	case len(s.AllOf) > 0:
		return "object"
	case isSchemaType(s.Type, "object") && (openMap || generator.typee.anyObject(s)):
		return "map"
	case isSchemaType(s.Type, "object") && len(s.Properties) > 0 && ref.Ref == "" && generator.typee.nested[s] == "":
		// An inline object without a type of its own: no flag fits it.
		return "inline object"
	case isSchemaType(s.Type, "object") && len(s.Properties) > 0:
		return "object"
	case isSchemaType(s.Type, "object"):
		return "any"
	case isSchemaType(s.Type, "string"):
		switch s.Format {
		case "byte", "binary", "json":
			return "bytes"
		case "uuid", "iso4217-currency-code", "iso3166-alpha-2", "iso3166-alpha-3":
			return "custom"
		default:
			return "string"
		}
	case isSchemaType(s.Type, "array"), isSchemaType(s.Type, "integer"), isSchemaType(s.Type, "number"), isSchemaType(s.Type, "boolean"):
		return s.Type.Slice()[0]
	default:
		return "any"
	}
}

// keyName is a Go name as a camelCase key: ID is id, URLPath is urlPath.
func keyName(name string) string {
	r := []rune(name)
	n := 0
	for n < len(r) && unicode.IsUpper(r[n]) {
		n++
	}

	// The last capital of a run starts the next word.
	if n > 1 && n < len(r) {
		n--
	}

	for i := range n {
		r[i] = unicode.ToLower(r[i])
	}

	return string(r)
}

// singleRef is the reference of an allOf with one $ref and nothing else:
// the way a spec puts x-go-pointer and the like on a reference.
func singleRef(s *openapi3.Schema) *openapi3.SchemaRef {
	if s == nil || len(s.AllOf) != 1 || s.AllOf[0].Ref == "" || len(s.Properties) > 0 {
		return nil
	}

	return s.AllOf[0]
}

// secretOf says why a value of s must not go out whole: s is a password or
// writeOnly, or one of its allOf, oneOf or anyOf schemas is. An allOf with
// one $ref is how a spec adds a description or x-go-pointer to a reference,
// so the secret behind it counts.
func secretOf(s *openapi3.Schema, seen []*openapi3.Schema) string {
	switch {
	case s == nil || slices.Contains(seen, s):
		return ""
	case s.Format == "password":
		return "a format: password field"
	case s.WriteOnly:
		return "a writeOnly field"
	}

	seen = append(seen, s)
	for _, sub := range slices.Concat(s.AllOf, s.OneOf, s.AnyOf) {
		if why := secretOf(sub.Value, seen); why != "" {
			return why
		}
	}

	return ""
}

// fieldSinks are the marks of a field: those of its schema, then those of
// the parameter.
func fieldSinks(schema map[string]any, param map[string]any) sinks {
	var s sinks
	for i, ext := range extensions {
		// Errors in field marks are reported by Check through
		// fieldMarksRules; here a broken mark is no mark.
		m, _ := fieldMarks(ext, schema[ext])
		p, _ := fieldMarks(ext, param[ext])
		s[i] = p.over(m)
	}

	return s
}

// credentialParams are the parameters that carry a credential, by location
// and lower-case name, with the reason: those of the security schemes,
// and the headers that HTTP gives to credentials, whatever the schemes.
func credentialParams(swagger *openapi3.T) map[string]string {
	const scheme = "the credential of a security scheme"
	out := map[string]string{}
	if swagger.Components != nil {
		for _, ref := range swagger.Components.SecuritySchemes {
			s := ref.Value
			switch {
			case s.Type == "apiKey" && s.In == "cookie":
				// The Cookie header carries the cookie with the rest.
				out["cookie "+strings.ToLower(s.Name)], out["header cookie"] = scheme, scheme
			case s.Type == "apiKey":
				out[s.In+" "+strings.ToLower(s.Name)] = scheme
			default:
				out["header authorization"] = scheme
			}
		}
	}

	for _, h := range []string{"authorization", "proxy-authorization", "cookie"} {
		if out["header "+h] == "" {
			out["header "+h] = "a header that carries credentials"
		}
	}

	return out
}

// fieldMarksRules reports the broken x-log and x-trace of parameters and
// schemas, which fieldSinks leaves out.
func fieldMarksRules(swagger *openapi3.T, ops []operation) []error {
	var errs []error
	report := func(where string, ext map[string]any) {
		for _, name := range extensions {
			if _, err := fieldMarks(name, ext[name]); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", where, err))
			}
		}
	}

	var schemas openapi3.Schemas
	if swagger.Components != nil {
		schemas = swagger.Components.Schemas
	}

	for _, entry := range sortedMapEntries(schemas) {
		report("schema "+entry.Key, entry.Value.Value.Extensions)
		for _, prop := range sortedMapEntries(entry.Value.Value.Properties) {
			report("schema "+entry.Key+" property "+prop.Key, prop.Value.Value.Extensions)
		}
	}

	for _, o := range ops {
		for _, p := range o.op.Parameters {
			report(fmt.Sprintf("%s %s parameter %s", o.method, o.path, p.Value.Name), p.Value.Extensions)
		}
	}

	return errs
}

// transformsOf are the transforms the spec names, with the type each one
// takes, and the tags whose operations use them.
func (generator *Generator) transformsOf(swagger *openapi3.T, ops []operation) (map[string]*jen.Statement, map[string]bool) {
	types := map[string]*jen.Statement{}
	tags := map[string]bool{}
	for _, o := range ops {
		for _, v := range generator.variants(o) {
			t, _ := generator.telemetryOf(swagger, o, v)
			for _, n := range t.nodes {
				for _, m := range n.marks {
					if f := m.flags["transform"]; f != nil {
						types[f.Name] = n.typ
						tags[o.tag] = true
					}
				}
			}
		}
	}

	return types, tags
}

// transformsInterface is what the service implements for the transforms of
// the spec: a method per name. A missing method does not compile.
func (generator *Generator) transformsInterface(types map[string]*jen.Statement) jen.Code {
	methods := make([]jen.Code, 0, len(types))
	for _, name := range sortedMapKeys(types) {
		methods = append(methods, jen.Id(generator.normalizer.goName(title(name))).Params(jen.Id("v").Add(types[name].Clone())).Qual("log/slog", "Value"))
	}

	return jen.Comment("Transforms are the transforms that x-log and x-trace name. Each one turns").Line().
		Comment("a field into the value that goes out.").Line().
		Type().Id("Transforms").Interface(methods...)
}

// telemetryChain binds the marked fields of a request shape to its route.
func (generator *Generator) telemetryChain(swagger *openapi3.T, o operation, v variant) *jen.Statement {
	t, _ := generator.telemetryOf(swagger, o, v)
	request := jen.Op("*").Id(v.name + "Request")
	var in, sent []jen.Code
	bodies := map[string][]jen.Code{}
	var order []string
	for _, n := range t.nodes {
		recv := jen.Id("r").Add(request.Clone())
		switch n.root {
		case "sent":
			recv = jen.Id("o").Op("*").Qual(oasPkg, "Outgoing")
		case "in", "raw":
		default:
			recv = jen.Id("b").Add(n.body.Clone())
		}

		on := "On"
		switch {
		case n.root == "raw":
			on = "OnRaw"
		case n.root == "in" && strings.HasPrefix(n.path, "body."):
			on = "OnBody"
		}

		args := append([]jen.Code{jen.Func().Params(recv).Params(n.typ.Clone(), jen.Bool()).Block(n.get...)}, generator.markCodes(n)...)
		field := jen.Line().Qual(oasPkg, on).Call(args...)
		switch n.root {
		case "in", "raw":
			in = append(in, field)
		case "sent":
			sent = append(sent, field)
		default:
			if _, ok := bodies[n.root]; !ok {
				order = append(order, n.root)
			}

			bodies[n.root] = append(bodies[n.root], field)
		}
	}

	chain := jen.Null()
	if len(in) > 0 {
		chain.Op(".").Line().Id("Fields").Call(in...)
	}

	if len(sent) > 0 {
		chain.Op(".").Line().Id("Sent").Call(sent...)
	}

	for _, root := range order {
		chain.Op(".").Line().Id("Body").Call(bodies[root]...)
	}

	return chain
}

// markCodes are the marks of a node. A flag that x-log and x-trace set
// alike is one mark with both sinks.
func (generator *Generator) markCodes(n node) []jen.Code {
	var out []jen.Code
	for _, name := range flagNames {
		lf, tf := n.marks[0].flags[name], n.marks[1].flags[name]
		logSink := "LogEvery"
		if n.marks[0].line == "final" || n.marks[0].line == "" && n.final {
			logSink = "LogFinal"
		}

		switch {
		case lf != nil && tf != nil && *lf == *tf:
			out = append(out, generator.markCode(n, name, lf, jen.Qual(oasPkg, logSink).Op("|").Qual(oasPkg, "TraceAttr")))
		default:
			if lf != nil {
				out = append(out, generator.markCode(n, name, lf, jen.Qual(oasPkg, logSink)))
			}

			if tf != nil {
				out = append(out, generator.markCode(n, name, tf, jen.Qual(oasPkg, "TraceAttr")))
			}
		}
	}

	return out
}

func (generator *Generator) markCode(n node, name string, f *flagSpec, to jen.Code) jen.Code {
	key := jen.Lit(n.key(name, f))
	switch name {
	case "value":
		if f.Max > 0 || f.Mask > 0 {
			return jen.Line().Qual(oasPkg, "Text").Types(n.typ.Clone()).Call(key, to, jen.Lit(f.Max), jen.Lit(f.Mask))
		}

		return jen.Line().Qual(oasPkg, "Whole").Types(n.typ.Clone()).Call(key, to)
	case "count":
		if n.kind == "array" {
			return jen.Line().Qual(oasPkg, "Count").Types(n.typ.Clone()).Call(key, to)
		}

		return jen.Line().Qual(oasPkg, "CountKeys").Types(n.typ.Clone()).Call(key, to)
	case "transform":
		return jen.Line().Qual(oasPkg, "Transform").Call(key, to, jen.Id("t").Dot(generator.normalizer.goName(title(f.Name))))
	default:
		return jen.Line().Qual(oasPkg, title(name)).Types(n.typ.Clone()).Call(key, to)
	}
}
