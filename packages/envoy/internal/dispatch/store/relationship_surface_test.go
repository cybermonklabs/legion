package store

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func init() {
	registerRowSecurityKeyCases("relationships", relationshipKeyCases)
}

func relationshipKeyCases(t *testing.T, _ *Store) []rowSecurityKeyCase {
	t.Helper()
	var keyed []string
	for _, name := range relationshipSurfaceRelations(t) {
		if table := RowSecurityClasses[name]; table.Keyed() && !table.View {
			keyed = append(keyed, name)
		}
	}
	movable := []string{
		"ask_block_refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples",
		"message_block_refs", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
	}
	immovable := []string{"issue_resolved", "priority_members", "priority_nodes"}
	var other []string
	for _, name := range keyed {
		if !slices.Contains(movable, name) && !slices.Contains(immovable, name) {
			other = append(other, name)
		}
	}
	cases := []rowSecurityKeyCase{
		{
			Name:     "graph-workflow-ref-endpoints",
			Tables:   movable,
			Seed:     relationshipKeySeed,
			Move:     relationshipMoveSources,
			WriteOld: relationshipOldWrites,
			Verify:   relationshipVerifyMovableKeys,
		},
		{
			Name:              "graph-immovable-protection-tables",
			Tables:            immovable,
			Seed:              relationshipImmovableSeed,
			MoveNotApplicable: "priority_nodes is deployment-owned with no mutable parent or target; issue_resolved and priority_members follow immutable issues.project_key",
			WriteOld:          relationshipImmovableOldWrites,
			Verify:            relationshipVerifyImmovableKeys,
		},
	}
	if len(other) != 0 {
		cases = append(cases, rowSecurityKeyCase{
			Name:   "repository-and-delivery-source-keys",
			Tables: other,
			Seed: func(t *testing.T, database *Store) {
				relationshipSeed(t, database, other)
			},
			Move:     relationshipMoveRepositorySources,
			WriteOld: relationshipMoveRepositorySources,
			Verify: func(t *testing.T, database *Store, phase string) {
				for _, name := range other {
					if countRowSecurityRows(t, database, name, "true") == 0 {
						t.Errorf("%s: no seeded row of %s", phase, name)
					}
				}
				requireRowSecurityExpectedKeys(t, database, other)
			},
		})
	}
	return cases
}

