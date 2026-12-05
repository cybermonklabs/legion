package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// windowSnapshots are a window's two snapshots of the buffer cache's counters, an end 1.5 s after
// the first and the second taken 11 s after that end. Between them eval_days found 60 heap blocks
// in the buffers and read 2 from outside them, found 30 of its indexes', 2 of its TOAST table's
// and 1 of its TOAST index's, and read 1 more of its TOAST table's; events found 5; issues and
// delivery_runs counted nothing; eval_range_figures and eval_figure_cuts_stale were made, the
// first finding 40 heap blocks, reading 2 and finding 9 of its index's; a session_titles made in
// the window counted nothing; and a table of the first snapshot was dropped.
func windowSnapshots() (before, after blockSnapshot, end time.Time) {
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	before = blockSnapshot{at: at, database: blocks{1000, 10},
		tables: map[int64]tableBlocks{
			1: {name: "eval_days", heap: blocks{100, 1}, idx: blocks{50, 0}},
			2: {name: "issues", heap: blocks{10, 0}, idx: blocks{4, 0}},
			3: {name: "delivery_runs", heap: blocks{5, 5}, idx: blocks{2, 0}},
			7: {name: "events", heap: blocks{20, 0}},
			8: {name: "dropped", heap: blocks{3, 0}},
		},
		indexes: map[int64]indexBlocks{
			11: {name: "eval_days_pkey", blocks: blocks{50, 0}},
			12: {name: "issues_pkey", blocks: blocks{4, 0}},
		}}
	after = blockSnapshot{at: at.Add(12500 * time.Millisecond), database: blocks{1300, 12},
		tables: map[int64]tableBlocks{
			1: {name: "eval_days", heap: blocks{160, 3}, idx: blocks{80, 0}, toast: blocks{2, 1}, toastIdx: blocks{1, 0}},
			2: {name: "issues", heap: blocks{10, 0}, idx: blocks{4, 0}},
			3: {name: "delivery_runs", heap: blocks{5, 5}, idx: blocks{2, 0}},
			4: {name: "eval_range_figures", heap: blocks{40, 2}, idx: blocks{9, 0}},
			5: {name: "eval_figure_cuts_stale"},
			6: {name: "session_titles"},
			7: {name: "events", heap: blocks{25, 0}},
		},
		indexes: map[int64]indexBlocks{
			11: {name: "eval_days_pkey", blocks: blocks{80, 0}},
			12: {name: "issues_pkey", blocks: blocks{4, 0}},
			14: {name: "eval_range_figures_pkey", blocks: blocks{9, 0}},
		}}
	return before, after, at.Add(1500 * time.Millisecond)
}

// TestACacheWindowCountsTheBlocksEachRelationMovedBetweenItsSnapshots: a window's deltas are each
// count of its second snapshot less the same count of its first, the database's and each
// relation's by its oid. A relation the first snapshot does not hold, made in the window, counts
// from none; one the second does not hold, dropped in it, is left out. A table whose counters did
// not move is left out unless the line names it at zero, as it names delivery_runs (a table the
// Delivery reads read) and eval_figure_cuts_stale (a stored-figure table, by its name); an index
// whose counters did not move is left out.
func TestACacheWindowCountsTheBlocksEachRelationMovedBetweenItsSnapshots(t *testing.T) {
	t.Parallel()
	before, after, _ := windowSnapshots()
	delta := cacheDeltaOf(before, after)
	if delta.database != (blocks{300, 2}) {
		t.Errorf("the window's database blocks are %+v, want 300 hit and 2 read", delta.database)
	}
	tables := []tableBlocks{
		{name: "delivery_runs"},
		{name: "eval_days", heap: blocks{60, 2}, idx: blocks{30, 0}, toast: blocks{2, 1}, toastIdx: blocks{1, 0}},
		{name: "eval_figure_cuts_stale"},
		{name: "eval_range_figures", heap: blocks{40, 2}, idx: blocks{9, 0}},
		{name: "events", heap: blocks{5, 0}},
	}
	if !slices.Equal(delta.tables, tables) {
		t.Errorf("the window's tables are\n%+v\nwant\n%+v", delta.tables, tables)
	}
	indexes := []indexBlocks{{name: "eval_days_pkey", blocks: blocks{30, 0}}, {name: "eval_range_figures_pkey", blocks: blocks{9, 0}}}
	if !slices.Equal(delta.indexes, indexes) {
		t.Errorf("the window's indexes are %+v, want %+v", delta.indexes, indexes)
	}
}

// TestAShareOfNoBlocksIsUnknown: a count prints as hit/read/share, its share hit/(hit+read) to four
// places, and a count of no block prints its share as unknown, not as a division by zero.
func TestAShareOfNoBlocksIsUnknown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		count blocks
		want  string
	}{
		{blocks{}, "0/0/unknown"},
		{blocks{3, 1}, "3/1/0.7500"},
		{blocks{0, 4}, "0/4/0.0000"},
		{blocks{300, 2}, "300/2/0.9934"},
	} {
		if got := row.count.String(); got != row.want {
			t.Errorf("%+v prints %q, want %q", row.count, got, row.want)
		}
	}
}

// TestACacheReadLinePrintsItsOwnStatementsBlocks: a read's cache-read line names the read and
// prints its own statements' shared_blks_hit and shared_blks_read summed from pg_stat_statements,
// with unknown as the share when its statements counted no block.
func TestACacheReadLinePrintsItsOwnStatementsBlocks(t *testing.T) {
	t.Parallel()
	own := ownBlocks([]statement{{queryID: 1, hit: 30, read: 0}, {queryID: 2, hit: 10, read: 10}})
	want := "cache-read case=list-28d own=40/10/0.8000"
	if got := cacheReadLine("case=list-28d", own); got != want {
		t.Errorf("the read's cache-read line is\n%s\nwant\n%s", got, want)
	}

	want = "cache-read case=empty own=0/0/unknown"
	if got := cacheReadLine("case=empty", ownBlocks(nil)); got != want {
		t.Errorf("the empty read's cache-read line is\n%s\nwant\n%s", got, want)
	}
}

