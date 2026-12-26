package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func hideCursorFillProgress(t *testing.T, database *Store, fill cursorFillCase) {
	t.Helper()
	relation := pgx.Identifier{"public", fill.fill.table}.Sanitize()
	execFixture(t, t.Context(), database, "hide raw fill progress", `
		alter table `+relation+` enable row level security;
		create policy completion_read_probe on `+relation+` as restrictive to dispatch_app
		using (false) with check (false)`)
}

func TestCursorFillCompletionReadsOnlyBooleansFromHiddenProgress(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedIssuePolicy(t, database)
	for _, fill := range cursorFillCases {
		hideCursorFillProgress(t, database, fill)
		execFixture(t, ctx, database, "set a private fill cursor", `update `+fill.fill.table+` set cursor = $1`, "private-"+fill.name)
	}
	pool, err := OpenRequestPool(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	request := &Store{Pool: pool}
	viewer := WithViewer(ctx, Viewer{Person: "alice", Sees: []string{"PUB"}})
	for selected := -1; selected < len(cursorFillCases); selected++ {
		for index, fill := range cursorFillCases {
			execFixture(t, ctx, database, "set independent fill completion", `update `+fill.fill.table+` set done = $1`, index == selected)
		}
		for index, fill := range cursorFillCases {
			want := index == selected
			for _, caller := range []struct {
				name     string
				database *Store
				ctx      context.Context
			}{
				{"request", request, viewer},
				{"owner", database, ctx},
				{"system work", request, WithSystemWork(ctx)},
			} {
				if done, err := fill.done(caller.database, caller.ctx); err != nil || done != want {
					t.Fatalf("%s reading %s with completed fill %d: done=%t error=%v, want %t", caller.name, fill.name, selected, done, err, want)
				}
			}
			var raw int
			var role string
			if err := pool.QueryRow(viewer, `select current_user::text, (select count(*) from public.`+fill.fill.table+`)`).Scan(&role, &raw); err != nil || role != RequestRole || raw != 0 {
				t.Fatalf("%s raw progress: role=%q rows=%d error=%v, want dispatch_app and no rows", fill.name, role, raw, err)
			}
		}
		policyIssueKeys(t, viewer, pool, []string{"PUB-1"})
	}
	canceled, cancel := context.WithCancel(viewer)
	cancel()
	for _, fill := range cursorFillCases {
		if done, err := fill.done(request, ctx); done || !errors.Is(err, ErrNoViewer) {
			t.Errorf("%s without a viewer: done=%t error=%v, want ErrNoViewer", fill.name, done, err)
		}
		if done, err := fill.done(request, canceled); done || !errors.Is(err, context.Canceled) || errors.Is(err, fill.fill.gone) {
			t.Errorf("%s after cancellation: done=%t error=%v, want context.Canceled without missing progress", fill.name, done, err)
		}
	}
}

func TestCursorFillCompletionKeepsMissingProgressErrors(t *testing.T) {
	t.Parallel()
	for _, fill := range cursorFillCases {
		t.Run(fill.name, func(t *testing.T) {
			ctx := t.Context()
			database := openTestStore(t)
			pool, err := OpenRequestPool(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			request := &Store{Pool: pool}
			viewer := WithViewer(ctx, Viewer{})
			for _, missing := range []struct {
				name, statement, state string
			}{
				{"row", "delete from public." + fill.fill.table, ""},
				{"table", "drop table public." + fill.fill.table, pgerrcode.UndefinedTable},
				{"function", "drop function public.dispatch_" + fill.name + "_filled()", pgerrcode.UndefinedFunction},
			} {
				t.Run(missing.name, func(t *testing.T) {
					execFixture(t, ctx, database, "remove fill progress", missing.statement)
					for _, caller := range []struct {
						name     string
						database *Store
						ctx      context.Context
					}{
						{"request", request, viewer},
						{"owner", database, ctx},
					} {
						done, err := fill.done(caller.database, caller.ctx)
						if done || !errors.Is(err, fill.fill.gone) {
							t.Fatalf("%s with missing %s: done=%t error=%v, want %v", caller.name, missing.name, done, err, fill.fill.gone)
						}
						if missing.state == "" {
							if !errors.Is(err, pgx.ErrNoRows) {
								t.Errorf("%s missing row lost pgx.ErrNoRows: %v", caller.name, err)
							}
						} else if !ReadSQLState(err).Is(missing.state) {
							t.Errorf("%s missing %s lost SQLSTATE %s: %v", caller.name, missing.name, missing.state, err)
						}
					}
				})
			}
		})
	}
}

func TestCursorFillCompletionReadersKeepNarrowPrivileges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	pool, err := OpenRequestPool(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	request := &Store{Pool: pool}
	viewer := WithViewer(ctx, Viewer{Open: true})
	for _, fill := range cursorFillCases {
		t.Run(fill.name, func(t *testing.T) {
			hideCursorFillProgress(t, database, fill)
			execFixture(t, ctx, database, "finish fill", `update `+fill.fill.table+` set done = true`)
			function := "public.dispatch_" + fill.name + "_filled()"
			var public, limited, reader, dump, app, definer, pinned, scalar, stable bool
			if err := database.Pool.QueryRow(ctx, `select
				exists (select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
					where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
				has_function_privilege('dispatch_row_limited'::name, p.oid, 'EXECUTE'),
				has_function_privilege('dispatch_reader'::name, p.oid, 'EXECUTE'),
				coalesce((select has_function_privilege(r.oid, p.oid, 'EXECUTE') from pg_catalog.pg_roles r
					where r.rolname = 'dispatch_dump_reader'), false),
				has_function_privilege('dispatch_app'::name, p.oid, 'EXECUTE'),
				p.prosecdef, coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
				p.pronargs = 0 and p.prorettype = 'boolean'::regtype and not p.proretset, p.provolatile = 's'
				from pg_catalog.pg_proc p where p.oid = $1::regprocedure`, function).
				Scan(&public, &limited, &reader, &dump, &app, &definer, &pinned, &scalar, &stable); err != nil {
				t.Fatal(err)
			}
			if public || limited || reader || dump || !app || !definer || !pinned || !scalar || !stable {
				t.Fatalf("%s PUBLIC=%t limited=%t reader=%t dump=%t app=%t definer=%t pinned=%t scalar=%t stable=%t", function, public, limited, reader, dump, app, definer, pinned, scalar, stable)
			}
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local role dispatch_row_limited`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "select "+function)
				return err
			})
			if !refusedByPolicy(err) {
				t.Fatalf("limited reader invoking %s: %v, want SQLSTATE 42501", function, err)
			}
			if done, err := fill.done(request, viewer); err != nil || !done {
				t.Fatalf("owner reader %s: done=%t error=%v, want true", function, done, err)
			}
			execFixture(t, ctx, database, "make completion reader an invoker control", "alter function "+function+" security invoker")
			done, err := fill.done(request, viewer)
			execFixture(t, ctx, database, "restore completion owner reader", "alter function "+function+" security definer")
			if done || !errors.Is(err, fill.fill.gone) || !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("invoker control %s: done=%t error=%v, want missing progress", function, done, err)
			}
			if done, err := fill.done(request, viewer); err != nil || !done {
				t.Fatalf("restored owner reader %s: done=%t error=%v, want true", function, done, err)
			}
			var arbitrary bool
			err = pool.QueryRow(viewer, "select public.dispatch_"+fill.name+"_filled($1::text)", "private-progress").Scan(&arbitrary)
			if !ReadSQLState(err).Is(pgerrcode.UndefinedFunction) {
				t.Fatalf("%s with an arbitrary progress key: %v, want SQLSTATE 42883", function, err)
			}
		})
	}
}

func TestCursorFillCompletionMigrationHandlesOptionalReaderRole(t *testing.T) {
	t.Parallel()
	database := openContentReaderGrantStore(t)
	migration, err := migrationFiles.ReadFile("migrations/20261226095100_fill_completion_readers.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		name    string
		present bool
	}{
		{"absent", false},
		{"present with function defaults", true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			var present bool
			if err := tx.QueryRow(ctx, `select to_regrole('dispatch_reader') is not null`).Scan(&present); err != nil || present {
				t.Fatalf("private-cluster reader initially present=%t error=%v, want false", present, err)
			}
			if fixture.present {
				contentReaderGrantSQL(t, tx, `create role dispatch_reader nologin nosuperuser nobypassrls;
					alter default privileges grant execute on functions to dispatch_reader`)
			}
			contentReaderGrantSQL(t, tx, string(migration))
			if err := tx.QueryRow(ctx, `select to_regrole('dispatch_reader') is not null`).Scan(&present); err != nil || present != fixture.present {
				t.Fatalf("migration left reader present=%t error=%v, want %t", present, err, fixture.present)
			}
			for _, fill := range cursorFillCases {
				function := "public.dispatch_" + fill.name + "_filled()"
				var public, limited, reader, app bool
				if err := tx.QueryRow(ctx, `select
					exists (select from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
						where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
					has_function_privilege('dispatch_row_limited'::name, p.oid, 'EXECUTE'),
					coalesce((select has_function_privilege(r.oid, p.oid, 'EXECUTE')
						from pg_catalog.pg_roles r where r.rolname = 'dispatch_reader'), false),
					has_function_privilege('dispatch_app'::name, p.oid, 'EXECUTE')
					from pg_catalog.pg_proc p where p.oid = $1::regprocedure`, function).
					Scan(&public, &limited, &reader, &app); err != nil || public || limited || reader || !app {
					t.Fatalf("%s PUBLIC=%t limited=%t reader=%t app=%t error=%v, want false false false true",
						function, public, limited, reader, app, err)
				}
				for _, want := range []bool{false, true} {
					if _, err := tx.Exec(ctx, "update public."+fill.fill.table+" set done = $1", want); err != nil {
						t.Fatal(err)
					}
					contentReaderGrantSQL(t, tx, `set local role dispatch_app`)
					var done bool
					if err := tx.QueryRow(ctx, "select "+function).Scan(&done); err != nil || done != want {
						t.Fatalf("%s done=%t error=%v, want %t", function, done, err, want)
					}
					contentReaderGrantSQL(t, tx, `reset role`)
				}
			}
		})
	}
}
