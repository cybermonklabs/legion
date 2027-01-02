//go:build testhooks

package requests_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestRegisterRefusesANilLifetime(t *testing.T) {
	t.Parallel()
	defer func() {
		if refusal := recover(); refusal == nil {
			t.Fatal("api.Register with no lifetime did not panic, want a refusal")
		}
	}()
	api.Register(http.NewServeMux(), nil, core.Deps{})
	t.Fatal("api.Register with no lifetime returned, want a panic")
}

func TestRegisterRefusesAServerWithoutTheModules(t *testing.T) {
	t.Parallel()
	defer func() {
		if refusal := fmt.Sprint(recover()); !strings.Contains(refusal, "app.MountAPI") {
			t.Fatalf("api.Register without a composition refused %q, want a refusal naming app.MountAPI", refusal)
		}
	}()
	api.Register(http.NewServeMux(), t.Context(), core.Deps{})
}
