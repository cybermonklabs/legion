package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestAnInstalledParentsFailedHistoryReadNamesTheParentInCommitMessageReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 12)
	const sha = "2241822418224182241822418224182241822418"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(22418, "Fix the popup", "popup-fix", sha, "open")
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull})
	})
	var forkReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/22418/commits", func(w http.ResponseWriter, r *http.Request) {
		if got := installationIDFromToken(r); got != 2 {
			t.Errorf("parent commits read used installation %d, want 2", got)
		}
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"message":"parent history unavailable"}`)
	})
	fake.handle("GET /repos/upstream/widgets/pulls/22418", func(w http.ResponseWriter, r *http.Request) {
		if got := installationIDFromToken(r); got != 2 {
			t.Errorf("parent pull read used installation %d, want 2", got)
		}
		mustEncode(t, w, pull)
	})
	for _, route := range []string{"GET /repos/acme/widgets/pulls/22418", "GET /repos/acme/widgets/pulls/22418/commits"} {
		fake.handle(route, func(w http.ResponseWriter, _ *http.Request) {
			forkReads.Add(1)
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
	}
	client := fake.newTestClient()
	attributor := NewAttributor().WithPageWaits(noPageWaits{})

	var readThrough CommitMessageReads
	pulls, err := attributor.ReadCommitPullsWithAnswers(ctx, pool, client, &readThrough, HeadAnswers{}, forkRepo, sha, time.Now())
	if err != nil || len(pulls.Heads) != 1 || pulls.Heads[0].Repo != forkRepo || pulls.Heads[0].HistoryRepository() != parentRepo || pulls.Heads[0].AttributionComplete {
		t.Fatalf("read-through pulls=%+v err=%v; want one incomplete fork-keyed head", pulls, err)
	}
	history := pulls.Heads[0].HistoryRead()
	var statusErr *githubapp.StatusError
	if history.Repo != parentRepo || !errors.As(history.Err, &statusErr) || statusErr.Status != http.StatusBadGateway {
		t.Fatalf("read-through history of %s#22418 at %s = (%q, %v); want (%q, 502)", forkRepo, sha, history.Repo, history.Err, parentRepo)
	}
	if _, err := StoreCommitPulls(ctx, pool, nil, pulls); err != nil {
		t.Fatalf("store fork-keyed parent head: %v", err)
	}
	if row, stored := readParentRow(t, ctx, pool, forkRepo, 22418); !stored || row.headSHA != sha || row.complete {
		t.Fatalf("stored fork row = %+v (found %t); want an incomplete row for %s#22418 at %s", row, stored, forkRepo, sha)
	}
	if cause := readIncompleteStamp(t, ctx, pool, 22418).Cause; !strings.Contains(cause, "parent history unavailable") {
		t.Fatalf("read-through stored cause = %q; want the parent's error", cause)
	}

	var refresh CommitMessageReads
	refreshed, err := attributor.RefreshPullRequestHeadFact(ctx, pool, client, nil, &refresh, forkRepo, 22418, time.Now())
	if err != nil {
		t.Fatalf("refresh (%s, 22418): %v", forkRepo, err)
	}
	history = refreshed.HistoryRead()
	statusErr = nil
	if history.Repo != parentRepo || !errors.As(history.Err, &statusErr) || statusErr.Status != http.StatusBadGateway {
		t.Fatalf("refresh history of %s#22418 = (%q, %v); want (%q, 502)", forkRepo, history.Repo, history.Err, parentRepo)
	}
	if reads := forkReads.Load(); reads != 0 {
		t.Errorf("the fork's routes of #22418 were read %d times, want none", reads)
	}
}

// TestAReadThatNamesTheRepositorysOwnPullRequestDoesNotFollowTheParentsURL shows which reads of
// a row keyed under the fork whose url names the parent's pull request of the same number follow
// that url. The refresh does, also where the parent was renamed (GitHub answers the old name's
// pull request with the new base name, its head still in the fork). The close step (forClose) and
// the merge window's reads (ownPullRequest) name the fork's own pull request of the number, which
// they act on, and read the fork. A row whose url names a repository whose pull request of the
// number has its head there and not in the fork (a fork's rename, a transfer) is read from the
// fork as before.
func TestAReadThatNamesTheRepositorysOwnPullRequestDoesNotFollowTheParentsURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		mode          headReadMode
		renamed       bool
		parentRenamed bool
		wantRepo      string
	}{
		{name: "the refresh", wantRepo: parentRepo},
		{name: "the refresh of a renamed parent's pull request", parentRenamed: true, wantRepo: parentRepo},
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
				parentPull["head"].(map[string]any)["repo"] = repositoryJSON(parentRepo, testRepositoryID(parentRepo))
			}
			if tc.parentRenamed {
				parentPull["base"].(map[string]any)["repo"] = repositoryJSON("upstream/renamed", testRepositoryID(parentRepo))
				parentPull["html_url"] = "https://github.com/upstream/renamed/pull/22417"
			}
			forkPull := parentPullJSON(22417, "the work", "legion/"+issue, sha, "open")
			forkPull["html_url"] = "https://github.com/" + forkRepo + "/pull/22417"
			forkPull["id"], forkPull["base"].(map[string]any)["repo"] = testPullRequestID(forkRepo, 22417), repositoryJSON(forkRepo, testRepositoryID(forkRepo))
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
			if _, err := NewAttributor().freshPullRequestHead(ctx, clock.Real(), silentLog, pool, fake.newTestClient(), nil, nil, forkRepo, 22417, time.Now(), tc.mode); err != nil {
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

func serveSharedParentPull(t *testing.T, fake *windowTestGitHub, number int, head string) *atomic.Int32 {
	t.Helper()
	var reads atomic.Int32
	pull := parentPullJSON(number, "the parent's work", fmt.Sprintf("branch-%d", number), head, "open")
	fake.app.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, pull)
	})
	fake.app.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	return &reads
}

func nameTheParentsPullRequest(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update pull_request_heads set url = $1 where repo = $2 and number = $3`,
		parentURL(number), forkRepo, number); err != nil {
		t.Fatalf("name %s#%d in (%s, %d)'s url: %v", parentRepo, number, forkRepo, number, err)
	}
}

