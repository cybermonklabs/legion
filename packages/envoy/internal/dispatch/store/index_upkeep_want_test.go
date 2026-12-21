package store

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"
)

// TestAWantMarksARecordedTableWithItsTransaction (cf-want): a want of a table the record holds no row
// of answers false and records nothing, and so does a want of a recorded table with no valid HNSW
// index. A want of a recorded table with a graph answers true and records, once its transaction
// commits, one row with that transaction's ID and its start; a second want in the same transaction
// adds no row; a want whose transaction rolls back leaves no row; and a want of a later transaction
// adds its own row beside the first.
func TestAWantMarksARecordedTableWithItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.Pool.Exec(ctx, `create table want_t (id int primary key, embedding vector(3));
		create index want_t_graph on want_t using hnsw (embedding vector_l2_ops);
		create table bare_t (id int primary key);
		insert into index_upkeep_tables (table_name, first_seen_option_off) values ('public.want_t', false), ('public.bare_t', false)`); err != nil {
		t.Fatal(err)
	}
	type row struct {
		xid string
		at  time.Time
	}
	read := func(table string) []row {
		t.Helper()
		rows, err := s.Pool.Query(ctx, `select wanted_xid::text, wanted_at from index_upkeep_wants where table_name = $1 order by wanted_xid`, table)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var read []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.xid, &r.at); err != nil {
				t.Fatal(err)
			}
			read = append(read, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return read
	}
	want := func(table string, times int, commit bool) (bool, row) {
		t.Helper()
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var recorded bool
		for range times {
			if recorded, err = WantIndexUpkeep(ctx, tx, table); err != nil {
				t.Fatalf("WantIndexUpkeep(%s) = %v", table, err)
			}
		}
		var r row
		if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text, now()`).Scan(&r.xid, &r.at); err != nil {
			t.Fatal(err)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return recorded, r
	}

	for _, table := range []string{"public.absent_t", "public.bare_t"} {
		if recorded, _ := want(table, 1, true); recorded || len(read(table)) != 0 {
			t.Errorf("a want of %s, which the upkeep does not hold, answered %t and left the rows %v, want false and none", table, recorded, read(table))
		}
	}
	if recorded, _ := want("public.want_t", 1, false); !recorded || len(read("public.want_t")) != 0 {
		t.Errorf("a want whose transaction rolled back answered %t and left the rows %v, want true and none", recorded, read("public.want_t"))
	}
	recorded, first := want("public.want_t", 2, true)
	if got := read("public.want_t"); !recorded || !slices.Equal(got, []row{first}) {
		t.Fatalf("two wants in one committed transaction answered %t and left the rows %v, want one row with its transaction's ID and start %v",
			recorded, got, first)
	}
	_, second := want("public.want_t", 1, true)
	if got := read("public.want_t"); !slices.Equal(got, []row{first, second}) {
		t.Errorf("a want of a later transaction left the rows %v, want the first's row and its own, %v", got, []row{first, second})
	}
}

// TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs (cf-want): a table's clean horizon is the
// least horizon the record keeps for its valid HNSW indexes, each matched by its OID and its file
// node: two graphs whose horizons are h and h + 100, both past 2^32, give h, whatever btree index
// the table has. A graph with no recorded horizon beside a graph with one, a graph the record holds
// no row of, a graph whose record names another OID, and a graph whose record names another file
// node, as a rewrite that keeps the OID leaves it, each leave the table with no clean horizon; a
// retired graph counts for nothing; a table with no graph has none.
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
		if _, err := s.Pool.Exec(ctx, `insert into index_upkeep (index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del,
			baseline_at, rebuild_horizon, rebuild_filenode)
			select $1::text, 'public.hz_t', c.oid, 0, 0, 0, 0, now(), $2::text::xid8, c.relfilenode from pg_class c where c.oid = $1::text::regclass
			on conflict (index_name) do update set index_oid = excluded.index_oid, rebuild_horizon = excluded.rebuild_horizon,
				rebuild_filenode = excluded.rebuild_filenode`, index, text); err != nil {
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
		t.Errorf("a graph with horizon %d beside a graph the record holds no row of gives the clean horizon %d, want none", hb, got)
	}
	record("public.hz_t_b", nil)
	if got, ok := horizon("public.hz_t", none); ok {
		t.Errorf("a graph with horizon %d beside a graph with no horizon gives the clean horizon %d, want none", hb, got)
	}
	record("public.hz_t_b", &ha)
	if got, ok := horizon("public.hz_t", none); !ok || got != h {
		t.Errorf("two graphs with recorded horizons %d and %d give %d, %t, want %d", hb, h, got, ok, h)
	}
	if got, ok, err := IndexUpkeepCleanHorizon(ctx, s.Pool, "public.hz_t"); err != nil || !ok || got != h {
		t.Errorf("IndexUpkeepCleanHorizon gives %d, %t, %v, want %d, as the store's retired list names none of the graphs", got, ok, err, h)
	}
	retiredB := func(name string) bool { return name == "public.hz_t_b" }
	if got, ok := horizon("public.hz_t", retiredB); !ok || got != hb {
		t.Errorf("with public.hz_t_b retired the clean horizon is %d, %t, want %d, public.hz_t_a's", got, ok, hb)
	}
	for what, change := range map[string]string{
		"OID":       `update index_upkeep set index_oid = (index_oid::bigint + 1)::oid where index_name = 'public.hz_t_b'`,
		"file node": `update index_upkeep set rebuild_filenode = (rebuild_filenode::bigint + 1)::oid where index_name = 'public.hz_t_b'`,
	} {
		record("public.hz_t_b", &ha)
		if _, err := s.Pool.Exec(ctx, change); err != nil {
			t.Fatal(err)
		}
		if got, ok := horizon("public.hz_t", none); ok {
			t.Errorf("with public.hz_t_b's record naming another %s the clean horizon is %d, want none", what, got)
		}
	}
	if got, ok := horizon("public.plain_t", none); ok {
		t.Errorf("a table with no graph has the clean horizon %d, want none", got)
	}
}
