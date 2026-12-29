//go:build testhooks

package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A world with test hooks writes its documents through a document service of its own
// (callerHookedDocuments), which appends a hook's update and settles it a moment after the hook
// answers. The settle after a request waits for that service too, so the settlement is charged to
// the hook's request on every side and not raced into the next request.
func TestTheSettleAfterAHookWaitsForTheHookedDocumentService(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	callerHookedDocuments(t, served, &deps, database)
	watched := slices.ContainsFunc(quietServersOn(database.Pool.Config().ConnConfig.Database), func(quiet *quietServer) bool {
		return quiet.documents != nil && served.deps.Docs == quiet.documents
	})
	if !watched {
		t.Fatal("the settle of the world's database does not wait for the document service its hooks write through")
	}
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "hooked.md", "content": "- [ ] a task\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	awaitSettledDocuments(t, database)
	hook := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/_test/emptied-task", nil, "alice")
	if hook.Code != http.StatusNoContent {
		t.Fatalf("the emptied-task hook: status=%d body=%s, want 204", hook.Code, hook.Body.String())
	}
	sideBySideSettle(t, served, database)
	var versions int
	var owed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       exists (select 1 from doc_settlements_pending)`, artifact.ID).Scan(&versions, &owed); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	if versions != 2 || owed {
		t.Errorf("once the hook's request is settled the document has %d versions and a settlement owed is %v, want 2 and false", versions, owed)
	}
}
