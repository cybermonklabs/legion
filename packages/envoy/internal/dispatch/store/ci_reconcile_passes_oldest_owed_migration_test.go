package store

import (
	"context"
	"testing"
	"time"
)

// ciReconcilePassesOldestOwedVersion adds ci_reconcile_passes' owed_read_at, oldest_owed_event_at
// and owed_undated: what a CI reconcile pass found owed a CI read, which every process's database
// sampler serves.
const ciReconcilePassesOldestOwedVersion = 20261218172619

// TestTheOldestOwedColumnsAddNothingTheReleaseBeforeReads runs the shipped files: a pass row that
// had ended and one still running, both stored before the migration, read the three columns null
// after it with every other column as it was; the release before's own statements
// (cireconcile's insertPass, updatePass, prunePasses, recentPasses and passesWithin), which name
// none of the three, still insert, close, prune and read rows and leave the three null in the rows
// they write; and each column is nullable, with no default, of the type the sampler scans.
func TestTheOldestOwedColumnsAddNothingTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, ciReconcilePassesOldestOwedVersion-1)
	const instance = "00000000-0000-4000-8000-000000000001"
	var ended, running int64
	if err := store.Pool.QueryRow(ctx, `
		insert into ci_reconcile_passes (instance, started_at, ended_at, outcome, rest_requests, records, heads, heads_known)
		values ($1, now() - interval '10 minutes', now() - interval '9 minutes', 'complete', 4, 3, 2, 5)
		returning id`, instance).Scan(&ended); err != nil {
		t.Fatalf("store an ended pass row: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `insert into ci_reconcile_passes (instance, started_at) values ($1, now()) returning id`, instance).Scan(&running); err != nil {
		t.Fatalf("store a running pass row: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, ciReconcilePassesOldestOwedVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", ciReconcilePassesOldestOwedVersion, err)
	}

	type passRow struct {
		outcome                   *string
		heads, known              *int
		owedReadAt, oldestOwed    *time.Time
		owedUndated               *int
		endedAtSet, countsCarried bool
	}
	read := func(id int64) passRow {
		t.Helper()
		var row passRow
		if err := store.Pool.QueryRow(ctx, `
			select outcome, heads, heads_known, owed_read_at, oldest_owed_event_at, owed_undated, ended_at is not null, records is not distinct from 3
			from ci_reconcile_passes where id = $1`, id).Scan(&row.outcome, &row.heads, &row.known,
			&row.owedReadAt, &row.oldestOwed, &row.owedUndated, &row.endedAtSet, &row.countsCarried); err != nil {
			t.Fatalf("read pass row %d: %v", id, err)
		}
		return row
	}
	unmeasured := func(why string, row passRow) {
		t.Helper()
		if row.owedReadAt != nil || row.oldestOwed != nil || row.owedUndated != nil {
			t.Errorf("%s reads owed_read_at %v, oldest_owed_event_at %v, owed_undated %v; want all three null",
				why, row.owedReadAt, row.oldestOwed, row.owedUndated)
		}
	}
	if row := read(ended); row.outcome == nil || *row.outcome != "complete" || row.heads == nil || *row.heads != 2 ||
		row.known == nil || *row.known != 5 || !row.endedAtSet || !row.countsCarried {
		t.Errorf("the ended row after the migration: outcome %v, heads %v of %v, ended %v, records kept %v; want complete, 2 of 5, ended, kept",
			row.outcome, row.heads, row.known, row.endedAtSet, row.countsCarried)
	} else {
		unmeasured("the row that had ended before the migration", row)
	}
	if row := read(running); row.outcome != nil || row.endedAtSet {
		t.Errorf("the running row after the migration: outcome %v, ended %v; want no outcome and no end", row.outcome, row.endedAtSet)
	} else {
		unmeasured("the row still running at the migration", row)
	}

	// The release before's statements, word for word as it sends them.
	var inserted int64
	if err := store.Pool.QueryRow(ctx, `
	insert into ci_reconcile_passes (instance, started_at) values ($1, now())
	returning id`, instance).Scan(&inserted); err != nil {
		t.Fatalf("the release before's insert: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
	update ci_reconcile_passes set
		ended_at = now(),
		outcome = $2,
		rest_requests = $3,
		records = $4,
		heads = $5,
		heads_known = $6
	where id = $1`, inserted, "deadline", 7, 1, 1, 2); err != nil {
		t.Fatalf("the release before's update: %v", err)
	}
	if row := read(inserted); row.outcome == nil || *row.outcome != "deadline" || row.heads == nil || *row.heads != 1 {
		t.Errorf("the release before's row: outcome %v, heads %v; want deadline and 1", row.outcome, row.heads)
	} else {
		unmeasured("the row the release before inserted and closed", row)
	}
	if _, err := store.Pool.Exec(ctx, `delete from ci_reconcile_passes where started_at < now() - make_interval(secs => $1)`, (48 * time.Hour).Seconds()); err != nil {
		t.Fatalf("the release before's prune: %v", err)
	}
	countRows := func(statement string, args ...any) int {
		t.Helper()
		rows, err := store.Pool.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("the release before's read: %v", err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			count++
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("the release before's read: %v", err)
		}
		return count
	}
	if got := countRows(`
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at > now() - make_interval(secs => $2)
	order by p.started_at desc, p.id desc`, (15 * time.Second).Seconds(), (24 * time.Hour).Seconds()); got != 3 {
		t.Errorf("the release before's read of the last day answers %d rows, want the 3 stored", got)
	}
	if got := countRows(`
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false),
	       p.id = (select n.id from ci_reconcile_passes n order by n.started_at desc, n.id desc limit 1)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at >= coalesce($2::timestamptz, now() - make_interval(secs => $4))
	  and ($3::timestamptz is null or p.started_at < $3)
	order by p.started_at desc, p.id desc`, (15 * time.Second).Seconds(), nil, nil, (24 * time.Hour).Seconds()); got != 3 {
		t.Errorf("the release before's read of a window answers %d rows, want the 3 stored", got)
	}

	for _, want := range []struct{ column, dataType string }{
		{"owed_read_at", "timestamp with time zone"},
		{"oldest_owed_event_at", "timestamp with time zone"},
		{"owed_undated", "integer"},
	} {
		var dataType, isNullable, columnDefault string
		if err := store.Pool.QueryRow(ctx, `
			select data_type, is_nullable, coalesce(column_default, '')
			from information_schema.columns
			where table_schema = 'public' and table_name = 'ci_reconcile_passes' and column_name = $1
		`, want.column).Scan(&dataType, &isNullable, &columnDefault); err != nil {
			t.Fatalf("read information_schema.columns for ci_reconcile_passes.%s: %v", want.column, err)
		}
		if dataType != want.dataType || isNullable != "YES" || columnDefault != "" {
			t.Errorf("ci_reconcile_passes.%s = (type %q, nullable %q, default %q), want (%s, YES, no default)",
				want.column, dataType, isNullable, columnDefault, want.dataType)
		}
	}
}
