//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// v-merge: the plan names merge task m for b's work. While m waits, only the implementer that
// names b starts, on b's reported revision. The implementer that names m starts once, on m's
// protected delivery, and replays of that delivery start nothing more. Exchanging only the two
// dependencies exchanges which implementer starts at which point.
func TestAMergeTaskHoldsOnlyTheImplementerThatNamesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, onReport, onDelivery string
	}{
		{name: "c needs m and f needs b", onReport: "f", onDelivery: "c"},
		{name: "f needs m and c needs b", onReport: "c", onDelivery: "f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const mergePull = apitest.SettlementPull + 1
			landed := strings.Repeat("d", 40)
			rig := testserver.NewTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			rig.ServeTaskPullIdentity(apitest.SettlementRepo, mergePull)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			rig.SetPlan(t,
				map[string]any{"id": "b", "role": "implementer"},
				map[string]any{"id": "m", "role": "joiner", "needs": []string{"b"}, "merges": true},
				map[string]any{"id": tc.onDelivery, "role": "implementer", "needs": []string{"m"}},
				map[string]any{"id": tc.onReport, "role": "implementer", "needs": []string{"b"}})
			apitest.SeedExec(t, f.Database, "record the protected default branch", storetest.WindowSeed(`
				insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`), apitest.SettlementRepo, strings.Repeat("b", 40))

			b := f.Take(t, "b", f.Team)
			producer := f.Worker(t, "session-merge-task-producer")
			f.ReportFor(t, b, f.Confirm(t, b, f.Team, producer), producer,
				report.Facts{Summary: "Produced the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})

			held := func(label string) {
				t.Helper()
				slot := apitest.TaskSlotIn(t, f.Workflow(t), tc.onDelivery)
				if slot.Ready || slot.Attempt != "" || slot.ReadinessRevision <= 0 {
					t.Fatalf("%s: %s, which names the merge task, is not waiting: %+v", label, tc.onDelivery, slot)
				}
				apitest.WantStatus(t, label+": refuse a take of "+tc.onDelivery,
					f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon,
						apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
			}
			if slot := apitest.TaskSlotIn(t, f.Workflow(t), tc.onReport); !slot.Ready {
				t.Fatalf("%s, which names b, did not become ready on b's report: %+v", tc.onReport, slot)
			}
			held("after b's report")
			early := f.Take(t, tc.onReport, f.Team)
			if row := apitest.TaskAttemptIn(t, f.Workflow(t), early); !slices.Equal(row.Inputs, []workflowstore.AttemptInput{{Attempt: b}}) {
				t.Fatalf("%s did not start on b's reported revision: %+v", tc.onReport, row.Inputs)
			}

			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, mergePull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, mergePull)
			apitest.SeedExec(t, f.Database, "attribute the merge task's pull request", `update pull_request_heads
				set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, mergePull)
			m := f.Take(t, "m", f.Team)
			joiner := f.Worker(t, "session-merge-task-joiner")
			binding := uuid.NewString()
			apitest.WantStatus(t, "confirm the merge task on its own pull request", f.Call(t, http.MethodPut,
				"/runs/"+m+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": joiner.Token, "binding_id": binding, "agent_key": joiner.Token,
					"repository": apitest.SettlementRepo, "pull_request": mergePull, "revision": apitest.TaskWorkflowHead,
					"readiness_revision": f.LaunchRevision(t, m),
				}), http.StatusOK)
			f.ReportFor(t, m, binding, joiner, report.Facts{
				Summary: "Joined b's work", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: mergePull},
			})
			held("after the merge task's report")

			deliver := func() {
				t.Helper()
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, mergePull, apitest.TaskWorkflowHead, f.Issue.Key, "main", landed)
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, mergePull)
			}
			deliver()
			delivered := f.Workflow(t)
			if !apitest.TaskAttemptIn(t, delivered, m).Delivered {
				t.Fatalf("UNKNOWN: the merge task's protected merge was not recorded as its delivery: %+v", apitest.TaskAttemptIn(t, delivered, m))
			}
			if slot := apitest.TaskSlotIn(t, delivered, tc.onDelivery); !slot.Ready {
				t.Fatalf("%s did not become ready on m's protected delivery: %+v", tc.onDelivery, slot)
			}
			late := f.Take(t, tc.onDelivery, f.Team)
			if row := apitest.TaskAttemptIn(t, f.Workflow(t), late); !slices.Equal(row.Inputs, []workflowstore.AttemptInput{{Attempt: m}}) {
				t.Fatalf("%s did not start on m's delivery: %+v", tc.onDelivery, row.Inputs)
			}

			for _, label := range []string{"the first replay of the delivery", "the second replay of the delivery"} {
				deliver()
				w := f.Workflow(t)
				for task, attempt := range map[string]string{tc.onReport: early, tc.onDelivery: late} {
					slot := apitest.TaskSlotIn(t, w, task)
					if slot.Ready || slot.Attempt != attempt {
						t.Fatalf("%s made %s ready again or replaced its attempt %s: %+v", label, task, attempt, slot)
					}
					if n := len(slices.DeleteFunc(slices.Clone(w.Attempts), func(a workflowstore.TaskAttempt) bool { return a.TaskKey != slot.Key })); n != 1 {
						t.Fatalf("%s left %d attempts of %s, want the one start", label, n, task)
					}
					apitest.WantStatus(t, label+": refuse a second take of "+task,
						f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon,
							apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
				}
			}
		})
	}
}
