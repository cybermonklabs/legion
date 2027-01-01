package metrics

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.MainEager(m, readBoundsBaselineTemplate))
}

var day = time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)

func after(hours float64) time.Time {
	return day.Add(time.Duration(hours * float64(time.Hour)))
}

func corpus(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('INFRA', 'INFRA', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('INFRA-1', 'INFRA', 1, 'The root', 'in_progress', 'm', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(-1))
	exec(`insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at, closed_at)
		values ('INFRA-2', 'INFRA', 2, 'The child', 'done', 'n', 'INFRA-1', '{"kind":"user","id":"alice"}'::jsonb, $1, $2)`, after(0), after(10))
	exec(`insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
		values ('INFRA-3', 'INFRA', 3, 'A follow-up', 'triage', 'o', 'INFRA-1', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(6))

	session := func(title string) string {
		return fmt.Sprintf(`{"kind":"session","id":"s-%s","origin":{"session_title":%q}}`, title, title)
	}
	event := func(issue string, seq int, kind, actor, payload string, at time.Time) {
		t.Helper()
		exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, $3, $4::jsonb, $5::jsonb, false, $6)`, issue, seq, kind, actor, payload, at)
	}
	event("INFRA-1", 1, "issue.created", `{"kind":"user","id":"alice"}`, `{"status":"triage"}`, after(-1))
	event("INFRA-1", 2, "comment.created", session("Legion architect · INFRA-1"), `{}`, after(0))
	event("INFRA-2", 1, "issue.created", session("Legion architect · INFRA-1"),
		`{"status":"triage","parent":"INFRA-1","ancestors":["INFRA-1"]}`, after(0))
	event("INFRA-2", 2, "comment.created", session("Legion implementer · INFRA-2"), `{}`, after(1))
	event("INFRA-2", 3, "issue.updated", `{"kind":"user","id":"alice"}`, `{"status":"backlog"}`, after(2))
	event("INFRA-2", 4, "issue.updated", `{"kind":"user","id":"alice"}`, `{"status":"in_progress"}`, after(4))
	event("INFRA-2", 5, "ask.opened", session("Legion implementer · INFRA-2"), `{"id":"ask-1"}`, after(5))
	event("INFRA-2", 6, "ask.answered", `{"kind":"user","id":"alice"}`, `{"id":"ask-1"}`, after(6))
	event("INFRA-2", 7, "issue.closed", session("Legion merger · INFRA-2"), `{"status":"done"}`, after(10))
	event("INFRA-3", 1, "issue.created", session("Legion implementer · INFRA-2"),
		`{"status":"triage","parent":"INFRA-1","ancestors":["INFRA-1"]}`, after(6))

	exec(`insert into handoffs (issue_key, phase, version, body, author, created_at)
		values ('INFRA-2', 'implement', 1, 'done', '{"kind":"session","id":"s-impl"}'::jsonb, $1)`, after(7))

	observe := func(field, value string, at time.Time) {
		t.Helper()
		exec(legionseed.One, "INFRA", "INFRA-2", field, value, at)
	}
	observe(legion.FieldPhase, `"implementing"`, after(1))
	observe(legion.ClaimFieldPrefix+"implementer", `"working"`, after(1))
	observe(legion.ClaimFieldPrefix+"implementer", `"idle"`, after(3))
	observe(legion.FieldPhase, `"done"`, after(10))

	exec(`insert into delivery_pull_requests (repo, number, title, url, author, issue_key, merged_at)
		values ('sjawhar/legion', 42, 'A change', 'https://github.com/sjawhar/legion/pull/42', 'bot', 'INFRA-2', $1)`, after(9))
	return database
}

