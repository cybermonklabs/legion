package api

import (
	"net/http"
	"testing"
)

func TestRegisterRefusesANilLifetime(t *testing.T) {
	t.Parallel()
	defer func() {
		if refusal := recover(); refusal == nil {
			t.Fatal("api.Register with no lifetime did not panic, want a refusal")
		}
	}()
	//nolint:staticcheck // the nil lifetime is what this test passes.
	Register(http.NewServeMux(), nil, Deps{})
	t.Fatal("api.Register with no lifetime returned, want a panic")
}
