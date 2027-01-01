package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const (
	makeStep = `insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, attributes, source_event)
		values ('step', $1, 'step', 'project', 'live', now(), '{"kind":"user","id":"carol"}',
			jsonb_build_object('task', $2::text, 'generation', 1, 'started_at', '2026-12-29T01:00:00Z'), 0)`
	placeStep = `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', $1, 'part_of', 'issue', $2, now(), '{"kind":"user","id":"carol"}', 0)`
	takeStepAway = `update workflow_tuples set asserted = false where from_kind = 'step' and from_id = $1 and kind = 'part_of' and asserted`

	stepsGroupsCounts = `select concat_ws(' / ',
		(select string_agg(concat_ws(' ', id collate "default", issue), ',' order by id) from workflow_step_order),
		(select string_agg(concat_ws(' ', issue, runs, id collate "default"), ',' order by issue) from workflow_step_groups),
		(select string_agg(concat_ws(' ', issue, runs), ',' order by issue) from workflow_step_counts))`
	everyStep = "private-step PRIV-1,public-step PUB-1 / PRIV-1 1 private-step,PUB-1 1 public-step / PRIV-1 1,PUB-1 1"
)

func storeStep(t *testing.T, database *Store, id, task, issue string) {
	t.Helper()
	contentExec(t, database, makeStep, id, task)
	contentExec(t, database, placeStep, id, issue)
}

func openWithStepsOfAPrivateIssue(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	seedIssuePolicy(t, database)
	storeStep(t, database, "public-step", "build", "PUB-1")
	storeStep(t, database, "private-step", "build", "PRIV-1")
	return database
}

func TestAReaderGetsAndCountsTheStepsOfTheirProjectsAlone(t *testing.T) {
	t.Parallel()
	database := openWithStepsOfAPrivateIssue(t)
	outsider := Viewer{Person: "dave", Sees: []string{"PUB"}, Open: true}
	for _, reader := range []struct {
		name, role string
		viewer     Viewer
		want       string
	}{
		{"a person outside the private project", "set local role dispatch_app", outsider, "public-step PUB-1 / PUB-1 1 public-step / PUB-1 1"},
		{"a member of it", "set local role dispatch_app", Viewer{Person: "carol", Sees: []string{"PRIV", "PUB"}, Open: true}, everyStep},
		{"the owner of the tables", "set local role none", outsider, everyStep},
		{"control: the person outside, without the rule", "alter table workflow_step_order disable row level security; set local role dispatch_app", outsider, everyStep},
	} {
		t.Run(reader.name, func(t *testing.T) {
			tx := readerTx(t, database)
			if err := SetViewer(t.Context(), tx, reader.viewer); err != nil {
				t.Fatal(err)
			}
			readerSQL(t, tx, reader.role)
			var got string
			if err := tx.QueryRow(t.Context(), stepsGroupsCounts).Scan(&got); err != nil || got != reader.want {
				t.Errorf("reads the steps %q (%v), want %q", got, err, reader.want)
			}
		})
	}
}

func TestARequestsWriteKeepsTheStepsThatItsWriterCannotRead(t *testing.T) {
	t.Parallel()
	database := openWithStepsOfAPrivateIssue(t)
	const hideNodes = `alter table workflow_nodes enable row level security;
		create policy probe_nodes on workflow_nodes to dispatch_app using (false) with check (true)`
	for _, test := range []struct{ name, rights, want string }{
		{"with the rights of the table's owner", hideNodes,
			"added-step PRIV-1,public-step PUB-1 / PRIV-1 1 added-step,PUB-1 1 public-step / PRIV-1 1,PUB-1 1"},
		{"control: with the writer's own rights", hideNodes + `;
			alter function workflow_sync_step(text) security invoker; alter function workflow_sync_step_node() security invoker;
			alter function workflow_sync_step_link() security invoker; grant execute on function workflow_sync_step(text) to dispatch_app;
			grant insert, update, delete on workflow_step_order to dispatch_app`, everyStep},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := readerTx(t, database)
			readerSQL(t, tx, test.rights)
			if err := SetViewer(t.Context(), tx, Viewer{Person: "dave", Sees: []string{"PUB"}, Open: true}); err != nil {
				t.Fatal(err)
			}
			readerSQL(t, tx, "set local role dispatch_app")
			for _, write := range []struct {
				statement string
				args      []any
			}{
				{makeStep, []any{"added-step", "build"}},
				{placeStep, []any{"added-step", "PRIV-1"}},
				{takeStepAway, []any{"private-step"}},
			} {
				if tag, err := tx.Exec(t.Context(), write.statement, write.args...); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("%s writes %d rows (%v), want one", write.statement, tag.RowsAffected(), err)
				}
			}
			readerSQL(t, tx, "set local role none")
			var got string
			if err := tx.QueryRow(t.Context(), stepsGroupsCounts).Scan(&got); err != nil || got != test.want {
				t.Errorf("the writes leave the steps %q (%v), want %q", got, err, test.want)
			}
		})
	}
}

