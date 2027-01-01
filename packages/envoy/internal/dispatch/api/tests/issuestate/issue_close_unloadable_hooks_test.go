//go:build testhooks

package issuestate_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestClosingAnIssueWithAnUnloadableDocumentWithdrawsItsAsksAndReopeningRestoresThem(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closing beside an unloadable document", "Context\n")
	uploaded := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "Notes\n\n" + question("notes-question", "Ship the notes?"),
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.SettleIssue(t, f.Documents, issue.Key)
	asked := []string{
		apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?"),
		apitest.RequireBlockAsk(t, f.Handler, issue.Key, notes, "notes-question"),
	}

	if corrupted := testserver.MakeDocumentUnloadable(t, f, notes); corrupted != 1 {
		t.Fatalf("the notes hold %d stored updates, want the upload's one", corrupted)
	}

	handled := testserver.HandledIssueWakes(t, f, issue.Key)
	closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
	}
	testserver.AwaitIssueWake(t, f, issue.Key, handled)
	for _, ask := range asked {
		testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	}
	handled = testserver.HandledIssueWakes(t, f, issue.Key)
	reopened := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen beside the unloadable notes: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	testserver.AwaitIssueWake(t, f, issue.Key, handled)
	for _, ask := range asked {
		if got := testserver.ReadBlockAsk(t, f.Handler, ask); got.State != "open" || got.Resolution != nil {
			t.Fatalf("ask %s after the reopen = %s %#v, want open with no record", ask, got.State, got.Resolution)
		}
	}

	closer := apitest.RepairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now())
	if repair := testserver.RepairNow(t, f); repair.Withdrawn != len(asked) {
		t.Fatalf("repair of the closed issue = %+v, want its %d asks withdrawn", repair, len(asked))
	}
	for _, ask := range asked {
		testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, closer)
	}
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "todo", apitest.RepairActor("session-older-reopener"))
	if repair := testserver.RepairNow(t, f); repair.Restored != len(asked) {
		t.Fatalf("repair of the reopened issue = %+v, want its %d asks restored", repair, len(asked))
	}
	for _, ask := range asked {
		if got := testserver.ReadBlockAsk(t, f.Handler, ask); got.State != "open" || got.Resolution != nil {
			t.Fatalf("ask %s after the repair's restoration = %s %#v, want open with no record", ask, got.State, got.Resolution)
		}
	}
}
