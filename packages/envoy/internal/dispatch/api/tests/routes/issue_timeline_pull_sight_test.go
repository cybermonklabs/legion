//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestIssueTimelineLeavesOutPullRequestsThatAPrivateIssueHoldsOrNames(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, private := tour.Issue(t), tour.Issue(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, private))
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	const repo, spelling = "example/timeline-sight", "Example/Timeline-Sight"
	apitest.SeedExec(t, tour.Database, "the stored heads", `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, head_ref)
		select h.repo, h.number, repeat('e', 40), 'merged', h.holder, h.title, h.branch from (values
			($1, 880, $4, 'Delivered for the private issue', 'work'),
			($1, 881, $3, 'Delivered with ' || $4, 'work'),
			($1, 882, $3, 'Delivered from a branch', 'legion/' || lower($4)),
			($1, 883, $3, 'Delivered in public', 'work'),
			($1, 884, $3, 'Delivered in public', 'work'),
			($2, 884, $4, 'Delivered for the private issue', 'work'),
			($1, 885, $4, 'Delivered for the private issue', 'work'),
			($2, 885, $3, 'Delivered in public', 'work')) h(repo, number, holder, title, branch)`,
		repo, spelling, issue.Key, private.Key)
	for i := range 6 {
		timelineRun(t, tour, issue, "work", fmt.Sprintf("public-run-%d", i), start.Add(time.Duration(i)*time.Minute),
			map[string]any{"repo": repo, "pull_request": 880 + i})
	}

	read := func(reader string) string {
		return apitest.WantStatus(t, "read the timeline as "+reader, tour.Serve(timelineRequest(t, issue.Key, reader)), http.StatusOK).Body.String()
	}
	owner, outsider := read("alice"), read("bob")
	for i, tie := range []string{"held by the private issue", "a title that names the private issue", "a branch that names the private issue",
		"held by the public issue", "held by the private issue under the capitalized spelling", "held by the private issue under the lower-case spelling"} {
		number := fmt.Sprintf(`"number":%d`, 880+i)
		if !strings.Contains(owner, number) {
			t.Errorf("control: alice must see pull request %d (%s)", 880+i, tie)
		}
		if got, want := strings.Contains(outsider, number), i == 3; got != want {
			t.Errorf("bob sees pull request %d (%s): %t, want %t", 880+i, tie, got, want)
		}
	}
}
