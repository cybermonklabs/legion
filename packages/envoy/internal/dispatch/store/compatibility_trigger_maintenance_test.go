package store

import (
	"io/fs"
	"testing"

	"github.com/jackc/pgx/v5"
)

var compatibilityTriggerWork = []string{
	"route_roster_session_projects", "session_reached_projects",
}

var compatibilityUnchangedFunctions = []string{
	"projects_session_projects_swept()",
	"sync_route_roster_session_projects()",
	"check_states_owe_head()",
	"check_states_owe_former_head()",
	"check_states_owe(text)",
}

func TestCompatibilityPrivateReachRunsAfterAccessOwnerRestoration(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var serverVersion int
	if err := database.Pool.QueryRow(t.Context(), `select current_setting('server_version_num')::integer`).Scan(&serverVersion); err != nil {
		t.Fatal(err)
	}
	t.Logf("deferred trigger engine version: %d", serverVersion)
	seedCoreWithADefaultAssignee(t, database)
	graphRelationshipExec(t, database.Pool, `insert into projects (key, name, default_assignee, visibility)
		values ('OTHER', 'Other', 'alice@d.example', 'public')`)
	graphRelationshipExec(t, database.Pool, `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"s-public","projects":["CORE"]},{"session_id":"s-other","projects":["OTHER"]}]', now(), now() + interval '1 hour')`)
	for _, test := range []struct {
		name                   string
		invoker, requestQueued bool
	}{
		{name: "owner-trigger"},
		{name: "invoker-control", invoker: true},
		{name: "request-queued-role-simulation/owner-trigger", requestQueued: true},
		{name: "request-queued-role-simulation/invoker-control", invoker: true, requestQueued: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			ordinaryTriggerPrivate(t, tx, compatibilityTriggerWork...)
			if test.invoker {
				graphRelationshipExec(t, tx, `alter function public.record_project_made_private() security invoker`)
			}
			tx = ordinaryTriggerRequest(t, tx)
			before := ordinaryTriggerState(t, tx)
			ordinaryTriggerHidden(t, tx, compatibilityTriggerWork...)
			write := func(source pgx.Tx) error {
				tag, err := source.Exec(t.Context(), `update projects set visibility = 'private' where key = 'CORE'`)
				if err == nil && tag.RowsAffected() != 1 {
					t.Fatalf("source write affected %d rows, want 1", tag.RowsAffected())
				}
				if err == nil {
					ordinaryTriggerWant(t, source, `select not exists (select from session_reached_projects)`)
				}
				return err
			}
			var err error
			if test.requestQueued {
				err = write(tx)
			} else {
				err = AsOwner(t.Context(), tx, OwnerManagesProjectAccess, write)
			}
			if err != nil {
				t.Fatal(err)
			}
			if after := ordinaryTriggerState(t, tx); after != before {
				t.Fatalf("access owner phase changed request state: before %s, after %s", before, after)
			}
			ordinaryTriggerHidden(t, tx, compatibilityTriggerWork...)
			graphRelationshipExec(t, tx, `set constraints all immediate`)
			if after := ordinaryTriggerState(t, tx); after != before {
				t.Fatalf("deferred maintenance changed request state: before %s, after %s", before, after)
			}
			ordinaryTriggerHidden(t, tx, compatibilityTriggerWork...)
			graphRelationshipExec(t, tx, `reset role`)
			graphRelationshipExec(t, tx, `update route_roster set sessions = '[]' where id`)
			ordinaryTriggerWant(t, tx, `select (select visibility = 'private' from projects where key = 'CORE')
				and (select projects = '{}'::jsonb from route_roster_session_projects where id)`)
			if test.invoker && (test.requestQueued || serverVersion < 180000) {
				ordinaryTriggerWant(t, tx, `select not exists (select from session_reached_projects)`)
			} else {
				ordinaryTriggerWant(t, tx, `select count(*) = 1 and bool_and(session_id = 's-public' and project_key = 'CORE')
					from session_reached_projects`)
			}
		})
	}
}

