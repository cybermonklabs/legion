package workflowstore

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

var daemon = model.Actor{Kind: "session", ID: "legion-daemon:LEG"}

var t0 = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)

func minute(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }

// A waiting review reads the CI of the head its placement binds, whatever the pull request's state:
// with no CI record of that head it reads checks_unread and is held. A completed check suite with no
// run holds nothing the gate judges, so it leaves the head unread too. A run of a check that
// Dispatch's or Legion's own processes post is no CI evidence (spec R32), so a completed
// merge-window run alone, a completed Dispatch verification run beside it, and a commit status of
// Legion verification beside them leave the head unread and the review held; a commit status of an
// ordinary context makes the head known and reads checks_complete, and so does a completed lint run
// (the controls). Once CI runs at the head a queued run holds the review, also after the merge, and
// a pending merge check alone does not.
// Mutants: the head known by any row of it (the suite alone and the own runs read checks_complete;
// fails); the head known by a suite too (the suite alone reads checks_complete; fails); the head
// known by any status (the Legion verification status reads checks_complete; fails); the head known
// by no status (the ordinary status reads checks_unread; fails).
func TestReviewChecksUseTheBoundHeadEvenAfterMerge(t *testing.T) {
	pool := storetest.Open(t).Pool
	const repo = "example-org/source"
	const original = "1111111111111111111111111111111111111111"
	const corrected = "2222222222222222222222222222222222222222"
	a := TaskAttempt{ID: "review-run", Definition: report.AttemptPlanTask{Role: "reviewer"}}
	w := TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Attempts:     []TaskAttempt{a},
			PullRequests: []TaskPull{{Repository: repo, Number: 1, Head: corrected, State: "open"}},
		},
		byAttempt: map[string]taskAttemptState{a.ID: {decision: report.TaskWaiting}},
	}
	placement := report.Placement{Repository: repo, PullRequest: 1, Revision: corrected}
	record := func(id int, head, name, state, conclusion string) {
		t.Helper()
		storeCheckRun(t, pool, id, repo, head, name, state, conclusion)
	}
	assert := func(label, reason string, held bool, names ...string) {
		t.Helper()
		reads, err := w.readReviewChecks(t.Context(), pool, &a, &placement, corrected, readReviewEvidence)
		if err != nil {
			t.Fatal(err)
		}
		if len(reads) != 1 || reads[0].Head != corrected || reads[0].Number != 1 || reads[0].Repository != repo ||
			reads[0].Reason != reason || !slices.Equal(reads[0].Checks, names) || reviewChecksHold(reads) != held {
			t.Errorf("%s: readiness is %+v, want %s at %s with checks %v and held %t",
				label, reads, reason, corrected, names, held)
		}
	}
	record(1, original, "ci-ok", "completed", "success")
	assert("only H1 has evidence", "checks_unread", true)
	if _, err := pool.Exec(t.Context(), `
		insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, first_stored_at, last_message_at,
			stream_seq, stream_epoch, delivery)
		values (90, 1, $1, $2, 15368, 'github-actions', 'completed', 'success', 0, true, now(), 1, now(), now(), 90, 1, 'fixture')
	`, repo, corrected); err != nil {
		t.Fatal(err)
	}
	assert("only a completed suite with no run at H2", "checks_unread", true)
	record(3, corrected, "merge-window", "completed", "success")
	assert("only Dispatch's own merge-window run at H2", "checks_unread", true)
	record(4, corrected, "Dispatch verification", "completed", "success")
	assert("only Dispatch's own runs at H2", "checks_unread", true)
	status := func(context, state string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `
			insert into ci_commit_statuses (repo, repository_id, head_sha, context, state, created_at,
				first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			values ($1, 1, $2, $3, $4, now(), now(), now(), now(), 1, 1, 'fixture-' || $3)
		`, repo, corrected, context, state); err != nil {
			t.Fatal(err)
		}
	}
	status("Legion verification", "success")
	assert("a status of Legion verification beside Dispatch's own runs at H2", "checks_unread", true)
	status("ci/coverage", "success")
	assert("an ordinary status beside Dispatch's own runs at H2", "checks_complete", false)
	if _, err := pool.Exec(t.Context(), `delete from ci_commit_statuses where head_sha = $1 and context = 'ci/coverage'`, corrected); err != nil {
		t.Fatal(err)
	}
	assert("the ordinary status gone again", "checks_unread", true)
	record(5, corrected, "lint", "completed", "success")
	assert("a lint run beside Dispatch's own runs at H2", "checks_complete", false)
	record(2, corrected, "ci-ok", "queued", "")
	record(3, corrected, "merge-window", "in_progress", "")
	assert("H2 ci-ok queued", "checks_pending", true, "ci-ok")
	w.PullRequests[0].State = "merged"
	assert("H2 merged before ci-ok ended", "checks_pending", true, "ci-ok")
	record(2, corrected, "ci-ok", "completed", "success")
	assert("only the H2 merge check remains", "merge_checks_pending", false, "merge-window")
	record(3, corrected, "merge-window", "completed", "success")
	assert("H2 checks ended", "checks_complete", false)
}

func implementer(id string) StepWrite {
	return StepWrite{
		ID:         id,
		Issue:      "LEG-1",
		Task:       new("default"),
		Place:      new(2),
		Kind:       new(StepKindStep),
		Role:       new("implementer"),
		Type:       new("implementation"),
		Agent:      new("legion-leg-leg-1-implementer"),
		Generation: new(int64(1)),
	}
}

func startOf(identity StepWrite, started time.Time) StepWrite {
	identity.StartedAt = new(started)
	return identity
}

func endOf(identity StepWrite, result string, ended time.Time) StepWrite {
	identity.Result = new(result)
	identity.EndedAt = new(ended)
	return identity
}

func TestMilestoneFactsFollowIndividualWrites(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	const issue, id = "LEG-1", "first-eval"
	write := func(before *Milestone, after Milestone, remove bool) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := PutMilestone(ctx, tx, issue, before, after, remove)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(at *time.Time) Milestone {
		t.Helper()
		got, err := IssueMilestones(ctx, pool, issue, at)
		if err != nil || len(got) != 1 {
			t.Fatalf("milestones at %v = %+v, %v, want one", at, got, err)
		}
		return got[0]
	}
	seen := 0
	facts := func(want ...string) {
		t.Helper()
		var got []string
		log := wholeLog(t, pool)
		for _, entry := range log[seen:] {
			if entry.fromKind == KindMilestone && entry.fromID == issue+"/"+id && entry.toKind == KindValue {
				got = append(got, entry.kind)
			}
		}
		seen = len(log)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("logged %v, want %v", got, want)
		}
	}
	created := Milestone{ID: id, Name: "Evaluation", Tasks: []string{"evaluate"}, UpdatedAt: minute(0), UpdatedBy: daemon}
	created.DoneAt = new(minute(0))
	write(nil, created, false)
	facts("done_at", "due_date", "issue", "name", "order", "removed", "tasks")

	order := created
	order.Order, order.UpdatedAt = 4, minute(1)
	write(&created, order, false)
	facts("order")
	due := created
	due.DueDate, due.UpdatedAt, due.UpdatedBy = new("2030-04-05"), minute(1), model.Actor{Kind: "user", ID: "ada"}
	write(&created, due, false)
	facts("due_date")

	past := read(&due.UpdatedAt)
	if past.Order != 4 || past.DueDate == nil || *past.DueDate != *due.DueDate ||
		past.DueDateBy == nil || past.DueDateBy.ID != "ada" || past.DueDateSetAt == nil || !past.DueDateSetAt.Equal(due.UpdatedAt) ||
		past.UpdatedBy.ID != "ada" || !slices.Equal(past.Tasks, []string{"evaluate"}) {
		t.Errorf("same-time facts and their writers = %+v", past)
	}
	current := read(nil)
	repeated := current
	repeated.DueDate, repeated.UpdatedAt, repeated.UpdatedBy = new(*due.DueDate), minute(2), daemon
	repeated.DoneAt = new(created.DoneAt.In(time.FixedZone("same instant", 0)))
	requireSetsNothing(t, pool, "repeating a milestone write", KindMilestone, issue+"/"+id, func() {
		write(&current, repeated, false)
	})
	facts()

	deleted := current
	deleted.UpdatedAt = minute(3)
	write(&current, deleted, true)
	facts("removed")
	recreated := Milestone{ID: id, Name: "Follow-up", Tasks: []string{}, UpdatedAt: minute(4), UpdatedBy: daemon}
	write(nil, recreated, false)
	facts("done_at", "due_date", "name", "order", "removed", "tasks")
	if got := read(nil); got.Name != "Follow-up" || got.Order != 0 || got.Tasks == nil || len(got.Tasks) != 0 ||
		got.DoneAt != nil || got.DueDate != nil || got.DueDateBy != nil || got.DueDateSetAt != nil {
		t.Errorf("recreated milestone inherited an earlier fact: %+v", got)
	}
	if got, err := IssueMilestones(ctx, pool, issue, &deleted.UpdatedAt); err != nil || len(got) != 0 {
		t.Errorf("between removal and recreation got %+v, %v", got, err)
	}
	if got := read(&created.UpdatedAt); got.Name != "Evaluation" || got.Order != 0 || got.DueDate != nil {
		t.Errorf("the initial milestone changed: %+v", got)
	}
	held, found, err := graphstore.ReadAnyNode(ctx, pool, KindMilestone, issue+"/"+id)
	if err != nil || !found {
		t.Fatalf("the milestone in the graph: %v, %v", found, err)
	}
	if got, want := held.Attributes, (graphstore.MilestoneAttributes{Issue: issue, Name: "Follow-up", Tasks: []string{}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the milestone in the graph holds %+v, want %+v", got, want)
	}
	write(nil, Milestone{ID: "second", Name: "Review", Order: -1, UpdatedAt: minute(5), UpdatedBy: daemon}, false)
	write(nil, Milestone{ID: "ahead", Name: "Publish", UpdatedAt: minute(5), UpdatedBy: daemon}, false)
	list, err := IssueMilestones(ctx, pool, issue, nil)
	var ordered []string
	for _, item := range list {
		ordered = append(ordered, item.ID)
	}
	if err != nil || !slices.Equal(ordered, []string{"second", "ahead", id}) {
		t.Errorf("milestone order = %v, %v", ordered, err)
	}
}

