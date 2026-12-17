package store

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// TestAWantMarksARecordedTableWithItsTransaction (cf-want): a want of a table the record holds no row
// of answers false and writes nothing. A want of a recorded table answers true and records, once its
// transaction commits, that transaction's ID and its time; a want whose transaction rolls back leaves
// nothing; a later want while one is pending keeps the older transaction's ID and time.
func TestAWantMarksARecordedTableWithItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.Pool.Exec(ctx, `create table want_t (id int primary key);
		insert into index_upkeep_tables (table_name, first_seen_option_off) values ('public.want_t', false)`); err != nil {
		t.Fatal(err)
	}
	read := func() (*string, *time.Time) {
		t.Helper()
		var wanted *string
		var at *time.Time
		if err := s.Pool.QueryRow(ctx, `select wanted_xid::text, wanted_at from index_upkeep_tables where table_name = 'public.want_t'`).Scan(&wanted, &at); err != nil {
			t.Fatal(err)
		}
		return wanted, at
	}
	want := func(table string, commit bool) (bool, string, time.Time) {
		t.Helper()
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		recorded, err := WantIndexUpkeep(ctx, tx, table)
		if err != nil {
			t.Fatalf("WantIndexUpkeep(%s) = %v", table, err)
		}
		var xid string
		var now time.Time
		if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text, now()`).Scan(&xid, &now); err != nil {
			t.Fatal(err)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return recorded, xid, now
	}

	if recorded, _, _ := want("public.absent_t", true); recorded {
		t.Error("a want of a table the record holds no row of answered true")
	}
	var rows int
	if err := s.Pool.QueryRow(ctx, `select count(*) from index_upkeep_tables`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("after a want of an unrecorded table the record holds %d table row(s), %v, want the one it held", rows, err)
	}
	if recorded, _, _ := want("public.want_t", false); !recorded {
		t.Error("a want of a recorded table answered false")
	}
	if wanted, at := read(); wanted != nil || at != nil {
		t.Errorf("a want whose transaction rolled back left the want %v at %v, want none", wanted, at)
	}
	recorded, first, firstAt := want("public.want_t", true)
	if wanted, at := read(); !recorded || wanted == nil || *wanted != first || at == nil || !at.Equal(firstAt) {
		t.Fatalf("a committed want answered %t and left the want %v at %v, want its transaction's ID %s and time %v", recorded, wanted, at, first, firstAt)
	}
	recorded, second, _ := want("public.want_t", true)
	if wanted, at := read(); !recorded || second == first || wanted == nil || *wanted != first || at == nil || !at.Equal(firstAt) {
		t.Errorf("a second want, by transaction %s, left the want %v at %v, want the first's %s at %v", second, wanted, at, first, firstAt)
	}
}

// TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs (cf-want): a table's clean horizon is the
// least horizon the record keeps for its valid HNSW indexes, each matched by its OID: two graphs
// whose horizons are h and h + 100, both past 2^32, give h, whatever btree index the table has. A
// graph with no recorded horizon, a graph whose record names another OID, and a graph the record
// holds no row of each leave the table with no clean horizon; a retired graph counts for nothing; a
// table with no graph has none.
func TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.Pool.Exec(ctx, `create table hz_t (id int primary key, kind text, embedding vector(3));
		create index hz_t_a on hz_t using hnsw (embedding vector_l2_ops) where kind = 'a';
		create index hz_t_b on hz_t using hnsw (embedding vector_l2_ops) where kind = 'b';
		create index hz_t_kind on hz_t (kind);
		create table plain_t (id int primary key)`); err != nil {
		t.Fatal(err)
	}
	const h = uint64(1)<<32 + 7
	record := func(index string, horizon *uint64) {
		t.Helper()
		var text *string
		if horizon != nil {
			printed := strconv.FormatUint(*horizon, 10)
			text = &printed
		}
		if _, err := s.Pool.Exec(ctx, `insert into index_upkeep (index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, baseline_at, rebuild_horizon)
			values ($1, 'public.hz_t', ('public.' || substr($1, 8))::regclass::oid, 0, 0, 0, 0, now(), $2::text::xid8)
			on conflict (index_name) do update set index_oid = excluded.index_oid, rebuild_horizon = excluded.rebuild_horizon`, index, text); err != nil {
			t.Fatal(err)
		}
	}
	horizon := func(table string, retired func(string) bool) (uint64, bool) {
		t.Helper()
		got, ok, err := indexUpkeepCleanHorizon(ctx, s.Pool, table, retired)
		if err != nil {
			t.Fatalf("the clean horizon of %s: %v", table, err)
		}
		return got, ok
	}
	none := func(string) bool { return false }
	ha, hb := h, h+100

	record("public.hz_t_a", &hb)
	if got, ok := horizon("public.hz_t", none); ok {
		t.Errorf("with public.hz_t_b in no row of the record the clean horizon is %d, want none", got)
	}
	record("public.hz_t_b", nil)
	if got, ok := horizon("public.hz_t", none); ok {
		t.Errorf("with public.hz_t_b's horizon unknown the clean horizon is %d, want none", got)
	}
	record("public.hz_t_b", &ha)
	if got, ok := horizon("public.hz_t", none); !ok || got != h {
		t.Errorf("two graphs with recorded horizons %d and %d give %d, %t, want %d", hb, h, got, ok, h)
	}
	if got, ok := IndexUpkeepCleanHorizon(ctx, s.Pool, "public.hz_t"); !ok || got != h {
		t.Errorf("IndexUpkeepCleanHorizon gives %d, %t, want %d, as the store's retired list names none of the graphs", got, ok, h)
	}
	retiredB := func(name string) bool { return name == "public.hz_t_b" }
	if got, ok := horizon("public.hz_t", retiredB); !ok || got != hb {
		t.Errorf("with public.hz_t_b retired the clean horizon is %d, %t, want %d, public.hz_t_a's", got, ok, hb)
	}
	if _, err := s.Pool.Exec(ctx, `update index_upkeep set index_oid = index_oid + 1 where index_name = 'public.hz_t_b'`); err != nil {
		t.Fatal(err)
	}
	if got, ok := horizon("public.hz_t", none); ok {
		t.Errorf("with public.hz_t_b's record naming another OID the clean horizon is %d, want none", got)
	}
	if got, ok := horizon("public.plain_t", none); ok {
		t.Errorf("a table with no graph has the clean horizon %d, want none", got)
	}
}
