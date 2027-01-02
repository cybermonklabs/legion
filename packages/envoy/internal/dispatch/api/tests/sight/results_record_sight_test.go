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

func resultWriteAt(inBody bool, issue, check string) (path string, sent map[string]any) {
	sent = apitest.ResultBody(check, "pass", apitest.HeadCommit, map[string]any{"actor": apitest.SessionActor()})
	if !inBody {
		return "/api/v2/issues/" + issue + "/results", sent
	}
	sent = maps.Clone(sent)
	sent["issue"] = issue
	return "/api/v2/results", sent
}

func requireOneResultRefusal(t *testing.T, what string, old, final *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	oldCode, oldWords := testserver.RefusalOf(t, old)
	finalCode, finalWords := testserver.RefusalOf(t, final)
	if old.Code != status || oldCode != code {
		t.Errorf("%s: the issue's address answers %d %s, want %d %s", what, old.Code, old.Body.String(), status, code)
	}
	if final.Code != old.Code || finalCode != oldCode || finalWords != oldWords {
		t.Errorf("%s: /results answers %d %s, want the %d %s of the issue's address", what, final.Code, final.Body.String(), old.Code, old.Body.String())
	}
}

func TestAResultWriteByATokenIsAnsweredAlikeAtBothAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issues := map[string]string{}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		issues[project] = rig.Issue(t, project, "An issue of "+project, nil)
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issues[project], "verification.md", apitest.TwoChecks)
	}
	write := func(issue string, inBody bool) *httptest.ResponseRecorder {
		path, sent := resultWriteAt(inBody, issue, "k1")
		return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, sent)
	}
	for _, issue := range issues {
		apitest.WantStatus(t, "the token at the address of "+issue, write(issue, false), http.StatusCreated)
		apitest.WantStatus(t, "the token at /results on "+issue, write(issue, true), http.StatusCreated)
	}
	rig.MakePrivate(t)
	other := issues[apitest.PrivateTestProject]
	requireOneResultRefusal(t, "a token records on an issue outside its project", write(other, false), write(other, true), http.StatusForbidden, "PROJECT_SCOPE")
	if got := apitest.CountRows(t, rig.Database, "select count(*) from check_results where issue_key = $1", other); got != 2 {
		t.Errorf("%s holds %d results, want the 2 that were taken", other, got)
	}
}

func TestAResultWriteOnAnIssueHiddenFromItsPersonAnswersAsOnAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	shown := rig.Issue(t, apitest.BrokerTestProject, "A shown issue", nil)
	for _, issue := range []string{hidden, shown} {
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	}
	rig.MakePrivate(t)
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.UnlistedPerson, model.ScopePerson)
	write := func(issue, check string, inBody, dry bool) *httptest.ResponseRecorder {
		path, sent := resultWriteAt(inBody, issue, check)
		switch {
		case dry && inBody:
			path += "?dry_run=true"
		case dry:
			path += "/dry-run"
		}
		return apitest.TokenRequest(t, rig.Handler, http.MethodPost, path, sent, token, "")
	}
	missing := apitest.PrivateTestProject + "-999"
	for _, dry := range []bool{false, true} {
		requireOneResultRefusal(t, "a person's own token records on a hidden issue", write(hidden, "k1", false, dry), write(hidden, "k1", true, dry), http.StatusNotFound, "ISSUE_NOT_FOUND")
		for _, difference := range apitest.AnswerDifferences(write(hidden, "k1", true, dry), write(missing, "k1", true, dry), strings.NewReplacer(missing, hidden)) {
			t.Errorf("a result on a hidden issue %s", difference)
		}
		reference := func(issue string) string { return "dispatch://" + issue + "/artifact/verification-md#b-k1" }
		requireOneResultRefusal(t, "a check of a hidden issue", write(shown, reference(hidden), false, dry), write(shown, reference(hidden), true, dry), http.StatusBadRequest, "UNKNOWN_CHECK")
		for _, difference := range apitest.AnswerDifferences(write(shown, reference(hidden), true, dry), write(shown, reference(missing), true, dry), strings.NewReplacer(missing, hidden)) {
			t.Errorf("a result of a check of a hidden issue %s", difference)
		}
	}
	if got := apitest.CountRows(t, rig.Database, "select count(*) from check_results"); got != 0 {
		t.Errorf("the refused writes stored %d results, want none", got)
	}
	apitest.WantStatus(t, "the same token's write on an issue that its person sees", write(shown, "k1", true, false), http.StatusCreated)
}
