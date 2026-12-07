package oas

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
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
	// SecurityCheckResults holds the credentials that passed their guards:
	// those of the security branch that let the request in, or with
	// x-go-skip-security-check each one whose guard passed. With -compat
	// and x-go-skip-security-check nothing is checked, as in v1, and it
	// holds every credential sent.
	SecurityCheckResults map[SecurityScheme]string

	raw  *http.Request
	op   *Operation
	body *payload
}

// payload is the request body of an operation that declares one. It is
// read on first use: the guards come first, so a request that they, or a
// missing credential, turn away is answered without reading its body.
type payload struct {
	// read reads the body; nil once it ran, or once the request is over.
	read func() ([]byte, error)
	data []byte
	err  error
}

// lazyBody is the body of a copy that Raw gives: it reads the payload on
// the first Read.
type lazyBody struct {
	p *payload
	r *bytes.Reader
}

// Request is embedded in the request of the operation K.
type Request[K any] struct {
	RequestMeta
	_ [0]K
}

// Parser fills a generated request from an *http.Request. It stops at the
// first failure: every later call does nothing, so the generated parse code
// is a flat list of calls. The mux runs parse twice: once for the
// parameters, and once for the body after the guards let the request in.
type Parser struct {
	c    *call
	meta *RequestMeta
	path PathFunc
	body io.Reader
	data []byte
	// bodyErr fails the body before it is decoded.
	bodyErr error
	query   url.Values
	failed  bool
	// part is what this pass of parse reads: the parameters, or the body.
	part part
}

var (
	errSkip = errors.New("skip")
	regexps sync.Map
)

// defaultText is how OrDefault hands its text to set.
type defaultText string

// valueError is a parameter or a body that did not convert, with a text
// that does not show the value. The value may be a credential or a value
// that x-log masks, and the text reaches the log line of the request.
// Unwrap gives the cause as the converter returned it.
type valueError struct {
	text string
	err  error
}

func (d defaultText) Error() string {
	return "default " + string(d)
}

func (e *valueError) Error() string {
	return e.text
}

func (e *valueError) Unwrap() error {
	return e.err
}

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

// OneOf is the Check of an enum: nil when v is one of values, else err.
func OneOf[E comparable](v E, err error, values ...E) error {
	if slices.Contains(values, v) {
		return nil
	}

	return err
}

// IsEmail is the check of format email: an address such as a@b.org,
// without a display name or angle brackets.
func IsEmail(s string) bool {
	a, err := mail.ParseAddress(s)

	return err == nil && a.Name == "" && a.Address == s
}

// IsURI is the check of format uri: an absolute URI, with a scheme and
// without spaces.
func IsURI(s string) bool {
	u, err := url.Parse(s)

	return err == nil && u.Scheme != "" && !strings.ContainsAny(s, " \t\r\n")
}

// Unique is the check of uniqueItems: no two items of the list are the
// same. It compares the items by their JSON form, as JSON Schema does, so
// it takes a list of any type without reflect. A MarshalJSON that leaves a
// field out, such as the one of a type with a writeOnly property, leaves
// it out of the comparison too.
func Unique(list any) error {
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}

	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}

	seen := make(map[string]bool, len(items))
	for i, item := range items {
		if seen[string(item)] {
			return fmt.Errorf("item %d repeats an earlier item", i)
		}

		seen[string(item)] = true
	}

	return nil
}

// Has is the check of required on a map: the map has each of the keys. It
// reads the map in its JSON form, as Unique does, so it takes a map of any
// value type. A nil map is absent and passes: Required checks that it is
// there.
func Has(keys ...string) func(value any) error {
	return func(value any) error {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}

		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return err
		}

		for _, key := range keys {
			if _, ok := m[key]; m != nil && !ok {
				return fmt.Errorf("the key %q is required", key)
			}
		}

		return nil
	}
}

