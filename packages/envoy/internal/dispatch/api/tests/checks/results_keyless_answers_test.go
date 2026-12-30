//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const keylessBaseAnswerOfA = `check k1 compared_nothing=-
  compared_with kind=pull_request repo=- branch=- commit=H merge_commit=- pull_request=41 merged=false
  pass_stands yes -
  subject H yes -
  result U unknown repository_unreadable -
  result O unknown repository_unreadable -
  result H at_basis - -
check c1 compared_nothing=-
  compared_with kind=pull_request repo=- branch=- commit=H merge_commit=- pull_request=41 merged=false
  pass_stands yes -
  subject H yes -
  result H at_basis - -`

const keylessBaseAnswerOfB = `check k5 compared_nothing=repository_unreadable
  pass_stands unknown read_failed
  result C2 unknown repository_unreadable -
  result M2 unknown repository_unreadable -
check k6 compared_nothing=repository_unreadable
  pass_stands unknown read_failed
  result M2 unknown repository_unreadable -`

var keylessBaseAnswers = map[string]string{
	"v1 results of A": keylessBaseAnswerOfA,
	"v2 checks of A":  keylessBaseAnswerOfA,
	"v1 results of B": keylessBaseAnswerOfB,
	"v2 checks of B":  keylessBaseAnswerOfB,
}

// TestAKeylessDeploymentAnswersAsBefore: on a server with no GitHub App, every fact the results
// read misses answers exactly as the build at commit 87434baede0a answered for the same store.
// Issue A holds #41 open at H with k1's passes at H, at O (a commit no pull request heads) and at
// U, the head of #404 that only GitHub holds. Issue B's only merge is #51 at M1 and #52, credited
// to issue C, merged after it at M2; k5 holds passes at M2 and at C2 and k6 a pass at M2. Every
// result is written on a server with no App key. A fresh server with no App key, on the same store,
// reads v1 results and v2 checks of A and of B, and each answer is written as one text: per check
// in block order its compared_nothing, each basis it compared with, its pass_stands with each
// subject, and each result's commit_stands, commits named by their role. The expected texts are
// the base build's, recorded by running this test at 87434baede0a with this file and
// results_cold_fixture_test.go patched in. It fails where a read with no App key answers
// not_recorded, reads a stored fact the base did not read, or sends GitHub a request.
func TestAKeylessDeploymentAnswersAsBefore(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true, afterMerge: true})
	forgetColdDefaultBranch(t, rig)
	unrecorded := rig.github.opened(coldRepo, c.a, 404)
	for _, commit := range []string{c.h, c.o, unrecorded.head} {
		rig.recordKeyless(t, c.a, "k1", commit)
	}
	rig.recordKeyless(t, c.b, "k5", c.m2)
	rig.recordKeyless(t, c.b, "k5", c.c2)
	rig.recordKeyless(t, c.b, "k6", c.m2)
	roles := map[string]string{c.h: "H", c.o: "O", unrecorded.head: "U", c.m1: "M1", c.m2: "M2", c.c2: "C2"}
	for _, issue := range []struct{ name, key string }{{"A", c.a}, {"B", c.b}} {
		for _, route := range coldRoutes {
			what := fmt.Sprintf("the %s read of issue %s (%s) on a server with no App key", route.name, issue.name, issue.key)
			keyless, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				Store:             rig.database,
				GithubTestOptions: apitest.GithubTestOptions{GithubAPIBase: rig.github.counter.URL()},
			})
			mark := rig.github.mark()
			response := apitest.DispatchRequest(t, keyless, http.MethodGet, route.path(issue.key), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
			}
			if sent := rig.github.since(mark); len(sent) != 0 {
				t.Errorf("%s sent GitHub %d requests, want none: %s", what, len(sent), coldRequestsText(sent))
			}
			got := keylessAnswerText(t, what, response.Body.Bytes(), roles)
			if want := keylessBaseAnswers[route.name+" of "+issue.name]; got != want {
				t.Errorf("%s answers otherwise than the base build (- base, + this build):\n%s", what, keylessDifference(want, got))
			}
		}
	}
}

func keylessAnswerText(t *testing.T, what string, body []byte, roles map[string]string) string {
	t.Helper()
	var answer struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
		Items  []displaymodel.CheckBlock `json:"items"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("%s: decode the answer: %v (body %s)", what, err, body)
	}
	commit := func(sha string) string {
		if role, named := roles[sha]; named {
			return role
		}
		return keylessWord(sha)
	}
	var lines []string
	for _, check := range slices.Concat(answer.Checks, answer.Items) {
		lines = append(lines, fmt.Sprintf("check %s compared_nothing=%s", check.BlockID, keylessWord(check.ComparedNothing)))
		for _, basis := range check.ComparedWith {
			lines = append(lines, "  compared_with "+keylessBasisText(basis, commit))
		}
		lines = append(lines, fmt.Sprintf("  pass_stands %s %s", keylessWord(check.PassStands.Answer), keylessWord(check.PassStands.Reason)))
		for _, subject := range check.PassStands.Subjects {
			lines = append(lines, fmt.Sprintf("  subject %s %s %s",
				commit(subject.Basis.Commit), keylessWord(subject.Answer), keylessWord(subject.Reason)))
		}
		for _, result := range check.Results {
			var stands model.ResultCommitStands
			if result.CommitStands != nil {
				stands = *result.CommitStands
			}
			lines = append(lines, fmt.Sprintf("  result %s %s %s %s",
				commit(result.CommitSHA), keylessWord(stands.Answer), keylessWord(stands.Reason), keylessWord(stands.Repo)))
		}
	}
	return strings.Join(lines, "\n")
}

func keylessBasisText(basis model.CheckBasis, commit func(string) string) string {
	pull := "-"
	if basis.PullRequest != nil {
		pull = strconv.Itoa(*basis.PullRequest)
	}
	return fmt.Sprintf("kind=%s repo=%s branch=%s commit=%s merge_commit=%s pull_request=%s merged=%t",
		keylessWord(basis.Kind), keylessWord(basis.Repo), keylessWord(basis.Branch), commit(basis.Commit),
		commit(basis.MergeCommit), pull, basis.Merged)
}

func keylessWord(word string) string {
	if word == "" {
		return "-"
	}
	return word
}

func keylessDifference(want, got string) string {
	wants, gots := strings.Split(want, "\n"), strings.Split(got, "\n")
	common := make([][]int, len(wants)+1)
	for i := range common {
		common[i] = make([]int, len(gots)+1)
	}
	for i := len(wants) - 1; i >= 0; i-- {
		for j := len(gots) - 1; j >= 0; j-- {
			if wants[i] == gots[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var lines []string
	for i, j := 0, 0; i < len(wants) || j < len(gots); {
		switch {
		case i < len(wants) && j < len(gots) && wants[i] == gots[j]:
			lines = append(lines, "  "+wants[i])
			i, j = i+1, j+1
		case j < len(gots) && (i == len(wants) || common[i][j+1] >= common[i+1][j]):
			lines = append(lines, "+ "+gots[j])
			j++
		default:
			lines = append(lines, "- "+wants[i])
			i++
		}
	}
	return strings.Join(lines, "\n")
}
