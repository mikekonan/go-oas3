package basic

import (
	"context"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/mikekonan/go-oas3/v2/oas"
)

type transactionsService struct{}

func (transactionsService) PostTransaction(_ context.Context, req PostTransactionRequest) PostTransactionResponse {
	if req.ProcessingResult.Err() != nil {
		return PostTransaction400.Body(GenericResponse{Result: GenericResponseResultEnumFailed})
	}

	res := GenericResponse{Result: GenericResponseResultEnumSuccess}
	if res.Validate() != nil {
		return PostTransaction500.Body(GenericResponse{Result: GenericResponseResultEnumFailed})
	}

	return PostTransaction201.Body(res)
}

func (transactionsService) PutTransaction(_ context.Context, req PutTransactionRequest) PutTransactionResponse {
	if req.ProcessingResult.Err() != nil {
		return PutTransaction400.Body(GenericResponse{Result: GenericResponseResultEnumFailed})
	}

	return PutTransaction200.Body(GenericResponse{Result: GenericResponseResultEnumSuccess})
}

func (transactionsService) DeleteTransactionsUUID(_ context.Context, req DeleteTransactionsUUIDRequest) DeleteTransactionsUUIDResponse {
	if req.ProcessingResult.Err() != nil {
		return DeleteTransactionsUUID400.Body(GenericResponse{Result: GenericResponseResultEnumFailed})
	}

	return DeleteTransactionsUUID200.Body(GenericResponse{Result: GenericResponseResultEnumSuccess})
}

type authService struct{}

func (authService) GetSecureEndpoint(_ context.Context, _ GetSecureEndpointRequest) GetSecureEndpointResponse {
	return GetSecureEndpoint200.Body(GetSecureEndpoint200ApplicationJson{Message: "Hello from secure endpoint"})
}

func (authService) GetSemiSecureEndpoint(_ context.Context, _ GetSemiSecureEndpointRequest) GetSemiSecureEndpointResponse {
	return GetSemiSecureEndpoint200.Body(GetSemiSecureEndpoint200ApplicationJson{
		Message: "Hello from semi-secure endpoint",
		ApiKey:  "received",
	})
}

func (authService) PostBearerEndpoint(_ context.Context, _ PostBearerEndpointRequest) PostBearerEndpointResponse {
	return PostBearerEndpoint200.Body(PostBearerEndpoint200ApplicationJson{Message: "Hello from bearer endpoint"})
}

type callbacksService struct{}

// PostCallbacksCallbackType echoes the raw payload back.
func (callbacksService) PostCallbacksCallbackType(_ context.Context, req PostCallbacksCallbackTypeRequest) PostCallbacksCallbackTypeResponse {
	return PostCallbacksCallbackType200.
		Headers(PostCallbacksCallbackType200Headers{XJwsSignature: "example-signature"}).
		SetCookie(http.Cookie{Name: "JSESSIONID", Value: "example123", Path: "/", HttpOnly: true}).
		Body(req.Body)
}

// present lets in any credential that is present. One generic guard serves
// every scheme: In is the input of the scheme it is bound to.
type present[In oas.Input] struct{}

func (present[In]) Check(_ context.Context, _ In, cred oas.Credential) (string, error) {
	return cred.Value, nil
}

// failures shows the cause inside the company and the status text outside
// it. A bad token wins over a bad field, so an outsider learns nothing about
// the fields.
type failures struct{}

func (failures) Respond(_ context.Context, op oas.Operation, fs []oas.Failure) oas.Failure {
	f := fs[0]
	if i := slices.IndexFunc(fs, func(f oas.Failure) bool { return f.Class == oas.Unauthorized }); i >= 0 {
		f = fs[i]
	}

	f.Message = http.StatusText(f.Status)
	if !op.Audience.External() && f.Err != nil {
		f.Message = f.Err.Error()
	}

	return f
}

func (failures) GenericResponse(_ context.Context, _ oas.Operation, _ oas.Failure) GenericResponse {
	return GenericResponse{Result: GenericResponseResultEnumFailed}
}

// NewApp mounts the example services on a chi router.
func NewApp() (*http.Server, error) {
	r := chi.NewRouter()

	err := Mount(r, Services{
		Auth:         authService{},
		Callbacks:    callbacksService{},
		Transactions: transactionsService{},
		SecuritySchemas: SecuritySchemas{
			ApiKeyAuth: present[ApiKeyAuthInput]{},
			Bearer:     present[BearerInput]{},
			Cookie:     present[CookieInput]{},
		},
	}, failures{})
	if err != nil {
		return nil, err
	}

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	return &http.Server{Addr: ":8080", Handler: r}, nil
}
