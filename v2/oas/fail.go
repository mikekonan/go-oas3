package oas

import (
	"context"
	"fmt"
	"slices"
)

// Class is the kind of a failure. Each class has the statuses that fit it;
// the first one the operation declares is used.
type Class uint8

const (
	// Internal: 500.
	Internal Class = iota + 1
	// Invalid: 400, 422. A request that does not parse has this class.
	Invalid
	// Unauthorized: 401. A request that fails its security checks has this
	// class.
	Unauthorized
	// Forbidden: 403.
	Forbidden
	// NotFound: 404.
	NotFound
	// Conflict: 409.
	Conflict
	// TooMany: 429.
	TooMany
	// Unavailable: 503.
	Unavailable
	// Timeout: 408, 504. A call that took too long, such as one to another
	// service; 408 first, as clients of older code expect it.
	Timeout
)

// Audience is the x-audience of an operation, as in rule #219 of the Zalando
// RESTful API Guidelines.
type Audience string

const (
	ComponentInternal    Audience = "component-internal"
	BusinessUnitInternal Audience = "business-unit-internal"
	CompanyInternal      Audience = "company-internal"
	ExternalPartner      Audience = "external-partner"
	ExternalPublic       Audience = "external-public"
)

// Failure is a failed step of a request: a field that did not parse, a
// credential that did not pass, an error of the service. The
// FailureResponder of the service decides what the client learns from it;
// the observer always gets the cause.
type Failure struct {
	// Status is the status the client gets.
	Status int
	Class  Class
	// Message is the text for the client. The mux leaves it empty; the
	// FailureResponder fills it.
	Message string
	// In and Field locate a parameter that failed to parse; In is InBody
	// for the body. For a broken rule Field is the path of the first field
	// that broke one, such as size.width in the body, or x-tags.0 for an
	// item of a list. Both are zero for other failures.
	In    In
	Field string
	// Err is the cause.
	Err error
}

// Classifier tells the class of an error that a service, a guard or a step
// returned. A service has one, so the mapping lives in one place. It does
// not see an error marked with Deny or Forbid.
type Classifier interface {
	Classify(err error) Class
}

// ClassifierFunc adapts a function to Classifier.
type ClassifierFunc func(err error) Class

// FailureResponder answers a failed request. It is a strategy of the
// service: the mux only collects the facts.
//
// fs are the failures of the request in the order they happened, such as a
// field that did not parse and then a credential that did not pass. Each
// one has the declared status of its class, or the first status of the
// class when the operation declares none. Respond returns the failure the
// client gets and fills what its body shows. A returned Status of 0 is the
// status of the Class. Respond may choose any status from 400 to 599, such
// as 404 for a caller who must not learn that a resource exists. A status
// the operation does not declare goes out without a body, and the observer
// gets EventUndeclared. A status outside 400-599 gives 500.
type FailureResponder interface {
	Respond(ctx context.Context, op Operation, fs []Failure) Failure
}

// FailStatus is a status that the spec declares for failures of an
// operation, with the way to build its body. The generator writes one per
// declared status from 400 up and for "default".
type FailStatus struct {
	status  int
	ct      string
	body    func(ctx context.Context, op Operation, f Failure) any
	headers []string
}

// Classify sets the classifier of the errors that services, guards and
// steps return. Without one, every error is Internal, except a refusal of
// Deny or Forbid and ErrNoCredentials.
func Classify(c Classifier) Option {
	return func(m *Mux) {
		m.classifier = c
	}
}

// PassBadRequests passes a request that fails parsing or security to the
// service, which reads ProcessingResult, as go-oas3 v1 did. It applies to
// the named operations, or to all of them when no name is given. An unknown
// name is an error of Mount.
func PassBadRequests(names ...string) Option {
	return func(m *Mux) {
		if len(names) == 0 {
			m.passAll = true
		}

		for _, name := range names {
			m.pass[name] = true
		}
	}
}

// Fails declares a failure status of an operation. Status 0 is the
// "default" response.
func Fails(status int) FailStatus {
	return FailStatus{status: status}
}

// External is true for the audiences outside the company. The mux does not
// use it; a FailureResponder may.
func (a Audience) External() bool {
	return a == ExternalPartner || a == ExternalPublic
}

// String is the lower-case name of the class.
func (c Class) String() string {
	switch c {
	case Internal:
		return "internal"
	case Invalid:
		return "invalid"
	case Unauthorized:
		return "unauthorized"
	case Forbidden:
		return "forbidden"
	case NotFound:
		return "not found"
	case Conflict:
		return "conflict"
	case TooMany:
		return "too many"
	case Unavailable:
		return "unavailable"
	case Timeout:
		return "timeout"
	default:
		return fmt.Sprintf("class(%d)", c)
	}
}

// Classify calls f.
func (f ClassifierFunc) Classify(err error) Class {
	return f(err)
}

// Body sets the content type and the body of the status. build is a method
// expression of the generated Failures, one per body type, so the compiler
// checks that the body has the type the spec declares. e is the
// implementation; when e is nil, the status is sent without a body.
func (s FailStatus) Body[E comparable, B any](ct string, e E, build func(e E, ctx context.Context, op Operation, f Failure) B) FailStatus {
	var zero E
	if e == zero {
		return s
	}

	s.ct = ct
	s.body = func(ctx context.Context, op Operation, f Failure) any { return build(e, ctx, op, f) }

	return s
}

// Headers names the headers the status declares. The mux sends none of
// them itself; a Finisher may set them, such as a signature.
func (s FailStatus) Headers(names ...string) FailStatus {
	s.headers = names

	return s
}

func (c Class) statuses() []int {
	switch c {
	case Invalid:
		return []int{400, 422}
	case Unauthorized:
		return []int{401}
	case Forbidden:
		return []int{403}
	case NotFound:
		return []int{404}
	case Conflict:
		return []int{409}
	case TooMany:
		return []int{429}
	case Unavailable:
		return []int{503}
	case Timeout:
		return []int{408, 504}
	default:
		return []int{500}
	}
}

// pickFail is the first declared status of the class, then "default" with
// the first status of the class. ok is false when the operation declares
// neither; the status is then the first status of the class.
func pickFail(fails []FailStatus, class Class) (FailStatus, int, bool) {
	statuses := class.statuses()
	for _, status := range statuses {
		if f, ok := failAt(fails, status); ok {
			return f, status, true
		}
	}

	f, ok := failAt(fails, 0)

	return f, statuses[0], ok
}

// declaredFail is the failure status that answers status: the status
// itself, else "default" for a failure status. ok is false when the
// operation declares neither.
func declaredFail(fails []FailStatus, status int) (FailStatus, bool) {
	if f, ok := failAt(fails, status); ok {
		return f, true
	}

	if status < 400 || status > 599 {
		return FailStatus{}, false
	}

	return failAt(fails, 0)
}

// failAt is the failure the operation declares for status; 0 is "default".
func failAt(fails []FailStatus, status int) (FailStatus, bool) {
	i := slices.IndexFunc(fails, func(f FailStatus) bool { return f.status == status })
	if i < 0 {
		return FailStatus{}, false
	}

	return fails[i], true
}
