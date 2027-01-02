//go:build testhooks

package closes_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func newRepairFixtureOn(t *testing.T, settle time.Duration, tracer pgx.QueryTracer) testserver.RepairFixture {
	t.Helper()
	return testserver.NewRepairFixtureWith(t, settle, tracer, "", nil)
}

func closeWithoutWithdrawing(t *testing.T, f testserver.RepairFixture, issue string, actor *model.Actor, closedAt time.Time) {
	t.Helper()
	handled := testserver.HandledIssueWakes(t, f, issue)
	ctx := poolguard.WithTransactionTracking(context.Background())
	if _, err := f.Database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = $2, updated_at = now() where key = $1`, issue, closedAt); err != nil {
		t.Fatalf("close %s: %v", issue, err)
	}
	if actor != nil {
		testserver.AppendIssueEvent(t, f, issue, "issue.closed", "done", *actor)
	}
	testserver.SignalIssueChange(t, f, issue)
	testserver.AwaitIssueWake(t, f, issue, handled)
}

func closeIssueUnheard(t *testing.T, f testserver.RepairFixture, issue string) {
	t.Helper()
	closed, err := f.Database.Pool.Exec(poolguard.WithTransactionTracking(context.Background()),
		`update issues set status = 'done', closed_at = now(), updated_at = now() where key = $1`, issue)
	if err != nil || closed.RowsAffected() != 1 {
		t.Fatalf("close %s: %v (%d rows)", issue, err, closed.RowsAffected())
	}
}

func TestTheIssueWakeWaitNeedsEachWakeHandledAndNoRoomGone(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed before its room loads", apitest.CloseDecision)
	document := issue.PrimaryArtifactID
	if err := f.Documents.Evict(context.Background(), document); err != nil {
		t.Fatalf("evict the spec: %v", err)
	}
	closeIssueUnheard(t, f, issue.Key)
	if !apitest.DocumentOwesSettlement(t, f.Database, document) {
		t.Fatal("the spec owes no settlement after the close, so settling the issue's documents loads no room")
	}
	if err := f.Documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	if rooms := f.Documents.ResidentRooms(); !slices.Contains(rooms, document) {
		t.Fatalf("the settlement of the closed issue left the rooms %v, want the spec's %s among them", rooms, document)
	}
	for _, wake := range []string{"first", "repeated"} {
		before := testserver.HandledIssueWakes(t, f, issue.Key)
		if handled, every := testserver.IssueWakeHandledSince(t, f, before); every {
			t.Fatalf("the wait for the %s wake ends before it is sent: counts %v past %v", wake, handled, before)
		}
		testserver.SignalIssueChange(t, f, issue.Key)
		testserver.AwaitIssueWake(t, f, issue.Key, before)
		if rooms := f.Documents.ResidentRooms(); !slices.Contains(rooms, document) {
			t.Fatalf("the %s wake left the rooms %v, want the spec's %s among them", wake, rooms, document)
		}
	}
}

func issueAskRepairLeases(t *testing.T, database *store.Store) duty.Leases {
	t.Helper()
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("issue ask repair")
	if err != nil {
		t.Fatal(err)
	}
	return leases
}

func TestTheIssueAskRepairRunsItsFirstLeasedPassWhenItsLoopStarts(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed by an older release", "Context")
	ask := apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
	closer := apitest.RepairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	leases := issueAskRepairLeases(t, f.Database)
	hold, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(ctx, `select id from asks where id = $1 for no key update`, ask); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		usecases.RunIssueAskRepair(ctx, f.Deps, leases, time.Minute, 0)
	}()
	testwait.Eventually(t, "the first pass to take the issue ask repair lease", func() bool {
		held, err := duty.LeaseHeld(ctx, f.Database.Pool, usecases.IssueAskRepairLease)
		if err != nil {
			t.Fatal(err)
		}
		return held
	})
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the first leased pass to withdraw the ask", func() bool {
		return testserver.ReadBlockAsk(t, f.Handler, ask).State == "resolved"
	})
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, closer)
	cancel()
	testwait.Receive(t, "the issue ask repair loop to stop", stopped)
}

func TestTheIssueAskRepairLoopReturnsOnceItsHeldTreeStoreEnded(t *testing.T) {
	t.Parallel()
	const repairing = "issue-ask-repair-loop"
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed by an older release", "Context")
	ask := apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
	closer := apitest.RepairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	deps := f.Deps
	deps.Store = storetest.Reopened(t, f.Database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = repairing
	})
	leases := issueAskRepairLeases(t, f.Database)
	holder := apitest.LockedTable(t, f.Database, "text_trees")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		usecases.RunIssueAskRepair(ctx, deps, leases, time.Minute, 0)
	}()
	testwait.Until(t, "the first pass to commit the ask's withdrawal (the ask's resolved rows)", func() (int64, bool) {
		resolved := apitest.CountRows(t, f.Database, `select count(*) from asks where id = $1 and state = 'resolved'`, ask)
		return resolved, resolved == 1
	})
	testwait.Until(t, "the repair's tree store to queue behind the test's lock of text_trees (the repair's backends queued)", func() (int, bool) {
		queued, err := storetest.LockWaitersFrom(t.Context(), holder, repairing)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued > 0
	})
	cancel()
	testwait.Quiet(t, "the issue ask repair loop's return", stopped, apitest.HeldTreeStoreQuiet,
		"the loop's context has ended after its pass committed the withdrawal, its tree store waits on the test's lock of text_trees, and no state shows a return that the store's end did not precede")
	apitest.ReleaseLock(t, holder)
	testwait.Receive(t, "the issue ask repair loop to return once its tree store ended", stopped)
	reason := "Withdrawn by the close of " + issue.Key + "."
	if _, held := apitest.TableTreeIn(t, f.Database, pmdoc.DisplayLatest, reason); !held {
		t.Fatalf("the loop returned with no display tree of the withdrawal's reason %q stored, want its tree store ended before it returned", reason)
	}
}

func TestRepairWithdrawsTheOpenAsksOfAnIssueClosedWithoutWithdrawing(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed by an older release", apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	blockAsk := apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	plainAsk := apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
	approvalAsk := apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID).ID
	asks := []string{plainAsk, blockAsk, approvalAsk}
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)

	earlier := model.Actor{Kind: "user", ID: "bob"}
	closeWithoutWithdrawing(t, f, issue.Key, &earlier, time.Now().Add(-2*time.Hour))
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "todo", earlier)
	closer := apitest.RepairActor("session-latest-closer")
	closedAt := time.Now().Add(-time.Hour).UTC()
	closeWithoutWithdrawing(t, f, issue.Key, &closer, closedAt)
	for _, ask := range asks {
		if got := testserver.ReadBlockAsk(t, f.Handler, ask); got.State != "open" {
			t.Fatalf("seeded ask %s = %s, want open on the closed issue", ask, got.State)
		}
	}
	apitest.RequireLiveText(t, f.Handler, issue.PrimaryArtifactID, `#close-decision state="open"`)

	started := time.Now()
	repair := testserver.RepairNow(t, f)
	finished := time.Now()
	if repair.Withdrawn != len(asks) || repair.Restored != 0 {
		t.Fatalf("repair = %+v, want %d withdrawn and none restored", repair, len(asks))
	}
	for _, ask := range asks {
		testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, closer)
		at := testserver.ReadBlockAsk(t, f.Handler, ask).Resolution.At
		if at.Before(started.Add(-time.Second)) || at.After(finished.Add(time.Second)) || !at.After(closedAt) {
			t.Fatalf("ask %s withdrawn at %s, want when the repair ran (%s - %s), not at the close %s", ask, at, started, finished, closedAt)
		}
		if count := apitest.AskEventCount(t, f.Database, ask, "ask.resolved"); count != 1 {
			t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
		}
		if actor := apitest.LatestAskEventActor(t, f.Database, ask, "ask.resolved"); !reflect.DeepEqual(actor, closer) {
			t.Fatalf("ask %s withdrawal event by %#v, want the closer %#v", ask, actor, closer)
		}
	}
	if detail := apitest.ReadIssueDetail(t, f.Handler, issue.Key); len(detail.OpenAsks) != 0 {
		t.Fatalf("open asks after the repair = %d, want none", len(detail.OpenAsks))
	}
	if approval := apitest.ReadApproval(t, f.Handler, issue.PrimaryArtifactID).Approval; approval != nil && approval.State == "awaiting" {
		t.Fatalf("the spec's approval = %#v, want no request awaiting", approval)
	}
	apitest.RequireLiveText(t, f.Handler, issue.PrimaryArtifactID, `#close-decision state="resolved"`)

	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	rows := apitest.AskRowTexts(t, f.Database, asks...)
	events := apitest.EventCount(t, f.Database, issue.Key)
	live, _ := testserver.DocumentTexts(t, f.Handler, issue.PrimaryArtifactID)
	if again := testserver.RepairNow(t, f); again.Changed() {
		t.Fatalf("second repair = %+v, want nothing changed", again)
	}
	if got := apitest.EventCount(t, f.Database, issue.Key); got != events {
		t.Fatalf("the second repair appended %d events", got-events)
	}
	if got := apitest.AskRowTexts(t, f.Database, asks...); !reflect.DeepEqual(got, rows) {
		t.Fatalf("the second repair changed the asks:\n%v\nwant\n%v", got, rows)
	}
	if got, _ := testserver.DocumentTexts(t, f.Handler, issue.PrimaryArtifactID); got != live {
		t.Fatalf("the second repair changed the document:\n%s\nwant\n%s", got, live)
	}

	reopened := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if got, want := apitest.OpenAskIDs(apitest.ReadIssueDetail(t, f.Handler, issue.Key)), apitest.Sorted(asks); !reflect.DeepEqual(got, want) {
		t.Fatalf("open asks after the reopen = %v, want the repaired %v", got, want)
	}
	for _, ask := range asks {
		if actor := apitest.LatestAskEventActor(t, f.Database, ask, "ask.opened"); actor.Kind != "user" || actor.ID != "alice" {
			t.Fatalf("restoration of %s credited to %#v, want the reopener", ask, actor)
		}
	}
	apitest.RequireLiveText(t, f.Handler, issue.PrimaryArtifactID, `#close-decision state="open"`)
}

