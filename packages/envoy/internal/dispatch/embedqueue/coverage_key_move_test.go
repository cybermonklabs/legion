package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAMoveRacingAnEmbeddingWriteIsRekeyedByOneRecount: an issue moved to another project while an
// embedding write holds its coverage row (search_coverage_issue_refresh's `for update`) does not
// wait for that write (issues_rekey_children re-keys the row `skip locked`, as main holds a move to
// never wait on an embedding write), and the writer, which refreshed the row before the move,
// commits it on the old project, which the key census counts. One pass of the recount's refresh of
// stale rows (refreshIssueStates, staleIssueKeys' key arm) then re-keys it to the new project, and
// the census counts no row of search_coverage_issues.
//
// Control: staleIssueKeys without its key arm leaves the row on the old project after the pass,
// and the census names it.
func TestAMoveRacingAnEmbeddingWriteIsRekeyedByOneRecount(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "KMVA", "KMVA-1", "A title the coverage row counts")
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('KMVB', 'Test', 'alice')`); err != nil {
		t.Fatalf("seed the destination project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `select search_coverage_issue_refresh('KMVA-1')`); err != nil {
		t.Fatalf("make KMVA-1's coverage row: %v", err)
	}
	if got := coverageRowKey(t, database); got != "KMVA" {
		t.Fatalf("KMVA-1's coverage row is keyed %q before the move, want KMVA", got)
	}

	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the embedding writer: %v", err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, `select search_coverage_issue_refresh('KMVA-1')`); err != nil {
		t.Fatalf("the writer's refresh, which holds the coverage row: %v", err)
	}

	move, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the move: %v", err)
	}
	defer func() { _ = move.Rollback(context.Background()) }()
	if _, err := move.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		t.Fatalf("bound the move's lock waits: %v", err)
	}
	if _, err := move.Exec(ctx, `update issues set project_key = 'KMVB' where key = 'KMVA-1'`); err != nil {
		t.Fatalf("the move waited on the embedding writer, which main holds it never does: %v", err)
	}
	if err := move.Commit(ctx); err != nil {
		t.Fatalf("commit the move: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the embedding writer: %v", err)
	}
	if got := coverageRowKey(t, database); got != "KMVA" {
		t.Fatalf("after the move raced the writer, KMVA-1's coverage row is keyed %q, want the old project KMVA: the race this test reads did not happen", got)
	}
	if rows := coverageCensus(t, database); rows != 1 {
		t.Errorf("the key census counts %d rows of search_coverage_issues with the row on its old project, want 1", rows)
	}

	if err := refreshIssueStates(ctx, clock.Real(), time.Now().Add(time.Minute), database); err != nil {
		t.Fatalf("one pass of the recount's refresh: %v", err)
	}
	if got := coverageRowKey(t, database); got != "KMVB" {
		t.Errorf("after one pass of the recount's refresh, KMVA-1's coverage row is keyed %q, want its issue's new project KMVB", got)
	}
	if rows := coverageCensus(t, database); rows != 0 {
		t.Errorf("after one pass of the recount's refresh the key census counts %d rows of search_coverage_issues, want 0", rows)
	}
}

// coverageRowKey reads the project_key of KMVA-1's coverage row, "" for none.
func coverageRowKey(t *testing.T, database *store.Store) string {
	t.Helper()
	var key *string
	if err := database.Pool.QueryRow(context.Background(), `select project_key from search_coverage_issues where key = 'KMVA-1'`).Scan(&key); err != nil {
		t.Fatalf("read KMVA-1's coverage row: %v", err)
	}
	if key == nil {
		return ""
	}
	return *key
}

// coverageCensus reads the rows the key census counts for search_coverage_issues.
func coverageCensus(t *testing.T, database *store.Store) int64 {
	t.Helper()
	census, err := store.KeyCensus(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the key census: %v", err)
	}
	for _, row := range census {
		if row.Table == "search_coverage_issues" {
			return row.Rows
		}
	}
	t.Fatal("the key census reads no row for search_coverage_issues")
	return 0
}
