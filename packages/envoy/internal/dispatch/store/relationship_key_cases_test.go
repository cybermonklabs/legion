package store

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func init() {
	registerRowSecurityKeyCases("relationships", relationshipKeyCases)
}

func relationshipKeyCases(t *testing.T, _ *Store) []rowSecurityKeyCase {
	t.Helper()
	for _, name := range relationshipSurfaceRelations(t) {
		if table := RowSecurityClasses[name]; table.Activated && !table.View && table.Keyed() && !table.TargetOnly && table.Unkeyed {
			t.Errorf("activated relationship relation %s has no installed key columns", name)
		}
	}
	movable := []string{
		"ask_block_refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples",
		"message_block_refs", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
	}
	immovable := []string{"issue_resolved", "priority_members", "priority_nodes"}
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
		{
			Name:              "issue-lists-and-run-states",
			Tables:            listedIssueTables,
			Seed:              seedListedIssue,
			MoveNotApplicable: listedIssueStays,
			WriteOld:          writeListedIssue,
			Verify:            verifyListedIssue(listedIssueTables),
		},
		{
			Name:                  "unappended-issues-and-run-seals",
			Tables:                markedIssueTables,
			Seed:                  seedListedIssue,
			MoveNotApplicable:     listedIssueStays,
			WriteOldNotApplicable: "every build inserts and deletes a row of these tables whole, and none updates one",
			Verify:                verifyListedIssue(markedIssueTables),
		},
		repositoryRowsKeyCase(t),
	}
	if RowSecurityClasses["repo_projects"].Activated {
		cases = append(cases, relationshipRepositoryMappingKeyCase())
	}
	return cases
}

const listedIssueStays = "each row is its issue's, whose project never changes"

var (
	listedIssueTables = []string{"issue_folds", "issue_last_event", "workflow_run_launches", "workflow_run_reports"}
	markedIssueTables = []string{"issues_never_appended", "workflow_run_launch_seals"}
)

