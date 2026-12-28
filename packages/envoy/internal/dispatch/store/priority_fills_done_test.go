package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

type priorityFillMarkerSpec struct {
	name     string
	table    string
	done     func(*Store, context.Context) (bool, error)
	run      func(*Store, context.Context) (int64, error)
	field    func(PriorityFillStates) *bool
	sentinel error
}

var priorityFillMarkerSpecs = []priorityFillMarkerSpec{
	{
		name:     "priority_members",
		table:    "priority_members_fill",
		done:     (*Store).PriorityMembersFillDone,
		run:      (*Store).FillPriorityMembers,
		field:    func(state PriorityFillStates) *bool { return state.PriorityMembers },
		sentinel: ErrPriorityMembersProgressGone,
	},
	{
		name:     "priority_members_fields",
		table:    "priority_members_fields_fill",
		done:     (*Store).PriorityMembersFieldsFillDone,
		run:      (*Store).FillPriorityMembersFields,
		field:    func(state PriorityFillStates) *bool { return state.PriorityMembersFields },
		sentinel: ErrPriorityMembersFieldsProgressGone,
	},
	{
		name:     "priority_members_order",
		table:    "priority_members_order_fill",
		done:     (*Store).PriorityMembersOrderFillDone,
		run:      (*Store).FillPriorityMembersOrder,
		field:    func(state PriorityFillStates) *bool { return state.PriorityMembersOrder },
		sentinel: ErrPriorityMembersOrderProgressGone,
	},
	{
		name:     "issue_resolved",
		table:    "issue_resolved_fill",
		done:     (*Store).IssueResolvedFillDone,
		run:      (*Store).FillIssueResolved,
		field:    func(state PriorityFillStates) *bool { return state.IssueResolved },
		sentinel: ErrIssueResolvedProgressGone,
	},
}

