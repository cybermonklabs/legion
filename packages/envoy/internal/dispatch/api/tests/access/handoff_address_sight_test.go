//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireOneHandoffAnswer(t *testing.T, what string, old, final *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	oldCode, oldWords := testserver.RefusalOf(t, old)
	finalCode, finalWords := testserver.RefusalOf(t, final)
	if old.Code != status || oldCode != code {
		t.Errorf("%s: the issue's address answers %d %s, want %d %s", what, old.Code, old.Body.String(), status, code)
	}
	if final.Code != old.Code || finalCode != oldCode || finalWords != oldWords {
		t.Errorf("%s: /handoffs answers %d %s, want the %d %s of the issue's address", what, final.Code, final.Body.String(), old.Code, old.Body.String())
	}
}

// A token bound to one project writes on the issues of every public project too, so the address that
// takes the issue in its body lets it do that, and no more.
func TestATokenOfOneProjectWritesAHandoffOfAnothersIssueAsAtTheIssuesAddress(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	other := rig.Issue(t, apitest.PrivateTestProject, "Another project's issue", nil)
	write := func(path string, body map[string]any) *httptest.ResponseRecorder {
		body["phase"], body["body"] = "plan", `{}`
		return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, body)
	}
	old := func() *httptest.ResponseRecorder { return write("/api/v2/issues/"+other+"/handoffs", map[string]any{}) }
	final := func() *httptest.ResponseRecorder { return write("/api/v2/handoffs", map[string]any{"issue": other}) }
	apitest.WantStatus(t, "the issue's address, on a public project's issue", old(), http.StatusCreated)
	apitest.WantStatus(t, "/handoffs, on a public project's issue", final(), http.StatusCreated)
	rig.MakePrivate(t)
	requireOneHandoffAnswer(t, "a token that names one project writes on a private project's issue", old(), final(), http.StatusForbidden, "PROJECT_SCOPE")
	if got := apitest.CountRows(t, rig.Database, "select count(*) from handoffs where issue_key = $1", other); got != 2 {
		t.Errorf("the issue holds %d handoffs, want the 2 of its public time alone", got)
	}
}

func TestAHandoffWriteOnAnIssueHiddenFromItsPersonAnswersAsOnAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	shown := rig.Issue(t, apitest.BrokerTestProject, "A shown issue", nil)
	rig.MakePrivate(t)
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.UnlistedPerson, model.ScopePerson)
	write := func(issue string, inBody bool) *httptest.ResponseRecorder {
		body := map[string]any{"phase": "plan", "body": `{}`, "actor": apitest.SessionActor()}
		path := "/api/v2/issues/" + issue + "/handoffs"
		if inBody {
			path, body["issue"] = "/api/v2/handoffs", issue
		}
		return apitest.TokenRequest(t, rig.Handler, http.MethodPost, path, body, token, "")
	}
	requireOneHandoffAnswer(t, "a person's own token writes on a hidden issue", write(hidden, false), write(hidden, true), http.StatusNotFound, "ISSUE_NOT_FOUND")
	missing := apitest.PrivateTestProject + "-999"
	for _, difference := range apitest.AnswerDifferences(write(hidden, true), write(missing, true), strings.NewReplacer(missing, hidden)) {
		t.Errorf("a handoff on a hidden issue %s", difference)
	}
	signedIn := func(path string, body map[string]any) *httptest.ResponseRecorder {
		body["phase"], body["body"] = "plan", `{}`
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, apitest.UnlistedPerson)
	}
	requireOneHandoffAnswer(t, "a person's sign-in writes on a hidden issue",
		signedIn("/api/v2/issues/"+hidden+"/handoffs", map[string]any{}), signedIn("/api/v2/handoffs", map[string]any{"issue": hidden}),
		http.StatusForbidden, "HANDOFF_FORBIDDEN")
	if got := apitest.CountRows(t, rig.Database, "select count(*) from handoffs where issue_key = $1", hidden); got != 0 {
		t.Errorf("the refused writes stored %d handoffs, want none", got)
	}
	apitest.WantStatus(t, "the same token's write on an issue that its person sees", write(shown, true), http.StatusCreated)
}
