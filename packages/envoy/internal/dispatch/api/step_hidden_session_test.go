package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAStepWriteNamesNoHiddenSession: a daemon that does not see the project of the session that did a retro rates it.
// Each answer to a write holds the whole stored record, so once that project is private none names the session, as in the
// list of the steps. A session that the request itself sends stays in its answer.
func TestAStepWriteNamesNoHiddenSession(t *testing.T) {
	t.Parallel()
	const project, stored = brokerTestProject, "retro-of-the-private-project"
	rig := newControllerAPIRig(t, testServerOptions{})
	requireTaken(t, "create project "+privateTestProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": privateTestProject, "name": privateTestProject}), http.StatusCreated)
	seedExec(t, rig.database, "a session of "+privateTestProject, `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $3)`, stored, privateTestProject, brokerTestPerson)
	endSessionFill(t, rig.database)
	issue := rig.issue(t, project, "An issue with a retro", nil).Key
	steps := "/api/v2/issues/" + issue + "/steps"
	step := steps + "/" + uuid.NewString()
	write := func(part, key string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := retroIdentity(daemonSessionOf(project), 1)
		maps.Copy(body, fields)
		request := rig.caller.presenting(t, http.MethodPut, step+part, "daemon-"+project, body)
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		response := rig.serve(request)
		requireTaken(t, "write "+part+" of the retro", response, http.StatusOK)
		return response
	}
	session := func(answer *httptest.ResponseRecorder) string { return decodeBody[model.StepRecord](t, answer).Session }
	rating := map[string]any{"rating": 4, "rating_reason": "The plan fit the work."}
	const kept = "a-kept-rating"
	if held := session(write("", "", map[string]any{"session": stored, "started_at": stepStart, "ended_at": stepEnd, "result": "passed"})); held != stored {
		t.Fatalf("the retro holds the session %q, want %q", held, stored)
	}
	if held := session(write("/rating", kept, rating)); held != stored {
		t.Fatalf("while every project is public the rating answers the session %q, want %q", held, stored)
	}

	(&privateProjectRig{brokerTokenRig: rig.brokerTokenRig}).makePrivate(t)
	repeat := write("/rating", kept, rating)
	if !replayed(repeat) {
		t.Fatalf("the repeat ran again: %s", repeat.Body)
	}
	for what, answer := range map[string]*httptest.ResponseRecorder{
		"the list of the steps":           rig.send(t, "daemon-"+project, http.MethodGet, steps, nil),
		"the repeat of the kept rating":   repeat,
		"the same rating sent again":      write("/rating", "", rating),
		"a write that changes the record": write("/experiment", "", map[string]any{"experiment": "plan-form", "variant": "short"}),
	} {
		requireTaken(t, what, answer, http.StatusOK)
		if strings.Contains(answer.Body.String(), stored) {
			t.Errorf("%s names the hidden session: %s", what, answer.Body)
		}
		if !strings.Contains(answer.Body.String(), "The plan fit the work.") {
			t.Errorf("%s does not hold the rated record: %s", what, answer.Body)
		}
	}
	if own := session(write("", "", map[string]any{"session": stored})); own != stored {
		t.Errorf("the daemon sent the session %s, and its answer holds %q", stored, own)
	}
	if member := rig.asPerson(t, http.MethodGet, steps, nil); !strings.Contains(member.Body.String(), stored) {
		t.Errorf("a member of %s reads the steps without the session: %s", privateTestProject, member.Body)
	}
}
