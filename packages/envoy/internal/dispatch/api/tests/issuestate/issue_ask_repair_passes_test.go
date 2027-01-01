//go:build testhooks

package issuestate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func newRepairFixture(t *testing.T) testserver.RepairFixture {
	t.Helper()
	return newRepairFixtureSettlingAfter(t, 20*time.Millisecond)
}

func newRepairFixtureSettlingAfter(t *testing.T, settle time.Duration) testserver.RepairFixture {
	t.Helper()
	return testserver.NewRepairFixtureWith(t, settle, nil, "", nil)
}

func requireQuietVersionEvents(t *testing.T, database *store.Store, issue string, seq, want int) {
	t.Helper()
	type appendedEvent struct {
		Type   string
		Notify bool
	}
	rows, err := database.Pool.Query(context.Background(), `
		select type, notify from events where issue_key = $1 and seq > $2 order by seq
	`, issue, seq)
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", issue, seq, err)
	}
	appended, err := pgx.CollectRows(rows, pgx.RowToStructByPos[appendedEvent])
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", issue, seq, err)
	}
	if len(appended) != want {
		t.Fatalf("%s appended %+v after seq %d, want %d artifact.version events", issue, appended, seq, want)
	}
	for _, event := range appended {
		if event.Type != "artifact.version" || event.Notify {
			t.Fatalf("%s appended %+v after seq %d, want only artifact.version events that notify nobody", issue, appended, seq)
		}
	}
}

