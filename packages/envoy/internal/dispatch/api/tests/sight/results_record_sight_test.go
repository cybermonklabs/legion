//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func resultWriteAt(inBody bool, issue, check string) (path string, sent map[string]any) {
	sent = apitest.ResultBody(check, "pass", apitest.HeadCommit, map[string]any{"actor": apitest.SessionActor()})
	if !inBody {
		return "/api/v2/issues/" + issue + "/results", sent
	}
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

func requireAnswerNotKept(t *testing.T, what string, again *httptest.ResponseRecorder, status int, without ...string) {
	t.Helper()
	if code, _ := testserver.RefusalOf(t, again); again.Code != status || code != contracts.IdempotencyAnswerNotKept || !apitest.Replayed(again) {
		t.Errorf("%s repeats: %d %s, want %d %s", what, again.Code, again.Body, status, contracts.IdempotencyAnswerNotKept)
	}
	for _, words := range without {
		if strings.Contains(again.Body.String(), words) {
			t.Errorf("%s repeats, and the answer holds %q: %s", what, words, again.Body)
		}
	}
}

func TestTheRepeatOfAResultIsForWhoSeesTheIssueOfItsCheck(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	parent := rig.Issue(t, apitest.PrivateTestProject, "Holds the checks", nil)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.TwoChecks)
	own := rig.Issue(t, apitest.BrokerTestProject, "Records on a check of its parent", map[string]any{"parent": parent})
	write := func(inBody bool, login, check, verdict, key string) *httptest.ResponseRecorder {
		path, sent := resultWriteAt(inBody, own, check)
		delete(sent, "actor")
		sent["verdict"] = verdict
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, sent, login, key)
	}
	type repeat struct {
		inBody                      bool
		login, recorded, refused    string
		firstRecorded, firstRefusal string
	}
	var repeats []repeat
	for _, inBody := range []bool{false, true} {
		for _, login := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson} {
			sent := repeat{inBody: inBody, login: login, recorded: uuid.NewString(), refused: uuid.NewString()}
			sent.firstRecorded = apitest.WantStatus(t, login+" records", write(inBody, login, "k1", "pass", sent.recorded), http.StatusCreated).Body.String()
			sent.firstRefusal = apitest.WantStatus(t, login+" is refused", write(inBody, login, "k1", "maybe", sent.refused), http.StatusBadRequest).Body.String()
			repeats = append(repeats, sent)
		}
	}
	rig.MakePrivate(t)
	for _, sent := range repeats {
		recorded, refused := write(sent.inBody, sent.login, "k1", "pass", sent.recorded), write(sent.inBody, sent.login, "k1", "maybe", sent.refused)
		what := map[bool]string{true: "/results", false: "the issue's address"}[sent.inBody] + ", " + sent.login
		if sent.login == apitest.UnlistedPerson {
			requireAnswerNotKept(t, what+", the result", recorded, http.StatusCreated, parent)
			requireAnswerNotKept(t, what+", the refusal", refused, http.StatusBadRequest, parent)
			continue
		}
		if !apitest.Replayed(recorded) || recorded.Body.String() != sent.firstRecorded || !apitest.Replayed(refused) || refused.Body.String() != sent.firstRefusal {
			t.Errorf("%s repeats: %s and %s, want the first answers %s and %s", what, recorded.Body, refused.Body, sent.firstRecorded, sent.firstRefusal)
		}
	}
	dry := func(login, check string) *httptest.ResponseRecorder {
		_, sent := resultWriteAt(true, own, check)
		delete(sent, "actor")
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/results?dry_run=true", sent, login, uuid.NewString())
	}
	apitest.WantStatus(t, "the dry run of who sees the check", dry(apitest.BrokerTestPerson, "k1"), http.StatusOK)
	apitest.RequireRefused(t, dry(apitest.UnlistedPerson, "k1"), http.StatusBadRequest, "UNKNOWN_CHECK")
	for _, difference := range apitest.AnswerDifferences(dry(apitest.UnlistedPerson, "k1"), dry(apitest.UnlistedPerson, "k9"), strings.NewReplacer("k9", "k1")) {
		t.Errorf("the dry run of a check on a hidden issue %s", difference)
	}
}

func TestTheRepeatOfACarriedPassIsForWhoSeesThePassThatItRepeats(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	results.record(t, results.child, "hidden", hiddenResultRun)
	apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	results.HiddenNoLonger(t)
	carry, first := map[string]func() *httptest.ResponseRecorder{}, map[string]string{}
	for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
		key := uuid.NewString()
		carry[reader] = func() *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, results.Rig.Handler, http.MethodPost, "/api/v2/results", map[string]any{
				"issue": results.parent, "check": "hidden", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "The push changes a comment alone.",
			}, reader, key)
		}
		first[reader] = apitest.WantStatus(t, reader+" carries the pass", carry[reader](), http.StatusCreated).Body.String()
		if !strings.Contains(first[reader], hiddenResultRun) {
			t.Fatalf("the carry by %s answers %s, want the run of the pass that it repeats", reader, first[reader])
		}
	}
	apitest.SeedExec(t, results.Rig.Database, "make HIDDEN private again", `update projects set visibility = 'private' where key = $1`, apitest.SightHidden)
	if member := carry[apitest.SightControl](); !apitest.Replayed(member) || member.Body.String() != first[apitest.SightControl] {
		t.Errorf("a member of HIDDEN repeats: %d %s, want the first answer %s", member.Code, member.Body, first[apitest.SightControl])
	}
	requireAnswerNotKept(t, "an outsider", carry[apitest.SightOutsider](), http.StatusCreated, hiddenResultRun)
}
