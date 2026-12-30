package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

var workflowStepTables = []string{"workflow_step_order"}

var workflowStepViews = []string{"workflow_step_counts", "workflow_step_groups"}

var workflowStepFunctionSignatures = []string{
	"workflow_sync_step(text)", "workflow_sync_step_node()", "workflow_sync_step_link()", "workflow_truncate_step_order()",
}

func seedWorkflowStepRows(t *testing.T, database *Store) {
	t.Helper()
	seedIssuePolicy(t, database)
	contentExec(t, database, `insert into workflow_nodes
		(kind, id, supertag, visibility, state, made_at, made_by, attributes, source_event)
		values ('step', 'public-step', 'step', 'project', 'live', now(), '{"kind":"user","id":"alice"}', '{"task":"public","generation":1}', 0),
			('step', 'private-step', 'step', 'project', 'live', now(), '{"kind":"user","id":"alice"}', '{"task":"private","generation":1}', 0)`)
	contentExec(t, database, `insert into workflow_tuples
		(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', 'public-step', 'part_of', 'issue', 'PUB-1', now(), '{"kind":"user","id":"alice"}', 0),
			('step', 'private-step', 'part_of', 'issue', 'PRIV-1', now(), '{"kind":"user","id":"alice"}', 0)`)
}

func TestWorkflowStepProjectionKeepsTheIssueProtection(t *testing.T) {
	t.Parallel()
	for _, part := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"each reader gets the rows of the issues that they see", workflowStepsAnswerByPolicyAndRunAsTheirOwner},
		{"no request writes a row", workflowStepsTakeNoRequestsWrite},
		{"a write counts every source, whoever makes it", workflowStepsCountSourcesTheirWriterCannotRead},
		{"a second placement and a hidden step are refused whole", workflowStepsRefuseMixedProtectionWhole},
		{"control: without the placement guard", workflowStepsCountAHiddenStepWithoutTheGuard},
		{"a moved step takes its new issue's protection", workflowStepsFollowAMovedStep},
		{"the runs stay as they were under a stamp of protection", workflowStepsKeepTheirRowsUnderAStampOfProtection},
	} {
		t.Run(part.name, part.run)
	}
}

// requireWorkflowStepRecount compares the projection and its two views with a recount of their sources over every issue, and
// answers that recount.
func requireWorkflowStepRecount(t *testing.T, q Queryer, after string) string {
	t.Helper()
	var recounted, held string
	if err := q.QueryRow(t.Context(), `with placed as (
			select t.seq, n.id, t.to_id as issue, coalesce(n.attributes->>'task', '') as task,
				coalesce((n.attributes->>'generation')::bigint, 0) as generation, coalesce(n.attributes->>'started_at', '') as started
			from public.workflow_tuples t join public.workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
			where t.from_kind = 'step' and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted),
		recounted as (
			select concat_ws(' ', 'order', issue, task, seq, id) as line from placed
			union all select concat_ws(' ', 'group', issue, task, count(*), (array_agg(id order by generation, started, id collate "C"))[1]) from placed group by issue, task
			union all select concat_ws(' ', 'count', issue, count(*)) from placed group by issue),
		held as (
			select concat_ws(' ', 'order', issue, task, edge, id) as line from public.workflow_step_order
			union all select concat_ws(' ', 'group', issue, task, runs, id) from public.workflow_step_groups
			union all select concat_ws(' ', 'count', issue, runs) from public.workflow_step_counts)
		select (select coalesce(string_agg(line, E'\n' order by line), '') from recounted),
			(select coalesce(string_agg(line, E'\n' order by line), '') from held)`).Scan(&recounted, &held); err != nil {
		t.Fatal(err)
	}
	if held != recounted {
		t.Errorf("after %s the projections hold\n%s\nwant the recount of their sources\n%s", after, held, recounted)
	}
	return recounted
}