func TestReadProjectGathersEveryFactTheRulesRead(t *testing.T) {
	database := corpus(t)
	population, err := ReadProject(t.Context(), database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	child := population.Issues["INFRA-2"]
	if child == nil {
		t.Fatalf("the population holds %v, want the child among them", population.Keys)
	}
	if at, ok := child.FirstRoleEvent["implementer"]; !ok || !at.Equal(after(1)) {
		t.Errorf("the child's first implementer event = %v (%t), want %v", at, ok, after(1))
	}
	if _, architect := child.FirstRoleEvent["architect"]; architect {
		t.Error("an event of the root's architect session was counted as the child's, which no title says it is")
	}
	if len(child.Handoffs) != 1 || child.Handoffs[0].Phase != "implement" {
		t.Errorf("the child's handoffs = %+v, want its one implement handoff", child.Handoffs)
	}
	if len(child.AskTurns) != 1 || !child.AskTurns[0].From.Equal(after(5)) || !child.AskTurns[0].To.Equal(after(6)) {
		t.Errorf("the child's ask turns = %+v, want the hour from the question to the answer", child.AskTurns)
	}
	if child.MergedAt == nil || !child.MergedAt.Equal(after(9)) {
		t.Errorf("the child's merge time = %v, want %v", child.MergedAt, after(9))
	}
	if root := population.TreeRoot("INFRA-2"); root != "INFRA-1" {
		t.Errorf("the child's tree root = %q, want INFRA-1 from the parent chain", root)
	}
	if len(population.Filed) != 2 || population.Filed[0].Key != "INFRA-2" || population.Filed[1].Key != "INFRA-3" {
		t.Fatalf("the filings are %+v, want the child the architect filed and the follow-up the implementer filed", population.Filed)
	}

	w := windowOf(population, ScopeAll)
	if len(w.finished) != 1 || w.finished[0] != "INFRA-2" {
		t.Fatalf("the window finished %v, want the child alone", w.finished)
	}
	if row := w.fact(t, "INFRA-2"); row.WorkHours != 7 || row.ParkedHours != 2 {
		t.Errorf("the child's work time = %g hours with %g parked, want 7 and 2", row.WorkHours, row.ParkedHours)
	}
	bar := barOf(t, w, "implementer")
	if bar.Segments.InATurn != 1 || bar.Segments.WaitingOnPerson != 1 || bar.Hours != 7 {
		t.Errorf("the implementer bar = %g hours, %+v, want seven hours with the unparked hour of the turn and the hour of the ask on the person",
			bar.Hours, bar.Segments)
	}
	classed := map[string]string{}
	for _, row := range w.filed {
		classed[row.Key] = row.Class
	}
	if classed["INFRA-2"] != ClassInTreeAtDesign || classed["INFRA-3"] != ClassInTreeLater {
		t.Fatalf("the filings are classed %v, want one at design and one later", classed)
	}
}

func seedTitledEvent(t *testing.T, database *store.Store, issue string, seq int, session, title string, at time.Time) {
	t.Helper()
	actor := fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, session, title)
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, 'comment.created', $3::jsonb, '{}'::jsonb, false, $4)`, issue, seq, actor, at); err != nil {
		t.Fatalf("seed %s's %s event on %s: %v", session, title, issue, err)
	}
}

func TestARunOfTheNewFormIsARunOfItsRole(t *testing.T) {
	t.Parallel()
	database := corpus(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('TEAM', 'TEAM', 'alice')`)
	attempt := func(id, team, role, session string, start float64, decision string) {
		t.Helper()
		exec(`insert into workflow_task_slots (issue_key, task_key, task_id) values ('INFRA-2', 'default/' || $1::text, $1)`, role)
		exec(`insert into workflow_task_attempts
			(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			values ('INFRA-2', $1::uuid, 'default/' || $3::text, $3, gen_random_uuid(), $2, '', 0,
				jsonb_build_object('id', $3::text, 'role', $3::text, 'type', 'testing'), $4)`, id, team, role, after(start))
		exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ('INFRA-2', $1::uuid, 1, $1, 'task', 0, 1, $2, gen_random_uuid())`, id, session)
		if decision == "" {
			return
		}
		receipt := uuid.NewString()
		exec(`insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision)
			values ($1::uuid, 'INFRA-2', $2::uuid, 1, 'The work.', $3, '', '{}', $3)`, receipt, id, decision)
		exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('INFRA-2', (select max(seq) + 1 from events where issue_key = 'INFRA-2'), $1, '{"kind":"session","id":"s-worker"}',
				jsonb_build_object('receipt', $2::text, 'run', $3::text), false, $4)`, report.Event, receipt, id, after(start+1))
	}
	imported := uuid.NewString()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutStep(t.Context(), tx, workflowstore.StepWrite{
			ID: imported, Issue: "INFRA-2", Task: new("porter"), Place: new(1), Kind: new(workflowstore.StepKindStep),
			Role: new("porter"), Generation: new(int64(1)), StartedAt: new(after(4)),
		}, model.Actor{Kind: "session", ID: "legion-daemon:INFRA"}, after(4))
		return err
	}); err != nil {
		t.Fatalf("seed the node of the imported run: %v", err)
	}
	attempt(uuid.NewString(), "INFRA", "passer", "s-passer", 1, "pass")
	attempt(uuid.NewString(), "INFRA", "returner", "s-returner", 2, "fail")
	attempt(uuid.NewString(), "INFRA", "runner", "s-runner", 3, "")
	attempt(imported, "INFRA", "porter", "s-porter", 4, "fail")
	attempt(uuid.NewString(), "TEAM", "guest", "s-guest", 5, "pass")
	attempt(uuid.NewString(), "INFRA", "unstarted", "", 6, "")
	attempt(uuid.NewString(), "INFRA", "tester", "s-tester", 7, "pass")

	population, err := ReadProject(t.Context(), database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	got := map[string]string{}
	for _, run := range population.Issues["INFRA-2"].Runs {
		if got[run.Role] != "" {
			t.Errorf("the run of the %s is read twice", run.Role)
		}
		end := "runs"
		if run.End != nil {
			end = fmt.Sprintf("ends %g", run.End.Sub(day).Hours())
		}
		got[run.Role] = fmt.Sprintf("starts %g, %s, returned %t", run.Start.Sub(day).Hours(), end, run.Returned)
	}
	want := map[string]string{
		"passer": "starts 1, ends 2, returned false", "returner": "starts 2, ends 3, returned true", "runner": "starts 3, runs, returned false",
		"porter": "starts 4, ends 5, returned true", "guest": "starts 5, ends 6, returned false",
	}
	if !maps.Equal(got, want) {
		t.Errorf("the runs of INFRA-2 are %v, want each run of a role of the plan that a session started: %v", got, want)
	}
}

