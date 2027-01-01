//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestTaskCutoverImportContinuesReturnedWorkAtTheImplementer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		resumed            bool
		savedReceipt       bool
		superseded         bool
		savedPull          *report.ResultPullRequest
		returnToAcceptance bool
	}{
		{name: "before the implementer resumed"},
		{name: "after the implementer resumed", resumed: true},
		{name: "with a saved receipt that omitted the return place", savedReceipt: true},
		{name: "with a saved receipt that omitted the return place on a superseded attempt", savedReceipt: true, superseded: true},
		{name: "with a saved pull that the superseded launch did not name", savedReceipt: true, superseded: true,
			savedPull: &report.ResultPullRequest{Repository: apitest.PreparedFixtureRepo, Number: 13}},
		{name: "when the tester returned work to acceptance", returnToAcceptance: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPreparedPlacementFixture(t)
			plan := f.body["plan"].(map[string]any)
			tasks := plan["tasks"].([]map[string]any)
			review := tasks[1]
			delete(review, "repository")
			delete(review, "pull_request")
			review["attests"] = []string{"i"}
			first := f.body["attempts"].([]map[string]any)[0]
			implemented := first["id"].(string)
			reviewer := f.Worker(t, "session-returning-reviewer")
			delete(f.queued, "prepared_placement")
			f.queued["inputs"] = []map[string]any{{"attempt": implemented, "attests": true}}
			f.queued["role"], f.queued["legacy_task"], f.queued["legacy_place"], f.queued["decision"] = "reviewer", "i", 2, "fail"
			binding := uuid.NewString()
			f.queued["launches"] = []map[string]any{{"number": 1, "session": reviewer.Token, "retired": true, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.PreparedFixtureRepo}}}
			convertedReport := map[string]any{"id": uuid.NewString(), "issue": f.Issue.Key, "run": f.attempt, "launch": 1,
				"session": reviewer.Token, "status": report.Applied, "verdict": "fail", "commit": apitest.PreparedFixtureI, "return_to": 1}
			f.queued["report"] = convertedReport
			var savedReceipt string
			if tc.savedReceipt {
				savedReceipt = uuid.NewString()
				handoff := uuid.NewString()
				apitest.SeedExec(t, f.Database, "keep the original reviewer launch", `
					insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					values ($1, $2::uuid, 1, 'i', 'step', 2, 1, $3, $4::uuid)`, f.Issue.Key, f.attempt, reviewer.Token, binding)
				apitest.SeedExec(t, f.Database, "keep the original reviewer handoff", `
					insert into handoffs (id, issue_key, phase, version, body, author)
					values ($1, $2, 'review', 1, '{}', jsonb_build_object('kind', 'session', 'id', $3::text))`, handoff, f.Issue.Key, reviewer.Token)
				apitest.SeedExec(t, f.Database, "keep the legacy reviewer receipt without a verdict or return place", `
					insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, handoff_id, state, result_pull_request)
					values ($1, $2, $3, 1, 'Changes requested', '', $4, '{}', $5, 'applied', $6)`,
					savedReceipt, f.Issue.Key, f.attempt, apitest.PreparedFixtureI, handoff, tc.savedPull)
				convertedReport["handoff_id"] = handoff
			}
			if tc.returnToAcceptance {
				plan["tasks"] = append(tasks, map[string]any{"id": "acceptance", "role": "acceptance", "needs": []string{"i"}, "merges": false})
				review["role"], review["type"], review["needs"] = "tester", "testing", []string{"acceptance"}
				f.queued["role"], f.queued["legacy_place"], convertedReport["return_to"] = "tester", 3, 2
			}
			resumed := ""
			if tc.resumed {
				resumed = uuid.NewString()
				first["current"] = false
				f.body["attempts"] = append(f.body["attempts"].([]map[string]any), map[string]any{
					"id": resumed, "task": "i", "team_run": f.team, "current": true, "previous_attempt": implemented,
					"role": "implementer", "legacy_task": "i", "legacy_place": 1,
				})
			}
			nextReview := ""
			if tc.superseded {
				nextReview = uuid.NewString()
				f.queued["current"] = false
				f.body["attempts"] = append(f.body["attempts"].([]map[string]any), map[string]any{
					"id": nextReview, "task": f.queued["task"], "team_run": f.team, "current": true,
					"previous_attempt": f.attempt, "role": "reviewer", "legacy_task": "i", "legacy_place": 2,
				})
			}
			f.importWorkflow(t, 1)
			read := func() workflowstore.TaskWorkflow {
				t.Helper()
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the imported workflow",
					f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			after := read()
			work := apitest.TaskSlotIn(t, after, "i")
			if tc.returnToAcceptance {
				if work.Attempt != implemented {
					t.Fatalf("the tester returned work to acceptance, but the import replaced implementer attempt %s with %s",
						implemented, work.Attempt)
				}
				return
			}
			if savedReceipt != "" {
				got := apitest.TaskAttemptIn(t, after, f.attempt)
				if got.Report == nil || got.Report.ID != savedReceipt || got.Report.ReturnTo != nil || got.Report.Verdict != "" {
					t.Fatalf("the import changed the original reviewer receipt %s without a verdict or return place: %+v", savedReceipt, got.Report)
				}
				if tc.savedPull != nil && (got.Report.PullRequest == nil || *got.Report.PullRequest != *tc.savedPull) {
					t.Fatalf("the import changed the saved pull of reviewer receipt %s: %+v", savedReceipt, got.Report.PullRequest)
				}
			}
			if tc.superseded {
				kept := apitest.TaskAttemptIn(t, after, f.attempt)
				if kept.Current || work.Attempt != implemented || apitest.TaskSlotIn(t, after, "d").Attempt != nextReview {
					t.Fatalf("settling a superseded report moved custody: earlier review %+v, implementation %+v", kept, work)
				}
				return
			}
			next := apitest.TaskAttemptIn(t, after, work.Attempt)
			if work.Attempt == implemented || next.Previous != implemented || next.Report != nil || !work.LaunchReady ||
				tc.resumed && work.Attempt != resumed {
				t.Fatalf("the import did not continue the returned work at implementer i after attempt %s: slot %+v, attempt %+v",
					implemented, work, next)
			}
			for _, slot := range after.Tasks {
				if slot.ID != "i" && (slot.Ready || slot.LaunchReady) {
					t.Fatalf("the import made task %s ready while the work returned to implementer i: %+v", slot.ID, slot)
				}
			}
			checked := apitest.TaskSlotIn(t, after, "d")
			apitest.WantStatus(t, "the reviewer that returned the work cannot be taken before implementer i reports again",
				f.Call(t, http.MethodPost, "/tasks/d/take", f.Daemon, apitest.TakeTaskBody(f.team, uuid.NewString(), checked.ReadinessRevision)),
				http.StatusConflict)
			f.Confirm(t, work.Attempt, f.team, f.Worker(t, "session-returned-implementer"))
			launched := read()
			if len(launched.Attempts) != 3 || apitest.TaskSlotIn(t, launched, "i").Attempt != work.Attempt ||
				len(apitest.TaskAttemptIn(t, launched, work.Attempt).Launches) != 1 || apitest.TaskSlotIn(t, launched, "d").Attempt != f.attempt {
				t.Fatalf("continuing the returned work started more than implementer i's attempt %s: %+v", work.Attempt, launched.Attempts)
			}
		})
	}
}
