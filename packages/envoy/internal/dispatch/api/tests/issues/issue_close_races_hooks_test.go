//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestClosingAnIssueWaitsForTheSettlementOfItsDocumentInFlight(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	var hold atomic.Pointer[string]
	held := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseSettlement := func() { releaseOnce.Do(func() { close(release) }) }
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		documents.AfterSettleLockForTest(func(room string) {
			if target := hold.Load(); target != nil && *target == room && hold.CompareAndSwap(target, nil) {
				close(held)
				<-release
			}
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		testcleanup.Add(t, releaseSettlement)
		return documents
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A decision settling as it closes", "Context\n")
	spec := issue.PrimaryArtifactID
	testserver.AwaitSettled(t, database, spec)
	versions := len(versionHashes(t, database, spec))

	hold.Store(&spec)
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{
			"op": "insert", "after": "end",
			"markdown": ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write the ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	testwait.Receive(t, "the ask block's settlement to start", held)
	if id := apitest.FindBlockAsk(t, handler, issue.Key, spec, "late-decision"); id != "" {
		t.Fatalf("the ask block is ask %s while its settlement is held", id)
	}

	var closed *httptest.ResponseRecorder
	closing := make(chan struct{})
	go func() {
		defer close(closing)
		closed = apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	}()
	apitest.AwaitLockWaiters(t, database, 1)
	select {
	case <-closing:
		t.Fatalf("the close answered %d while the settlement held the issue's owner lock: body=%s", closed.Code, closed.Body.String())
	default:
	}
	releaseSettlement()
	testwait.Receive(t, "the close's answer once the settlement was released", closing)
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}

	asks := documentBlockAsks(t, handler, issue.Key, spec)
	if len(asks) != 1 || asks[0].BlockID == nil || *asks[0].BlockID != "late-decision" {
		t.Fatalf("the document's block asks = %#v, want the ask block's one", asks)
	}
	ask := asks[0]
	if ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
		t.Fatalf("the decision's author = %#v, want the session that wrote it", ask.Author)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, ask.ID, model.Actor{Kind: "user", ID: "alice", Proven: true})
	if count := apitest.AskEventCount(t, database, ask.ID, "ask.resolved"); count != 1 {
		t.Fatalf("ask %s has %d ask.resolved events, want 1", ask.ID, count)
	}
	const resolved = `#late-decision state="resolved"`
	apitest.RequireLiveText(t, handler, spec, resolved)
	testserver.AwaitSettled(t, database, spec)
	written := versionMarkdowns(t, database, spec)[versions:]
	if len(written) != 2 || !strings.Contains(written[0], "#late-decision") || strings.Contains(written[0], `state="`) {
		t.Fatalf("the document's versions since the ask block was written are %q, want the edit's own, holding no state of the open ask, and one more", written)
	}
	if want := strings.Replace(written[0], `multiple="false"}`, `multiple="false" state="resolved"}`, 1); written[1] != want {
		t.Fatalf("the version the withdrawal settled into = %q, want the edit's own with the block's opener showing it resolved: %q", written[1], want)
	}
	apitest.RequireNoAnswerAttributes(t, "the edit's version", written[0])
}

func TestAClientHangingUpOnItsCloseStillLetsTheDocumentsSettle(t *testing.T) {
	t.Parallel()
	var cancelOn atomic.Pointer[string]
	var cancelClose atomic.Pointer[context.CancelFunc]
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		documents.AfterSettleLockForTest(func(room string) {
			if target := cancelOn.Load(); target != nil && *target == room && cancelOn.CompareAndSwap(target, nil) {
				(*cancelClose.Load())()
			}
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		return documents
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A close its client hangs up on", "Context\n")
	spec := issue.PrimaryArtifactID
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{
			"op": "insert", "after": "end",
			"markdown": ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write the ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	if id := apitest.FindBlockAsk(t, handler, issue.Key, spec, "late-decision"); id != "" {
		t.Fatalf("the ask block is ask %s before any settlement", id)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelClose.Store(&cancel)
	cancelOn.Store(&spec)
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+issue.Key, strings.NewReader(`{"status":"done"}`)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if cancelOn.Load() != nil {
		t.Fatal("the close ran no settlement of the document")
	}

	id := apitest.FindBlockAsk(t, handler, issue.Key, spec, "late-decision")
	if id == "" {
		t.Fatal("the settlement the client hung up on never indexed the ask block")
	}
	if ask := testserver.ReadBlockAsk(t, handler, id); ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
		t.Fatalf("the decision's author = %#v, want the session that wrote it", ask.Author)
	}
	testserver.AwaitSettled(t, database, spec)
}

func TestTheRepairSweepLeavesTheCopyOfAResolvedDecisionResolved(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	apitest.RegisterTwoBuilds(t, f.Database)
	issue, decision, copied := decisionWithCopy(t, f.Handler, f.Documents)
	if resolved := resolveAsSession(t, f.Handler, decision); resolved.Code != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	closer := apitest.RepairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now())
	requireLiveTree(t, f.Documents, copied, `#close-decision urgency="med" multiple="false" state="open" copied_from="`+decision+`"`)

	if repair := testserver.RepairNow(t, f); repair.Withdrawn != 0 || repair.Restored != 0 || repair.Swept != 0 {
		t.Fatalf("repair = %+v, want no ask withdrawn or restored and no unindexed block swept", repair)
	}
	requireResolvedDecisionAndCopy(t, f.Handler, f.Database, issue.PrimaryArtifactID, decision, copied)
	requireLiveTree(t, f.Documents, copied, `#close-decision urgency="med" multiple="false" state="resolved" copied_from="`+decision+`"`)
}

func TestTheRepairSweepLeavesTheCopyOfAnAnsweredDecisionAnswered(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	apitest.RegisterTwoBuilds(t, f.Database)
	issue, decision, copied := decisionWithCopy(t, f.Handler, f.Documents)
	answered := answerDecision(t, f.Handler, f.Database, issue.PrimaryArtifactID, decision)
	closer := apitest.RepairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now())
	requireLiveTree(t, f.Documents, copied, `#close-decision urgency="med" multiple="false" state="open" copied_from="`+decision+`"`)

	if repair := testserver.RepairNow(t, f); repair.Withdrawn != 0 || repair.Restored != 0 || repair.Swept != 0 {
		t.Fatalf("repair = %+v, want no ask withdrawn or restored and no unindexed block swept", repair)
	}
	requireAnsweredDecisionAndCopy(t, f.Handler, f.Database, f.Documents, issue.PrimaryArtifactID, decision, copied, answered)
	if err := f.Documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the copy the sweep left owed: %v", err)
	}
	requireLiveTree(t, f.Documents, copied, `state="answered"`, `answered_by="alice"`, decisionSelected, `answer="`+decisionAnswer+`"`, `copied_from="`+decision+`"`)
}

func versionMarkdowns(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number
	`, document)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document, err)
	}
	markdowns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document, err)
	}
	return markdowns
}