func closePriorityFillMarkersForRequestRole(t *testing.T, ctx context.Context, system *Store) {
	t.Helper()
	for _, spec := range priorityFillMarkerSpecs {
		table := pgx.Identifier{"public", spec.table}.Sanitize()
		for _, statement := range []string{
			`alter table only ` + table + ` enable row level security`,
			`drop policy if exists dispatch_row_security on ` + table,
			`create policy dispatch_row_security on ` + table + ` to dispatch_app using (false) with check (false)`,
			`revoke select, insert, update, delete on ` + table + ` from dispatch_app`,
			`drop policy if exists dispatch_other_roles on ` + table,
			`create policy dispatch_other_roles on ` + table + ` using (not (select public.dispatch_request_role()))`,
		} {
			if _, err := system.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
}

func assertPriorityFillMarkersDenyAllVerbs(t *testing.T, viewerName string, viewerCtx context.Context, request *Store) {
	t.Helper()
	for _, spec := range priorityFillMarkerSpecs {
		table := pgx.Identifier{"public", spec.table}.Sanitize()
		for _, verb := range []struct {
			name string
			sql  string
		}{
			{"SELECT", `select done, cursor from ` + table},
			{"INSERT", `insert into ` + table + ` (singleton, migration_xid) values (true, '0'::xid8)`},
			{"UPDATE", `update ` + table + ` set done = false`},
			{"DELETE", `delete from ` + table},
		} {
			_, err := request.Pool.Exec(viewerCtx, verb.sql)
			if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("%s direct %s on %s returned %v, want SQLSTATE 42501", viewerName, verb.name, spec.table, err)
			}
		}
	}
}

func TestPriorityFillsDonePrivilegesAndShapeStayNarrow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()

	var (
		definer, pinned             bool
		nargs                       int
		volatile, parallel          string
		argNames, argModes, argType []string
		publicPriv, publicACL       bool
		limitedPriv, appPriv        bool
	)
	if err := database.Pool.QueryRow(ctx, `
		select
			p.prosecdef,
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			p.pronargs,
			p.provolatile::text,
			p.proparallel::text,
			p.proargnames,
			array(select m::text from unnest(p.proargmodes) with ordinality as u(m, n) order by n),
			array(select format_type(t, null) from unnest(p.proallargtypes) with ordinality as u(t, n) order by n),
			has_function_privilege('public'::name, p.oid, 'EXECUTE'),
			exists (
				select 1
				from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
				where a.grantee = 0 and a.privilege_type = 'EXECUTE'
			),
			has_function_privilege('dispatch_row_limited'::name, p.oid, 'EXECUTE'),
			has_function_privilege('dispatch_app'::name, p.oid, 'EXECUTE')
		from pg_catalog.pg_proc p
		where p.oid = $1::regprocedure`, PriorityFillsDoneFunctionIdentity).Scan(
		&definer, &pinned, &nargs, &volatile, &parallel,
		&argNames, &argModes, &argType,
		&publicPriv, &publicACL, &limitedPriv, &appPriv,
	); err != nil {
		t.Fatal(err)
	}

	wantNames := []string{"priority_members_done", "priority_members_fields_done", "priority_members_order_done", "issue_resolved_done"}
	wantModes := []string{"t", "t", "t", "t"}
	wantTypes := []string{"boolean", "boolean", "boolean", "boolean"}
	if !definer || !pinned || nargs != 0 || volatile != "s" || parallel != "s" {
		t.Errorf("function metadata definer=%t pinned=%t nargs=%d volatile=%q parallel=%q, want true true 0 s s",
			definer, pinned, nargs, volatile, parallel)
	}
	if !slices.Equal(argNames, wantNames) || !slices.Equal(argModes, wantModes) || !slices.Equal(argType, wantTypes) {
		t.Errorf("function outputs names=%v modes=%v types=%v, want %v %v %v",
			argNames, argModes, argType, wantNames, wantModes, wantTypes)
	}
	if publicPriv || publicACL || limitedPriv || !appPriv {
		t.Errorf("function ACL publicPriv=%t publicACL=%t limited=%t app=%t, want false false false true",
			publicPriv, publicACL, limitedPriv, appPriv)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())

	for _, statement := range []string{
		`do $$
		begin
			if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
				create role dispatch_reader nologin nosuperuser nobypassrls;
			end if;
			if not pg_catalog.pg_has_role(current_user, 'dispatch_reader', 'SET') then
				grant dispatch_reader to current_user with set true, inherit false;
			end if;
			if not pg_catalog.pg_has_role(current_user, 'dispatch_row_limited', 'SET') then
				grant dispatch_row_limited to current_user with set true, inherit false;
			end if;
		end
		$$`,
		`grant usage on schema public to dispatch_reader`,
		PriorityFillsDoneSQL(),
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	var readerPriv, readerACL bool
	if err := tx.QueryRow(ctx, `
		select
			has_function_privilege('dispatch_reader'::name, p.oid, 'EXECUTE'),
			exists (
				select 1
				from pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) a
				where a.grantee = 'dispatch_reader'::regrole
			)
		from pg_catalog.pg_proc p
		where p.oid = $1::regprocedure`, PriorityFillsDoneFunctionIdentity).Scan(&readerPriv, &readerACL); err != nil {
		t.Fatal(err)
	}
	if readerPriv || readerACL {
		t.Errorf("dispatch_reader function access priv=%t acl=%t, want false false", readerPriv, readerACL)
	}

	for _, role := range []string{"dispatch_row_limited", "dispatch_reader", "dispatch_app"} {
		probe, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := probe.Exec(ctx, `set local role `+pgx.Identifier{role}.Sanitize()); err != nil {
			_ = probe.Rollback(ctx)
			t.Fatalf("set local role %s: %v", role, err)
		}
		var a, b, c, d *bool
		callErr := probe.QueryRow(ctx, priorityFillsDoneQuery).Scan(&a, &b, &c, &d)
		if role == "dispatch_app" {
			if callErr != nil {
				t.Errorf("dispatch_app executing %s failed: %v", PriorityFillsDoneFunctionIdentity, callErr)
			}
		} else if !ReadSQLState(callErr).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s executing %s returned %v, want SQLSTATE 42501", role, PriorityFillsDoneFunctionIdentity, callErr)
		}
		if err := probe.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPriorityFillsDoneReadsCompletionThroughClosedTablesAsRequestRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	closePriorityFillMarkersForRequestRole(t, ctx, system)
	turnRowSecurityOnForTest(t, system)
	request, err := OpenRequestStore(ctx, system)
	if err != nil {
		t.Fatalf("open request store: %v", err)
	}
	t.Cleanup(request.Pool.Close)

	viewers := []struct {
		name string
		ctx  context.Context
	}{
		{"full", WithViewer(ctx, Viewer{Person: "alice@example.com", Sees: []string{"PUB"}, Open: true})},
		{"limited", WithViewer(ctx, Viewer{Person: "bob@example.com", Sees: []string{"PUB"}})},
	}

	t.Run("raw marker tables deny direct request SQL", func(t *testing.T) {
		for _, spec := range priorityFillMarkerSpecs {
			entry, found := RowSecurityClasses[spec.table]
			if !found || entry.Class != RowSecurityServer || entry.Requests {
				t.Errorf("RowSecurityClasses[%q] = %+v, want Class=%s Requests=false", spec.table, entry, RowSecurityServer)
			}
			table := pgx.Identifier{"public", spec.table}.Sanitize()
			if _, err := system.Pool.Exec(ctx, `update `+table+` set cursor = 'PRIV-999', done = true, completed_at = now()`); err != nil {
				t.Fatalf("seed %s: %v", spec.table, err)
			}
			var ownerCursor string
			if err := system.Pool.QueryRow(ctx, `select cursor from `+table).Scan(&ownerCursor); err != nil || ownerCursor != "PRIV-999" {
				t.Fatalf("owner positive control on %s = %q (%v), want PRIV-999", spec.table, ownerCursor, err)
			}
		}
		for _, fault := range closedRelationFaults(t, system.Pool) {
			for _, spec := range priorityFillMarkerSpecs {
				if strings.HasPrefix(fault, spec.table+"/") {
					t.Errorf("closed marker table keeps fault %q", fault)
				}
			}
		}
		for _, viewer := range viewers {
			assertPriorityFillMarkersDenyAllVerbs(t, viewer.name, viewer.ctx, request)
		}
	})

	t.Run("not-started, in-progress and independent completed states", func(t *testing.T) {
		resetAll := func(cursor string, done bool) {
			t.Helper()
			for _, spec := range priorityFillMarkerSpecs {
				table := pgx.Identifier{"public", spec.table}.Sanitize()
				if _, err := system.Pool.Exec(ctx,
					`update `+table+` set cursor = $1, done = $2, completed_at = case when $2 then now() end`,
					cursor, done); err != nil {
					t.Fatalf("reset %s: %v", spec.table, err)
				}
			}
		}

		for _, phase := range []struct {
			name   string
			cursor string
		}{
			{"not-started", ""},
			{"in-progress", "PRIV-42"},
		} {
			resetAll(phase.cursor, false)
			for _, viewer := range viewers {
				for _, spec := range priorityFillMarkerSpecs {
					done, err := spec.done(request, viewer.ctx)
					if err != nil || done {
						t.Errorf("%s/%s %s.Done = (%t, %v), want (false, nil)", phase.name, viewer.name, spec.name, done, err)
					}
				}
			}
		}

		for _, completed := range priorityFillMarkerSpecs {
			resetAll("PRIV-55", false)
			table := pgx.Identifier{"public", completed.table}.Sanitize()
			if _, err := system.Pool.Exec(ctx, `update `+table+` set done = true, completed_at = now()`); err != nil {
				t.Fatalf("complete %s: %v", completed.table, err)
			}
			for _, viewer := range viewers {
				for _, spec := range priorityFillMarkerSpecs {
					want := spec.table == completed.table
					done, err := spec.done(request, viewer.ctx)
					if err != nil || done != want {
						t.Errorf("only %s done, %s %s.Done = (%t, %v), want (%t, nil)",
							completed.name, viewer.name, spec.name, done, err, want)
					}
				}
			}
		}

		resetAll("PRIV-99", true)
		for _, viewer := range viewers {
			for _, spec := range priorityFillMarkerSpecs {
				done, err := spec.done(request, viewer.ctx)
				if err != nil || !done {
					t.Errorf("all done, %s %s.Done = (%t, %v), want (true, nil)", viewer.name, spec.name, done, err)
				}
			}
		}
	})

	t.Run("missing row returns specific sentinel without breaking sibling markers", func(t *testing.T) {
		for _, missing := range priorityFillMarkerSpecs {
			for _, spec := range priorityFillMarkerSpecs {
				table := pgx.Identifier{"public", spec.table}.Sanitize()
				if _, err := system.Pool.Exec(ctx, `delete from `+table); err != nil {
					t.Fatalf("clear %s: %v", spec.table, err)
				}
				if spec.table == missing.table {
					continue
				}
				if _, err := system.Pool.Exec(ctx, `insert into `+table+` (singleton, cursor, migration_xid, done, completed_at) values (true, 'PRIV-1', '0'::xid8, true, now())`); err != nil {
					t.Fatalf("restore %s: %v", spec.table, err)
				}
			}
			for _, viewer := range viewers {
				state, err := request.PriorityFillsDone(viewer.ctx)
				if err != nil {
					t.Fatalf("missing %s (%s): PriorityFillsDone: %v", missing.name, viewer.name, err)
				}
				if got := missing.field(state); got != nil {
					t.Errorf("missing %s (%s): field = %t, want nil", missing.name, viewer.name, *got)
				}
				for _, spec := range priorityFillMarkerSpecs {
					done, err := spec.done(request, viewer.ctx)
					if spec.table == missing.table {
						if done || !errors.Is(err, spec.sentinel) || !errors.Is(err, pgx.ErrNoRows) {
							t.Errorf("missing %s (%s): Done = (%t, %v), want (false, %v / ErrNoRows)",
								spec.name, viewer.name, done, err, spec.sentinel)
						}
						continue
					}
					if err != nil || !done {
						t.Errorf("missing %s (%s): sibling %s.Done = (%t, %v), want (true, nil)",
							missing.name, viewer.name, spec.name, done, err)
					}
				}
			}
		}
	})

	t.Run("dropped table returns specific sentinel without breaking sibling markers", func(t *testing.T) {
		for _, dropped := range priorityFillMarkerSpecs {
			t.Run(dropped.name, func(t *testing.T) {
				t.Parallel()
				isolated := openTestStore(t)
				closePriorityFillMarkersForRequestRole(t, ctx, isolated)
				turnRowSecurityOnForTest(t, isolated)
				isolatedRequest, err := OpenRequestStore(ctx, isolated)
				if err != nil {
					t.Fatalf("open request store: %v", err)
				}
				t.Cleanup(isolatedRequest.Pool.Close)

				for _, spec := range priorityFillMarkerSpecs {
					table := pgx.Identifier{"public", spec.table}.Sanitize()
					if _, err := isolated.Pool.Exec(ctx, `update `+table+` set done = true, completed_at = now()`); err != nil {
						t.Fatalf("mark %s done: %v", spec.table, err)
					}
				}
				if _, err := isolated.Pool.Exec(ctx, `drop table `+pgx.Identifier{"public", dropped.table}.Sanitize()); err != nil {
					t.Fatalf("drop %s: %v", dropped.table, err)
				}
				for _, viewer := range viewers {
					state, err := isolatedRequest.PriorityFillsDone(viewer.ctx)
					if err != nil {
						t.Fatalf("dropped %s (%s): PriorityFillsDone: %v", dropped.name, viewer.name, err)
					}
					if got := dropped.field(state); got != nil {
						t.Errorf("dropped %s (%s): field = %t, want nil", dropped.name, viewer.name, *got)
					}
					for _, spec := range priorityFillMarkerSpecs {
						done, err := spec.done(isolatedRequest, viewer.ctx)
						if spec.table == dropped.table {
							if done || !errors.Is(err, spec.sentinel) || !errors.Is(err, pgx.ErrNoRows) {
								t.Errorf("dropped %s (%s): Done = (%t, %v), want (false, %v / ErrNoRows)",
									spec.name, viewer.name, done, err, spec.sentinel)
							}
							continue
						}
						if err != nil || !done {
							t.Errorf("dropped %s (%s): sibling %s.Done = (%t, %v), want (true, nil)",
								dropped.name, viewer.name, spec.name, done, err)
						}
					}
				}
			})
		}
	})

	t.Run("background fills complete on owner pool while request role is closed", func(t *testing.T) {
		t.Parallel()
		isolated := openTestStore(t)
		closePriorityFillMarkersForRequestRole(t, ctx, isolated)
		turnRowSecurityOnForTest(t, isolated)
		isolatedRequest, err := OpenRequestStore(ctx, isolated)
		if err != nil {
			t.Fatalf("open request store: %v", err)
		}
		t.Cleanup(isolatedRequest.Pool.Close)

		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('BGFL', 'Background Fill', 'alice@example.com')`,
			`insert into issues (key, project_key, number, title, priority, created_by, rank) values ('BGFL-1', 'BGFL', 1, 'Root', 1, '{"kind":"user","id":"alice"}', '00000001')`,
			`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('issue', 'BGFL-1', 'advances', 'priority', 'bg-prio', now(), '{"kind":"user","id":"alice"}', 0, true)`,
			`delete from priority_members`,
			`delete from issue_resolved`,
		} {
			if _, err := isolated.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		for _, spec := range priorityFillMarkerSpecs {
			table := pgx.Identifier{"public", spec.table}.Sanitize()
			if _, err := isolated.Pool.Exec(ctx, `update `+table+` set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8`); err != nil {
				t.Fatalf("reset %s: %v", spec.table, err)
			}
		}

		viewerCtx := WithViewer(ctx, Viewer{Person: "alice@example.com", Sees: []string{"BGFL"}, Open: true})
		limitedCtx := WithViewer(ctx, Viewer{Person: "bob@example.com", Sees: []string{"BGFL"}})
		for _, spec := range priorityFillMarkerSpecs {
			if done, err := spec.done(isolatedRequest, viewerCtx); err != nil || done {
				t.Fatalf("before %s run (full): Done = (%t, %v), want (false, nil)", spec.name, done, err)
			}
			if done, err := spec.done(isolatedRequest, limitedCtx); err != nil || done {
				t.Fatalf("before %s run (limited): Done = (%t, %v), want (false, nil)", spec.name, done, err)
			}
			if _, err := spec.run(isolated, ctx); err != nil {
				t.Fatalf("run %s fill on owner pool: %v", spec.name, err)
			}
			if done, err := spec.done(isolatedRequest, viewerCtx); err != nil || !done {
				t.Fatalf("after %s run (full): Done = (%t, %v), want (true, nil)", spec.name, done, err)
			}
			if done, err := spec.done(isolatedRequest, limitedCtx); err != nil || !done {
				t.Fatalf("after %s run (limited): Done = (%t, %v), want (true, nil)", spec.name, done, err)
			}
		}
	})
}

func TestPriorityFillsDoneRollbackAndReinstall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	closePriorityFillMarkersForRequestRole(t, ctx, system)
	turnRowSecurityOnForTest(t, system)
	request, err := OpenRequestStore(ctx, system)
	if err != nil {
		t.Fatalf("open request store: %v", err)
	}
	t.Cleanup(request.Pool.Close)
	viewerCtx := WithViewer(ctx, Viewer{Person: "alice@example.com", Sees: []string{"PUB"}, Open: true})
	limitedCtx := WithViewer(ctx, Viewer{Person: "bob@example.com", Sees: []string{"PUB"}})

	if _, err := system.Pool.Exec(ctx, PriorityFillsDoneDownSQL()); err != nil {
		t.Fatalf("apply down SQL: %v", err)
	}
	var present bool
	if err := system.Pool.QueryRow(ctx, `select to_regprocedure($1) is not null`, PriorityFillsDoneFunctionIdentity).Scan(&present); err != nil || present {
		t.Fatalf("function present after rollback = %t (%v), want false", present, err)
	}
	for _, spec := range priorityFillMarkerSpecs {
		done, err := spec.done(request, viewerCtx)
		if done || !errors.Is(err, spec.sentinel) {
			t.Errorf("after rollback, %s.Done = (%t, %v), want (false, %v)", spec.name, done, err, spec.sentinel)
		}
	}
	assertPriorityFillMarkersDenyAllVerbs(t, "full-after-rollback", viewerCtx, request)

	if _, err := system.Pool.Exec(ctx, PriorityFillsDoneSQL()); err != nil {
		t.Fatalf("re-apply up SQL: %v", err)
	}
	for _, spec := range priorityFillMarkerSpecs {
		table := pgx.Identifier{"public", spec.table}.Sanitize()
		if _, err := system.Pool.Exec(ctx, `update `+table+` set done = true, completed_at = now()`); err != nil {
			t.Fatalf("mark %s done: %v", spec.table, err)
		}
		if done, err := spec.done(request, viewerCtx); err != nil || !done {
			t.Errorf("after reinstall (full), %s.Done = (%t, %v), want (true, nil)", spec.name, done, err)
		}
		if done, err := spec.done(request, limitedCtx); err != nil || !done {
			t.Errorf("after reinstall (limited), %s.Done = (%t, %v), want (true, nil)", spec.name, done, err)
		}
	}
	assertPriorityFillMarkersDenyAllVerbs(t, "full-after-reinstall", viewerCtx, request)
	assertPriorityFillMarkersDenyAllVerbs(t, "limited-after-reinstall", limitedCtx, request)
}
