//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestUnnamedUnchangedWorkOffersNoMergerRetrospectiveOrTester(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	r := newOrdinaryWorkflow(t, newOrdinaryFixture(t))
	selectReviewedOrdinaryWork(t, r, false)
	work := r.start(t, "work")
	r.report(t, work, "", nil)
	reviewOrdinaryWork(t, r, r.base)
	view := r.Workflow(t)
	if extra := generatedRoleSlots(view, "work", "review"); len(extra) != 0 {
		t.Fatalf("unnamed unchanged work offered a merger, retrospective, or tester: %+v", extra)
	}
	if len(view.PullRequests) != 0 || r.main(t) != r.base {
		t.Fatalf("unnamed unchanged work acquired delivery evidence: pulls=%+v, main=%s, want %s", view.PullRequests, r.main(t), r.base)
	}
}

//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestANamedMergerWithNoChangeRunsOnceAndStartsNoRetrospective(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	for _, name := range []string{"unchanged", "qualifying_merge"} {
		t.Run(name, func(t *testing.T) {
			changed := name == "qualifying_merge"
			r := newOrdinaryWorkflow(t, newOrdinaryFixture(t))
			selectReviewedOrdinaryWork(t, r, true)
			var head string
			var pull *report.ResultPullRequest
			if changed {
				head = r.commit(t, "work")
				opened := r.observe(t, "work", apitest.SettlementPull, head, "")
				pull = &opened
			}
			work := r.start(t, "work")
			r.report(t, work, head, pull)
			reviewHead := r.base
			if changed {
				reviewHead = head
			}
			reviewOrdinaryWork(t, r, reviewHead)
			before := r.Workflow(t)
			if slot := apitest.TaskSlotIn(t, before, "m"); !slot.Ready || slot.Attempt != "" {
				t.Fatalf("the named merger was not offered exactly once for the reported work: %+v", slot)
			}
			merger := r.start(t, "m")
			if changed {
				landed := r.land(t, "work", *pull, head, merger)
				if !apitest.TaskAttemptIn(t, r.Workflow(t), work.attempt).Delivered || r.main(t) != landed {
					t.Fatalf("the qualifying merge did not deliver %s", head)
				}
			} else {
				if p := merger.place; p == nil || p.PullRequest != 0 || p.Revision != r.base {
					t.Fatalf("the unchanged merger did not launch on the base without a pull: %+v", p)
				}
				receipt := r.ReportFor(t, merger.attempt, merger.binding, merger.worker, report.Facts{Summary: "There is no merge to perform"})
				if receipt.Commit != "" || receipt.PullRequest != nil || r.main(t) != r.base {
					t.Fatalf("the unchanged merger recorded a protected write: receipt=%+v, main=%s", receipt, r.main(t))
				}
			}
			after := r.Workflow(t)
			slot := apitest.TaskSlotIn(t, after, "m")
			second := r.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", r.Daemon, report.TaskTake{
				TeamRun: r.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
			})
			var runs []workflowstore.TaskAttempt
			for _, attempt := range r.Workflow(t).Attempts {
				if attempt.Definition.Role == "merger" {
					runs = append(runs, attempt)
				}
			}
			if second.Code != http.StatusConflict || len(runs) != 1 || runs[0].ID != merger.attempt || len(runs[0].Launches) != 1 || runs[0].Report == nil {
				t.Fatalf("the named merger did not complete with one launch: second take=%d, attempts=%+v", second.Code, runs)
			}

			beforeRoles := generatedRoleSlots(before, "work", "review", "m")
			afterRoles := generatedRoleSlots(r.Workflow(t), "work", "review", "m")
			if !changed {
				if len(beforeRoles) != 0 || len(afterRoles) != 0 {
					t.Fatalf("the named merger for unchanged work offered a retrospective or tester: before=%+v, after=%+v", beforeRoles, afterRoles)
				}
				return
			}
			if len(afterRoles) != 1 || afterRoles[0].Role != "retro" || !afterRoles[0].Ready ||
				slices.ContainsFunc(beforeRoles, func(s workflowstore.TaskSlot) bool { return s.Key != afterRoles[0].Key }) {
				t.Fatalf("the qualifying merge did not offer exactly one retrospective and no tester: before=%+v, after=%+v", beforeRoles, afterRoles)
			}
			retro := r.start(t, afterRoles[0].ID)
			r.ReportFor(t, retro.attempt, retro.binding, retro.worker, report.Facts{Summary: "Reviewed the qualifying merge"})
			settled := r.Workflow(t)
			roles := generatedRoleSlots(settled, "work", "review", "m")
			if s := apitest.TaskAttemptIn(t, settled, retro.attempt); len(roles) != 1 || roles[0].Ready || len(s.Launches) != 1 || s.Report == nil {
				t.Fatalf("the qualifying merge did not retain its one completed retrospective: slots=%+v, attempt=%+v", roles, s)
			}
		})
	}
}

func selectReviewedOrdinaryWork(t *testing.T, r ordinaryWorkflow, named bool) {
	t.Helper()
	plan := `:::plan_task{#work workspace="worktree"}
Inspect the current revision and make the requested change if needed.
:::

:::plan_task{#review}
Review the reported work independently.
:::
`
	tasks := []map[string]any{
		{"id": "work", "role": "implementer"},
		{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}},
	}
	if named {
		plan += "\n:::plan_task{#m merge_of=\"work\" workspace=\"worktree\"}\nDeliver the change, if any.\n:::\n"
		tasks = append(tasks, map[string]any{"id": "m", "role": "merger", "merge_of": "work"})
	}
	r.selectPlan(t, plan, tasks...)
}

func reviewOrdinaryWork(t *testing.T, r ordinaryWorkflow, revision string) {
	t.Helper()
	review := r.start(t, "review")
	r.ReportFor(t, review.attempt, review.binding, review.worker, report.Facts{
		Summary: "Reviewed the reported work", Commit: revision, Verdict: "pass", Body: "{}",
	})
	if pass := apitest.TaskAttemptIn(t, r.Workflow(t), review.attempt); !pass.PassStands {
		t.Fatalf("the independent review did not settle: %+v", pass)
	}
}
