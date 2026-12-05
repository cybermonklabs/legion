package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Each document version writer commits its markdown without storing a display tree in either
// mode or at any parser version. Read the committed markdown from Postgres so that the check
// does not itself ask the API to store a tree.
func TestNoWriteOfADocumentVersionStoresATree(t *testing.T) {
	t.Parallel()
	// Run settlements only where a subtest explicitly asks for one.
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, documentSocket: true})
	documents := deps.Docs.(*docs.Service)
	actor := model.Actor{Kind: "user", ID: "alice"}
	issue := createInteractionIssue(t, handler, "VDOC", "Document version writers", "Seed spec.\n")

	check := func(t *testing.T, document string, number int, marker string) {
		t.Helper()
		markdown := versionText(t, database, document, number)
		if !strings.Contains(markdown, marker) {
			t.Fatalf("document %s version %d holds %q, want it to contain %q", document, number, markdown, marker)
		}
		awaitBackgroundWrites(t, served)
		sum := pmdoc.TextSum(markdown)
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from text_trees where sum = $1`, sum[:]).Scan(&count); err != nil {
			t.Fatalf("count display trees of document %s version %d: %v", document, number, err)
		}
		if count != 0 {
			t.Errorf("document %s version %d wrote %d text_trees rows for %q, want none", document, number, count, markdown)
		}
	}

	t.Run("a new issue's spec", func(t *testing.T) {
		markdown := unshownText("Spec written when the issue opens")
		created := createInteractionIssue(t, handler, "VSPC", "Issue with a spec", markdown)
		check(t, created.PrimaryArtifactID, 1, markdown)
	})

	t.Run("a new document", func(t *testing.T) {
		markdown := unshownText("First text of the design notes")
		document := createIssueDocument(t, handler, issue.Key, "Design.md", markdown)
		check(t, document.ID, 1, markdown)
	})

	t.Run("an upload over a document", func(t *testing.T) {
		const name = "Replacement.md"
		document := createIssueDocument(t, handler, issue.Key, name, "Before the replacement.\n")
		markdown := unshownText("Text replacing the previous upload")
		if uploaded := uploadIssueDocument(t, handler, issue.Key, name, markdown); uploaded.ID != document.ID {
			t.Fatalf("upload wrote document %s, want the existing document %s", uploaded.ID, document.ID)
		}
		check(t, document.ID, 2, markdown)
	})

	t.Run("a settled version from deleting a pending insert", func(t *testing.T) {
		const inserted = "Unaccepted "
		markdown := unshownText("Text kept after the pending insert is deleted")
		created := createInteractionIssue(t, handler, "VDEL", "Delete a pending insert", inserted+markdown)
		writeBrowserMark(t, database, documents, created.PrimaryArtifactID, docs.MarkSpec{
			Kind:  docs.MarkSuggestion,
			ID:    "m-insert",
			Attrs: pmdoc.Attrs{"id": "m-insert", "by": "user:alice", "kind": "insert"},
		}, inserted)
		comment := createThreadComment(t, handler, created.Key, map[string]any{
			"body":       "Suggest a prefix.",
			"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
			"suggestion": map[string]string{"replace_with": inserted},
		}, "alice")
		if before := latestVersion(t, database, created.PrimaryArtifactID).Number; before != 1 {
			t.Fatalf("the spec is already at version %d before the delete, want 1", before)
		}
		deleteThreadComment(t, handler, comment.ID, "alice")
		check(t, created.PrimaryArtifactID, 2, markdown)
	})

	t.Run("a named version", func(t *testing.T) {
		document := createIssueDocument(t, handler, issue.Key, "Named.md", "Before the named version.\n")
		markdown := unshownText("Text first saved in a named version")
		if _, err := replaceDocumentText(database, documents, document.ID, markdown, actor); err != nil {
			t.Fatalf("change the live document before naming its version: %v", err)
		}
		named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/versions",
			map[string]string{"summary": "Name this draft"}, "alice")
		if named.Code != http.StatusCreated {
			t.Fatalf("name the version: status=%d body=%s", named.Code, named.Body.String())
		}
		check(t, document.ID, 2, markdown)
	})

	t.Run("an edit snapshot", func(t *testing.T) {
		document := createIssueDocument(t, handler, issue.Key, "Edited.md", "Before the edit.\n")
		markdown := unshownText("Text introduced by a document edit")
		edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
		}, "alice")
		if edited.Code != http.StatusOK {
			t.Fatalf("edit the document: status=%d body=%s", edited.Code, edited.Body.String())
		}
		check(t, document.ID, 2, markdown)
	})

	t.Run("an anchor snapshot", func(t *testing.T) {
		created := createInteractionIssue(t, handler, "VANC", "Anchor a changed document", "Before the anchor.\n")
		markdown := unshownText("Text pinned by an anchor")
		if _, err := replaceDocumentText(database, documents, created.PrimaryArtifactID, markdown, actor); err != nil {
			t.Fatalf("change the live document before anchoring it: %v", err)
		}
		anchored := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+created.Key+"/asks", map[string]any{
			"question": "Is this wording final?", "anchor": map[string]string{"artifact": "spec", "quote": "pinned"},
		}, "alice")
		if anchored.Code != http.StatusCreated {
			t.Fatalf("anchor the ask: status=%d body=%s", anchored.Code, anchored.Body.String())
		}
		check(t, created.PrimaryArtifactID, 2, markdown)
	})

	t.Run("settlement of a live room", func(t *testing.T) {
		created := createInteractionIssue(t, handler, "VLIV", "Settle a live document", "Before the browser edit.\n")
		document := created.PrimaryArtifactID
		before := storedUpdateCount(t, database, document)
		markdown := unshownText("A browser edit saved by settlement")
		writeBrowserDocument(t, documents, document, markdown)
		awaitStoredUpdates(t, database, document, before+1)
		if err := documents.SettleIssueDocuments(t.Context(), created.Key); err != nil {
			t.Fatalf("settle the live room: %v", err)
		}
		check(t, document, 2, markdown)
	})

	t.Run("a rebuild", func(t *testing.T) {
		document := createIssueDocument(t, handler, issue.Key, "Rebuilt.md", "Before the rebuild.\n").ID
		ctx := t.Context()
		if err := documents.Evict(ctx, document); err != nil {
			t.Fatalf("evict the document: %v", err)
		}
		corrupted, err := database.Pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document)
		if err != nil || corrupted.RowsAffected() == 0 {
			t.Fatalf("corrupt the document's history: %d rows, %v", corrupted.RowsAffected(), err)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin rebuild: %v", err)
		}
		defer tx.Rollback(ctx)
		joined, ledger := documents.Join(ctx, tx)
		defer ledger.Discard()
		markdown := unshownText("New text supplied to the rebuild")
		if _, _, err := documents.RebuildDocument(joined, document, &markdown, actor); err != nil {
			t.Fatalf("rebuild the document: %v", err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit rebuild: %v", err)
		}
		check(t, document, 2, markdown)
	})
}