func TestAWronglyPlacedStepIsRefusedWhole(t *testing.T) {
	t.Parallel()
	database := openWithStepsOfAPrivateIssue(t)
	var checked string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.workflow_sync_step(text)'::regprocedure)`).Scan(&checked); err != nil {
		t.Fatal(err)
	}
	const afterTheChecks = "  delete from public.workflow_step_order o"
	head, rest, opened := strings.Cut(checked, "  if held.state = 'gone'")
	_, tail, closed := strings.Cut(rest, afterTheChecks)
	if !opened || !closed {
		t.Fatalf("workflow_sync_step has no checks to leave out:\n%s", checked)
	}
	unchecked := head + afterTheChecks + tail
	for _, test := range []struct {
		name, statement  string
		args             []any
		refusal, without string
	}{
		{"a second placement", placeStep, []any{"public-step", "PRIV-1"},
			"workflow step public-step has more than one asserted issue placement", "PRIV-1 2,PUB-1 1"},
		{"a step that is gone", `update workflow_nodes set state = 'gone' where kind = 'step' and id = $1`, []any{"public-step"},
			"workflow step public-step must be live with project visibility", "PRIV-1 1,PUB-1 1"},
		{"a step that its project may not see", `update workflow_nodes set visibility = 'private' where kind = 'step' and id = $1`, []any{"public-step"},
			"workflow step public-step must be live with project visibility", "PRIV-1 1,PUB-1 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := database.Pool.Exec(t.Context(), test.statement, test.args...)
			if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().Message != test.refusal {
				t.Errorf("the write ends with %v, want the refusal %q", err, test.refusal)
			}
			contentWant(t, database, stepsGroupsCounts, everyStep)
			contentWant(t, database, `select concat_ws(' ', n.state, n.visibility, string_agg(t.to_id, ',' order by t.to_id)) from workflow_nodes n
				join workflow_tuples t on t.from_kind = n.kind and t.from_id = n.id and t.kind = 'part_of' and t.asserted
				where n.kind = 'step' and n.id = 'public-step' group by n.state, n.visibility`, "live project PUB-1")
		})
		t.Run("control: "+test.name+", without the checks", func(t *testing.T) {
			tx := readerTx(t, database)
			readerSQL(t, tx, unchecked)
			if tag, err := tx.Exec(t.Context(), test.statement, test.args...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("the write changes %d rows (%v), want one", tag.RowsAffected(), err)
			}
			var got string
			if err := tx.QueryRow(t.Context(), `select string_agg(concat_ws(' ', issue, runs), ',' order by issue) from workflow_step_counts`).Scan(&got); err != nil || got != test.without {
				t.Errorf("the write leaves the counts %q (%v), want %q", got, err, test.without)
			}
		})
	}
}

func workflowStepKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:   "workflow-steps",
		Tables: []string{"workflow_step_order"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			storeStep(t, database, "keycase-a", "a", "KEYCASE-1")
			storeStep(t, database, "keycase-b", "b", "KEYCASE-2")
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, takeStepAway, "keycase-a")
			contentExec(t, database, placeStep, "keycase-a", "KEYCASE-2")
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update workflow_nodes set attributes = attributes || '{"started_at":"2026-12-29T00:00:00Z"}' where kind = 'step'`)
			storeStep(t, database, "keycase-a-again", "a", "KEYCASE-1")
			storeStep(t, database, "keycase-b-again", "b", "KEYCASE-2")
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
