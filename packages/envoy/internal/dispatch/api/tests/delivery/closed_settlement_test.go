//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func issueAskCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the asks of %s: %v", issue, err)
	}
	return count
}

func TestASettlementAfterACloseChangesNoAsk(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A settlement after the close", apitest.ClosedSettlementSpec)
	spec := issue.PrimaryArtifactID
	apitest.SettleNow(t, documentService, database, spec, settles)
	apitest.AwaitIndexedAskBlock(t, handler, spec, "withdrawn-decision", "Ship it?")
	apitest.AwaitIndexedAskBlock(t, handler, spec, "answered-decision", "Ship on Monday?")
	withdrawn := apitest.RequireBlockAsk(t, handler, issue.Key, spec, "withdrawn-decision")
	answered := apitest.RequireBlockAsk(t, handler, issue.Key, spec, "answered-decision")
	if reply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{
		"selected": []string{"Yes"},
	}, "alice"); reply.Code != http.StatusOK {
		t.Fatalf("answer the decision: status=%d body=%s", reply.Code, reply.Body.String())
	}
	apitest.SettleNow(t, documentService, database, spec, settles)
	peer := apitest.ConnectBrowserPeer(t, documentService, spec)

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
	testserver.RequireWithdrawn(t, handler, issue.Key, withdrawn, alice)
	if got := testserver.ReadBlockAsk(t, handler, answered); got.State != "answered" {
		t.Fatalf("the decision answered before the close reads %s after it, want answered", got.State)
	}
	rows := apitest.AskRowTexts(t, database, withdrawn, answered)
	askEvents := apitest.IssueAskEventCount(t, database, issue.Key)
	asks := issueAskCount(t, database, issue.Key)

	apitest.SettleNow(t, documentService, database, spec, settles)
	stored := apitest.StoredUpdateCount(t, database, spec)
	peer.AppendParagraph(t, ":::ask{#late-decision urgency=\"low\" multiple=\"false\"}\nWritten after the close's sweep?\n:::\n")
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, spec, stored+1)
	if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	version := testserver.AwaitSettledVersionHolding(t, handler, database, spec, "#late-decision", settles)

	if id := apitest.FindBlockAsk(t, handler, issue.Key, spec, "late-decision"); id != "" {
		t.Fatalf("the block written after the close's sweep is ask %s, want no ask on a closed issue", id)
	}
	if got := apitest.AskRowTexts(t, database, withdrawn, answered); !reflect.DeepEqual(got, rows) {
		t.Fatalf("the settlement after the close changed the asks:\n%v\nwant them as the close left them\n%v", got, rows)
	}
	if got := apitest.IssueAskEventCount(t, database, issue.Key); got != askEvents {
		t.Fatalf("the settlement after the close appended %d ask events, want none", got-askEvents)
	}
	if got := issueAskCount(t, database, issue.Key); got != asks {
		t.Fatalf("the issue has %d asks after the settlement, want the %d the close left", got, asks)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, withdrawn, alice)
	apitest.RequireNoAnswerAttributes(t, "the newest version", version)
	text := apitest.AwaitTextShows(t, handler, spec, "the decisions as the close left them", apitest.Contains(
		`#withdrawn-decision state="resolved"`,
		`#answered-decision state="answered"`,
		`#late-decision state="resolved"`+"\n",
	), nil)
	if !strings.Contains(text, "Written after the close's sweep?") {
		t.Fatalf("the document's text reads:\n%s\nwant it to hold the block written after the close", text)
	}
}