func seedListedIssue(t *testing.T, database *Store) {
	t.Helper()
	fillRowSecurityKeys(t, database)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values ('SURFACE', 'Surface endpoint', 'surface@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('SURFACE-901', 'SURFACE', 901, 'Listed issue', '{"kind":"user","id":"surface@example.com"}', 'U');
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('SURFACE-901', 1, 'issue.updated', '{"kind":"user","id":"surface@example.com"}', '{}', false);
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ('SURFACE-901', '00000000-0000-4000-8000-000000000911', 1, 'a', 'step', 1, 1, 'run-session', '00000000-0000-4000-8000-000000000912');
		insert into workflow_run_launch_seals (issue_key, run_id, launch)
		values ('SURFACE-901', '00000000-0000-4000-8000-000000000911', 2);
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
		values ('SURFACE-901', '00000000-0000-4000-8000-000000000911', 1, 'Run words', 'passed', '', '{}');
	`)
}

func writeListedIssue(t *testing.T, database *Store) {
	t.Helper()
	graphRelationshipExec(t, database.Pool, `
		update issues set title = 'Renamed issue' where key = 'SURFACE-901';
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('SURFACE-901', 2, 'issue.updated', '{"kind":"user","id":"surface@example.com"}', '{}', false);
		update workflow_run_launches set retired = true;
		update workflow_run_reports set state = 'applied';
	`)
}

func verifyListedIssue(tables []string) func(*testing.T, *Store, string) {
	return func(t *testing.T, database *Store, phase string) {
		t.Helper()
		for _, table := range tables {
			var projects []string
			if err := database.Pool.QueryRow(t.Context(), `select array_agg(coalesce(project_key, 'no project')) from `+
				pgx.Identifier{"public", table}.Sanitize()).Scan(&projects); err != nil || !slices.Equal(projects, []string{"SURFACE"}) {
				t.Errorf("%s: %s holds the projects %v (%v), want SURFACE alone", phase, table, projects, err)
			}
		}
	}
}

func relationshipKeySeed(t *testing.T, database *Store) {
	t.Helper()
	fillRowSecurityKeys(t, database)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email) values ('surface@example.com');
		insert into projects (key, name, default_assignee) values
			('SURFACE', 'Surface endpoint', 'surface@example.com'),
			('MOVED', 'Moved endpoint', 'surface@example.com');
		insert into issues (key, project_key, number, title, created_by, rank, priority, repo)
		values ('SURFACE-901', 'SURFACE', 901, 'Relationship source', '{"kind":"user","id":"surface@example.com"}', 'U', 2, 'acme/surface'),
			('MOVED-901', 'MOVED', 901, 'Relationship target', '{"kind":"user","id":"surface@example.com"}', 'U', 3, 'acme/moved-target');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('SURFACE-902', 'SURFACE', 902, 'Original target', '{"kind":"user","id":"surface@example.com"}', 'V');
		insert into asks (id, issue_key, author, question)
		values ('00000000-0000-4000-8000-000000000902', 'SURFACE-901', '{"kind":"user","id":"surface@example.com"}', 'Source question');
		insert into comments (id, issue_key, author, body)
		values ('00000000-0000-4000-8000-000000000903', 'SURFACE-901', '{"kind":"user","id":"surface@example.com"}', 'Source comment');
		insert into messages (id, issue_key, author, body)
		values ('00000000-0000-4000-8000-000000000904', 'SURFACE-901', '{"kind":"user","id":"surface@example.com"}', 'Source message');
		insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ('00000000-0000-4000-8000-000000000901', 'relationship-copy', 'key-source', 'Historical key words', 'doc',
			'{"kind":"user","id":"surface@example.com","project":"SURFACE"}');
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('00000000-0000-4000-8000-000000000901', 1, 'Historical key words',
			'[{"kind":"user","id":"surface@example.com","project":"SURFACE"}]');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('artifact', 'agent/relationship-copy/key-source', 'doc', 'project', 'live', now(), '{"kind":"user","id":"surface@example.com"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('artifact', 'agent/relationship-copy/key-source', 'title', 'value', 'Historical key words', now(), '{"kind":"user","id":"surface@example.com"}', 0),
			('artifact', 'agent/relationship-copy/key-source', 'mentions', 'issue', 'SURFACE-902', now(), '{"kind":"user","id":"surface@example.com"}', 0);
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ('00000000-0000-4000-8000-000000000901', 'key-link', 'agent/relationship-copy/key-source#key-link', 'issue', 'SURFACE-902', 1);
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id)
		values ('00000000-0000-4000-8000-000000000902', 'key-link', 'ask/00000000-0000-4000-8000-000000000902#key-link', 'issue', 'SURFACE-902');
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
		values ('00000000-0000-4000-8000-000000000903', 'key-link', 'comment/00000000-0000-4000-8000-000000000903#key-link', 'issue', 'SURFACE-902');
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id)
		values ('00000000-0000-4000-8000-000000000904', 'key-link', 'message/00000000-0000-4000-8000-000000000904#key-link', 'issue', 'SURFACE-902');
		insert into refs (from_kind, from_id, to_kind, to_id)
		values ('issue', 'SURFACE-901', 'issue', 'SURFACE-902');
		insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('priority', 'relationship-priority', 'priority', 'project', 'live', now(), '{"kind":"user","id":"surface@example.com"}', 0);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', 'SURFACE-901', 'advances', 'priority', 'relationship-priority', now(), '{"kind":"user","id":"surface@example.com"}', 0);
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
		select kind, id, 'part_of', 'issue', 'MOVED-901', now(), '{"kind":"user","id":"surface@example.com"}', 0
			from workflow_nodes where kind = 'step' and id = 'relationship-placement';
		update graph_tuples set to_kind = 'issue', to_id = 'MOVED-901'
			where from_kind = 'artifact' and from_id = 'agent/relationship-copy/key-source' and to_kind <> 'value';
		update priority_tuples set from_id = 'MOVED-901'
			where from_kind = 'issue' and from_id = 'SURFACE-901' and kind = 'advances' and to_id = 'relationship-priority';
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
	fillRowSecurityKeys(t, database)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email) values ('surface@example.com');
		insert into projects (key, name, default_assignee) values ('SURFACE', 'Surface endpoint', 'surface@example.com');
		insert into issues (key, project_key, number, title, created_by, rank, priority, repo)
		values ('SURFACE-901', 'SURFACE', 901, 'Relationship source', '{"kind":"user","id":"surface@example.com"}', 'U', 2, 'acme/surface');
		insert into issue_components (issue_key, mode, reason)
		values ('SURFACE-901', 'none', 'No component placement');
		insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('priority', 'relationship-priority', 'priority', 'project', 'live', now(), '{"kind":"user","id":"surface@example.com"}', 0);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', 'SURFACE-901', 'advances', 'priority', 'relationship-priority', now(), '{"kind":"user","id":"surface@example.com"}', 0);
	`)
}

