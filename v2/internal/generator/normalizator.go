package generator

import (
	"reflect"
	"strings"
	"unicode"

	"github.com/dave/jennifer/jen"
)

// Normalizer makes Go names from the names of the spec.
type Normalizer struct {
	// initialisms writes ID, JSON, URL and the rest of the stylecheck list
	// in upper case. Off with -compat, which keeps the v1 names.
	initialisms bool
}

// initialisms is the default list of stylecheck (ST1003).
var initialisms = map[string]bool{
	"ACL": true, "AMQP": true, "API": true, "ASCII": true, "CPU": true, "CSS": true, "DB": true, "DNS": true,
	"EOF": true, "GID": true, "GUID": true, "HTML": true, "HTTP": true, "HTTPS": true, "ID": true, "IP": true,
	"JSON": true, "QPS": true, "RAM": true, "RPC": true, "RTP": true, "SIP": true, "SLA": true, "SMTP": true,
	"SQL": true, "SSH": true, "TCP": true, "TLS": true, "TS": true, "TTL": true, "UDP": true, "UI": true,
	"UID": true, "URI": true, "URL": true, "UTF8": true, "UUID": true, "VM": true, "XML": true, "XMPP": true,
	"XSRF": true, "XSS": true,
}

func (normalizer *Normalizer) decapitalize(str string) string {
	return strings.ToLower(str[:1]) + str[1:]
}

func (normalizer *Normalizer) normalize(str string) string {
	return normalizer.goName(legacyName(str))
}

// goName writes each word of name that is an initialism in upper case:
// ShelfIdBookID becomes ShelfIDBookID. A word ends where a lower-case
// letter meets anything else, as stylecheck splits it.
func (normalizer *Normalizer) goName(name string) string {
	if !normalizer.initialisms {
		return name
	}

	runes := []rune(name)
	start := 0
	for i := range runes {
		if i+1 < len(runes) && (!unicode.IsLower(runes[i]) || unicode.IsLower(runes[i+1])) {
			continue
		}

		if word := strings.ToUpper(string(runes[start : i+1])); initialisms[word] {
			copy(runes[start:], []rune(word))
		}

		start = i + 1
	}

	return string(runes)
}

// legacyName is the v1 name: ID and UUID in upper case only at the end.
func legacyName(str string) string {
	// '/' is a separator so "application/json" → "ApplicationJson", matching
	// what contentType() produces — diverging here breaks inline response
	// type-name reconstruction in the generator.
	separators := "-#@!$&=.+:;_~ (){}[]/"
	s := strings.Trim(str, " ")

	n := ""
	capNext := true
	for _, v := range s {
		if unicode.IsUpper(v) {
			n += string(v)
		}
		if unicode.IsDigit(v) {
			n += string(v)
		}
		if unicode.IsLower(v) {
			if capNext {
				n += strings.ToUpper(string(v))
			} else {
				n += string(v)
			}
		}

		if strings.ContainsRune(separators, v) {
			capNext = true
		} else {
			capNext = false
		}
	}

	if len(n) > 3 {
		if strings.ToLower(n[len(n)-4:]) == "uuid" {
			n = n[:len(n)-4] + "UUID"
		}
	}

	if len(n) > 1 {
		if strings.ToLower(n[len(n)-2:]) == "id" {
			n = n[:len(n)-2] + "ID"
		}
	}

	return n
}

func (normalizer *Normalizer) normalizeOperationName(path string, method string) string {
	name, _ := normalizer.operationName(path, method)

	return name
}

// operationName is the Go name of an operation and the name Operation.Name
// holds. The second keeps the v1 spelling: logs and metrics key on it.
func (normalizer *Normalizer) operationName(path string, method string) (string, string) {
	wire := legacyName(strings.ReplaceAll(strings.ToLower(method)+path, "/", "-"))

	return normalizer.goName(wire), wire
}

// isEmptyCode reports whether code is the no-op jen.Null() / jen.Line()
// sentinel — used to skip them when interleaving blank lines.
func isEmptyCode(code jen.Code) bool {
	return reflect.DeepEqual(code, jen.Null()) || reflect.DeepEqual(code, jen.Line())
}

func (normalizer *Normalizer) doubleLineAfterEachElement(from ...jen.Code) []jen.Code {
	result := make([]jen.Code, 0, len(from)*3)
	for _, code := range from {
		if isEmptyCode(code) {
			continue
		}
		result = append(result, code, jen.Line(), jen.Line())
	}
	return result
}

func (normalizer *Normalizer) lineAfterEachElement(from ...jen.Code) []jen.Code {
	result := make([]jen.Code, 0, len(from)*2)
	for _, code := range from {
		if isEmptyCode(code) {
			continue
		}
		result = append(result, code, jen.Line())
	}
	return result
}

func (normalizer *Normalizer) extractNameFromRef(str string) string {
	if str == "" {
		return ""
	}

	return normalizer.normalize(str[strings.LastIndex(str, "/")+1:])
}

func (normalizer *Normalizer) contentType(str string) string {
	return normalizer.goName(contentTypeName(str))
}

// contentTypeName is the v1 name of a content type: ApplicationJson.
func contentTypeName(str string) string {
	if str == "" {
		return ""
	}

	// Treat every non-alphanumeric rune as a word boundary so structured
	// MIME suffixes (application/problem+json, application/vnd.api+json)
	// produce valid Go identifiers instead of leaking `+`/`.` into the name.
	split := func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}
	var sb strings.Builder
	for _, part := range strings.FieldsFunc(str, split) {
		sb.WriteString(title(part))
	}
	return sb.String()
}

// title is strings.Title, which is deprecated because it does not handle
// Unicode word breaks: each letter that starts a word becomes upper case.
// A separator is what strings.Title takes for one.
func title(s string) string {
	prev := ' '

	return strings.Map(func(r rune) rune {
		start := isSeparator(prev)
		prev = r
		if start {
			return unicode.ToTitle(r)
		}

		return r
	}, s)
}

// isSeparator is the word break of strings.Title.
func isSeparator(r rune) bool {
	if r <= unicode.MaxASCII {
		switch {
		case '0' <= r && r <= '9', 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', r == '_':
			return false
		}

		return true
	}

	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return false
	}

	return unicode.IsSpace(r)
}
