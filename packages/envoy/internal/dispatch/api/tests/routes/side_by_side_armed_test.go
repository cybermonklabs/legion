//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"net/http"
	"strings"
	"testing"
)

// A reads world with test hooks arms its pauses on its seeded spec while it is built, which only
// its server's memory holds, so the world names the pauses it armed, and the serve mode arms the
// same pauses on the server it builds on the seed's clone: a read of a pause then answers on each
// side as it did on the recorder's. A room folds its document's updates as it closes, and a fold
// stays at an armed pause for that pause's whole limit, so a world disarms its pauses as it ends.
func TestTheServeModeArmsThePausesTheRecordersWorldArmed(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	callerfixture.CallerHookedDocuments(t, served, &deps, database)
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
	armed := callerfixture.CallerPauses(spec)
	if len(armed) != 4 || !strings.HasSuffix(armed[0], "/_test/live-write-pauses/after-commit") {
		t.Fatalf("the pauses a reads world arms are %q, want its four, first the live write's after its commit", armed)
	}
	for _, pause := range armed {
		read := pause + "?wait=100ms"
		before := apitest.DispatchRequest(t, handler, http.MethodGet, read, nil, "alice")
		if before.Code == http.StatusOK {
			t.Fatalf("GET %s before the pause is armed: status=%d body=%s, want a refusal", read, before.Code, before.Body.String())
		}
		testcleanup.Add(t, func() {
			if ended := apitest.DispatchRequest(t, handler, http.MethodGet, read, nil, "alice"); ended.Code != before.Code || ended.Body.String() != before.Body.String() {
				t.Errorf("GET %s as the world ends: status=%d body=%s, want %d %s as before the pause was armed", read, ended.Code, ended.Body.String(), before.Code, before.Body.String())
			}
		})
	}
	callerfixture.ArmSideBySidePauses(t, handler, armed)
	for _, pause := range armed {
		if after := apitest.DispatchRequest(t, handler, http.MethodGet, pause+"?wait=100ms", nil, "alice"); after.Code != http.StatusOK {
			t.Errorf("GET %s once the serve mode armed the pauses: status=%d body=%s, want 200", pause, after.Code, after.Body.String())
		}
	}
}
