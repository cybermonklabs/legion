package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestACopyLeavesNoReplacedValueInTheStatistics plants a value in a table and in a partitioned table
// that the scrub empties, in one that it rewrites and in one whose value the shift alone replaces, and
// analyzes the source as a restore does. PostgreSQL's statistics then hold each of them, those of an
// index on an expression, of a statistics object and of the partitioned table's parent too. After a copy
// in one run they hold none, nor after each part of a copy in two, whose runs stopped at the statistics
// and went on. Each table with rows has statistics.
func TestACopyLeavesNoReplacedValueInTheStatistics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const emptied, rewritten, shifted = "marker of an emptied table", "marker of a rewritten table", "marker of a shifted session title"
	parts := storetest.Open(t)
	writeResumeCopySource(t, parts)
	writeSmallCopySource(t, parts, "PRVA", 3)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := parts.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into going_requests (author, project, words, ends_at)
		select '{"kind":"user","id":"alice"}', 'PRVA', $1, now() + interval '1 hour' from generate_series(1, 3)`, emptied)
	exec(`create index loadtest_words on going_requests (lower(words))`)
	exec(`create statistics loadtest_words_by_project on project, words from going_requests`)
	if err := store.EnsureTextTreePartition(ctx, parts.Pool, 1); err != nil {
		t.Fatal(err)
	}
	exec(`insert into text_trees (sum, mode, version, tree) select sha256(n::text::bytea), 0, 1, convert_to($1, 'UTF8') from generate_series(1, 3) n`, emptied)
	var partition string
	if err := parts.Pool.QueryRow(ctx, `select distinct tableoid::regclass::text from text_trees where version = 1`).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	exec(`update issues set title = $1 where project_key = 'PRVA'`, rewritten)
	exec(`update session_titles set title = $1`, shifted)
	exec(`analyze`)
	if held := statisticsHolding(t, parts, emptied, rewritten, shifted); !containsAll(held, emptied+" in going_requests.words", emptied+" in loadtest_words.lower",
		emptied+" in loadtest_words_by_project", emptied+" in text_trees.tree", emptied+" in "+partition+".tree",
		rewritten+" in issues.title", shifted+" in session_titles.title") {
		t.Fatalf("premise: the source's statistics hold the markers in %q, want each of them", held)
	}

	opts := copyOptions{CopyID: "statistics", Multiple: 2, PrivateProjects: []string{"PRVA"}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	whole := storetest.Twin(t, parts)
	renewed := func(what string, database *store.Store, replaced ...string) {
		t.Helper()
		if held := statisticsHolding(t, database, replaced...); len(held) > 0 {
			t.Errorf("after %s the statistics hold %q", what, held)
		}
		if without := tablesWithoutStatistics(t, database); len(without) > 0 {
			t.Errorf("after %s these tables have rows and no statistics: %q", what, without)
		}
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, whole), opts); err != nil {
		t.Fatalf("the copy in one run: %v", err)
	}
	renewed("a copy in one run", whole, emptied, rewritten, shifted)

	if err := (copyProgress{pool: parts.Pool, copyID: opts.CopyID}).ensure(ctx); err != nil {
		t.Fatal(err)
	}
	stoppedAndResumed := func(what, step string, opts copyOptions) {
		t.Helper()
		exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> ` + store.QuoteLiteral(step) + ` or table_name <> 'public.going_requests')`)
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, parts), opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
			t.Fatalf("%s ended with %v, want the stop at its statistics", what, err)
		}
		exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, parts), opts); err != nil {
			t.Fatalf("%s, gone on with: %v", what, err)
		}
	}
	scrub := opts
	scrub.ScrubOnly, scrub.Multiple, scrub.Probe = true, 0, ownServerProbe{pgCopyProbe: pgCopyProbe{pool: parts.Pool}}
	stoppedAndResumed("the scrub alone", copyStepScrubStatistics, scrub)
	renewed("the scrub alone", parts, emptied, rewritten)
	opts.Multiple = 1
	stoppedAndResumed("the multiply of the scrubbed copy", copyStepStatistics, opts)
	renewed("the multiply of the scrubbed copy", parts, emptied, rewritten, shifted)
	var objects int
	if err := parts.Pool.QueryRow(ctx, `select count(*) from pg_statistic_ext where stxname = 'loadtest_words_by_project'`).Scan(&objects); err != nil || objects != 1 {
		t.Errorf("the copy holds %d of the source's statistics object, %v; want it kept", objects, err)
	}
}

func containsAll(held []string, wanted ...string) bool {
	return !slices.ContainsFunc(wanted, func(one string) bool { return !slices.Contains(held, one) })
}

// statisticsHolding names each place of PostgreSQL's statistics that holds one of values, as text or, for
// a bytea column, as its bytes in hex.
func statisticsHolding(t *testing.T, database *store.Store, values ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select distinct v.value || ' in ' || held.place
		from unnest($1::text[]) v (value) join (
			select tablename || '.' || attname, s::text from pg_stats s
			union all select statistics_name, s::text from pg_stats_ext s
			union all select statistics_name, s::text from pg_stats_ext_exprs s) held (place, text)
			on strpos(held.text, v.value) > 0 or strpos(held.text, encode(convert_to(v.value, 'UTF8'), 'hex')) > 0 order by 1`, values)
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func tablesWithoutStatistics(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select relname::text from pg_class c where relnamespace = 'public'::regnamespace and relkind = 'r'
		and not exists (select from pg_stats s where s.schemaname = 'public' and s.tablename = c.relname) order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(tables, func(table string) bool {
		var filled bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from public.`+quoteIdent(table)+`)`).Scan(&filled); err != nil {
			t.Fatal(err)
		}
		return !filled
	})
}
