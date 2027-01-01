//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var sha256Commit = strings.Repeat("c7", 32)

func TestAResultAtASHA256CommitIsRecordedAndRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, sha256Commit, "open", rig.Issue)

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", sha256Commit)
	apitest.EachHeadWants(t, "the pass at the SHA-256 head", apitest.EachHeadAt(t, apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", ""), sha256Commit), "yes", "")
	if at := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", sha256Commit); at.PassStands.Answer != "yes" {
		t.Fatalf("the read at the SHA-256 head answers %+v for k1, want yes", at.PassStands)
	}
	checks := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue+"/checks?at="+sha256Commit, nil, "alice")
	if checks.Code != http.StatusOK {
		t.Fatalf("read the checks of %s at the SHA-256 commit: status=%d body=%s, want 200", rig.Issue, checks.Code, checks.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestEachCommitRouteRefusesEveryOtherLength(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	for _, commit := range []string{
		strings.Repeat("a", 39), strings.Repeat("a", 41), strings.Repeat("a", 63), strings.Repeat("a", 65),
		strings.ToUpper(sha256Commit),
	} {
		if response := testserver.RecordResult(t, rig.Handler, rig.Issue, apitest.ResultBody("k1", "pass", commit, map[string]any{"role": "tester"})); response.Code != http.StatusBadRequest {
			t.Errorf("a result at %q answered %d %s, want 400", commit, response.Code, response.Body.String())
		}
		if response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue+"/checks?at="+commit, nil, "alice"); response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_QUERY" {
			t.Errorf("a checks read at %q answered %d %s, want 400 INVALID_QUERY", commit, response.Code, response.Body.String())
		}
		if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/deploys", apitest.DeployBody("renderer", commit), "alice"); response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "DEPLOY_INPUT" {
			t.Errorf("a deploy at %q answered %d %s, want 400 DEPLOY_INPUT", commit, response.Code, response.Body.String())
		}
	}
}

func TestADeployAtASHA256CommitIsRecorded(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	recorded := apitest.PostDeploy(t, handler, apitest.DeployBody("renderer", sha256Commit), http.StatusCreated)
	if recorded.Commit != sha256Commit {
		t.Fatalf("the recorded deploy names %q, want %q", recorded.Commit, sha256Commit)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/deploys?repo=acme%2Fwidgets", nil, "alice")
	read := apitest.DecodeBody[core.PageForTest[apitest.ObservedDeploy]](t, response)
	if response.Code != http.StatusOK || len(read.Items) != 1 || read.Items[0].Commit != sha256Commit {
		t.Fatalf("the deploys read answered %d %+v, want the one deploy at %s", response.Code, read.Items, sha256Commit)
	}
}

func TestASnippetLinkAtASHA256CommitNamesItsCommit(t *testing.T) {
	t.Parallel()
	for ref, want := range map[string]bool{
		sha256Commit:                  true,
		strings.ToUpper(sha256Commit): true,
		strings.Repeat("ab", 20):      true,
		sha256Commit[:63]:             false,
		strings.Repeat("ab", 21):      false,
		"main":                        false,
	} {
		if got := core.GitHubCommitRefForTest(ref); got != want {
			t.Errorf("gitHubCommitRef(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestARunOfASHA256RepositoryRecordsItsCommits(t *testing.T) {
	t.Parallel()
	daemon := apitest.DaemonSessionOf("LEG")
	for _, version := range apitest.CommitSetVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			handler := testserver.NewTestHandler(t)
			issue := testserver.CreateTestIssue(t, handler, "LEG", "A run in a SHA-256 repository at "+version)
			run := uuid.NewString()
			apitest.PutStepOK(t, handler, issue, run, apitest.ImplementerStart(daemon))
			started := apitest.PutCommitsOK(t, handler, version, issue, run, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": sha256Commit}))
			if apitest.PtrText(started.StartCommit) != sha256Commit {
				t.Fatalf("the start commit answers %s, want start_commit %s", apitest.AsJSON(t, started), sha256Commit)
			}
		})
	}
}
