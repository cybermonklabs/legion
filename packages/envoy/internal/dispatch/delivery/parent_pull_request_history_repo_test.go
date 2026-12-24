package delivery

import (
	"fmt"
	"net/http"
	"sync"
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

// TestAnInstalledParentsPullRequestIsReadFromTheParentWithItsToken shows that the read-through of
// a fork's commit pages an installed parent's pull request's commits from the parent with the
// parent's installation token, and that the refresh of the row it keys under the fork reads the
// pull request and its commits from the parent with that token too. The parent is installation 2
// and the fork installation 1. Neither read asks the fork's routes of #22416, which answer 404.
func TestAnInstalledParentsPullRequestIsReadFromTheParentWithItsToken(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 10)
	const sha = "2241622416224162241622416224162241622416"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(22416, "Fix the popup", "popup-fix", sha, "open")
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull})
	})
	var mu sync.Mutex
	reads := map[string][]int64{}
	record := func(route string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reads[route] = append(reads[route], installationIDFromToken(r))
	}
	fake.handle("GET /repos/upstream/widgets/pulls/22416/commits", func(w http.ResponseWriter, r *http.Request) {
		record("parent commits", r)
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}}})
	})
	fake.handle("GET /repos/upstream/widgets/pulls/22416", func(w http.ResponseWriter, r *http.Request) {
		record("parent pull", r)
		mustEncode(t, w, pull)
	})
	for _, route := range []string{"GET /repos/acme/widgets/pulls/22416", "GET /repos/acme/widgets/pulls/22416/commits"} {
		fake.handle(route, func(w http.ResponseWriter, r *http.Request) {
			record("fork", r)
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
	}
	client := fake.newTestClient()

	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	mu.Lock()
	readThrough := fmt.Sprint(reads)
	mu.Unlock()
	if want := fmt.Sprint(map[string][]int64{"parent commits": {2}}); readThrough != want {
		t.Fatalf("the read-through read %s (route: installations of its tokens), want %s", readThrough, want)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null where repo = $1 and number = 22416`, forkRepo); err != nil {
		t.Fatalf("leave (%s, 22416) unread: %v", forkRepo, err)
	}
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, forkRepo, 22416, time.Now()); err != nil {
		t.Fatalf("refresh (%s, 22416): %v", forkRepo, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got, want := fmt.Sprint(reads), fmt.Sprint(map[string][]int64{"parent commits": {2, 2}, "parent pull": {2}}); got != want {
		t.Fatalf("after the refresh the reads were %s, want %s: the parent's pull request and commits with the parent's token, the fork's never", got, want)
	}
	row, stored := readParentRow(t, ctx, pool, forkRepo, 22416)
	if !stored || creditedTo(row.issueKey) != issue || row.source != string(sourceCommitMessage) || row.checkedAt == nil {
		t.Fatalf("after the refresh (%s, 22416) = %q by %q, read at %v (stored %v); want %s by its commit trailer, read",
			forkRepo, creditedTo(row.issueKey), row.source, row.checkedAt, stored, issue)
	}
}

// TestAReadThatNamesTheRepositorysOwnPullRequestDoesNotFollowTheParentsURL shows which reads of
// a row keyed under the fork whose url names the parent's pull request of the same number follow
// that url. The refresh does. The close step (forClose) and the merge window's reads
// (ownPullRequest) name the fork's own pull request of the number, which they act on, and read the
// fork. A row whose url names a repository whose pull request of the number has its head there and
// not in the fork (a rename or a transfer) is read from the fork as before.
func TestAReadThatNamesTheRepositorysOwnPullRequestDoesNotFollowTheParentsURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mode     headReadMode
		renamed  bool
		wantRepo string
	}{
		{name: "the refresh", wantRepo: parentRepo},
		{name: "the close step", mode: headReadMode{forClose: true}, wantRepo: forkRepo},
		{name: "the merge window", mode: headReadMode{ownPullRequest: true}, wantRepo: forkRepo},
		{name: "a url naming a repository the head is not in", renamed: true, wantRepo: forkRepo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 11)
			const sha = "2241722417224172241722417224172241722417"
			at := time.Now().Add(-time.Hour)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: forkRepo, Number: 22417, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
				IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
				URL: parentURL(22417), EventAt: &at,
			}); err != nil {
				t.Fatalf("store (%s, 22417): %v", forkRepo, err)
			}
			fake := newFakeGitHub(t)
			var mu sync.Mutex
			var read []string
			parentPull := parentPullJSON(22417, "the work", "legion/"+issue, sha, "open")
			if tc.renamed {
				parentPull["head"].(map[string]any)["repo"] = map[string]any{"full_name": parentRepo}
			}
			forkPull := parentPullJSON(22417, "the work", "legion/"+issue, sha, "open")
			forkPull["html_url"] = "https://github.com/" + forkRepo + "/pull/22417"
			forkPull["base"].(map[string]any)["repo"] = map[string]any{"full_name": forkRepo}
			for repo, pull := range map[string]map[string]any{parentRepo: parentPull, forkRepo: forkPull} {
				fake.handle("GET /repos/"+repo+"/pulls/22417", func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					read = append(read, repo)
					mu.Unlock()
					mustEncode(t, w, pull)
				})
				fake.handle("GET /repos/"+repo+"/pulls/22417/commits", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{})
				})
			}
			if _, err := NewAttributor().freshPullRequestHead(ctx, nil, pool, fake.newTestClient(), nil, nil, forkRepo, 22417, time.Now(), tc.mode); err != nil {
				t.Fatalf("read (%s, 22417): %v", forkRepo, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(read) == 0 || read[len(read)-1] != tc.wantRepo {
				t.Fatalf("the read asked %v for #22417, want its answer from %s", read, tc.wantRepo)
			}
			if tc.wantRepo == forkRepo && !tc.renamed && len(read) != 1 {
				t.Fatalf("the read asked %v for #22417, want only %s: it names the fork's own pull request", read, forkRepo)
			}
		})
	}
}