// MultipleOf is the check of multipleOf: the value divided by base is a
// whole number. Both are compared as the decimals they are written as, so
// 0.3 is a multiple of 0.1, which float64 division gets wrong. The value is
// read in its JSON form, so any number type passes, also a named type of a
// schema such as Count, and so does a pointer to one. A nil pointer passes.
func MultipleOf(base string) func(value any) error {
	return func(value any) error {
		text, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("multipleOf cannot read a %T: %w", value, err)
		}

		if string(text) == "null" {
			return nil
		}

		b, okBase := new(big.Rat).SetString(base)
		r, okValue := new(big.Rat).SetString(string(text))
		if !okBase || !okValue || b.Sign() <= 0 {
			return fmt.Errorf("multipleOf cannot divide %s by %s", text, base)
		}

		if !r.Quo(r, b).IsInt() {
			return fmt.Errorf("must be a multiple of %s", base)
		}

		return nil
	}
}

// DecodeEnum is the UnmarshalJSON of an enum: a JSON string that passes
// Check. e does not change on an error.
func DecodeEnum[E interface {
	~string
	Check() error
}](data []byte, e *E) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	return TextEnum([]byte(raw), e)
}

// EncodeEnum is the MarshalJSON of a nullable enum that has no "" among
// its values: its zero value goes out as null, which the schema allows,
// and not as "", which it does not.
func EncodeEnum[E ~string](e E) ([]byte, error) {
	if e == "" {
		return []byte("null"), nil
	}

	return json.Marshal(string(e))
}

// TextEnum is the UnmarshalText of an enum, which encoding/xml calls for
// an element and an attribute: text that passes Check. e does not change
// on an error.
func TextEnum[E interface {
	~string
	Check() error
}](text []byte, e *E) error {
	v, err := Enum[E](string(text))
	if err != nil {
		return err
	}

	*e = v

	return nil
}

// Take takes the value of a required property into dst. A missing or
// null value, a nil v, is the error missing.
func Take[T any](v *T, dst *T, missing error) error {
	if v == nil {
		return missing
	}

	*dst = *v

	return nil
}

// TakeOr decodes raw, an optional property as sent, into dst, or sets def
// when the property did not come. A sent null keeps the zero: null is a
// value, not a property that did not come.
func TakeOr[T any](raw json.RawMessage, dst *T, def T, key string) error {
	if raw == nil {
		*dst = def

		return nil
	}

	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}

	return nil
}

// Once takes the one element of a property that the XML decoder of a type
// reads into a list. encoding/xml keeps the last of a repeated element,
// and a reader of the first one, such as a proxy, sees another value, so
// a repeat fails, as a repeated JSON key does. missing is the error of a
// required element that did not come, nil for an optional one.
func Once[T any](list []T, dst *T, name string, missing error) error {
	switch len(list) {
	case 0:
		return missing
	case 1:
		*dst = list[0]

		return nil
	default:
		return fmt.Errorf("%s is repeated", name)
	}
}

// Attrs fails an element with an attribute twice. XML does not allow it,
// and encoding/xml keeps the last one.
func Attrs(start xml.StartElement) error {
	seen := make(map[xml.Name]bool, len(start.Attr))
	for _, a := range start.Attr {
		if seen[a.Name] {
			return fmt.Errorf("attribute %s is repeated", a.Name.Local)
		}

		seen[a.Name] = true
	}

	return nil
}

// Base64 is a value of format byte in a spec with XML. encoding/json reads
// and writes a []byte as base64, as the format says, but encoding/xml takes
// its text as it is. These methods make XML use base64 too; JSON does not
// see them.
type Base64 []byte

// MarshalXML writes the element as base64.
func (b Base64) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	return e.EncodeElement(base64.StdEncoding.EncodeToString(b), start)
}

// UnmarshalXML reads the element as base64.
func (b *Base64) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var text string
	if err := d.DecodeElement(&text, &start); err != nil {
		return err
	}

	return b.decode(text)
}

// MarshalXMLAttr writes the attribute as base64.
func (b Base64) MarshalXMLAttr(name xml.Name) (xml.Attr, error) {
	return xml.Attr{Name: name, Value: base64.StdEncoding.EncodeToString(b)}, nil
}

// UnmarshalXMLAttr reads the attribute as base64.
func (b *Base64) UnmarshalXMLAttr(attr xml.Attr) error {
	return b.decode(attr.Value)
}