func TestMilestoneWritesRollBackTogether(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	const issue = "LEG-1"
	first := Milestone{ID: "first", Name: "Evaluation", Tasks: []string{}, UpdatedAt: minute(0), UpdatedBy: daemon}
	second := Milestone{ID: "second", Name: "Handoff", Tasks: []string{}, UpdatedAt: minute(0), UpdatedBy: daemon}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := PutMilestone(ctx, tx, issue, nil, first, false); err != nil {
			return err
		}
		inside, err := IssueMilestones(ctx, tx, issue, nil)
		if err != nil || len(inside) != 1 || inside[0].ID != first.ID {
			t.Fatalf("first write inside the transaction = %+v, %v", inside, err)
		}
		_, err = PutMilestone(ctx, tx, issue, nil, second, true)
		return err
	})
	if !errors.Is(err, errNoNode) {
		t.Fatalf("the second write returned %v, want a missing milestone", err)
	}
	if got, err := IssueMilestones(ctx, pool, issue, nil); err != nil || len(got) != 0 {
		t.Fatalf("the refused transaction left %+v, %v", got, err)
	}
	if log := wholeLog(t, pool); len(log) != 0 {
		t.Fatalf("the refused transaction left %d tuples", len(log))
	}
}

func TestMilestoneEstimateTuplesRefuseInvalidTimestamps(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, field := range []string{"expected_at", "expected_first_at"} {
		t.Run(field, func(t *testing.T) {
			insert := func(value string) error {
				_, err := pool.Exec(t.Context(), `insert into workflow_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('milestone', 'LEG-1/first', $1, 'value', $2, $3, '{}', 0)`, field, value, t0)
				return err
			}
			for _, value := range []string{`"not a time"`, `"2030-02-31T17:00:00Z"`} {
				var refused *pgconn.PgError
				if err := insert(value); !errors.As(err, &refused) || refused.Code != "23514" ||
					refused.ConstraintName != "workflow_milestone_member_fact_shape" {
					t.Errorf("insert %s returned %v, want the milestone tuple check to refuse it", value, err)
				}
			}
			for _, value := range []string{`"2030-02-28T17:00:00.123456789Z"`, `"0000-02-29T00:00:00Z"`, `null`} {
				if err := insert(value); err != nil {
					t.Errorf("insert %s returned %v, want a valid milestone tuple", value, err)
				}
			}
		})
	}
}

func TestAStepIsANodePartOfItsIssue(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()

	written := put(t, pool, startOf(implementer(id), minute(0)), minute(0))
	if written.ID != id || written.Issue != "LEG-1" || written.Role != "implementer" {
		t.Fatalf("the write answered %+v, want the node it wrote", written)
	}

	steps := issueSteps(t, pool, "LEG-1")
	if len(steps) != 1 {
		t.Fatalf("LEG-1 lists %d steps, want the one written: %+v", len(steps), steps)
	}
	step := steps[0]
	if step.ID != id || step.Task != "default" || step.Place != 2 || step.Kind != StepKindStep ||
		step.Role != "implementer" || step.Type != "implementation" || step.Generation != 1 ||
		step.Agent != "legion-leg-leg-1-implementer" || step.Attempt != 1 {
		t.Errorf("LEG-1 lists %+v, want the implementer's step 2 of task default, attempt 1", step)
	}
	if step.StartedAt == nil || !step.StartedAt.Equal(minute(0)) || step.EndedAt != nil || step.Result != "" {
		t.Errorf("the step reads started %v ended %v result %q, want started %s and still running",
			step.StartedAt, step.EndedAt, step.Result, minute(0))
	}

	var relations int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from workflow_tuples
		where from_kind = 'step' and from_id = $1 and kind = 'part_of'
			and to_kind = 'issue' and to_id = 'LEG-1' and asserted
	`, id).Scan(&relations); err != nil {
		t.Fatalf("count the part_of tuple: %v", err)
	}
	if relations != 1 {
		t.Errorf("the log holds %d asserted part_of tuples from the step to LEG-1, want 1", relations)
	}
	if other := issueSteps(t, pool, "LEG-2"); len(other) != 0 {
		t.Errorf("LEG-2 lists %+v, want no step: the one written is part of LEG-1", other)
	}
}

func TestTheEndWriteKeepsTheStart(t *testing.T) {
	pool := storetest.Open(t).Pool
	id, report := uuid.NewString(), uuid.NewString()

	put(t, pool, startOf(implementer(id), minute(0)), minute(0))
	end := endOf(implementer(id), ResultFailed, minute(1))
	end.ReturnedTo = new(2)
	end.Model = new("anthropic/claude-opus-5")
	end.Report = new(report)
	answered := put(t, pool, end, minute(1))

	for name, step := range map[string]Step{"the write's answer": answered, "the read": issueSteps(t, pool, "LEG-1")[0].Step} {
		if step.Role != "implementer" || step.Agent != "legion-leg-leg-1-implementer" {
			t.Errorf("%s holds role %q agent %q, want the start's", name, step.Role, step.Agent)
		}
		if step.StartedAt == nil || !step.StartedAt.Equal(minute(0)) {
			t.Errorf("%s holds started_at %v, want the start's %s", name, step.StartedAt, minute(0))
		}
		if step.Result != ResultFailed || step.EndedAt == nil || !step.EndedAt.Equal(minute(1)) || step.ReturnedTo == nil || *step.ReturnedTo != 2 {
			t.Errorf("%s holds result %q ended %v returned_to %v, want failed at %s to step 2",
				name, step.Result, step.EndedAt, step.ReturnedTo, minute(1))
		}
		if step.Model != "anthropic/claude-opus-5" || step.Report != report {
			t.Errorf("%s holds model %q report %q, want anthropic/claude-opus-5 and %s", name, step.Model, step.Report, report)
		}
	}

	var reports int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from workflow_tuples
		where from_kind = 'step' and from_id = $1 and kind = 'reports'
			and to_kind = 'handoff' and to_id = $2 and asserted
	`, id, report).Scan(&reports); err != nil {
		t.Fatalf("count the reports tuple: %v", err)
	}
	if reports != 1 {
		t.Errorf("the log holds %d reports tuples from the step to its handoff, want 1", reports)
	}
}

