package oas

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// EventKind is a step of request processing that an Observer sees.
type EventKind uint8

const (
	// EventSchemeFailed: one security scheme rejected its credential.
	EventSchemeFailed EventKind = iota + 1
	// EventSchemePassed: one security scheme accepted its credential.
	EventSchemePassed
	// EventSecurityFailed: no security requirement of the operation passed.
	EventSecurityFailed
	// EventSecurityPassed: a security requirement of the operation passed.
	EventSecurityPassed
	// EventParseFailed: a parameter or the body could not be read.
	EventParseFailed
	// EventValidationFailed: a parameter group or the body broke the schema.
	EventValidationFailed
	// EventPartParsed: a parameter group was validated, or the body decoded.
	EventPartParsed
	// EventParsed: the whole request was parsed.
	EventParsed
	// EventHandled: the service returned a response that is not a redirect.
	EventHandled
	// EventRedirect: the service returned a redirect.
	EventRedirect
	// EventMarshaled: the response body was encoded.
	EventMarshaled
	// EventMarshalFailed: the response could not be built. The client gets 500.
	EventMarshalFailed
	// EventWritten: the response body was written.
	EventWritten
	// EventWriteFailed: writing the response body failed.
	EventWriteFailed
	// EventCompleted: the response was sent.
	EventCompleted
	// EventUndeclared: the service chose a status, a header or a content
	// type the spec does not declare for the operation. The client gets 500.
	// A failure status from 400 to 599 goes out without a body, and with
	// Free (-compat) the response goes out as it is: the event has no
	// Writer then, and the v1 Hooks do not get it, as v1 did not.
	EventUndeclared
	// EventFailed: the request failed: it did not parse, did not pass
	// security, or the service returned Fail. Err is the cause, whatever
	// the client sees; Status is what the client gets.
	EventFailed
	// EventDone: the request is over. It is the one final event: Status is
	// the status on the wire, Duration the time from the start, Class and
	// Err the first failure, Fields the values marked by x-log. The final
	// log line and the end of the span come from it.
	EventDone
	// EventStepFailed: a step of x-go-steps failed, in Before or in Finish,
	// or answered with what the operation does not declare. Field is the
	// name of the step, Err the cause. A service sends alerts from it.
	EventStepFailed
)

// Event is one step of processing a request. Only the fields that belong to
// the Kind are set.
type Event struct {
	Kind    EventKind
	Op      *Operation
	Request *http.Request
	// Writer is set for EventMarshalFailed and for an EventUndeclared that
	// turned into 500, for inspection. The runtime writes the response
	// itself.
	Writer http.ResponseWriter
	// In is the request part for parse, validation and part-parsed events.
	In In
	// Field is the parameter name, or the security scheme for scheme events.
	// For a broken rule it is the path of the first field that broke one,
	// such as size.width in the body, or x-tags.0 for an item of a list.
	Field string
	// Result is set for parse, validation and security failures.
	Result RequestProcessingResult
	// Err is the cause of a response failure.
	Err error
	// URL is the redirect target.
	URL string
	// Written is the number of body bytes written.
	Written int
	// Status is the undeclared status for EventUndeclared and the status
	// of the client for EventFailed and EventDone.
	Status int
	// Class is the class of the failure for EventFailed and EventDone.
	Class Class
	// Duration is the time the request took, for EventDone.
	Duration time.Duration
	// Fields are the values marked by x-log, for EventDone.
	Fields []slog.Attr
}

// Observer receives every event of request processing in one place.
type Observer interface {
	Observe(ctx context.Context, e Event)
}

// ObserverFunc adapts a function to Observer.
type ObserverFunc func(ctx context.Context, e Event)

// Observe calls f.
func (f ObserverFunc) Observe(ctx context.Context, e Event) {
	f(ctx, e)
}

