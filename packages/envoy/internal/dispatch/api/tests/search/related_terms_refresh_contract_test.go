//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheTermStatisticsRefreshReadsAndWritesNothingWithoutItsInputs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open := func(t *testing.T) *store.Store {
		t.Helper()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('GONE', 'Gone', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('GONE-1', 'GONE', 1, 'Astrolabe survey', '{"kind":"user","id":"alice"}', 'U');
			insert into search_term_queue (kind, issue_key) values ('issue', 'GONE-1'), ('issue', 'GONE-2');
			insert into search_term_stats (project_key, lexeme, ndoc) values ('GONE', 'sextant', 1);
			insert into search_term_totals (project_key, items, refreshed_at) values ('GONE', 1, now())`); err != nil {
			t.Fatalf("seed a project, an issue and what an earlier refresh left: %v", err)
		}
		return database
	}
	storedRows := func(t *testing.T, database *store.Store) map[string]string {
		t.Helper()
		rows := make(map[string]string)
		for _, table := range []string{"search_term_queue", "search_term_stats", "search_term_totals"} {
			var snapshot string
			if err := database.Pool.QueryRow(ctx, `
				select coalesce(jsonb_agg(entry order by entry::text), '[]'::jsonb)::text
				  from (select to_jsonb(r) || jsonb_build_object('xmin', r.xmin::text) as entry
				          from `+table+` r) snapshots`).Scan(&snapshot); err != nil {
				t.Fatalf("read %s: %v", table, err)
			}
			if snapshot == "[]" {
				t.Fatalf("%s holds no row, so a pass that empties it would go unseen", table)
			}
			rows[table] = snapshot
		}
		return rows
	}

	t.Run("the migrated schema", func(t *testing.T) {
		t.Parallel()
		const missing = "asks.search, comments.search, issues.search, messages.search"
		database := open(t)
		before := storedRows(t, database)
		skip := &search.SearchTermStatsSkip{}
		for pass := 1; pass <= 2; pass++ {
			outcome, err := search.RefreshEverySearchTermStats(ctx, database.Pool, skip)
			if err != nil || outcome.MissingInputs != missing {
				t.Fatalf("pass %d returned %+v, %v; want the missing inputs %s and no error", pass, outcome, err, missing)
			}
			for table, after := range storedRows(t, database) {
				if after != before[table] {
					t.Fatalf("pass %d changed %s: before %s, after %s", pass, table, before[table], after)
				}
			}
		}
	})

	t.Run("catalogue failure", func(t *testing.T) {
		t.Parallel()
		database := open(t)
		before := storedRows(t, database)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		outcome, err := search.RefreshEverySearchTermStats(cancelled, database.Pool, &search.SearchTermStatsSkip{})
		if outcome.MissingInputs != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled catalogue read returned %+v, %v; want cancellation, not a missing input", outcome, err)
		}
		for table, after := range storedRows(t, database) {
			if after != before[table] {
				t.Fatalf("the cancelled pass changed %s: before %s, after %s", table, before[table], after)
			}
		}
	})
}

func TestADocumentsRemovalNeedsNoQueueOfTermChanges(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "SWEEP")
	key := apitest.CreateSearchIssue(t, handler, "SWEEP", "Astrolabe survey", "")
	ctx := context.Background()
	queued := func(artifactID string) bool {
		t.Helper()
		var held bool
		if err := database.Pool.QueryRow(ctx,
			`select exists (select 1 from search_term_queue where artifact_id = $1::uuid)`, artifactID).Scan(&held); err != nil {
			t.Fatalf("read the queue for %s: %v", artifactID, err)
		}
		return held
	}

	notes := apitest.EmptyDocument(t, handler, key, "Survey notes")
	if !queued(notes.ID) {
		t.Fatalf("the queue holds no row of %s before its removal, so the removal has nothing to leave", notes.ID)
	}
	apitest.RemovedDocument(t, handler, notes.ID)
	if !queued(notes.ID) {
		t.Fatalf("the removal of %s deleted its queued row, so a removal reads the queue", notes.ID)
	}

	later := apitest.EmptyDocument(t, handler, key, "Later notes")
	if _, err := database.Pool.Exec(ctx, `drop table search_term_queue cascade`); err != nil {
		t.Fatalf("drop search_term_queue: %v", err)
	}
	apitest.RemovedDocument(t, handler, later.ID)
}
