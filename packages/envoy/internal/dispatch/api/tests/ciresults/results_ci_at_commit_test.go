//go:build testhooks

package ciresults_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const ciAtCommitNoHead = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"

func TestAReadAtACommitAnswersACheckCIProvesAtThatCommitAlone(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESCIAT", "acme/widgets", "A check CI proves read at a commit")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	apitest.WriteHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	apitest.WriteHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", issue.Key)
	github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(81, "go-checks", "success"))
	github.Deliver(t, "acme/widgets", ciEachHeadH2, apitest.CompletedRun(82, "lint", "success"))

	atNewest := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1").CI
	want := &model.CheckCI{
		Run: "go-checks", State: model.CIStateNoResult, Case: core.CiCaseAbsentForTest,
		Detail: fmt.Sprintf("No CI run named go-checks is on %s, the head of acme/widgets#71.", ciEachHeadH2),
		Line:   "- Check c1 (before_merge): CI run go-checks has no result (absent)",
		Commit: ciEachHeadH2, Repo: "acme/widgets",
	}
	if !reflect.DeepEqual(atNewest, want) {
		t.Fatalf("the read that names no commit answers ci %+v, want the read at H2 %+v", atNewest, want)
	}
	if atH2 := apitest.CheckOf(t, checkstest.ReadResultsAt(t, handler, issue.Key, ciEachHeadH2), "c1").CI; !reflect.DeepEqual(atH2, want) {
		t.Fatalf("the read at H2 answers ci %+v, want the read at H2 %+v", atH2, want)
	}

	atH1 := apitest.CheckOf(t, checkstest.ReadResultsAt(t, handler, issue.Key, ciEachHeadH1), "c1")
	want = &model.CheckCI{
		Run: "go-checks", State: model.CIStatePass, Case: "success",
		Detail: fmt.Sprintf("CI run go-checks concluded success at %s, the head of acme/widgets#70.", ciEachHeadH1),
		Line:   fmt.Sprintf("- Check c1 (before_merge): pass at %s, from CI run go-checks. The server builds at the head.", ciEachHeadH1),
		Commit: ciEachHeadH1, Repo: "acme/widgets", Result: core.CiResultIDPrefixForTest + "81", URL: apitest.CiRunURL(81),
	}
	if !reflect.DeepEqual(atH1.CI, want) {
		t.Errorf("the read at H1 answers ci %+v, want the read at H1 %+v", atH1.CI, want)
	}
	if atH1.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("the read at H1 answers pass_stands %+v, want yes from the pass derived at H1", atH1.PassStands)
	}

	github.Deliver(t, "acme/widgets", ciAtCommitNoHead, apitest.CompletedRun(83, "go-checks", "success"))
	atNoHead := apitest.CheckOf(t, checkstest.ReadResultsAt(t, handler, issue.Key, ciAtCommitNoHead), "c1")
	want = &model.CheckCI{
		Run: "go-checks", State: model.CIStateNoResult, Case: "not_derived_at",
		Detail: fmt.Sprintf("Dispatch holds no result of this check at %s, since it derives the check only at %s, the head of acme/widgets#71 and at %s, the head of acme/widgets#70.",
			ciAtCommitNoHead, ciEachHeadH2, ciEachHeadH1),
		Line:   "- Check c1 (before_merge): CI run go-checks has no result (not_derived_at)",
		Commit: ciAtCommitNoHead,
	}
	if !reflect.DeepEqual(atNoHead.CI, want) {
		t.Errorf("the read at a commit no pull request heads answers ci %+v, want %+v", atNoHead.CI, want)
	}
	if atNoHead.PassStands.Answer == model.PassStandsYes {
		t.Fatalf("the read at a commit no pull request heads answers pass_stands %+v, want no pass standing", atNoHead.PassStands)
	}
	github.requireNoCIRead(t, "the reads at H2, at H1 and at "+ciAtCommitNoHead)
}