func TestTwoRepairsAtOnceWithdrawEachAskOnce(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Repaired twice at once", apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?"),
		apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which owner?"),
	}
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	closer := apitest.RepairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))

	start := make(chan struct{})
	var wait sync.WaitGroup
	repairs := make([]issuekit.IssueAskRepair, 2)
	failures := make([]error, 2)
	for index := range repairs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			repairs[index], failures[index] = testserver.RepairIssueAsks(context.Background(), f.Deps, nil)
		}()
	}
	close(start)
	wait.Wait()
	for index, err := range failures {
		if err != nil {
			t.Fatalf("repair %d: %v", index, err)
		}
	}
	if withdrawn := repairs[0].Withdrawn + repairs[1].Withdrawn; withdrawn != len(asks) {
		t.Fatalf("repairs = %+v, want %d withdrawn between them", repairs, len(asks))
	}
	for _, ask := range asks {
		testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, closer)
		if count := apitest.AskEventCount(t, f.Database, ask, "ask.resolved"); count != 1 {
			t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
		}
	}
}

func TestARepairOfAnIssuesAsksWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Repaired while it is busy", "A spec.\n")
	ask := apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	closer := apitest.RepairActor("session-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	published, unsubscribe := f.Deps.Events.Subscribe()
	defer unsubscribe()
	storetest.RequireWaitWithoutConnection(t, f.Database, store.IssueOwner(issue.Key), "the repair", func(ctx context.Context) error {
		repair, err := testserver.RepairIssueAsks(ctx, f.Deps, nil)
		if err == nil && repair.Withdrawn != 1 {
			err = fmt.Errorf("the repair answered %+v, want one ask withdrawn", repair)
		}
		return err
	})
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, closer)
	if count := apitest.AskEventCount(t, f.Database, ask, "ask.resolved"); count != 1 {
		t.Errorf("the ask has %d ask.resolved events, want 1", count)
	}
	resolved := 0
	for len(published) > 0 {
		if event := <-published; event.Type == "ask.resolved" {
			resolved++
		}
	}
	if resolved != 1 {
		t.Errorf("the broker's subscriber got %d ask.resolved events, want 1", resolved)
	}
}

func TestAPassOfTheRepairLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	closer := apitest.RepairActor("session-closer")
	issues := make([]string, 3)
	for index, project := range []string{"BUSYA", "BUSYB", "FREE"} {
		issue := apitest.CreateInteractionIssue(t, f.Handler, project, "Repaired after two busy ones", "A spec.\n")
		apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
		testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
		closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
		issues[index] = issue.Key
	}
	storetest.RequireOneTimeToGiveWay(t, f.Database, store.IssueOwner(issues[0]), store.IssueOwner(issues[1]), func(ctx context.Context) error {
		repair, err := testserver.RepairIssueAsks(ctx, f.Deps, nil)
		if err == nil && repair.Withdrawn != len(issues) {
			err = fmt.Errorf("the repair answered %+v, want %d asks withdrawn", repair, len(issues))
		}
		return err
	})
}

func TestRepairSkipsAClosedIssueWithNoClosingEvent(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	logs, logger := apitest.ServerLog()
	f.Deps.Logger = logger
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed with no event", "Context\n")
	ask := apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	closeWithoutWithdrawing(t, f, issue.Key, nil, time.Now().Add(-time.Hour))
	rows := apitest.AskRowTexts(t, f.Database, ask)
	events := apitest.EventCount(t, f.Database, issue.Key)

	if repair := testserver.RepairNow(t, f); repair.Changed() {
		t.Fatalf("repair = %+v, want nothing changed", repair)
	}
	if got := apitest.AskRowTexts(t, f.Database, ask); !reflect.DeepEqual(got, rows) {
		t.Fatalf("the repair changed the ask:\n%v\nwant\n%v", got, rows)
	}
	if got := apitest.EventCount(t, f.Database, issue.Key); got != events {
		t.Fatalf("the repair appended %d events", got-events)
	}
	if logged := logs.String(); !strings.Contains(logged, "no issue.closed event") || !strings.Contains(logged, "issue="+issue.Key) {
		t.Fatalf("the repair logged:\n%s\nwant the skipped issue %s", logged, issue.Key)
	}
}

