package delivery

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// TestAnInstalledParentsPullRequestIsCreditedByTheParentsCommits shows that a read-through of a
// fork's commit reads the history of the parent's pull request from the parent where the App is
// installed on the parent and only a commit trailer names the issue, and credits the issue by it.
func TestAnInstalledParentsPullRequestIsCreditedByTheParentsCommits(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 7)
	const sha = "2241522415224152241522415224152241522415"
	fake := newFakeGitHub(t)
	serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(22415, "Fix the popup", "popup-fix", sha, "open")})
	})
	var parentCommitReads, forkCommitReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/22415/commits", func(w http.ResponseWriter, _ *http.Request) {
		parentCommitReads.Add(1)
		mustEncode(t, w, []any{
			map[string]any{"sha": "1111111111111111111111111111111111111111", "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}},
			map[string]any{"sha": sha, "commit": map[string]any{"message": "Tidy the popup"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/22415/commits", func(w http.ResponseWriter, _ *http.Request) {
		forkCommitReads.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})

	written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
	if err != nil || written != 1 {
		t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
	}
	if reads := forkCommitReads.Load(); reads != 0 {
		t.Errorf("the fork's commits route of #22415 was read %d times, want none: the pull request is the parent's", reads)
	}
	if reads := parentCommitReads.Load(); reads != 1 {
		t.Errorf("the parent's commits of #22415 were read %d times, want once", reads)
	}
	var rows []parentRow
	for _, repo := range []string{forkRepo, parentRepo} {
		if row, stored := readParentRow(t, ctx, pool, repo, 22415); stored {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("%d rows are stored for #22415, want 1: %+v", len(rows), rows)
	}
	if row := rows[0]; creditedTo(row.issueKey) != issue || row.source != string(sourceCommitMessage) || !row.complete {
		t.Fatalf("(%s, 22415) = %q by %q, complete %v; want %s by its commit trailer, complete",
			row.repo, creditedTo(row.issueKey), row.source, row.complete, issue)
	}
}
