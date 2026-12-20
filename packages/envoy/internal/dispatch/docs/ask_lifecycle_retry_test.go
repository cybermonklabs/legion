package docs

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// stopSettlementShort makes each settlement of room that writes a version stop short before its
// commit, while stop answers true: its transaction rolls back having written nothing into the
// room, so the document still owes the settlement (settleRoomWithin).
func stopSettlementShort(service *Service, room string, stop func() bool) {
	service.afterSettleVersionWrite = func(settled string) error {
		if settled == room && stop() {
			return errors.New("injected settlement stop")
		}
		return nil
	}
}

// newSettleRetryService is newTestService on fake: a document service (newSeamService) on a store
// of its own that holds one document of the issue DOC-1 (createDocument), whose form gate finds no
// break (formKept). Its clock (Deps.Clock) is fake and its settle delay an hour, so no settle timer
// runs a settlement of its own: the one a write arms is pending until SettleIssueDocuments takes it
// (settleOwedNow). SettleIssueDocuments' budget and its pause between attempts run on that clock, a
// fake that moves only as the test moves it; so does the compaction queue, which arms its worker's
// timer on it for a room's first check, compactTail after a commit or a load notes the room
// (noteStoredUpdates), as the test's writes do. The queue is paused here, as Quiesce pauses it,
// before the test writes anything: paused, it takes no note and arms nothing, so what is armed on
// fake is the settlements' alone. It stays paused: Shutdown stops a paused queue as it stops a
// running one, since shutDown wakes the worker, which waits on no timer while paused and returns
// once it finds the queue shut.
func newSettleRetryService(t *testing.T, fake *clocktest.Fake) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = time.Hour, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	service.compactions.pause(context.Background())
	return service, artifactID
}

// settleInBackground runs SettleIssueDocuments for the issue DOC-1 on a goroutine of its own, so
// the test moves the service's clock while the call waits on it, and returns the channel the
// call's result is sent on. The call runs on testwait.Context(t), so a test that ends early
// cancels the call's pause and its wait for the room's appends, both on a fake nothing moves,
// rather than leaving the call blocked for good.
func settleInBackground(t *testing.T, service *Service) <-chan error {
	settled := make(chan error, 1)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	go func() {
		settled <- service.SettleIssueDocuments(ctx, "DOC-1")
	}()
	return settled
}

// passRetryPause waits until the pause SettleIssueDocuments takes after attempt is armed on fake,
// issueSettleRetryPause from fake's present, and nothing else is: the whole pause, which the
// budget would cut short once nearly spent, with neither the wait an attempt arms for the room's
// appends (bounded by the budget's end) nor the settle timer the call takes in its place still
// pending. It then moves fake past the pause, which starts the next attempt. A result on settled,
// the call's, fails the wait at once: a call that returned takes no pause.
func passRetryPause(t *testing.T, fake *clocktest.Fake, attempt int, settled <-chan error) {
	t.Helper()
	due := fake.Now().Add(issueSettleRetryPause)
	testwait.Until(t, fmt.Sprintf("the pause after attempt %d, and nothing else, to be armed on the service's clock at %v", attempt, due), func() ([]time.Time, bool) {
		select {
		case err := <-settled:
			t.Fatalf("SettleIssueDocuments returned (%v) before its pause after attempt %d was armed", err, attempt)
		default:
		}
		armed := fake.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(due)
	})
	fake.Advance(issueSettleRetryPause)
}

// A settlement that stops short is run again by SettleIssueDocuments: the block written within the
// settle delay is an ask, credited to its writer, when it returns, for the close that called it to
// withdraw. Settled once and given up on, the block would be no ask when the close committed.
//
// The budget and the pause between attempts run on the service's clock (newSettleRetryService),
// which the test moves only past the pause after the first attempt, once that pause alone is
// armed: the budget is far from spent when the second attempt starts, however long the first took.
func TestSettlingAnIssuesDocumentsRetriesASettlementThatStoppedShort(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryService(t, fake)
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	actor := model.Actor{Kind: "session", ID: "retried-asking-session"}
	writeThroughLedger(t, service, artifactID, actor, freshBlock, withoutVersion)

	// The first attempt stops short before its commit; the next commits.
	var attempts atomic.Int32
	service.afterSettleWarm = func(room string) {
		if room == artifactID {
			attempts.Add(1)
		}
	}
	stopSettlementShort(service, artifactID, func() bool { return attempts.Load() == 1 })
	settled := settleInBackground(t, service)
	passRetryPause(t, fake, 1, settled)
	err := testwait.Receive(t, "settling the issue's documents to return after its second attempt", settled)
	service.afterSettleVersionWrite, service.afterSettleWarm = nil, nil
	if err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the document's settlement ran %d times, want 2: the one that stopped short and the one after it", got)
	}
	ask := blockAskOn(t, service, artifactID, "fresh")
	if ask.State != "open" || ask.Author != actor {
		t.Fatalf("the settled block's ask is %s by %+v, want open by %+v", ask.State, ask.Author, actor)
	}
	requireSettledAtLatestVersion(t, service, artifactID)
}

