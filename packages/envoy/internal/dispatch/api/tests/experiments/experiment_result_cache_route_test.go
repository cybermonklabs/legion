//go:build testhooks

package experiments_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const cacheExperimentLabel = "experiment:result-cache"

func createCacheExperimentIssue(t *testing.T, handler http.Handler, title string, labels ...string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SBX", "title": title, "labels": append([]string{}, labels...), "force": true,
	}, "alice")
	apitest.WantStatus(t, "create an experiment issue", created, http.StatusCreated)
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

func cacheExperimentTarget(from string) string {
	query := url.Values{
		"from": {from}, "to": {"2026-12-27T00:00:00.000000009Z"}, "include": {"sessions"},
	}
	return experimentTarget("SBX", cacheExperimentLabel, query)
}

func TestExperimentResultCacheLiveMarker(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.SeedLegionProjects(t, handler, "SBX")
	createCacheExperimentIssue(t, handler, "Experiment result cache live marker", cacheExperimentLabel)
	res := apitest.DispatchRequest(t, handler, http.MethodGet, cacheExperimentTarget("2026-12-26T00:00:00.000000001Z"), nil, "alice")
	apitest.WantStatus(t, "read an experiment without a cached result", res, http.StatusOK)
	if got := cacheMarkerOf(t, res).state; got != "live" {
		t.Fatalf("experiment cache status = %q, want live", got)
	}
	marker := cacheMarkerOf(t, res)
	for name, got := range map[string]string{"generation": marker.generation, "cutoff": marker.cutoff} {
		if got != "" {
			t.Errorf("live response has the cache %s %q, want no published cache value", name, got)
		}
	}
	answer := apitest.DecodeBody[struct {
		Telemetry struct {
			State string `json:"state"`
		} `json:"telemetry"`
	}](t, res)
	if answer.Telemetry.State != "not_configured" {
		t.Fatalf("live cache response without a Store has telemetry %q, want not_configured", answer.Telemetry.State)
	}
}
