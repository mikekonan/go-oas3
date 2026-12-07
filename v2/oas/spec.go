package oas

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/mikekonan/go-oas3/v2/internal/ext"
)

// ServeSpec serves spec, a JSON document, without the extensions that show
// does not let through; nil shows none. The generated SpecFor calls it.
// The work is done once, here, so a spec that is not JSON panics at start.
func ServeSpec(spec []byte, show func(ext string) bool) http.HandlerFunc {
	var doc any
	d := json.NewDecoder(bytes.NewReader(spec))
	d.UseNumber()
	if err := d.Decode(&doc); err != nil {
		panic(fmt.Sprintf("serve spec: %v", err))
	}

	ext.Strip(doc, func(key string) bool {
		return strings.HasPrefix(key, "x-") && (show == nil || !show(key))
	})

	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(doc); err != nil {
		panic(fmt.Sprintf("serve spec: %v", err))
	}

	out := bytes.TrimSuffix(b.Bytes(), []byte("\n"))

	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}
}
