package delivery

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type learnedHeadRow struct {
	headSHA, state, issueKey, attributionSource string
	attributionComplete                         bool
}

func readLearnedHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) learnedHeadRow {
	t.Helper()
	var row learnedHeadRow
	var issue *string
	if err := pool.QueryRow(ctx, `
		select head_sha, state, issue_key, attribution_source, attribution_complete
		from pull_request_heads where repo = lower($1) and number = $2
	`, repo, number).Scan(&row.headSHA, &row.state, &issue, &row.attributionSource, &row.attributionComplete); err != nil {
		t.Fatalf("read the stored head of %s#%d: %v", repo, number, err)
	}
	if issue != nil {
		row.issueKey = *issue
	}
	return row
}

// TestAFailedPullReadKeepsTheHeadTheCommitPullsReadLearned: a writer reads a commit's pull requests
// and learns from that answer the head of pull request 92, with the issue it is credited to; its
// read of that pull request then fails, and what the earlier read learned stays stored whole. This
// is not the bound that a failed read leaves the row unread and reads it again
// (TestARefreshWhoseCommitReadGitHubFailsToAnswerIsReadAgainOnALaterPass): the subject here is the
// answer of the read before it, which the failure must not undo, since a results read answers from
// that stored head while the merge state is still unknown.
func TestAFailedPullReadKeepsTheHeadTheCommitPullsReadLearned(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		number = 92
		head   = "9292929292929292929292929292929292929292"
	)
	issue := seedHeadIssue(t, ctx, pool, number)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"number": number, "title": issue + " the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/92",
			"state":    "open", "merged": false, "updated_at": "2026-12-01T00:00:00Z",
			"head": map[string]any{"ref": "legion/" + issue, "sha": head, "repo": map[string]any{"full_name": repo}},
			"base": map[string]any{"ref": "main"},
		}})
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		mustEncode(t, w, map[string]any{"message": "Bad Gateway"})
	})
	reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
	if err := reads.Resolve(ctx, MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: head}); err != nil {
		t.Fatalf("resolve the pull requests of %.7s: %v", head, err)
	}
	learned := readLearnedHead(t, ctx, pool, repo, number)
	if learned.headSHA != head || learned.issueKey != issue {
		t.Fatalf("the commit's pull requests left the head %+v, want %.7s credited to %s", learned, head, issue)
	}
	if err := reads.Resolve(ctx, MissingFact{Kind: FactPullRequest, Repo: repo, Number: number}); err == nil {
		t.Fatal("the read of a pull request GitHub answers 502 returned no error, so this test cannot say what a failed read leaves")
	}
	if kept := readLearnedHead(t, ctx, pool, repo, number); kept != learned {
		t.Errorf("the failed read of %s#%d left the head %+v, want what the read before it learned, %+v", repo, number, kept, learned)
	}
}
