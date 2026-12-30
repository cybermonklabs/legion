package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const workflowStepMaintenanceVersion = 20261229231400

var workflowStepFunctionSignatures = []string{
	"workflow_step_group_changed(text,text,bigint)", "workflow_step_order_changed()", "workflow_sync_step(text)",
	"workflow_sync_step_node()", "workflow_sync_step_link()", "workflow_truncate_step_order()",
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
		{"a stamp of protection alone recounts nothing", workflowStepsKeepTheirRowsUnderAStampOfProtection},
	} {
		t.Run(part.name, part.run)
	}
}

// requireWorkflowStepRecount compares the three projections with a recount of their sources over every issue, and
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
	ownerExec(t, tx, definition[:start]+definition[start+end+len("  end if;"):])
	ownerExec(t, tx, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', 'public-step', 'part_of', 'issue', 'PRIV-1', now(), '{"kind":"user","id":"alice"}', 0)`)
	ownerExec(t, tx, `set constraints all immediate;
		alter table workflow_nodes enable row level security;
		create policy workflow_step_control on workflow_nodes to dispatch_app using (project_key = any((select dispatch_viewer_projects())::text[]));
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
			from pg_class c where c.oid = 'public.`+table+`'::regclass`, "t dispatch_other_roles dispatch_row_security")
	}
	for _, role := range []string{RequestRole, "select_only"} {
		for _, installed := range []bool{false, true} {
			t.Run(role+"/viewer="+map[bool]string{false: "unset", true: "public"}[installed], func(t *testing.T) {
				tx := readerTx(t, database)
				login := role
				if role == "select_only" {
					login = "projection_select_" + randomDatabaseSuffix(t)
					ownerExec(t, tx, "create role "+login+" nologin nosuperuser nobypassrls; grant usage on schema public to "+login+
						"; grant select on workflow_step_order, workflow_step_groups, workflow_step_counts, workflow_step_fill to "+login+
						"; grant "+login+" to current_user with set true, inherit false")
				}
				ownerExec(t, tx, "set local role "+login)
				if installed {
					if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"PUB"}}); err != nil {
						t.Fatal(err)
					}
				}
				for _, table := range append(slices.Clone(workflowStepTables), "workflow_step_fill") {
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
			exists (select from aclexplode(coalesce(proacl, acldefault('f', proowner))) held where held.grantee = 0 and held.privilege_type = 'EXECUTE')
			from pg_proc where oid = $1::regprocedure`, signature).Scan(&owner, &pinned, &open); err != nil || !owner || !pinned || open {
			t.Errorf("%s owner=%t pinned=%t public=%t: %v", signature, owner, pinned, open, err)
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
			ownerExec(t, tx, write.setup)
		}
		ownerExec(t, tx, "set local role dispatch_app")
		for index, statement := range write.statements {
			if tag, err := tx.Exec(t.Context(), statement, write.arguments[index]...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %v, %d rows, want one", write.name, err, tag.RowsAffected())
			}
		}
		ownerExec(t, tx, "reset role")
		recounted := requireWorkflowStepRecount(t, tx, write.name)
		if recounted == before {
			t.Errorf("%s leaves the recount as it was, so it shows nothing", write.name)
		}
		before = recounted
	}
	for _, signature := range workflowStepFunctionSignatures {
		ownerExec(t, tx, "alter function public."+signature+" security invoker")
	}
	ownerExec(t, tx, "grant execute on all functions in schema public to dispatch_app; set local role dispatch_app")
	if _, err := tx.Exec(t.Context(), added, "caller-step"); err != nil {
		t.Fatalf("control: add a run that no issue holds yet: %v", err)
	}
	if _, err := tx.Exec(t.Context(), placed, "caller-step", "PRIV-1"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("control: with the writer's own rights the placement answers %v, want it refused", err)
	}
}

func workflowStepsTakeNoRequestsWrite(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	contentExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-2', 'PUB', 2, 'Visible without steps', '{"kind":"user","id":"alice"}', '00000003')`)
	const rights = "insert, update, delete on workflow_step_order, workflow_step_groups, workflow_step_counts"
	for _, granted := range []bool{false, true} {
		tx := readerTx(t, database)
		if granted {
			ownerExec(t, tx, "grant "+rights+" to dispatch_app")
		}
		if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"PUB"}}); err != nil {
			t.Fatal(err)
		}
		ownerExec(t, tx, "set local role dispatch_app")
		for _, write := range []struct{ table, statement string }{
			{"workflow_step_order", `insert into workflow_step_order (edge, id, issue, task, generation, started) values (-1, 'written-step', 'PUB-1', 'written', 1, '')`},
			{"workflow_step_order", `update workflow_step_order set started = '2026' where issue = 'PUB-1'`},
			{"workflow_step_order", `delete from workflow_step_order where issue = 'PUB-1'`},
			{"workflow_step_groups", `insert into workflow_step_groups (issue, task, runs, generation, started, id) values ('PUB-1', 'written', 9, 1, '', 'written-step')`},
			{"workflow_step_groups", `update workflow_step_groups set runs = 9 where issue = 'PUB-1'`},
			{"workflow_step_groups", `delete from workflow_step_groups where issue = 'PUB-1'`},
			{"workflow_step_counts", `delete from workflow_step_counts where issue = 'PUB-1'`},
			{"workflow_step_counts", `insert into workflow_step_counts (issue, runs) values ('PUB-2', 9)`},
			{"workflow_step_counts", `update workflow_step_counts set runs = 9 where issue = 'PUB-1'`},
		} {
			child, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			tag, err := child.Exec(t.Context(), write.statement)
			_ = child.Rollback(t.Context())
			if granted {
				if err != nil || tag.RowsAffected() == 0 {
					t.Errorf("control: with the rights given back, %s answers %v and %d rows, want it done", write.statement, err, tag.RowsAffected())
				}
				continue
			}
			if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !strings.Contains(err.Error(), "permission denied for table "+write.table) {
				t.Errorf("%s answers %v, want the right refused", write.statement, err)
			}
		}
	}
}