func TestAReadAtASHA256HeadAnswersACheckFromStoredCI(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESCI256", "acme/widgets", "A stored CI result at a SHA-256 head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	head := strings.Repeat("a7", 32)
	apitest.WriteHead(t, database, "acme/widgets", 70, head, "open", issue.Key)
	github.Deliver(t, "acme/widgets", head, apitest.CompletedRun(81, "go-checks", "success"))

	for _, path := range []string{"/api/v1/issues/" + issue.Key + "/results", "/api/v2/issues/" + issue.Key + "/checks"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?at="+head, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s at %s: status=%d body=%s", path, head, response.Code, response.Body.String())
		}
		var body apitest.IssueResults
		if strings.HasPrefix(path, "/api/v2/") {
			body.Checks = apitest.DecodeBody[core.PageForTest[displaymodel.CheckBlock]](t, response).Items
		} else {
			body = apitest.DecodeBody[apitest.IssueResults](t, response)
		}
		check := apitest.CheckOf(t, body, "c1")
		if check.CI == nil || check.CI.Commit != head || check.CI.Result != core.CiResultIDPrefixForTest+"81" ||
			check.CI.State != model.CIStatePass || check.PassStands.Answer != model.PassStandsYes {
			t.Errorf("GET %s at %s: ci=%+v pass_stands=%+v, want stored run 81 passing there", path, head, check.CI, check.PassStands)
		}
		for _, invalid := range []string{head[:63], head + "0", strings.ToUpper(head)} {
			refused := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?at="+invalid, nil, "alice")
			if refused.Code != http.StatusBadRequest {
				t.Errorf("GET %s at %s: status=%d body=%s, want 400", path, invalid, refused.Code, refused.Body.String())
			} else if code, _ := testserver.RefusalOf(t, refused); code != "INVALID_QUERY" {
				t.Errorf("GET %s at %s: code=%s, want INVALID_QUERY", path, invalid, code)
			}
		}
	}
	github.requireNoCIRead(t, "the reads at a SHA-256 head")
}

func TestAReadAtASHA256HeadAnswersItsCheckCIProves(t *testing.T) {
	t.Parallel()
	github := newLegacyEachHeadGitHub()
	handler, database, _ := resultsLegacyOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESCI256", "acme/widgets", "A check CI proves at a SHA-256 head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	apitest.WriteHead(t, database, "acme/widgets", 70, checkstest.Sha256Head, "open", issue.Key)
	github.Set("acme/widgets", checkstest.Sha256Head, apitest.CompletedRun(81, "go-checks", "success"))
	github.Deliver(t, "acme/widgets", 70, checkstest.Sha256Head)

	want := &model.CheckCI{
		Run: "go-checks", State: model.CIStatePass, Case: "success",
		Detail: fmt.Sprintf("CI run go-checks concluded success at %s, the head of acme/widgets#70.", checkstest.Sha256Head),
		Line:   fmt.Sprintf("- Check c1 (before_merge): pass at %s, from CI run go-checks. The server builds at the head.", checkstest.Sha256Head),
		Commit: checkstest.Sha256Head, Repo: "acme/widgets", Result: core.CiResultIDPrefixForTest + "81", URL: apitest.CiRunURL(81),
	}
	for _, read := range []struct {
		what  string
		check displaymodel.CheckBlock
	}{
		{"the read that names no commit", apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")},
		{"the /api/v1 read at the head", apitest.CheckOf(t, checkstest.ReadResultsAt(t, handler, issue.Key, checkstest.Sha256Head), "c1")},
		{"the /api/v2 read at the head", apitest.CheckOf(t, readChecksV2At(t, handler, issue.Key, checkstest.Sha256Head), "c1")},
	} {
		if !reflect.DeepEqual(read.check.CI, want) {
			t.Errorf("%s answers ci %+v, want %+v", read.what, read.check.CI, want)
		}
		if read.check.PassStands.Answer != model.PassStandsYes {
			t.Errorf("%s answers pass_stands %+v, want yes", read.what, read.check.PassStands)
		}
	}
}

func readChecksV2At(t *testing.T, handler http.Handler, issue, at string) apitest.IssueResults {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/checks?at="+at, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/checks?at=%s: status=%d body=%s", issue, at, response.Code, response.Body.String())
	}
	return apitest.IssueResults{Issue: issue, Checks: apitest.DecodeBody[core.PageForTest[displaymodel.CheckBlock]](t, response).Items}
}