func relationshipKeySeed(t *testing.T, database *Store) {
	t.Helper()
	relationshipSeed(t, database, []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples",
		"message_block_refs", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples"})
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values ('MOVED', 'Moved endpoint', 'surface@example.com');
		insert into issues (key, project_key, number, title, created_by, rank, priority, repo)
		values ('SURFACE-901', 'SURFACE', 901, 'Relationship source', '{"kind":"user","id":"surface@example.com"}', 'U', 2, 'acme/surface'),
			('MOVED-901', 'MOVED', 901, 'Relationship target', '{"kind":"user","id":"surface@example.com"}', 'U', 3, 'acme/moved-target');
		insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ('00000000-0000-4000-8000-000000000901', 'relationship-copy', 'key-source', 'Historical key words', 'doc',
			'{"kind":"user","id":"surface@example.com","project":"SURFACE"}');
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('00000000-0000-4000-8000-000000000901', 1, 'Historical key words',
			'[{"kind":"user","id":"surface@example.com","project":"SURFACE"}]');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('artifact', 'agent/relationship-copy/key-source', 'doc', 'project', 'live', now(), '{"kind":"user","id":"surface@example.com"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('artifact', 'agent/relationship-copy/key-source', 'title', 'value', 'Historical key words', now(), '{"kind":"user","id":"surface@example.com"}', 0);
		insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('step', 'relationship-placement', 'step', 'project', 'live', now(), '{"kind":"user","id":"surface@example.com"}', 0);
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', 'relationship-placement', 'role', 'value', 'implementer', now(), '{"kind":"user","id":"surface@example.com"}', 0);
	`)
}

func relationshipMoveSources(t *testing.T, database *Store) {
	t.Helper()
	tx := relationshipProbeTransaction(t, database)
	graphRelationshipExec(t, tx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('00000000-0000-4000-8000-000000000901', 2, 'Replacement key words',
			'[{"kind":"user","id":"surface@example.com","project":"MOVED"}]')`)
	if err := CopyKeys(t.Context(), tx, "artifacts", map[string]any{"id": "00000000-0000-4000-8000-000000000901"}); err != nil {
		t.Fatal(err)
	}
	graphRelationshipExec(t, tx, `
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select kind, id, 'part_of', 'issue', 'MOVED-901', now(), '{"kind":"user","id":"surface@example.com"}', 0 from workflow_nodes;
		update graph_tuples set to_kind = 'issue', to_id = 'MOVED-901' where to_kind <> 'value';
		update priority_tuples set from_kind = 'issue', from_id = 'MOVED-901', kind = 'advances', to_kind = 'priority',
			to_id = (select id from priority_nodes order by id limit 1);
	`)
	for _, name := range []string{"ask_block_refs", "block_refs", "comment_block_refs", "message_block_refs", "refs"} {
		graphRelationshipExec(t, tx, `update `+pgx.Identifier{"public", name}.Sanitize()+` set to_kind = 'issue', to_id = 'MOVED-901'`)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func relationshipOldWrites(t *testing.T, database *Store) {
	t.Helper()
	for _, name := range []string{"graph_nodes", "workflow_nodes"} {
		graphRelationshipExec(t, database.Pool, `update `+pgx.Identifier{"public", name}.Sanitize()+` set attributes = attributes || '{"relationship_old_writer":true}'::jsonb`)
	}
	for _, name := range []string{"graph_tuples", "workflow_tuples", "priority_tuples"} {
		graphRelationshipExec(t, database.Pool, `update `+pgx.Identifier{"public", name}.Sanitize()+` set at = at + interval '1 microsecond'`)
	}
	for _, name := range []string{"ask_block_refs", "block_refs", "comment_block_refs", "message_block_refs", "refs"} {
		graphRelationshipExec(t, database.Pool, `update `+pgx.Identifier{"public", name}.Sanitize()+` set created_at = created_at + interval '1 microsecond'`)
	}
}

func relationshipImmovableSeed(t *testing.T, database *Store) {
	t.Helper()
	relationshipSeed(t, database, []string{"issue_resolved", "priority_members", "priority_nodes"})
	graphRelationshipExec(t, database.Pool, `
		insert into issues (key, project_key, number, title, created_by, rank, priority, repo)
		values ('SURFACE-901', 'SURFACE', 901, 'Relationship source', '{"kind":"user","id":"surface@example.com"}', 'U', 2, 'acme/surface');
	`)
}

func relationshipImmovableOldWrites(t *testing.T, database *Store) {
	t.Helper()
	graphRelationshipExec(t, database.Pool, `
		update priority_nodes set attributes = attributes || '{"relationship_old_writer":true}'::jsonb;
		update issues set priority = 1, repo = 'acme/moved', rank = coalesce(rank, '') || 'z';
	`)
}

func relationshipMoveRepositorySources(t *testing.T, database *Store) {
	t.Helper()
	var repositories []string
	rows, err := database.Pool.Query(t.Context(), `select repo from repo_projects order by repo`)
	if err != nil {
		t.Fatal(err)
	}
	repositories, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, repository := range repositories {
		if err := database.SetRepositoryOwner(t.Context(), repository, "SECRET", []byte(`{"kind":"user","id":"surface@example.com"}`)); err != nil {
			t.Fatal(err)
		}
	}
	graphRelationshipExec(t, database.Pool, `update pull_request_heads set issue_key = 'SECRET-901' where exists (select from issues where key = 'SECRET-901')`)
}

func relationshipVerifyMovableKeys(t *testing.T, database *Store, phase string) {
	t.Helper()
	var historical string
	if err := database.Pool.QueryRow(t.Context(), `select project_key from graph_tuples where from_kind = 'artifact'
		and from_id = 'agent/relationship-copy/key-source' and to_id = 'Historical key words'`).Scan(&historical); err != nil || historical != "SURFACE" {
		t.Fatalf("%s: historical copied words moved to %q: %v", phase, historical, err)
	}
	var workflowProject, workflowOwner *string
	if err := database.Pool.QueryRow(t.Context(), `select project_key, owner from workflow_nodes where id = 'relationship-placement'`).
		Scan(&workflowProject, &workflowOwner); err != nil {
		t.Fatal(err)
	}
	if phase == "moved" {
		if workflowProject == nil || *workflowProject != "MOVED" || workflowOwner != nil {
			t.Errorf("%s: workflow placement project=%v owner=%v", phase, workflowProject, workflowOwner)
		}
	} else if workflowProject != nil || workflowOwner == nil || *workflowOwner != "person:surface@example.com" {
		t.Errorf("%s: unplaced workflow project=%v owner=%v", phase, workflowProject, workflowOwner)
	}
}

func relationshipVerifyImmovableKeys(t *testing.T, database *Store, phase string) {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(r)::text from issue_resolved r where issue_key = 'SURFACE-901'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(stored), &row); err != nil {
		t.Fatal(err)
	}
	wantPriority, wantRepo := float64(2), "acme/surface"
	if phase == "old-write" {
		wantPriority, wantRepo = 1, "acme/moved"
	}
	if row["priority"] != wantPriority || row["repo"] != wantRepo {
		t.Errorf("%s: whole issue_resolved row=%s, want priority=%v repo=%s", phase, stored, wantPriority, wantRepo)
	}
}

func relationshipSurfaceRelations(t *testing.T) []string {
	t.Helper()
	names := RowSecurityRelations("relationships")
	if len(names) == 0 {
		t.Fatal("the canonical inventory assigns no relation to relationships")
	}
	for _, name := range names {
		if _, found := RowSecurityClasses[name]; !found {
			t.Fatalf("allocated relation %s has no row-security class", name)
		}
	}
	return names
}

func TestRepositoryGraphWorkflowPoliciesRejectHiddenRows(t *testing.T) {
	t.Parallel()
	names := relationshipSurfaceRelations(t)
	database := openTestStore(t)
	relationshipCatalog(t, database, names)
	relationshipSeed(t, database, names)
	for _, name := range names {
		table := RowSecurityClasses[name]
		if table.View || table.Class == RowSecurityNone {
			continue
		}
		t.Run(name, func(t *testing.T) {
			relation := pgx.Identifier{"public", name}.Sanitize()
			if table.Class == RowSecurityServer {
				tx := relationshipProbeTransaction(t, database)
				relationshipSetViewer(t, tx, relationshipPolicyCase{person: "reader", open: true})
				var count int
				if err := tx.QueryRow(t.Context(), `select count(*) from `+relation).Scan(&count); err != nil || count != 0 {
					t.Fatalf("server-work relation exposed %d rows: %v", count, err)
				}
				return
			}
			for _, test := range relationshipPolicyCases(table, RowSecurityClasses.HoldsOwner(name)) {
				t.Run(test.name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
					place := relationshipStageKeys(t, tx, name, test)
					relationshipSetViewer(t, tx, test)
					var role string
					var count int
					if err := tx.QueryRow(t.Context(), `select current_user::text, count(*) from `+relation+` where ctid = $1::tid`, place).Scan(&role, &count); err != nil {
						t.Fatal(err)
					}
					if role != RequestRole || count != test.want {
						t.Fatalf("raw %s as %s read %d rows, want %d", name, role, count, test.want)
					}
					if test.want == 0 {
						keyCol := pgx.Identifier{table.KeyColumn()}.Sanitize()
						for _, statement := range []string{
							`update ` + relation + ` set ` + keyCol + ` = ` + keyCol + ` where ctid = $1::tid`,
							`delete from ` + relation + ` where ctid = $1::tid`,
						} {
							tag, err := tx.Exec(t.Context(), statement, place)
							if err != nil || tag.RowsAffected() != 0 {
								t.Errorf("hidden raw write affected %d rows: %v", tag.RowsAffected(), err)
							}
						}
					}
				})
			}
			t.Run("with-check-refuses-hidden-write", func(t *testing.T) {
				tx := relationshipProbeTransaction(t, database)
				place := relationshipStageKeysKeepingTriggersDisabled(t, tx, name, relationshipPolicyCase{
					project: "SURFACE",
					target:  "SURFACE",
					person:  "reader",
				})
				relationshipSetViewer(t, tx, relationshipPolicyCase{person: "reader"})
				keyCol := pgx.Identifier{table.KeyColumn()}.Sanitize()
				_, err := tx.Exec(t.Context(), `update `+relation+` set `+keyCol+` = 'SECRET' where ctid = $1::tid`, place)
				if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("writing a hidden project key on %s answered %v, want SQLSTATE 42501", name, err)
				}
			})
		})
	}
}

