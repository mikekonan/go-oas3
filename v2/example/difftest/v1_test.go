package difftest

// The v1 service. gen.sh runs it through go-oas3 migrate into mig_test.go,
// and the diff test checks that the migrated code answers as v1 does.

import (
	"context"
	"net/http"

	"example/difftest/v1gen"

	"github.com/go-chi/chi/v5"
)

func newV1() server {
	tr := &trace{}
	r := chi.NewRouter()
	hooks := v1Hooks(tr)
	v1gen.AuthHandler(v1Service{}, r, hooks, v1Security{})
	v1gen.BlobsHandler(v1Service{}, r, hooks)
	v1gen.ItemsHandler(v1Service{}, r, hooks, v1Security{})
	v1gen.ShelvesHandler(v1Service{}, r, hooks)

	return server{handler: r, trace: tr, pkg: "v1gen."}
}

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

// GetKeys keeps the builder in a variable and uses it in a closure, so
// migrate must follow the variable.
func (v1Service) GetKeys(_ context.Context, req v1gen.GetKeysRequest) v1gen.GetKeysResponse {
	b := v1gen.GetKeysResponseBuilder()
	ok := func(body v1gen.Echo) v1gen.GetKeysResponse {
		return b.StatusCode200().ApplicationJson().Body(body).Build()
	}

	if req.ProcessingResult.Err() != nil {
		return b.StatusCode401().Build()
	}

	return ok(v1Echo(req.ProcessingResult, req.SecurityCheckResults))
}

func (v1Service) GetKeysSkip(_ context.Context, req v1gen.GetKeysSkipRequest) v1gen.GetKeysSkipResponse {
	body := v1Echo(req.ProcessingResult, req.SecurityCheckResults)

	return v1gen.GetKeysSkipResponseBuilder().StatusCode200().ApplicationJson().Body(body).Build()
}

func (v1Service) GetBasic(_ context.Context, req v1gen.GetBasicRequest) v1gen.GetBasicResponse {
	var b = v1gen.GetBasicResponseBuilder()

	if req.ProcessingResult.Err() != nil {
		return b.StatusCode401().Build()
	}

	body := v1Echo(req.ProcessingResult, req.SecurityCheckResults)

	return b.StatusCode200().ApplicationJson().Body(body).Build()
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
