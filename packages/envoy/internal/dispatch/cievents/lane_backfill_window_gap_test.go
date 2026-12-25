package cievents

import (
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The first recorded completion of an activation's full backfill records a merge window gap of
// every repository, so the window's next repair pass reads each repository whole and replaces the
// views it read during the lane's gap; a second record of the same completion records none.
// Mutant: no gap recorded with the completion (fails).
func TestTheFirstRecordedBackfillRecordsAWindowGapOfEveryRepository(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if err := control(t, w.pool, contracts.LaneSuspend, 2, "pause", 2); err != nil {
		t.Fatal(err)
	}
	if err := control(t, w.pool, contracts.LaneActivate, 3, "again", 3); err != nil {
		t.Fatal(err)
	}
	w.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, 3, now(), now())`, cievidence.NotificationsDurable, testEpoch)
	gaps := func() int {
		t.Helper()
		var n int
		if err := w.pool.QueryRow(t.Context(), `select count(*) from merge_window_event_gaps where repo is null`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := gaps()
	for range 2 {
		if err := RecordFullBackfill(t.Context(), w.pool, 3, cievidence.NotificationsDurable); err != nil {
			t.Fatalf("record the full backfill of activation 3: %v", err)
		}
	}
	if got := gaps() - before; got != 1 {
		t.Errorf("recording the completion twice added %d gaps of every repository, want 1", got)
	}
}