func TestARepairThatChangesNothingAppendsNoUpdateAndMarksNoDocument(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	closed := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed by this release", apitest.CloseDecision)
	older := apitest.CreateInteractionIssue(t, f.Handler, "OTHER", "Closed by an older release", "Context\n")
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+closed.Key, map[string]string{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed.Key, response.Code, response.Body.String())
	}
	apitest.RequireLiveText(t, f.Handler, closed.PrimaryArtifactID, `#close-decision state="resolved"`)
	plainAsk := apitest.CreateSessionAsk(t, f.Handler, older.Key, "Which region?")
	peer := apitest.ConnectBrowserPeer(t, f.Documents, older.PrimaryArtifactID)
	stored := apitest.StoredUpdateCount(t, f.Database, older.PrimaryArtifactID)
	peer.AppendParagraph(t, `:::ask{#browser-decision urgency="low" multiple="false" state="resolved"}`+"\nWritten in a browser?\n:::\n")
	peer.Barrier(t)
	awaitLiveText(t, f.Handler, older.PrimaryArtifactID, "#browser-decision")
	apitest.AwaitStoredUpdates(t, f.Database, older.PrimaryArtifactID, stored+1)
	if err := f.Documents.Evict(context.Background(), older.PrimaryArtifactID); err != nil {
		t.Fatalf("give up the room that the browser is in: %v", err)
	}
	peer.AwaitLetGo(t)
	awaitLiveText(t, f.Handler, older.PrimaryArtifactID, "#browser-decision")
	if id := apitest.FindBlockAsk(t, f.Handler, older.Key, older.PrimaryArtifactID, "browser-decision"); id != "" {
		t.Fatalf("the browser's block is ask %s, want it unindexed", id)
	}
	closer := apitest.RepairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, older.Key, &closer, time.Now().Add(-time.Hour))
	w := storedWriter{database: f.Database, documents: f.Documents, issue: closed.Key}
	w.settle(t, closed.PrimaryArtifactID)
	w.addParagraph(t, closed.PrimaryArtifactID)
	documents := []string{closed.PrimaryArtifactID, older.PrimaryArtifactID}
	for _, document := range documents {
		apitest.AwaitOwedSettlement(t, f.Database, document)
	}

	withdrawing := documentWrites(t, f.Database, documents...)
	if first := testserver.RepairNow(t, f); first != (issuekit.IssueAskRepair{Withdrawn: 1}) {
		t.Fatalf("first repair = %+v, want the plain ask withdrawn", first)
	}
	testserver.RequireWithdrawn(t, f.Handler, older.Key, plainAsk, closer)
	if got := documentWrites(t, f.Database, documents...); !reflect.DeepEqual(got, withdrawing) {
		t.Fatalf("the withdrawal wrote the documents:\n%v\nwant\n%v", got, withdrawing)
	}

	bound := time.Now().Add(-usecases.IssueAskRepairInterval)
	for _, pass := range []struct {
		name        string
		markedSince *time.Time
	}{
		{name: "a second full pass", markedSince: nil},
		{name: "an interval pass bounded one interval back", markedSince: &bound},
	} {
		writes := documentWrites(t, f.Database, documents...)
		events := apitest.EventCount(t, f.Database, closed.Key) + apitest.EventCount(t, f.Database, older.Key)
		repair, err := testserver.RepairIssueAsks(context.Background(), f.Deps, pass.markedSince)
		if err != nil {
			t.Fatalf("%s: %v", pass.name, err)
		}
		if repair != (issuekit.IssueAskRepair{}) {
			t.Fatalf("%s = %+v, want nothing changed", pass.name, repair)
		}
		if got := documentWrites(t, f.Database, documents...); !reflect.DeepEqual(got, writes) {
			t.Fatalf("%s wrote the documents:\n%v\nwant\n%v", pass.name, got, writes)
		}
		if got := apitest.EventCount(t, f.Database, closed.Key) + apitest.EventCount(t, f.Database, older.Key); got != events {
			t.Fatalf("%s appended %d events", pass.name, got-events)
		}
	}
}

