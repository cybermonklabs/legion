package docs

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestASettlementLeavesNothingInTheSharedCaches: a settlement's ledger holds the shared read and
// write caches while it runs, as a request's ledger does from Join to Discard. Its renders are kept
// there until it commits, and a settlement that commits and one that fails both leave each cache
// empty and unheld once they end.
func TestASettlementLeavesNothingInTheSharedCaches(t *testing.T) {
	// Not parallel: it swaps the process's shared caches (pmdoc.SharedCachesForTest), which every
	// other test's writes would hold and fill too.
	held, restore := pmdoc.SharedCachesForTest()
	defer restore()
	requireEmpty := func(when string) {
		t.Helper()
		if reads, writes, holds := held(); reads != 0 || writes != 0 || holds != 0 {
			t.Errorf("%s the caches keep %d reads and %d writes with %d holds, want none", when, reads, writes, holds)
		}
	}

	settled, settledID := newTestService(t)
	settled.settle = time.Hour
	var during [3]int
	settled.beforeSettleCommit = func(string) { during[0], during[1], during[2] = held() }
	seedServiceText(t, settled, settledID, "# Settled\n\nA paragraph the settlement **stamps**.\n")
	requireEmpty("after the seed's request")
	settleBrowserWrite(t, settled, settledID)
	if during[1] == 0 || during[2] == 0 {
		t.Errorf("before its commit the settlement kept %d writes with %d holds, want its renders under its own hold", during[1], during[2])
	}
	requireEmpty("after a settlement that committed")

	failing, failingID := newTestService(t)
	failing.settle = time.Hour
	refused := errors.New("the settlement is stopped after its version write")
	failing.AfterSettleVersionWriteForTest(func(string) error { return refused })
	seedServiceText(t, failing, failingID, "# Stopped\n\nA paragraph whose settlement **fails**.\n")
	waitForLandedAppends(t, failing, failingID)
	state := failing.room(failingID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	failing.settleRoom(failingID, generation)
	state.mu.Lock()
	failures := state.settleFailures
	state.mu.Unlock()
	if failures == 0 {
		t.Fatalf("the settlement stopped by its hook recorded no failure")
	}
	// No settlement runs until the hour-long window ends, so the hook is cleared before any reads
	// it, and the settlement Shutdown runs commits.
	failing.AfterSettleVersionWriteForTest(nil)
	requireEmpty("after a settlement that failed")
}
