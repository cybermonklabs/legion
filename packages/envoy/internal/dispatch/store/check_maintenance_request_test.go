//go:build testhooks

package store

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dbcompare"
)

func TestContentRequestsKeepTheirServerCheckMaintenance(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, write, want, stamp string
	}{
		{
			name: "result event and result",
			write: `with next as (
				update issues set last_seq = last_seq + 1 where key = 'KEYCASE-1' returning last_seq
			), recorded as (
				insert into events (issue_key, seq, type, actor, payload, notify)
				select 'KEYCASE-1', last_seq, 'result.recorded', '{"kind":"user","id":"carol"}',
					'{"result_id":"31000000-0000-4000-8000-000000000001","check_issue":"KEYCASE-1","check_block_id":"c1"}', false from next
				returning seq
			)
			insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, commit_sha, verdict, actor, event_seq)
			select '31000000-0000-4000-8000-000000000001', 'KEYCASE-1', 'KEYCASE-1',
				'30000000-0000-4000-8000-000000000001', 'c1', 1, repeat('1', 64), 'tester', repeat('a', 40),
				'pass', '{"kind":"user","id":"carol"}', seq from recorded`,
			want: "KEYCASE-1",
		},
		{
			name: "retraction event and retraction",
			seed: `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, commit_sha, verdict, actor)
			values ('31000000-0000-4000-8000-000000000001', 'KEYCASE-1', 'KEYCASE-1',
				'30000000-0000-4000-8000-000000000001', 'c1', 1, repeat('1', 64), 'tester', repeat('a', 40),
				'pass', '{"kind":"user","id":"carol"}')`,
			write: `with next as (
				update issues set last_seq = last_seq + 1 where key = 'KEYCASE-1' returning last_seq
			), recorded as (
				insert into events (issue_key, seq, type, actor, payload, notify)
				select 'KEYCASE-1', last_seq, 'result.retracted', '{"kind":"user","id":"carol"}',
					'{"result_id":"31000000-0000-4000-8000-000000000001","reason":"wrong run"}', false from next
				returning seq
			)
			insert into check_result_retractions (result_id, reason, actor, event_seq)
			select '31000000-0000-4000-8000-000000000001', 'wrong run', '{"kind":"user","id":"carol"}', seq from recorded`,
			want: "KEYCASE-1",
		},
		{
			name: "check block insert",
			write: `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
			values ('30000000-0000-4000-8000-000000000001', 'c1', 'KEYCASE-1/verification-md#c1', 'check', repeat('1', 64), 'The command succeeds.', 1, now(), 1)`,
			want: "KEYCASE-1",
		},
		{
			name: "check block update",
			seed: `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
			values ('30000000-0000-4000-8000-000000000001', 'c1', 'KEYCASE-1/verification-md#c1', 'check', repeat('1', 64), 'The command succeeds.', 1, now(), 1)`,
			write: `update document_blocks set text_sha256 = repeat('2', 64), changed_version = 2, excerpt = 'The command prints a receipt.'
			where artifact_id = '30000000-0000-4000-8000-000000000001' and block_id = 'c1'`,
			want: "KEYCASE-1",
		},
		{
			name: "check block delete",
			seed: `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
			values ('30000000-0000-4000-8000-000000000001', 'c1', 'KEYCASE-1/verification-md#c1', 'check', repeat('1', 64), 'The command succeeds.', 1, now(), 1)`,
			write: `delete from document_blocks where artifact_id = '30000000-0000-4000-8000-000000000001' and block_id = 'c1'`,
			want:  "KEYCASE-1",
		},
		{
			name: "verification approval",
			write: `insert into artifact_reviews (artifact_id, version, state, kind, actor, carries_version, event_seq)
			values ('30000000-0000-4000-8000-000000000001', 1, 'approved', 'person', '{"kind":"user","id":"carol"}', null, 1)`,
			want:  "KEYCASE-1",
			stamp: `select (basis_owed is not null)::text from check_state_serials where issue_key = 'KEYCASE-1'`,
		},
		{
			name: "project default repository",
			seed: `insert into issue_external_links (issue_key, url, kind)
			values ('KEYCASE-1', 'https://github.com/example/one/pull/71', 'url')`,
			write: `update projects set default_repo = 'example/two' where key = 'SEEDA'`,
			want:  "KEYCASE-1",
		},
		{
			name: "project approval requirement includes a hidden publication",
			seed: `insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, event_seq)
			values ('KEYCASE-1', 'example/one', repeat('a', 40), '30000000-0000-4000-8000-000000000002', '{c1}', 1)`,
			write: `update projects set gated_steps = '{spec}' where key = 'SEEDA'`,
			want:  "KEYCASE-1",
			stamp: `select (basis_owed is not null)::text from check_state_serials where issue_key = 'KEYCASE-1'`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := openTestStore(t)
			seedContentCheckMaintenance(t, database)
			closeTheLaterTables(t, database, "check_states_owed")
			if test.seed != "" {
				contentExec(t, database, test.seed)
			}
			execFixture(t, t.Context(), database, "clear fixture obligations", `delete from check_states_owed`)
			if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
				if test.name == "project approval requirement includes a hidden publication" {
					var count int
					if err := tx.QueryRow(t.Context(), `select count(*) from check_state_sets`).Scan(&count); err != nil {
						return err
					}
					if count != 0 {
						return fmt.Errorf("request sees %d cross-project publications, want none", count)
					}
				}
				return writeContentCheckRequest(t, tx, test.write)
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select coalesce(string_agg(issue_key, ',' order by issue_key), '') from check_states_owed`, test.want)
			if test.stamp != "" {
				contentWant(t, database, test.stamp, "true")
			}
		})
	}
}

func TestIssueControlRequestsKeepEveryAffectedCheckObligation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, projects, write, want string }{
		{"repository", "SEEDA", `update issues set repo = 'example/two' where key = 'KEYCASE-1'`, "KEYCASE-1,KEYCASE-3"},
		{"parent", "SEEDA", `update issues set parent_key = 'KEYCASE-6' where key = 'KEYCASE-1'`, "KEYCASE-1,KEYCASE-3"},
		{"parent in another project", "SEEDA,SEEDB", `update issues set parent_key = 'KEYCASE-2' where key = 'KEYCASE-1'`, "KEYCASE-1,KEYCASE-3"},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := openTestStore(t)
			seedContentCheckMaintenance(t, database)
			closeTheLaterTables(t, database, "check_states_owed")
			contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by, parent_key, repo) values
				('KEYCASE-3', 'SEEDA', 3, 'child', '00000000000000000003', '{"kind":"user","id":"carol"}', 'KEYCASE-1', null),
				('KEYCASE-4', 'SEEDB', 4, 'child in another project', '00000000000000000004', '{"kind":"user","id":"carol"}', 'KEYCASE-1', null),
				('KEYCASE-5', 'SEEDA', 5, 'own repository child', '00000000000000000005', '{"kind":"user","id":"carol"}', 'KEYCASE-1', 'example/own'),
				('KEYCASE-6', 'SEEDA', 6, 'new parent', '00000000000000000006', '{"kind":"user","id":"carol"}', null, null)`)
			contentExec(t, database, `insert into issue_external_links (issue_key, url, kind)
				select key, 'https://github.com/example/one/pull/' || (70 + number), 'url' from issues where key in ('KEYCASE-1', 'KEYCASE-3', 'KEYCASE-4', 'KEYCASE-5')`)
			execFixture(t, t.Context(), database, "clear fixture obligations", `delete from check_states_owed`)
			if err := contentIssueRequest(t.Context(), database, test.projects, func(tx pgx.Tx) error {
				return writeContentCheckRequest(t, tx, test.write)
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select coalesce(string_agg(issue_key, ',' order by issue_key), '') from check_states_owed`, test.want)
			if test.name != "repository" {
				contentWant(t, database, `select (parent_verification_owed is not null)::text from check_state_serials where issue_key = 'KEYCASE-1'`, "true")
			}
		})
	}
}

func TestCIRequestWritesKeepHiddenCheckMaintenance(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, seed, write, changes string }{
		{
			name: "plan update",
			seed: `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('plan', 'ci-maintenance-plan', 'plan', 'project', 'live',
					'{"issue":"KEYCASE-1","generation":1}', now(), '{"kind":"user","id":"carol"}', 0)`,
			write: `update workflow_nodes set attributes = attributes || '{"generation":2}'::jsonb
				where kind = 'plan' and id = 'ci-maintenance-plan'`,
			changes: "KEYCASE-1:result:ci-maintenance-plan,KEYCASE-2:result:ci-maintenance-plan",
		},
		{
			name: "step update",
			seed: `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('step', 'ci-maintenance-step', 'step', 'project', 'live',
					'{"issue":"KEYCASE-1","generation":1,"task":"default","step":1,"kind":"agent","role":"tester","type":"testing","session":"previous-worker"}',
					now(), '{"kind":"user","id":"carol"}', 0)`,
			write: `update workflow_nodes set attributes = attributes || '{"session":"next-worker"}'::jsonb
				where kind = 'step' and id = 'ci-maintenance-step'`,
			changes: "KEYCASE-2:result:ci-maintenance-step",
		},
		{
			name: "role holder insert",
			write: `insert into issue_role_session_holders (issue_key, role, session, claim, works_step)
				values ('KEYCASE-1', 'tester', 'ci-worker', 'next-claim', true)`,
			changes: "KEYCASE-2:result:issue-role-holders",
		},
		{
			name: "role holder update",
			seed: `insert into issue_role_session_holders (issue_key, role, session, claim)
				values ('KEYCASE-1', 'tester', 'ci-worker', 'previous-claim')`,
			write: `update issue_role_session_holders set claim = 'next-claim', works_step = true
				where issue_key = 'KEYCASE-1' and session = 'ci-worker'`,
			changes: "KEYCASE-2:result:issue-role-holders",
		},
		{
			name: "role holder delete",
			seed: `insert into issue_role_session_holders (issue_key, role, session, claim)
				values ('KEYCASE-1', 'tester', 'ci-worker', 'previous-claim')`,
			write: `delete from issue_role_session_holders
				where issue_key = 'KEYCASE-1' and session = 'ci-worker'`,
			changes: "KEYCASE-2:result:issue-role-holders",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := openTestStore(t)
			seedContentCheckMaintenance(t, database)
			closeTheLaterTables(t, database, "check_states_owed")
			contentExec(t, database, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ('example/one', 'main', repeat('a', 40), '{}', clock_timestamp())`)
			contentExec(t, database, `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, commit_sha, verdict, actor, ci_absent) values
				('31000000-0000-4000-8000-000000000001', 'KEYCASE-1', 'KEYCASE-2',
					'30000000-0000-4000-8000-000000000002', 'c1', 1, repeat('1', 64), 'tester', repeat('a', 40),
					'pass', '{"kind":"user","id":"carol"}', true),
				('31000000-0000-4000-8000-000000000002', 'KEYCASE-1', 'KEYCASE-1',
					'30000000-0000-4000-8000-000000000001', 'c1', 1, repeat('1', 64), 'tester', repeat('a', 40),
					'pass', '{"kind":"user","id":"carol"}', false)`)
			if test.seed != "" {
				contentExec(t, database, test.seed)
			}
			execFixture(t, t.Context(), database, "clear fixture obligations", `delete from check_states_owed`)
			execFixture(t, t.Context(), database, "clear fixture merge-window changes", `delete from merge_window_dispatch_changes`)
			if err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
				var visible, absent int
				if err := tx.QueryRow(t.Context(), `select count(*), count(*) filter (where ci_absent) from check_results`).Scan(&visible, &absent); err != nil {
					return err
				}
				if visible != 1 || absent != 0 {
					return fmt.Errorf("request reads %d results, including %d absent-job results, want one non-absent result", visible, absent)
				}
				return writeContentCheckRequest(t, tx, test.write)
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select coalesce(string_agg(issue_key, ',' order by issue_key), '') from check_states_owed`, "KEYCASE-2")
			contentWant(t, database, `select coalesce(string_agg(issue || ':' || kind || ':' || source_id, ',' order by issue, source_id), '')
				from merge_window_dispatch_changes`, test.changes)
		})
	}
}

func TestCheckMaintenanceDoesNotGrantDirectRequestWorkAccess(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentCheckMaintenance(t, database)
	closeTheLaterTables(t, database, "check_states_owed")
	contentExec(t, database, `delete from check_states_owed`)
	for _, statement := range []string{
		`insert into check_states_owed (issue_key) values ('KEYCASE-1')`,
		`select public.check_states_owe('KEYCASE-1')`,
		`select public.check_states_owe_ci_attesters(array['KEYCASE-1'])`,
	} {
		err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), statement)
			return err
		})
		if !refusedByPolicy(err) {
			t.Errorf("%s returned %v, want insufficient privilege", statement, err)
		}
	}
	contentWant(t, database, `select count(*)::text from check_states_owed`, "0")
	for _, function := range []string{
		"check_states_owe_ci_attesters(text[])",
		"merge_window_workflow_rows()",
		"check_states_owe_ci_role_holders()",
	} {
		var definer, pinned, public, request bool
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef,
				coalesce(p.proconfig, '{}') @> array['search_path=pg_catalog, public, pg_temp'],
				exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) granted
					where granted.grantee = 0 and granted.privilege_type = 'EXECUTE'),
				has_function_privilege('dispatch_app', p.oid, 'EXECUTE')
			from pg_proc p where p.oid = ('public.' || $1)::regprocedure`, function).Scan(&definer, &pinned, &public, &request); err != nil {
			t.Fatalf("%s: %v", function, err)
		}
		if !definer || !pinned || public || request {
			t.Errorf("%s definer=%t pinned path=%t public execute=%t request execute=%t, want private owner-run maintenance", function, definer, pinned, public, request)
		}
	}
}