func TestRepairSweepsAClosedIssuesDocumentWrittenByAnotherProcess(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	swept := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Written after its close", "Context\n")
	untouched := apitest.CreateInteractionIssue(t, f.Handler, "OTHER", "Settled after its close", "Context\n")
	testserver.AwaitSettled(t, f.Database, swept.PrimaryArtifactID, untouched.PrimaryArtifactID)
	other := docs.New(docs.Deps{Store: f.Database, Identity: apitest.HeaderIdentity(f.Database), Settle: time.Hour, CloseMargin: apitest.PastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
	peers := map[string]*apitest.SyncedPeer{
		swept.PrimaryArtifactID:     apitest.ConnectBrowserPeer(t, other, swept.PrimaryArtifactID),
		untouched.PrimaryArtifactID: apitest.ConnectBrowserPeer(t, other, untouched.PrimaryArtifactID),
	}
	for _, issue := range []string{swept.Key, untouched.Key} {
		if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
		}
	}
	block := `:::ask{#other-room urgency="low" multiple="false" state="resolved"}` + "\nWritten in the other room?\n:::\n"
	for _, peer := range peers {
		peer.AppendParagraph(t, block)
		peer.Barrier(t)
	}
	for document := range peers {
		apitest.AwaitOwedSettlement(t, f.Database, document)
		awaitLiveText(t, f.Handler, document, "#other-room")
	}
	if _, err := f.Database.Pool.Exec(context.Background(), `delete from doc_settlements_pending where artifact_id = $1`, untouched.PrimaryArtifactID); err != nil {
		t.Fatalf("clear the untouched document's settlement: %v", err)
	}
	for document := range peers {
		requireLiveTree(t, f.Documents, document, `#other-room urgency="low" multiple="false" state="resolved"`)
	}
	untouchedText := apitest.LiveTree(t, f.Documents, untouched.PrimaryArtifactID)
	untouchedVersions := versionHashes(t, f.Database, untouched.PrimaryArtifactID)
	sweptSeq := apitest.LatestIssueSeq(t, f.Database, swept.Key)
	untouchedEvents := apitest.EventCount(t, f.Database, untouched.Key)

	if repair := testserver.RepairNow(t, f); repair != (issuekit.IssueAskRepair{}) {
		t.Fatalf("repair = %+v, want no ask withdrawn or restored", repair)
	}
	testserver.AwaitSettled(t, f.Database, swept.PrimaryArtifactID)
	requireLiveTree(t, f.Documents, swept.PrimaryArtifactID, `#other-room urgency="low" multiple="false"}`)
	if id := apitest.FindBlockAsk(t, f.Handler, swept.Key, swept.PrimaryArtifactID, "other-room"); id != "" {
		t.Fatalf("the other room's block is ask %s on a closed issue", id)
	}
	if _, version := testserver.DocumentTexts(t, f.Handler, swept.PrimaryArtifactID); !strings.Contains(version, `#other-room urgency="low" multiple="false"}`) {
		t.Fatalf("the settlement after the sweep left the latest version reading:\n%s\nwant the block saved with no state", version)
	}
	requireQuietVersionEvents(t, f.Database, swept.Key, sweptSeq, 1)
	if got := apitest.LiveTree(t, f.Documents, untouched.PrimaryArtifactID); got != untouchedText {
		t.Fatalf("the repair changed the untouched document:\n%s\nwant\n%s", got, untouchedText)
	}
	if got := versionHashes(t, f.Database, untouched.PrimaryArtifactID); !reflect.DeepEqual(got, untouchedVersions) {
		t.Fatalf("the untouched document's versions changed:\n%v\nwant\n%v", got, untouchedVersions)
	}
	if got := apitest.EventCount(t, f.Database, untouched.Key); got != untouchedEvents {
		t.Fatalf("the repair appended %d events to the untouched issue", got-untouchedEvents)
	}
}

func TestAnIntervalRepairSweepsOnlyTheDocumentsMarkedSinceItsLastPass(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	stale := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Marked before the bound", "Context\n")
	fresh := apitest.CreateInteractionIssue(t, f.Handler, "OTHER", "Marked after the bound", "Context\n")
	testserver.AwaitSettled(t, f.Database, stale.PrimaryArtifactID, fresh.PrimaryArtifactID)
	other := docs.New(docs.Deps{Store: f.Database, Identity: apitest.HeaderIdentity(f.Database), Settle: time.Hour, CloseMargin: apitest.PastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
	peers := map[string]*apitest.SyncedPeer{
		stale.PrimaryArtifactID: apitest.ConnectBrowserPeer(t, other, stale.PrimaryArtifactID),
		fresh.PrimaryArtifactID: apitest.ConnectBrowserPeer(t, other, fresh.PrimaryArtifactID),
	}
	for _, issue := range []string{stale.Key, fresh.Key} {
		if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
		}
	}
	block := `:::ask{#other-room urgency="low" multiple="false" state="resolved"}` + "\nWritten in the other room?\n:::\n"
	for _, peer := range peers {
		peer.AppendParagraph(t, block)
		peer.Barrier(t)
	}
	for document := range peers {
		apitest.AwaitOwedSettlement(t, f.Database, document)
		awaitLiveText(t, f.Handler, document, "#other-room")
	}
	if _, err := f.Database.Pool.Exec(context.Background(), `
		update doc_settlements_pending set marked_at = now() - interval '1 day' where artifact_id = $1
	`, stale.PrimaryArtifactID); err != nil {
		t.Fatalf("age the stale document's mark: %v", err)
	}
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: f.Deps})
	bound := time.Now().Add(-time.Hour)
	if _, _, _, err := api.ServerRepairIssueAsksForTest(s, context.Background(), &bound, nil); err != nil {
		t.Fatalf("bounded repair: %v", err)
	}
	testserver.AwaitSettled(t, f.Database, fresh.PrimaryArtifactID)
	requireLiveTree(t, f.Documents, fresh.PrimaryArtifactID, `#other-room urgency="low" multiple="false"}`)
	requireLiveTree(t, f.Documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false" state="resolved"`)

	testserver.RepairNow(t, f)
	testserver.AwaitSettled(t, f.Database, stale.PrimaryArtifactID)
	requireLiveTree(t, f.Documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false"}`)
}

func TestARepairOpensNoDocumentOfAClosedIssueThatOnlyOwesSettlements(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	issue, _, copied := decisionWithCopy(t, f.Handler, f.Documents)
	handled := testserver.HandledIssueWakes(t, f, issue.Key)
	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", issue.Key, closed.Code, closed.Body.String())
	}
	testserver.AwaitIssueWake(t, f, issue.Key, handled)
	documents := []string{issue.PrimaryArtifactID, copied}
	for _, document := range documents {
		apitest.AwaitOwedSettlement(t, f.Database, document)
		if err := f.Documents.Evict(context.Background(), document); err != nil {
			t.Fatalf("give up the room of %s: %v", document, err)
		}
	}
	writes := documentWrites(t, f.Database, documents...)

	if repair := testserver.RepairNow(t, f); repair != (issuekit.IssueAskRepair{}) {
		t.Fatalf("repair = %+v, want no ask withdrawn or restored", repair)
	}
	if rooms := f.Documents.ResidentRooms(); len(rooms) > 0 {
		t.Fatalf("the repair opened %v, want no document of an issue that only owes settlements", rooms)
	}
	if got := documentWrites(t, f.Database, documents...); !reflect.DeepEqual(got, writes) {
		t.Fatalf("the repair wrote the documents:\n%v\nwant\n%v", got, writes)
	}
}

type issueAskFailingDocs struct {
	docs.API
	failing string
	issues  map[string]string
	mu      sync.Mutex
	repairs map[string]int
}

func (d *issueAskFailingDocs) count(issueKey string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.repairs[issueKey]++
}

func (d *issueAskFailingDocs) ScheduleSettlement(document string) {
	d.count(d.issues[document])
	d.API.ScheduleSettlement(document)
}

func (d *issueAskFailingDocs) WriteIssueAskStates(ctx context.Context, issueKey string, asks []asks.Ask, actor model.Actor, late *docs.LateStates, copies docs.CopyWrite) error {
	d.count(issueKey)
	if issueKey == d.failing {
		return errors.New("the issue's documents cannot be written")
	}
	return d.API.WriteIssueAskStates(ctx, issueKey, asks, actor, late, copies)
}

func (d *issueAskFailingDocs) takeRepairs() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	repairs := d.repairs
	d.repairs = map[string]int{}
	return repairs
}