func workflowStepContents(t *testing.T, q Queryer) string {
	t.Helper()
	var contents string
	if err := q.QueryRow(t.Context(), `select jsonb_build_array(
		(select coalesce(jsonb_agg(to_jsonb(o) order by edge), '[]') from workflow_step_order o),
		(select coalesce(jsonb_agg(to_jsonb(g) order by issue, task), '[]') from workflow_step_groups g),
		(select coalesce(jsonb_agg(to_jsonb(c) order by issue), '[]') from workflow_step_counts c))::text`).Scan(&contents); err != nil {
		t.Fatal(err)
	}
	return contents
}

func workflowStepsRefuseMixedProtectionWhole(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	before := workflowStepContents(t, database.Pool)
	for _, statement := range []string{
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', 'public-step', 'part_of', 'issue', 'PRIV-1', now(), '{"kind":"user","id":"alice"}', 0)`,
		`update workflow_nodes set state = 'gone' where kind = 'step' and id = 'public-step'`,
		`update workflow_nodes set visibility = 'private' where kind = 'step' and id = 'public-step'`,
	} {
		_, err := database.Pool.Exec(t.Context(), statement)
		if !ReadSQLState(err).Is("23514") || !strings.Contains(err.Error(), "public-step") {
			t.Fatalf("invalid placement or protection answered %v, want a check refusal naming its step", err)
		}
		if after := workflowStepContents(t, database.Pool); after != before {
			t.Fatalf("refused source write changed projections: %s, want %s", after, before)
		}
	}
	contentWant(t, database, `select count(*)::text from workflow_tuples where from_id = 'public-step' and kind = 'part_of' and asserted`, "1")
	contentWant(t, database, `select state || ':' || visibility from workflow_nodes where kind = 'step' and id = 'public-step'`, "live:project")
}

func workflowStepsCountAHiddenStepWithoutTheGuard(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	tx := readerTx(t, database)
	var definition string
	if err := tx.QueryRow(t.Context(), `select pg_get_functiondef('public.workflow_sync_step(text)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	start := strings.Index(definition, "  if (select count(*) from public.workflow_tuples")
	if start < 0 {
		t.Fatal("the asserted-placement invariant is absent")
	}
	end := strings.Index(definition[start:], "  end if;")
	if end < 0 {
		t.Fatal("the asserted-placement invariant has no end")
	}
	readerSQL(t, tx, definition[:start]+definition[start+end+len("  end if;"):])
	readerSQL(t, tx, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', 'public-step', 'part_of', 'issue', 'PRIV-1', now(), '{"kind":"user","id":"alice"}', 0)`)
	readerSQL(t, tx, `set constraints all immediate;
		alter table workflow_nodes enable row level security;
		create policy workflow_step_control on workflow_nodes to dispatch_app using (not exists (select from workflow_tuples t
			where t.from_kind = workflow_nodes.kind and t.from_id = workflow_nodes.id and t.kind = 'part_of' and t.asserted
				and t.to_id not in (select key from issues)));
		set local role dispatch_app`)
	if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"PUB"}}); err != nil {
		t.Fatal(err)
	}
	var counted, held int
	if err := tx.QueryRow(t.Context(), `select (select runs from workflow_step_counts where issue = 'PUB-1'),
		(select count(*) from workflow_nodes where kind = 'step' and id = 'public-step')`).Scan(&counted, &held); err != nil {
		t.Fatal(err)
	}
	if counted != 1 || held != 0 {
		t.Fatalf("guard control counted %d public runs and exposed %d source nodes, want one counted hidden step", counted, held)
	}
}

