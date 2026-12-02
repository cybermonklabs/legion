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
	rows, err := db.Pool.Query(ctx, `
		select format('%s has trigger %I', tgrelid::regclass, tgname)
		from pg_trigger
		join pg_class on pg_class.oid = tgrelid
		where not tgisinternal and relnamespace = 'public'::regnamespace and relname = any($1)
		union all
		select format('%s has a foreign key %I from %s which writes rows on update or delete',
		              confrelid::regclass, conname, conrelid::regclass)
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
	offences, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, offence := range offences {
		t.Error(offence)
	}
}