func TestCheckMaintenanceRollbackKeepsTheAccessBeforeIt(t *testing.T) {
	t.Parallel()
	const (
		relationshipKeys = 20261225191957
		maintenance      = 20261229080509
		workflow         = "merge_window_workflow_rows()"
	)
	const relationshipFile = "20261225191957_merge_relationship_keys.up.sql"
	for _, test := range []struct {
		name   string
		joined bool
	}{
		{name: "without merge relationship keys"},
		{name: "with merge relationship keys", joined: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := openMigratedTestStore(t, migrationBefore(t, relationshipKeys))
			set := migrationsThrough(t, maintenance)
			if _, found := set["migrations/"+relationshipFile]; !found {
				body, err := os.ReadFile("testdata/" + relationshipFile)
				if err != nil {
					t.Fatal(err)
				}
				set["migrations/"+relationshipFile] = &fstest.MapFile{Data: body}
			}
			directory, err := fs.Sub(set, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			apply := func(version int) {
				t.Helper()
				applied, err := database.MigrateVersions(t.Context(), directory, []int{version})
				if err != nil || !slices.Equal(applied, []int{version}) {
					t.Fatalf("migrating version %d applied %v (%v), want that version alone", version, applied, err)
				}
			}
			if test.joined {
				apply(relationshipKeys)
			}
			changeRow(t, database, `revoke execute on function public.merge_window_workflow_rows(), public.check_states_owe_ci_role_holders() from public`)
			before := readCheckMaintenanceAccess(t, database.Pool)
			if before[workflow].private() != test.joined {
				t.Fatalf("%s before the maintenance migration = %+v, want private=%t", workflow, before[workflow], test.joined)
			}
			if err := database.grantRunnerTables(t.Context(), database.locking.ForRun()); err != nil {
				t.Fatal(err)
			}
			beforeSchema := schemaDump(t, database.Pool.Config().ConnString())
			apply(maintenance)
			installed := readCheckMaintenanceAccess(t, database.Pool)
			for function, access := range installed {
				if !access.private() {
					t.Errorf("%s after the maintenance migration = %+v, want private owner-run maintenance", function, access)
				}
			}

			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), `alter function public.merge_window_workflow_rows() security invoker;
				alter function public.merge_window_workflow_rows() reset search_path`); err != nil {
				t.Fatal(err)
			}
			reset := readCheckMaintenanceAccess(t, tx)[workflow]
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if reset.restores(before[workflow]) == test.joined {
				t.Errorf("an unconditional reset leaves %s = %+v from %+v, want restored=%t", workflow, reset, before[workflow], !test.joined)
			}

			if err := runDownScript(t, database, "20261229080509_ci_check_maintenance_request_role", psqlStops); err != nil {
				t.Fatal(err)
			}
			if diff := dbcompare.SchemaDiff(beforeSchema, schemaDump(t, database.Pool.Config().ConnString())); diff != "" {
				t.Errorf("the maintenance rollback changed its predecessor's schema:\n%s", diff)
			}
			after := readCheckMaintenanceAccess(t, database.Pool)
			for function, want := range before {
				got := after[function]
				if !got.restores(want) {
					t.Errorf("%s after the rollback = %+v, want %+v", function, got, want)
				}
				if got.ACL != want.ACL {
					t.Logf("%s stores ACL %s after the rollback, %s before the migration", function, got.ACL, want.ACL)
				}
			}

			execFixture(t, t.Context(), database, "delete the rolled-back version", `delete from schema_migrations where version = $1`, maintenance)
			apply(maintenance)
			if reapplied := readCheckMaintenanceAccess(t, database.Pool); !maps.Equal(reapplied, installed) {
				t.Errorf("access after reapplying the maintenance migration = %+v, want %+v", reapplied, installed)
			}
		})
	}
}