// decode skips XML whitespace, as XML Schema does in base64Binary, so a
// value split into lines reads.
func (b *Base64) decode(text string) error {
	text = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}

		return r
	}, text)
	out, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return fmt.Errorf("not base64: %w", err)
	}

	*b = out
	return nil
}

// GivenOrNull gives missing when v is nil and the JSON object data does
// not have key: a required property that may be null did not come. A nil v
// with the key came as null.
func GivenOrNull[T any](v *T, data []byte, key string, missing error) error {
	if v != nil || hasKey(data, key) {
		return nil
	}

	return missing
}

// Keys checks the keys of the JSON object data, as the schema of a type
// with the properties names says: at least least keys, at most most unless
// most is below 0, and when closed no key but names. A key that names a
// property in another case, such as "TITLE" for "title", fails too:
// encoding/json fills the property with it, and a reader that matches the
// case, such as a proxy, does not see it. A key sent twice counts once.
// Data that is not an object passes, as its decoder gives the error.
func Keys(data []byte, least int, most int, closed bool, names ...string) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}

	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil
		}

		key, _ := t.(string)
		if !slices.Contains(names, key) && (closed || slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, key) })) {
			return fmt.Errorf("%s is not a property of the object", strconv.Quote(key))
		}

		seen[key] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil
		}
	}

	switch {
	case len(seen) < least:
		return fmt.Errorf("the object has %d properties, fewer than %d", len(seen), least)
	case most >= 0 && len(seen) > most:
		return fmt.Errorf("the object has %d properties, more than %d", len(seen), most)
	}

	return nil
}

// Given gives missing when v is nil: a required property that is a
// pointer did not come, or came as null.
func Given[T any](v *T, missing error) error {
	if v == nil {
		return missing
	}

	return nil
}

// Trim trims the spaces around the value s points to; a nil s stays nil.
func Trim[S ~string](s *S) {
	if s != nil {
		*s = S(strings.TrimSpace(string(*s)))
	}
}

// Lax wraps a converter that cannot fail, such as cast.ToInt.
func Lax[T any](f func(v any) T) Conv[T] {
	return func(raw string) (T, error) {
		return f(raw), nil
	}
}

// Int is the converter of an integer parameter, also of a type of the
// spec such as Count or of an x-go-type such as time.Duration. A value out
// of the range of I fails. The text goes through int, so on a 32-bit
// platform an int64 type takes the range of int32.
func Int[I ~int | ~int8 | ~int16 | ~int32 | ~int64](raw string) (I, error) {
	n, err := strconv.Atoi(raw)
	if err == nil && int(I(n)) != n {
		err = &strconv.NumError{Func: "Atoi", Num: raw, Err: strconv.ErrRange}
	}

	return I(n), err
}

// Float is the converter of a number parameter. NaN and infinity are not
// numbers of JSON, and NaN passes every bound. strconv also reads a hex
// float such as 0x1p-1 and digits split by _, which a proxy or a cache
// that checks the value as the spec says does not read as a number.
func Float[F ~float64](raw string) (F, error) {
	if strings.ContainsAny(raw, "xX_") {
		return 0, &strconv.NumError{Func: "ParseFloat", Num: raw, Err: strconv.ErrSyntax}
	}

	f, err := strconv.ParseFloat(raw, 64)
	if err == nil && (math.IsNaN(f) || math.IsInf(f, 0)) {
		err = fmt.Errorf("%q is not a finite number", raw)
	}

	return F(f), err
}

// Bool is the converter of a boolean parameter: "true" or "false", the
// values of the spec. strconv.ParseBool also reads 1, t, TRUE and others,
// so a proxy or a cache that checks the value as the spec says sees
// another request than the service.
func Bool[B ~bool](raw string) (B, error) {
	switch raw {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, &strconv.NumError{Func: "ParseBool", Num: raw, Err: strconv.ErrSyntax}
	}
}

