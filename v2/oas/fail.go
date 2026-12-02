package oas

import (
	"fmt"
	"net/http"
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

// Failure is what the client may learn about a failed request. A Policy
// decides which fields are filled; the observer always gets the cause.
type Failure struct {
	// Status is the status the client gets.
	Status int
	Class  Class
	// Message is the text for the client.
	Message string
	// In and Field locate a parameter that failed to parse; In is InBody
	// for the body. Both are zero for other failures.
	In    In
	Field string
	// Err is the cause.
	Err error
}

// Classifier tells the class of an error that a service returned with
// Fail. A service has one, so the mapping lives in one place.
type Classifier interface {
	Classify(err error) Class
}

// ClassifierFunc adapts a function to Classifier.
type ClassifierFunc func(err error) Class

// Policy decides what a failure shows to the client.
type Policy interface {
	Expose(f Failure) Failure
}

// Hide shows the status and its standard text only. It is the policy of
// external audiences: the answer does not help to learn the API.
type Hide struct{}

// Show shows the cause and the parameter that failed. It is the policy of
// internal audiences.
type Show struct{}

// FailStatus is a status that the spec declares for failures of an
// operation, with the way to build its body. The generator writes one per
// declared status from 400 up and for "default".
type FailStatus struct {
	status int
	ct     string
	body   func(f Failure) any
}

// Classify sets the classifier of the errors that services return with
// Fail. Without one, every error is Internal.
func Classify(c Classifier) Option {
	return func(m *Mux) {
		m.classifier = c
	}
}

// PolicyBy picks the policy of each operation. A nil result, like no
// PolicyBy at all, means Show for the internal audiences and Hide for the
// others.
func PolicyBy(pick func(op Operation) Policy) Option {
	return func(m *Mux) {
		m.policyBy = pick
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

// External is true for the audiences outside the company.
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
	default:
		return fmt.Sprintf("class(%d)", c)
	}
}

// Classify calls f.
func (f ClassifierFunc) Classify(err error) Class {
	return f(err)
}

// Expose keeps the status and the class and replaces the message with the
// standard status text.
func (Hide) Expose(f Failure) Failure {
	return Failure{Status: f.Status, Class: f.Class, Message: http.StatusText(f.Status)}
}

// Expose keeps everything and uses the cause as the message.
func (Show) Expose(f Failure) Failure {
	if f.Message == "" && f.Err != nil {
		f.Message = f.Err.Error()
	}

	return f
}

// Body sets the content type and the body of the status. build is a method
// expression of the generated ErrorBodies, e is the implementation; when e
// is nil, the status is sent without a body.
func (s FailStatus) Body[E comparable, B any](ct string, e E, build func(e E, f Failure) B) FailStatus {
	var zero E
	if e == zero {
		return s
	}

	s.ct = ct
	s.body = func(f Failure) any { return build(e, f) }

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
		if i := slices.IndexFunc(fails, func(f FailStatus) bool { return f.status == status }); i >= 0 {
			return fails[i], status, true
		}
	}

	if i := slices.IndexFunc(fails, func(f FailStatus) bool { return f.status == 0 }); i >= 0 {
		return fails[i], statuses[0], true
	}

	return FailStatus{}, statuses[0], false
}

func defaultPolicy(op Operation) Policy {
	switch op.Audience {
	case ComponentInternal, BusinessUnitInternal, CompanyInternal:
		return Show{}
	default:
		return Hide{}
	}
}
