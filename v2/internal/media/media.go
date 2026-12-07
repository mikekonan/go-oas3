// Package media sorts content types by how a body of that type is read and
// written. The generator and the oas package use one list, so the code that
// reads a body and the code that writes one agree.
package media

import (
	"mime"
	"strings"
)

// Kind is how a body is read and written.
type Kind int

const (
	// Binary bodies are bytes, read and written as they are.
	Binary Kind = iota
	// JSON: application/json, text/json, a +json suffix, */* and
	// application/*.
	JSON
	// XML: application/xml, text/xml and a +xml suffix.
	XML
	// Text: the other text/* types. The body is a string as it is.
	Text
	// Form: application/x-www-form-urlencoded.
	Form
	// Multipart: multipart/*.
	Multipart
)

// Of is the kind of the content type ct. Parameters such as charset do not
// matter.
func Of(ct string) Kind {
	base, _, err := mime.ParseMediaType(ct)
	if err != nil {
		base = strings.ToLower(strings.TrimSpace(ct))
	}

	typ, sub, _ := strings.Cut(base, "/")
	switch {
	case sub == "json" || strings.HasSuffix(sub, "+json") || base == "*/*" || base == "application/*":
		return JSON
	case sub == "xml" || strings.HasSuffix(sub, "+xml"):
		return XML
	case base == "application/x-www-form-urlencoded":
		return Form
	case typ == "multipart":
		return Multipart
	case typ == "text":
		return Text
	default:
		return Binary
	}
}

// Wildcard: ct is a range such as */* or image/*, not one type.
func Wildcard(ct string) bool {
	return strings.Contains(ct, "*")
}
