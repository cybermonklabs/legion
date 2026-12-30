//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A reads world with test hooks arms its pauses on its seeded spec while it is built, which only
// its server's memory holds, so the world names the pauses it armed, and the serve mode arms the
// same pauses on the server it builds on the seed's clone: a read of a pause then answers on each
// side as it did on the recorder's.
func TestTheServeModeArmsThePausesTheRecordersWorldArmed(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	callerHookedDocuments(t, served, &deps, database)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "spec.md", "content": "A spec.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	spec := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	armed := callerPauses(spec)
	if len(armed) != 3 || !strings.HasSuffix(armed[0], "/_test/live-write-pauses/after-commit") {
		t.Fatalf("the pauses a reads world arms are %q, want its three, first the live write's after its commit", armed)
	}
	read := armed[0] + "?wait=100ms"
	if before := apitest.DispatchRequest(t, handler, http.MethodGet, read, nil, "alice"); before.Code == http.StatusOK {
		t.Fatalf("GET %s before the pause is armed: status=%d body=%s, want a refusal", read, before.Code, before.Body.String())
	}
	armSideBySidePauses(t, handler, armed)
	if after := apitest.DispatchRequest(t, handler, http.MethodGet, read, nil, "alice"); after.Code != http.StatusOK {
		t.Fatalf("GET %s once the serve mode armed the pauses: status=%d body=%s, want 200", read, after.Code, after.Body.String())
	}
}
