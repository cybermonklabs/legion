package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

var sha256Commit = strings.Repeat("c7", 32)

func TestAResultAtASHA256CommitIsRecordedAndRead(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	writeHead(t, rig.database, ciJobRepository, 70, sha256Commit, "open", rig.issue)

	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", sha256Commit)
	eachHeadWants(t, "the pass at the SHA-256 head", eachHeadAt(t, eachHeadRead(t, rig.handler, rig.issue, "k1", ""), sha256Commit), "yes", "")
	if at := eachHeadRead(t, rig.handler, rig.issue, "k1", sha256Commit); at.PassStands.Answer != "yes" {
		t.Fatalf("the read at the SHA-256 head answers %+v for k1, want yes", at.PassStands)
	}
	checks := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/checks?at="+sha256Commit, nil, "alice")
	if checks.Code != http.StatusOK {
		t.Fatalf("read the checks of %s at the SHA-256 commit: status=%d body=%s, want 200", rig.issue, checks.Code, checks.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestEachCommitRouteRefusesEveryOtherLength(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	for _, commit := range []string{
		strings.Repeat("a", 39), strings.Repeat("a", 41), strings.Repeat("a", 63), strings.Repeat("a", 65),
		strings.ToUpper(sha256Commit),
	} {
		if response := recordResult(t, rig.handler, rig.issue, resultBody("k1", "pass", commit, map[string]any{"role": "tester"})); response.Code != http.StatusBadRequest {
			t.Errorf("a result at %q answered %d %s, want 400", commit, response.Code, response.Body.String())
		}
		if response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results?at="+commit, nil, "alice"); response.Code != http.StatusBadRequest {
			t.Errorf("a results read at %q answered %d, want 400", commit, response.Code)
		}
		if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/deploys", deployBody("renderer", commit), "alice"); response.Code != http.StatusBadRequest {
			t.Errorf("a deploy at %q answered %d %s, want 400", commit, response.Code, response.Body.String())
		}
	}
}

func TestADeployAtASHA256CommitIsRecorded(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	recorded := postDeploy(t, handler, deployBody("renderer", sha256Commit), http.StatusCreated)
	if recorded.Commit != sha256Commit {
		t.Fatalf("the recorded deploy names %q, want %q", recorded.Commit, sha256Commit)
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/deploys?repo=acme%2Fwidgets", nil, "alice")
	read := decodeBody[struct {
		Deploys []observedDeploy `json:"deploys"`
	}](t, response)
	if response.Code != http.StatusOK || len(read.Deploys) != 1 || read.Deploys[0].Commit != sha256Commit {
		t.Fatalf("the deploys read answered %d %+v, want the one deploy at %s", response.Code, read.Deploys, sha256Commit)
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
		if got := gitHubCommitRef(ref); got != want {
			t.Errorf("gitHubCommitRef(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestARunOfASHA256RepositoryRecordsItsCommits(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			handler := newStepTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run in a SHA-256 repository at "+version)
			run := uuid.NewString()
			putStepOK(t, handler, issue, run, implementerStart(daemon))
			started := putCommitsOK(t, handler, version, issue, run, withFields(stepIdentity(daemon), map[string]any{"start_commit": sha256Commit}))
			if ptrText(started.StartCommit) != sha256Commit {
				t.Fatalf("the start commit answers %s, want start_commit %s", asJSON(t, started), sha256Commit)
			}
		})
	}
}