// Regexp is the compiled regular expression of the spec. The generator
// checked that expr compiles; each one is compiled once per process.
func Regexp(expr string) *regexp.Regexp {
	if re, ok := regexps.Load(expr); ok {
		return re.(*regexp.Regexp)
	}

	re, _ := regexps.LoadOrStore(expr, regexp.MustCompile(expr))

	return re.(*regexp.Regexp)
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

// NonZero fails when the text is a number equal to zero. The rules of a
// schema skip zero, as they cannot tell it from a value that is not sent,
// so a sent optional number whose bounds reject zero is checked here. Text
// that is not a number passes and fails in the converter.
func NonZero(name string, raw string) error {
	if f, err := strconv.ParseFloat(raw, 64); err == nil && f == 0 {
		return fmt.Errorf("%s is 0, which its bounds do not allow", name)
	}

	return nil
}

// OrDefault reads an empty parameter as text, the default of the spec, as if
// the client sent it: the checks after it and the converter see text. A
// list default is its items joined with commas.
func OrDefault(text string) Check {
	return func(_ string, raw string) error {
		if raw == "" {
			return defaultText(text)
		}

		return nil
	}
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

// errTrailing: the body has more after its value. dst is decoded, and
// LaxBody lets the rest go, as v1 did.
var errTrailing = errors.New("the body has data after its value")

// JSON decodes a JSON body. A body with anything but spaces after the value
// fails: a proxy that reads the second value, or the whole text, would see
// another request than the service.
func JSON[B any](r io.Reader, dst *B) error {
	d := json.NewDecoder(r)
	if err := d.Decode(dst); err != nil {
		return err
	}

	rest, err := io.ReadAll(io.MultiReader(d.Buffered(), r))
	if err != nil {
		return err
	}

	if len(bytes.TrimSpace(rest)) > 0 {
		return errTrailing
	}

	return nil
}

// XML decodes an XML body. After the root element only spaces, comments
// and processing instructions may come, as XML allows.
func XML[B any](r io.Reader, dst *B) error {
	d := xml.NewDecoder(r)
	if err := d.Decode(dst); err != nil {
		return err
	}

	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("%w: %w", errTrailing, err)
		}

		_, start := tok.(xml.StartElement)
		text, isText := tok.(xml.CharData)
		if start || isText && len(bytes.TrimSpace(text)) > 0 {
			return errTrailing
		}
	}
}