func TestARepairPassThatFailsOneIssueStillMovesTheWindowAndRetriesIt(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	failing := apitest.CreateInteractionIssue(t, f.Handler, "FAIL", "Fails every pass", apitest.CloseDecision)
	remarked := apitest.CreateInteractionIssue(t, f.Handler, "MARK", "Marked again", apitest.CloseDecision)
	untouched := apitest.CreateInteractionIssue(t, f.Handler, "LEFT", "Left as it is", apitest.CloseDecision)
	if err := f.Documents.SettleIssueDocuments(context.Background(), failing.Key); err != nil {
		t.Fatalf("open the decision of %s: %v", failing.Key, err)
	}
	closer := apitest.RepairActor("session-closer")
	closeWithoutWithdrawing(t, f, failing.Key, &closer, time.Now())
	documents := []string{remarked.PrimaryArtifactID, untouched.PrimaryArtifactID}
	for _, issue := range []string{remarked.Key, untouched.Key} {
		if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
		}
	}
	ctx := context.Background()
	for _, document := range documents {
		apitest.AwaitOwedSettlement(t, f.Database, document)
	}
	if _, err := f.Database.Pool.Exec(ctx, `
		update doc_settlements_pending set marked_at = now() - interval '1 day' where artifact_id = any($1::uuid[])
	`, documents); err != nil {
		t.Fatalf("age the documents' marks: %v", err)
	}
	wrapper := &issueAskFailingDocs{API: f.Documents, failing: failing.Key, repairs: map[string]int{},
		issues: map[string]string{remarked.PrimaryArtifactID: remarked.Key, untouched.PrimaryArtifactID: untouched.Key}}
	deps := f.Deps
	deps.Docs = wrapper
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})

	markedSince, retry := api.ServerRepairIssueAsksOnTickForTest(s, ctx, nil, nil)
	if markedSince == nil {
		t.Fatal("the pass that failed one issue left the window unbounded")
	}
	if !reflect.DeepEqual(retry, []string{failing.Key}) {
		t.Fatalf("the first pass carries %v, want the failed issue %s alone", retry, failing.Key)
	}
	if got, want := wrapper.takeRepairs(), map[string]int{failing.Key: 1, remarked.Key: 1, untouched.Key: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the first pass repaired the issues %v times, want %v", got, want)
	}
	if _, err := f.Database.Pool.Exec(ctx, `update doc_settlements_pending set marked_at = now() where artifact_id = $1`, remarked.PrimaryArtifactID); err != nil {
		t.Fatalf("mark the remarked document again: %v", err)
	}

	next, retry := api.ServerRepairIssueAsksOnTickForTest(s, ctx, markedSince, retry)
	if got, want := wrapper.takeRepairs(), map[string]int{failing.Key: 1, remarked.Key: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the second pass repaired the issues %v times, want %v: the failed issue again and the document marked since", got, want)
	}
	if next == nil || !next.After(*markedSince) {
		t.Fatalf("the second pass moved the window from %v to %v, want it later", *markedSince, next)
	}
	if !reflect.DeepEqual(retry, []string{failing.Key}) {
		t.Fatalf("the second pass carries %v, want the failed issue %s alone", retry, failing.Key)
	}
}

func awaitLiveText(t *testing.T, handler http.Handler, document, part string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("document %s's live text to hold %q (its live text)", document, part), func() (string, bool) {
		live, _ := testserver.DocumentTexts(t, handler, document)
		return live, strings.Contains(live, part)
	})
}
