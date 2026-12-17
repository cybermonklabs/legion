// sha256_commits_test.go holds the routes that take a commit to a commit of a SHA-256 repository,
// which GitHub names in 64 lowercase hex digits where a SHA-1 repository's commit is 40: a result
// recorded at one and read back at it, the results and checks reads at one, a deploy of one, a
// snippet link at one and a Legion run's commits. Each takes the 64-digit commit as it takes a
// 40-digit one and refuses every other length.
package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// sha256Commit is a commit of a SHA-256 repository: 64 lowercase hex digits.
var sha256Commit = strings.Repeat("c7", 32)

// TestAResultAtASHA256CommitIsRecordedAndRead: #70 is open at a SHA-256 repository's commit. The
// tester's pass of k1 there is recorded, the results read of the open heads names the head and
// reads it yes, and the read at that commit (?at=), which compares every check with that commit
// alone, answers yes. The checks read (/api/v2) takes the commit too. It fails at main, which
// refuses a commit that is not 40 hex digits.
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

// TestEachCommitRouteRefusesEveryOtherLength: a commit of 39, 41, 63 or 65 hex digits, or 64 with
// an upper-case digit, is refused where a commit is named, as before.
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

// TestAForwardMergeReadOfASHA256RepositoryIsRefusedBeforeAnyRead: the conflict worker's clones are
// SHA-1 repositories, which cannot fetch a SHA-256 repository's commit, so a forward-merge read of
// two 64-digit commits is refused at once, naming why, before Dispatch reads GitHub or the worker
// clones anything.
func TestAForwardMergeReadOfASHA256RepositoryIsRefusedBeforeAnyRead(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	response := dispatchRequest(t, handler, http.MethodGet,
		"/api/v2/repositories/acme/widgets/forward-merge?base=main&from="+sha256Commit+"&to="+strings.Repeat("d8", 32), nil, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "SHA-1") {
		t.Fatalf("the forward-merge read of two SHA-256 commits answered %d %s, want 400 naming the SHA-1 clones", response.Code, response.Body.String())
	}
}

// TestADeployAtASHA256CommitIsRecorded: a program built from a SHA-256 repository is deployed at a
// 64-digit commit, and the deploys read names that commit. It fails at main.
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

// TestASnippetLinkAtASHA256CommitNamesItsCommit: a link to a file at a SHA-256 repository's commit
// names that commit with no read, as a link at a SHA-1 repository's 40 digits does, in either case
// of its letters; any other run of hex digits is a ref to resolve. It fails at main.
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

// TestARunOfASHA256RepositoryRecordsItsCommits: a Legion run of a task in a SHA-256 repository
// starts and ends at 64-digit commits, and its record takes them through the commits route at
// either path. It fails at main.
func TestARunOfASHA256RepositoryRecordsItsCommits(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			handler := newTestHandler(t)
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
