package workflowstore

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestJoinedReviewUsesOnlyTheRetiredComponentReceipt(t *testing.T) {
	const (
		issue        = "LEG-1"
		repo         = "example-org/source"
		pull         = 70
		body         = `{"finding":"Review the cancellation path."}`
		component    = "1111111111111111111111111111111111111111"
		joined       = "2222222222222222222222222222222222222222"
		base         = "3333333333333333333333333333333333333333"
		priorWorker  = "session-preceding-reviewer"
		priorReceipt = "20000000-0000-4000-8000-000000000002"
		olderReceipt = "20000000-0000-4000-8000-000000000001"
		otherReceipt = "20000000-0000-4000-8000-000000000003"
	)
	for _, tc := range []struct {
		name, commit      string
		decision          report.TaskDecision
		first, wrongProof bool
		noWorker, noPull  bool
		wantReceipt       bool
	}{
		{name: "exact receipt", commit: component, decision: report.TaskWaiting, wantReceipt: true},
		{name: "proof names an earlier launch at the same revision", commit: component, decision: report.TaskWaiting, wrongProof: true, wantReceipt: true},
		{name: "comparison unavailable on older worker", commit: component, decision: report.TaskWaiting, noWorker: true, wantReceipt: true},
		{name: "joined checkout without a pull request", commit: component, decision: report.TaskWaiting, noPull: true, wantReceipt: true},
		{name: "only other workers reported"},
		{name: "late historical report", commit: component},
		{name: "receipt names another revision", commit: base, decision: report.TaskWaiting},
		{name: "first review", first: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := storetest.Open(t).Pool
			seedIssues(t, pool, "LEG", seededIssue{issue, "in_progress", nil})
			task := PlanTask{ID: "review", Role: "reviewer"}
			plan := putPlan(t, pool, qualifiedNeedPlan(issue, 1, task), minute(0))
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				return SyncTaskPlan(ctx, tx, issue, nil, &plan, nil)
			}); err != nil {
				t.Fatal(err)
			}
			task = plan.Tasks[0]
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			run, other := uuid.NewString(), uuid.NewString()
			for _, id := range []string{run, other} {
				exec(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
					values ($1, $2, $3, $4, gen_random_uuid(), 'LEG', $5, 1, $6)`, issue, id, task.TaskKey(), task.ID, plan.ID, task)
			}
			exec(`update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2`, issue, task.TaskKey(), run)
			componentPlace := report.Placement{Workspace: "worktree", PlaceKey: issue + "/" + task.TaskKey(), Repository: repo, Revision: component}
			seedLaunch := func(run string, number int64, session string) {
				t.Helper()
				exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement, retired)
					values ($1, $2::uuid, $3, $2::uuid::text, 'task', 0, 1, $4, gen_random_uuid(), $5, true)`, issue, run, number, session, componentPlace)
			}
			seedReceipt := func(id, run string, launch int64, commit string, decision report.TaskDecision, handoff string) {
				t.Helper()
				exec(`insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, task_decision, handoff_id)
					values ($1, $2, $3, $4, 'Reviewed the component', 'pass', $5, '{}', 'historical', nullif($6, ''), nullif($7, '')::uuid)`, id, issue, run, launch, commit, decision, handoff)
			}
			seedLaunch(other, 2, "session-other-reviewer")
			seedReceipt(otherReceipt, other, 2, component, report.TaskWaiting, "")
			next := int64(1)
			if !tc.first {
				seedLaunch(run, 1, "session-earlier-reviewer")
				seedReceipt(olderReceipt, run, 1, component, report.TaskWaiting, "")
				seedLaunch(run, 2, priorWorker)
				if tc.commit != "" {
					handoff := uuid.NewString()
					exec(`insert into handoffs (id, issue_key, phase, version, body, author)
						values ($1, $2, 'review', 1, $3, $4)`, handoff, issue, body, `{"kind":"session","id":"session-preceding-reviewer"}`)
					seedReceipt(priorReceipt, run, 2, tc.commit, tc.decision, handoff)
				}
				next = 3
			}
			joinPlace := componentPlace
			joinPlace.Revision, joinPlace.PullRequest, joinPlace.RepositoryID, joinPlace.PullID = joined, pull, 101, 201
			if tc.noPull {
				joinPlace.PullRequest, joinPlace.RepositoryID, joinPlace.PullID = 0, 0, 0
			}
			evidence := &report.ReviewComparison{Repository: repo, RepositoryID: 101, PullRequest: pull,
				Head: joined, Base: base, MergeBase: base, State: report.ReviewComparisonProved,
				PreviousReceipt: priorReceipt, Previous: component, PreviousAncestor: new(true)}
			if tc.wrongProof {
				evidence.PreviousReceipt = olderReceipt
			}
			launch := RunLaunch{Run: run, Number: next, Placement: &joinPlace, BindingID: uuid.NewString(), Session: "session-joined-reviewer"}
			confirm := func() report.Confirmation {
				t.Helper()
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				w, err := ReadTaskWorkflow(ctx, tx, issue)
				if err != nil {
					t.Fatal(err)
				}
				w.PullRequests = []TaskPull{{Repository: repo, HeadRepository: repo, Number: pull, Head: joined, BaseCommit: base, State: "open"}}
				a := w.Attempt(run)
				if a == nil || a.Report != nil {
					t.Fatalf("expected an attempt without a standing report, got %+v", a)
				}
				turn, err := w.LaunchTurn(ctx, tx, a, next)
				if err != nil {
					t.Fatal(err)
				}
				got, err := w.ConfirmTaskLaunch(ctx, tx, a, launch, turn, evidence, !tc.noWorker)
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				return got
			}
			check := func(got report.Confirmation) {
				t.Helper()
				if tc.wantReceipt {
					r := got.PrecedingReview
					if r == nil || !r.ForLaunch(issue, run, 2, priorWorker) || r.ID != priorReceipt || r.Commit != component || r.Body != body || r.Status != report.Historical {
						t.Errorf("preceding report = %+v, want historical receipt %s from launch 2 by %s at %s", r, priorReceipt, priorWorker, component)
					}
				}
				if tc.noPull {
					if got.ReviewComparison != nil || got.ReviewBase != "" {
						t.Fatalf("worktree-only review used a pull comparison: %+v", got)
					}
					return
				}
				if tc.noWorker {
					if got.ReviewComparison != nil || got.ReviewBase != base {
						t.Fatalf("legacy full review base = %q with comparison %+v, want %s without comparison", got.ReviewBase, got.ReviewComparison, base)
					}
					return
				}
				comparison := got.ReviewComparison
				if comparison == nil || comparison.Head != joined || comparison.Base != base {
					t.Fatalf("joined comparison = %+v", comparison)
				}
				if !tc.wantReceipt {
					if got.PrecedingReview != nil || comparison.PreviousReceipt != "" || comparison.Previous != "" || comparison.PreviousAncestor != nil {
						t.Fatalf("comparison borrowed another review: %+v, receipt: %+v", comparison, got.PrecedingReview)
					}
					return
				}
				if comparison.PreviousReceipt != priorReceipt || comparison.Previous != component {
					t.Fatalf("preceding receipt/revision = %q/%q, want %q/%q", comparison.PreviousReceipt, comparison.Previous, priorReceipt, component)
				}
				if tc.wrongProof {
					if comparison.State != report.ReviewComparisonUnavailable || comparison.PreviousAncestor != nil {
						t.Fatalf("accepted incremental proof from an earlier launch: %+v", comparison)
					}
				} else if !comparison.ProvesFull() || comparison.PreviousAncestor == nil || !*comparison.PreviousAncestor {
					t.Fatalf("exact predecessor did not retain its incremental proof: %+v", comparison)
				}
			}
			check(confirm())
			check(confirm())
		})
	}
}