func workflowStepsAnswerByPolicyAndRunAsTheirOwner(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	for _, table := range workflowStepTables {
		if class := RowSecurityClasses[table].Class; class != RowSecurityProject {
			t.Errorf("%s has the class %v, want its issue's project", table, class)
		}
		contentWant(t, database, `select string_agg(issue || ' ' || project_key, ', ' order by issue) from `+table, "PRIV-1 PRIV, PUB-1 PUB")
		contentWant(t, database, `select concat_ws(' ', c.relrowsecurity, (select string_agg(p.polname, ' ' order by p.polname) from pg_policy p where p.polrelid = c.oid))
			from pg_class c where c.oid = 'public.`+table+`'::regclass`, "t dispatch_open_role dispatch_other_roles dispatch_row_security")
	}
	for _, view := range workflowStepViews {
		if class := RowSecurityClasses[view]; class.Class != RowSecurityProject || !class.View {
			t.Errorf("%s is registered as %+v, want a view of its issue's project", view, class)
		}
		contentWant(t, database, `select coalesce(array_to_string(reloptions, ' '), '') from pg_class where oid = 'public.`+view+`'::regclass`, "security_invoker=true")
	}
	for _, role := range []string{RequestRole, "select_only"} {
		for _, installed := range []bool{false, true} {
			t.Run(role+"/viewer="+map[bool]string{false: "unset", true: "public"}[installed], func(t *testing.T) {
				tx := readerTx(t, database)
				login := role
				if role == "select_only" {
					login = "projection_select_" + randomDatabaseSuffix(t)
					readerSQL(t, tx, "create role "+login+" nologin nosuperuser nobypassrls; grant usage on schema public to "+login+
						"; grant select on workflow_step_order, workflow_step_groups, workflow_step_counts, workflow_step_fill to "+login+
						"; grant "+login+" to current_user with set true, inherit false")
				}
				readerSQL(t, tx, "set local role "+login)
				if installed {
					if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"PUB"}}); err != nil {
						t.Fatal(err)
					}
				}
				for _, table := range slices.Concat(workflowStepTables, workflowStepViews, []string{"workflow_step_fill"}) {
					child, err := tx.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					var count int
					err = child.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&count)
					_ = child.Rollback(t.Context())
					want := 0
					if role != RequestRole {
						want = 2
						if table == "workflow_step_fill" {
							want = 1
						}
					} else if installed && table != "workflow_step_fill" {
						want = 1
					}
					if err != nil && !refusedByPolicy(err) || err == nil && count != want || want > 0 && err != nil {
						t.Errorf("%s returned %d rows, %v; want %d or a policy refusal for a closed read", table, count, err, want)
					}
				}
			})
		}
	}
	for _, signature := range workflowStepFunctionSignatures {
		var owner, pinned, open bool
		if err := database.Pool.QueryRow(t.Context(), `select prosecdef, proconfig @> array['search_path=pg_catalog, public, pg_temp'],
			exists (select from aclexplode(coalesce(proacl, acldefault('f', proowner))) held where held.grantee <> proowner and held.privilege_type = 'EXECUTE')
			from pg_proc where oid = $1::regprocedure`, signature).Scan(&owner, &pinned, &open); err != nil || !owner || !pinned || open {
			t.Errorf("%s runs as its owner=%t, pins its search_path=%t, open to another role=%t: %v", signature, owner, pinned, open, err)
		}
	}
}

func workflowStepsCountSourcesTheirWriterCannotRead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	tx := readerTx(t, database)
	if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"PUB"}}); err != nil {
		t.Fatal(err)
	}
	const added = `insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, attributes, source_event)
			values ('step', $1, 'step', 'project', 'live', now(), '{"kind":"user","id":"alice"}', '{"task":"added","generation":1}', 0)`
	const placed = `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', $1, 'part_of', 'issue', $2, now(), '{"kind":"user","id":"alice"}', 0)`
	const openSources = `alter table workflow_nodes enable row level security;
			create policy workflow_step_hidden_nodes on workflow_nodes to dispatch_app using (false) with check (true);
			alter table workflow_tuples enable row level security;
			create policy workflow_step_open_tuples on workflow_tuples to dispatch_app using (true) with check (true)`
	before := requireWorkflowStepRecount(t, tx, "the seed")
	for _, write := range []struct {
		name       string
		setup      string
		statements []string
		arguments  [][]any
	}{
		{"a run added to the issue that the writer reads", "", []string{added, placed}, [][]any{{"readable-step"}, {"readable-step", "PUB-1"}}},
		{"a run added to a hidden issue", openSources, []string{added, placed}, [][]any{{"added-step"}, {"added-step", "PRIV-1"}}},
		{"a retracted placement of a hidden issue", "", []string{`update workflow_tuples set asserted = false
			where from_kind = 'step' and from_id = 'private-step' and kind = 'part_of'`}, [][]any{nil}},
		{"a deleted placement of a hidden issue", "", []string{`delete from workflow_tuples
			where from_kind = 'step' and from_id = 'added-step' and kind = 'part_of'`}, [][]any{nil}},
	} {
		if write.setup != "" {
			readerSQL(t, tx, write.setup)
		}
		readerSQL(t, tx, "set local role dispatch_app")
		for index, statement := range write.statements {
			if tag, err := tx.Exec(t.Context(), statement, write.arguments[index]...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %v, %d rows, want one", write.name, err, tag.RowsAffected())
			}
		}
		readerSQL(t, tx, "reset role")
		recounted := requireWorkflowStepRecount(t, tx, write.name)
		if recounted == before {
			t.Errorf("%s leaves the recount as it was, so it shows nothing", write.name)
		}
		before = recounted
	}
	for _, signature := range workflowStepFunctionSignatures {
		readerSQL(t, tx, "alter function public."+signature+" security invoker")
	}
	readerSQL(t, tx, "grant execute on all functions in schema public to dispatch_app; set local role dispatch_app")
	if _, err := tx.Exec(t.Context(), added, "caller-step"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !strings.Contains(err.Error(), "workflow_step_order") {
		t.Errorf("control: with the writer's own rights a new run answers %v, want workflow_step_order refused", err)
	}
}