func TestWorkflowStepMaintenanceRefusesATriggerBoundBeforeIt(t *testing.T) {
	t.Parallel()
	const (
		bind = `create temporary table bound (key text);
			create trigger bound_truncate after truncate on pg_temp.bound for each statement execute function public.workflow_truncate_step_order()`
		fire = `truncate pg_temp.bound`
	)
	for _, change := range []struct {
		name    string
		apply   func(context.Context, *Store) error
		refused bool
	}{
		{"as released", func(ctx context.Context, database *Store) error {
			return database.MigrateThrough(ctx, workflowStepMaintenanceVersion)
		}, true},
		{"control: the owner's rights alone", func(ctx context.Context, database *Store) error {
			_, err := database.Pool.Exec(ctx, `revoke all on function public.workflow_truncate_step_order() from public;
				alter function public.workflow_truncate_step_order() security definer`)
			return err
		}, false},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, workflowStepMaintenanceVersion))
			execFixture(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
			execFixture(t, ctx, database, "hold a count", `insert into workflow_step_counts (issue, runs) values ('HIDDEN-1', 1)`)
			reader := connectForTest(t, ctx, database)
			if err := execAsReader(ctx, reader, bind); err != nil {
				t.Fatalf("bind the function to the reader's temporary table: %v", err)
			}
			if err := execAsReader(ctx, reader, fire); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("control: before the migration the trigger answers %v, want the reader refused the step records", err)
			}

			err := change.apply(ctx, database)
			fired := execAsReader(ctx, reader, fire)
			held := readText(t, database, `select count(*)::text from workflow_step_counts`)
			if !change.refused {
				if err != nil || fired != nil || held != "0" {
					t.Errorf("control: the conversion answers %v and the reader's trigger %v with %s counts left, want the records emptied", err, fired, held)
				}
				return
			}
			if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "bound_truncate") ||
				!strings.Contains(err.Error(), "public.workflow_truncate_step_order()") {
				t.Fatalf("the migration beside the reader's trigger answers %v, want it refused by name", err)
			}
			if !ReadSQLState(fired).Is(pgerrcode.InsufficientPrivilege) || held != "1" {
				t.Errorf("after the refusal the reader's trigger answers %v with %s counts left, want it refused and one", fired, held)
			}
			if err := execAsReader(ctx, reader, `drop trigger bound_truncate on pg_temp.bound`); err != nil {
				t.Fatal(err)
			}
			if err := change.apply(ctx, database); err != nil {
				t.Errorf("the migration once the trigger is gone: %v", err)
			}
		})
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
	contentWant(t, database, `select string_agg(concat_ws(' ', task, issue, runs, project_key), ', ' order by task) from workflow_step_groups`,
		"private PRIV-1 1 PRIV, public PRIV-1 1 PRIV")
	contentWant(t, database, `select string_agg(concat_ws(' ', issue, runs, project_key), ', ' order by issue) from workflow_step_counts`, "PRIV-1 2 PRIV")
}

