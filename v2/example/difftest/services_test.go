package difftest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"example/difftest/v2new"

	"github.com/mikekonan/go-oas3/v2/oas"
)

var errBadCredential = errors.New("bad credential")

// seen is the parsed request as the handler got it. Both versions must
// produce the same JSON, so a difference in parsing shows up in the body.
// The keys are lower case: v2 tags every parameter with its name, v1 only
// headers, and a tag is not parsing.
func seen(parts ...any) string {
	b, err := json.Marshal(parts)
	if err != nil {
		return "marshal: " + err.Error()
	}

	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return "unmarshal: " + err.Error()
	}

	b, err = json.Marshal(lowerKeys(v))
	if err != nil {
		return "marshal: " + err.Error()
	}

	return string(b)
}

func lowerKeys(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[strings.ToLower(k)] = lowerKeys(x)
		}

		return out
	case []any:
		for i, x := range v {
			v[i] = lowerKeys(x)
		}
	}

	return v
}

func errText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

func check(value string) error {
	if value != "good" {
		return errBadCredential
	}

	return nil
}

// trace records the hooks of one request in call order.
type trace struct {
	events []string
}

func (t *trace) add(format string, args ...any) {
	t.events = append(t.events, fmt.Sprintf(format, args...))
}

type result interface {
	Err() error
}

func failed[R result](t *trace, name string) func(*http.Request, string, R) {
	return func(_ *http.Request, op string, res R) { t.add("%s %s: %v", name, op, res.Err()) }
}

func failedParam[R result](t *trace, name string) func(*http.Request, string, string, R) {
	return func(_ *http.Request, op string, param string, res R) {
		t.add("%s %s %s: %v", name, op, param, res.Err())
	}
}

func done(t *trace, name string) func(*http.Request, string) {
	return func(_ *http.Request, op string) { t.add("%s %s", name, op) }
}

func doneParam(t *trace, name string) func(*http.Request, string, string) {
	return func(_ *http.Request, op string, param string) { t.add("%s %s %s", name, op, param) }
}

func written(t *trace, name string) func(*http.Request, string, int) {
	return func(_ *http.Request, op string, n int) { t.add("%s %s %d", name, op, n) }
}

func writeFailed(t *trace) func(*http.Request, string, int, error) {
	return func(_ *http.Request, op string, n int, err error) {
		t.add("ResponseBodyWriteFailed %s %d: %v", op, n, err)
	}
}

func marshalFailed(t *trace) func(http.ResponseWriter, *http.Request, string, error) {
	return func(_ http.ResponseWriter, _ *http.Request, op string, err error) {
		t.add("ResponseBodyMarshalFailed %s: %v", op, err)
	}
}

// ---------------------------------------------------------------- v2 -compat

func v2Hooks(t *trace) *oas.Hooks {
	type res = oas.RequestProcessingResult

	return &oas.Hooks{
		RequestSecurityParseFailed:    failed[res](t, "RequestSecurityParseFailed"),
		RequestSecurityParseCompleted: done(t, "RequestSecurityParseCompleted"),
		RequestSecurityCheckFailed:    failedParam[res](t, "RequestSecurityCheckFailed"),
		RequestSecurityCheckCompleted: doneParam(t, "RequestSecurityCheckCompleted"),
		RequestBodyUnmarshalFailed:    failed[res](t, "RequestBodyUnmarshalFailed"),
		RequestHeaderParseFailed:      failedParam[res](t, "RequestHeaderParseFailed"),
		RequestPathParseFailed:        failedParam[res](t, "RequestPathParseFailed"),
		RequestQueryParseFailed:       failedParam[res](t, "RequestQueryParseFailed"),
		RequestBodyValidationFailed:   failed[res](t, "RequestBodyValidationFailed"),
		RequestHeaderValidationFailed: failed[res](t, "RequestHeaderValidationFailed"),
		RequestPathValidationFailed:   failed[res](t, "RequestPathValidationFailed"),
		RequestQueryValidationFailed:  failed[res](t, "RequestQueryValidationFailed"),
		RequestBodyUnmarshalCompleted: done(t, "RequestBodyUnmarshalCompleted"),
		RequestHeaderParseCompleted:   done(t, "RequestHeaderParseCompleted"),
		RequestPathParseCompleted:     done(t, "RequestPathParseCompleted"),
		RequestQueryParseCompleted:    done(t, "RequestQueryParseCompleted"),
		RequestParseCompleted:         done(t, "RequestParseCompleted"),
		RequestProcessingCompleted:    done(t, "RequestProcessingCompleted"),
		RequestRedirectStarted:        doneParam(t, "RequestRedirectStarted"),
		ResponseBodyMarshalCompleted:  done(t, "ResponseBodyMarshalCompleted"),
		ResponseBodyWriteCompleted:    written(t, "ResponseBodyWriteCompleted"),
		ResponseBodyMarshalFailed:     marshalFailed(t),
		ResponseBodyWriteFailed:       writeFailed(t),
		ServiceCompleted:              done(t, "ServiceCompleted"),
	}
}

type v2Security struct{}

func (v2Security) SecuritySchemeBasic(_ *http.Request, _ oas.SecurityScheme, _ string, value string) error {
	return check(value)
}

func (v2Security) SecuritySchemeBearer(_ *http.Request, _ oas.SecurityScheme, _ string, value string) error {
	return check(value)
}

func (v2Security) SecuritySchemeKey(_ *http.Request, _ oas.SecurityScheme, _ string, value string) error {
	return check(value)
}

func (v2Security) SecuritySchemeSession(_ *http.Request, _ oas.SecurityScheme, _ string, value string) error {
	return check(value)
}

// checked is the guard of every scheme without -compat: the same check as
// v2Security, with the credential as Who.
type checked[In oas.Input] struct{}

func (checked[In]) Check(_ context.Context, _ In, cred oas.Credential) (string, error) {
	return cred.Value, check(cred.Value)
}

func v2newSecurity() v2new.SecuritySchemas {
	return v2new.SecuritySchemas{
		Basic:   checked[v2new.BasicInput]{},
		Bearer:  checked[v2new.BearerInput]{},
		Key:     checked[v2new.KeyInput]{},
		Session: checked[v2new.SessionInput]{},
	}
}
