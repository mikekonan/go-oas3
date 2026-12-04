package basic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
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