// Bytes reads a body as it is: bytes, or text such as text/plain.
func Bytes[B ~[]byte | ~string](r io.Reader, dst *B) error {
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

// GetSecurityCheckResults are the credentials that passed, see
// SecurityCheckResults.
func (m RequestMeta) GetSecurityCheckResults() map[SecurityScheme]string {
	return m.SecurityCheckResults
}

// Operation describes the operation of the request. It is a copy.
func (m RequestMeta) Operation() Operation {
	if m.op == nil {
		return Operation{}
	}

	return *m.op.clone()
}

// Raw is a copy of the incoming request: its own headers, URL and form,
// and a body that reads from the start. A guard or a step that changes it
// changes nothing for the handler. Each call makes a new copy.
func (m RequestMeta) Raw() *http.Request {
	if m.raw == nil {
		return nil
	}

	r := m.raw.Clone(m.raw.Context())
	if m.body != nil {
		r.Body = io.NopCloser(&lazyBody{p: m.body})
	}

	return r
}

// RawBody is a copy of the request body, or nil when the operation
// declares no request body. The first call reads the body, up to the
// limit; a guard or a step that calls it reads the body of every request
// it sees. After the request is over, a body that was never read stays
// nil. A guard or a step that changes the copy changes nothing for the
// handler.
func (m RequestMeta) RawBody() []byte {
	data, _ := m.body.load()

	return bytes.Clone(data)
}

// Fail ends the request with err. A mark of Deny or Forbid, else the
// classifier of Mount gives its class, the class gives a status the
// operation declares, and the policy of the operation decides what the
// client sees.
func (r Request[K]) Fail(err error) Response[K] {
	return Response[K]{r: failed(Failure{Err: err})}
}

func (r *Request[K]) meta() *RequestMeta {
	return &r.RequestMeta
}

// load reads the body once. A nil payload is no body.
func (b *payload) load() ([]byte, error) {
	if b == nil {
		return nil, nil
	}

	if b.read != nil {
		read := b.read
		b.read = nil
		b.data, b.err = read()
	}

	return b.data, b.err
}

// seal ends reading: a body not read by now stays unread. It writes only
// then, so a goroutine of the handler may still read a body read before.
func (b *payload) seal() {
	if b != nil && b.read != nil {
		b.read = nil
	}
}

func (l *lazyBody) Read(dst []byte) (int, error) {
	if l.r == nil {
		data, _ := l.p.load()
		l.r = bytes.NewReader(data)
	}

	return l.r.Read(dst)
}

// Header reads the header name into dst.
func (p *Parser) Header[T any](name string, dst *T, conv Conv[T], checks ...Check) {
	if v, ok := p.scalar(InHeader, name); ok {
		p.set(InHeader, name, v, dst, conv, checks)
	}
}

// Path reads the path parameter name into dst.
func (p *Parser) Path[T any](name string, dst *T, conv Conv[T], checks ...Check) {
	if v, ok := p.scalar(InPath, name); ok {
		p.set(InPath, name, v, dst, conv, checks)
	}
}

// Query reads the query parameter name into dst.
func (p *Parser) Query[T any](name string, dst *T, conv Conv[T], checks ...Check) {
	if v, ok := p.scalar(InQuery, name); ok {
		p.set(InQuery, name, v, dst, conv, checks)
	}
}

// List reads a list whose items are separated by commas: a header, a path
// parameter or a query parameter with explode: false. The lines of a
// header are one list, as RFC 9110 says, and so are the repeats of a query
// key; an empty one adds no item. dst may be a list type of its own, such
// as an x-go-type.
func (p *Parser) List[S ~[]T, T any](in In, name string, dst *S, conv Conv[T], checks ...Check) {
	text, ok := p.value(in, name)
	if !ok {
		return
	}

	switch in {
	case InHeader:
		text = joined(p.c.r.Header.Values(name))
	case InQuery:
		text = joined(p.queryValues()[name])
	}

	// The items of an escaped path parameter are split before they are
	// decoded, so an encoded comma stays in its item. Other text is split
	// as set hands it over, which may be a default.
	raw, escaped := p.raw(in, name)
	p.set(in, name, text, dst, func(text string) (S, error) {
		if !escaped {
			raw = text
		}

		if raw == "" {
			return nil, nil
		}

		items := strings.Split(raw, ",")
		for i := range items {
			item, err := unescape(strings.TrimSpace(items[i]), escaped)
			if err != nil {
				return nil, err
			}

			items[i] = item
		}

		return convAll[S](items, conv)
	}, checks)
}

// QueryAll reads a query list sent as repeated keys, as explode: true (the
// default) asks. The checks see the values joined with commas. dst may be
// a list type of its own, such as an x-go-type.
func (p *Parser) QueryAll[S ~[]T, T any](name string, dst *S, conv Conv[T], checks ...Check) {
	if p.failed || p.part != inParams {
		return
	}

	values := p.queryValues()[name]
	joined := strings.Join(values, ",")
	p.set(InQuery, name, joined, dst, func(text string) (S, error) {
		if text != joined {
			// The text of a default.
			values = strings.Split(text, ",")
		}

		return convAll[S](values, conv)
	}, checks)
}

// Ptr reads a parameter into a pointer (x-go-pointer). With Optional among
// the checks the pointer stays nil when the parameter is absent.
func (p *Parser) Ptr[T any](in In, name string, dst **T, conv Conv[T], checks ...Check) {
	v, ok := p.scalar(in, name)
	if !ok {
		return
	}

	p.set(in, name, v, dst, func(raw string) (*T, error) {
		v, err := conv(raw)

		return &v, err
	}, checks)
}

// Validate runs the schema check of a parameter group or of the body,
// which parse wrote into dst. When the request fails here, or failed
// before, dst goes back to its zero value: the guards of a request that
// does not parse see no value that broke its rules, and no group that a
// failure left half read. PassBadRequests keeps dst for the handler.
func (p *Parser) Validate[T any](in In, dst *T, validate func() error) {
	if (in == InBody) != (p.part == inBody) {
		return
	}

	if !p.failed && !(in == InBody && p.noBody()) {
		err := validate()
		switch {
		case err != nil:
			p.fail(Event{Kind: EventValidationFailed, In: in, Field: errField(err)}, validationFailed(in), err)
		case in != InBody:
			p.c.emit(Event{Kind: EventPartParsed, In: in})
		}
	}

	if p.failed && !p.c.rt.pass {
		*dst = *new(T)
	}
}

// Body decodes the request body into dst. dst keeps its zero value when
// decoding fails, and when an optional body is not sent. It runs in the
// second pass, after the guards.
func (p *Parser) Body[B any](dst *B, decode Decoder[B]) {
	if p.part != inBody || p.failed || p.noBody() {
		return
	}

	var body B
	err := p.bodyErr
	if err == nil {
		err = decode(p.body, &body)
		if errors.Is(err, errTrailing) && p.c.m.laxBody {
			err = nil
		}

		if err != nil && len(p.data) == 0 && !p.c.m.laxBody {
			// A required body that is empty and that the decoder cannot
			// read as empty, such as JSON. Empty bytes are a body.
			err = errBodyRequired
		}
	}

	if err != nil {
		p.fail(Event{Kind: EventParseFailed, In: InBody}, BodyUnmarshalFailed, p.hideBody(err))

		return
	}

	*dst = body

	p.c.emit(Event{Kind: EventPartParsed, In: InBody})
}

func (p *Parser) set[T any](in In, name string, raw string, dst *T, conv Conv[T], checks []Check) {
	for _, check := range checks {
		err := check(name, raw)
		if text, ok := errors.AsType[defaultText](err); ok {
			raw, err = string(text), nil
		}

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
		p.fail(Event{Kind: EventParseFailed, In: in, Field: name}, parseFailed(in), p.hideValue(raw, err))

		return
	}

	*dst = v
}

// value is the decoded text of the parameter. ok is false when parsing
// has stopped, before or here.
func (p *Parser) value(in In, name string) (string, bool) {
	if p.failed || p.part != inParams {
		return "", false
	}

	raw, escaped := p.raw(in, name)
	v, err := unescape(raw, escaped)
	if err != nil {
		p.fail(Event{Kind: EventParseFailed, In: in, Field: name}, parseFailed(in), p.hideValue(raw, err))

		return "", false
	}

	return v, true
}

// scalar is value for a parameter that holds one value. Such a header or
// query parameter sent more than once fails: readers differ on which of
// the values counts (Go takes the first, many proxies the last), so a
// check in front of the service could pass one value and the service
// read another. -compat takes the first, as v1 did.
func (p *Parser) scalar(in In, name string) (string, bool) {
	v, ok := p.value(in, name)
	if !ok || p.c.m.laxBody {
		return v, ok
	}

	n := 0
	switch in {
	case InHeader:
		n = len(p.c.r.Header.Values(name))
	case InQuery:
		n = len(p.queryValues()[name])
	}

	if n > 1 {
		p.fail(Event{Kind: EventParseFailed, In: in, Field: name}, parseFailed(in), fmt.Errorf("the parameter is sent %d times, not once", n))

		return "", false
	}

	return v, true
}

// raw is the text of the parameter as the request has it. The router
// matches the escaped path when the request has one (r.URL.RawPath, set
// when the client encoded a character such as / that the decoded path
// cannot tell apart), and then gives a path parameter still encoded:
// escaped is true.
func (p *Parser) raw(in In, name string) (raw string, escaped bool) {
	switch in {
	case InHeader:
		return p.c.r.Header.Get(name), false
	case InPath:
		return p.path(p.c.r, name), p.c.r.URL.RawPath != ""
	default:
		return p.queryValues().Get(name), false
	}
}

// joined is values as one comma-separated text, without the empty ones.
func joined(values []string) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			parts = append(parts, v)
		}
	}

	return strings.Join(parts, ",")
}