func TestAnEmptyReportStatesNone(t *testing.T) {
	pool := storetest.Open(t).Pool
	id, report := uuid.NewString(), uuid.NewString()

	put(t, pool, startOf(implementer(id), minute(0)), minute(0))
	end := endOf(implementer(id), ResultPassed, minute(1))
	end.Report = new("")
	if answered := put(t, pool, end, minute(1)); answered.Result != ResultPassed || answered.Report != "" {
		t.Fatalf("the end with an empty report holds result %q report %q, want passed and none", answered.Result, answered.Report)
	}
	var relations int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from workflow_tuples where from_kind = 'step' and from_id = $1 and kind = 'reports'
	`, id).Scan(&relations); err != nil {
		t.Fatalf("count the reports tuples: %v", err)
	}
	if tuples := valueTuples(t, pool, id, AttributeReport); tuples != 0 || relations != 0 {
		t.Errorf("the log holds %d report tuples and %d reports relations after an empty report, want none", tuples, relations)
	}
	late := implementer(id)
	late.Report = new(report)
	if answered := put(t, pool, late, minute(2)); answered.Report != report {
		t.Errorf("the later write's report is held as %q, want %s", answered.Report, report)
	}
}

func TestAnEndBeforeItsStartMakesTheNode(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()

	end := endOf(implementer(id), ResultPassed, minute(5))
	end.StartedAt = new(minute(0))
	end.Session = new("s1")
	end.Model = new("anthropic/claude-opus-5")
	put(t, pool, end, minute(5))
	if nodes := countNodes(t, pool, id); nodes != 1 {
		t.Fatalf("the end wrote %d nodes, want the one it makes", nodes)
	}
	before := wholeLog(t, pool)

	put(t, pool, startOf(implementer(id), minute(0)), minute(6))

	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Errorf("the late start moved the log from %d tuples to %d, want no tuple: the end carried every field it writes", len(before), len(after))
	}
	steps := issueSteps(t, pool, "LEG-1")
	if len(steps) != 1 {
		t.Fatalf("LEG-1 lists %d steps, want the one node both writes wrote: %+v", len(steps), steps)
	}
	step := steps[0]
	if step.StartedAt == nil || !step.StartedAt.Equal(minute(0)) || step.Session != "s1" || step.Model != "anthropic/claude-opus-5" {
		t.Errorf("the step reads started_at %v session %q model %q, want the end's %s, s1 and anthropic/claude-opus-5", step.StartedAt, step.Session, step.Model, minute(0))
	}
	if step.Result != ResultPassed || step.EndedAt == nil || !step.EndedAt.Equal(minute(5)) {
		t.Errorf("the step reads result %q ended %v, want the end's passed at %s", step.Result, step.EndedAt, minute(5))
	}
}

func TestAnEndAfterAnEndKeepsTheFirst(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()

	put(t, pool, startOf(implementer(id), minute(0)), minute(0))
	put(t, pool, endOf(implementer(id), ResultStopped, minute(1)), minute(1))
	before := wholeLog(t, pool)
	put(t, pool, endOf(implementer(id), ResultPassed, minute(2)), minute(2))

	step := issueSteps(t, pool, "LEG-1")[0]
	if step.Result != ResultStopped || step.EndedAt == nil || !step.EndedAt.Equal(minute(1)) {
		t.Errorf("the step reads result %q ended %v, want the first end's stopped at %s", step.Result, step.EndedAt, minute(1))
	}
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Errorf("the second end moved the log from %d tuples to %d, want it unchanged", len(before), len(after))
	}
}

func TestARunKeepsTheDestinationOfTheEndThatSetItsResult(t *testing.T) {
	pool := storetest.Open(t).Pool
	ended := func(id, result string, at time.Time, returned *int) StepWrite {
		end := endOf(implementer(id), result, at)
		end.ReturnedTo = returned
		return end
	}
	for name, row := range map[string]struct {
		writes   func(id string) []StepWrite
		result   string
		returned *int
	}{
		"a later end does not add a destination": {
			writes: func(id string) []StepWrite {
				return []StepWrite{
					startOf(implementer(id), minute(0)),
					ended(id, ResultStopped, minute(1), nil),
					ended(id, ResultFailed, minute(2), new(2)),
				}
			},
			result: ResultStopped,
		},
		"an end before its start": {
			writes: func(id string) []StepWrite {
				return []StepWrite{
					ended(id, ResultFailed, minute(1), new(2)),
					startOf(implementer(id), minute(0)),
				}
			},
			result: ResultFailed, returned: new(2),
		},
		"an end repeated, then another destination": {
			writes: func(id string) []StepWrite {
				return []StepWrite{
					startOf(implementer(id), minute(0)),
					ended(id, ResultFailed, minute(1), new(2)),
					ended(id, ResultFailed, minute(1), new(2)),
					ended(id, ResultFailed, minute(2), new(3)),
					ended(id, ResultStopped, minute(3), new(0)),
				}
			},
			result: ResultFailed, returned: new(2),
		},
	} {
		t.Run(name, func(t *testing.T) {
			id := uuid.NewString()
			var answered Step
			for index, write := range row.writes(id) {
				answered = put(t, pool, write, minute(index))
			}
			read := stepOf(t, pool, "LEG-1", id).Step
			for what, step := range map[string]Step{"the last write's answer": answered, "the read": read} {
				if step.Result != row.result || !reflect.DeepEqual(step.ReturnedTo, row.returned) {
					t.Errorf("%s reads result %q returned_to %s, want %q returned_to %s",
						what, step.Result, destination(step.ReturnedTo), row.result, destination(row.returned))
				}
			}
			want := 0
			if row.returned != nil {
				want = 1
			}
			for field, count := range map[string]int{AttributeResult: 1, AttributeReturnedTo: want} {
				if got := valueTuples(t, pool, id, field); got != count {
					t.Errorf("the log holds %d %s tuples of the run, want %d", got, field, count)
				}
			}
		})
	}
}

func TestAHeldFieldKeepsItsFirstValue(t *testing.T) {
	pool := storetest.Open(t).Pool
	first := func(id string) StepWrite {
		write := implementer(id)
		write.Session, write.Model = new("ses-first"), new("anthropic/claude-opus-5")
		return write
	}
	for name, row := range map[string]struct {
		other func(*StepWrite)
		held  func(Step) any
		want  any
	}{
		AttributeAgent:      {func(write *StepWrite) { write.Agent = new("legion-leg-leg-1-other") }, func(step Step) any { return step.Agent }, "legion-leg-leg-1-implementer"},
		AttributeRole:       {func(write *StepWrite) { write.Role = new("tester") }, func(step Step) any { return step.Role }, "implementer"},
		AttributeType:       {func(write *StepWrite) { write.Type = new("testing") }, func(step Step) any { return step.Type }, "implementation"},
		AttributeTask:       {func(write *StepWrite) { write.Task = new("docs") }, func(step Step) any { return step.Task }, "default"},
		AttributeStep:       {func(write *StepWrite) { write.Place = new(3) }, func(step Step) any { return step.Place }, 2},
		AttributeGeneration: {func(write *StepWrite) { write.Generation = new(int64(2)) }, func(step Step) any { return step.Generation }, int64(1)},
		AttributeSession:    {func(write *StepWrite) { write.Session = new("ses-second") }, func(step Step) any { return step.Session }, "ses-first"},
		AttributeModel:      {func(write *StepWrite) { write.Model = new("openai/gpt-5") }, func(step Step) any { return step.Model }, "anthropic/claude-opus-5"},
	} {
		for order, writes := range map[string]func(id string) (StepWrite, StepWrite){
			"start first": func(id string) (StepWrite, StepWrite) {
				second := endOf(first(id), ResultPassed, minute(1))
				row.other(&second)
				return startOf(first(id), minute(0)), second
			},
			"end first": func(id string) (StepWrite, StepWrite) {
				second := startOf(first(id), minute(0))
				row.other(&second)
				return endOf(first(id), ResultPassed, minute(1)), second
			},
		} {
			t.Run(name+"/"+order, func(t *testing.T) {
				id := uuid.NewString()
				written, again := writes(id)
				put(t, pool, written, minute(0))
				answered := put(t, pool, again, minute(1))
				read := stepOf(t, pool, "LEG-1", id).Step
				for what, step := range map[string]Step{"the second write's answer": answered, "the read": read} {
					if got := row.held(step); got != row.want {
						t.Errorf("%s holds %s %v, want the first write's %v", what, name, got, row.want)
					}
				}
				if count := valueTuples(t, pool, id, name); count != 1 {
					t.Errorf("the log holds %d %s tuples of the run, want the first write's one", count, name)
				}
			})
		}
	}
}

func TestALateReportKeepsTheEndedRunsSession(t *testing.T) {
	pool := storetest.Open(t).Pool
	for name, session := range map[string]*string{"no session": nil, "an empty session": new("")} {
		t.Run(name, func(t *testing.T) {
			id, report := uuid.NewString(), uuid.NewString()
			put(t, pool, startOf(implementer(id), minute(0)), minute(0))
			end := endOf(implementer(id), ResultPassed, minute(1))
			end.Session, end.Model = new("ses-first"), new("anthropic/claude-opus-5")
			if ended := put(t, pool, end, minute(1)); ended.Session != "ses-first" || ended.Model != "anthropic/claude-opus-5" {
				t.Fatalf("the end answers session %q model %q, want the pair it wrote", ended.Session, ended.Model)
			}

			late := implementer(id)
			late.Report, late.Session = new(report), session
			answered := put(t, pool, late, minute(2))
			read := stepOf(t, pool, "LEG-1", id).Step
			for what, step := range map[string]Step{"the report's answer": answered, "the read": read} {
				if step.Session != "ses-first" || step.Model != "anthropic/claude-opus-5" || step.Report != report {
					t.Errorf("%s holds session %q model %q report %q, want the end's ses-first and anthropic/claude-opus-5 beside report %s",
						what, step.Session, step.Model, step.Report, report)
				}
			}
			for _, field := range []string{AttributeSession, AttributeModel, AttributeReport} {
				if count := valueTuples(t, pool, id, field); count != 1 {
					t.Errorf("the log holds %d %s tuples of the run, want one", count, field)
				}
			}
		})
	}
}

func TestAWriteThatMakesANodeNamesItsIdentity(t *testing.T) {
	pool := storetest.Open(t).Pool
	for name, missing := range map[string]struct {
		field  string
		change func(*StepWrite)
	}{
		"no kind":       {"kind", func(write *StepWrite) { write.Kind = nil }},
		"no task":       {"task", func(write *StepWrite) { write.Task = nil }},
		"no step":       {"step", func(write *StepWrite) { write.Place = nil }},
		"no role":       {"role", func(write *StepWrite) { write.Role = nil }},
		"no generation": {"generation", func(write *StepWrite) { write.Generation = nil }},
		"an empty kind": {"kind", func(write *StepWrite) { write.Kind = new("") }},
		"an empty task": {"task", func(write *StepWrite) { write.Task = new("") }},
		"an empty role": {"role", func(write *StepWrite) { write.Role = new("") }},
	} {
		t.Run(name, func(t *testing.T) {
			id := uuid.NewString()
			write := startOf(implementer(id), minute(0))
			missing.change(&write)
			_, err := tryPut(pool, write, minute(0))
			if !errors.Is(err, ErrStepInput) {
				t.Fatalf("a first write with %s answered %v, want %v", name, err, ErrStepInput)
			}
			if !strings.Contains(err.Error(), "does not name its "+missing.field+":") {
				t.Errorf("the refusal %q does not name the missing %s alone", err, missing.field)
			}
			if nodes := countNodes(t, pool, id); nodes != 0 {
				t.Errorf("the refused write left %d nodes, want none", nodes)
			}
		})
	}

	id := uuid.NewString()
	put(t, pool, startOf(implementer(id), minute(0)), minute(0))
	if nodes := countNodes(t, pool, id); nodes != 1 {
		t.Errorf("the write that names the whole identity left %d nodes, want the one it makes", nodes)
	}
}

func TestAnIDOfAnotherIssueIsRefused(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()
	put(t, pool, startOf(implementer(id), minute(0)), minute(0))
	before := wholeLog(t, pool)

	elsewhere := endOf(implementer(id), ResultPassed, minute(1))
	elsewhere.Issue = "LEG-2"
	_, err := tryPut(pool, elsewhere, minute(1))
	if !errors.Is(err, ErrStepOtherIssue) {
		t.Fatalf("a write of LEG-1's step naming LEG-2 answered %v, want %v", err, ErrStepOtherIssue)
	}
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Errorf("the refused write moved the log from %d tuples to %d", len(before), len(after))
	}
	if step := issueSteps(t, pool, "LEG-1")[0]; step.Result != "" {
		t.Errorf("the refused write ended LEG-1's step %q", step.Result)
	}
}

func TestTwoWritesOfOneIDAtOneTimeKeepBoth(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	const rounds = 20
	for round := range rounds {
		id := uuid.NewString()
		start := startOf(implementer(id), minute(round))
		end := endOf(implementer(id), ResultPassed, minute(round+1))
		end.Agent = nil
		end.Model = new("second/second-model")

		release := make(chan struct{})
		var begun, done sync.WaitGroup
		errs := make([]error, 2)
		for index, write := range []StepWrite{start, end} {
			begun.Add(1)
			done.Go(func() {
				tx, err := pool.Begin(ctx)
				begun.Done()
				if err != nil {
					errs[index] = err
					return
				}
				defer tx.Rollback(ctx)
				<-release
				if _, _, err := PutStep(ctx, tx, write, daemon, minute(round)); err != nil {
					errs[index] = err
					return
				}
				errs[index] = tx.Commit(ctx)
			})
		}
		begun.Wait()
		close(release)
		done.Wait()
		for index, err := range errs {
			if err != nil {
				t.Fatalf("round %d: write %d answered %v, want both taken", round, index, err)
			}
		}

		var listed []StepRead
		for _, step := range issueSteps(t, pool, "LEG-1") {
			if step.ID == id {
				listed = append(listed, step)
			}
		}
		if len(listed) != 1 {
			t.Fatalf("round %d: LEG-1 lists the step %d times, want once", round, len(listed))
		}
		step := listed[0]
		if step.StartedAt == nil || !step.StartedAt.Equal(minute(round)) || step.Agent != "legion-leg-leg-1-implementer" {
			t.Errorf("round %d: the node lost the start: started %v agent %q", round, step.StartedAt, step.Agent)
		}
		if step.Result != ResultPassed || step.EndedAt == nil || !step.EndedAt.Equal(minute(round+1)) ||
			step.Model != "second/second-model" {
			t.Errorf("round %d: the node lost the end: result %q ended %v model %q", round, step.Result, step.EndedAt, step.Model)
		}
	}
}

func TestTwoEndsOfAStartedRunAtOneTimeKeepTheFirst(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	id := uuid.NewString()
	put(t, pool, startOf(implementer(id), minute(0)), minute(0))
	end := func(result string, at time.Time) StepWrite {
		return StepWrite{ID: id, Issue: "LEG-1", Result: new(result), EndedAt: new(at)}
	}

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first end: %v", err)
	}
	defer first.Rollback(ctx)
	if _, _, err := PutStep(ctx, first, end(ResultStopped, minute(1)), daemon, minute(1)); err != nil {
		t.Fatalf("the first end answered %v", err)
	}

	backend := make(chan uint32, 1)
	answered := make(chan error, 1)
	go func() {
		second, err := pool.Begin(ctx)
		if err != nil {
			backend <- 0
			answered <- err
			return
		}
		defer second.Rollback(ctx)
		backend <- storetest.ConnOf(second).PgConn().PID()
		if _, _, err := PutStep(ctx, second, end(ResultPassed, minute(2)), daemon, minute(2)); err != nil {
			answered <- err
			return
		}
		answered <- second.Commit(ctx)
	}()
	pid := <-backend
	if pid == 0 {
		t.Fatalf("begin the second end: %v", <-answered)
	}
	if err, early := storetest.WaitForQueuedBehind(t, first, pid, answered); early {
		t.Fatalf("the second end answered %v before it waited for the first", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first end: %v", err)
	}
	if err := <-answered; err != nil {
		t.Fatalf("the second end answered %v, want it taken", err)
	}

	step := issueSteps(t, pool, "LEG-1")[0]
	if step.Result != ResultStopped || step.EndedAt == nil || !step.EndedAt.Equal(minute(1)) {
		t.Errorf("the run reads result %q ended %v, want the first end's stopped at %s", step.Result, step.EndedAt, minute(1))
	}
	for _, field := range []string{AttributeResult, AttributeEndedAt} {
		if count := valueTuples(t, pool, id, field); count != 1 {
			t.Errorf("the log holds %d %s tuples of the run, want the first end's one", count, field)
		}
	}
}

func TestAttemptCountsWithinTaskStepAndKind(t *testing.T) {
	pool := storetest.Open(t).Pool
	ofKind := func(kind string, place int, role string, generation int64) StepWrite {
		write := implementer(uuid.NewString())
		write.Kind, write.Place, write.Role, write.Generation = new(kind), new(place), new(role), new(generation)
		if kind != StepKindStep {
			write.Type = nil
		}
		return write
	}
	inTask := func(task string, write StepWrite) StepWrite {
		write.Task = new(task)
		return write
	}
	written := []StepWrite{
		startOf(ofKind(StepKindStep, 2, "implementer", 1), minute(1)),
		inTask("docs", startOf(ofKind(StepKindStep, 2, "implementer", 1), minute(1).Add(30*time.Second))),
		startOf(ofKind(StepKindStep, 3, "tester", 1), minute(2)),
		startOf(ofKind(StepKindStep, 4, "tester", 1), minute(2).Add(30*time.Second)),
		startOf(ofKind(StepKindRetro, 0, "implementer", 1), minute(3)),
		startOf(ofKind(StepKindMerge, 0, "merger", 1), minute(4)),
		startOf(ofKind(StepKindStep, 2, "implementer", 1), minute(5)),
		inTask("docs", startOf(ofKind(StepKindStep, 2, "implementer", 1), minute(5).Add(30*time.Second))),
		startOf(ofKind(StepKindStep, 3, "tester", 1), minute(6)),
		startOf(ofKind(StepKindRetro, 0, "implementer", 1), minute(7)),
		startOf(ofKind(StepKindMerge, 0, "merger", 1), minute(8)),
		ofKind(StepKindStep, 2, "implementer", 2),
	}
	for index := len(written) - 1; index >= 0; index-- {
		put(t, pool, written[index], minute(10))
	}
	elsewhere := startOf(implementer(uuid.NewString()), minute(0))
	elsewhere.Issue = "LEG-2"
	put(t, pool, elsewhere, minute(10))
	if other := issueSteps(t, pool, "LEG-2"); len(other) != 1 || other[0].ID != elsewhere.ID || other[0].Attempt != 1 {
		t.Errorf("LEG-2 lists %+v, want its one run, attempt 1", other)
	}

	attempts := map[string][]int{}
	var order []string
	steps := issueSteps(t, pool, "LEG-1")
	for _, step := range steps {
		if seen := AttemptSeen(steps, step.ID, func(model.Actor) bool { return true }); seen != step.Attempt {
			t.Errorf("a reader who sees every run reads the attempt %d of %s, want %d", seen, step.ID, step.Attempt)
		}
		if seen := AttemptSeen(steps, step.ID, func(model.Actor) bool { return false }); seen != 1 {
			t.Errorf("a reader who sees no other run reads the attempt %d of %s, want 1", seen, step.ID)
		}
		key := step.Task + "/" + step.Kind + "/" + strconv.Itoa(step.Place)
		attempts[key] = append(attempts[key], step.Attempt)
		order = append(order, step.ID)
	}
	want := map[string][]int{
		"default/step/2":  {1, 2, 3},
		"docs/step/2":     {1, 2},
		"default/step/3":  {1, 2},
		"default/step/4":  {1},
		"default/retro/0": {1, 2},
		"default/merge/0": {1, 2},
	}
	if !reflect.DeepEqual(attempts, want) {
		t.Errorf("the attempts read %v, want %v", attempts, want)
	}
	wantOrder := make([]string, len(written))
	for index, write := range written {
		wantOrder[index] = write.ID
	}
	if !slices.Equal(order, wantOrder) {
		t.Errorf("the read answers the records in the order %v, want generation then start: %v", order, wantOrder)
	}

	runs, err := IssuesStepReads(context.Background(), pool, []string{"LEG-1", "LEG-2", "LEG-3"})
	if err != nil {
		t.Fatalf("read the steps of three issues: %v", err)
	}
	batched := make([]string, 0, len(runs["LEG-1"]))
	for _, step := range runs["LEG-1"] {
		batched = append(batched, step.ID)
	}
	other, never := runs["LEG-2"], runs["LEG-3"]
	if !slices.Equal(batched, wantOrder) || len(other) != 1 || other[0].ID != elsewhere.ID || len(never) != 0 {
		t.Errorf("the read of three issues answers LEG-1 %v, LEG-2 %+v and LEG-3 %+v; want %v, the one run %s, and none",
			batched, other, never, wantOrder, elsewhere.ID)
	}
}

func TestTheReadOrdersAnUnknownStartFirstThenTheStartThenTheID(t *testing.T) {
	pool := storetest.Open(t).Pool
	run := func(id string, generation int64, started *time.Time) StepWrite {
		write := implementer(id)
		write.Generation, write.StartedAt = new(generation), started
		return write
	}
	type listed struct {
		id      string
		attempt int
	}
	want := []listed{
		{"aaaaaaaa-0000-4000-8000-000000000000", 1},
		{"bbbbbbbb-0000-4000-8000-000000000000", 2},
		{"ffffffff-0000-4000-8000-000000000000", 3},
		{"11111111-0000-4000-8000-000000000000", 4},
		{"cccccccc-0000-4000-8000-000000000000", 5},
		{"dddddddd-0000-4000-8000-000000000000", 6},
		{"00000000-0000-4000-8000-000000000000", 7},
	}
	written := []StepWrite{
		run(want[0].id, 1, nil),
		run(want[1].id, 1, nil),
		run(want[2].id, 1, new(minute(1))),
		run(want[3].id, 1, new(minute(2))),
		run(want[4].id, 1, new(minute(3))),
		run(want[5].id, 1, new(minute(3))),
		run(want[6].id, 2, new(minute(0))),
	}
	for index := len(written) - 1; index >= 0; index-- {
		put(t, pool, written[index], minute(10))
	}

	var got []listed
	for _, step := range issueSteps(t, pool, "LEG-1") {
		got = append(got, listed{step.ID, step.Attempt})
	}
	if !slices.Equal(got, want) {
		t.Errorf("the read answers\n%v\nwant\n%v", got, want)
	}
}

func TestTheFirstRunOrdersFractionalStartsInYearZero(t *testing.T) {
	pool := storetest.Open(t).Pool
	earlier, later := implementer(uuid.NewString()), implementer(uuid.NewString())
	second := time.Date(0, time.January, 2, 3, 4, 5, 0, time.UTC)
	put(t, pool, startOf(later, second.Add(120*time.Millisecond)), minute(0))
	put(t, pool, startOf(earlier, second.Add(100*time.Millisecond)), minute(1))

	first, err := IssuesFirstStepReads(t.Context(), pool, []string{earlier.Issue}, nil, 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	issue := first[earlier.Issue]
	if issue.Runs != 2 || len(issue.Steps) != 1 || issue.Steps[0].ID != earlier.ID {
		t.Fatalf("the first-run read gives %+v, want just %s starting at .1 and a count of two", issue, earlier.ID)
	}
}

func TestTheFirstRunReadFillsOldRunsAndFollowsLateStartsAndRemovedLinks(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t)
	pool := db.Pool
	late := implementer("00000000-0000-4000-8000-000000000002")
	first := implementer("00000000-0000-4000-8000-000000000001")
	first.Task = new("other")
	put(t, pool, endOf(late, ResultPassed, minute(5)), minute(0))
	if _, err := pool.Exec(ctx, `truncate workflow_step_order; update workflow_step_fill set after_id = '', done = false`); err != nil {
		t.Fatal(err)
	}
	put(t, pool, startOf(first, minute(1)), minute(1))
	if err := db.FillWorkflowStepOrder(ctx); err != nil {
		t.Fatal(err)
	}
	want := func(count int, firstID string) {
		t.Helper()
		found, err := IssuesFirstStepReads(ctx, pool, []string{late.Issue}, nil, 1, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		runs := found[late.Issue]
		if runs.Runs != count || len(runs.Steps) != min(count, 1) || count > 0 && runs.Steps[0].ID != firstID {
			t.Fatalf("read %+v, want %d total and first id %q", runs, count, firstID)
		}
	}
	want(2, late.ID)
	put(t, pool, startOf(late, minute(2)), minute(4))
	put(t, pool, startOf(late, minute(2)), minute(4))
	want(2, first.ID)
	if _, err := pool.Exec(ctx, `delete from workflow_tuples where from_kind = 'step' and from_id = $1 and kind = 'part_of' and to_kind = 'issue'`, first.ID); err != nil {
		t.Fatal(err)
	}
	want(1, late.ID)
	if _, err := pool.Exec(ctx, `truncate workflow_plan_cancellation_answers, workflow_nodes, workflow_tuples`); err != nil {
		t.Fatal(err)
	}
	want(0, "")
	put(t, pool, startOf(late, minute(2)), minute(4))
	want(1, late.ID)
}

func TestFirstStepReadFiltersOldWritersBeforeAndAfterBackfill(t *testing.T) {
	const writerProjects = 20261231110022
	ctx := t.Context()
	db := storetest.OpenThroughMigration(t, storetest.MigrationBefore(t, writerProjects))
	private, public := implementer(uuid.NewString()), implementer(uuid.NewString())
	seedIssues(t, db.Pool, "LEG", seededIssue{key: private.Issue, status: "triage"})
	put(t, db.Pool, startOf(private, minute(1)), minute(1))
	put(t, db.Pool, startOf(public, minute(2)), minute(2))
	if _, err := db.Pool.Exec(ctx, `
		update workflow_nodes set made_by = '{"kind":"session","id":"other-worker","act":{"session":"legion-daemon:HID"}}'
		where kind = 'step' and id = $1`, private.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.FillWorkflowStepOrder(ctx); err != nil {
		t.Fatal(err)
	}
	if err := storetest.MigrateThrough(ctx, db, writerProjects); err != nil {
		t.Fatal(err)
	}

	check := func(t *testing.T, unfilled int) {
		t.Helper()
		var missing int
		if err := db.Pool.QueryRow(ctx, `select count(*) from workflow_step_order where issue = $1 and writer_projects is null`, private.Issue).Scan(&missing); err != nil {
			t.Fatal(err)
		}
		if missing != unfilled {
			t.Fatalf("the issue has %d unfilled steps, want %d", missing, unfilled)
		}
		for _, test := range []struct {
			projects []string
			count    int
			first    string
		}{
			{[]string{"LEG"}, 1, public.ID},
			{[]string{"LEG", "HID"}, 2, private.ID},
		} {
			read, err := IssuesFirstStepReads(ctx, db.Pool, []string{private.Issue}, nil, 1, nil, test.projects)
			if err != nil {
				t.Fatal(err)
			}
			runs := read[private.Issue]
			if runs.Runs != test.count || len(runs.Steps) != 1 || runs.Steps[0].ID != test.first || runs.Steps[0].Attempt != 1 {
				t.Errorf("projects %v: got %+v, want %d runs and first attempt %s", test.projects, runs, test.count, test.first)
			}
		}
	}
	t.Run("before fill", func(t *testing.T) { check(t, 2) })
	if err := db.FillWorkflowStepOrder(ctx); err != nil {
		t.Fatal(err)
	}
	t.Run("after fill", func(t *testing.T) { check(t, 0) })
}

func TestTheFirstRunReadCountsConcurrentWritesInItsSnapshot(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	write := func(id string, start time.Time) StepWrite {
		return startOf(implementer(id), start)
	}
	first := write(uuid.NewString(), minute(2))
	second := write(uuid.NewString(), minute(1))
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := PutStep(ctx, tx, first, daemon, minute(3)); err != nil {
		t.Fatal(err)
	}
	reader, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	read := func(q store.Queryer, want int) {
		t.Helper()
		found, err := IssuesFirstStepReads(ctx, q, []string{first.Issue}, nil, 1, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		runs := found[first.Issue]
		if runs.Runs != want || len(runs.Steps) != min(want, 1) || want > 0 && runs.Steps[0].ID != second.ID {
			t.Fatalf("read %+v, want %d total and %s first when visible", runs, want, second.ID)
		}
	}
	read(reader, 0)
	written := make(chan error, 1)
	go func() {
		_, err := tryPut(pool, second, minute(3))
		written <- err
	}()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read(reader, 0)
	read(pool, 2)
}

func TestDistinctStepWritesOnOneIssueCommitIndependently(t *testing.T) {
	first := startOf(implementer(uuid.NewString()), minute(1))
	second := startOf(implementer(uuid.NewString()), minute(3))
	other := startOf(implementer(uuid.NewString()), minute(2))

	for _, scenario := range []struct {
		name                string
		taskA, taskB, taskC string
		secondAtCapTwo      string
	}{
		{name: "same task", taskA: "default", taskB: "default", taskC: "other", secondAtCapTwo: second.ID},
		{name: "different tasks", taskA: "alpha", taskB: "beta", taskC: "gamma", secondAtCapTwo: other.ID},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
			t.Cleanup(cancel)
			runA, runB, runC := first, second, other
			runA.Task, runB.Task, runC.Task = new(scenario.taskA), new(scenario.taskB), new(scenario.taskC)

			beginWriter := func(run string) pgx.Tx {
				t.Helper()
				tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
				if err != nil {
					t.Fatalf("begin run %s: %v", run, err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}
			stepIDs := func(steps []StepRead) []string {
				ids := make([]string, 0, len(steps))
				for _, step := range steps {
					ids = append(ids, step.ID)
				}
				return ids
			}
			wantFirst := func(stage string, limit, wantCount int, wantIDs ...string) {
				t.Helper()
				found, err := IssuesFirstStepReads(ctx, pool, []string{runA.Issue}, nil, limit, nil, nil)
				if err != nil {
					t.Fatalf("%s: read with cap %d: %v", stage, limit, err)
				}
				runs := found[runA.Issue]
				ids := stepIDs(runs.Steps)
				if runs.Runs != wantCount || !slices.Equal(ids, wantIDs) {
					t.Fatalf("%s: cap %d returned %v out of %d runs, want %v out of %d", stage, limit, ids, runs.Runs, wantIDs, wantCount)
				}
			}
			wantAll := func(stage string, wantIDs ...string) {
				t.Helper()
				steps, err := IssueSteps(ctx, pool, runA.Issue)
				if err != nil {
					t.Fatalf("%s: read all runs: %v", stage, err)
				}
				if ids := stepIDs(steps); !slices.Equal(ids, wantIDs) {
					t.Fatalf("%s: unbounded read returned %v, want %v", stage, ids, wantIDs)
				}
			}

			txC := beginWriter("C")
			if _, _, err := PutStep(ctx, txC, runC, daemon, minute(4)); err != nil {
				t.Fatalf("write run C: %v", err)
			}
			if err := txC.Commit(ctx); err != nil {
				t.Fatalf("commit run C: %v", err)
			}
			txA := beginWriter("A")
			if _, _, err := PutStep(ctx, txA, runA, daemon, minute(4)); err != nil {
				t.Fatalf("write run A: %v", err)
			}
			wantFirst("before B writes", 1, 1, runC.ID)
			wantAll("before B writes", runC.ID)

			txB := beginWriter("B")
			if _, err := txB.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
				t.Fatalf("set run B's lock timeout: %v", err)
			}
			if _, _, err := PutStep(ctx, txB, runB, daemon, minute(4)); err != nil {
				t.Fatalf("write run B while A is uncommitted: %v", err)
			}
			if err := txB.Commit(ctx); err != nil {
				t.Fatalf("commit run B while A is uncommitted: %v", err)
			}
			wantFirst("after B commits", 1, 2, runC.ID)
			wantFirst("after B commits", 2, 2, runC.ID, runB.ID)
			wantAll("after B commits", runC.ID, runB.ID)

			if err := txA.Commit(ctx); err != nil {
				t.Fatalf("commit run A: %v", err)
			}
			wantFirst("after A commits", 1, 3, runA.ID)
			wantFirst("after A commits", 2, 3, runA.ID, scenario.secondAtCapTwo)
			wantAll("after A commits", runA.ID, runC.ID, runB.ID)
		})
	}
}

func TestEveryWriteAppendsOnlyTuples(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()
	late := implementer(id)
	late.Session = new("s1")
	end := endOf(implementer(id), ResultPassed, minute(2))
	end.Model = new("a/1")
	for index, write := range []StepWrite{startOf(implementer(id), minute(0)), late, end} {
		before := wholeLog(t, pool)
		put(t, pool, write, minute(index))
		after := wholeLog(t, pool)
		if len(after) <= len(before) {
			t.Fatalf("write %d left the log at %d tuples, want more than %d", index, len(after), len(before))
		}
		if !slices.Equal(after[:len(before)], before) {
			t.Errorf("write %d rewrote a tuple an earlier write appended", index)
		}
		var last int64
		if len(before) > 0 {
			last = before[len(before)-1].seq
		}
		for _, tuple := range after[len(before):] {
			if tuple.seq <= last {
				t.Errorf("write %d appended seq %d, not above the log's last %d", index, tuple.seq, last)
			}
		}
	}
}

func TestARetriedStepWriteAppendsOnce(t *testing.T) {
	pool := storetest.Open(t).Pool
	write := endOf(startOf(implementer(uuid.NewString()), minute(0)), ResultPassed, minute(1))
	write.Report = new(uuid.NewString())
	put(t, pool, write, minute(1))
	first := wholeLog(t, pool)
	for _, relation := range []string{RelationPartOf, RelationReports} {
		if !slices.ContainsFunc(first, func(tuple loggedTuple) bool { return tuple.kind == relation }) {
			t.Fatalf("the first write appended %+v, want a %s tuple among them", first, relation)
		}
	}
	put(t, pool, write, minute(2))
	if again := wholeLog(t, pool); !slices.Equal(again, first) {
		t.Fatalf("the same write again left the log at %d tuples, want the first write's %d, unchanged", len(again), len(first))
	}
}

// workflow_nodes also carries plan_cancellation_answers, which migration 20261225092611 adds: a plan
// keeps each accepted cancellation write there by document version, so a retry replays its answer.
func TestTheTablesAreThePriorityShape(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, pair := range []struct{ priority, workflow, extra string }{
		{"priority_nodes", "workflow_nodes", "plan_cancellation_answers jsonb NO '{}'::jsonb"},
		{"priority_tuples", "workflow_tuples", ""},
	} {
		priority, workflow := tableShape(t, pool, pair.priority), tableShape(t, pool, pair.workflow)
		if len(priority.columns) == 0 || len(priority.indexes) == 0 {
			t.Fatalf("the schema holds no table %s to compare with", pair.priority)
		}
		columns := withoutWriterColumns(workflow.columns)
		if pair.extra != "" {
			if !slices.Contains(columns, pair.extra) {
				t.Errorf("%s carries no %q among\n%v", pair.workflow, pair.extra, columns)
			}
			columns = slices.DeleteFunc(slices.Clone(columns), func(column string) bool { return column == pair.extra })
		}
		if !slices.Equal(columns, priority.columns) {
			t.Errorf("%s carries, beside %q, the columns\n%v\nwant %s's\n%v", pair.workflow, pair.extra, columns, pair.priority, priority.columns)
		}
		wantIndexes := priority.indexes
		if pair.workflow == "workflow_nodes" {
			// Reverse lookups of plans with qualified needs or child issues use this index.
			wantIndexes = append(wantIndexes, "CREATE INDEX <table>_nodes_plan_dependencies ON public.<table>_nodes "+
				"USING gin (attributes jsonb_path_ops) WHERE (kind = 'plan'::text)")
		}
		if pair.workflow == "workflow_tuples" {
			at := slices.IndexFunc(workflow.indexes, func(index string) bool { return strings.Contains(index, " <table>_tuples_block_owner ") })
			if at < 0 {
				t.Fatalf("workflow_tuples carries no index of its block owners: %v", workflow.indexes)
			}
			workflow.indexes = slices.Delete(workflow.indexes, at, at+1)
		}
		if !slices.Equal(workflow.indexes, wantIndexes) {
			t.Errorf("%s carries the indexes\n%v\nwant\n%v", pair.workflow, workflow.indexes, wantIndexes)
		}
	}
}

func TestAStepWriteRefusesAValueOutsideItsForm(t *testing.T) {
	pool := storetest.Open(t).Pool
	for name, change := range map[string]func(*StepWrite){
		"kind":               func(write *StepWrite) { write.Kind = new("phase") },
		"result":             func(write *StepWrite) { write.Result, write.EndedAt = new("done"), new(minute(1)) },
		"ended_at":           func(write *StepWrite) { write.EndedAt = new(minute(1)) },
		"result without end": func(write *StepWrite) { write.Result = new(ResultPassed) },
		"type of a retro":    func(write *StepWrite) { write.Kind, write.Place = new(StepKindRetro), new(0) },
		"type of a merge":    func(write *StepWrite) { write.Kind, write.Place = new(StepKindMerge), new(0) },
		"step of a retro":    func(write *StepWrite) { write.Kind, write.Type = new(StepKindRetro), nil },
		"step of a merge":    func(write *StepWrite) { write.Kind, write.Type = new(StepKindMerge), nil },
		"returned_to": func(write *StepWrite) {
			write.ReturnedTo, write.Result, write.EndedAt = new(2), new(ResultPassed), new(minute(1))
		},
		"returned_to below 0": func(write *StepWrite) {
			write.ReturnedTo, write.Result, write.EndedAt = new(-1), new(ResultFailed), new(minute(1))
		},
		"returned_to with no result": func(write *StepWrite) {
			write.ReturnedTo = new(2)
		},
		"report":               func(write *StepWrite) { write.Report = new("not-a-uuid") },
		"id":                   func(write *StepWrite) { write.ID = "not-a-uuid" },
		"task":                 func(write *StepWrite) { write.Task = new("Default") },
		"task over the bound":  func(write *StepWrite) { write.Task = new(strings.Repeat("t", contracts.StepTaskMax+1)) },
		"role":                 func(write *StepWrite) { write.Role = new("Implementer") },
		"type":                 func(write *StepWrite) { write.Type = new("Review") },
		"generation":           func(write *StepWrite) { write.Generation = new(int64(0)) },
		"issue":                func(write *StepWrite) { write.Issue = "" },
		"model":                func(write *StepWrite) { write.Model = new("first/model with spaces") },
		"model with a newline": func(write *StepWrite) { write.Model = new("first/model\ndefault 9 step forged") },
		"model over the bound": func(write *StepWrite) { write.Model = new("first/" + strings.Repeat("m", 123)) },
		"session":              func(write *StepWrite) { write.Session = new("ses\tone") },
		"agent":                func(write *StepWrite) { write.Agent = new("legion agent") },
	} {
		t.Run(name, func(t *testing.T) {
			write := startOf(implementer(uuid.NewString()), minute(0))
			change(&write)
			_, err := tryPut(pool, write, minute(0))
			if !errors.Is(err, ErrStepInput) {
				t.Fatalf("the write answered %v, want %v", err, ErrStepInput)
			}
			field := strings.Fields(name)[0]
			if detail := strings.TrimPrefix(err.Error(), ErrStepInput.Error()+": "); !strings.HasPrefix(detail, field+" ") {
				t.Errorf("the refusal %q is not the rule of %s", err, field)
			}
		})
	}
	if log := wholeLog(t, pool); len(log) != 0 {
		t.Errorf("the refused writes left %d tuples, want none", len(log))
	}
}

func TestAStepWriteKeepsAgentTextInsideItsForm(t *testing.T) {
	pool := storetest.Open(t).Pool
	write := startOf(implementer(uuid.NewString()), minute(0))
	model := "openrouter/vendor/model-4.1:beta_" + strings.Repeat("x", 128-len("openrouter/vendor/model-4.1:beta_"))
	write.Session, write.Model = new("01a1edce-23dd-726e-b804-626dd5bb3957"), new(model)
	if _, err := tryPut(pool, write, minute(0)); err != nil {
		t.Fatalf("a write whose agent text is inside its form answered %v, want it taken", err)
	}
	steps := issueSteps(t, pool, "LEG-1")
	if len(steps) != 1 {
		t.Fatalf("LEG-1 reads %d steps, want 1", len(steps))
	}
	if got := steps[0]; got.Agent != *write.Agent || got.Session != *write.Session || got.Model != model {
		t.Errorf("the step reads agent %q, session %q, model %q; want %q, %q, %q", got.Agent, got.Session, got.Model, *write.Agent, *write.Session, model)
	}
}

func TestARetroOrAMergeTakesNoType(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, kind := range []string{StepKindRetro, StepKindMerge} {
		t.Run(kind, func(t *testing.T) {
			id := uuid.NewString()
			start := startOf(implementer(id), minute(0))
			start.Kind, start.Place, start.Type = new(kind), new(0), nil
			put(t, pool, start, minute(0))
			before := wholeLog(t, pool)

			later := StepWrite{ID: id, Issue: "LEG-1", Type: new("review")}
			_, err := tryPut(pool, later, minute(1))
			if !errors.Is(err, ErrStepInput) || !strings.Contains(err.Error(), "type") {
				t.Fatalf("a type written to the %s answered %v, want %v naming the type", kind, err, ErrStepInput)
			}
			if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused write moved the log from %d tuples to %d", len(before), len(after))
			}
			if step := stepOf(t, pool, "LEG-1", id); step.Type != "" {
				t.Errorf("the %s holds type %q, want none", kind, step.Type)
			}
		})
	}
}

func TestAStepKeepsItsVariant(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()
	variant := StepExperiment{Experiment: "planning", Variant: "b"}
	named := func(write StepWrite, experiment StepExperiment) StepWrite {
		write.Experiment = &experiment
		return write
	}

	if started := put(t, pool, named(startOf(implementer(id), minute(0)), variant), minute(0)); started.Experiment == nil || *started.Experiment != variant {
		t.Fatalf("the start answers the variant %+v, want %+v", started.Experiment, variant)
	}
	put(t, pool, endOf(implementer(id), ResultPassed, minute(5)), minute(5))
	if step := stepOf(t, pool, "LEG-1", id); step.Experiment == nil || *step.Experiment != variant {
		t.Fatalf("after an end that names none the run holds the variant %+v, want %+v", step.Experiment, variant)
	}
	before := wholeLog(t, pool)
	again := put(t, pool, named(implementer(id), StepExperiment{Experiment: "planning", Variant: "a"}), minute(9))
	if again.Experiment == nil || *again.Experiment != variant {
		t.Fatalf("a second variant answers %+v, want the first, %+v", again.Experiment, variant)
	}
	if after := wholeLog(t, pool); len(after) != len(before) {
		t.Fatalf("a second variant appended %d tuples, want none", len(after)-len(before))
	}
	if steps := issueSteps(t, pool, "LEG-1"); len(steps) != 1 || steps[0].Experiment == nil || *steps[0].Experiment != variant {
		t.Fatalf("the read lists %+v, want the one run with the variant %+v", steps, variant)
	}

	const together = "experiment and variant are stated together or not at all"
	for _, tc := range []struct {
		name       string
		experiment StepExperiment
		refusal    string
	}{
		{"an experiment without its variant", StepExperiment{Experiment: "planning"}, together},
		{"a variant without its experiment", StepExperiment{Variant: "b"}, together},
		{"an experiment outside the name rule", StepExperiment{Experiment: "Bad", Variant: "b"}, `experiment "Bad" must match ^[a-z0-9-]{1,32}$`},
		{"a variant outside the name rule", StepExperiment{Experiment: "planning", Variant: "b:c"}, `variant "b:c" must match ^[a-z0-9-]{1,32}$`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := wholeLog(t, pool)
			_, err := tryPut(pool, named(startOf(implementer(uuid.NewString()), minute(0)), tc.experiment), minute(0))
			if !errors.Is(err, ErrStepInput) || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("the write answered %v, want %v naming %q", err, ErrStepInput, tc.refusal)
			}
			if after := wholeLog(t, pool); len(after) != len(before) {
				t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
			}
		})
	}
}

func put(t *testing.T, pool *store.Pool, write StepWrite, at time.Time) Step {
	t.Helper()
	written, err := tryPut(pool, write, at)
	if err != nil {
		t.Fatalf("write step %s: %v", write.ID, err)
	}
	return written
}

func committed[T any](pool *store.Pool, write func(ctx context.Context, tx pgx.Tx) (T, error)) (T, error) {
	ctx := context.Background()
	var none T
	tx, err := pool.Begin(ctx)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	written, err := write(ctx, tx)
	if err != nil {
		return none, err
	}
	return written, tx.Commit(ctx)
}

func tryPut(pool *store.Pool, write StepWrite, at time.Time) (Step, error) {
	return committed(pool, func(ctx context.Context, tx pgx.Tx) (Step, error) {
		step, _, err := PutStep(ctx, tx, write, daemon, at)
		return step, err
	})
}

func issueSteps(t *testing.T, pool *store.Pool, issue string) []StepRead {
	t.Helper()
	steps, err := IssueSteps(context.Background(), pool, issue)
	if err != nil {
		t.Fatalf("read the steps of %s: %v", issue, err)
	}
	return steps
}

func stepOf(t *testing.T, pool *store.Pool, issue, id string) StepRead {
	t.Helper()
	steps := issueSteps(t, pool, issue)
	index := slices.IndexFunc(steps, func(step StepRead) bool { return step.ID == id })
	if index < 0 {
		t.Fatalf("%s does not list the run %s", issue, id)
	}
	return steps[index]
}

func countNodes(t *testing.T, pool *store.Pool, id string) int {
	t.Helper()
	var nodes int
	if err := pool.QueryRow(context.Background(),
		`select count(*) from workflow_nodes where id = $1`, id).Scan(&nodes); err != nil {
		t.Fatalf("count the nodes of %s: %v", id, err)
	}
	return nodes
}

type loggedTuple struct {
	seq                                  int64
	fromKind, fromID, kind, toKind, toID string
	at                                   time.Time
	who                                  string
	sourceEvent                          int64
	asserted                             bool
}

func wholeLog(t *testing.T, pool *store.Pool) []loggedTuple {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select seq, from_kind, from_id, kind, to_kind, to_id, at, who::text, source_event, asserted
		from workflow_tuples order by seq
	`)
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	defer rows.Close()
	var log []loggedTuple
	for rows.Next() {
		var tuple loggedTuple
		if err := rows.Scan(&tuple.seq, &tuple.fromKind, &tuple.fromID, &tuple.kind, &tuple.toKind,
			&tuple.toID, &tuple.at, &tuple.who, &tuple.sourceEvent, &tuple.asserted); err != nil {
			t.Fatalf("read the log: %v", err)
		}
		log = append(log, tuple)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the log: %v", err)
	}
	return log
}

