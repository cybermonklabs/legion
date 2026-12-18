package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

func TestTheBookkeepingTablesKeepTheirRules(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	ctx := t.Context()
	tables := sqlclass.BookkeepingTables()
	var n int
	if err := db.Pool.QueryRow(ctx, `
		select count(*) from pg_class
		where relnamespace = 'public'::regnamespace and relname = any($1) and relkind in ('r', 'p')`,
		tables[:]).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(tables) {
		t.Fatalf("migrated database holds %d of the bookkeeping tables %q", n, tables)
	}
	// A trigger may rewrite the row it fires for: one whose function the generated list does not
	// class as writing (writingSQLFunctions) writes no other table, so the write stays bookkeeping.
	rows, err := db.Pool.Query(ctx, `
		select format('%s has trigger %I running %s', tgrelid::regclass, tgname, tgfoid::regproc), proname
		from pg_trigger
		join pg_class on pg_class.oid = tgrelid
		join pg_proc on pg_proc.oid = tgfoid
		where not tgisinternal and relnamespace = 'public'::regnamespace and relname = any($1)
		union all
		select format('%s has a foreign key %I from %s which writes rows on update or delete',
		              confrelid::regclass, conname, conrelid::regclass), null
		from pg_constraint
		join pg_class as referenced on referenced.oid = confrelid
		join pg_class as referencing on referencing.oid = conrelid
		where contype = 'f' and referenced.relnamespace = 'public'::regnamespace
		  and referenced.relname = any($1)
		  and (confdeltype in ('c', 'n', 'd') or confupdtype in ('c', 'n', 'd'))
		  and (referencing.relnamespace <> 'public'::regnamespace or referencing.relname <> all($1))
		order by 1`, tables[:])
	if err != nil {
		t.Fatal(err)
	}
	type rule struct {
		Offence  string
		Function *string
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rule])
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range found {
		if row.Function != nil {
			if _, writes := writingSQLFunctions[*row.Function]; !writes {
				continue
			}
		}
		t.Error(row.Offence)
	}
}