func TestRelationshipPoliciesKeepExistingLoginAccess(t *testing.T) {
	t.Parallel()
	names := relationshipSurfaceRelations(t)
	database := openTestStore(t)
	relationshipCatalog(t, database, names)
	relationshipSeed(t, database, names)
	if err := database.PrepareRepositoryPrivacy(t.Context(), "SECRET"); err != nil {
		t.Fatalf("prepare SECRET privacy: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'SECRET'`); err != nil {
		t.Fatalf("make SECRET private: %v", err)
	}
	for _, login := range []struct {
		name    string
		limited bool
	}{
		{name: "dump", limited: false},
		{name: "read", limited: true},
	} {
		t.Run(login.name, func(t *testing.T) {
			role := "relationship_" + login.name + "_" + randomDatabaseSuffix(t)
			quotedRole := pgx.Identifier{role}.Sanitize()
			if _, err := database.Pool.Exec(t.Context(), `create role `+quotedRole+` nologin nosuperuser nobypassrls`); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, role) })
			if _, err := database.Pool.Exec(t.Context(), `
				grant `+quotedRole+` to current_user with set true;
				grant usage on schema public to `+quotedRole+`;
				grant select on all tables in schema public to `+quotedRole); err != nil {
				t.Fatal(err)
			}
			if login.limited {
				if _, err := database.Pool.Exec(t.Context(), `grant `+LimitedReaderRole+` to `+quotedRole); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range names {
				var whole, got []string
				query := `select coalesce(array_agg(to_jsonb(t)::text order by to_jsonb(t)::text), '{}') from ` + pgx.Identifier{"public", name}.Sanitize() + ` t`
				if err := database.Pool.QueryRow(t.Context(), query).Scan(&whole); err != nil {
					t.Fatal(err)
				}
				tx := relationshipProbeTransaction(t, database)
				if _, err := tx.Exec(t.Context(), `set local role `+quotedRole); err != nil {
					t.Fatal(err)
				}
				if err := tx.QueryRow(t.Context(), query).Scan(&got); err != nil || !slices.Equal(got, whole) {
					t.Errorf("%s login changed staged access to %s: got %d rows, want whole %d, error=%v", login.name, name, len(got), len(whole), err)
				}
				_ = tx.Rollback(t.Context())
			}
			if login.limited {
				rows, err := database.Pool.Query(t.Context(), `
					select p.oid::regprocedure::text
					from pg_proc p
					where p.pronamespace = 'public'::regnamespace and p.prosecdef
						and has_function_privilege($1, p.oid, 'EXECUTE')
						and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
					order by 1`, role)
				if err != nil {
					t.Fatal(err)
				}
				open, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || len(open) != 0 {
					t.Errorf("read login may execute owner helpers %v: %v", open, err)
				}
			}
		})
	}
}
