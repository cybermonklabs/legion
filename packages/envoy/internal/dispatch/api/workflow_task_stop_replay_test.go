package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestTaskStopReplaySettlesEndAlreadyStoredByOldDispatch(t *testing.T) {
	for _, replayKind := range []string{"close-replay", "execution-replay"} {
		t.Run(replayKind, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.take(t, "work", team)
			binding := rig.confirm(t, attempt, team, rig.worker(t, "session-stop-rolling"))
			const stopPath = "/tasks/work/release/stop"
			stop := report.TaskCloseInput{TeamRun: team, Attempt: attempt}
			closed := decodeBody[report.TaskRelease](t, wantStatus(t, "stop the live launch using new Dispatch",
				rig.call(t, http.MethodPost, stopPath, rig.daemon, stop), http.StatusOK))
			at := time.Now().UTC().Truncate(time.Microsecond)
			tag, err := rig.database.Pool.Exec(t.Context(), `update workflow_run_launches set ended_at = $5
				where issue_key = $1 and run_id = $2::uuid and launch = $3 and binding_id = $4::uuid`,
				rig.issue.Key, attempt, 1, binding, at)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("simulate the old server's authenticated execution write: %s, %v", tag, err)
			}
			before := *readDependencyWorkflow(t, rig).TaskWorkflow
			launch := directStopTestLaunch(t, before, attempt)
			if launch.Retired || launch.EndResult != "" || launch.EndedAt == nil || !launch.EndedAt.Equal(at) {
				t.Fatalf("mixed-version premise did not retain only the exact end: %+v", launch)
			}
			replay := func() {
				t.Helper()
				if replayKind == "close-replay" {
					ack := decodeBody[report.TaskRelease](t, wantStatus(t, "replay direct stop on new Dispatch",
						rig.call(t, http.MethodPost, stopPath, rig.daemon, stop), http.StatusOK))
					if ack.ReleaseID != closed.ReleaseID || ack.ClosedAt == nil || closed.ClosedAt == nil ||
						!ack.ClosedAt.Equal(*closed.ClosedAt) || len(ack.Launches) != 0 {
						t.Fatalf("stop replay changed the close or retained work: before %+v, replay %+v", closed, ack)
					}
					return
				}
				wantStatus(t, "replay the exact end on new Dispatch",
					rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1/execution", rig.daemon,
						report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &at}), http.StatusOK)
			}
			replay()
			after := *readDependencyWorkflow(t, rig).TaskWorkflow
			launch = directStopTestLaunch(t, after, attempt)
			if !launch.Retired || launch.EndResult != "stopped" || launch.EndedAt == nil || !launch.EndedAt.Equal(at) || after.Revision <= before.Revision {
				t.Fatalf("replay did not settle the stored end and advance revision: launch %+v, revision %d to %d", launch, before.Revision, after.Revision)
			}
			if slot := taskSlotIn(t, after, "work"); slot.Attempt != attempt || slot.ClosedAt == nil || slot.ReleaseID != closed.ReleaseID || len(after.Attempts) != 1 {
				t.Fatalf("replay changed the held attempt: slot %+v, %d attempts", slot, len(after.Attempts))
			}
			replay()
			if got := readDependencyWorkflow(t, rig).Revision; got != after.Revision {
				t.Fatalf("settled replay advanced the revision from %d to %d", after.Revision, got)
			}
		})
	}
}