// Hooks are the callbacks of go-oas3 v1. A *Hooks is an Observer, so the old
// hooks plug into Mount unchanged: oas.Observe(&oas.Hooks{...}). Nil fields
// are skipped.
type Hooks struct {
	RequestSecurityParseFailed    func(*http.Request, string, RequestProcessingResult)
	RequestSecurityParseCompleted func(*http.Request, string)
	RequestSecurityCheckFailed    func(*http.Request, string, string, RequestProcessingResult)
	RequestSecurityCheckCompleted func(*http.Request, string, string)
	RequestBodyUnmarshalFailed    func(*http.Request, string, RequestProcessingResult)
	RequestHeaderParseFailed      func(*http.Request, string, string, RequestProcessingResult)
	RequestPathParseFailed        func(*http.Request, string, string, RequestProcessingResult)
	RequestQueryParseFailed       func(*http.Request, string, string, RequestProcessingResult)
	RequestBodyValidationFailed   func(*http.Request, string, RequestProcessingResult)
	RequestHeaderValidationFailed func(*http.Request, string, RequestProcessingResult)
	RequestPathValidationFailed   func(*http.Request, string, RequestProcessingResult)
	RequestQueryValidationFailed  func(*http.Request, string, RequestProcessingResult)
	RequestBodyUnmarshalCompleted func(*http.Request, string)
	RequestHeaderParseCompleted   func(*http.Request, string)
	RequestPathParseCompleted     func(*http.Request, string)
	RequestQueryParseCompleted    func(*http.Request, string)
	RequestParseCompleted         func(*http.Request, string)
	RequestProcessingCompleted    func(*http.Request, string)
	RequestRedirectStarted        func(*http.Request, string, string)
	ResponseBodyMarshalCompleted  func(*http.Request, string)
	ResponseBodyWriteCompleted    func(*http.Request, string, int)
	ResponseBodyMarshalFailed     func(http.ResponseWriter, *http.Request, string, error)
	ResponseBodyWriteFailed       func(*http.Request, string, int, error)
	ServiceCompleted              func(*http.Request, string)
}

// Observe dispatches the event to the matching v1 hook.
func (h *Hooks) Observe(_ context.Context, e Event) {
	if h == nil {
		return
	}

	r, name := e.Request, e.Op.Name
	switch e.Kind {
	case EventSchemeFailed:
		call4(h.RequestSecurityCheckFailed, r, name, e.Field, e.Result)
	case EventSchemePassed:
		call3(h.RequestSecurityCheckCompleted, r, name, e.Field)
	case EventSecurityFailed:
		call3(h.RequestSecurityParseFailed, r, name, e.Result)
	case EventSecurityPassed:
		call2(h.RequestSecurityParseCompleted, r, name)
	case EventParseFailed:
		h.parseFailed(e)
	case EventValidationFailed:
		call3(pick4(e.In, h.RequestHeaderValidationFailed, h.RequestPathValidationFailed,
			h.RequestQueryValidationFailed, h.RequestBodyValidationFailed), r, name, e.Result)
	case EventPartParsed:
		call2(pick4(e.In, h.RequestHeaderParseCompleted, h.RequestPathParseCompleted,
			h.RequestQueryParseCompleted, h.RequestBodyUnmarshalCompleted), r, name)
	case EventParsed:
		call2(h.RequestParseCompleted, r, name)
	case EventHandled:
		call2(h.RequestProcessingCompleted, r, name)
	case EventRedirect:
		call3(h.RequestRedirectStarted, r, name, e.URL)
	case EventMarshaled:
		call2(h.ResponseBodyMarshalCompleted, r, name)
	case EventMarshalFailed, EventUndeclared:
		if h.ResponseBodyMarshalFailed != nil && e.Writer != nil {
			h.ResponseBodyMarshalFailed(e.Writer, r, name, e.Err)
		}
	case EventWritten:
		call3(h.ResponseBodyWriteCompleted, r, name, e.Written)
	case EventWriteFailed:
		if h.ResponseBodyWriteFailed != nil {
			h.ResponseBodyWriteFailed(r, name, e.Written, e.Err)
		}
	case EventCompleted:
		call2(h.ServiceCompleted, r, name)
	}
}

func (h *Hooks) parseFailed(e Event) {
	if e.In == InBody {
		call3(h.RequestBodyUnmarshalFailed, e.Request, e.Op.Name, e.Result)

		return
	}

	call4(pick4(e.In, h.RequestHeaderParseFailed, h.RequestPathParseFailed, h.RequestQueryParseFailed, nil),
		e.Request, e.Op.Name, e.Field, e.Result)
}

func pick4[F any](in In, header F, path F, query F, body F) F {
	switch in {
	case InHeader:
		return header
	case InPath:
		return path
	case InQuery:
		return query
	default:
		return body
	}
}

func call2[A, B any](f func(A, B), a A, b B) {
	if f != nil {
		f(a, b)
	}
}

func call3[A, B, C any](f func(A, B, C), a A, b B, c C) {
	if f != nil {
		f(a, b, c)
	}
}

func call4[A, B, C, D any](f func(A, B, C, D), a A, b B, c C, d D) {
	if f != nil {
		f(a, b, c, d)
	}
}