func unescape(raw string, escaped bool) (string, error) {
	if !escaped {
		return raw, nil
	}

	return url.PathUnescape(raw)
}

func (p *Parser) queryValues() url.Values {
	if p.query == nil {
		p.query = p.c.r.URL.Query()
	}

	return p.query
}

// noBody: the body is optional and the client sent none.
func (p *Parser) noBody() bool {
	return len(p.data) == 0 && p.bodyErr == nil && !p.c.op.BodyRequired && !p.c.m.laxBody
}

// release starts the pass of the body: it reads the body and checks it
// before it is decoded. A request that failed before keeps its body unread.
func (p *Parser) release() {
	p.part = inBody
	if !p.failed && p.meta.body != nil {
		// The content type is a header: a body sent under a wrong one is
		// not read, unless a guard read it.
		p.bodyErr = p.c.m.contentType(p.c, p.c.r.ContentLength > 0)
		if p.bodyErr == nil {
			p.data, p.bodyErr = p.meta.body.load()
		}

		if p.bodyErr == nil {
			p.bodyErr = p.c.m.checkBody(p.c, p.data)
		}

		p.body = bytes.NewReader(p.data)
	}
}

func (p *Parser) fail(e Event, t ResultType, err error) {
	p.failed = true
	p.meta.ProcessingResult = RequestProcessingResult{err: err, typ: t, field: e.Field}
	e.Result = p.meta.ProcessingResult
	p.c.emit(e)
}