type unreadableReopenDocs struct {
	docs.API
	issue   string
	refusal error
}

func (d *unreadableReopenDocs) ClosedIssueVersions(ctx context.Context, issue string, restored []model.AskApprovalDocument) ([]docs.ClosedIssueVersion, error) {
	if issue == d.issue {
		return nil, d.refusal
	}
	return d.API.ClosedIssueVersions(ctx, issue, restored)
}

func unreadableRepairFixture(t *testing.T, address string) (testserver.RepairFixture, string) {
	t.Helper()
	f := newRepairFixtureSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "PRIV", "Repair an unreadable document", "Before.\n")
	apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?")
	apitest.RequireTaken(t, "close the issue", patchRoute.send(t, f.Handler, issue.Key, "done"), http.StatusOK)
	testserver.CorruptDocument(t, f.Database, f.Deps, issue.PrimaryArtifactID, func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			callout := crdt.NewYXmlElement("callout")
			fragment.InsertElement(transaction, len(fragment.Children()), callout)
			callout.SetAttributeValue(transaction, pmdoc.BlockIDAttr, "repair-private-value")
			callout.SetAttributeValue(transaction, "kind", address)
			callout.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
			return nil
		})
	})
	_, refusal := f.Documents.Text(context.Background(), issue.PrimaryArtifactID)
	if refusal == nil || !strings.Contains(refusal.Error(), address) {
		t.Fatalf("read the unreadable document = %v, want a refusal that quotes its text", refusal)
	}
	f.Deps.Docs = &unreadableReopenDocs{API: f.Deps.Docs, issue: issue.Key, refusal: refusal}
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "todo", model.Actor{Kind: "user", ID: "alice"})
	return f, issue.Key
}

