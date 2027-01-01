//go:build testhooks

package rest_test

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/podview"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestPodSeriesFailureKeepsItsCanaryOutOfBothVersionsAndTheServerLog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	failure := errors.New(canary)
	reader := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{"pod": {Pod: "example-pod-a"}}, Err: failure}
	if _, err := reader.Read(t.Context(), nil); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatal("the telemetry reader's failure does not carry the canary")
	}
	logs := new(logtest.Recorder)
	database := storetest.Open(t)
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), core.Deps{Store: database, Identity: apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"), Envoy: envoy.New(apitest.PodsListener(t)), PodView: reader,
		Logger: slog.New(logs)})
	t.Cleanup(func() { testserver.WaitBackgroundOf(t, served) })
	for _, version := range []string{"v1", "v2"} {
		before := len(logs.Records())
		path := "/api/" + version + "/agents/pods"
		response := apitest.DispatchRequest(t, mux, http.MethodGet, path+"?id=pod", nil, "alice")
		code, message := testserver.RefusalOf(t, response)
		if response.Code != http.StatusServiceUnavailable || code != "POD_VIEW_UNAVAILABLE" ||
			message != "the pods' series could not be read from Cloud Monitoring" || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("GET %s = %d %s, want the safe telemetry refusal", path, response.Code, response.Body)
		}
		apitest.RequireOwnConversionLog(t, logs.Records()[before:], canary, "dispatch: cannot read the bound pods' series", code, http.StatusServiceUnavailable, "GET "+path)
	}
}

func TestBrokerVerificationFailureKeepsItsCanaryOutOfBothVersionsAndTheServerLog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	failure := fmt.Errorf("broker client: %s: %w", canary, ciphertoken.ErrBrokerUnreachable)
	if !strings.Contains(failure.Error(), canary) {
		t.Fatal("the verification failure does not carry the canary")
	}
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		logs := new(logtest.Recorder)
		served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(logs)}})
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		response := httptest.NewRecorder()
		requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: version, Name: "GET /api/broker-probe"}), func(w http.ResponseWriter, r *http.Request) {
			api.ServerWriteHandlerErrorForTest(served, w, r, api.ServerVerifyRefusalForTest(served, r, failure))
		})(response, request)
		code, message := testserver.RefusalOf(t, response)
		if response.Code != http.StatusServiceUnavailable || code != "BROKER_UNAVAILABLE" ||
			message != "the secrets broker cannot be reached; try again in a minute" || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("v%d broker verification refusal = %d %s, want the safe 503", version, response.Code, response.Body)
		}
		apitest.RequireOwnConversionLog(t, logs.Records(), canary, "dispatch: the secrets broker could not be reached to check an access token", code, http.StatusServiceUnavailable, "GET /api/broker-probe")
	}
}

func TestSocketBrokerCheckKeepsItsCanaryOutOfTheAnswerAndTheServerLog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	failure := fmt.Errorf("broker client: %s: %w", canary, ciphertoken.ErrBrokerUnreachable)
	if !strings.Contains(failure.Error(), canary) {
		t.Fatal("the socket check's failure does not carry the canary")
	}
	logs := new(logtest.Recorder)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(logs)}})
	request := httptest.NewRequest(http.MethodGet, core.LiveSocketPatternForTest, nil)
	response := httptest.NewRecorder()
	api.ServerWriteAuthenticationErrorForTest(served, response, request, api.ServerSocketCheckRefusalForTest(served, request, failure))
	code, message := testserver.RefusalOf(t, response)
	if response.Code != http.StatusServiceUnavailable || code != "BROKER_UNAVAILABLE" ||
		message != "the secrets broker cannot be reached; try again in a minute" || strings.Contains(response.Body.String(), canary) {
		t.Fatalf("socket check refusal = %d %s, want the safe 503", response.Code, response.Body)
	}
	apitest.RequireOwnConversionLog(t, logs.Records(), canary, "dispatch: the secrets broker could not be reached to check an access token", code, http.StatusServiceUnavailable, "")
}
