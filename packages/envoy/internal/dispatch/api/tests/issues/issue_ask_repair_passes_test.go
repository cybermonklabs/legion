//go:build testhooks

package issues_test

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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
	apitest.RegisterTwoBuilds(t, f.Database)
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
	block := `:::ask{#other-room urgency="low" multiple="false"}` + "\nWritten in the other room?\n:::\n"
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
	apitest.RequireLiveText(t, f.Handler, swept.PrimaryArtifactID, `#other-room urgency="low" multiple="false"`)
	untouchedText, _ := testserver.DocumentTexts(t, f.Handler, untouched.PrimaryArtifactID)
	untouchedVersions := versionHashes(t, f.Database, untouched.PrimaryArtifactID)
	sweptSeq := apitest.LatestIssueSeq(t, f.Database, swept.Key)
	untouchedEvents := apitest.EventCount(t, f.Database, untouched.Key)

	repair := testserver.RepairNow(t, f)
	if repair.Swept != 1 || repair.Withdrawn != 0 || repair.Restored != 0 {
		t.Fatalf("repair = %+v, want one block swept", repair)
	}
	apitest.RequireLiveText(t, f.Handler, swept.PrimaryArtifactID, `#other-room state="resolved"`)
	testserver.AwaitSettled(t, f.Database, swept.PrimaryArtifactID)
	if id := apitest.FindBlockAsk(t, f.Handler, swept.Key, swept.PrimaryArtifactID, "other-room"); id != "" {
		t.Fatalf("the other room's block is ask %s on a closed issue", id)
	}
	if _, version := testserver.DocumentTexts(t, f.Handler, swept.PrimaryArtifactID); !strings.Contains(version, `#other-room urgency="low" multiple="false" state="resolved"`) {
		t.Fatalf("the settlement after the sweep left the latest version reading:\n%s\nwant the block saved resolved", version)
	}
	requireQuietVersionEvents(t, f.Database, swept.Key, sweptSeq, 1)
	if got, _ := testserver.DocumentTexts(t, f.Handler, untouched.PrimaryArtifactID); got != untouchedText {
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
	apitest.RegisterTwoBuilds(t, f.Database)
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
	block := `:::ask{#other-room urgency="low" multiple="false"}` + "\nWritten in the other room?\n:::\n"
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
	repair, _, _, err := api.ServerRepairIssueAsksForTest(s, context.Background(), &bound, nil)
	if err != nil {
		t.Fatalf("bounded repair: %v", err)
	}
	if repair.Swept != 1 {
		t.Fatalf("bounded repair = %+v, want the fresh document's block alone swept", repair)
	}
	requireLiveTree(t, f.Documents, fresh.PrimaryArtifactID, `#other-room urgency="low" multiple="false" state="resolved"`)
	requireLiveTree(t, f.Documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false"}`)
	apitest.RequireLiveText(t, f.Handler, stale.PrimaryArtifactID, `#other-room state="resolved"`)

	if repair := testserver.RepairNow(t, f); repair.Swept != 1 {
		t.Fatalf("full repair = %+v, want the stale document's block swept", repair)
	}
	requireLiveTree(t, f.Documents, stale.PrimaryArtifactID, `#other-room urgency="low" multiple="false" state="resolved"`)
}

type issueAskFailingDocs struct {
	docs.API
	failing string
	mu      sync.Mutex
	writes  map[string]int
}

func (d *issueAskFailingDocs) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]docs.BlockRef, error) {
	d.mu.Lock()
	d.writes[issueKey]++
	d.mu.Unlock()
	if issueKey == d.failing {
		return nil, errors.New("the issue's documents cannot be written")
	}
	return d.API.WriteIssueAskStates(ctx, issueKey, asks, actor, markUnindexed)
}

func (d *issueAskFailingDocs) takeWrites() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	writes := d.writes
	d.writes = map[string]int{}
	return writes
}

func TestARepairPassThatFailsOneIssueStillMovesTheWindowAndRetriesIt(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	apitest.RegisterTwoBuilds(t, f.Database)
	failing := apitest.CreateInteractionIssue(t, f.Handler, "FAIL", "Fails every pass", apitest.CloseDecision)
	remarked := apitest.CreateInteractionIssue(t, f.Handler, "MARK", "Marked again", apitest.CloseDecision)
	untouched := apitest.CreateInteractionIssue(t, f.Handler, "LEFT", "Left as it is", apitest.CloseDecision)
	documents := []string{failing.PrimaryArtifactID, remarked.PrimaryArtifactID, untouched.PrimaryArtifactID}
	for _, issue := range []string{failing.Key, remarked.Key, untouched.Key} {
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
	wrapper := &issueAskFailingDocs{API: f.Documents, failing: failing.Key, writes: map[string]int{}}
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
	if got, want := wrapper.takeWrites(), map[string]int{failing.Key: 1, remarked.Key: 1, untouched.Key: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the first pass wrote the issues' documents %v times, want %v", got, want)
	}
	if _, err := f.Database.Pool.Exec(ctx, `update doc_settlements_pending set marked_at = now() where artifact_id = $1`, remarked.PrimaryArtifactID); err != nil {
		t.Fatalf("mark the remarked document again: %v", err)
	}

	next, retry := api.ServerRepairIssueAsksOnTickForTest(s, ctx, markedSince, retry)
	if got, want := wrapper.takeWrites(), map[string]int{failing.Key: 1, remarked.Key: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the second pass wrote the issues' documents %v times, want %v: the failed issue again and the document marked since", got, want)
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
