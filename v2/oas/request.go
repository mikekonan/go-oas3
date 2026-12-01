package oas

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
)

// Conv turns the raw text of a parameter into its Go value.
type Conv[T any] func(raw string) (T, error)

// Check looks at the raw text of a parameter before it is converted. An
// error stops parsing of the request.
type Check func(name string, raw string) error

// Decoder reads a request body into dst.
type Decoder[B any] func(r io.Reader, dst *B) error

// RequestMeta is what every generated request carries besides its
// parameters and body.
type RequestMeta struct {
	// ProcessingResult says whether parsing passed, and if not, where and
	// why it stopped.
	ProcessingResult RequestProcessingResult
	// SecurityCheckResults holds the credentials of the security branch
	// that passed.
	SecurityCheckResults map[SecurityScheme]string

	raw  *http.Request
	body []byte
}

// Request is embedded in the request of the operation K.
type Request[K any] struct {
	RequestMeta
	_ [0]K
}

// Parser fills a generated request from an *http.Request. It stops at the
// first failure: every later call does nothing, so the generated parse code
// is a flat list of calls.
type Parser struct {
	c      *call
	meta   *RequestMeta
	path   PathFunc
	body   io.Reader
	query  url.Values
	failed bool
}

var errSkip = errors.New("skip")

// Str is the converter of a string parameter.
func Str[S ~string](raw string) (S, error) {
	return S(raw), nil
}

// Enum is the converter of an enum parameter: the value must pass its own
// Check.
func Enum[E interface {
	~string
	Check() error
}](raw string) (E, error) {
	e := E(raw)
	if err := e.Check(); err != nil {
		return e, err
	}

	return e, nil
}

// Lax wraps a converter that cannot fail, such as cast.ToInt.
func Lax[T any](f func(v any) T) Conv[T] {
	return func(raw string) (T, error) {
		return f(raw), nil
	}
}

// Then parses the raw text into A and takes T from it, for types like
// currency.Currency whose field holds only its code.
func Then[A any, T any](parse func(raw string) (A, error), get func(a A) T) Conv[T] {
	return func(raw string) (T, error) {
		a, err := parse(raw)
		if err != nil {
			var zero T

			return zero, err
		}

		return get(a), nil
	}
}

// Required fails on an empty parameter.
func Required(name string, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s is empty", name)
	}

	return nil
}

// Optional leaves an empty parameter at its zero value and stops the checks
// after it.
func Optional(_ string, raw string) error {
	if raw == "" {
		return errSkip
	}

	return nil
}

// Match fails when the raw text does not match re.
func Match(re *regexp.Regexp) Check {
	return func(name string, raw string) error {
		if !re.MatchString(raw) {
			return fmt.Errorf("%s not matched by the '%s' regex", name, re.String())
		}

		return nil
	}
}

// JSON decodes a JSON body.
func JSON[B any](r io.Reader, dst *B) error {
	return json.NewDecoder(r).Decode(dst)
}

// XML decodes an XML body.
func XML[B any](r io.Reader, dst *B) error {
	return xml.NewDecoder(r).Decode(dst)
}

// Bytes reads a binary body as is.
func Bytes[B ~[]byte](r io.Reader, dst *B) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	*dst = B(data)

	return nil
}

// GetProcessingResult is the outcome of parsing.
func (m RequestMeta) GetProcessingResult() RequestProcessingResult {
	return m.ProcessingResult
}

// GetSecurityCheckResults are the credentials that passed.
func (m RequestMeta) GetSecurityCheckResults() map[SecurityScheme]string {
	return m.SecurityCheckResults
}

// Raw is the incoming request.
func (m RequestMeta) Raw() *http.Request {
	return m.raw
}

// RawBody is the request body as read before parsing. It is set only when
// the mux was built with BufferBody.
func (m RequestMeta) RawBody() []byte {
	return m.body
}

func (r *Request[K]) meta() *RequestMeta {
	return &r.RequestMeta
}

// Header reads the header name into dst.
func (p *Parser) Header[T any](name string, dst *T, conv Conv[T], checks ...Check) {
	if !p.failed {
		p.set(InHeader, name, p.c.r.Header.Get(name), dst, conv, checks)
	}
}

// Path reads the path parameter name into dst.
func (p *Parser) Path[T any](name string, dst *T, conv Conv[T], checks ...Check) {
	if !p.failed {
		p.set(InPath, name, p.path(p.c.r, name), dst, conv, checks)
	}
}

// Query reads the query parameter name into dst.
func (p *Parser) Query[T any](name string, dst *T, conv Conv[T], checks ...Check) {
	if p.failed {
		return
	}

	if p.query == nil {
		p.query = p.c.r.URL.Query()
	}

	p.set(InQuery, name, p.query.Get(name), dst, conv, checks)
}

// Validate runs the schema check of a parameter group or of the body.
func (p *Parser) Validate(in In, validate func() error) {
	if p.failed {
		return
	}

	if err := validate(); err != nil {
		p.fail(Event{Kind: EventValidationFailed, In: in}, validationFailed(in), err)

		return
	}

	if in != InBody {
		p.c.emit(Event{Kind: EventPartParsed, In: in})
	}
}

// Body decodes the request body into dst. dst keeps its zero value when
// decoding fails.
func (p *Parser) Body[B any](dst *B, decode Decoder[B]) {
	if p.failed {
		return
	}

	var body B
	if err := decode(p.body, &body); err != nil {
		p.fail(Event{Kind: EventParseFailed, In: InBody}, BodyUnmarshalFailed, err)

		return
	}

	*dst = body

	p.c.emit(Event{Kind: EventPartParsed, In: InBody})
}

func (p *Parser) set[T any](in In, name string, raw string, dst *T, conv Conv[T], checks []Check) {
	for _, check := range checks {
		err := check(name, raw)
		if errors.Is(err, errSkip) {
			return
		}

		if err != nil {
			p.fail(Event{Kind: EventParseFailed, In: in, Field: name}, parseFailed(in), err)

			return
		}
	}

	v, err := conv(raw)
	if err != nil {
		p.fail(Event{Kind: EventParseFailed, In: in, Field: name}, parseFailed(in), err)

		return
	}

	*dst = v
}

func (p *Parser) fail(e Event, t ResultType, err error) {
	p.failed = true
	p.meta.ProcessingResult = RequestProcessingResult{err: err, typ: t, field: e.Field}
	e.Result = p.meta.ProcessingResult
	p.c.emit(e)
}
