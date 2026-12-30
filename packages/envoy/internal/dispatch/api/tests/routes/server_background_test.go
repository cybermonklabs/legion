//go:build testhooks

package routes_test

import (
	"net/http"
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
	//nolint:staticcheck // the nil lifetime is what this test passes.
	api.Register(http.NewServeMux(), nil, core.Deps{})
	t.Fatal("api.Register with no lifetime returned, want a panic")
}