// fieldErrors is the shape of validation.Errors of ozzo-validation, the
// error of the Validate methods of the generated code: field names to
// errors, as a JSON object.
type fieldErrors interface {
	error
	Filter() error
	MarshalJSON() ([]byte, error)
}

// errField is the path of the first field in fieldErrors, by sorted keys:
// "size.width". It is "" for any other error.
func errField(err error) string {
	fe, ok := errors.AsType[fieldErrors](err)
	if !ok {
		return ""
	}

	raw, mErr := fe.MarshalJSON()
	var path []string
	for mErr == nil {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
			break
		}

		k := slices.Min(slices.Collect(maps.Keys(m)))
		path = append(path, k)
		raw = m[k]
	}

	return strings.Join(path, ".")
}

// hideValue is hideValue, but -compat keeps the text of v1, which a v1
// service may send to the client.
func (p *Parser) hideValue(raw string, err error) error {
	if p.c.m.laxBody {
		return err
	}

	return hideValue(raw, err)
}

// hideBody is hideValue for a body that did not decode: the texts of
// encoding/json, strconv and time get the value of the field cut out. A
// field may be writeOnly, or one that x-log masks. A decoder of an
// x-go-type of your own keeps its text. -compat keeps the text of v1.
func (p *Parser) hideBody(err error) error {
	if p.c.m.laxBody {
		return err
	}

	text := err.Error()
	if e, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		safe := *e
		safe.Value, _, _ = strings.Cut(e.Value, " ")
		text = strings.Replace(text, e.Error(), safe.Error(), 1)
	}

	if e, ok := errors.AsType[*strconv.NumError](err); ok {
		safe := *e
		safe.Num = "..."
		text = strings.Replace(text, e.Error(), safe.Error(), 1)
	}

	if e, ok := errors.AsType[*time.ParseError](err); ok {
		safe := *e
		safe.Value, safe.ValueElem = "...", "..."
		text = strings.Replace(text, e.Error(), safe.Error(), 1)
	}

	return &valueError{text: text, err: err}
}

// hideValue takes raw out of the text of err: strconv names the function
// and the reason, other converters get raw, as written and quoted, cut
// out. A list item is hidden on its own, as v1 had no list parameters.
func hideValue(raw string, err error) error {
	if _, ok := errors.AsType[*valueError](err); ok {
		return err
	}

	text := err.Error()
	if ne, ok := errors.AsType[*strconv.NumError](err); ok {
		text = "strconv." + ne.Func + ": " + ne.Err.Error()
	} else if raw != "" {
		text = strings.ReplaceAll(strings.ReplaceAll(text, strconv.Quote(raw), `"..."`), raw, "...")
	}

	return &valueError{text: text, err: err}
}

func convAll[S ~[]T, T any](items []string, conv Conv[T]) (S, error) {
	out := make(S, 0, len(items))
	for _, item := range items {
		v, err := conv(item)
		if err != nil {
			return nil, hideValue(item, err)
		}

		out = append(out, v)
	}

	return out, nil
}

// hasKey tells whether the JSON object data has key at its top level. The
// match is exact: encoding/json also takes a key that differs in case, but
// strict here only turns such a null away as missing.
func hasKey(data []byte, key string) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}

	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return false
		}

		if t == key {
			return true
		}

		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return false
		}
	}

	return false
}
