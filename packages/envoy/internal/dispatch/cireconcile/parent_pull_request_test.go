package cireconcile

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestACIReconcileGivesUpAParentsHeadWithoutReadingIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	const parent = "acme-upstream/widgets"
	sha := fmt.Sprintf("%040x", 22415)
	h.seedHead(parent, 22415, sha, "open", h.databaseTime(time.Hour))
	if _, err := h.pool.Exec(h.ctx, `update pull_request_heads set read_via = $2 where repo = $1 and number = 22415`, parent, gitHubRepository); err != nil {
		t.Fatalf("read %s#22415 through %s: %v", parent, gitHubRepository, err)
	}
	suite := checkSuite(900, "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	suite["head_sha"] = sha
	suite["pull_requests"] = []object{{
		"number": 22415,
		"head":   object{"ref": "topic-22415", "sha": sha, "repo": object{"name": rowName, "url": "https://api.github.com/repos/" + gitHubRepository}},
		"base":   object{"ref": "main", "sha": strings.Repeat("b", 40), "repo": object{"name": "widgets", "url": "https://api.github.com/repos/" + parent}},
	}}
	h.github.setCheckSuites(gitHubRepository, sha, suite)
	from := h.github.count()

	h.pass()

	var gaveUp *string
	if err := h.pool.QueryRow(h.ctx, `select ci_gave_up_sha from pull_request_heads where repo = $1 and number = 22415`, parent).Scan(&gaveUp); err != nil {
		t.Fatalf("read the give-up of %s#22415: %v", parent, err)
	}
	if gaveUp == nil || *gaveUp != sha {
		t.Fatalf("%s#22415's ci_gave_up_sha = %v, want its head %s: no later read mends a repository the App is not installed on", parent, gaveUp, sha)
	}
	if read := h.ciReadSHA(parent, 22415); read != sha {
		t.Fatalf("%s#22415's ci_read_sha = %q, want the head the give-up stamps beside ci_gave_up_sha", parent, read)
	}
	for _, request := range h.github.received()[from:] {
		if strings.Contains(request.url, sha) {
			t.Errorf("the pass asked GitHub %s %s, at the parent's head, want no request there in either repository", request.method, request.url)
		}
	}
	var named bool
	for _, line := range h.lines("ci reconcile gave up a head: no later read of it mends its failure") {
		named = named || (line["repository"] == parent && line["pr"] == float64(22415))
	}
	if !named {
		t.Fatalf("no WARN names %s#22415 as given up:\n%s", parent, h.logs.String())
	}
}
