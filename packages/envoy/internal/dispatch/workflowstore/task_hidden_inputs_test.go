package workflowstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedHiddenInputs(t *testing.T) (system, request *store.Pool) {
	t.Helper()
	database := storetest.Open(t)
	system = database.Pool
	closed := minute(1)
	seedIssues(t, system, "PUB", seededIssue{"PUB-1", "todo", nil}, seededIssue{"PUB-2", "done", &closed})
	seedIssues(t, system, "SEC", seededIssue{"SEC-1", "done", &closed}, seededIssue{"SEC-2", "done", &closed})
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'SEC'`,
		`update issues set parent_key = 'PUB-1' where key = 'SEC-2'`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
			select key, 1, 'issue.closed', '{"kind":"user","id":"alice"}', jsonb_build_object('closed_at', closed_at,
				'close', jsonb_build_object('disposition', 'verified', 'request_id', 'close-' || key)), false
			from issues where closed_at is not null`,
	} {
		if _, err := system.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	work := needingTask("work", "", TaskNeed{Reference: "dispatch://PUB-2", Issue: "PUB-2"}, TaskNeed{Reference: "dispatch://SEC-1", Issue: "SEC-1"})
	write := qualifiedNeedPlan("PUB-1", 1, work,
		PlanTask{ID: "child", Role: "implementer", ChildIssue: "SEC-2"},
		PlanTask{ID: "after", Role: "implementer", Needs: &[]string{"child"}})
	if _, err := committed(system, func(ctx context.Context, tx pgx.Tx) (Plan, error) {
		plan, _, err := PutPlan(ctx, tx, write, daemon, minute(2))
		if err != nil {
			return plan, err
		}
		return plan, SyncTaskPlan(ctx, tx, "PUB-1", nil, &plan, nil)
	}); err != nil {
		t.Fatal(err)
	}
	return system, storetest.Request(t, database).Pool
}

func asReaderOfPUB(ctx context.Context) context.Context {
	return WithDependencyVisibility(store.WithViewer(ctx, store.Viewer{Sees: []string{"PUB"}}),
		func(project string, _ bool) bool { return project == "PUB" })
}

func requireHidden(t *testing.T, ctx context.Context, request *store.Pool) {
	t.Helper()
	var seen int
	if err := request.QueryRow(ctx, `select count(*) from issues where project_key = 'SEC'`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("the caller's own select of the hidden issues gave %d rows, %v; want none", seen, err)
	}
}

func dependencyIssues(inputs []TaskDependencyResult) []string {
	issues := []string{}
	for _, input := range inputs {
		issues = append(issues, input.Issue)
	}
	return issues
}

func TestTheWorkflowDecidesOnHiddenInputsAndItsAnswerCutsThem(t *testing.T) {
	t.Parallel()
	system, request := seedHiddenInputs(t)
	whole, err := ReadTaskWorkflow(t.Context(), system, "PUB-1")
	if err != nil {
		t.Fatal(err)
	}
	ctx := asReaderOfPUB(t.Context())
	requireHidden(t, ctx, request)
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, read := range []struct {
		name string
		q    store.Queryer
	}{{"on the caller's pool", request}, {"in the caller's transaction", tx}} {
		held, err := ReadTaskWorkflow(ctx, read.q, "PUB-1")
		if err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		if !reflect.DeepEqual(held.Tasks, whole.Tasks) {
			t.Fatalf("%s: the slots are %+v, want those that a reader of every project gets, %+v", read.name, held.Tasks, whole.Tasks)
		}
		work, child, after := held.Slot("default/work"), held.Slot("default/child"), held.Slot("default/after")
		if !work.Ready || !after.Ready || child.DelegatedResult == nil ||
			!slices.Equal(dependencyIssues(work.DependencyInputs), []string{"PUB-2", "SEC-1"}) ||
			!slices.Equal(dependencyIssues(after.DependencyInputs), []string{"SEC-2"}) {
			t.Fatalf("%s: work %+v, child %+v, after %+v: want both tasks ready on every delivered input", read.name, *work, *child, *after)
		}
		if err := held.FilterTaskDependencyEvidence(ctx, read.q); err != nil {
			t.Fatalf("%s: cut the answer: %v", read.name, err)
		}
		answer, err := json.Marshal(struct{ Workflow, Plan any }{held.TaskWorkflow, held.Plan})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(answer), "SEC-") {
			t.Errorf("%s: the answer names a hidden issue: %s", read.name, answer)
		}
		if !slices.Equal(dependencyIssues(work.DependencyInputs), []string{"PUB-2"}) || !work.Ready || !after.Ready {
			t.Errorf("%s: the cut answer's work is %+v and after %+v, want PUB-2's input kept and both ready", read.name, *work, *after)
		}
	}
}