// TestTheCacheWindowLinesOfAGroupAndOfAWrite: a group's and a write's cache-window lines name what
// they time, their window ("group" or "write"), how long the window was open and how long after the
// end its after-snapshot was taken, the database's blocks, and each table and index the window
// keeps, a table's TOAST counts where they moved. A window whose counters could not be read, or
// that was not closed, says so in place of them.
func TestTheCacheWindowLinesOfAGroupAndOfAWrite(t *testing.T) {
	t.Parallel()
	before, after, end := windowSnapshots()
	window := cacheWindow{before: &before, after: &after, end: end}
	relations := " table:delivery_runs=heap:0/0/unknown,idx:0/0/unknown" +
		" table:eval_days=heap:60/2/0.9677,idx:30/0/1.0000,toast:2/1/0.6667,toast_idx:1/0/1.0000" +
		" table:eval_figure_cuts_stale=heap:0/0/unknown,idx:0/0/unknown" +
		" table:eval_range_figures=heap:40/2/0.9524,idx:9/0/1.0000" +
		" table:events=heap:5/0/1.0000,idx:0/0/unknown" +
		" index:eval_days_pkey=30/0/1.0000 index:eval_range_figures_pkey=9/0/1.0000"

	want := "cache-window group=paint mode=head window=group window_ms=12500 wait_ms=11000 database=300/2/0.9934" + relations
	if got := cacheWindowLine("group=paint mode=head", "group", window); got != want {
		t.Errorf("the group's line is\n%s\nwant\n%s", got, want)
	}

	want = "cache-window write=move from=a to=b window=write window_ms=12500 wait_ms=11000 database=300/2/0.9934" + relations
	if got := cacheWindowLine("write=move from=a to=b", "write", window); got != want {
		t.Errorf("the write's line is\n%s\nwant\n%s", got, want)
	}

	unread := cacheWindow{before: &before, err: errors.New("connection refused")}
	want = "cache-window group=paint mode=head window=group unread: the buffer cache's counters could not be read, so the window shows nothing: connection refused"
	if got := cacheWindowLine("group=paint mode=head", "group", unread); got != want {
		t.Errorf("the line of a window whose counters were not read is\n%s\nwant\n%s", got, want)
	}

	unclosed := cacheWindow{before: &before}
	want = "cache-window group=held write=move-away window=group unread: the window was not closed, so it shows nothing"
	if got := cacheWindowLine("group=held write=move-away", "group", unclosed); got != want {
		t.Errorf("the line of an unclosed window is\n%s\nwant\n%s", got, want)
	}
}

// TestTheExplainerRunsWithoutJITOnADatabaseThatRunsWithIt: the explainer's connection sends the
// settings every connection Dispatch opens sends at its start, so on a database whose own default
// is jit = on, as the bench's Postgres server's default is, it explains with JIT off, as the
// server's own reads run; a plain connection to the same database, the control, reads jit = on.
// It stays in the simple protocol: a statement with a parameter prepares nothing on it, where it
// prepares one on the plain connection.
func TestTheExplainerRunsWithoutJITOnADatabaseThatRunsWithIt(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set jit = on', current_database()); end $$`); err != nil {
		t.Fatalf("make jit = on the database's own default: %v", err)
	}
	url := database.Pool.Config().ConnString()
	// read answers what one session reads of jit, and how many statements it holds prepared once it
	// has run a statement with a parameter.
	read := func(what string, conn *pgx.Conn) (jit string, prepared int) {
		t.Helper()
		if err := conn.QueryRow(ctx, "show jit").Scan(&jit); err != nil {
			t.Fatalf("%s: show jit: %v", what, err)
		}
		var echoed int
		if err := conn.QueryRow(ctx, "select $1::int", 7).Scan(&echoed); err != nil || echoed != 7 {
			t.Fatalf("%s: a statement with a parameter answered %d and %v, want 7", what, echoed, err)
		}
		if err := conn.QueryRow(ctx, "select count(*) from pg_prepared_statements").Scan(&prepared); err != nil {
			t.Fatalf("%s: count its prepared statements: %v", what, err)
		}
		return jit, prepared
	}

	plainConfig, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatalf("control: parse the test database URL: %v", err)
	}
	delete(plainConfig.RuntimeParams, "jit")
	plainConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	plain, err := pgx.ConnectConfig(ctx, plainConfig)
	if err != nil {
		t.Fatalf("control: connect without Dispatch's settings and with statement caching: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	if jit, prepared := read("control: a plain connection", plain); jit != "on" || prepared == 0 {
		t.Fatalf("control: a plain connection to the database reads jit = %q and holds %d prepared statements, want on and at least one: else the explainer's reads prove nothing",
			jit, prepared)
	}

	explain, err := newExplainer(ctx, url)
	if err != nil {
		t.Fatalf("open the explainer: %v", err)
	}
	t.Cleanup(func() { explain.conn.Close(context.Background()) })
	jit, prepared := read("the explainer", explain.conn)
	if jit != "off" {
		t.Errorf("the explainer's connection reads jit = %q, want off, as every connection Dispatch opens runs", jit)
	}
	if prepared != 0 {
		t.Errorf("the explainer's connection holds %d prepared statements after a statement with a parameter, want none: it runs in the simple protocol", prepared)
	}
}
