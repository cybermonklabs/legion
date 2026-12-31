//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskCutoverImportContinuesReturnedWorkAtTheImplementer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		resumed bool
	}{
		{name: "before the implementer resumed"},
		{name: "after the implementer resumed", resumed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreparedPlacementFixture(t)
			review := f.body["plan"].(map[string]any)["tasks"].([]map[string]any)[1]
			delete(review, "repository")
			delete(review, "pull_request")
			review["attests"] = []string{"i"}
			first := f.body["attempts"].([]map[string]any)[0]
			implemented := first["id"].(string)
			reviewer := f.Worker(t, "session-returning-reviewer")
			delete(f.queued, "prepared_placement")
			f.queued["inputs"] = []map[string]any{{"attempt": implemented, "attests": true}}
			f.queued["role"], f.queued["legacy_task"], f.queued["legacy_place"], f.queued["decision"] = "reviewer", "i", 2, "fail"
			f.queued["launches"] = []map[string]any{{"number": 1, "session": reviewer.Token, "retired": true, "binding_id": uuid.NewString(),
				"placement": report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.PreparedFixtureRepo}}}
			f.queued["report"] = map[string]any{"id": uuid.NewString(), "issue": f.Issue.Key, "run": f.attempt, "launch": 1,
				"session": reviewer.Token, "status": report.Applied, "verdict": "fail", "commit": apitest.PreparedFixtureI, "return_to": 1}
			resumed := ""
			if tc.resumed {
				resumed = uuid.NewString()
				first["current"] = false
				f.body["attempts"] = append(f.body["attempts"].([]map[string]any), map[string]any{
					"id": resumed, "task": "i", "team_run": f.team, "current": true, "previous_attempt": implemented,
					"role": "implementer", "legacy_task": "i", "legacy_place": 1,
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