func workflowStepsKeepTheirRowsUnderAStampOfProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWorkflowStepRows(t, database)
	if err := database.FillWorkflowStepOrder(t.Context()); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select done::text from workflow_step_fill where singleton`, "true")
	stripRowSecurityProtection(t, database, workflowStepTables)
	fillRowSecurityKeyCaseTables(t, database, workflowStepTables...)
	requireWorkflowStepRecount(t, database.Pool, "the fill of the keys")

	versions := func(q Queryer, issues string) string {
		t.Helper()
		var held string
		if err := q.QueryRow(t.Context(), `select string_agg(line, ', ' order by line) from (
			select concat_ws(' ', 'group', issue, task, xmin, ctid) as line from workflow_step_groups where issue like $1
			union all select concat_ws(' ', 'count', issue, xmin, ctid) from workflow_step_counts where issue like $1) held`, issues).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	before := versions(database.Pool, "%")
	stripRowSecurityProtection(t, database, []string{"workflow_step_order"})
	fillRowSecurityKeyCaseTables(t, database, "workflow_step_order")
	if after := versions(database.Pool, "%"); after != before {
		t.Errorf("a stamp of the order's keys wrote the groups and counts %s, want them left as %s", after, before)
	}

	tx := readerTx(t, database)
	hidden := versions(tx, "PRIV-%")
	contents := requireWorkflowStepRecount(t, tx, "the stamp of the order")
	ownerExec(t, tx, `alter table issues disable trigger issues_key_has_project_prefix;
		update issues set project_key = 'PRIV', number = 99 where key = 'PUB-1'`)
	if err := CopyKeys(t.Context(), tx, "issues", map[string]any{"key": "PUB-1"}); err != nil {
		t.Fatal(err)
	}
	for _, table := range workflowStepTables {
		var key string
		if err := tx.QueryRow(t.Context(), "select project_key from "+table+" where issue = 'PUB-1'").Scan(&key); err != nil || key != "PRIV" {
			t.Errorf("%s keeps the key %q of the issue's earlier project: %v", table, key, err)
		}
	}
	if after := versions(tx, "PRIV-%"); after != hidden {
		t.Errorf("the new project of PUB-1 wrote the groups and counts of the other issue %s, want them left as %s", after, hidden)
	}
	if after := requireWorkflowStepRecount(t, tx, "the issue's new project"); after != contents {
		t.Errorf("the new project of PUB-1 changed the runs to\n%s\nwant\n%s", after, contents)
	}

	ownerExec(t, tx, `update workflow_step_groups set project_key = project_key where issue = 'PRIV-1'`)
	if versions(tx, "PRIV-%") == hidden {
		t.Error("control: a write of a group's unchanged key leaves its row version, so the comparison shows nothing")
	}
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
			one := [2]string{"KEYCASE-1", "KEYCASE-2"}
			want := map[string][2]string{"workflow_step_order": one, "workflow_step_groups": one, "workflow_step_counts": one}
			switch phase {
			case "moved":
				both := [2]string{"", "KEYCASE-2,KEYCASE-2"}
				want = map[string][2]string{"workflow_step_order": both, "workflow_step_groups": both, "workflow_step_counts": {"", "KEYCASE-2"}}
			case "old-write":
				want["workflow_step_order"] = [2]string{"KEYCASE-1,KEYCASE-1", "KEYCASE-2,KEYCASE-2"}
			}
			for table, issues := range want {
				requireIssuesKeyed(t, database, table, "issue", issues)
			}
		},
	}
}
