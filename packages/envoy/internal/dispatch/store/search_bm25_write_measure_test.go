package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestBM25CountsSyntheticWriteCost compares three trigger policies and a paced fill on a
// disposable database: off (both count triggers disabled), all (search_items_bm25_min_bytes() at
// 0, so every text has counts) and over_4096 (the migration's threshold). Its mixed-size corpus is
// synthetic.
//nolint:paralleltest // it times writes, and the load of other tests on the same server would move the times it reports.
func TestBM25CountsSyntheticWriteCost(t *testing.T) {
	if os.Getenv("DISPATCH_BM25_WRITE_MEASURE") != "1" {
		t.Skip("set DISPATCH_BM25_WRITE_MEASURE=1 to measure synthetic BM25 writes")
	}
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL must name a disposable test database server")
	}
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	const rows = 200
	// The insert trigger writes the counts of the long half; every measurement below rolls back,
	// so each starts from these rows.
	seedSearchItemsExec(t, db, "synthetic corpus", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'comment', lpad(i::text, 6, '0'), '2026-01-01 00:00:00+00'::timestamptz, 'comment', i::text,
		       repeat('orchard trees red blossom harbor river ', case when i % 2 = 0 then 80 else 180 end), ''::tsvector
		from generate_series(1, 200) i`)
	built, err := db.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := db.SearchIndexesReady(ctx)
	if err != nil || !ready {
		t.Fatalf("synthetic corpus needs every search index, ready=%v: %v", ready, err)
	}
	t.Logf("corpus=synthetic rows=%d search_indexes_newly_built=%d all_search_indexes_ready=true", rows, len(built))
	changed, unchanged := make([]searchItem, rows), make([]searchItem, rows)
	for i := range rows {
		number := i + 1
		repetitions := 180
		if number%2 == 0 {
			repetitions = 80
		}
		text := strings.Repeat("orchard trees red blossom harbor river ", repetitions)
		unchanged[i] = searchItem{
			kind: "comment", id: fmt.Sprintf("%06d", number), writtenAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			nodeKind: "comment", nodeID: strconv.Itoa(number), text: text,
		}
		changed[i] = unchanged[i]
		changed[i].text += " update"
	}
	measure := func(label string, change bool) time.Duration {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		switch label {
		case "off":
			if _, err := tx.Exec(ctx, `alter table search_items disable trigger search_items_bm25_counts_insert;
				alter table search_items disable trigger search_items_bm25_counts_update`); err != nil {
				t.Fatal(err)
			}
		case "all":
			if _, err := tx.Exec(ctx, `create or replace function search_items_bm25_min_bytes() returns integer
				language sql immutable parallel safe as $$ select 0 $$`); err != nil {
				t.Fatal(err)
			}
		case "over_4096":
		default:
			t.Fatalf("unknown policy %q", label)
		}
		if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
			t.Fatal(err)
		}
		input := unchanged
		wantWritten := int64(0)
		if change {
			input, wantWritten = changed, rows
		}
		start := time.Now()
		written, err := upsertSearchItems(ctx, tx, input)
		elapsed := time.Since(start)
		if err != nil || written != wantWritten {
			t.Fatalf("%s upsert changed %d rows: %v; want %d", label, written, err, wantWritten)
		}
		var refreshed, missing int
		if err := tx.QueryRow(ctx, `select
			count(*) filter (where c.chunks[1] @@ plainto_tsquery('english', 'update')),
			count(*) filter (where c.kind is null)
			from search_items s left join search_items_bm25_counts c on (c.kind, c.id) = (s.kind, s.id)
			where s.kind = 'comment'`).Scan(&refreshed, &missing); err != nil {
			t.Fatal(err)
		}
		// The short half has no counts but where a changed text under "all" writes them.
		wantRefreshed, wantMissing := 0, rows/2
		if change {
			switch label {
			case "all":
				wantRefreshed, wantMissing = rows, 0
			case "over_4096":
				wantRefreshed = rows / 2
			}
		}
		if refreshed != wantRefreshed || missing != wantMissing {
			t.Fatalf("trigger %s refreshed=%d missing=%d; want %d and %d", label, refreshed, missing, wantRefreshed, wantMissing)
		}
		t.Logf("control: policy=%s refreshed=%d missing=%d of %d rows", label, refreshed, missing, rows)
		t.Logf("corpus=synthetic mixed_80_and_180_repetitions rows=%d operation=worker_upsert changed=%v policy=%s elapsed=%s attempts_per_second=%.1f", rows, change, label, elapsed, float64(rows)/elapsed.Seconds())
		return elapsed
	}
	// Every measurement rolls back. Alternate order and report the median.
	changedDurations := map[string][]time.Duration{"off": nil, "all": nil, "over_4096": nil}
	unchangedDurations := map[string][]time.Duration{"off": nil, "all": nil, "over_4096": nil}
	for _, order := range [][]string{{"off", "all", "over_4096"}, {"over_4096", "off", "all"}, {"all", "over_4096", "off"}} {
		for _, policy := range order {
			changedDurations[policy] = append(changedDurations[policy], measure(policy, true))
			unchangedDurations[policy] = append(unchangedDurations[policy], measure(policy, false))
		}
	}
	for _, set := range []map[string][]time.Duration{changedDurations, unchangedDurations} {
		for _, values := range set {
			slices.Sort(values)
		}
	}
	for _, entry := range []struct {
		name string
		set  map[string][]time.Duration
	}{{"changed", changedDurations}, {"unchanged", unchangedDurations}} {
		without, all, over := entry.set["off"][1], entry.set["all"][1], entry.set["over_4096"][1]
		t.Logf("median_worker_upsert changed=%s off=%s all=%s over_4096=%s ratio_all_over_off=%.3f ratio_over_4096_over_off=%.3f", entry.name, without, all, over, all.Seconds()/without.Seconds(), over.Seconds()/without.Seconds())
	}
	noOp := func(withWhen bool) time.Duration {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if !withWhen {
			if _, err := tx.Exec(ctx, `drop trigger search_items_bm25_counts_update on search_items;
				create trigger search_items_bm25_counts_update after update of text on search_items
				for each row execute function search_items_bm25_counts_write()`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		tag, err := tx.Exec(ctx, `update search_items set text = text where kind = 'comment'`)
		elapsed := time.Since(start)
		if err != nil || tag.RowsAffected() != rows {
			t.Fatalf("no-op update withWhen=%v wrote %d rows: %v", withWhen, tag.RowsAffected(), err)
		}
		var shortNone, longCurrent int
		if err := tx.QueryRow(ctx, `select
			count(*) filter (where octet_length(s.text) <= 4096 and c.kind is null),
			count(*) filter (where octet_length(s.text) > 4096 and c.stamp = search_items_bm25_fingerprint(search_items_bm25_config()))
			from search_items s left join search_items_bm25_counts c on (c.kind, c.id) = (s.kind, s.id)
			where s.kind = 'comment'`).Scan(&shortNone, &longCurrent); err != nil || shortNone != rows/2 || longCurrent != rows/2 {
			t.Fatalf("no-op update withWhen=%v short=%d long=%d: %v", withWhen, shortNone, longCurrent, err)
		}
		t.Logf("control: no-op update with_when=%v short_without_counts=%d long_current=%d elapsed=%s", withWhen, shortNone, longCurrent, elapsed)
		return elapsed
	}
	var withWhen, withoutWhen []time.Duration
	for i := range 3 {
		if i%2 == 0 {
			withWhen, withoutWhen = append(withWhen, noOp(true)), append(withoutWhen, noOp(false))
		} else {
			withoutWhen, withWhen = append(withoutWhen, noOp(false)), append(withWhen, noOp(true))
		}
	}
	slices.Sort(withWhen)
	slices.Sort(withoutWhen)
	if withoutWhen[1] <= withWhen[1] {
		t.Fatalf("no-WHEN control did not cost more: with=%s without=%s", withWhen[1], withoutWhen[1])
	}
	t.Logf("median_noop_update with_when=%s without_when=%s", withWhen[1], withoutWhen[1])
	seedSearchItemsExec(t, db, "mark long synthetic rows stale", `begin;
		update search_items_bm25_counts set stamp = 'stale' where kind = 'comment';
		update search_items_bm25_fill set kind = '', id = '', done = false, force = false, completed_at = null; commit`)
	var before string
	if err := db.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	written, err := db.FillBM25CountsWhen(ctx, nil)
	elapsed := time.Since(start)
	if err != nil || written != rows/2 {
		t.Fatalf("paced fill wrote %d rows want=%d: %v", written, rows/2, err)
	}
	var walBytes float64
	if err := db.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::float8`, before).Scan(&walBytes); err != nil {
		t.Fatal(err)
	}
	t.Logf("corpus=synthetic rows=%d operation=paced_backfill elapsed=%s rows_per_second=%.1f cluster_wal_bytes=%.0f cluster_wal_bytes_per_second=%.1f pacing=batch_duration_sleep", written, elapsed, float64(written)/elapsed.Seconds(), walBytes, walBytes/elapsed.Seconds())
}
