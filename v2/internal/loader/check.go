package loader

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// check stops on two things that kin-openapi reads now and did not read
// before, so a spec that worked would make other code without a word.
func check(doc *openapi3.T) error {
	var errs []string
	for path, item := range doc.Paths.Map() {
		if item.Query != nil || len(item.AdditionalOperations) > 0 {
			errs = append(errs, fmt.Sprintf("paths.%s: query and additionalOperations are OpenAPI 3.2, "+
				"the generator reads OpenAPI 3.0 and 3.1", path))
		}
	}

	errs = append(errs, caseKeys(doc)...)
	if len(errs) == 0 {
		return nil
	}

	slices.Sort(errs)

	return errors.New(strings.Join(errs, "\n"))
}

// caseKeys finds keys that differ from a key of their object only in case.
// kin-openapi used to match keys without case, so `MaxLength: 3` limited
// the length. Now such a key lands in Extensions and the rule is lost.
// The known keys of an object are the json tags of its kin-openapi type.
func caseKeys(doc *openapi3.T) []string {
	type seenKey struct {
		t reflect.Type
		p uintptr
	}

	var errs []string
	seen := map[seenKey]bool{}
	var walk func(v reflect.Value, path string)
	walk = func(v reflect.Value, path string) {
		switch v.Kind() {
		case reflect.Pointer:
			k := seenKey{v.Type(), v.Pointer()}
			if v.IsNil() || seen[k] {
				return
			}

			seen[k] = true
			// Paths, Responses and Callback keep their entries behind Map.
			if m := v.MethodByName("Map"); m.IsValid() && m.Type().NumIn() == 0 {
				walk(m.Call(nil)[0], path)
			}

			walk(v.Elem(), path)
		case reflect.Map:
			if v.Type().Key().Kind() != reflect.String {
				return
			}

			for it := v.MapRange(); it.Next(); {
				walk(it.Value(), join(path, it.Key().String()))
			}
		case reflect.Slice:
			for i := range v.Len() {
				walk(v.Index(i), join(path, strconv.Itoa(i)))
			}
		case reflect.Struct:
			errs = append(errs, structKeys(v, path, walk)...)
		}
	}

	walk(reflect.ValueOf(doc), "")

	return errs
}

// structKeys checks the Extensions of one kin-openapi object against the
// json tags of its type and walks its other exported fields.
func structKeys(v reflect.Value, path string, walk func(reflect.Value, string)) []string {
	t := v.Type()
	keys := map[string]string{}
	var extensions map[string]any
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}

		if f.Name == "Extensions" {
			extensions, _ = v.Field(i).Interface().(map[string]any)
			continue
		}

		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}

		if name != "" {
			keys[strings.ToLower(name)] = name
		}

		walk(v.Field(i), join(path, name))
	}

	var errs []string
	for k := range extensions {
		if key, ok := keys[strings.ToLower(k)]; ok && key != k {
			errs = append(errs, fmt.Sprintf("%s: write %s, not %s: OpenAPI keys are case-sensitive", path, key, k))
		}
	}

	return errs
}

func join(path string, segment string) string {
	switch {
	case segment == "":
		return path
	case path == "":
		return segment
	default:
		return path + "." + segment
	}
}
