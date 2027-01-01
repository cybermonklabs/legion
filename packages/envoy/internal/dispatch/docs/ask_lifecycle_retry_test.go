//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func stopSettlementShort(service *Service, room string, stop func() bool) {
	service.afterSettleVersionWrite = func(settled string) error {
		if settled == room && stop() {
			return errors.New("injected settlement stop")
		}
		return nil
	}
}

func newSettleRetryService(t *testing.T, fake *clocktest.Fake) (*Service, string) {
	t.Helper()
	return newSettleRetryServiceWithin(t, fake, 0)
}

func newSettleRetryServiceWithin(t *testing.T, fake *clocktest.Fake, budget time.Duration) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock, deps.IssueSettleBudget = time.Hour, fake, budget
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	service.compactions.pause(context.Background())
	return service, artifactID
}

func settleInBackground(t *testing.T, service *Service) <-chan error {
	settled := make(chan error, 1)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	go func() {
		settled <- service.SettleIssueDocuments(ctx, "DOC-1")
	}()
	return settled
}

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

func TestSettlingAnIssuesDocumentsRetriesASettlementThatStoppedShort(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryService(t, fake)
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	actor := model.Actor{Kind: "session", ID: "retried-asking-session"}
	writeThroughLedger(t, service, artifactID, actor, freshBlock, withoutVersion)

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

// If this test fails because it is brittle, delete it.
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

func TestSettlingADocumentTriesOnceAndLeavesTheRestToItsTimer(t *testing.T) {
	t.Parallel()
	alice, bob := model.Actor{Kind: "session", ID: "first-session"}, model.Actor{Kind: "session", ID: "second-session"}
	for _, row := range []struct {
		name  string
		edit  bool
		fails bool
	}{
		{name: "a settlement that stops short", fails: true},
		{name: "an edit as the settlement starts", edit: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			service, artifactID := newSettleRetryService(t, fake)
			seedServiceText(t, service, artifactID, "Context.\n")
			writeThroughLedger(t, service, artifactID, alice, "First.\n", withoutVersion)
			var attempts atomic.Int32
			service.beforeSettleStart = func(room string) {
				if room == artifactID && attempts.Add(1) == 1 && row.edit {
					writeThroughLedger(t, service, artifactID, bob, "Second.\n", withoutVersion)
				}
			}
			stopSettlementShort(service, artifactID, func() bool { return row.fails && attempts.Load() == 1 })

			if err := service.SettleDocument(poolguard.WithTransactionTracking(testwait.Context(t)), artifactID); (err != nil) != row.fails {
				t.Fatalf("settle the document = %v, want an error: %t", err, row.fails)
			}
			if got := attempts.Load(); got != 1 {
				t.Errorf("the document's settlement started %d times, want 1", got)
			}
			requireDueAt(t, fake, "the document's next settlement", fake.Now().Add(time.Hour))
			fake.Advance(time.Hour)
			awaitSettled(t, service, "the document's timer to settle it", artifactID)
			requireSettledAtLatestVersion(t, service, artifactID)
		})
	}
}

// Control: with the retries and the issue's other documents left to a fence's refusal, the settlements
// run six times.
func TestSettlingAnIssuesDocumentsEndsAtTheFencesRefusal(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := []string{createDocument(t, database, "# First"), createDocument(t, database, "# First")}
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	service.compactions.pause(context.Background())
	for _, document := range documents {
		seedServiceText(t, service, document, "# Decision\n\nContext.\n")
		writeThroughLedger(t, service, document, model.Actor{Kind: "session", ID: "fenced-session"}, freshBlock, withoutVersion)
	}

	var attempts atomic.Int32
	service.afterSettleWarm = func(string) { attempts.Add(1) }
	refused := fmt.Errorf("a raise overtook the write: %w", store.ErrFenceRefused)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	err := service.SettleIssueDocuments(store.WithFenceStep(ctx, func(context.Context, pgx.Tx) error { return refused }), "DOC-1")
	if !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("settle the issue's documents under a raised fence: %v, want the fence's refusal", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Errorf("the documents' settlements ran %d times under a raised fence, want once", got)
	}
	if err := service.SettleIssueDocuments(ctx, "DOC-1"); err != nil {
		t.Fatalf("settle the issue's documents without the fence: %v", err)
	}
	service.afterSettleWarm = nil
	for _, document := range documents {
		requireSettledAtLatestVersion(t, service, document)
	}
}

// The budget for the whole issue ends the retries before issueSettleAttempts does: an attempt that
// stops short with the service's clock 1 ns short of the budget past the call's start is
// followed by a pause cut to that last nanosecond, and once the clock reaches the budget's end no
// third attempt starts. The test moves the clock past the first pause alone, then to that last
// nanosecond from the second attempt's own warm, on the settling goroutine, before the attempt
// reads the clock for its pause and with nothing armed on it: a move past the first pause to that
// moment would leave the woken attempt free to read the pause's deadline instead
// (clocktest's channel timers). It reads each pause from what is armed once its attempt has run.
// The budget is issueSettleBudget, or Deps.IssueSettleBudget where that is set.
func TestSettlingAnIssuesDocumentsStartsNoRetryOnceItsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		set, budget time.Duration
	}{
		{"production's budget", 0, issueSettleBudget},
		{"a budget of a minute", time.Minute, time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireNoRetryPastTheBudget(t, row.set, row.budget)
		})
	}
}

func requireNoRetryPastTheBudget(t *testing.T, set, budget time.Duration) {
	t.Helper()
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryServiceWithin(t, fake, set)
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	writeThroughLedger(t, service, artifactID, model.Actor{Kind: "session", ID: "stalled-session"}, freshBlock, withoutVersion)

	end := fake.Now().Add(budget)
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
