//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/deployment"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func TestACodeOfTheInternalCallsAloneIsNotInThePublicDocument(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	app.MountForTest(mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}})
	read := func(path string) apitest.OpenAPIDocumentForTest {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return apitest.DecodeBody[apitest.OpenAPIDocumentForTest](t, apitest.WantStatus(t, "read "+path, response, http.StatusOK))
	}
	public, internal := read(requestkit.OpenAPIV2Path), read(core.InternalPrefix+"/openapi")
	answered := map[string]bool{}
	for path, operations := range public.Paths {
		for method, operation := range operations {
			for code := range operation.RefusalCodes {
				answered[code] = true
				if _, listed := public.Components.RefusalCodes[code]; !listed {
					t.Errorf("%s %s answers %s, which the public document's list of codes leaves out", method, path, code)
				}
			}
		}
	}
	for _, refusal := range deployment.ForwardRUM.Policy.Refusals {
		answered[refusal.Code.Name()] = true
	}
	ofASignIn := internal.Paths[deployment.ForwardRUM.Ref().Path]["post"].RefusalCodes
	if _, guarded := ofASignIn[apicode.NoIdentity.Name()]; !guarded {
		t.Errorf("a call of a browser's sign-in alone states the codes %v, want that of a request with none", ofASignIn)
	}
	for code := range ofASignIn {
		if strings.Contains(code, "TOKEN") {
			t.Errorf("a call that leaves each token unread states %s", code)
		}
	}
	for _, code := range apicode.All() {
		_, ofAnInternalCall := internal.Components.RefusalCodes[code.Name()]
		if alone := ofAnInternalCall && !answered[code.Name()]; alone != code.OnlyInternal() {
			t.Errorf("only a call under %s answers %s: %t, and OnlyInternal says %t", core.InternalPrefix, code.Name(), alone, code.OnlyInternal())
		}
		if _, listed := public.Components.RefusalCodes[code.Name()]; listed && code.OnlyInternal() {
			t.Errorf("the public document lists %s, which only a call under %s answers", code.Name(), core.InternalPrefix)
		}
	}
}
