package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestTaskConfirmationRetriesAtALaterReadyRevisionWithoutTakingAgain(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	originalBase := strings.Repeat("b", 40)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, repo, originalBase); err != nil {
		t.Fatal(err)
	}
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	initial := rig.launchRevision(t, attempt)
	worker := rig.worker(t, "session-0123456789abcdef")
	binding := uuid.NewString()
	confirm := func(team string, revision int64, status int, operation string) *report.Confirmation {
		t.Helper()
		response := wantStatus(t, operation, rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": revision,
			"repository": repo, "revision": taskWorkflowHead,
		}), status)
		if status != http.StatusOK {
			return nil
		}
		confirmation := decodeBody[report.Confirmation](t, response)
		return &confirmation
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
	launch := confirm(team, current, http.StatusOK, "confirm the original grant on the later revision")
	if launch.ReviewBase != originalBase {
		t.Fatalf("the initial confirmation carried review base %q, want %q", launch.ReviewBase, originalBase)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update merge_window_repositories set base_sha = $2 where repo = $1`, repo, strings.Repeat("c", 40)); err != nil {
		t.Fatal(err)
	}
	retried := confirm(team, current, http.StatusOK, "confirm the same launch after the repository base moved")
	if retried.ReviewBase != originalBase {
		t.Fatalf("the retry replaced the original review base %q with %q", originalBase, retried.ReviewBase)
	}
	confirmed := rig.snapshot(t)
	if len(confirmed.Attempts) != 1 || confirmed.Attempts[0].ID != attempt {
		t.Fatalf("confirmation created another attempt: %+v", confirmed.Attempts)
	}
	launches := confirmed.Attempts[0].Launches
	if len(launches) != 1 || launches[0].Number != 1 || launches[0].Session != worker.Token {
		t.Fatalf("want one confirmed launch of the original grant for %s, got %+v", worker.Token, launches)
	}
}
