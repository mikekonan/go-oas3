package oas

import (
	"errors"
	"net/http"
	"strings"
)

// SecurityScheme is the name of a security scheme of the spec.
type SecurityScheme string

// Extractor takes the credential of one scheme from a request. ok is false
// when the request does not carry it.
type Extractor func(r *http.Request) (name string, value string, ok bool)

// CheckFunc decides whether a credential is valid. A non-nil error rejects
// the requirement branch the scheme belongs to.
type CheckFunc func(r *http.Request, scheme SecurityScheme, name string, value string) error

// SecurityCheckResult is one credential that passed.
type SecurityCheckResult struct {
	Scheme SecurityScheme
	Value  string
}

type scheme struct {
	name    SecurityScheme
	extract Extractor
	check   CheckFunc
}

var errFailedPassingSecurityChecks = errors.New("failed passing security checks")

// APIKeyHeader reads an apiKey scheme from the header name.
func APIKeyHeader(name string) Extractor {
	return func(r *http.Request) (string, string, bool) {
		value := one(r.Header.Values(name))

		return name, value, value != ""
	}
}

// APIKeyCookie reads an apiKey scheme from the cookie name. An empty cookie
// still counts as present, as in go-oas3 v1.
func APIKeyCookie(name string) Extractor {
	return func(r *http.Request) (string, string, bool) {
		cookie, err := r.Cookie(name)
		if err != nil {
			return "", "", false
		}

		return cookie.Name, cookie.Value, true
	}
}

// APIKeyQuery reads an apiKey scheme from the query parameter name.
func APIKeyQuery(name string) Extractor {
	return func(r *http.Request) (string, string, bool) {
		value := one(r.URL.Query()[name])

		return name, value, value != ""
	}
}

// HTTPAuth reads an http scheme from the Authorization header, as v1 did.
// prefix is the scheme name and a space, such as "Bearer ", in this case
// only; the value is what follows it.
func HTTPAuth(name string, prefix string) Extractor {
	return func(r *http.Request) (string, string, bool) {
		value, found := strings.CutPrefix(one(r.Header.Values("Authorization")), prefix)
		if !found {
			return "", "", false
		}

		return name, value, value != ""
	}
}

// HTTPScheme reads an http scheme, such as "Bearer", from the
// Authorization header. The scheme name matches in any case and may have
// more than one space after it, as RFC 9110 says; the value is what
// follows them.
func HTTPScheme(name string, scheme string) Extractor {
	return func(r *http.Request) (string, string, bool) {
		got, value, found := strings.Cut(one(r.Header.Values("Authorization")), " ")
		if !found || !strings.EqualFold(got, scheme) {
			return "", "", false
		}

		value = strings.TrimLeft(value, " ")

		return name, value, value != ""
	}
}

// one is the only value of a header or a query parameter, or "" when the
// request has none or more than one. Readers differ on which of several
// values counts, so a proxy could check one credential and the service
// read another; a credential sent twice is none. A cookie may come twice,
// for two paths, and keeps the first, as browsers send the cookie of the
// longer path first.
func one(values []string) string {
	if len(values) != 1 {
		return ""
	}

	return values[0]
}

// checkSecurity runs the requirement branches of an operation in order; the
// first branch whose every scheme passes wins. With skip, it only collects
// every credential it can find and passes.
func checkSecurity(c *call, branches [][]scheme, skip bool) (map[SecurityScheme]string, bool) {
	if skip {
		return collectCredentials(c.r, branches), true
	}

	for _, branch := range branches {
		if results, ok := checkBranch(c, branch); ok {
			return results, true
		}
	}

	return nil, false
}

// checkBranch keeps its own results, so a branch that fails half way does
// not leak its credentials into the request. A branch without all its
// credentials fails before any check runs.
func checkBranch(c *call, branch []scheme) (map[SecurityScheme]string, bool) {
	type sent struct{ name, value string }
	creds := make([]sent, len(branch))
	for i, s := range branch {
		name, value, ok := s.extract(c.r)
		if !ok {
			return nil, false
		}

		creds[i] = sent{name, value}
	}

	var results map[SecurityScheme]string
	for i, s := range branch {
		name, value := creds[i].name, creds[i].value
		if err := s.check(c.r, s.name, name, value); err != nil {
			c.emit(Event{
				Kind:   EventSchemeFailed,
				Field:  string(s.name),
				Result: RequestProcessingResult{err: err, typ: SecurityCheckFailed, field: string(s.name)},
			})

			return nil, false
		}

		c.emit(Event{Kind: EventSchemePassed, Field: string(s.name)})

		if results == nil {
			results = make(map[SecurityScheme]string, len(branch))
		}

		results[s.name] = value
	}

	return results, true
}

func collectCredentials(r *http.Request, branches [][]scheme) map[SecurityScheme]string {
	var results map[SecurityScheme]string
	for _, branch := range branches {
		for _, s := range branch {
			_, value, ok := s.extract(r)
			if !ok {
				continue
			}

			if results == nil {
				results = map[SecurityScheme]string{}
			}

			results[s.name] = value
		}
	}

	return results
}
