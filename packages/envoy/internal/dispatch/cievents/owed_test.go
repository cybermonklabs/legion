package cievents

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func laneOwed(t *testing.T, pool *store.Pool, c contracts.CILaneControl, seq uint64) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	applied, err := LaneControlHandler().Apply(t.Context(), tx, controlMessage(t, c, seq))
	if err != nil {
		t.Fatalf("apply the lane control %+v: %v", c, err)
	}
	if err := MarkOwed(t.Context(), tx, []Applied{applied}); err != nil {
		t.Fatalf("mark what the lane control %+v changed: %v", c, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A lane control that applies decides whether any head reads whole: a suspension starts the lane's
// own gap of every name (GapLaneSuspended) and an activation ends it, though no fact of any head
// changes. MarkOwed then marks owed every issue that holds an open pull request, whatever its head,
// as an intake's take-over does, so the settler reads each head's record again; a repeat of the
// same control applies nothing and marks nothing.
//
// Mutant: MarkOwed reads no lane change (the issue is unmarked after the suspension; fails).
func TestALaneControlMarksEveryOpenHeadOwed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.issue("GVUP-91")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 91, $2, 'open', 'GVUP-91')`, testRepo, headSHA(91))
	suspend := contracts.CILaneControl{Op: contracts.LaneSuspend, Generation: 2, ID: "pause"}
	laneOwed(t, w.pool, suspend, 20)
	if got := w.owed("GVUP-91"); got == 0 {
		t.Fatalf("after the suspension GVUP-91 holds no mark, want its open head marked owed")
	}
	w.exec(`delete from check_states_owed`)
	laneOwed(t, w.pool, suspend, 21)
	if got := w.owed("GVUP-91"); got != 0 {
		t.Errorf("a repeat of the suspension left GVUP-91 %d marks, want none", got)
	}
	laneOwed(t, w.pool, contracts.CILaneControl{Op: contracts.LaneActivate, Generation: 3, ID: "again", Evidence: laneEvidence()}, 22)
	if got := w.owed("GVUP-91"); got == 0 {
		t.Errorf("after the activation GVUP-91 holds no mark, want its open head marked owed")
	}
}

func TestCIFinishingOnAMergedHeadWakesItsWaitingReview(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const waiting = "GVUP-91"
	const standing = "GVUP-92"
	const submittedAfterCompletion = "GVUP-93"
	h1, h2 := headSHA(91), headSHA(92)
	record := func(issue, decision string, number int, generation *int64) {
		t.Helper()
		w.issue(issue)
		w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, $2, $3, 'merged', $4)`,
			testRepo, number, h2, issue)
		w.exec(`
			with slot as (
				insert into workflow_task_slots (issue_key, task_key, task_id, attempt)
				values ($1, 'review', 'review', gen_random_uuid())
				returning issue_key, task_key, attempt
			), attempt as (
				insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
				select issue_key, attempt, task_key, 'review', gen_random_uuid(), 'GVUP', 'plan', 1, '{"role":"reviewer"}' from slot
				returning issue_key, id
			), launch as (
				insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
				select issue_key, id, 1, 'review', 'step', 1, 1, 'reviewer-session', gen_random_uuid(),
					jsonb_build_object('repository', $3::text, 'revision', $2::text, 'pull_request', $5::integer) from attempt
				returning issue_key, run_id, launch
			)
			insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, review_check_generation)
			select issue_key, run_id, launch, 'Authored pass', 'pass', $2, '{}', $4, $6 from launch`,
			issue, h2, testRepo, decision, number, generation)
	}
	record(waiting, "waiting", 91, new(int64(0)))
	record(standing, "pass", 92, new(int64(0)))
	w.exec(`delete from check_states_owed`)
	complete := func(id int64, head string, seq uint64) {
		t.Helper()
		ctx := t.Context()
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		applied, err := CheckRunHandler().Apply(ctx, tx, runDelivery(t, id, id, head, "ci-ok", at(1), at(2), seq))
		if err != nil || !applied.Changed || applied.SHA != head {
			t.Fatalf("apply completed ci-ok at %s: %+v, %v", head, applied, err)
		}
		if err := MarkOwed(ctx, tx, []Applied{applied}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requireDue := func(issue string, want bool) {
		t.Helper()
		var due bool
		if err := w.pool.QueryRow(t.Context(), `select exists (
			select 1 from workflow_review_checks_owed where issue_key = $1
		)`, issue).Scan(&due); err != nil || due != want {
			t.Fatalf("after discarding ordinary marks, exact-head review of %s is due=%t, want %t (%v)", issue, due, want, err)
		}
	}
	complete(901, h1, 20)
	requireDue(waiting, false)
	complete(902, h2, 21)
	w.exec(`delete from check_states_owed`)
	requireDue(waiting, true)
	requireDue(standing, false)
	record(submittedAfterCompletion, "waiting", 93, nil)
	w.exec(`delete from check_states_owed`)
	requireDue(submittedAfterCompletion, true)
	w.exec(`update workflow_run_reports r set review_check_generation = owed.generation
		from workflow_review_checks_owed owed where r.id = owed.receipt`)
	requireDue(waiting, false)
	requireDue(submittedAfterCompletion, false)
}
