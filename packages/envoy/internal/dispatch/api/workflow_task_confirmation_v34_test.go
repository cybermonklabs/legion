package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestTaskConfirmationRetriesAtALaterReadyRevisionWithoutTakingAgain(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	initial := rig.launchRevision(t, attempt)
	worker := rig.worker(t, "session-0123456789abcdef")
	binding := uuid.NewString()
	confirm := func(team string, revision int64, status int, operation string) {
		t.Helper()
		wantStatus(t, operation, rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": revision,
		}), status)
	}

	wantStatus(t, "select a revised plan with the same work", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": true}},
	}), http.StatusOK)
	confirm(team, initial, http.StatusConflict, "refuse a pre-edit confirmation")
	after := rig.snapshot(t)
	if len(after.Tasks) != 1 || after.Tasks[0].Attempt != attempt || after.Tasks[0].TeamRun != team || after.Tasks[0].ReadinessRevision <= initial {
		t.Fatalf("refused confirmation changed the grant or lacked a new readiness revision: %+v", after.Tasks)
	}
	if slot := after.Tasks[0]; slot.Ready || slot.LaunchReady == nil || !*slot.LaunchReady {
		t.Fatalf("later snapshot must show the held grant ready to launch without making it available to take: %+v", slot)
	}
	if len(after.Attempts) != 1 || after.Attempts[0].ID != attempt || len(after.Attempts[0].Launches) != 0 {
		t.Fatalf("refused confirmation recorded a launch or changed the attempt: %+v", after.Attempts)
	}
	current := after.Tasks[0].ReadinessRevision
	confirm(uuid.NewString(), current, http.StatusConflict, "refuse a different team at the current revision")
	confirm(team, current, http.StatusOK, "confirm the original grant on the later revision")
	confirmed := rig.snapshot(t)
	if len(confirmed.Attempts) != 1 || confirmed.Attempts[0].ID != attempt {
		t.Fatalf("confirmation created another attempt: %+v", confirmed.Attempts)
	}
	launches := confirmed.Attempts[0].Launches
	if len(launches) != 1 || launches[0].Number != 1 || launches[0].Session != worker.Token {
		t.Fatalf("want one confirmed launch of the original grant for %s, got %+v", worker.Token, launches)
	}
}