type expireRepairOnFailure struct {
	*logtest.Recorder
	clock *clocktest.Fake
	issue string
}

func (h *expireRepairOnFailure) Handle(ctx context.Context, record slog.Record) error {
	if err := h.Recorder.Handle(ctx, record); err != nil {
		return err
	}
	if record.Message == "dispatch: repair the asks of an issue" {
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key == "issue" && attribute.Value.String() == h.issue {
				h.clock.Advance(usecases.IssueAskRepairTimeoutForTest)
			}
			return true
		})
	}
	return nil
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestAnAskRepairDeadlineKeepsItsRefusalAndDeadlineInTheLog(t *testing.T) {
	const address = "person-7@example.com"
	f, unreadable := unreadableRepairFixture(t, address)
	next := apitest.CreateInteractionIssue(t, f.Handler, "ZZZZ", "Not reached before the deadline", "Before.\n")
	nextAsk := apitest.CreateSessionAsk(t, f.Handler, next.Key, "Should this remain open?")
	closer := model.Actor{Kind: "user", ID: "alice"}
	closeWithoutWithdrawing(t, f, next.Key, &closer, time.Now().Add(-time.Hour))
	fake := clocktest.New(time.Now())
	recorded := &logtest.Recorder{}
	logtest.SetDefault(t, &expireRepairOnFailure{Recorder: recorded, clock: fake, issue: unreadable})
	deps := f.Deps
	deps.Clock = fake
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})
	since, retry := api.ServerRepairIssueAsksOnTickForTest(served, context.Background(), nil, nil)
	if since == nil || !slices.Equal(retry, []string{unreadable, next.Key}) {
		t.Fatalf("the expired pass returned since=%v retry=%v, want the refused and unvisited issues", since, retry)
	}
	var joined slog.Value
	count := 0
	for _, record := range recorded.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("repair message contains document text: %q", record.Message)
		}
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("repair field %s contains document text: %s", attribute.Key, attribute.Value)
			}
			if record.Message == "dispatch: repair the asks of closed and reopened issues" && attribute.Key == "error" {
				joined = attribute.Value
				count++
			}
			return true
		})
	}
	if count != 1 {
		t.Fatalf("logged %d joined repair errors, want one", count)
	}
	fields := map[string]string{}
	if joined.Kind() == slog.KindGroup {
		for _, attribute := range joined.Group() {
			fields[attribute.Key] = attribute.Value.String()
		}
	} else {
		fields["refusal"] = joined.String()
	}
	if got := fields["refusal"]; got != pmdoc.ErrUnknownElement.Error() {
		t.Errorf("joined repair log omits document refusal: %s", joined)
	}
	if !strings.Contains(fields["sentinel"], context.DeadlineExceeded.Error()) {
		t.Errorf("joined repair log omits pass deadline: %s", joined)
	}
	if ask := testserver.ReadBlockAsk(t, f.Handler, nextAsk); ask.State != "open" {
		t.Fatalf("the unvisited ask is %s, want open", ask.State)
	}
}