type shape struct {
	columns []string
	indexes []string
}

func tableShape(t *testing.T, pool *store.Pool, table string) shape {
	t.Helper()
	ctx := context.Background()
	prefix, _, _ := strings.Cut(table, "_")
	read := func(query string) []string {
		rows, err := pool.Query(ctx, query, table)
		if err != nil {
			t.Fatalf("read the shape of %s: %v", table, err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the shape of %s: %v", table, err)
		}
		for index, value := range values {
			values[index] = strings.ReplaceAll(value, prefix+"_", "<table>_")
		}
		return values
	}
	return shape{
		columns: read(`
			select column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '')
			from information_schema.columns
			where table_schema = 'public' and table_name = $1
			order by ordinal_position
		`),
		indexes: read(`
			select indexdef from pg_indexes
			where schemaname = 'public' and tablename = $1
			order by indexname
		`),
	}
}

// withoutWriterColumns leaves out who wrote a workflow node and for whom, which a priority node does not keep.
func withoutWriterColumns(columns []string) []string {
	return slices.DeleteFunc(columns, func(column string) bool {
		name, _, _ := strings.Cut(column, " ")
		return strings.HasPrefix(name, "writer_") || name == "recipient_project"
	})
}

func valueTuples(t *testing.T, pool *store.Pool, id, attribute string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from workflow_tuples
		where from_kind = 'step' and from_id = $1 and kind = $2 and to_kind = 'value'
	`, id, attribute).Scan(&count); err != nil {
		t.Fatalf("count the %s tuples of step %s: %v", attribute, id, err)
	}
	return count
}

func destination(returned *int) string {
	if returned == nil {
		return "none"
	}
	return strconv.Itoa(*returned)
}