// A settlement that stops short every time is given up after issueSettleAttempts attempts, well
// within issueSettleBudget, so the close waiting on it goes ahead; the document keeps its debt
// for the room's next load or the resumption, and its block is no ask yet.
//
// The budget and the pause between attempts run on the service's clock (newSettleRetryService):
// the test moves it past each pause, once that pause alone is armed, and never to the budget's
// end. A call that waits out the rest of its budget in a pause between two attempts fails
// passRetryPause's wait, which then finds the budget's end armed where it expects the pause alone;
// a call that waits on the clock after its last attempt returns at the earliest when the test's
// context ends, at the shared wait's give-up, which is where testwait.Receive gives up on it and
// fails the test. Once the call has returned nothing is armed on the clock, so it left no wait
// behind. One faulty call still passes, since catching it needs a verdict on elapsed wall-clock
// time, which this repository's tests do not hold: one that, after its last attempt, pauses on a
// clock other than the service's (a wall-clock sleep or timer) and still returns before the
// give-up.
func TestSettlingAnIssuesDocumentsGivesUpOnASettlementThatNeverLands(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryService(t, fake)
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	writeThroughLedger(t, service, artifactID, model.Actor{Kind: "session", ID: "stalled-session"}, freshBlock, withoutVersion)

	var attempts atomic.Int32
	service.afterSettleWarm = func(room string) {
		if room == artifactID {
			attempts.Add(1)
		}
	}
	stopSettlementShort(service, artifactID, func() bool { return true })
	settled := settleInBackground(t, service)
	for attempt := 1; attempt < issueSettleAttempts; attempt++ {
		passRetryPause(t, fake, attempt, settled)
	}
	err := testwait.Receive(t, "settling the issue's documents to give up after its last attempt", settled)
	service.afterSettleVersionWrite, service.afterSettleWarm = nil, nil
	if err == nil {
		t.Fatal("settling a document whose settlement never lands succeeded")
	}
	if got := attempts.Load(); got != issueSettleAttempts {
		t.Fatalf("the document's settlement ran %d times, want %d", got, issueSettleAttempts)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("settling the issue's documents returned leaving %v armed on the service's clock", armed)
	}
	owed, pendingErr := settlementPending(context.Background(), service.store.Pool, artifactID)
	if pendingErr != nil || !owed {
		t.Fatalf("the document owes a settlement = %t (%v), want true", owed, pendingErr)
	}
	if count := asksOn(t, service, artifactID); count != 0 {
		t.Fatalf("a settlement that never landed indexed %d asks", count)
	}
}

// The budget for the whole issue ends the retries before issueSettleAttempts does: an attempt that
// stops short with the service's clock 1 ns short of issueSettleBudget past the call's start is
// followed by a pause cut to that last nanosecond, and once the clock reaches the budget's end no
// third attempt starts. The test moves the clock past the first pause alone, then to that last
// nanosecond from the second attempt's own warm, on the settling goroutine, before the attempt
// reads the clock for its pause and with nothing armed on it: a move past the first pause to that
// moment would leave the woken attempt free to read the pause's deadline instead
// (clocktest's channel timers). It reads each pause from what is armed once its attempt has run.
func TestSettlingAnIssuesDocumentsStartsNoRetryOnceItsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryService(t, fake)
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	writeThroughLedger(t, service, artifactID, model.Actor{Kind: "session", ID: "stalled-session"}, freshBlock, withoutVersion)

	end := fake.Now().Add(issueSettleBudget)
	var attempts atomic.Int32
	service.afterSettleWarm = func(room string) {
		if room == artifactID && attempts.Add(1) == 2 {
			fake.Set(end.Add(-time.Nanosecond))
		}
	}
	stopSettlementShort(service, artifactID, func() bool { return true })
	settled := settleInBackground(t, service)
	awaitPauseAlone := func(attempt int32, due time.Time) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the pause after attempt %d, and nothing else, to be armed on the service's clock at %v", attempt, due), func() ([]time.Time, bool) {
			select {
			case err := <-settled:
				t.Fatalf("SettleIssueDocuments returned (%v) before its pause after attempt %d was armed", err, attempt)
			default:
			}
			armed := fake.Armed()
			return armed, attempts.Load() == attempt && len(armed) == 1 && armed[0].Equal(due)
		})
	}

	awaitPauseAlone(1, fake.Now().Add(issueSettleRetryPause))
	fake.Advance(issueSettleRetryPause)
	awaitPauseAlone(2, end)
	fake.Advance(time.Nanosecond)
	err := testwait.Receive(t, "settling the issue's documents to give up once its budget was spent", settled)
	service.afterSettleVersionWrite, service.afterSettleWarm = nil, nil
	if err == nil {
		t.Fatal("settling a document whose settlement never lands succeeded")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the document's settlement ran %d times, want 2: no attempt starts once the budget is spent", got)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("settling the issue's documents returned leaving %v armed on the service's clock", armed)
	}
}