func relationshipImmovableOldWrites(t *testing.T, database *Store) {
	t.Helper()
	graphRelationshipExec(t, database.Pool, `
		update priority_nodes set attributes = attributes || '{"relationship_old_writer":true}'::jsonb;
		update issues set priority = 1, repo = 'acme/moved', rank = coalesce(rank, '') || 'z';
	`)
}

func relationshipVerifyMovableKeys(t *testing.T, database *Store, phase string) {
	t.Helper()
	var historical string
	if err := database.Pool.QueryRow(t.Context(), `select project_key from graph_tuples where from_kind = 'artifact'
		and from_id = 'agent/relationship-copy/key-source' and to_id = 'Historical key words'`).Scan(&historical); err != nil || historical != "SURFACE" {
		t.Fatalf("%s: historical copied words moved to %q: %v", phase, historical, err)
	}
	wantCurrent := "SURFACE"
	if phase == "moved" {
		wantCurrent = "MOVED"
	}
	var current string
	if err := database.Pool.QueryRow(t.Context(), `select subject_project from graph_nodes
		where kind = 'artifact' and id = 'agent/relationship-copy/key-source'`).Scan(&current); err != nil || current != wantCurrent {
		t.Errorf("%s: live graph node project=%q, want %s: %v", phase, current, wantCurrent, err)
	}
	for _, source := range []struct{ table, where string }{
		{"workflow_nodes", "kind = 'step' and id = 'relationship-placement'"},
		{"workflow_tuples", "from_kind = 'step' and from_id = 'relationship-placement' and kind = 'role' and to_kind = 'value'"},
	} {
		var project, owner string
		var parties []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, ''), coalesce(owner, ''), parties
			from `+pgx.Identifier{"public", source.table}.Sanitize()+` where `+source.where).Scan(&project, &owner, &parties); err != nil {
			t.Fatal(err)
		}
		wantProject, wantOwner := "", "person:surface@example.com"
		wantParties := []string{"person:surface@example.com"}
		if phase == "moved" {
			wantProject, wantOwner, wantParties = "MOVED", "", nil
		}
		if project != wantProject || owner != wantOwner || !slices.Equal(parties, wantParties) {
			t.Errorf("%s: %s placement=(%q, %q, %v), want (%q, %q, %v)",
				phase, source.table, project, owner, parties, wantProject, wantOwner, wantParties)
		}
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
	for column, want := range map[string]any{
		"issue_key":       "SURFACE-901",
		"repo":            wantRepo,
		"repo_too_deep":   false,
		"priority":        wantPriority,
		"priority_source": nil,
		"component_owner": "SURFACE-901",
		"project_key":     "SURFACE",
	} {
		if got, found := row[column]; !found || got != want {
			t.Errorf("%s: issue_resolved.%s=%v, want %v; whole row=%s", phase, column, got, want, stored)
		}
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
