//go:build testhooks

package documents_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestDocumentEditsBesideAStoredEmptiedTaskAreTaken(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, BrowserPeers: true})
	documentService := deps.Docs.(*docs.Service)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A stored emptied task", "Intro.\n")
	hook := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/_test/emptied-task"
	if injected := apitest.DispatchRequest(t, handler, http.MethodPost, hook, nil, "alice"); injected.Code != http.StatusNoContent {
		t.Fatalf("the emptied-task hook: status=%d body=%s, want 204", injected.Code, injected.Body.String())
	}
	const list = "- - [ ] B\n"
	if stored, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "Intro.\n\n"+list; stored != want {
		t.Fatalf("after the hook the document is stored as %q, want %q", stored, want)
	}
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	edited := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Intro.", "with": "Changed."}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("replace beside the stored emptied task: status=%d body=%s, want 200", edited.Code, edited.Body.String())
	}
	if stored, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "Changed.\n\n"+list; stored != want {
		t.Fatalf("the edit stored %q, want %q", stored, want)
	}
	peer.Barrier(t)
	live, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser peer's tree: %v", err)
	}
	if items, want := listItemBoxes(live), []string{"[ ] ", "[ ] B"}; !slices.Equal(items, want) {
		t.Errorf("the live tree holds the list items %q, want %q", items, want)
	}
}
