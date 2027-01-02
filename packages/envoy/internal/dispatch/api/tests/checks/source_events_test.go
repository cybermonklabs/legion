//go:build testhooks

package checks_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func listedSource(t *testing.T, handler http.Handler, project, repo string) model.ArchitectureSource {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/architecture-sources", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the architecture sources of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	for _, source := range apitest.DecodeBody[[]model.ArchitectureSource](t, response) {
		if source.Repo == repo {
			return source
		}
	}
	t.Fatalf("%s holds no architecture source of %s: %s", project, repo, response.Body.String())
	return model.ArchitectureSource{}
}

func requireSourceEvent(t *testing.T, database *store.Store, recording string, source model.ArchitectureSource, deleted bool) {
	t.Helper()
	encoded, err := json.Marshal(source)
	if err != nil {
		t.Fatalf("encode the listed source: %v", err)
	}
	var members map[string]any
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("decode the listed source %s: %v", encoded, err)
	}
	own := map[string]any{"deleted": deleted}
	for member, value := range members {
		own["source."+member] = value
	}
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+recording, own)
}
