//go:build testhooks

package embedqueue

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// A pass whose report Postgres ends at its bound (coverageStatementTimeout) fails nothing: every
// step before the report is done, so Cover returns nil, and the pass logs the failed report at
// WARN with its error and what the pass changed, rather than failing and being run again whole by
// runCoverage. The counts are filled after the seed, and search_coverage_counts is then locked in
// another connection, so the report's read of the base rows waits however fast the statement
// would run, and the bound is what ends it; no step before the report touches that table, since a
// write's triggers write delta rows and never the base. The bound is a server's timer no clock of
// this module reaches, so the test shortens it to 50 ms for the first pass alone and restores it as
// soon as that pass returns, while the lock is still held: no verdict reads the 50 ms, and the
// second pass runs at the production bound. Once the lock is released, that pass logs its ordinary
// line with the coverage it leaves.
func TestACoveragePassWhoseReportRunsPastItsBoundFailsNothing(t *testing.T) {
	// Not parallel: it shortens coverageStatementTimeout (ShortenCoverageBoundForTest), a package
	// variable every coverage report reads, and sets the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "BNDP", "BNDP-1", "An issue the pass records")
	fillCounts(t, database)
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
	// The first pass has returned, with the lock still held: the bound is production's again for
	// the second pass, which must finish its report.
	restore()
	failed := passRecords(records, slog.LevelWarn, "dispatch embedqueue: coverage pass report failed")
	if len(failed) != 1 {
		t.Fatalf("the pass logged %d WARN lines of a failed report, want 1: %v", len(failed), records.Records())
	}
	attrs := attrsOf(failed[0])
	if logged, _ := attrs["error"].Any().(error); !errors.Is(logged, ErrCoverageTimedOut) {
		t.Errorf("the failed report's line logs the error %v, want ErrCoverageTimedOut", logged)
	}
	if recorded := attrs["issueSourcesRecorded"].Any(); recorded != int64(1) {
		t.Errorf("the failed report's line logs issueSourcesRecorded %v, want 1: the steps before the report ran", recorded)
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
