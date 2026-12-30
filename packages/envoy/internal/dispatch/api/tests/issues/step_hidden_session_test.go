//go:build testhooks

package issues_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAStepsAnswersNameNoHiddenSession(t *testing.T) {
	t.Parallel()
	const project, daemon, reason = apitest.BrokerTestProject, "a-daemon-token-of-the-public-project", "The plan fit the work."
	rig := newShownRosterRig(t)
	rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
	issue := rig.Issue(t, project, "An issue with a retro", nil)
	step := "/api/v2/issues/" + issue + "/steps/" + uuid.NewString()
	write := func(part string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := apitest.RetroIdentity(apitest.DaemonSessionOf(project), 1)
		maps.Copy(body, fields)
		response := rig.Send(t, daemon, http.MethodPut, step+part, body)
		apitest.RequireTaken(t, "write "+part+" of the retro", response, http.StatusOK)
		return response
	}
	session := func(answer *httptest.ResponseRecorder) string {
		return apitest.DecodeBody[model.StepRecord](t, answer).Session
	}
	rating := map[string]any{"rating": 4, "rating_reason": reason}
	if held := session(write("", map[string]any{"session": hiddenHolder, "started_at": apitest.StepStart, "ended_at": apitest.At(1), "result": "passed"})); held != hiddenHolder {
		t.Fatalf("the retro holds the session %q, want %q", held, hiddenHolder)
	}
	if held := session(write("/rating", rating)); held != hiddenHolder {
		t.Fatalf("while every project is public the rating answers the session %q, want %q", held, hiddenHolder)
	}
	rig.MakePrivate(t)

	for what, answer := range map[string]string{
		"the same rating sent again":      write("/rating", rating).Body.String(),
		"a write that changes the record": write("/experiment", map[string]any{"experiment": "plan-form", "variant": "short"}).Body.String(),
	} {
		if strings.Contains(answer, hiddenHolder) || !strings.Contains(answer, reason) {
			t.Errorf("%s answers the daemon %s, want the rated record without its hidden session", what, answer)
		}
	}
	if own := session(write("", map[string]any{"session": hiddenHolder})); own != hiddenHolder {
		t.Errorf("the daemon sent the session %s, and its answer holds %q", hiddenHolder, own)
	}
	for _, path := range []string{
		"/api/v1/issues/" + issue + "/steps", "/api/v2/issues/" + issue + "/steps",
		"/api/v2/issues?include=steps&project=" + project, "/api/v2/projects/" + project + "/issues?include=steps",
	} {
		if body := rig.read(t, path, apitest.BrokerTestPerson); !strings.Contains(body, hiddenHolder) {
			t.Errorf("a member of %s reads %s without the session: %s", apitest.PrivateTestProject, path, body)
		}
		for _, login := range []string{fullOutsider, limitedOutsider} {
			if body := rig.read(t, path, login); strings.Contains(body, hiddenHolder) || !strings.Contains(body, reason) {
				t.Errorf("%s reads %s as %s, want the rated record without its hidden session", login, path, body)
			}
		}
	}
}
