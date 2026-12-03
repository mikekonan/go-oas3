// Package ext deletes extensions from an OpenAPI document read as plain
// JSON values.
package ext

var (
	// nameMaps are the keys whose value maps names to objects, such as the
	// properties of a schema: a key there is a name, never an extension.
	nameMaps = map[string]bool{
		"properties": true,
		"headers":    true,
		"encoding":   true,
		"content":    true,
		"mapping":    true,
		"variables":  true,
		"scopes":     true,
		"examples":   true,
		"links":      true,
		"callbacks":  true,
	}
	// literals are the keys whose value is data of the API, not the spec.
	literals = map[string]bool{"example": true, "default": true, "enum": true, "const": true, "value": true}
)

// Strip deletes the keys that drop names at every depth of doc. Names stay:
// properties, headers, components and the other maps keyed by names, and
// the schemes of security requirements. Literal values stay too, such as
// examples and defaults.
func Strip(doc any, drop func(key string) bool) {
	walk(doc, drop, false)
}

// walk strips v. names is true when the keys of v are names.
func walk(v any, drop func(key string) bool, names bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			switch {
			case names:
				walk(e, drop, false)
			case drop(k):
				delete(v, k)
			case literals[k]:
			case k == "components":
				sections(e, drop)
			case k == "security":
				requirements(e, drop)
			default:
				walk(e, drop, nameMaps[k])
			}
		}
	case []any:
		for _, e := range v {
			walk(e, drop, false)
		}
	}
}

// sections strips components: each section maps names to objects.
func sections(v any, drop func(key string) bool) {
	c, _ := v.(map[string]any)
	for k, e := range c {
		if drop(k) {
			delete(c, k)

			continue
		}

		walk(e, drop, true)
	}
}

// requirements strips a list of security requirements, which map the
// names of schemes to scopes.
func requirements(v any, drop func(key string) bool) {
	list, _ := v.([]any)
	for _, r := range list {
		walk(r, drop, true)
	}
}
