// Package oas is the shared runtime of the code that go-oas3 generates.
//
// Generated packages describe operations as data and bind their types with
// generics: a response is tied to its operation, a parameter to its
// converter. Everything else - parsing, security, observation and writing
// the response - lives here once, for every generated package.
package oas

// In says which part of the request a value comes from.
type In uint8

const (
	InHeader In = iota + 1
	InPath
	InQuery
	InBody
)

// ResultType says how parsing of a request ended.
type ResultType uint8

const (
	ParseSucceed ResultType = iota
	BodyUnmarshalFailed
	BodyValidationFailed
	HeaderParseFailed
	HeaderValidationFailed
	QueryParseFailed
	QueryValidationFailed
	PathParseFailed
	PathValidationFailed
	SecurityParseFailed
	SecurityCheckFailed
)

// RequestProcessingResult is the outcome of parsing one request: which
// stage failed, on which field and why. The zero value means success.
type RequestProcessingResult struct {
	err   error
	typ   ResultType
	field string
}

// NewRequestProcessingResult builds a result, mostly for tests that call a
// service method directly.
func NewRequestProcessingResult(t ResultType, err error) RequestProcessingResult {
	return RequestProcessingResult{err: err, typ: t}
}

// Type is the failed stage, or ParseSucceed.
func (r RequestProcessingResult) Type() ResultType {
	return r.typ
}

// Err is the cause. Its text is the one go-oas3 v1 produced.
func (r RequestProcessingResult) Err() error {
	return r.err
}

// Field is the parameter or security scheme that failed. It is empty for the
// body and for validation of a whole group.
func (r RequestProcessingResult) Field() string {
	return r.field
}

// In is the part of the request that failed. It is zero for security
// failures and for success.
func (r RequestProcessingResult) In() In {
	switch r.typ {
	case HeaderParseFailed, HeaderValidationFailed:
		return InHeader
	case PathParseFailed, PathValidationFailed:
		return InPath
	case QueryParseFailed, QueryValidationFailed:
		return InQuery
	case BodyUnmarshalFailed, BodyValidationFailed:
		return InBody
	default:
		return 0
	}
}

func parseFailed(in In) ResultType {
	switch in {
	case InHeader:
		return HeaderParseFailed
	case InPath:
		return PathParseFailed
	case InQuery:
		return QueryParseFailed
	default:
		return BodyUnmarshalFailed
	}
}

func validationFailed(in In) ResultType {
	switch in {
	case InHeader:
		return HeaderValidationFailed
	case InPath:
		return PathValidationFailed
	case InQuery:
		return QueryValidationFailed
	default:
		return BodyValidationFailed
	}
}
