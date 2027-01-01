//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

type documentedCodes struct {
	Paths map[string]map[string]struct {
		Codes map[string]any `json:"x-refusal-codes"`
	} `json:"paths"`
	Components struct {
		Codes map[string]any `json:"x-refusal-codes"`
	} `json:"components"`
}

func TestACodeOfTheInternalCallsAloneIsNotInThePublicDocument(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	api.RegisterForTest(mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}})
	read := func(path string) documentedCodes {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return apitest.DecodeBody[documentedCodes](t, apitest.WantStatus(t, "read "+path, response, http.StatusOK))
	}
	public, internal := read(requestkit.OpenAPIV2Path), read(core.InternalPrefix+"/openapi")
	answered := map[string]bool{}
	for path, operations := range public.Paths {
		for method, operation := range operations {
			for code := range operation.Codes {
				answered[code] = true
				if _, listed := public.Components.Codes[code]; !listed {
					t.Errorf("%s %s answers %s, which the public document's list of codes leaves out", method, path, code)
				}
			}
		}
	}
	forwardedAtV2 := api.RUMForward.Refusals
	for _, code := range forwardedAtV2 {
		answered[code.Name()] = true
	}
	for code := range internal.Components.Codes {
		if _, listed := public.Components.Codes[code]; listed && !answered[code] {
			t.Errorf("the public document lists %s, which only a call under %s answers", code, core.InternalPrefix)
		}
	}
	if _, listed := internal.Components.Codes["RUN_HAS_NO_REPORT"]; !listed {
		t.Error("the document of the internal calls leaves out RUN_HAS_NO_REPORT")
	}
}
