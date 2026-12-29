package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestEveryDatabaseRunsWithoutJIT(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	requireNoJIT := func(what string, row pgx.Row) {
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
	const read = `select s.setting, s.source, coalesce((
		select bool_or(c = 'jit=off')
		from pg_database d
		join pg_db_role_setting r on r.setdatabase = d.oid and r.setrole = 0, unnest(r.setconfig) c
		where d.datname = current_database()), false)
	from pg_settings s where s.name = 'jit'`
	database := Open(t)
	requireNoJIT("Open's clone", database.Pool.QueryRow(ctx, read))
	requireNoJIT("a second pool on Open's clone", SecondProcess(t, database).Pool.QueryRow(ctx, read))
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
	requireNoJIT("OpenFilled's clone", filledClone.Pool.QueryRow(ctx, read))
	requireTemplateNoJIT("the filled template", filled.Key)
	empty := Empty(t)
	copied := CopyOf(t, empty)
	for _, database := range []struct{ what, url string }{{"Empty's database", empty}, {"CopyOf's copy of it", copied}} {
		conn, err := pgx.Connect(ctx, database.url)
		if err != nil {
			t.Fatalf("connect to %s: %v", database.what, err)
		}
		requireNoJIT(database.what, conn.QueryRow(ctx, read))
		if err := conn.Close(ctx); err != nil {
			t.Fatalf("close the connection to %s: %v", database.what, err)
		}
	}
}
