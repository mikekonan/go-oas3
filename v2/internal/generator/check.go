package generator

import (
	"errors"
	"fmt"
	"slices"

	"github.com/getkin/kin-openapi/openapi3"
)

const xAudience = "x-audience"

// audiences are the values of rule #219 of the Zalando RESTful API
// Guidelines.
var audiences = []string{"component-internal", "business-unit-internal", "company-internal", "external-partner", "external-public"}

// Check finds the mistakes of the spec that generation must not pass on to
// the service. Each error names the operation and the rule; nothing is
// generated when there is one.
func (generator *Generator) Check(swagger *openapi3.T) error {
	var errs []error
	for _, o := range generator.operations(swagger) {
		if _, err := generator.audience(swagger, o.op); err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", o.method, o.path, err))
		}
	}

	return errors.Join(errs...)
}

// audience is the x-audience of the operation, or of info when the
// operation has none. It is required without -compat.
func (generator *Generator) audience(swagger *openapi3.T, op *openapi3.Operation) (string, error) {
	v, ok := op.Extensions[xAudience]
	if !ok && swagger.Info != nil {
		v, ok = swagger.Info.Extensions[xAudience]
	}

	if !ok {
		if generator.config.Compat {
			return "", nil
		}

		return "", errors.New("x-audience is missing: set it on the operation or on info")
	}

	s, _ := v.(string)
	if !slices.Contains(audiences, s) {
		return "", fmt.Errorf("x-audience %v is not one of %v", v, audiences)
	}

	return s, nil
}
