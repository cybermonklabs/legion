//go:build testhooks

package docs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sessionsNamed is a count of the test database's sessions under one application_name, with the
// error of the read that counted them.
type sessionsNamed struct {
	count int
	err   error
}

// A room's settlement timer runs on Deps.Clock: armed the settle delay ahead of the fake's
// present, still pending when the fake is moved to a nanosecond short of it, and fired, starting
// the room's settlement, once the fake reaches it.
func TestTheSettleTimerFiresOnDepsClockOnlyOnceTheClockReachesIt(t *testing.T) {
	t.Parallel()
	const settle = time.Hour
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = settle, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	// Set once the seed's settlement has returned, and read by the settlement the timer starts.
	started := make(chan struct{}, 1)
	service.settleSeams.beforeSettleStart = func(room string) {
		if room != artifactID {
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
	}

	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))
	requireDueAt(t, fake, "the room's settlement after the write", fake.Now().Add(settle))
	select {
	case <-started:
		t.Fatal("the room's settlement started before the fake reached its timer")
	default:
	}
	fake.Advance(time.Nanosecond)
	testwait.Receive(t, "the room's settlement to start once the fake reached its timer", started)
}

// What asked for a catch-up carries to the next catch-up of the room to start, as a set, and is
// taken by that one alone; a catch-up this process asked for itself carries nothing, and a
// service without the hooks carries nothing at all.
func TestACatchUpCauseCarriesToTheNextCatchUpOfItsRoom(t *testing.T) {
	t.Parallel()
	hooks := newTestHooks(TestHooks{Enabled: true})
	hooks.carryCatchUpCause("doc", catchUpAsked)
	hooks.carryCatchUpCause("doc", catchUpNotified)
	hooks.carryCatchUpCause("doc", catchUpSwept)
	if got := hooks.takeCatchUpCauses("doc"); got != catchUpNotified|catchUpSwept {
		t.Fatalf("the next catch-up took causes %b, want the notification's and the sweep's", got)
	}
	if got := hooks.takeCatchUpCauses("doc"); got != catchUpAsked {
		t.Fatalf("the catch-up after it took causes %b, want none: the first took them", got)
	}
	var off *testHooks
	off.carryCatchUpCause("doc", catchUpNotified)
	if got := off.takeCatchUpCauses("doc"); got != catchUpAsked {
		t.Fatalf("a service without the hooks carried causes %b", got)
	}
}

// A settlement's transaction names itself in pg_stat_activity where the test hooks are on, for as
// long as it runs (SettlementApplicationName); and the hook after it (afterSettleTransaction) runs
// once the transaction has ended, its row gone to every other reader, while the settlement still
// counts as under way.
func TestASettlementUnderTheHooksNamesItsTransactionAndRunsItsHookOnceItEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	// An unmoved fake, so no settle timer starts a settlement of its own: the row settles itself.
	deps.Clock, deps.TestHooks = clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)), TestHooks{Enabled: true}
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))

	// Each hook reports the first settlement of the document alone: the shutdown that ends the
	// test settles again, and finds both hooks spent.
	queued, release, ended := make(chan sessionsNamed, 1), make(chan struct{}), make(chan string, 1)
	var held, reported atomic.Bool
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	// Registered after the service, so it runs before the service's shutdown: a row that fails
	// with the settlement held lets it go.
	testcleanup.Add(t, letGo)
	state := service.room(artifactID)
	service.settleSeams.afterSettleVersionWrite = func(room string) error {
		if room != artifactID || !held.CompareAndSwap(false, true) {
			return nil
		}
		var named sessionsNamed
		named.err = database.Pool.QueryRow(ctx,
			`select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`,
			SettlementApplicationName).Scan(&named.count)
		queued <- named
		<-release
		return nil
	}
	service.afterSettleTransaction = func(room string) {
		if room != artifactID || !reported.CompareAndSwap(false, true) {
			return
		}
		owed, err := settlementPending(ctx, database.Pool, artifactID)
		state.mu.Lock()
		settling := state.settling
		state.mu.Unlock()
		switch {
		case err != nil:
			ended <- "reading the pending row failed: " + err.Error()
		case owed:
			ended <- "the pending row still stood"
		case settling == 0:
			ended <- "the settlement no longer counted as under way"
		default:
			ended <- ""
		}
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(service, artifactID)
	}()
	if named := testwait.Receive(t, "the settlement to queue its version", queued); named.err != nil || named.count != 1 {
		t.Fatalf("while the settlement ran, %d sessions of the test's database were named %q (read: %v), want its transaction's one", named.count, SettlementApplicationName, named.err)
	}
	letGo()
	if failure := testwait.Receive(t, "the hook after the settlement's transaction to run", ended); failure != "" {
		t.Fatalf("when the hook after the settlement's transaction ran, %s", failure)
	}
	testwait.Receive(t, "the settlement to return", settled)
}
