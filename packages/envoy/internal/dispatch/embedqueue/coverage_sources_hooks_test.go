//go:build testhooks

package embedqueue

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

//nolint:paralleltest // it shortens coverageStatementTimeout (ShortenCoverageBoundForTest), a package variable every coverage report reads, and sets the default logger (logtest.SetDefault).
func TestACoveragePassWhoseReportRunsPastItsBoundFailsNothing(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "BNDP", "BNDP-1", "An issue the pass records")
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'An issue the pass repairs' where key = 'BNDP-1'`)
	})
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	restore := ShortenCoverageBoundForTest(50 * time.Millisecond)
	t.Cleanup(restore)
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds search_upkeep_counts: %v", err)
	}
	t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
	if _, err := hold.Exec(ctx, `lock table search_upkeep_counts in access exclusive mode`); err != nil {
		t.Fatalf("lock search_upkeep_counts: %v", err)
	}

	if err := testCover(t, ctx, deps); err != nil {
		t.Fatalf("Cover with its report past the bound = %v, want nil: the steps before the report are done", err)
	}
	restore()
	failed := passRecords(records, slog.LevelWarn, "dispatch embedqueue: coverage pass report failed")
	if len(failed) != 1 {
		t.Fatalf("the pass logged %d WARN lines of a failed report, want 1: %v", len(failed), records.Records())
	}
	attrs := attrsOf(failed[0])
	if logged, _ := attrs["error"].Any().(error); !errors.Is(logged, ErrCoverageTimedOut) {
		t.Errorf("the failed report's line logs the error %v, want ErrCoverageTimedOut", logged)
	}
	if repaired := attrs["repaired"].Any(); repaired != int64(1) {
		t.Errorf("the failed report's line logs repaired %v, want 1: the steps before the report ran", repaired)
	}
	if recorded := attrs["issueSourcesRecorded"].Any(); recorded != int64(0) {
		t.Errorf("the failed report's line logs issueSourcesRecorded %v, want 0 after the switch", recorded)
	}
	if ordinary := passRecords(records, slog.LevelInfo, "dispatch embedqueue: coverage pass"); len(ordinary) != 0 {
		t.Errorf("the pass whose report failed logged the ordinary line too: %v", ordinary)
	}

	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("release the lock on search_upkeep_counts: %v", err)
	}
	if err := testCover(t, ctx, deps); err != nil {
		t.Fatalf("Cover once the lock is released = %v, want nil", err)
	}
	ordinary := passRecords(records, slog.LevelInfo, "dispatch embedqueue: coverage pass")
	if len(ordinary) != 1 {
		t.Fatalf("the pass once the lock is released logged %d ordinary lines, want 1: %v", len(ordinary), records.Records())
	}
	if items := attrsOf(ordinary[0])["items"].Any(); items != int64(1) {
		t.Errorf("the ordinary line logs items %v, want BNDP-1 alone", items)
	}
	if failed := passRecords(records, slog.LevelWarn, "dispatch embedqueue: coverage pass report failed"); len(failed) != 1 {
		t.Errorf("the pass once the lock is released logged a failed report: %v", failed)
	}
}
