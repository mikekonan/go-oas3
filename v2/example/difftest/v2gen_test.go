package difftest

// The v2 service and server. gen.sh copies this file to v2new_test.go for
// the package generated without -compat, so keep every v2gen name in here.

import (
	"context"
	"net/http"
	"testing"

	"example/difftest/v2gen"

	"github.com/go-chi/chi/v5"
	"github.com/mikekonan/go-oas3/v2/oas"
)

func newV2(t *testing.T) server {
	tr := &trace{}
	r := chi.NewRouter()
	err := v2gen.Mount(r, v2gen.Services{
		SecuritySchemas: v2Security{},
		Auth:            v2Service{},
		Blobs:           v2Service{},
		Items:           v2Service{},
		Shelves:         v2Service{},
	}, v2Service{}, oas.Observe(v2Hooks(tr)))
	if err != nil {
		t.Fatalf("mount: %v", err)
	}

	return server{handler: r, trace: tr, pkg: "v2gen."}
}

func v2Echo(res oas.RequestProcessingResult, parts ...any) v2gen.Echo {
	return v2gen.Echo{Seen: seen(parts...), Error: errText(res.Err()), Kind: int(res.Type())}
}

type v2Service struct{}

// Respond answers with the first failure and shows its cause.
func (v2Service) Respond(_ context.Context, _ oas.Operation, fs []oas.Failure) oas.Failure {
	f := fs[0]
	if f.Err != nil {
		f.Message = f.Err.Error()
	}

	return f
}

// Echo is the error body of a request that Mount answers itself: without
// -compat, a bad request does not reach the service.
func (v2Service) Echo(_ context.Context, _ oas.Operation, f oas.Failure) v2gen.Echo {
	return v2gen.Echo{Error: f.Message}
}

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
