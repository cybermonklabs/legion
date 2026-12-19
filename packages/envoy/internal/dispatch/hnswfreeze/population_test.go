package hnswfreeze

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheFreezePopulationHoldsEveryVacuumableTableAndNoSharedCatalog: the population is every
// relation this login may vacuum that holds rows of its own: a plain table, a materialized view, a
// partition and a catalog of this database such as pg_type; never a shared catalog such as
// pg_database, a partitioned parent, which holds no rows, or a temporary table, which belongs to
// its session. The control reads HNSWIndexed over the same fixture: it leaves the plain table out
// and holds the table with an HNSW index, so the population's answer is not the HNSW test's.
func TestTheFreezePopulationHoldsEveryVacuumableTableAndNoSharedCatalog(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table pop_plain (id int)`,
		`create materialized view pop_view as select 1 as one`,
		`create table pop_parted (id int) partition by range (id)`,
		`create table pop_part partition of pop_parted for values from (0) to (10)`,
		`create table pop_hnsw (embedding vector(3))`,
		`create index on pop_hnsw using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	session, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(context.Background()) })
	if _, err := session.Exec(ctx, `create temporary table pop_temp (id int)`); err != nil {
		t.Fatalf("create the temporary table: %v", err)
	}
	var temporary string
	if err := session.QueryRow(ctx, `select 'pop_temp'::regclass::oid::text`).Scan(&temporary); err != nil {
		t.Fatal(err)
	}
	read := func(condition string) map[string]bool {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `select case when c.relpersistence = 't' then 'temporary '||c.relname else n.nspname||'.'||c.relname end, (`+condition+`)
			from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
			where c.oid = any(array['public.pop_plain', 'public.pop_view', 'public.pop_part', 'public.pop_parted',
				'public.pop_hnsw', 'pg_catalog.pg_type', 'pg_catalog.pg_database']::regclass[]::oid[]) or c.oid = $1::oid`, temporary)
		if err != nil {
			t.Fatalf("read the fixture through %s: %v", condition, err)
		}
		got := map[string]bool{}
		for rows.Next() {
			var name string
			var in bool
			if err := rows.Scan(&name, &in); err != nil {
				t.Fatal(err)
			}
			got[name] = in
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(got) != 8 {
			t.Fatalf("read %d of the fixture's 8 relations: %v", len(got), got)
		}
		return got
	}
	want := map[string]bool{
		"public.pop_plain": true, "public.pop_view": true, "public.pop_part": true, "public.pop_hnsw": true,
		"pg_catalog.pg_type": true, "pg_catalog.pg_database": false, "public.pop_parted": false, "temporary pop_temp": false,
	}
	for name, in := range read(FreezePopulation) {
		if in != want[name] {
			t.Errorf("FreezePopulation holds %s = %t, want %t", name, in, want[name])
		}
	}
	hnsw := read(HNSWIndexed)
	if hnsw["public.pop_plain"] || !hnsw["public.pop_hnsw"] {
		t.Errorf("control: HNSWIndexed holds pop_plain = %t and pop_hnsw = %t, want false and true", hnsw["public.pop_plain"], hnsw["public.pop_hnsw"])
	}
}

// TestOldestReadsTheOlderOfATableAndItsToast: once every relation of the database but one table's
// TOAST table is frozen, that table is the oldest relation, at its TOAST table's age, which is
// older than its own relfrozenxid; a read of the main table alone, the control, gives the smaller
// age. Both reads run in one transaction, whose age() reads one stable transaction ID, since the
// other tests' databases on the same server take transaction IDs meanwhile. A session that holds a
// snapshot in the test's database, as an autoanalyze of a catalog the fixture changed does, holds
// back the horizon a VACUUM freezes to, so a freeze can leave another relation at the TOAST table's
// age, which Oldest would then break by name; the fixture freezes again until every other relation
// is younger.
func TestOldestReadsTheOlderOfATableAndItsToast(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	makeToasted(t, ctx, db, "toasty")
	for range 5 {
		if _, err := db.Pool.Exec(ctx, `select pg_current_xact_id()`); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.Pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'm') and c.relpersistence <> 't' and not c.relisshared and c.oid <> 'toasty'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	others, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	freeze := func() bool {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `vacuum (freeze) `+strings.Join(others, ", ")); err != nil {
			t.Fatalf("freeze every other relation: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, `vacuum (freeze, process_toast false) toasty`); err != nil {
			t.Fatalf("freeze toasty's heap alone: %v", err)
		}
		var younger bool
		if err := db.Pool.QueryRow(ctx, `select (select age(t.relfrozenxid) from pg_class c join pg_class t on t.oid = c.reltoastrelid
				where c.oid = 'toasty'::regclass)
			> (select max(greatest(age(c.relfrozenxid), coalesce(age(t.relfrozenxid), 0))) from pg_class c left join pg_class t on t.oid = c.reltoastrelid
				where c.relkind in ('r', 'm') and c.relpersistence <> 't' and not c.relisshared and c.oid <> 'toasty'::regclass)`).Scan(&younger); err != nil {
			t.Fatal(err)
		}
		return younger
	}
	testwait.Eventually(t, "every relation but toasty's TOAST table frozen younger than it", freeze)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	oldest, err := Oldest(ctx, tx)
	if err != nil {
		t.Fatalf("Oldest = %v", err)
	}
	var mainAge, toastAge int64
	if err := tx.QueryRow(ctx, `select age(c.relfrozenxid), age(t.relfrozenxid) from pg_class c join pg_class t on t.oid = c.reltoastrelid
		where c.oid = 'toasty'::regclass`).Scan(&mainAge, &toastAge); err != nil {
		t.Fatal(err)
	}
	if oldest.Name != "public.toasty" || oldest.Age != toastAge {
		t.Errorf("Oldest = %s at %d, want public.toasty at its TOAST table's age %d", oldest.Name, oldest.Age, toastAge)
	}
	if mainAge >= toastAge {
		t.Errorf("control: the main table alone reads age %d, want less than its TOAST table's %d", mainAge, toastAge)
	}
	if oldest.ReadAt.IsZero() {
		t.Error("Oldest's ReadAt is zero, want the moment of the read")
	}
}

