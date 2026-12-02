package generic

import (
	"context"
	"errors"
	"net/http"

	"github.com/mikekonan/go-oas3/v2/oas"
)

var errInvalidToken = errors.New("invalid token")

type widgetsService struct{}

// PostClassicWidgets uses the typed status variables.
func (widgetsService) PostClassicWidgets(_ context.Context, req PostClassicWidgetsRequest) PostClassicWidgetsResponse {
	if err := req.ProcessingResult.Err(); err != nil {
		return PostClassicWidgets400.Body(ErrorBody{Code: "bad_request", Message: err.Error()})
	}

	return PostClassicWidgets200.Body(Widget{ID: "classic-1", Name: req.Body.Name})
}

// PostWidgets uses the free builder that x-go-generics adds.
func (widgetsService) PostWidgets(_ context.Context, req PostWidgetsRequest) PostWidgetsResponse {
	if err := req.ProcessingResult.Err(); err != nil {
		return PostWidgetsCustom.Status(400).BodyAny(ErrorBody{Code: "bad_request", Message: err.Error()}).Build()
	}

	return PostWidgetsCustom.Status(200).Body(Widget{ID: "generic-1", Name: req.Body.Name}).Build()
}

// GetWidgetsEcho sets the declared header and a cookie.
func (widgetsService) GetWidgetsEcho(_ context.Context, _ GetWidgetsEchoRequest) GetWidgetsEchoResponse {
	return GetWidgetsEcho200.
		Headers(GetWidgetsEcho200Headers{XRequestID: "req-abc-123"}).
		SetCookie(http.Cookie{Name: "widget_session", Value: "tok-42", Path: "/"}).
		Body(Widget{ID: "echo-1", Name: "echoed"})
}

// GetWidgetsMulti picks the XML variant of the 200 response.
func (widgetsService) GetWidgetsMulti(_ context.Context, _ GetWidgetsMultiRequest) GetWidgetsMultiResponse {
	return GetWidgetsMulti200Xml.Body(Widget{ID: "multi-1", Name: "xml-body"})
}

// GetWidgetsList returns the body schema that shares the v1 response name.
// The inline enum of the sort parameter comes back as the widget name.
func (widgetsService) GetWidgetsList(_ context.Context, req GetWidgetsListRequest) GetWidgetsListResult {
	if err := req.ProcessingResult.Err(); err != nil {
		return GetWidgetsListCustom.Status(400).BodyAny(ErrorBody{Code: "bad_request", Message: err.Error()}).Build()
	}

	return GetWidgetsList200.Body(GetWidgetsListResponse{Items: []Widget{{ID: "list-1", Name: string(req.Query.Sort)}}})
}

// GetWidgetsRedirect returns a 302 with a Location header.
func (widgetsService) GetWidgetsRedirect(_ context.Context, _ GetWidgetsRedirectRequest) GetWidgetsRedirectResponse {
	return GetWidgetsRedirect302.To("/widgets/echo").Headers(GetWidgetsRedirect302Headers{Location: "/widgets/echo"})
}

// GetWidgetsSecure answers 401 when the Bearer token did not pass.
func (widgetsService) GetWidgetsSecure(_ context.Context, req GetWidgetsSecureRequest) GetWidgetsSecureResponse {
	if t := req.ProcessingResult.Type(); t == oas.SecurityParseFailed || t == oas.SecurityCheckFailed {
		return GetWidgetsSecure401.Body(ErrorBody{Code: "unauthorized", Message: "auth failed"})
	}

	return GetWidgetsSecure200.Body(Widget{ID: "secure-1", Name: "secret"})
}

// widgetsSchemas accepts only the token "valid-token".
type widgetsSchemas struct{}

func (widgetsSchemas) SecuritySchemeBearer(_ *http.Request, _ oas.SecurityScheme, _ string, value string) error {
	if value != "valid-token" {
		return errInvalidToken
	}

	return nil
}
