//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// TestALoginThatReadsTheDatabaseKeepsEveryRowWhileNothingIsPrivate counts the rows of every table with row security as the
// tables' owner, whom no policy judges, and as each kind of login that reads or dumps the database. pg_dump
// --enable-row-security leaves out the rows that a policy hides and names none of them. The parsed trees of texts are not counted:
// their table takes no row before a server has made a partition.
func TestALoginThatReadsTheDatabaseKeepsEveryRowWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	tables := readNames(t, database.Pool, `select relname::text from pg_class where relnamespace = 'public'::regnamespace
		and relkind in ('r', 'p') and relrowsecurity and relname <> all(array['text_trees', 'text_trees_legacy']) order by 1`)
	for _, asked := range []string{"projects", "project_privacy_preparations"} {
		if !slices.Contains(tables, asked) {
			t.Fatalf("%s has no row security, so this test does not show that a read login finds a private project past it", asked)
		}
	}
	seedContentProjects(t, database)
	seedContentCatalog(t, database, tables)
	changeRow(t, database, `insert into going_events (request_id, sequence, name, data)
		select id, 9000 + ordinal, name, '{"kind":"issue","id":"KEYCASE-1"}'
		from (select id from going_requests order by id limit 1) run, (values (1, 'item'), (2, 'run')) event(ordinal, name)`)

	tx := rankReadersTx(t, database)
	rankReadersExec(t, tx, `create role dispatch_dump_reader nologin`)
	for _, direction := range []string{"down", "up"} {
		file, err := migrationFiles.ReadFile("migrations/20261229080403_role_for_build_step_two." + direction + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pgxConnOf(tx).Exec(t.Context(), string(file)); err != nil {
			t.Fatalf("run the %s file of dispatch_privacy_active: %v", direction, err)
		}
	}
	const reader, limited, dump = "dispatch_reader", "dispatch_row_limited", "dispatch_dump_reader"
	logins := map[string][]string{
		"wide": {reader}, "narrow": {limited}, "wide_dump": {reader, dump}, "narrow_dump": {limited, dump}, "other": nil,
	}
	suffix := randomDatabaseSuffix(t)
	for name, roles := range logins {
		login := "counts_" + name + "_" + suffix
		rankReadersExec(t, tx, `create role `+login+` nologin nosuperuser nobypassrls;
			grant usage on schema public to `+login+`; grant select on all tables in schema public to `+login+`;
			grant `+login+` to current_user with set true, inherit false`)
		for _, role := range roles {
			rankReadersExec(t, tx, `grant `+role+` to `+login)
		}
	}
	as := func(login string, read func(pgx.Tx)) {
		t.Helper()
		nested, err := tx.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = nested.Rollback(context.WithoutCancel(t.Context())) }()
		if login != "" {
			rankReadersExec(t, nested, `set local role counts_`+login+`_`+suffix)
		}
		read(nested)
	}
	counts := make([]string, len(tables))
	for i, table := range tables {
		counts[i] = `select ` + QuoteLiteral(table) + `, count(*) from ` + pgx.Identifier{"public", table}.Sanitize()
	}
	count := func(login string) map[string]int {
		t.Helper()
		held, name, number := map[string]int{}, "", 0
		as(login, func(tx pgx.Tx) {
			rows, err := tx.Query(t.Context(), strings.Join(counts, " union all "))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pgx.ForEachRow(rows, []any{&name, &number}, func() error { held[name] = number; return nil }); err != nil {
				t.Fatalf("the login %q counts every table: %v", login, err)
			}
		})
		return held
	}

	for _, state := range []struct {
		name, visibility, preparation string
		private                       bool
	}{
		{"every project is public", "public", "cancelled", false},
		{"a project is private", "private", "cancelled", true},
		{"a project is being made private", "public", "preparing", true},
	} {
		rankReadersExec(t, tx, `update projects set visibility = 'public';
			update projects set visibility = '`+state.visibility+`', owner = 'carol' where key = 'SEEDB';
			update project_privacy_preparations set state = '`+state.preparation+`'`)
		as("wide_dump", func(tx pgx.Tx) {
			rankReadersExec(t, tx, `set local row_security = off`)
			var private bool
			if err := tx.QueryRow(t.Context(), `select public.dispatch_privacy_active()`).Scan(&private); err != nil || private != state.private {
				t.Errorf("%s: a dump asks whether something is private and hears %t (%v), want %t", state.name, private, err, state.private)
			}
		})
		held := count("")
		for _, table := range tables {
			if held[table] == 0 {
				t.Errorf("%s: %s holds no row, so its count shows nothing", state.name, table)
			}
		}
		var others int
		if err := tx.QueryRow(t.Context(), `select count(*) from going_events where name <> 'item'`).Scan(&others); err != nil || others == 0 || others == held["going_events"] {
			t.Fatalf("%s: %d of %d rows of going_events name no item (%v), want some of both", state.name, others, held["going_events"], err)
		}
		for _, name := range slices.Sorted(maps.Keys(logins)) {
			var lost, want []string
			for table, number := range count(name) {
				if number != held[table] {
					lost = append(lost, fmt.Sprintf("%s %d of %d", table, number, held[table]))
				}
			}
			slices.Sort(lost)
			if state.private && len(logins[name]) == 1 {
				want = []string{fmt.Sprintf("going_events %d of %d", others, held["going_events"]),
					fmt.Sprintf("going_request_posts 0 of %d", held["going_request_posts"]),
					fmt.Sprintf("going_request_sources 0 of %d", held["going_request_sources"])}
			}
			if !slices.Equal(lost, want) {
				t.Errorf("%s: a login with the roles %v reads less than the owner in %q, want %q. dispatch_read_logins_evidence asks projects and "+
					"project_privacy_preparations with the rights of the login that reads, so a rule that hides a private project from a read role also ends the limit",
					state.name, logins[name], lost, want)
			}
		}
	}
}