// makeToasted creates public.<name>, one row whose 12,800-character body PostgreSQL keeps out of
// line in the table's TOAST table, with autovacuum off on both, and fails the test unless that
// TOAST table holds data.
func makeToasted(t *testing.T, ctx context.Context, db *store.Store, name string) {
	t.Helper()
	ident := pgx.Identifier{name}.Sanitize()
	for _, sql := range []string{
		`create table ` + ident + ` (body text) with (autovacuum_enabled = false, toast.autovacuum_enabled = false)`,
		`alter table ` + ident + ` alter column body set storage external`,
		`insert into ` + ident + ` select string_agg(md5(g::text), '') from generate_series(1, 400) g`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var toasted bool
	if err := db.Pool.QueryRow(ctx, `select pg_relation_size(reltoastrelid) > 0 from pg_class where oid = $1::regclass`, ident).Scan(&toasted); err != nil || !toasted {
		t.Fatalf("the fixture's TOAST table holds data = %t, %v, want true", toasted, err)
	}
}

// TestTheAgeAfterAVacuumIsTheAgeItWasSelectedBy: R3's line compares age_before, the Age the pass
// selected the relation by, the older of its own relfrozenxid and its TOAST table's, with the age
// readFrozen reads after the VACUUM, so readFrozen reads Age too, beside the relation's own
// relfrozenxid, which the line names beside the report's cutoff. With a table's heap frozen and
// its TOAST table not, readFrozen's age is the TOAST table's; the control, the table's own
// relfrozenxid's age, is the smaller. The reads run in one transaction, whose age() reads one
// stable transaction ID.
func TestTheAgeAfterAVacuumIsTheAgeItWasSelectedBy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	makeToasted(t, ctx, db, "toasty_after")
	for range 5 {
		if _, err := db.Pool.Exec(ctx, `select pg_current_xact_id()`); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Eventually(t, "toasty_after's heap frozen younger than its TOAST table", func() bool {
		if _, err := db.Pool.Exec(ctx, `vacuum (freeze, process_toast false) toasty_after`); err != nil {
			t.Fatalf("freeze toasty_after's heap alone: %v", err)
		}
		var younger bool
		if err := db.Pool.QueryRow(ctx, `select age(c.relfrozenxid) < age(t.relfrozenxid) from pg_class c join pg_class t on t.oid = c.reltoastrelid
			where c.oid = 'toasty_after'::regclass`).Scan(&younger); err != nil {
			t.Fatal(err)
		}
		return younger
	})
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var oid uint32
	var ownXID string
	var ownAge, toastAge int64
	if err := tx.QueryRow(ctx, `select c.oid, c.relfrozenxid::text, age(c.relfrozenxid), age(t.relfrozenxid) from pg_class c
		join pg_class t on t.oid = c.reltoastrelid where c.oid = 'toasty_after'::regclass`).Scan(&oid, &ownXID, &ownAge, &toastAge); err != nil {
		t.Fatal(err)
	}
	got, err := readFrozen(ctx, tx, oid)
	if err != nil {
		t.Fatalf("readFrozen = %v", err)
	}
	if got.age != toastAge || got.xid != ownXID {
		t.Errorf("readFrozen = relfrozenxid %s at age %d, want the table's own relfrozenxid %s at its TOAST table's age %d", got.xid, got.age, ownXID, toastAge)
	}
	if ownAge >= toastAge {
		t.Errorf("control: the table's own relfrozenxid reads age %d, want less than its TOAST table's %d", ownAge, toastAge)
	}
}

// TestFreezeMaxAgeIsTheServerSetting: FreezeMaxAge is the server's autovacuum_freeze_max_age, read
// from the server.
func TestFreezeMaxAgeIsTheServerSetting(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	var setting int64
	if err := db.Pool.QueryRow(ctx, `select current_setting('autovacuum_freeze_max_age')::bigint`).Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if got, err := FreezeMaxAge(ctx, db.Pool); err != nil || got != setting {
		t.Errorf("FreezeMaxAge = %d, %v, want %d", got, err, setting)
	}
}