func TestAnAnswerCutsEvidenceThatAHiddenIssueOwns(t *testing.T) {
	t.Parallel()
	system, request := seedHiddenInputs(t)
	var hidden, shown string
	if err := system.QueryRow(t.Context(), `
		with finalized as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, 2, 'pull_request.finalized', '{"kind":"system","id":"test"}', '{}', false
			from issues where key in ('SEC-1', 'PUB-2') returning id, issue_key)
		select max(id) filter (where issue_key = 'SEC-1')::text, max(id) filter (where issue_key = 'PUB-2')::text from finalized`).
		Scan(&hidden, &shown); err != nil {
		t.Fatal(err)
	}
	ctx := asReaderOfPUB(t.Context())
	requireHidden(t, ctx, request)
	input := func(evidence string) TaskDependencyResult {
		return TaskDependencyResult{Issue: "PUB-2", TaskKey: "default/work", Evidence: evidence}
	}
	inputs := []TaskDependencyResult{input(hidden), input(shown)}
	delegated := input(hidden)
	workflow := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Issue:    "PUB-1",
			Tasks:    []TaskSlot{{Key: "default/work", DependencyInputs: inputs, DelegatedResult: &delegated}},
			Attempts: []TaskAttempt{{Definition: report.AttemptPlanTask{DependencyInputs: inputs}}},
		},
		Plan: &Plan{Issue: "PUB-1", Tasks: []PlanTask{{ID: "work", DependencyInputs: inputs}}},
	}
	if err := workflow.FilterTaskDependencyEvidence(ctx, request); err != nil {
		t.Fatal(err)
	}
	for _, cut := range []struct {
		where string
		held  []TaskDependencyResult
	}{
		{"a slot", workflow.Tasks[0].DependencyInputs},
		{"an attempt", workflow.Attempts[0].Definition.DependencyInputs},
		{"the plan", workflow.Plan.Tasks[0].DependencyInputs},
	} {
		if !slices.Equal(cut.held, []TaskDependencyResult{input(shown)}) {
			t.Errorf("%s keeps %+v, want only the evidence of the visible issue", cut.where, cut.held)
		}
	}
	if workflow.Tasks[0].DelegatedResult != nil {
		t.Errorf("a slot keeps the delegated result %+v, whose evidence a hidden issue owns", *workflow.Tasks[0].DelegatedResult)
	}
}

func TestATakeStoresEveryInputThoughItsEchoLacksTheHiddenOnes(t *testing.T) {
	t.Parallel()
	_, request := seedHiddenInputs(t)
	ctx := asReaderOfPUB(t.Context())
	requireHidden(t, ctx, request)
	workflow, err := ReadTaskWorkflow(ctx, request, "PUB-1")
	if err != nil {
		t.Fatal(err)
	}
	revision := workflow.Slot("default/work").ReadinessRevision
	take := func(ctx context.Context, sent []TaskDependencyResult, requestID string) (report.TaskGrant, bool, error) {
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		workflow, err := ReadTaskWorkflow(ctx, tx, "PUB-1")
		if err != nil {
			t.Fatal(err)
		}
		grant, created, err := workflow.Take(ctx, tx, "default/work", "PUB", report.TaskTake{
			TeamRun: "0d5c2f7e-3c55-4a52-9d0a-0f3f0f6f4b11", RequestID: requestID, ReadinessRevision: revision, DependencyInputs: sent,
		}, TaskAuthority{}, func() error { return nil })
		if err == nil {
			err = tx.Commit(ctx)
		}
		return grant, created, err
	}
	whole := slices.Clone(workflow.Slot("default/work").DependencyInputs)
	if err := workflow.FilterTaskDependencyEvidence(ctx, request); err != nil {
		t.Fatal(err)
	}
	echo := workflow.Slot("default/work").DependencyInputs
	if len(whole) != 2 || len(echo) != 1 {
		t.Fatalf("the work's inputs are %+v and its answer holds %+v, want two inputs and the visible one", whole, echo)
	}
	changed := echo[0]
	changed.Evidence = echo[0].Evidence + "0"
	for _, wrong := range []struct {
		name string
		sent []TaskDependencyResult
	}{
		{"without the visible input", nil},
		{"with another visible evidence", []TaskDependencyResult{changed}},
		{"with an input that the task does not have", append(slices.Clone(echo), changed)},
	} {
		if _, _, err := take(ctx, wrong.sent, uuid.NewString()); !errors.Is(err, ErrTaskStale) || strings.Contains(err.Error(), "SEC-") {
			t.Errorf("a take %s: %v, want %v and no hidden issue named", wrong.name, err, ErrTaskStale)
		}
	}
	everyProject := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"PUB", "SEC"}})
	if _, _, err := take(everyProject, echo, uuid.NewString()); !errors.Is(err, ErrTaskStale) {
		t.Errorf("a take by a reader of every project without SEC-1's input: %v, want %v", err, ErrTaskStale)
	}
	requestID := uuid.NewString()
	first, created, err := take(ctx, echo, requestID)
	if err != nil || !created {
		t.Fatalf("take the work with the answer's inputs: created %t, %v", created, err)
	}
	for name, repeat := range map[string]context.Context{"its caller": ctx, "a caller who may see SEC-1 by now": everyProject} {
		again, created, err := take(repeat, echo, requestID)
		if err != nil || created || again != first {
			t.Fatalf("repeat the take as %s: %+v created %t, %v; want %+v again", name, again, created, err, first)
		}
		if _, _, err := take(repeat, []TaskDependencyResult{changed}, requestID); !errors.Is(err, ErrTaskStale) {
			t.Fatalf("repeat the take as %s with another evidence: %v, want %v", name, err, ErrTaskStale)
		}
	}
	held, err := ReadTaskWorkflow(ctx, request, "PUB-1")
	if err != nil {
		t.Fatal(err)
	}
	attempt := held.Attempt(first.Attempt)
	if attempt == nil || !slices.Equal(attempt.Definition.DependencyInputs, whole) || !held.LaunchAllowed(attempt) {
		t.Fatalf("the stored attempt is %+v, want every input %+v and its launch allowed", attempt, whole)
	}
}
