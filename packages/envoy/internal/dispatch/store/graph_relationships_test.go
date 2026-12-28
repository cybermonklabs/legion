package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func TestGraphRelationshipsRequireBothEndpointProjects(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values
			('GLFT', 'Left', 'alice@d.example'), ('GRGT', 'Right', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('GLFT-1', 'GLFT', 1, 'Left', '{"kind":"user","id":"alice"}', '00000001'),
			('GRGT-1', 'GRGT', 1, 'Right', '{"kind":"user","id":"alice"}', '00000001');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
			('issue', 'GLFT-1', 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0),
			('issue', 'GRGT-1', 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'GLFT-1', 'mentions', 'issue', 'GRGT-1', now(), '{"kind":"user","id":"alice"}', 0, true);
		insert into refs (from_kind, from_id, to_kind, to_id)
		values ('issue', 'GLFT-1', 'issue', 'GRGT-1')
	`)
	for _, row := range []struct {
		name, projects string
		want           int
	}{
		{"both", `GLFT,GRGT`, 1},
		{"source only", `GLFT`, 0},
		{"target only", `GRGT`, 0},
		{"neither", ``, 0},
		{"both again", `GLFT,GRGT`, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx := graphRelationshipViewer(t, database, row.projects)
			defer tx.Rollback(ctx)
			for _, table := range []string{"graph_tuples", "refs", "graph_edges"} {
				var count int
				if err := tx.QueryRow(ctx, `select count(*) from `+table+` where from_id = 'GLFT-1' and to_id = 'GRGT-1'`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != row.want {
					t.Errorf("%s answered %d links, want %d", table, count, row.want)
				}
			}
		})
	}
}

func TestGraphProtectionUpdatesReusePlansWithCurrentSources(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values
			('GPLANONE', 'First', 'alice@d.example'), ('GPLANTWO', 'Second', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('GPLANONE-1', 'GPLANONE', 1, 'First', '{"kind":"user","id":"alice"}', '00000001'),
			('GPLANTWO-1', 'GPLANTWO', 1, 'Second', '{"kind":"user","id":"alice"}', '00000001');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
			('issue', 'GPLANONE-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0),
			('issue', 'GPLANTWO-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0),
			('note', 'plan-reuse-source', 'note', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('note', 'plan-reuse-source', 'mentions', 'issue', 'GPLANONE-1', now(), '{"kind":"user","id":"alice"}', 0)
	`)
	plans := map[string]int{
		"graph_nodes_row_security_stamp":     0,
		"graph_nodes_row_security_propagate": 0,
		"graph_tuples_row_security_stamp":    0,
	}
	config := database.Pool.Config().ConnConfig.Copy()
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Message == "PLANNER STATISTICS" {
			for function := range plans {
				if strings.Contains(notice.Where, function+"()") {
					plans[function]++
				}
			}
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	graphRelationshipExec(t, tx, keyFillSettings)
	graphRelationshipExec(t, tx, `set local client_min_messages = log;
		set local log_statement_stats = off; set local log_planner_stats = on`)
	graphRelationshipExec(t, tx, `
		update graph_tuples set to_id = 'GPLANTWO-1' where from_kind = 'note' and from_id = 'plan-reuse-source';
		update graph_tuples set project_key = project_key where from_kind = 'note' and from_id = 'plan-reuse-source';
		update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'note' and id = 'plan-reuse-source'
	`)
	for function, count := range plans {
		if count == 0 {
			t.Fatalf("the first writes reported no planning inside %s", function)
		}
		t.Logf("first writes planned %d statements inside %s", count, function)
		plans[function] = 0
	}
	graphRelationshipExec(t, tx, `
		update graph_nodes set made_by = '{"kind":"user","id":"carol"}' where kind = 'note' and id = 'plan-reuse-source';
		update graph_tuples set to_id = 'GPLANONE-1' where from_kind = 'note' and from_id = 'plan-reuse-source';
		update graph_tuples set project_key = 'GPLANTWO', owner = null, parties = null,
			target_project_keys = '{}' where from_kind = 'note' and from_id = 'plan-reuse-source'
	`)
	for function, count := range plans {
		if count != 0 {
			t.Errorf("repeated writes planned %d statements inside %s, want reused plans", count, function)
		}
	}
	graphRelationshipExec(t, tx, `set local log_planner_stats = off`)
	var mode, nodeOwner, tupleOwner string
	var tupleProject *string
	var targets, parties []string
	if err := tx.QueryRow(ctx, `select current_setting('plan_cache_mode'), n.owner, t.project_key, t.owner,
		t.parties, t.target_project_keys from graph_nodes n join graph_tuples t
		on t.from_kind = n.kind and t.from_id = n.id
		where n.kind = 'note' and n.id = 'plan-reuse-source'`).
		Scan(&mode, &nodeOwner, &tupleProject, &tupleOwner, &parties, &targets); err != nil {
		t.Fatal(err)
	}
	if mode != "force_custom_plan" || nodeOwner != "person:carol" || tupleProject != nil ||
		tupleOwner != "person:carol" || !slices.Equal(parties, []string{"person:carol"}) ||
		!slices.Equal(targets, []string{"GPLANONE"}) {
		t.Fatalf("after source replacement and forged protection: mode=%s node owner=%s tuple project=%v owner=%s parties=%v targets=%v",
			mode, nodeOwner, tupleProject, tupleOwner, parties, targets)
	}
}

func TestWorkflowPlacementRekeysExistingChildren(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values
			('WONE', 'First', 'alice@d.example'), ('WTWO', 'Second', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('WONE-1', 'WONE', 1, 'First', '{"kind":"user","id":"alice"}', '00000001'),
			('WTWO-1', 'WTWO', 1, 'Second', '{"kind":"user","id":"alice"}', '00000001');
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', 'placement-proof', 'step', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0);
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', 'placement-proof', 'role', 'value', 'implementer', now(), '{"kind":"user","id":"alice"}', 0)
	`)
	var owner string
	if err := database.Pool.QueryRow(ctx, `select owner from workflow_nodes where id = 'placement-proof'`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "person:alice" {
		t.Fatalf("unplaced workflow node owner = %q, want person:alice", owner)
	}
	for _, project := range []string{"WONE", "WTWO"} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		graphRelationshipExec(t, tx, `
			insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', 'placement-proof', 'part_of', 'issue', $1, now(), '{"kind":"user","id":"alice"}', 0)
		`, project+"-1")
		var nodeKey string
		var children int
		if err := tx.QueryRow(ctx, `
			select project_key, (select count(*) from workflow_tuples where from_id = n.id and project_key is distinct from $1)
			from workflow_nodes n where n.id = 'placement-proof'
		`, project).Scan(&nodeKey, &children); err != nil {
			t.Fatal(err)
		}
		if nodeKey != project || children != 0 {
			t.Fatalf("placement in %s: node project=%q stale children=%d", project, nodeKey, children)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGraphValueCopiesKeepTheirStampedProjectWhenLiveOwnershipMoves(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values
			('GCOLD', 'Original', 'alice@d.example'), ('GCNEW', 'Replacement', 'alice@d.example');
		insert into artifacts (id, slug, name, kind, created_by, session_id)
		values ('00000000-0000-4000-8000-000000000042', 'source', 'Source', 'doc',
			'{"kind":"user","id":"alice","project":"GCOLD"}', 'graph-copy');
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('00000000-0000-4000-8000-000000000042', 1, 'Original project words',
			'[{"kind":"user","id":"alice","project":"GCOLD"}]');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('artifact', 'agent/graph-copy/source', 'doc', 'project', 'live', '{}', now(),
			'{"kind":"user","id":"alice"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('artifact', 'agent/graph-copy/source', 'title', 'value', 'Original project words', now(),
			'{"kind":"user","id":"alice"}', 0)
	`)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	graphRelationshipExec(t, tx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ('00000000-0000-4000-8000-000000000042', 2, 'Replacement project words',
			'[{"kind":"user","id":"alice","project":"GCNEW"}]')
	`)
	if err := CopyKeys(ctx, tx, "artifacts", map[string]any{"id": "00000000-0000-4000-8000-000000000042"}); err != nil {
		t.Fatal(err)
	}
	graphRelationshipExec(t, tx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('artifact', 'agent/graph-copy/source', 'title', 'value', 'Replacement project words', now(),
			'{"kind":"user","id":"alice"}', 0)
	`)
	for _, words := range []struct {
		text, project string
	}{
		{"Original project words", "GCOLD"},
		{"Replacement project words", "GCNEW"},
	} {
		var project string
		if err := tx.QueryRow(ctx, `select project_key from graph_tuples
			where from_kind = 'artifact' and from_id = 'agent/graph-copy/source' and to_id = $1`, words.text).Scan(&project); err != nil {
			t.Fatal(err)
		}
		if project != words.project {
			t.Errorf("%q stamped project = %q, want %q", words.text, project, words.project)
		}
	}
	var current string
	if err := tx.QueryRow(ctx, `select subject_project from graph_nodes where kind = 'artifact' and id = 'agent/graph-copy/source'`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != "GCNEW" {
		t.Errorf("live node project = %q, want GCNEW", current)
	}
}

func TestHiddenAncestorPriorityMutationMaintainsVisibleDescendants(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee, visibility) values
			('PANC', 'Ancestor', 'alice@d.example', 'private'), ('PCHD', 'Child', 'alice@d.example', 'private');
		insert into issues (key, project_key, number, title, parent_key, priority, created_by, rank) values
			('PANC-1', 'PANC', 1, 'Ancestor', null, 2, '{"kind":"user","id":"alice"}', '00000001'),
			('PCHD-1', 'PCHD', 1, 'Child', 'PANC-1', null, '{"kind":"user","id":"alice"}', '00000001');
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('priority', 'inherited-proof', 'priority', 'project', 'live', '{}', now(),
			'{"kind":"user","id":"alice"}', 0);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', 'PANC-1', 'advances', 'priority', 'inherited-proof', now(), '{"kind":"user","id":"alice"}', 0)
	`)
	var inherited bool
	if err := database.Pool.QueryRow(ctx, `select inherited from priority_members
		where priority_id = 'inherited-proof' and issue_key = 'PCHD-1'`).Scan(&inherited); err != nil {
		t.Fatal(err)
	}
	if !inherited {
		t.Fatal("child has no inherited priority membership before retraction")
	}
	reader := graphRelationshipViewerOpen(t, database, `PCHD`, true)
	var memberKey string
	var memberOwn, memberInherited bool
	if err := reader.QueryRow(ctx, `select issue_key, own, inherited
		from priority_members where priority_id = 'inherited-proof'`).
		Scan(&memberKey, &memberOwn, &memberInherited); err != nil {
		t.Fatal(err)
	}
	if memberKey != "PCHD-1" || memberOwn || !memberInherited {
		t.Errorf("membership below a hidden ancestor = %s own=%t inherited=%t, want visible child inherited only", memberKey, memberOwn, memberInherited)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	tx := graphRelationshipViewer(t, database, `PANC`)
	if _, err := tx.Exec(ctx, `update issues set priority = 1 where key = 'PANC-1'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var priority int
	var source string
	if err := database.Pool.QueryRow(ctx, `select priority, priority_source from issue_resolved where issue_key = 'PCHD-1'`).Scan(&priority, &source); err != nil {
		t.Fatal(err)
	}
	if priority != 1 || source != "PANC-1" {
		t.Fatalf("child stored priority=%d source=%q, want 1 from PANC-1", priority, source)
	}
	tx = graphRelationshipViewerOpen(t, database, `PANC`, true)
	var hiddenChild int
	if err := tx.QueryRow(ctx, `select count(*) from issues where key = 'PCHD-1'`).Scan(&hiddenChild); err != nil {
		t.Fatal(err)
	}
	if hiddenChild != 0 {
		t.Fatalf("writer saw %d rows of hidden child PCHD-1, want 0", hiddenChild)
	}
	if _, err := tx.Exec(ctx, `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'PANC-1', 'advances', 'priority', 'inherited-proof', now(), '{"kind":"user","id":"alice"}', 0, false)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var members int
	if err := database.Pool.QueryRow(ctx, `select count(*) from priority_members where priority_id = 'inherited-proof'`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if members != 0 {
		t.Fatalf("retracted inherited priority retains %d memberships, want 0", members)
	}
}

func TestPriorityMembershipRequiresAVisiblePriority(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee, visibility) values
			('SECRET', 'Hidden ancestors', 'alice@d.example', 'private'), ('SURFACE', 'Visible descendants', 'alice@d.example', 'public');
		insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
			('SECRET-1', 'SECRET', 1, 'Hidden ancestor', null, '{"kind":"user","id":"alice"}', '00000001'),
			('SURFACE-1', 'SURFACE', 1, 'Visible child', 'SECRET-1', '{"kind":"user","id":"alice"}', '00000001'),
			('SECRET-2', 'SECRET', 2, 'Hidden intermediary', 'SURFACE-1', '{"kind":"user","id":"alice"}', '00000002'),
			('SURFACE-2', 'SURFACE', 2, 'Visible descendant', 'SECRET-2', '{"kind":"user","id":"alice"}', '00000002'),
			('SURFACE-3', 'SURFACE', 3, 'Unrelated issue', null, '{"kind":"user","id":"alice"}', '00000003');
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('priority', 'target-boundary-proof', 'priority', 'project', 'live', '{}', now(),
			'{"kind":"user","id":"alice"}', 0);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('issue', 'SECRET-1', 'advances', 'priority', 'target-boundary-proof', now(), '{"kind":"user","id":"alice"}', 0),
			('issue', 'SURFACE-1', 'advances', 'priority', 'target-boundary-proof', now(), '{"kind":"user","id":"alice"}', 0)
	`)
	type membership struct {
		issue, priority string
		own, inherited  bool
	}
	const membershipsOf = `select m.issue_key, m.priority_id, m.own, m.inherited
		from priority_members m
		join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id and live.state = 'live'
		where m.priority_id = any($1::text[])
		order by m.issue_key, m.priority_id`
	for _, test := range []relationshipPolicyCase{
		{name: "visible-project/limited", project: "SURFACE", person: "reader", want: 1},
		{name: "visible-project/full", project: "SURFACE", person: "reader", open: true, want: 1},
		{name: "hidden-project/limited", project: "SECRET", person: "reader"},
		{name: "hidden-project/full", project: "SECRET", person: "reader", open: true},
		{name: "deployment/full", owner: "deployment", person: "reader", open: true, want: 1},
		{name: "deployment/limited", owner: "deployment", person: "reader"},
		{name: "person/party", owner: "person:party", person: "party", want: 1},
		{name: "person/nonparty", owner: "person:party", person: "reader"},
		{name: "session/party", owner: "session:priority-boundary", person: "party", want: 1},
		{name: "session/nonparty", owner: "session:priority-boundary", person: "reader"},
		{name: "unfilled/full", person: "reader", open: true, want: 1},
		{name: "unfilled/limited", person: "reader"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stage := relationshipProbeTransaction(t, database)
			relationshipStageKeys(t, stage, "priority_nodes", test)
			if err := stage.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			tx := graphRelationshipViewerOpen(t, database, "SURFACE", test.open)
			graphRelationshipExec(t, tx, `select set_config('dispatch.viewer_person', $1, true),
				set_config('dispatch.viewer_session', 'priority-boundary', true)`, test.person)
			var role string
			var visible int
			if err := tx.QueryRow(ctx, `select current_user::text, count(*) from priority_nodes
				where kind = 'priority' and id = 'target-boundary-proof'`).Scan(&role, &visible); err != nil {
				t.Fatal(err)
			}
			if role != RequestRole || visible != test.want {
				t.Fatalf("priority target as %s read %d rows, want %d", role, visible, test.want)
			}
			rows, err := tx.Query(ctx, membershipsOf, []string{"target-boundary-proof", "missing-boundary-priority"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (membership, error) {
				var member membership
				err := row.Scan(&member.issue, &member.priority, &member.own, &member.inherited)
				return member, err
			})
			if err != nil {
				t.Fatal(err)
			}
			var want []membership
			if test.want == 1 {
				want = []membership{
					{"SURFACE-1", "target-boundary-proof", true, true},
					{"SURFACE-2", "target-boundary-proof", false, true},
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("memberships = %+v, want %+v", got, want)
			}
		})
	}
	t.Run("unset-viewer", func(t *testing.T) {
		tx := relationshipProbeTransaction(t, database)
		graphRelationshipExec(t, tx, `select set_config('dispatch.viewer_sees', '', true),
			set_config('dispatch.viewer_open', '', true), set_config('dispatch.viewer_person', '', true),
			set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`)
		read := func() int {
			t.Helper()
			var members int
			if err := tx.QueryRow(ctx, `select count(*) from (`+membershipsOf+`) held`, []string{"target-boundary-proof"}).Scan(&members); err != nil {
				t.Fatal(err)
			}
			return members
		}
		if members := read(); members == 0 {
			t.Fatal("the tables' owner reads no membership, so the request's empty answer would prove nothing")
		}
		graphRelationshipExec(t, tx, `set local role dispatch_app`)
		if members := read(); members != 0 {
			t.Errorf("a request without a viewer read %d memberships, want 0", members)
		}
	})
}

func TestPriorityMemberHelperRequiresVisiblePriorityTarget(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into projects (key, name, default_assignee, visibility) values
			('SECRET', 'Hidden ancestors', 'alice@d.example', 'private'), ('SURFACE', 'Visible descendants', 'alice@d.example', 'public');
		insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
			('SECRET-1', 'SECRET', 1, 'Hidden ancestor', null, '{"kind":"user","id":"alice"}', '00000001'),
			('SURFACE-1', 'SURFACE', 1, 'Visible child', 'SECRET-1', '{"kind":"user","id":"alice"}', '00000001'),
			('SECRET-2', 'SECRET', 2, 'Hidden intermediary', 'SURFACE-1', '{"kind":"user","id":"alice"}', '00000002'),
			('SURFACE-2', 'SURFACE', 2, 'Visible descendant', 'SECRET-2', '{"kind":"user","id":"alice"}', '00000002'),
			('SURFACE-3', 'SURFACE', 3, 'Unrelated issue', null, '{"kind":"user","id":"alice"}', '00000003');
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('priority', 'target-boundary-proof', 'priority', 'project', 'live', '{}', now(),
			'{"kind":"user","id":"alice"}', 0);
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('issue', 'SECRET-1', 'advances', 'priority', 'target-boundary-proof', now(), '{"kind":"user","id":"alice"}', 0),
			('issue', 'SURFACE-1', 'advances', 'priority', 'target-boundary-proof', now(), '{"kind":"user","id":"alice"}', 0)
	`)
	type membership struct {
		issue, priority string
		own, inherited  bool
	}
	for _, test := range []relationshipPolicyCase{
		{name: "visible-project/limited", project: "SURFACE", person: "reader", want: 1},
		{name: "visible-project/full", project: "SURFACE", person: "reader", open: true, want: 1},
		{name: "hidden-project/limited", project: "SECRET", person: "reader"},
		{name: "hidden-project/full", project: "SECRET", person: "reader", open: true},
		{name: "deployment/full", owner: "deployment", person: "reader", open: true, want: 1},
		{name: "deployment/limited", owner: "deployment", person: "reader"},
		{name: "person/party", owner: "person:party", person: "party", want: 1},
		{name: "person/nonparty", owner: "person:party", person: "reader"},
		{name: "session/party", owner: "session:priority-boundary", person: "party", want: 1},
		{name: "session/nonparty", owner: "session:priority-boundary", person: "reader"},
		{name: "unfilled/full", person: "reader", open: true, want: 1},
		{name: "unfilled/limited", person: "reader"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stage := relationshipProbeTransaction(t, database)
			relationshipStageKeys(t, stage, "priority_nodes", test)
			if err := stage.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			tx := graphRelationshipViewerOpen(t, database, "SURFACE", test.open)
			graphRelationshipExec(t, tx, `select set_config('dispatch.viewer_person', $1, true),
				set_config('dispatch.viewer_session', 'priority-boundary', true)`, test.person)
			var role string
			var visible int
			if err := tx.QueryRow(ctx, `select current_user::text, count(*) from priority_nodes
				where kind = 'priority' and id = 'target-boundary-proof'`).Scan(&role, &visible); err != nil {
				t.Fatal(err)
			}
			if role != RequestRole || visible != test.want {
				t.Fatalf("priority target as %s read %d rows, want %d", role, visible, test.want)
			}
			rows, err := tx.Query(ctx, `select issue_key, priority_id, own, inherited
				from public.dispatch_priority_members_for_viewer(array['target-boundary-proof', 'missing-boundary-priority'])
				order by issue_key, priority_id`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (membership, error) {
				var member membership
				err := row.Scan(&member.issue, &member.priority, &member.own, &member.inherited)
				return member, err
			})
			if err != nil {
				t.Fatal(err)
			}
			var want []membership
			if test.want == 1 {
				want = []membership{
					{"SURFACE-1", "target-boundary-proof", true, true},
					{"SURFACE-2", "target-boundary-proof", false, true},
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("priority helper memberships = %+v, want %+v", got, want)
			}
		})
	}
	for _, request := range []bool{false, true} {
		name := "unset-viewer/owner"
		if request {
			name = "unset-viewer/request"
		}
		t.Run(name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			graphRelationshipExec(t, tx, `select set_config('dispatch.viewer_sees', '', true),
				set_config('dispatch.viewer_open', '', true), set_config('dispatch.viewer_person', '', true),
				set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`)
			if request {
				graphRelationshipExec(t, tx, `set local role dispatch_app`)
			}
			var members int
			if err := tx.QueryRow(ctx, `select count(*)
				from public.dispatch_priority_members_for_viewer(array['target-boundary-proof'])`).Scan(&members); err != nil {
				t.Fatal(err)
			}
			if members != 0 {
				t.Errorf("priority helper without viewer returned %d memberships, want 0", members)
			}
		})
	}
}

func graphRelationshipViewer(t *testing.T, database *Store, projects string) pgx.Tx {
	t.Helper()
	return graphRelationshipViewerOpen(t, database, projects, false)
}

func graphRelationshipViewerOpen(t *testing.T, database *Store, projects string, open bool) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	openSetting := "false"
	if open {
		openSetting = "true"
	}
	graphRelationshipExec(t, tx, `set local role dispatch_app`)
	graphRelationshipExec(t, tx, `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', $2, true),
		set_config('dispatch.viewer_person', 'alice', true), set_config('dispatch.viewer_session', '', true),
		set_config('dispatch.viewer_project', '', true)`, projects, openSetting)
	return tx
}

func graphRelationshipExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), statement, args...); err != nil {
		t.Fatal(err)
	}
}