type checkMaintenanceAccess struct {
	Definer                                     bool
	Config, ACL, Grants                         string
	PublicExecute, RequestGrant, RequestExecute bool
}

func (a checkMaintenanceAccess) private() bool {
	return a.Definer && a.Config == `{"search_path=pg_catalog, public, pg_temp"}` &&
		!a.PublicExecute && !a.RequestGrant && !a.RequestExecute
}

func (a checkMaintenanceAccess) restores(before checkMaintenanceAccess) bool {
	if before.ACL == "null" {
		a.ACL = before.ACL
	}
	return a == before
}

func readCheckMaintenanceAccess(t *testing.T, database Queryer) map[string]checkMaintenanceAccess {
	t.Helper()
	return readFunctionAccess(t, database, []string{
		"check_states_owe_ci_attesters(text[])",
		"merge_window_workflow_rows()",
		"check_states_owe_ci_role_holders()",
	})
}

func readFunctionAccess(t *testing.T, database Queryer, functions []string) map[string]checkMaintenanceAccess {
	t.Helper()
	read := map[string]checkMaintenanceAccess{}
	for _, function := range functions {
		var access checkMaintenanceAccess
		if err := database.QueryRow(t.Context(), `select p.prosecdef, coalesce(p.proconfig::text, 'null'), coalesce(p.proacl::text, 'null'),
				(select coalesce(string_agg(item::text, ',' order by item::text), '')
					from unnest(coalesce(p.proacl, acldefault('f', p.proowner))) item),
				exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) granted
					where granted.grantee = 0 and granted.privilege_type = 'EXECUTE'),
				exists (select from aclexplode(p.proacl) granted
					where granted.grantee = 'dispatch_app'::regrole and granted.privilege_type = 'EXECUTE'),
				has_function_privilege('dispatch_app', p.oid, 'EXECUTE')
			from pg_proc p where p.oid = ('public.' || $1)::regprocedure`, function).Scan(&access.Definer, &access.Config, &access.ACL,
			&access.Grants, &access.PublicExecute, &access.RequestGrant, &access.RequestExecute); err != nil {
			t.Fatalf("%s: %v", function, err)
		}
		read[function] = access
	}
	return read
}

