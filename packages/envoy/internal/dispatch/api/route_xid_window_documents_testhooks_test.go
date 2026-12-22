//go:build !race && testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// documentRouteXidWindows is the rows of the route window table (route_xid_window_test.go) for the
// routes that write a document: its reviews, its title, its removal, its versions by upload or
// edit, under an open approval request too, and the anchored ask and comment on a project
// document.
var documentRouteXidWindows = []routeXidWindowCase{
	// The review's one write phase is the ledger's batch - the review row and artifact.approved
	// - with everything it is decided on read before it: the document under its owner's
	// advisory lock, its settled version and whether an approval request is open.
	{
		name: "the review route", route: "POST /api/v1/artifacts/{id}/reviews (createArtifactReview)",
		ready: readyArtifactReview, window: xidwindowtest.XidBatchedWindow,
	},
	// The review naming the version its caller read shares that handler (recordArtifactReview):
	// the version it names is compared in the read phase, before anything is queued, so its write
	// phase is that same batch.
	{
		name: "the version review route", route: "POST /api/v1/artifacts/{id}/versions/{number}/reviews (createArtifactVersionReview)",
		ready: readyArtifactVersionReview, window: xidwindowtest.XidBatchedWindow,
	},
	// Answering the open request adds the ask's answer, its block state, its parts' index and
	// ask.answered to that batch (closeAskTx queues them on the ledger), and nothing to the
	// window.
	{
		name: "the review route answering an approval request", route: "POST /api/v1/artifacts/{id}/reviews (createArtifactReview, closeAskTx)",
		ready: readyReviewAnsweringApprovalRequest, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the title correction route", route: "PATCH /api/v1/artifacts/{id} (renameArtifact)",
		ready: readyArtifactRename, window: xidwindowtest.XidWindowOf(4,
			"the title's update, the one batch reading the versions and the approval the renamed row "+
				"answers with (loadArtifactDetails), the batch appending artifact.renamed and the COMMIT ending them"),
	},
	// A project document is its own owner: the correction takes the project's upload lock and
	// then the document's owner lock (beginArtifactWrite) before the same writes.
	{
		name: "the title correction route on a project document", route: "PATCH /api/v1/artifacts/{id} on a project document (renameArtifact)",
		ready: readyProjectDocumentRename, window: xidwindowtest.XidWindowOf(4,
			"the title's update, the one batch reading the versions and the approval the renamed row "+
				"answers with (loadArtifactDetails), the batch appending artifact.renamed and the COMMIT ending them"),
	},
	{
		name: "the document removal route", route: "DELETE /api/v1/artifacts/{id} (removeArtifact)",
		ready: readyArtifactRemoval, window: xidwindowtest.XidWindowOf(19,
			"the fourteen deletes of the document's rows in other tables - its versions, updates, snapshots, "+
				"checkpoints, search row, compaction debt, search-term queue, threads, embedding windows, "+
				"whole-text embedding, window state, references, grammar debt with its excerpt freshness, and "+
				"excerpt backoff - the node write stating the document's node gone, the delete of its own row, "+
				"the dispatch_doc_removed notify, the batch appending artifact.removed and the gone statement it "+
				"causes, and the COMMIT ending them"),
	},
	{
		name: "the project file upload route", route: "POST /api/v1/projects/{key}/artifacts on a file it has (storeArtifact)",
		ready: readyProjectFileUpload, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the project document upload route", route: "POST /api/v1/projects/{key}/artifacts on a document it has (storeArtifact)",
		ready: readyProjectDocumentUpload, window: xidwindowtest.XidBatchedWindow,
	},
	// A Markdown upload under the name of a role document the issue holds as a picture makes it
	// that document (storeArtifact): the conversion's update joins the version's batch, so the
	// seed's parse and render of the large spec run before the window opens.
	{
		name: "the upload converting a picture into its role's document", route: "POST /api/v1/issues/{key}/artifacts onto a picture under verification.md (storeArtifact, SeedText)",
		ready: readyConvertingUpload, window: xidwindowtest.XidBatchedWindow,
	},
	// A version written under an open approval request moves the request to it
	// (docs.MoveApprovalAsk): the rewording's reads - its references' plan, its parts' plan and
	// its edit time (docs.RewriteApprovalAsk) - run in the read phase, and its update, index,
	// parts, ask.edited and stamp join the version's batch. The upload writes its version itself
	// (storeArtifact, then MoveApprovalAsk); the edit writes it through the document service
	// (docs' writeVersionTx, then MoveApprovalAsk).
	{
		name: "the spec upload under an open approval request", route: "POST /api/v1/issues/{key}/artifacts under an open approval request (storeArtifact, docs.MoveApprovalAsk)",
		ready: readyUploadUnderApprovalRequest, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the spec edit under an open approval request", route: "POST /api/v1/artifacts/{id}/edits under an open approval request (editArtifact, docs' writeVersionTx, MoveApprovalAsk)",
		ready: readyEditUnderApprovalRequest, window: xidwindowtest.XidBatchedWindow,
	},
	// A version that restores the approved text under an open request moves the request and
	// then answers it in the approver's name (docs' writeCarriedReview, answerApprovalAsk): the
	// answer's reads - the transaction's time, its parts' plan - run in the read phase beside the
	// move's, and its update, parts, ask.answered and stamp, with the carried review and its
	// artifact.approved, join the version's batch.
	{
		name: "the spec edit restoring the approved text under an open approval request", route: "POST /api/v1/artifacts/{id}/edits restoring the approved text (docs' carryApproval, writeCarriedReview, answerApprovalAsk)",
		ready: readyEditRestoringTheApprovedText, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the spec upload restoring the approved text under an open approval request", route: "POST /api/v1/issues/{key}/artifacts restoring the approved text (docs.CarryUploadedApproval, writeCarriedReview, answerApprovalAsk)",
		ready: readyUploadRestoringTheApprovedText, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the agent conversation upload route", route: "POST /api/v1/agents/{session_id}/artifacts (uploadAgentArtifact, storeArtifact)",
		ready: readyAgentArtifactUpload, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the document ask route", route: "POST /api/v1/artifacts/{id}/asks (createArtifactAsk, createAskFor)",
		ready: readyDocumentAsk, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the document comment route", route: "POST /api/v1/artifacts/{id}/comments (createArtifactComment, createCommentFor)",
		ready: readyDocumentComment, window: xidwindowtest.XidBatchedWindow,
	},
}

// readyDocumentAsk drives POST /api/v1/artifacts/{id}/asks, a session's anchored ask on a
// project document (createArtifactAsk, createAskFor).
func readyDocumentAsk(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Document ask")
	document := projectDesignNotes(t, fixture, base.spec)
	_, quotes := xidSpec(1)
	return fixture.routeWrite(t, "the document's ask",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
				"question": "Which team signs off on this requirement?",
				"options":  []map[string]string{{"label": "Platform"}, {"label": "Product"}},
				"anchor":   map[string]any{"artifact": document.Slug, "quote": quotes[0]}, "actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("ask on the document: status=%d body=%s", answer.Code, answer.Body.String())
			}
		})
}

// readyDocumentComment drives POST /api/v1/artifacts/{id}/comments, a session's anchored comment
// on a project document (createArtifactComment, createCommentFor).
func readyDocumentComment(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Document comment")
	document := projectDesignNotes(t, fixture, base.spec)
	_, quotes := xidSpec(1)
	return fixture.routeWrite(t, "the document's comment",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
				"body":   "Does this still hold once the outbox is sharded?",
				"anchor": map[string]any{"artifact": document.Slug, "quote": quotes[0]}, "actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("comment on the document: status=%d body=%s", answer.Code, answer.Body.String())
			}
		})
}
