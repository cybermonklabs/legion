package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachIssueCoverageStateOfTheCopyIsTheRefreshOfItsIssue copies a clone of one issue from a
// recovery point three days old. The shift moves the issue's created_at with the triggers of issues
// off, search_coverage_issues_rows among them, and the issue's search_coverage_issues row records
// its inputs, created_at's epoch first; so after the copy the row of the clone's issue and of its
// replica must be the row search_coverage_issue_refresh writes for the issue as it then stands,
// and its inputs must begin with the epoch of the shifted created_at. The refresh is a stage of its
// own in public.loadtest_copy_progress, step coverage: its start and its end, at or after the
// start of the rebuild that runs it, and the two issues it refreshed.
func TestEachIssueCoverageStateOfTheCopyIsTheRefreshOfItsIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "COV", 1)
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	var started, ended, rebuilt time.Time
	var refreshed int64
	if err := database.Pool.QueryRow(ctx, `
		select (c.record->>'started_at')::timestamptz, c.done_at, (c.record->>'issues')::bigint, r.done_at
		from public.loadtest_copy_progress c
		join public.loadtest_copy_progress r on r.copy_id = c.copy_id and r.step = 'rebuild' and r.table_name = '' and r.replica = 0
		where c.copy_id = $1 and c.step = 'coverage' and c.table_name = '' and c.replica = 0`, rec.CopyID).Scan(&started, &ended, &refreshed, &rebuilt); err != nil {
		t.Fatalf("read the coverage stage and the rebuild of copy %s: %v", rec.CopyID, err)
	}
	if started.Before(rebuilt) || ended.Before(started) || refreshed != 2 {
		t.Errorf("the coverage stage ran from %s to %s over %d issues, and the rebuild started at %s: want a start at or after the rebuild's, an end at or after the start, and the copy's 2 issues",
			started, ended, refreshed, rebuilt)
	}
	const read = `select row(s.has_text, s.matched, s.model, s.dead, s.waited_since, s.inputs)::text,
		split_part(s.inputs, ':', 1) = extract(epoch from i.created_at)::text
		from search_coverage_issues s join issues i on i.key = s.key where s.key = $1`
	state := func(q store.Queryer, key string) (row string, shiftedEpoch bool) {
		t.Helper()
		if err := q.QueryRow(ctx, read, key).Scan(&row, &shiftedEpoch); err != nil {
			t.Fatalf("read the coverage state of %s: %v", key, err)
		}
		return row, shiftedEpoch
	}
	refresh := func(key string) string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `select search_coverage_issue_refresh($1)`, key); err != nil {
			t.Fatalf("refresh the coverage state of %s: %v", key, err)
		}
		refreshed, _ := state(tx, key)
		return refreshed
	}
	for _, key := range []string{"COV-1", "COV-2"} {
		stored, shiftedEpoch := state(database.Pool, key)
		if !shiftedEpoch {
			t.Errorf("%s: the coverage state's inputs do not begin with the epoch of the issue's created_at after the shift: %s", key, stored)
		}
		if refreshed := refresh(key); stored != refreshed {
			t.Errorf("%s: the copy holds the coverage state %s, and search_coverage_issue_refresh writes %s", key, stored, refreshed)
		}
	}
}