func seedContentCheckMaintenance(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, role, created_by) values
		('30000000-0000-4000-8000-000000000001', 'KEYCASE-1', 'SEEDA', 'verification-md', 'verification.md', 'doc', 'verification', '{"kind":"user","id":"carol"}'),
		('30000000-0000-4000-8000-000000000002', 'KEYCASE-2', 'SEEDB', 'verification-md', 'verification.md', 'doc', 'verification', '{"kind":"user","id":"dave"}')`)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown)
		select id, v.number, v.markdown from artifacts cross join (values
			(1, E':::check{#c1}\nThe command succeeds.\n:::\n'),
			(2, E':::check{#c1}\nThe command prints a receipt.\n:::\n')) v(number, markdown)`)
}

func writeContentCheckRequest(t *testing.T, tx pgx.Tx, statement string) error {
	t.Helper()
	var role string
	if err := tx.QueryRow(t.Context(), `select current_user`).Scan(&role); err != nil {
		return err
	}
	if role != "dispatch_app" {
		return fmt.Errorf("writer runs as %s, want dispatch_app", role)
	}
	tag, err := tx.Exec(t.Context(), statement)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("request write affected %d rows, want one", tag.RowsAffected())
	}
	requireClosedToRequest(t, tx, "check_states_owed")
	if err := tx.QueryRow(t.Context(), `select current_user`).Scan(&role); err != nil {
		return err
	}
	if role != "dispatch_app" {
		return fmt.Errorf("maintenance leaves writer as %s, want dispatch_app", role)
	}
	return nil
}