func TestTheBlockIndexAfterTheBootRepairIndexesAClosedIssuesDocument(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Closed by an older release", apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	ask := apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	closer := apitest.RepairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now().Add(-time.Hour))
	apitest.RequireLiveText(t, f.Handler, issue.PrimaryArtifactID, `#close-decision state="open"`)

	ctx := context.Background()
	if _, err := f.Database.Pool.Exec(ctx, `
		delete from block_refs;
		delete from document_block_texts;
		delete from document_indexed_versions;
		delete from document_blocks;
		insert into document_block_versions (artifact_id) select id from artifacts where kind = 'doc'
		on conflict (artifact_id) do update set version = null;
	`); err != nil {
		t.Fatalf("mark every document owed a block index: %v", err)
	}
	latest := apitest.LatestVersion(t, f.Database, issue.PrimaryArtifactID).Number

	markedSince := time.Now().Add(-usecases.IssueAskRepairInterval)
	repair, err := testserver.RepairIssueAsks(ctx, f.Deps, &markedSince)
	if err != nil {
		t.Fatalf("boot repair: %v", err)
	}
	if repair.Withdrawn != 1 {
		t.Fatalf("boot repair = %+v, want the ask block's ask withdrawn", repair)
	}
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, closer)
	apitest.RequireLiveText(t, f.Handler, issue.PrimaryArtifactID, `#close-decision state="resolved"`)

	leases := storetest.Leases(t, f.Database.Pool)
	loopCtx, stopLoop := context.WithCancel(ctx)
	wake := make(chan struct{}, 1)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		f.Documents.RunBlockIndexReconciliationOnWake(loopCtx, leases, wake)
	}()
	defer func() {
		stopLoop()
		<-loopDone
	}()
	testwait.UntilPolling(t, 20*time.Millisecond, "the block-index loop to index the closed issue's document, with no document owed (its indexed version and the count owed)", func() (string, bool) {
		core.SignalForTest(wake)
		var indexed *int
		var owed int
		if err := f.Database.Pool.QueryRow(ctx, `
			select (select version from document_block_versions where artifact_id = $1),
			       (select count(*) from document_block_versions where version is null)
		`, issue.PrimaryArtifactID).Scan(&indexed, &owed); err != nil {
			t.Fatalf("read the block index: %v", err)
		}
		if indexed == nil {
			return fmt.Sprintf("not indexed, %d owed", owed), false
		}
		return fmt.Sprintf("indexed at %d, %d owed", *indexed, owed), owed == 0
	})
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	if got := apitest.LatestVersion(t, f.Database, issue.PrimaryArtifactID).Number; got != latest {
		t.Fatalf("the document's latest version is %d, want %d, the one from before the repair: a withdrawal saves none", got, latest)
	}
	apitest.RequireIndexedAt(t, f.Database, issue.PrimaryArtifactID, latest)
	if _, version := testserver.DocumentTexts(t, f.Handler, issue.PrimaryArtifactID); !strings.Contains(version, `#close-decision urgency="med" multiple="false"}`) {
		t.Fatalf("version %d reads:\n%s\nwant the withdrawn decision's block with no state", latest, version)
	}
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, closer)
	if count := apitest.AskEventCount(t, f.Database, ask, "ask.resolved"); count != 1 {
		t.Fatalf("ask %s has %d ask.resolved events after the settlement, want the repair's one", ask, count)
	}

	_, blocks, err := f.Documents.TextWithBlocks(ctx, issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read the document's blocks: %v", err)
	}
	if len(blocks) == 0 {
		t.Fatal("the document has no blocks")
	}
	for _, block := range blocks {
		reference := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(block.ID)
		ref, ok := text.ParseRef(reference, apitest.TestOrigins)
		if !ok {
			t.Fatalf("%s is no reference", reference)
		}
		node, found, err := refs.Node(ctx, f.Database.Pool, model.ServerReader, "block", text.TargetID(ref), true)
		if err != nil || !found || node.BlockID != block.ID {
			t.Fatalf("%s resolves to %#v, found %v (%v), want block %s", reference, node, found, err, block.ID)
		}
	}
}

func documentWrites(t *testing.T, database *store.Store, documents ...string) map[string]string {
	t.Helper()
	writes := make(map[string]string, len(documents))
	for _, document := range documents {
		var updates int
		var marked string
		if err := database.Pool.QueryRow(context.Background(), `
			select
				(select count(*) from doc_updates where artifact_id = $1),
				coalesce((select marked_at::text from doc_settlements_pending where artifact_id = $1), 'none')
		`, document).Scan(&updates, &marked); err != nil {
			t.Fatalf("read the writes of document %s: %v", document, err)
		}
		writes[document] = fmt.Sprintf("updates=%d marked_at=%s", updates, marked)
	}
	return writes
}