// TestTheWindowReadsTheForksOwnPullRequestOfANumberItsParentShares shows that the merge window's
// reads of a pull request of its repository, the fork, whose row's url names the parent's pull
// request of the same number (as a read-through of the fork's commit writes it), read the fork's
// own pull request and never the parent's: the head repair the window's list drives
// (WindowReconcile.headRow), and the owed read of a link to the fork's pull request
// (refreshPullRequestHead with owedRead). Each holds its caller's headReadMode.ownPullRequest.
func TestTheWindowReadsTheForksOwnPullRequestOfANumberItsParentShares(t *testing.T) {
	t.Parallel()
	t.Run("the head repair of the window's list", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		seedRankedWindowPair(t, ctx, r.pool, 40, 41, "main")
		nameTheParentsPullRequest(t, ctx, r.pool, 40)
		parentReads := serveSharedParentPull(t, fake, 40, "head-40p")
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(40, "main", "head-40b"), windowTestPull(41, "main")}
		fake.rest[40] = windowRESTPullAt(40, "LINK-1: the work", "main", "head-40b")
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if got := readHead(t, ctx, r.pool, forkRepo, 40); got.HeadSHA != "head-40b" {
			t.Fatalf("#40's head row after the pass is at %s, want head-40b, the fork's own pull request's", got.HeadSHA)
		}
		if got, want := windowRESTReads(fake), map[string]int{"acme/widgets#40": 1}; !maps.Equal(got, want) {
			t.Fatalf("the pass read %v of the fork over REST, want %v", got, want)
		}
		if got := parentReads.Load(); got != 0 {
			t.Fatalf("the pass read %s#40 %d times, want never: the window repairs the fork's own #40", parentRepo, got)
		}
	})
	t.Run("the owed read of a link", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		seedLinkIssues(t, ctx, r.pool, 2)
		if err := r.Pass(ctx); err != nil {
			t.Fatalf("the window's first complete pass: %v", err)
		}
		seedReadHead(t, ctx, r.pool, forkRepo, 20, "open", "LINK-1")
		nameTheParentsPullRequest(t, ctx, r.pool, 20)
		parentReads := serveSharedParentPull(t, fake, 20, "head-20p")
		fake.mu.Lock()
		fake.rest[20] = linkTestPull(20, "LINK-1: the work")
		fake.mu.Unlock()
		const twenty = "https://github.com/acme/widgets/pull/20"
		linkPull(t, ctx, r.pool, "LINK-2", twenty)
		markLinks(t, ctx, r.pool, windowAttributor(), twenty)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh after the link: %v", err)
		}
		if got := windowRESTReads(fake)["acme/widgets#20"]; got != 1 {
			t.Fatalf("the refresh read the fork's #20 %d times, want once", got)
		}
		if got := parentReads.Load(); got != 0 {
			t.Fatalf("the refresh read %s#20 %d times, want never: the link names the fork's own #20", parentRepo, got)
		}
		if got := readHead(t, ctx, r.pool, forkRepo, 20); got.HeadSHA != "head-20" {
			t.Fatalf("#20's head row after the owed read is at %s, want head-20, the fork's own pull request's", got.HeadSHA)
		}
	})
}
