package basic

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mikekonan/go-oas3/v2/oas"
)

// TestHandlerTakesItsGuards: the Handler of a tag needs the guards of its
// operations only. Callbacks is under Cookie, so a Cookie guard alone
// mounts it, and without it the Handler panics naming Cookie.
func TestHandlerTakesItsGuards(t *testing.T) {
	CallbacksHandler(callbacksService{}, chi.NewRouter(), nil, SecuritySchemas{Cookie: present[CookieInput]{}})

	defer func() {
		v := fmt.Sprint(recover())
		if !strings.Contains(v, "SecuritySchemas.Cookie") || strings.Contains(v, "SecuritySchemas.Bearer") {
			t.Fatalf("panic %s, want one naming SecuritySchemas.Cookie only", v)
		}
	}()

	CallbacksHandler(callbacksService{}, chi.NewRouter(), nil, SecuritySchemas{})
}

// TestMountNeedsGuards: Mount refuses a service without a guard that an
// operation runs.
func TestMountNeedsGuards(t *testing.T) {
	err := Mount(chi.NewRouter(), Services{Auth: authService{}, Callbacks: callbacksService{}, Transactions: transactionsService{},
		SecuritySchemas: SecuritySchemas{ApiKeyAuth: present[ApiKeyAuthInput]{}, Bearer: present[BearerInput]{}}}, failures{})
	if err == nil || !strings.Contains(err.Error(), "SecuritySchemas.Cookie") {
		t.Fatalf("mount: %v", err)
	}
}

// TestSkipLeavesATagToAnotherHandler: a skipped service is not required,
// and its routes stay free for the handler that still serves them. A skipped name that is not a service,
// or a service that is set, stops Mount.
func TestSkipLeavesATagToAnotherHandler(t *testing.T) {
	r := chi.NewRouter()
	s := Services{Auth: authService{}, Transactions: transactionsService{},
		SecuritySchemas: SecuritySchemas{ApiKeyAuth: present[ApiKeyAuthInput]{}, Bearer: present[BearerInput]{}, Cookie: present[CookieInput]{}}}
	if err := Mount(r, s, failures{}, oas.Skip("Callbacks")); err != nil {
		t.Fatalf("mount: %v", err)
	}

	r.Post("/callbacks/{callbackType}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/callbacks/x", nil))
	if w.Code != http.StatusTeapot {
		t.Fatalf("the old handler got no request: %d", w.Code)
	}

	s.Callbacks = callbacksService{}
	err := Mount(chi.NewRouter(), s, failures{}, oas.Skip("Callbacks", "Callbaks"))
	if err == nil || !strings.Contains(err.Error(), "service Callbacks is set") || !strings.Contains(err.Error(), "service Callbaks is not in the spec") {
		t.Fatalf("mount: %v", err)
	}
}