func TestRepairRestoresTheWithdrawnAsksOfAnIssueReopenedWithoutRestoring(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Reopened by an older release", apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{
		apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision"),
		apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?"),
	}
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	handled := testserver.HandledIssueWakes(t, f, issue.Key)
	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	testserver.AwaitIssueWake(t, f, issue.Key, handled)
	for _, ask := range asks {
		testserver.RequireWithdrawn(t, f.Handler, issue.Key, ask, model.Actor{Kind: "user", ID: "alice", Proven: true})
	}
	if err := f.Documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	reopener := apitest.RepairActor("session-reopener")
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "in_progress", reopener)
	testserver.AppendIssueEvent(t, f, issue.Key, "issue.updated", "in_progress", model.Actor{Kind: "user", ID: "bob"})
	opened := map[string]int{}
	for _, ask := range asks {
		opened[ask] = apitest.AskEventCount(t, f.Database, ask, "ask.opened")
	}

	repair := testserver.RepairNow(t, f)
	if repair.Restored != len(asks) || repair.Withdrawn != 0 {
		t.Fatalf("repair = %+v, want %d restored and none withdrawn", repair, len(asks))
	}
	for _, ask := range asks {
		if got := testserver.ReadBlockAsk(t, f.Handler, ask); got.State != "open" || got.Resolution != nil || got.Answer != nil {
			t.Fatalf("restored ask %s = %s %#v, want open with no record", ask, got.State, got.Resolution)
		}
		if count := apitest.AskEventCount(t, f.Database, ask, "ask.opened"); count != opened[ask]+1 {
			t.Fatalf("ask %s has %d ask.opened events, want %d", ask, count, opened[ask]+1)
		}
		if actor := apitest.LatestAskEventActor(t, f.Database, ask, "ask.opened"); !reflect.DeepEqual(actor, reopener) {
			t.Fatalf("restoration of %s credited to %#v, want the reopener %#v", ask, actor, reopener)
		}
	}
	if got, want := apitest.OpenAskIDs(apitest.ReadIssueDetail(t, f.Handler, issue.Key)), apitest.Sorted(asks); !reflect.DeepEqual(got, want) {
		t.Fatalf("open asks after the repair = %v, want %v", got, want)
	}
	apitest.RequireLiveText(t, f.Handler, issue.PrimaryArtifactID, `#close-decision state="open"`)

	if err := f.Documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	events := apitest.EventCount(t, f.Database, issue.Key)
	if again := testserver.RepairNow(t, f); again.Changed() {
		t.Fatalf("second repair = %+v, want nothing changed", again)
	}
	if got := apitest.EventCount(t, f.Database, issue.Key); got != events {
		t.Fatalf("the second repair appended %d events", got-events)
	}
}

// An issue that an older build reopened without its asks can get a newer request for a document
// before the repair runs. The repair opens the older request again as it was. The newer one is the
// document's request, so the older one follows no version of it and tells nobody of one.
func TestRepairRestoresAnOlderRequestBesideANewerOneAsItWas(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Two requests", "A spec")
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	older := apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID).ID
	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := f.Documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the closed issue's documents: %v", err)
	}
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "in_progress", apitest.RepairActor("session-reopener"))
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+issue.Key, "spec.md", "# Revised\n\nTwo.\n")
	testserver.AwaitSettled(t, f.Database, issue.PrimaryArtifactID)
	newer := apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID).ID
	if newer == older {
		t.Fatalf("the second request handed %s back, want a request of its own beside the closed one", older)
	}

	if repair := testserver.RepairNow(t, f); repair.Restored != 1 || repair.LeftResolved != 0 {
		t.Fatalf("repair = %+v, want one request restored", repair)
	}

	for ask, version := range map[string]int{older: 1, newer: 2} {
		if state := testserver.ReadBlockAsk(t, f.Handler, ask).State; state != "open" {
			t.Errorf("the request for version %d is %s after the repair, want open", version, state)
		}
		if got := apitest.ReadCarriedAsk(t, f.Handler, ask).Approval; got.Version != version || got.RequestedVersion != version {
			t.Errorf("the request for version %d is at version %d and asks about %d after the repair", version, got.Version, got.RequestedVersion)
		}
		if edits := apitest.AskEventCount(t, f.Database, ask, "ask.edited"); edits != 0 {
			t.Errorf("the request for version %d has %d ask.edited events after the repair, want none", version, edits)
		}
	}
}
