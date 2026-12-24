package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement during Shutdown does not wait behind a writer that holds its document's lock: it
// gives up after about 100 ms and leaves the document to resume, as it always has. What the wait
// costs is the question: one lock statement with a bounded wait, not a try-lock every millisecond.
// The bound is Postgres's lock_timeout, read off the statements the settlement sends: the lock
// statement goes out in a pipeline that first sets lock_timeout to 100 ms, so the database ends
// the wait. The service runs on a held fake clock: Shutdown's drain budget runs on Deps.Clock,
// which only the test moves and this test never moves, so the budget never ends the settlement.
// A Shutdown that waits out its budget after the lock gives up returns only when the test's
// context ends, at the shared wait's give-up, and the test then fails, through docstest.Shutdown's
// give-up or through Shutdown's error. One faulty Shutdown still passes, since catching it needs a
// verdict on elapsed wall-clock time, which this repository's tests do not hold: one that, after
// the lock gives up, pauses on a clock other than Deps.Clock (a wall-clock sleep or timer) and
// still returns before the give-up.
func TestShutdownsSettlementLockWaitIsOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tracer := &statementTracer{}
	traced := storetest.TracedStore(t, database, tracer)
	observer := storetest.SecondProcess(t, database)
	artifactID := createDocument(t, database, "before")
	service := newShutdownTestServiceOn(t, traced, nil, clocktest.Held(), nil)
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForSettlementOwed(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)

	versioned, _, _ := latestDocumentVersion(t, observer, artifactID)
	unlock := holdDocumentLock(t, observer, artifactID)
	since := tracer.mark()
	if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
		t.Errorf("Shutdown with the document's lock held elsewhere: %v", err)
	}
	unlock()

	if locks := tracer.statements(artifactID, "pg_advisory_xact_lock(hashtext(", since); locks != 1 {
		t.Errorf("the shutdown's settlement sent %d waiting lock statements for the document, want 1", locks)
	}
	if tries := tracer.statements(artifactID, "pg_try_advisory_xact_lock(hashtext(", since); tries != 0 {
		t.Errorf("the shutdown's settlement sent %d try-locks for the document, want none: a try-lock waits for nothing", tries)
	}
	if !tracer.lockWaitsUnder(artifactID, "100ms", since) {
		t.Errorf("the shutdown's settlement took the document's lock outside a pipeline that sets lock_timeout to 100ms first")
	}
	if owed, err := settlementPending(context.Background(), observer.Pool, artifactID); err != nil || !owed {
		t.Errorf("the document owes no settlement (%v) after a shutdown whose settlement could not lock it, want it left to resume", err)
	}
	if number, _, _ := latestDocumentVersion(t, observer, artifactID); number != versioned {
		t.Errorf("the document's latest version is %d, want %d: the settlement left it", number, versioned)
	}
}

func (t *statementTracer) lockWaitsUnder(room, timeout string, since int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	setTimeout := "set_config('lock_timeout', '" + timeout + "'"
	for _, trip := range t.trips[since:] {
		set := false
		for _, statement := range trip.statements {
			if strings.Contains(statement.sql, setTimeout) {
				set = true
			}
			if set && strings.Contains(statement.sql, "pg_advisory_xact_lock(hashtext(") && statement.names(room) {
				return true
			}
		}
	}
	return false
}

func appendWaiters(service *Service, room string) int {
	state := service.lockExistingState(room)
	if state == nil {
		return 0
	}
	defer service.unlockState(room, state)
	return state.appendWaiters
}
