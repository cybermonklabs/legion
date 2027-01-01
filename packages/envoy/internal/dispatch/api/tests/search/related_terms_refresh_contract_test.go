//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheTermStatisticsRefreshReadsAndWritesNothingOnceAnInputIsGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open := func(t *testing.T) *store.Store {
		t.Helper()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee)
			values ('GONE', 'Gone', 'alice'), ('NEXT', 'Next', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('GONE-1', 'GONE', 1, 'Astrolabe survey', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
			t.Fatalf("seed the two projects and an issue: %v", err)
		}
		return database
	}
	storedRows := func(t *testing.T, database *store.Store, absent string) map[string]string {
		t.Helper()
		rows := make(map[string]string)
		for _, table := range []string{"search_term_queue", "search_term_stats", "search_term_totals"} {
			if table == absent {
				continue
			}
			var snapshot string
			if err := database.Pool.QueryRow(ctx, `
				select coalesce(jsonb_agg(entry order by entry::text), '[]'::jsonb)::text
				  from (select to_jsonb(r) || jsonb_build_object('xmin', r.xmin::text) as entry
				          from `+table+` r) snapshots`).Scan(&snapshot); err != nil {
				t.Fatalf("read %s: %v", table, err)
			}
			rows[table] = snapshot
		}
		return rows
	}

	t.Run("every input there", func(t *testing.T) {
		database := open(t)
		outcome, err := search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{})
		if err != nil || outcome.MissingInputs != "" {
			t.Fatalf("the pass with every input there returned %+v, %v", outcome, err)
		}
		if rows := apitest.CountRows(t, database, `select count(*) from search_term_totals`); rows != 2 {
			t.Fatalf("search_term_totals holds %d rows after the pass, want one for each of the two projects", rows)
		}
	})

	for _, input := range []struct{ name, drop, table string }{
		{"issues.search", `alter table issues drop column search cascade`, ""},
		{"document_search.search", `drop table document_search cascade`, ""},
		{"comments.search", `alter table comments drop column search cascade`, ""},
		{"asks.search", `alter table asks drop column search cascade`, ""},
		{"messages.search", `alter table messages drop column search cascade`, ""},
		{"search_term_queue.old_search", `drop table search_term_queue cascade`, "search_term_queue"},
		{"search_term_stats.ndoc", `drop table search_term_stats cascade`, "search_term_stats"},
		{"search_term_totals.snapshot", `drop table search_term_totals cascade`, "search_term_totals"},
	} {
		t.Run(input.name+" gone", func(t *testing.T) {
			database := open(t)
			if _, err := database.Pool.Exec(ctx, input.drop); err != nil {
				t.Fatalf("drop %s: %v", input.name, err)
			}
			before := storedRows(t, database, input.table)
			skip := &search.SearchTermStatsSkip{}
			passes := []func() (search.SearchTermStatsRefreshOutcome, error){
				func() (search.SearchTermStatsRefreshOutcome, error) {
					return search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{})
				},
				func() (search.SearchTermStatsRefreshOutcome, error) {
					return search.RefreshEverySearchTermStats(ctx, database.Pool, skip)
				},
				func() (search.SearchTermStatsRefreshOutcome, error) {
					return search.RefreshEverySearchTermStats(ctx, database.Pool, skip)
				},
			}
			for pass, run := range passes {
				outcome, err := run()
				if err != nil || outcome.MissingInputs != input.name {
					t.Fatalf("pass %d with %s gone returned %+v, %v; want one pass outcome naming the missing input and no error",
						pass+1, input.name, outcome, err)
				}
				for table, after := range storedRows(t, database, input.table) {
					if after != before[table] {
						t.Fatalf("pass %d with %s gone changed %s: before %s, after %s",
							pass+1, input.name, table, before[table], after)
					}
				}
			}
		})
	}

	t.Run("project failure", func(t *testing.T) {
		database := open(t)
		if _, err := database.Pool.Exec(ctx, `
			alter table search_term_totals add constraint refresh_test_refuses_gone check (project_key <> 'GONE')`); err != nil {
			t.Fatalf("refuse the first project's refresh: %v", err)
		}
		outcome, err := search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{})
		if outcome.MissingInputs != "" || !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Fatalf("the refused project returned %+v, %v; want its constraint error, not a missing input", outcome, err)
		}
		if rows := apitest.CountRows(t, database, `select count(*) from search_term_totals where project_key = 'NEXT'`); rows != 1 {
			t.Fatalf("the next project holds %d totals rows, want its refresh to succeed after the first project's failure", rows)
		}
	})

	t.Run("catalogue failure", func(t *testing.T) {
		database := open(t)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		outcome, err := search.RefreshEverySearchTermStats(cancelled, database.Pool, &search.SearchTermStatsSkip{})
		if outcome.MissingInputs != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled catalogue read returned %+v, %v; want cancellation, not a missing input", outcome, err)
		}
		if rows := apitest.CountRows(t, database, `select count(*) from search_term_totals`); rows != 0 {
			t.Fatalf("the cancelled pass wrote %d totals rows, want none", rows)
		}
	})

	t.Run("sweep failure", func(t *testing.T) {
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			create function refresh_test_refuse_sweep() returns trigger language plpgsql as $$
			begin
				raise check_violation;
			end $$;
			create trigger refresh_test_refuse_sweep before delete on search_term_queue
				for each statement execute function refresh_test_refuse_sweep()`); err != nil {
			t.Fatalf("refuse the queue sweep: %v", err)
		}
		outcome, err := search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{})
		if outcome.MissingInputs != "" || !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Fatalf("the refused sweep returned %+v, %v; want its constraint error, not a missing input", outcome, err)
		}
	})
}

func TestADocumentsRemovalLeavesItsQueuedTermChangeToTheRefreshsSweep(t *testing.T) {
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
		t.Fatalf("the removal of %s deleted its queued row, want it left to the refresh's sweep", notes.ID)
	}
	if outcome, err := search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{}); err != nil || outcome.MissingInputs != "" {
		t.Fatalf("refresh the term statistics after removal: %+v, %v", outcome, err)
	}
	if queued(notes.ID) {
		t.Fatalf("the queue still holds a row of the removed %s after a pass, want the sweep to drop it", notes.ID)
	}

	later := apitest.EmptyDocument(t, handler, key, "Later notes")
	if _, err := database.Pool.Exec(ctx, `drop table search_term_queue cascade`); err != nil {
		t.Fatalf("drop search_term_queue as the contract step does: %v", err)
	}
	if outcome, err := search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{}); err != nil || outcome.MissingInputs != "search_term_queue.old_search" {
		t.Fatalf("refresh after the contract step dropped the queue: %+v, %v", outcome, err)
	}
	apitest.RemovedDocument(t, handler, later.ID)
}
