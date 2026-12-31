package githubapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestAWorkflowRunsReadOfASHA256CommitIsOneCommits(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]bool{
		"head_sha=" + strings.Repeat("c7", 32):                          true,
		"head_sha=" + strings.Repeat("C7", 32) + "&per_page=100&page=2": true,
		"head_sha=" + strings.Repeat("a", 40):                           true,
		"head_sha=" + strings.Repeat("a", 63):                           false,
		"head_sha=" + strings.Repeat("a", 65):                           false,
	} {
		if got := workflowRunsOfOneCommit(query); got != want {
			t.Errorf("workflowRunsOfOneCommit(%q) = %v, want %v", query, got, want)
		}
	}
}

func TestACheckRunsReadNamesAWholeCommitOrAnAbbreviationOfOne(t *testing.T) {
	t.Parallel()
	client, _ := newProxyRig(t)
	for commit, want := range map[string]int{
		strings.Repeat("a", 6):   http.StatusNotFound,
		strings.Repeat("a", 7):   http.StatusOK,
		strings.Repeat("C7", 20): http.StatusOK,
		strings.Repeat("a", 41):  http.StatusOK,
		strings.Repeat("c7", 32): http.StatusOK,
		strings.Repeat("C7", 32): http.StatusOK,
		strings.Repeat("a", 65):  http.StatusNotFound,
		strings.Repeat("g", 40):  http.StatusNotFound,
	} {
		response := proxy(client, http.MethodGet, Prefix+"repos/acme/web/commits/"+commit+"/check-runs")
		if response.Code != want {
			t.Errorf("the check runs of %s: status %d body %s, want %d", commit, response.Code, response.Body.String(), want)
		}
	}
}