func workflowStepsTakeNoRequestsWrite(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	const rights = "insert, update, delete on workflow_step_order, workflow_step_groups, workflow_step_counts"
	contentWant(t, database, `select coalesce(string_agg(relation || '/' || privilege, ' '), '')
		from unnest(array['workflow_step_order', 'workflow_step_groups', 'workflow_step_counts']) relation
		cross join unnest(array['INSERT', 'UPDATE', 'DELETE']) privilege
		where has_table_privilege('dispatch_app', relation, privilege)`, "")
	for _, granted := range []bool{false, true} {
		tx := readerTx(t, database)
		if granted {
			readerSQL(t, tx, "grant "+rights+" to dispatch_app")
		}
		if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"PUB"}}); err != nil {
			t.Fatal(err)
		}
		readerSQL(t, tx, "set local role dispatch_app")
		for _, write := range []struct{ relation, statement, view string }{
			{"workflow_step_order", `insert into workflow_step_order (edge, id, issue, task, generation, started) values (-1, 'written-step', 'PUB-1', 'written', 1, '')`, ""},
			{"workflow_step_order", `update workflow_step_order set started = '2026' where issue = 'PUB-1'`, ""},
			{"workflow_step_order", `delete from workflow_step_order where issue = 'PUB-1'`, ""},
			{"workflow_step_groups", `insert into workflow_step_groups (issue, task, runs, generation, started, id) values ('PUB-1', 'written', 9, 1, '', 'written-step')`, "cannot insert into view"},
			{"workflow_step_groups", `update workflow_step_groups set runs = 9 where issue = 'PUB-1'`, "cannot update view"},
			{"workflow_step_groups", `delete from workflow_step_groups where issue = 'PUB-1'`, "cannot delete from view"},
			{"workflow_step_counts", `insert into workflow_step_counts (issue, runs) values ('PUB-1', 9)`, "cannot insert into view"},
			{"workflow_step_counts", `update workflow_step_counts set runs = 9 where issue = 'PUB-1'`, "cannot update view"},
			{"workflow_step_counts", `delete from workflow_step_counts where issue = 'PUB-1'`, "cannot delete from view"},
		} {
			child, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			tag, err := child.Exec(t.Context(), write.statement)
			_ = child.Rollback(t.Context())
			if granted && write.view == "" {
				if err != nil || tag.RowsAffected() != 1 {
					t.Errorf("control: with the rights given back, %s answers %v and %d rows, want it done", write.statement, err, tag.RowsAffected())
				}
				continue
			}
			state, refusal := pgerrcode.InsufficientPrivilege, "permission denied for table"
			if write.view != "" {
				state, refusal = pgerrcode.ObjectNotInPrerequisiteState, write.view
			}
			if !ReadSQLState(err).Is(state) || !strings.Contains(err.Error(), refusal) || !strings.Contains(err.Error(), write.relation) {
				t.Errorf("%s answers %v, want %s %s", write.statement, err, refusal, write.relation)
			}
		}
	}
}

