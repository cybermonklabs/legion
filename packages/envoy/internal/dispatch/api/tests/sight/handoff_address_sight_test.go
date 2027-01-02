//go:build testhooks

package sight_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func handoffWriteAt(inBody bool, issue string, body map[string]any) (path string, sent map[string]any) {
	if !inBody {
		return "/api/v2/issues/" + issue + "/handoffs", body
	}
	sent = maps.Clone(body)
	sent["issue"] = issue
	return "/api/v2/handoffs", sent
}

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

func TestAHandoffWriteByATokenIsAnsweredAlikeAtBothAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	own := rig.Issue(t, apitest.BrokerTestProject, "An issue of the token's project", nil)
	other := rig.Issue(t, apitest.PrivateTestProject, "An issue of another project", nil)
	write := func(issue string, inBody bool) *httptest.ResponseRecorder {
		path, sent := handoffWriteAt(inBody, issue, map[string]any{"phase": "plan", "body": `{}`})
		return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, sent)
	}
	for _, issue := range []string{own, other} {
		apitest.WantStatus(t, "the token at the address of "+issue, write(issue, false), http.StatusCreated)
		apitest.WantStatus(t, "the token at /handoffs on "+issue, write(issue, true), http.StatusCreated)
	}
	rig.MakePrivate(t)
	requireOneHandoffAnswer(t, "a token writes on an issue outside its project", write(other, false), write(other, true), http.StatusForbidden, "PROJECT_SCOPE")
	if got := apitest.CountRows(t, rig.Database, "select count(*) from handoffs where issue_key = $1", other); got != 2 {
		t.Errorf("%s holds %d handoffs, want the 2 that were taken", other, got)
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
		path, sent := handoffWriteAt(inBody, issue, map[string]any{"phase": "plan", "body": `{}`, "actor": apitest.SessionActor()})
		return apitest.TokenRequest(t, rig.Handler, http.MethodPost, path, sent, token, "")
	}
	requireOneHandoffAnswer(t, "a person's own token writes on a hidden issue", write(hidden, false), write(hidden, true), http.StatusNotFound, "ISSUE_NOT_FOUND")
	missing := apitest.PrivateTestProject + "-999"
	for _, difference := range apitest.AnswerDifferences(write(hidden, true), write(missing, true), strings.NewReplacer(missing, hidden)) {
		t.Errorf("a handoff on a hidden issue %s", difference)
	}
	signedIn := func(inBody bool) *httptest.ResponseRecorder {
		path, sent := handoffWriteAt(inBody, hidden, map[string]any{"phase": "plan", "body": `{}`})
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, sent, apitest.UnlistedPerson)
	}
	requireOneHandoffAnswer(t, "a person's sign-in writes on a hidden issue", signedIn(false), signedIn(true), http.StatusForbidden, "HANDOFF_FORBIDDEN")
	if got := apitest.CountRows(t, rig.Database, "select count(*) from handoffs where issue_key = $1", hidden); got != 0 {
		t.Errorf("the refused writes stored %d handoffs, want none", got)
	}
	apitest.WantStatus(t, "the same token's write on an issue that its person sees", write(shown, true), http.StatusCreated)
}
