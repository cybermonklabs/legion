//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestTheCopyOfADecisionRemovedJustBeforeTheCloseAsksAgainAfterTheReopen(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPatch, http.MethodPut} {
		for _, sourceFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the source is prepared first %t", method, sourceFirst), func(t *testing.T) {
				t.Parallel()
				closeAndReopenWithAnOwedCopy(t, sourceFirst, method)
			})
		}
	}
}

func closeAndReopenWithAnOwedCopy(t *testing.T, sourceFirst bool, method string) {
	t.Helper()
	handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "OWED", "A copy owed by the close itself", "Context\n")
	uploaded := []string{
		testserver.UploadIssueDocument(t, handler, issue.Key, "one.md", "Notes\n").ID,
		testserver.UploadIssueDocument(t, handler, issue.Key, "two.md", "Notes\n").ID,
	}
	slices.Sort(uploaded)
	source, copied := uploaded[0], uploaded[1]
	if !sourceFirst {
		source, copied = copied, source
	}
	settle := func() {
		t.Helper()
		if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
			t.Fatal(err)
		}
	}
	copier := map[string]any{"kind": "session", "id": "session-fedcba9876543210"}
	for _, written := range []struct {
		document string
		author   map[string]any
	}{{source, apitest.SessionActor()}, {copied, copier}} {
		apitest.RequireTaken(t, "insert the decision", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+written.document+"/edits", map[string]any{
			"actor": written.author, "ops": []map[string]string{{"op": "insert", "after": "end",
				"markdown": ":::ask{#shared-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"}},
		}), http.StatusOK)
		settle()
	}
	asked := apitest.RequireBlockAsk(t, handler, issue.Key, source, "shared-decision")
	if line := apitest.AskDirective(t, apitest.LiveTree(t, documents, copied), "shared-decision"); !strings.Contains(line, `copied_from="`+asked+`"`) {
		t.Fatalf("the copy does not share the source's ask %s: %s", asked, line)
	}
	for _, document := range []string{issue.PrimaryArtifactID, source, copied} {
		if err := documents.Evict(t.Context(), document); err != nil {
			t.Fatal(err)
		}
	}
	if err := docs.AppendStoredChangeForTest(t.Context(), database, source, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		tree.Children = slices.DeleteFunc(tree.Children, func(child *pmdoc.Node) bool { return child.ID() == "shared-decision" })
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatal(err)
	}
	if !apitest.DocumentOwesSettlement(t, database, source) || apitest.DocumentOwesSettlement(t, database, copied) {
		t.Fatalf("before the close: the source owes a settlement %t and the copy %t, want only the source",
			apitest.DocumentOwesSettlement(t, database, source), apitest.DocumentOwesSettlement(t, database, copied))
	}

	move := func(status string) {
		t.Helper()
		if method == http.MethodPatch {
			apitest.RequireTaken(t, "PATCH "+status, apitest.DispatchRequest(t, handler, method, "/api/v1/issues/"+issue.Key,
				map[string]string{"status": status}, "alice"), http.StatusOK)
		} else {
			requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, method, apitest.IssueStatePath(issue.Key),
				map[string]any{"state": status}, "alice"), issue.Key, status)
		}
	}
	move("done")
	apitest.RequireLiveText(t, handler, copied, `#shared-decision state="resolved"`)
	settle()
	apitest.RequireLiveText(t, handler, copied, `#shared-decision state="resolved"`)
	move("todo")
	settle()
	apitest.RequireLiveText(t, handler, copied, `#shared-decision state="open"`)
	if ask := testserver.ReadBlockAsk(t, handler, apitest.RequireBlockAsk(t, handler, issue.Key, copied, "shared-decision")); ask.State != "open" || ask.Author.ID != copier["id"] {
		t.Errorf("the copy's ask after the reopen = %s by %+v, want it open by the block's own author", ask.State, ask.Author)
	}
	if ask := testserver.ReadBlockAsk(t, handler, asked); ask.State != "resolved" {
		t.Errorf("the removed decision's ask is %s after the reopen, want it resolved", ask.State)
	}
}
