package generator

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/dave/jennifer/jen"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/tdewolff/minify/v2/minify"
)

// componentKinds are the sections of components that the served spec
// keeps only when something reaches them.
var componentKinds = []string{"schemas", "responses", "parameters", "examples", "requestBodies", "headers", "securitySchemes", "links", "callbacks", "pathItems"}

// specForCode is SpecFor: the spec that a reader of each audience may see.
// Equal specs share one variable. -compat keeps the v1 file as it was.
func (generator *Generator) specForCode(swagger *openapi3.T) jen.Code {
	if generator.config.Compat {
		return jen.Null()
	}

	code := jen.Null()
	names := map[string]string{}
	byAudience := jen.Dict{}
	for i, a := range audiences {
		spec := generator.audienceSpec(swagger, i)
		name, ok := names[spec]
		if !ok {
			name = "spec" + audienceName(a)
			names[spec] = name
			code.Line().Line().Var().Id(name).Op("=").Index().Byte().Call(jen.Lit(spec))
		}

		byAudience[audienceConst(a)] = jen.Id(name)
	}

	w, r := jen.Id("w").Qual("net/http", "ResponseWriter"), jen.Id("_").Op("*").Qual("net/http", "Request")

	return code.Line().Line().
		Var().Id("specs").Op("=").Map(jen.Qual(oasPkg, "Audience")).Index().Byte().Values(byAudience).Line().Line().
		Comment("SpecFor serves the spec that a reader of the audience may see: the").Line().
		Comment("operations whose x-audience is the same or wider, the components and").Line().
		Comment("tags they use, without x-go-*, x-log, x-trace and x-audience. It panics").Line().
		Comment("on an audience that is not one of the oas constants.").Line().
		Func().Id("SpecFor").Params(jen.Id("a").Qual(oasPkg, "Audience")).Qual("net/http", "HandlerFunc").Block(
		jen.List(jen.Id("b"), jen.Id("ok")).Op(":=").Id("specs").Index(jen.Id("a")),
		jen.If(jen.Op("!").Id("ok")).Block(jen.Panic(jen.Lit("unknown audience ").Op("+").String().Call(jen.Id("a")))).Line(),
		jen.Return(jen.Func().Params(w, r).Block(
			jen.Id("w").Dot("Header").Call().Dot("Set").Call(jen.Lit("Content-Type"), jen.Lit("application/json")),
			jen.Id("w").Dot("Write").Call(jen.Id("b")),
		)),
	)
}

// audienceSpec is the minified spec for a reader whose audience is
// audiences[reader].
func (generator *Generator) audienceSpec(swagger *openapi3.T, reader int) string {
	raw, err := json.Marshal(swagger)
	if err != nil {
		panic(err)
	}

	var doc map[string]any
	if err = json.Unmarshal(raw, &doc); err != nil {
		panic(err)
	}

	tags := generator.keepOperations(swagger, doc, reader)
	strip(doc, false)
	prune(doc)
	keepTags(doc, tags)

	if raw, err = json.Marshal(doc); err != nil {
		panic(err)
	}

	out, err := minify.JSON(string(raw))
	if err != nil {
		panic(err)
	}

	return out
}

// keepOperations deletes from doc the operations narrower than the reader
// and the paths left without one. It returns the tags of the kept ones.
func (generator *Generator) keepOperations(swagger *openapi3.T, doc map[string]any, reader int) map[string]bool {
	tags := map[string]bool{}
	paths, _ := doc["paths"].(map[string]any)
	for path, item := range swagger.Paths.Map() {
		methods, _ := paths[path].(map[string]any)
		kept := 0
		for method, op := range item.Operations() {
			audience, _ := generator.audience(swagger, op)
			if slices.Index(audiences, audience) < reader {
				delete(methods, strings.ToLower(method))

				continue
			}

			kept++
			for _, t := range op.Tags {
				tags[t] = true
			}
		}

		if kept == 0 {
			delete(paths, path)
		}
	}

	return tags
}

// strip deletes the extensions of the generator at every depth. names is
// true in a properties or headers object, whose keys are names of fields
// and headers.
func strip(v any, names bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			if !names && (strings.HasPrefix(k, "x-go-") || k == "x-log" || k == "x-trace" || k == xAudience) {
				delete(v, k)

				continue
			}

			strip(e, !names && (k == "properties" || k == "headers"))
		}
	case []any:
		for _, e := range v {
			strip(e, false)
		}
	}
}

// prune deletes the components that nothing outside components reaches,
// through references at any depth and through security requirements.
func prune(doc map[string]any) {
	components, _ := doc["components"].(map[string]any)
	reached := map[string]bool{}
	var queue []any
	found := func(kind string, name string) {
		group, _ := components[kind].(map[string]any)
		if c, ok := group[name]; ok && !reached[kind+"/"+name] {
			reached[kind+"/"+name] = true
			queue = append(queue, c)
		}
	}

	for k, v := range doc {
		if k != "components" {
			refs(v, found)
		}
	}

	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		refs(c, found)
	}

	for _, kind := range componentKinds {
		group, ok := components[kind].(map[string]any)
		if !ok {
			continue
		}

		for name := range group {
			if !reached[kind+"/"+name] {
				delete(group, name)
			}
		}

		if len(group) == 0 {
			delete(components, kind)
		}
	}

	if len(components) == 0 {
		delete(doc, "components")
	}
}

// refs calls found for every component that v names: a string
// "#/components/<kind>/<name>..." (a $ref or a discriminator mapping) or a
// scheme of a security requirement.
func refs(v any, found func(kind string, name string)) {
	switch v := v.(type) {
	case string:
		if rest, ok := strings.CutPrefix(v, "#/components/"); ok {
			kind, name, _ := strings.Cut(rest, "/")
			name, _, _ = strings.Cut(name, "/")
			found(kind, strings.NewReplacer("~1", "/", "~0", "~").Replace(name))
		}
	case map[string]any:
		for k, e := range v {
			if list, ok := e.([]any); ok && k == "security" {
				for _, req := range list {
					schemes, _ := req.(map[string]any)
					for name := range schemes {
						found("securitySchemes", name)
					}
				}
			}

			refs(e, found)
		}
	case []any:
		for _, e := range v {
			refs(e, found)
		}
	}
}

// keepTags keeps the tags of the root that a kept operation has.
func keepTags(doc map[string]any, used map[string]bool) {
	tags, ok := doc["tags"].([]any)
	if !ok {
		return
	}

	tags = slices.DeleteFunc(tags, func(t any) bool {
		tag, _ := t.(map[string]any)
		name, _ := tag["name"].(string)

		return !used[name]
	})
	if len(tags) == 0 {
		delete(doc, "tags")

		return
	}

	doc["tags"] = tags
}