func TestReadIgnoresTheLegionDaemonsOwnEvents(t *testing.T) {
	database := corpus(t)
	seedTitledEvent(t, database, "INFRA-2", 100, "legion-daemon:INFRA", "Legion reviewer · INFRA-2", after(3))
	seedTitledEvent(t, database, "INFRA-2", 101, "s-plain", "Legion tester · INFRA-2", after(3))

	population, err := ReadProject(t.Context(), database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	child := population.Issues["INFRA-2"]
	if child == nil {
		t.Fatalf("the population holds %v, want INFRA-2 among them", population.Keys)
	}
	if _, ok := child.FirstRoleEvent["reviewer"]; ok {
		t.Errorf("a role event was recorded for the daemon's reviewer title, which the daemon skip must drop")
	}
	if at, ok := child.FirstRoleEvent["tester"]; !ok || !at.Equal(after(3)) {
		t.Errorf("the ordinary session's tester event = %v (%t), want %v: the control that the title path records a role event at all",
			at, ok, after(3))
	}
}

func TestADaemonsTreeFieldNamesTheRootWhereAReadCarriedOne(t *testing.T) {
	database := corpus(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, legionseed.One, "INFRA", "INFRA-2", legion.FieldTree, `"INFRA-9"`, after(1)); err != nil {
		t.Fatalf("record a tree observation: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('INFRA-9', 'INFRA', 9, 'Another root', 'in_progress', 'p', '{"kind":"user","id":"alice"}'::jsonb, $1)
	`, after(-1)); err != nil {
		t.Fatalf("seed the other root: %v", err)
	}
	population, err := ReadProject(ctx, database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	if root := population.TreeRoot("INFRA-2"); root != "INFRA-9" {
		t.Fatalf("the child's tree root = %q, want the INFRA-9 the daemon named over its parent", root)
	}
	if children := population.Issues["INFRA-9"].Children; len(children) != 1 || children[0] != "INFRA-2" {
		t.Fatalf("INFRA-9's children = %v, want the issue whose tree it is", children)
	}
}

func TestADaemonsTreeFieldNamesTheRootOfAnIssueTheReadDoesNotReach(t *testing.T) {
	database := corpus(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", sql, err)
		}
	}
	exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('INFRA-6', 'INFRA', 6, 'An unrelated parent', 'in_progress', 'r', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(-1))
	exec(`insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
		values ('INFRA-7', 'INFRA', 7, 'An open issue', 'in_progress', 's', 'INFRA-6', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(0))
	exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('INFRA-8', 'INFRA', 8, 'The tree the daemon names', 'in_progress', 't', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(-1))
	exec(legionseed.One, "INFRA", "INFRA-7", legion.FieldPhase, `"implementing"`, after(1))
	exec(legionseed.One, "INFRA", "INFRA-7", legion.FieldTree, `"INFRA-8"`, after(2))

	read := func(key string) *Population {
		t.Helper()
		population, err := ReadIssues(ctx, database.Pool, "INFRA", []string{key}, nil, after(24), nil)
		if err != nil {
			t.Fatalf("read the population of %s: %v", key, err)
		}
		return population
	}
	if child := read("INFRA-2"); child.Issues["INFRA-6"] != nil || child.Issues["INFRA-7"] != nil || child.Issues["INFRA-8"] != nil {
		t.Fatalf("the read of INFRA-2 holds %v, which reaches into a tree outside INFRA-2's", child.Keys)
	}
	named := read("INFRA-8")
	if named.Issues["INFRA-7"] == nil {
		t.Fatalf("the read of INFRA-8 holds %v, without the INFRA-7 the daemon reports under it", named.Keys)
	}
	if root := named.TreeRoot("INFRA-7"); root != "INFRA-8" {
		t.Fatalf("the open issue's tree root = %q, want the INFRA-8 the daemon named for it", root)
	}
	if named.Issues["INFRA-8"] == nil {
		t.Fatalf("the read of INFRA-8 holds %v, without INFRA-8 itself", named.Keys)
	}
	if children := named.Issues["INFRA-8"].Children; len(children) != 1 || children[0] != "INFRA-7" {
		t.Fatalf("INFRA-8's children = %v, want the issue whose tree it is", children)
	}
	if parent := named.Issues["INFRA-6"]; parent == nil || len(parent.Children) != 0 {
		t.Fatalf("the read of INFRA-8 holds INFRA-6 as %+v, want the parent above INFRA-7 with no child of its own", parent)
	}
	if parent := read("INFRA-6"); parent.Issues["INFRA-6"] == nil || parent.Issues["INFRA-7"] != nil || len(parent.Issues["INFRA-6"].Children) != 0 {
		t.Fatalf("the read of INFRA-6 holds %v, and INFRA-7's tree is the INFRA-8 the daemon names, not its parent's", parent.Keys)
	}

	whole, err := ReadIssuesWhole(ctx, database.Pool, "INFRA", []string{"INFRA-2"}, nil, after(24), nil)
	if err != nil {
		t.Fatalf("read INFRA-2 with the project's issues whole: %v", err)
	}
	if held := whole.Issues["INFRA-7"]; held == nil || len(held.Observed) != 0 {
		t.Fatalf("the whole read of INFRA-2 holds INFRA-7 as %+v, want it held without its observations, the case this test is about", held)
	}
	if root := whole.TreeRoot("INFRA-7"); root != "INFRA-8" {
		t.Errorf("INFRA-7's tree root = %q in a read that did not read its observations, want the INFRA-8 the daemon named for it", root)
	}
	tree := whole.Issues["INFRA-8"]
	if tree == nil {
		t.Fatalf("the whole read of INFRA-2 holds %v, without INFRA-8", whole.Keys)
	}
	if !slices.Equal(tree.Children, []string{"INFRA-7"}) {
		t.Errorf("INFRA-8's children = %v in a read that did not read INFRA-7's observations, want [INFRA-7]", tree.Children)
	}
}

func TestOnlyAnAskOpenedByASessionOfTheIssuesOwnTreeMakesItWaitOnAPerson(t *testing.T) {
	database := corpus(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", sql, err)
		}
	}
	exec(`insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
		values ('INFRA-5', 'INFRA', 5, 'A grandchild', 'in_progress', 'p', 'INFRA-2', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(1))
	exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('INFRA-9', 'INFRA', 9, 'Another root', 'in_progress', 'q', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(0))
	session := func(title string) string {
		return fmt.Sprintf(`{"kind":"session","id":"s-%s","origin":{"session_title":%q}}`, title, title)
	}
	event := func(issue string, seq int, kind, actor, payload string, at time.Time) {
		t.Helper()
		exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, $3, $4::jsonb, $5::jsonb, false, $6)`, issue, seq, kind, actor, payload, at)
	}
	event("INFRA-9", 1, "comment.created", session("Legion architect · INFRA-9"), `{}`, after(0))
	event("INFRA-2", 8, "ask.opened", session("Legion implementer · INFRA-5"), `{"id":"ask-2"}`, after(7))
	event("INFRA-2", 9, "ask.answered", `{"kind":"user","id":"alice"}`, `{"id":"ask-2"}`, after(8))
	event("INFRA-2", 10, "ask.opened", session("Legion implementer · INFRA-9"), `{"id":"ask-3"}`, after(8))
	event("INFRA-2", 11, "ask.answered", `{"kind":"user","id":"alice"}`, `{"id":"ask-3"}`, after(9))

	population, err := ReadProject(ctx, database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	if root := population.TreeRoot("INFRA-5"); root != "INFRA-1" {
		t.Fatalf("the grandchild's tree root = %q, want INFRA-1 two parents up", root)
	}
	if root := population.TreeRoot("INFRA-9"); root != "INFRA-9" {
		t.Fatalf("the other root's tree root = %q, want itself", root)
	}
	child := population.Issues["INFRA-2"]
	if len(child.AskTurns) != 2 || !child.AskTurns[1].From.Equal(after(7)) || !child.AskTurns[1].To.Equal(after(8)) {
		t.Fatalf("the child's ask turns = %+v, want its own implementer's hour and the grandchild's, and not the other tree's",
			child.AskTurns)
	}
	bar := barOf(t, windowOf(population, ScopeAll), "implementer")
	if bar.Hours != 7 || bar.Segments.WaitingOnPerson != 2 || bar.Segments.InATurn != 1 || bar.Segments.Idle != 4 {
		t.Fatalf("the implementer bar = %g hours, %+v, want seven hours with two waiting on a person", bar.Hours, bar.Segments)
	}
}

func TestReadTakesTheTimelinesAndTheTreesFromOneSnapshot(t *testing.T) {
	database := corpus(t)
	ctx := t.Context()
	treeAt := func(tree string, at time.Time) error {
		_, err := database.Pool.Exec(ctx, legionseed.Insert+`
			values ('INFRA', 'INFRA-2', $1, to_jsonb($2::text), $3)`+legionseed.Project, legion.FieldTree, tree, at)
		return err
	}
	if err := treeAt("INFRA-1", after(1)); err != nil {
		t.Fatalf("record INFRA-2's tree: %v", err)
	}
	commits := storetest.NewCommitBetweenReads("legion_observations", "legion_current")
	traced := storetest.Traced(t, database.Pool, commits, nil)
	newest := func(population *Population) (observed, tree string) {
		issue := population.Issues["INFRA-2"]
		marks := issue.Observed[legion.FieldTree]
		if len(marks) == 0 {
			return "", issue.Tree
		}
		return legion.JSONString([]byte(marks[len(marks)-1].Value)), issue.Tree
	}

	commits.Arm(func() {
		if err := treeAt("INFRA-2", after(11)); err != nil {
			t.Errorf("commit INFRA-2's new tree during the read: %v", err)
		}
	})
	population, err := ReadProject(ctx, traced, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	if !commits.Fired() {
		t.Fatal("no statement of the read named legion_observations or legion_current, so no commit landed during it")
	}
	if observed, tree := newest(population); observed != "INFRA-1" || tree != "INFRA-1" {
		t.Errorf("the read the commit landed in has INFRA-2's newest tree observation %q and its Tree %q, want INFRA-1 for both, from before the commit", observed, tree)
	}

	population, err = ReadProject(ctx, traced, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population again: %v", err)
	}
	if observed, tree := newest(population); observed != "INFRA-2" || tree != "INFRA-2" {
		t.Errorf("the next read has INFRA-2's newest tree observation %q and its Tree %q, want INFRA-2 for both, the commit's", observed, tree)
	}
}

func TestAWholeReadThatDropsAnIssueIsReadAsADrop(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('INFRA', 'INFRA', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at, closed_at)
		values ('INFRA-1', 'INFRA', 1, 'The root', 'done', 'm', '{"kind":"user","id":"alice"}'::jsonb, $1, $2)`, after(-1), after(6))
	exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('INFRA-1', 1, 'comment.created', $1::jsonb, '{}'::jsonb, false, $2)`,
		`{"kind":"session","id":"s-architect","origin":{"session_title":"Legion architect · INFRA-1"}}`, after(0))

	observe := func(field, value string, at time.Time) {
		t.Helper()
		exec(legionseed.One, "INFRA", "INFRA-1", field, value, at)
	}
	observe(legion.FieldPhase, `"admitted"`, after(0))
	observe(legion.FieldSlot, `0`, after(0))
	observe(legion.FieldSlot, `1`, after(3))
	moment := after(3).Add(time.Microsecond)
	observe(legion.FieldPhase, `null`, moment)
	observe(legion.FieldSlot, `null`, moment)

	population, err := ReadProject(ctx, database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	w := windowOf(population, ScopeAll)
	if row := w.fact(t, "INFRA-1"); row.WorkHours != 6 || row.QueuedHours != 0 {
		t.Errorf("the root's work time = %g h with %g h queued, want 6 h with none queued: a drop releases no slot", row.WorkHours, row.QueuedHours)
	}
	if bar := barOf(t, w, "architect"); bar.Hours != 6 {
		t.Errorf("the architect bar = %g h, want 6: the root is in design from hour 0 to its close", bar.Hours)
	}
}
