package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Every database this package hands a test runs with JIT off, as production's does, and the
// setting is the database's own, not the server's: a server whose own jit were off would answer off
// from its default. Open's clone answers it on its own pool and on a second one, a database Open
// took from its maker (openTaken, through a reserve of the row's own) on its own pool,
// OpenFilled's clone on its own pool, and Empty's database on a connection of its own.
// OpenFilled's clone is of a Filled of this test's own, whose Fill writes one row the clone must
// hold, so the setting read is a clone of that template's, not of Open's. Dispatch's pools send
// jit = off at startup (store.sessionSettings), so a session of Open's and OpenFilled's pools
// reads the setting from the client, and the database's own setting is read from the server's
// catalog (pg_db_role_setting), where WithoutJIT writes it; a server default is never there. Open's
// template and the filled template refuse connections, so each one's own setting is read from the
// catalog too. Open's template is the server's, which TestMain may have found rather than made: a
// process that made it under the same name turned JIT off on its build too, since that step is
// part of what names it (templateForm), and the setting stays with the build through its rename.
func TestEveryDatabaseRunsWithoutJIT(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	requireNoJIT(t, "Open's clone", database.Pool.QueryRow(ctx, jitRead))
	requireNoJIT(t, "a second pool on Open's clone", SecondProcess(t, database).Pool.QueryRow(ctx, jitRead))
	taken, name := openTaken(t, rowReserve(t, 1))
	requireNoJIT(t, "a database Open took from its maker, "+name+",", taken.Pool.QueryRow(ctx, jitRead))
	requireTemplateNoJIT := func(what, key string) {
		t.Helper()
		templates.Lock()
		template := templates.byKey[key].name
		templates.Unlock()
		var templateOff bool
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(bool_or(setting = 'jit=off'), false)
			from pg_database d
			join pg_db_role_setting s on s.setdatabase = d.oid and s.setrole = 0, unnest(s.setconfig) setting
			where d.datname = $1`, template).Scan(&templateOff); err != nil {
			t.Fatalf("read the settings of %s %s: %v", what, template, err)
		}
		if !templateOff {
			t.Errorf("%s %s holds no jit = off of its own (pg_db_role_setting); want the one WithoutJIT writes", what, template)
		}
	}
	requireTemplateNoJIT("Open's template", openKey)
	filled := Filled{Key: t.Name(), Fill: func(ctx context.Context, database *store.Store) error {
		if _, err := database.Pool.Exec(ctx, "create table jit_test_filled (filled boolean not null)"); err != nil {
			return err
		}
		_, err := database.Pool.Exec(ctx, "insert into jit_test_filled values (true)")
		return err
	}}
	filledClone := OpenFilled(t, filled)
	var rows int
	if err := filledClone.Pool.QueryRow(ctx, "select count(*) from jit_test_filled").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("OpenFilled's clone holds %d rows of its Fill (%v); want the 1 its Fill wrote", rows, err)
	}
	requireNoJIT(t, "OpenFilled's clone", filledClone.Pool.QueryRow(ctx, jitRead))
	requireTemplateNoJIT("the filled template", filled.Key)
	conn, err := pgx.Connect(ctx, Empty(t))
	if err != nil {
		t.Fatalf("connect to Empty's database: %v", err)
	}
	requireNoJIT(t, "Empty's database", conn.QueryRow(ctx, jitRead))
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("close the connection to Empty's database: %v", err)
	}
}

// jitRead reads, on a session of a database, the jit setting the session runs with, where the
// setting comes from, and whether the database holds jit = off of its own (pg_db_role_setting),
// where testdb.WithoutJIT writes it.
const jitRead = `select s.setting, s.source, coalesce((
	select bool_or(c = 'jit=off')
	from pg_database d
	join pg_db_role_setting r on r.setdatabase = d.oid and r.setrole = 0, unnest(r.setconfig) c
	where d.datname = current_database()), false)
from pg_settings s where s.name = 'jit'`

// requireNoJIT fails t unless row, jitRead's on what, a database's session, reads jit = off, with
// jit = off set on the database itself.
func requireNoJIT(t *testing.T, what string, row pgx.Row) {
	t.Helper()
	var setting, source string
	var own bool
	if err := row.Scan(&setting, &source, &own); err != nil {
		t.Fatalf("read jit on %s: %v", what, err)
	}
	if setting != "off" || !own {
		t.Errorf("%s runs with jit = %s, from the %s, and the database holds jit = off of its own: %t; want off, set on the database", what, setting, source, own)
	}
}
