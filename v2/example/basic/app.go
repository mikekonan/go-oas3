package basic

import (
	"context"
	"net/http"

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

// securitySchemas accepts any credential that is present.
type securitySchemas struct{}

func (securitySchemas) SecuritySchemeBearer(_ *http.Request, _ oas.SecurityScheme, _ string, _ string) error {
	return nil
}

func (securitySchemas) SecuritySchemeApiKeyAuth(_ *http.Request, _ oas.SecurityScheme, _ string, _ string) error {
	return nil
}

func (securitySchemas) SecuritySchemeBasic(_ *http.Request, _ oas.SecurityScheme, _ string, _ string) error {
	return nil
}

func (securitySchemas) SecuritySchemeCookie(_ *http.Request, _ oas.SecurityScheme, _ string, _ string) error {
	return nil
}

// NewApp mounts the example services on a chi router.
func NewApp() (*http.Server, error) {
	r := chi.NewRouter()

	err := Mount(r, Services{
		Auth:            authService{},
		Callbacks:       callbacksService{},
		Transactions:    transactionsService{},
		SecuritySchemas: securitySchemas{},
	})
	if err != nil {
		return nil, err
	}

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	return &http.Server{Addr: ":8080", Handler: r}, nil
}