func TestCompatibilityPrivateTriggerAndWorkStayClosed(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var closed bool
	if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef
		and p.proconfig = array['search_path=pg_catalog, public, pg_temp']
		and not exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
			where a.grantee = 0 and a.privilege_type = 'EXECUTE')
		and not exists (select from pg_roles r where r.rolname in ('dispatch_app', 'dispatch_row_limited', 'dispatch_reader')
			and has_function_privilege(r.oid, p.oid, 'execute'))
		from pg_proc p where p.oid = 'public.record_project_made_private()'::regprocedure`).Scan(&closed); err != nil || !closed {
		t.Fatalf("record_project_made_private() is not closed trigger-only maintenance: %v", err)
	}
	for _, statement := range []string{
		`select public.record_project_made_private()`,
		`insert into route_roster_session_projects (id, projects) values (true, '{}')`,
		`insert into session_reached_projects (session_id, project_key) values ('s-direct', 'CORE')`,
	} {
		t.Run(statement, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			ordinaryTriggerPrivate(t, tx, compatibilityTriggerWork...)
			tx = ordinaryTriggerRequest(t, tx)
			before := ordinaryTriggerState(t, tx)
			graphRelationshipExec(t, tx, `savepoint direct_maintenance`)
			if _, err := tx.Exec(t.Context(), statement); !refusedByPolicy(err) {
				t.Fatalf("direct maintenance statement = %v, want SQLSTATE 42501", err)
			}
			graphRelationshipExec(t, tx, `rollback to savepoint direct_maintenance`)
			if after := ordinaryTriggerState(t, tx); after != before {
				t.Fatalf("refused direct maintenance changed request state: before %s, after %s", before, after)
			}
			ordinaryTriggerHidden(t, tx, compatibilityTriggerWork...)
		})
	}
}

func TestCompatibilityTriggerMigrationRestoresMetadataAndACLs(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261226103437-1)
	tx := relationshipProbeTransaction(t, database)
	apply := func(suffix string) {
		t.Helper()
		body, err := fs.ReadFile(migrationFiles, "migrations/20261226103437_compatibility_trigger_maintenance."+suffix+".sql")
		if err != nil {
			t.Fatal(err)
		}
		graphRelationshipExec(t, tx, string(body))
	}
	snapshot := func(signatures []string, properties bool) string {
		t.Helper()
		var state string
		if err := tx.QueryRow(t.Context(), `select jsonb_object_agg(p.oid::regprocedure::text,
			jsonb_build_array(p.prosrc, p.proowner, p.prolang, p.provolatile, p.proisstrict, p.proparallel, p.proleakproof,
				case when $2 then p.prosecdef end, case when $2 then p.proconfig end,
				case when $2 then (select jsonb_agg(jsonb_build_array(a.grantor, a.grantee, a.privilege_type, a.is_grantable)
					order by a.grantor, a.grantee, a.privilege_type, a.is_grantable)
					from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a) end,
				(select jsonb_agg(jsonb_build_array(pg_get_triggerdef(t.oid), t.tgenabled) order by t.tgrelid, t.tgname)
					from pg_trigger t where t.tgfoid = p.oid)))::text
			from pg_proc p where p.oid = any(array(select signature::regprocedure from unnest($1::text[]) signature))`,
			signatures, properties).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	target := []string{"record_project_made_private()"}
	definitions := snapshot(target, false)
	original := snapshot(target, true)
	unchanged := snapshot(compatibilityUnchangedFunctions, true)
	ordinaryTriggerWant(t, tx, `select not p.prosecdef and p.proconfig is null
		and exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
			where a.grantee = 0 and a.privilege_type = 'EXECUTE' and not a.is_grantable)
		and not exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
			where a.grantee not in (0, p.proowner))
		from pg_proc p where p.oid = 'public.record_project_made_private()'::regprocedure`)
	for range 2 {
		apply("up")
		ordinaryTriggerWant(t, tx, `select p.prosecdef
			and p.proconfig = array['search_path=pg_catalog, public, pg_temp']
			and not exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
				where a.grantee = 0 and a.privilege_type = 'EXECUTE')
			and not exists (select from pg_roles r where r.rolname in ('dispatch_app', 'dispatch_row_limited', 'dispatch_reader')
				and has_function_privilege(r.oid, p.oid, 'execute'))
			from pg_proc p where p.oid = 'public.record_project_made_private()'::regprocedure`)
		if got := snapshot(target, false); got != definitions {
			t.Fatalf("up changed function body, owner or trigger definitions: before %s, after %s", definitions, got)
		}
		if got := snapshot(compatibilityUnchangedFunctions, true); got != unchanged {
			t.Fatalf("up changed non-target compatibility or check functions: before %s, after %s", unchanged, got)
		}
		apply("down")
		if got := snapshot(target, true); got != original {
			t.Fatalf("down changed original metadata or ACLs: before %s, after %s", original, got)
		}
		if got := snapshot(compatibilityUnchangedFunctions, true); got != unchanged {
			t.Fatalf("down changed non-target compatibility or check functions: before %s, after %s", unchanged, got)
		}
	}
}