func workflowStepsFollowAMovedStep(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	contentExec(t, database, `update workflow_tuples set asserted = false
		where from_kind = 'step' and from_id = 'public-step' and kind = 'part_of' and to_kind = 'issue' and asserted`)
	contentWant(t, database, `select count(*)::text from (select issue from workflow_step_order union all select issue from workflow_step_groups
		union all select issue from workflow_step_counts) held where issue = 'PUB-1'`, "0")
	contentExec(t, database, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', 'public-step', 'part_of', 'issue', 'PRIV-1', now(), '{"kind":"user","id":"alice"}', 0)`)
	contentWant(t, database, `select string_agg(concat_ws(' ', id, issue, project_key), ', ' order by id) from workflow_step_order`,
		"private-step PRIV-1 PRIV, public-step PRIV-1 PRIV")
	requireWorkflowStepRecount(t, database.Pool, "the move of the step")
}

func workflowStepsKeepTheirRowsUnderAStampOfProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	before := requireWorkflowStepRecount(t, database.Pool, "the seed")
	if err := database.FillWorkflowStepOrder(t.Context()); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select done::text from workflow_step_fill where singleton`, "true")
	stripRowSecurityProtection(t, database, workflowStepTables)
	fillRowSecurityKeys(t, database)
	if after := requireWorkflowStepRecount(t, database.Pool, "the fill of the keys"); after != before {
		t.Errorf("the fill of the keys changed the runs to\n%s\nwant\n%s", after, before)
	}
	contentWant(t, database, `select string_agg(issue || ' ' || project_key, ', ' order by issue) from workflow_step_order`, "PRIV-1 PRIV, PUB-1 PUB")

	const rowVersions = `select string_agg(concat_ws(' ', issue, xmin, ctid), ', ' order by issue) from workflow_step_order`
	var held string
	if err := database.Pool.QueryRow(t.Context(), rowVersions).Scan(&held); err != nil {
		t.Fatal(err)
	}
	contentExec(t, database, `delete from key_fills where table_name = 'workflow_step_order'`)
	fillRowSecurityKeys(t, database)
	contentWant(t, database, rowVersions, held)
}

func workflowStepKeyCase() rowSecurityKeyCase {
	const placed = `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', $1, 'part_of', 'issue', $2, now(), '{"kind":"user","id":"carol"}', 0)`
	run := func(t *testing.T, database *Store, id, task, issue string) {
		t.Helper()
		contentExec(t, database, `insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, attributes, source_event)
			values ('step', $1, 'step', 'project', 'live', now(), '{"kind":"user","id":"carol"}',
				jsonb_build_object('task', $2::text, 'generation', 1, 'started_at', '2026-12-29T01:00:00Z'), 0)`, id, task)
		contentExec(t, database, placed, id, issue)
	}
	return rowSecurityKeyCase{
		Name:   "workflow-steps",
		Tables: workflowStepTables,
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			run(t, database, "keycase-a", "a", "KEYCASE-1")
			run(t, database, "keycase-b", "b", "KEYCASE-2")
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update workflow_tuples set asserted = false
				where from_kind = 'step' and from_id = 'keycase-a' and kind = 'part_of' and to_kind = 'issue' and asserted`)
			contentExec(t, database, placed, "keycase-a", "KEYCASE-2")
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update workflow_nodes set attributes = attributes || '{"started_at":"2026-12-29T00:00:00Z"}' where kind = 'step'`)
			run(t, database, "keycase-a-again", "a", "KEYCASE-1")
			run(t, database, "keycase-b-again", "b", "KEYCASE-2")
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			issues := [2]string{"KEYCASE-1", "KEYCASE-2"}
			switch phase {
			case "moved":
				issues = [2]string{"", "KEYCASE-2,KEYCASE-2"}
			case "old-write":
				issues = [2]string{"KEYCASE-1,KEYCASE-1", "KEYCASE-2,KEYCASE-2"}
			}
			requireIssuesKeyed(t, database, "workflow_step_order", "issue", issues)
		},
	}
}
