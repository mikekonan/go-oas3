package difftest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"example/difftest/v1gen"
	"example/difftest/v2gen"

	"github.com/mikekonan/go-oas3/v2/oas"
)

var errBadCredential = errors.New("bad credential")

// seen is the parsed request as the handler got it. Both versions must
// produce the same JSON, so a difference in parsing shows up in the body.
func seen(parts ...any) string {
	b, err := json.Marshal(parts)
	if err != nil {
		return "marshal: " + err.Error()
	}

	return string(b)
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

// ---------------------------------------------------------------- v1.0.81

func v1Hooks(t *trace) *v1gen.Hooks {
	type res = v1gen.RequestProcessingResult

	return &v1gen.Hooks{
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

type v1Security struct{}

func (v1Security) SecuritySchemeBasic(_ *http.Request, _ v1gen.SecurityScheme, _ string, value string) error {
	return check(value)
}

func (v1Security) SecuritySchemeBearer(_ *http.Request, _ v1gen.SecurityScheme, _ string, value string) error {
	return check(value)
}

func (v1Security) SecuritySchemeKey(_ *http.Request, _ v1gen.SecurityScheme, _ string, value string) error {
	return check(value)
}

func (v1Security) SecuritySchemeSession(_ *http.Request, _ v1gen.SecurityScheme, _ string, value string) error {
	return check(value)
}

func v1Echo(res v1gen.RequestProcessingResult, parts ...any) v1gen.Echo {
	return v1gen.Echo{Seen: seen(parts...), Error: errText(res.Err()), Kind: int(res.Type())}
}

type v1Service struct{}

func (v1Service) GetItemsIdRev(_ context.Context, req v1gen.GetItemsIdRevRequest) v1gen.GetItemsIdRevResponse {
	body := v1Echo(req.ProcessingResult, req.Header, req.Path, req.Query)
	if req.ProcessingResult.Err() != nil {
		return v1gen.GetItemsIdRevResponseBuilder().StatusCode400().ApplicationJson().Body(body).Build()
	}

	return v1gen.GetItemsIdRevResponseBuilder().StatusCode200().ApplicationJson().Body(body).Build()
}

func (v1Service) PostItems(_ context.Context, req v1gen.PostItemsRequest) v1gen.PostItemsResponse {
	body := v1Echo(req.ProcessingResult, req.Header, req.Body)
	if req.ProcessingResult.Err() != nil {
		return v1gen.PostItemsResponseBuilder().StatusCode400().ApplicationJson().Body(body).Build()
	}

	return v1gen.PostItemsResponseBuilder().StatusCode201().ApplicationJson().Body(body).Build()
}

func (v1Service) PutItemsID(_ context.Context, req v1gen.PutItemsIDRequest) v1gen.PutItemsIDResponse {
	body := v1Echo(req.ProcessingResult, req.Path, req.Body)
	if req.ProcessingResult.Err() != nil {
		return v1gen.PutItemsIDResponseBuilder().StatusCode400().ApplicationJson().Body(body).Build()
	}

	return v1gen.PutItemsIDResponseBuilder().StatusCode200().ApplicationJson().Body(body).Build()
}

func (v1Service) DeleteItemsID(_ context.Context, req v1gen.DeleteItemsIDRequest) v1gen.DeleteItemsIDResponse {
	if req.ProcessingResult.Err() != nil {
		body := v1Echo(req.ProcessingResult, req.Path, req.SecurityCheckResults)

		return v1gen.DeleteItemsIDResponseBuilder().StatusCode401().ApplicationJson().Body(body).Build()
	}

	return v1gen.DeleteItemsIDResponseBuilder().StatusCode204().Build()
}

func (v1Service) GetKeys(_ context.Context, req v1gen.GetKeysRequest) v1gen.GetKeysResponse {
	if req.ProcessingResult.Err() != nil {
		return v1gen.GetKeysResponseBuilder().StatusCode401().Build()
	}

	body := v1Echo(req.ProcessingResult, req.SecurityCheckResults)

	return v1gen.GetKeysResponseBuilder().StatusCode200().ApplicationJson().Body(body).Build()
}

func (v1Service) GetKeysSkip(_ context.Context, req v1gen.GetKeysSkipRequest) v1gen.GetKeysSkipResponse {
	body := v1Echo(req.ProcessingResult, req.SecurityCheckResults)

	return v1gen.GetKeysSkipResponseBuilder().StatusCode200().ApplicationJson().Body(body).Build()
}

func (v1Service) GetBasic(_ context.Context, req v1gen.GetBasicRequest) v1gen.GetBasicResponse {
	if req.ProcessingResult.Err() != nil {
		return v1gen.GetBasicResponseBuilder().StatusCode401().Build()
	}

	body := v1Echo(req.ProcessingResult, req.SecurityCheckResults)

	return v1gen.GetBasicResponseBuilder().StatusCode200().ApplicationJson().Body(body).Build()
}

func (v1Service) PostBlobsName(_ context.Context, req v1gen.PostBlobsNameRequest) v1gen.PostBlobsNameResponse {
	switch {
	case req.ProcessingResult.Err() != nil:
		body := v1Echo(req.ProcessingResult, req.Path)

		return v1gen.PostBlobsNameResponseBuilder().StatusCode400().ApplicationJson().Body(body).Build()
	case req.Path.Name == "go":
		return v1gen.PostBlobsNameResponseBuilder().StatusCode307("/blobs/gone").
			Headers(v1gen.PostBlobsName307Headers{Location: "/blobs/elsewhere"}).Build()
	default:
		return v1gen.PostBlobsNameResponseBuilder().StatusCode200().
			Headers(v1gen.PostBlobsName200Headers{XBlobSize: len(req.Body)}).
			SetCookie(http.Cookie{Name: "blob", Value: req.Path.Name, Path: "/", HttpOnly: true}).
			ApplicationOctetStream().Body(req.Body).Build()
	}
}

func (v1Service) GetShelvesID(_ context.Context, req v1gen.GetShelvesIDRequest) *v1gen.Response[v1gen.Shelf] {
	switch {
	case req.ProcessingResult.Err() != nil || req.Path.ID == 404:
		body := v1Echo(req.ProcessingResult, req.Path)

		return v1gen.NewResponse[v1gen.Shelf]().Status(404).BodyAny(body).Build()
	case req.Path.ID == 418:
		return v1gen.NewResponse[v1gen.Shelf]().Status(418).Header("x-shelf", "teapot").TextPlain().BodyRaw([]byte("short and stout")).Build()
	default:
		return v1gen.NewResponse[v1gen.Shelf]().Status(200).Header("x-shelf", "main").Body(v1gen.Shelf{ID: req.Path.ID, Name: "main"}).Build()
	}
}

func (v1Service) GetShelves(_ context.Context, req v1gen.GetShelvesRequest) v1gen.GetShelvesResponse {
	shelf := v1gen.Shelf{ID: 1, Name: req.Query.Format}
	switch req.Query.Format {
	case "xml":
		return v1gen.GetShelvesResponseBuilder().StatusCode200().ApplicationXml().Body(shelf).Build()
	case "none":
		body := v1Echo(req.ProcessingResult, req.Query)

		return v1gen.GetShelvesResponseBuilder().StatusCode500().ApplicationJson().Body(body).Build()
	default:
		return v1gen.GetShelvesResponseBuilder().StatusCode200().ApplicationJson().Body(shelf).Build()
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

func v2Echo(res oas.RequestProcessingResult, parts ...any) v2gen.Echo {
	return v2gen.Echo{Seen: seen(parts...), Error: errText(res.Err()), Kind: int(res.Type())}
}

type v2Service struct{}

func (v2Service) GetItemsIdRev(_ context.Context, req v2gen.GetItemsIdRevRequest) v2gen.GetItemsIdRevResponse {
	body := v2Echo(req.ProcessingResult, req.Header, req.Path, req.Query)
	if req.ProcessingResult.Err() != nil {
		return v2gen.GetItemsIdRev400.Body(body)
	}

	return v2gen.GetItemsIdRev200.Body(body)
}

func (v2Service) PostItems(_ context.Context, req v2gen.PostItemsRequest) v2gen.PostItemsResponse {
	body := v2Echo(req.ProcessingResult, req.Header, req.Body)
	if req.ProcessingResult.Err() != nil {
		return v2gen.PostItems400.Body(body)
	}

	return v2gen.PostItems201.Body(body)
}

func (v2Service) PutItemsID(_ context.Context, req v2gen.PutItemsIDRequest) v2gen.PutItemsIDResponse {
	body := v2Echo(req.ProcessingResult, req.Path, req.Body)
	if req.ProcessingResult.Err() != nil {
		return v2gen.PutItemsID400.Body(body)
	}

	return v2gen.PutItemsID200.Body(body)
}

func (v2Service) DeleteItemsID(_ context.Context, req v2gen.DeleteItemsIDRequest) v2gen.DeleteItemsIDResponse {
	if req.ProcessingResult.Err() != nil {
		return v2gen.DeleteItemsID401.Body(v2Echo(req.ProcessingResult, req.Path, req.SecurityCheckResults))
	}

	return v2gen.DeleteItemsID204
}

func (v2Service) GetKeys(_ context.Context, req v2gen.GetKeysRequest) v2gen.GetKeysResponse {
	if req.ProcessingResult.Err() != nil {
		return v2gen.GetKeys401
	}

	return v2gen.GetKeys200.Body(v2Echo(req.ProcessingResult, req.SecurityCheckResults))
}

func (v2Service) GetKeysSkip(_ context.Context, req v2gen.GetKeysSkipRequest) v2gen.GetKeysSkipResponse {
	return v2gen.GetKeysSkip200.Body(v2Echo(req.ProcessingResult, req.SecurityCheckResults))
}

func (v2Service) GetBasic(_ context.Context, req v2gen.GetBasicRequest) v2gen.GetBasicResponse {
	if req.ProcessingResult.Err() != nil {
		return v2gen.GetBasic401
	}

	return v2gen.GetBasic200.Body(v2Echo(req.ProcessingResult, req.SecurityCheckResults))
}

func (v2Service) PostBlobsName(_ context.Context, req v2gen.PostBlobsNameRequest) v2gen.PostBlobsNameResponse {
	switch {
	case req.ProcessingResult.Err() != nil:
		return v2gen.PostBlobsName400.Body(v2Echo(req.ProcessingResult, req.Path))
	case req.Path.Name == "go":
		return v2gen.PostBlobsName307.To("/blobs/gone").Headers(v2gen.PostBlobsName307Headers{Location: "/blobs/elsewhere"})
	default:
		return v2gen.PostBlobsName200.
			Headers(v2gen.PostBlobsName200Headers{XBlobSize: len(req.Body)}).
			SetCookie(http.Cookie{Name: "blob", Value: req.Path.Name, Path: "/", HttpOnly: true}).
			Body(req.Body)
	}
}

func (v2Service) GetShelvesID(_ context.Context, req v2gen.GetShelvesIDRequest) v2gen.GetShelvesIDResponse {
	switch {
	case req.ProcessingResult.Err() != nil || req.Path.ID == 404:
		return v2gen.GetShelvesIDCustom.Status(404).BodyAny(v2Echo(req.ProcessingResult, req.Path)).Build()
	case req.Path.ID == 418:
		return v2gen.GetShelvesIDCustom.Status(418).Header("x-shelf", "teapot").TextPlain().BodyRaw([]byte("short and stout")).Build()
	default:
		return v2gen.GetShelvesID200.Headers(v2gen.GetShelvesID200Headers{XShelf: "main"}).Body(v2gen.Shelf{ID: req.Path.ID, Name: "main"})
	}
}

func (v2Service) GetShelves(_ context.Context, req v2gen.GetShelvesRequest) v2gen.GetShelvesResponse {
	shelf := v2gen.Shelf{ID: 1, Name: req.Query.Format}
	switch req.Query.Format {
	case "xml":
		return v2gen.GetShelves200Xml.Body(shelf)
	case "none":
		return v2gen.GetShelves500.Body(v2Echo(req.ProcessingResult, req.Query))
	default:
		return v2gen.GetShelves200Json.Body(shelf)
	}
}
