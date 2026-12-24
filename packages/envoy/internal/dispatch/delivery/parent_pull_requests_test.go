package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	parentRepo = "upstream/widgets"
	forkRepo   = "acme/widgets"
)

func parentPullJSON(number int, title, headRef, headSHA, state string) map[string]any {
	return map[string]any{
		"number": number, "title": title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", parentRepo, number),
		"state":    state, "merged": false, "updated_at": "2026-12-10T05:13:17Z",
		"head": map[string]any{"ref": headRef, "sha": headSHA, "repo": map[string]any{"full_name": forkRepo}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": parentRepo}},
	}
}

type parentRow struct {
	repo, headSHA, state, url, mergeCommit string
	readVia, issueKey                      *string
	source                                 string
	complete                               bool
	checkedAt, mergedAt                    *time.Time
}

func readParentRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (parentRow, bool) {
	t.Helper()
	var row parentRow
	err := pool.QueryRow(ctx, `
		select repo, head_sha, state, url, merge_commit_sha, read_via, issue_key, attribution_source,
			attribution_complete, checked_at, merged_at
		from pull_request_heads where repo = $1 and number = $2
	`, repo, number).Scan(&row.repo, &row.headSHA, &row.state, &row.url, &row.mergeCommit, &row.readVia, &row.issueKey,
		&row.source, &row.complete, &row.checkedAt, &row.mergedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return parentRow{}, false
	}
	if err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	return row, true
}

func (r parentRow) readViaText() string {
	if r.readVia == nil {
		return ""
	}
	return *r.readVia
}

func serveForkOf(t *testing.T, fake *fakeGitHub, fork, parent string) *atomic.Int32 {
	t.Helper()
	reads := &atomic.Int32{}
	fake.handle("GET /repos/"+fork, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, map[string]any{"full_name": fork, "fork": true, "parent": map[string]any{"full_name": parent}})
	})
	return reads
}

func TestAForkCommitsParentPullRequestIsStoredUnderItsOwnRepository(t *testing.T) {
	t.Parallel()
	const sha = "38a8ce3c5f0000000000000000000000000000a1"
	for _, tc := range []struct {
		name      string
		installed bool
		renamed   string
		sibling   string
		wantKey   string
		wantVia   string
	}{
		{name: "an uninstalled parent", wantKey: parentRepo, wantVia: forkRepo},
		{name: "an installed parent", installed: true, wantKey: parentRepo, wantVia: forkRepo},
		{name: "a renamed repository", installed: true, renamed: "acme/renamed", wantKey: forkRepo},
		{name: "a sibling fork", sibling: "sibling/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			fake := newFakeGitHub(t)
			if !tc.installed {
				fake.answerInstallation(parentRepo, http.StatusNotFound)
			}
			fake.answerInstallation("sibling/widgets", http.StatusNotFound)
			siblingLookups := countLookups(t, fake, "sibling/widgets")
			serveForkOf(t, fake, forkRepo, parentRepo)
			var renamedLookups atomic.Int32
			fake.handle("GET /repos/acme/renamed/installation", func(w http.ResponseWriter, _ *http.Request) {
				renamedLookups.Add(1)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			})
			pull := parentPullJSON(22415, "Fix the popup", "legion/HEAD-3", sha, "open")
			if tc.renamed != "" {
				pull["html_url"] = "https://github.com/" + tc.renamed + "/pull/22415"
				pull["head"].(map[string]any)["repo"] = map[string]any{"full_name": tc.renamed}
				pull["base"].(map[string]any)["repo"] = map[string]any{"full_name": tc.renamed}
			}
			if tc.sibling != "" {
				pull["html_url"] = "https://github.com/" + tc.sibling + "/pull/22415"
				pull["base"].(map[string]any)["repo"] = map[string]any{"full_name": tc.sibling}
			}
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})

			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if tc.wantKey == "" {
				if err != nil || written != 0 {
					t.Fatalf("the read-through wrote %d rows, %v; want none and no error: a sibling's pull request is neither the fork's nor its parent's", written, err)
				}
				for _, repo := range []string{forkRepo, parentRepo, tc.sibling} {
					if row, held := readParentRow(t, ctx, pool, repo, 22415); held {
						t.Fatalf("a row is stored as (%s, 22415): %+v", repo, row)
					}
				}
				if lookups := siblingLookups.of(tc.sibling); lookups != 0 {
					t.Fatalf("the read looked up the installation of %s %d times, want none: it is no parent of the fork", tc.sibling, lookups)
				}
				return
			}
			if err != nil || written != 1 {
				t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
			}
			row, stored := readParentRow(t, ctx, pool, tc.wantKey, 22415)
			if !stored {
				t.Fatalf("no row is stored as (%s, 22415)", tc.wantKey)
			}
			if row.readViaText() != tc.wantVia {
				t.Fatalf("(%s, 22415).read_via = %q, want %q", tc.wantKey, row.readViaText(), tc.wantVia)
			}
			if creditedTo(row.issueKey) != issue || row.source != string(sourceBranch) || !row.complete || row.state != "open" {
				t.Fatalf("(%s, 22415) = %s by %q, complete %v, %s; want %s by its branch, complete, open",
					tc.wantKey, creditedTo(row.issueKey), row.source, row.complete, row.state, issue)
			}
			for _, other := range []string{forkRepo, parentRepo, "acme/renamed"} {
				if other == tc.wantKey {
					continue
				}
				if _, held := readParentRow(t, ctx, pool, other, 22415); held {
					t.Fatalf("a second row is stored as (%s, 22415)", other)
				}
			}
			attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, issue, sha)
			if err != nil || !attributed {
				t.Fatalf("HeadAttributedTo(%s, the fork's commit) = %v, %v; want true", issue, attributed, err)
			}
			if lookups := renamedLookups.Load(); lookups != 0 {
				t.Fatalf("the read looked up the installation of acme/renamed %d times, want none: a rename names no parent", lookups)
			}
		})
	}
}

func TestAParentPullRequestsCommitTrailersAreReadFromItsOwnRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 4)
	const sha = "31313131313131313131313131313131313131a2"
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(31, "Tidy the popup", "fix", sha, "open")})
	})
	var parentCommitReads, forkCommitReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/31/commits", func(w http.ResponseWriter, r *http.Request) {
		parentCommitReads.Add(1)
		if id := installationIDFromToken(r); id != 1 {
			t.Errorf("the parent's commits were read with installation %d's token, want the fork's, 1", id)
		}
		mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: sha, Message: "fix: the popup\n\nDispatch: " + issue}}))
	})
	fake.handle("GET /repos/acme/widgets/pulls/31/commits", func(w http.ResponseWriter, _ *http.Request) {
		forkCommitReads.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})

	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	row, stored := readParentRow(t, ctx, pool, parentRepo, 31)
	if !stored {
		t.Fatalf("no row is stored as (%s, 31)", parentRepo)
	}
	if creditedTo(row.issueKey) != issue || !row.complete {
		t.Fatalf("(%s, 31) = %s, complete %v; want %s from its commit trailer, complete", parentRepo, creditedTo(row.issueKey), row.complete, issue)
	}
	if reads := forkCommitReads.Load(); reads != 0 {
		t.Fatalf("the fork's commits route of #31 was read %d times, want none: the pull request is the parent's", reads)
	}
	if reads := parentCommitReads.Load(); reads != 1 {
		t.Fatalf("the parent's commits of #31 were read %d times, want once", reads)
	}
}

// TestAnInstalledParentsPullRequestIsReadWithTheParentsToken shows that the history read of a
// parent's pull request the App is installed on, and the refresh of its row, use the parent's
// installation token: the parent is installation 2, the fork installation 1.
func TestAnInstalledParentsPullRequestIsReadWithTheParentsToken(t *testing.T) {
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
		record("commits", r)
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}}})
	})
	fake.handle("GET /repos/upstream/widgets/pulls/22416", func(w http.ResponseWriter, r *http.Request) {
		record("pull", r)
		mustEncode(t, w, pull)
	})
	fake.handle("GET /repos/acme/widgets/pulls/22416/commits", func(w http.ResponseWriter, r *http.Request) {
		record("fork commits", r)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()

	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	mu.Lock()
	readThrough := fmt.Sprint(reads)
	mu.Unlock()
	if want := fmt.Sprint(map[string][]int64{"commits": {2}}); readThrough != want {
		t.Fatalf("the read-through read %s (route: installations of its tokens), want %s: the parent's commits with the parent's token", readThrough, want)
	}
	if row, stored := readParentRow(t, ctx, pool, parentRepo, 22416); !stored || row.readViaText() != forkRepo {
		t.Fatalf("(%s, 22416) = %+v (stored %v), want it stored read via %s, whose branch its head is", parentRepo, row, stored, forkRepo)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null where repo = $1 and number = 22416`, parentRepo); err != nil {
		t.Fatalf("leave (%s, 22416) unread: %v", parentRepo, err)
	}
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, parentRepo, 22416, time.Now()); err != nil {
		t.Fatalf("refresh (%s, 22416): %v", parentRepo, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if pulls, commits := fmt.Sprint(reads["pull"]), fmt.Sprint(reads["commits"]); pulls != "[2]" || commits != "[2 2]" {
		t.Fatalf("the refresh read the parent's #22416 with installations %s and its commits with %s, want [2] and [2 2]: the parent's token", pulls, commits)
	}
	if ids := reads["fork commits"]; len(ids) != 0 {
		t.Fatalf("the fork's commits route of #22416 was read with installations %v, want never", ids)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22416); creditedTo(row.issueKey) != issue ||
		row.source != string(sourceCommitMessage) || row.readViaText() != forkRepo {
		t.Fatalf("after the refresh (%s, 22416) = %q by %q, read via %q; want %s by its commit trailer, read via %s",
			parentRepo, creditedTo(row.issueKey), row.source, row.readViaText(), issue, forkRepo)
	}
}

// TestAReadThroughAskedUnderTheParentKeepsTheForksCredit shows that a read of a commit asked under
// the parent, whose pull request's head is the fork a stored row is read via, answers the
// attribution held to that fork, for the writer and for the read-only caller alike, and keeps the
// row's read_via. Control: a row of the same shape read via no repository is attributed to nobody.
func TestAReadThroughAskedUnderTheParentKeepsTheForksCredit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 14)
	const sha = "2242022420224202242022420224202242022420"
	// Older than parentPullJSON's updated_at, so the writer's answer is newer than the stored row.
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for number, readVia := range map[int]string{22420: forkRepo, 22421: ""} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: sha, HeadRef: "popup-fix", BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: string(sourceCommitMessage), AttributionComplete: true, Title: "Fix the popup",
			URL: parentURL(number), ReadVia: readVia, EventAt: &at, CheckedAt: &at,
		}); err != nil {
			t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
		}
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{
			parentPullJSON(22420, "Fix the popup", "popup-fix", sha, "open"),
			parentPullJSON(22421, "Fix the popup", "popup-fix", sha, "open"),
		})
	})
	fake.handle("GET /repos/upstream/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}}})
	})
	client := fake.newTestClient()

	pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, parentRepo, sha, time.Now())
	if err != nil || len(pulls.Heads) != 2 {
		t.Fatalf("the read-only read answered %+v, %v; want two heads and no error", pulls.Heads, err)
	}
	for _, head := range pulls.Heads {
		switch head.Number {
		case 22420:
			if creditedTo(head.IssueKey) != issue || head.ReadVia != forkRepo || !head.AttributionComplete {
				t.Errorf("the read-only read answers #22420 credited to %q, read via %q, complete %v; want %s, read via %s, complete",
					creditedTo(head.IssueKey), head.ReadVia, head.AttributionComplete, issue, forkRepo)
			}
		case 22421:
			if head.IssueKey != nil {
				t.Errorf("control: the read-only read answers #22421 credited to %q, want nobody: it is read via no repository", *head.IssueKey)
			}
		}
	}
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, parentRepo, sha, time.Now()); err != nil {
		t.Fatalf("the writer's read: %v", err)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22420); creditedTo(row.issueKey) != issue || row.readViaText() != forkRepo {
		t.Fatalf("after the writer's read (%s, 22420) = %q, read via %q; want %s, read via %s",
			parentRepo, creditedTo(row.issueKey), row.readViaText(), issue, forkRepo)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22421); row.issueKey != nil {
		t.Fatalf("control: after the writer's read (%s, 22421) = %q, want nobody", parentRepo, creditedTo(row.issueKey))
	}
}

// TestAnEventLeavesAnUnreadForkHeldRowUnread shows that an event at an unchanged head of a row read
// via its fork keeps the row unread where it is unread, so the parent pull requests step still
// reads it; the same event stamps a read row read, as before.
func TestAnEventLeavesAnUnreadForkHeldRowUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 15)
	const sha = "2242222422224222242222422224222242222422"
	at := time.Now().Add(-time.Hour)
	for number, read := range map[int]bool{22422: false, 22423: true} {
		var checkedAt *time.Time
		if read {
			checkedAt = &at
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: sha, HeadRef: "popup-fix", BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: string(sourceCommitMessage), AttributionComplete: true, Title: "Fix the popup",
			URL: parentURL(number), ReadVia: forkRepo, EventAt: &at, CheckedAt: checkedAt,
		}); err != nil {
			t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
		}
	}
	intake := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	for _, number := range []int{22422, 22423} {
		if _, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "edited", "repo": parentRepo, "number": strconv.Itoa(number),
			"title": "Fix the popup", "body": "", "head_ref": "popup-fix", "head_repo": forkRepo,
			"head_sha": sha, "base_ref": "main", "state": "open", "merged": "false", "url": parentURL(number),
			"updated_at": time.Now().UTC().Format(time.RFC3339),
		}, number); err != nil {
			t.Fatalf("record the parent's event of #%d: %v", number, err)
		}
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22422); row.checkedAt != nil || creditedTo(row.issueKey) != issue {
		t.Fatalf("(%s, 22422) = %q, read at %v; want %s and still unread", parentRepo, creditedTo(row.issueKey), row.checkedAt, issue)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22423); row.checkedAt == nil {
		t.Fatalf("control: (%s, 22423) is unread after the event, want it read", parentRepo)
	}
}

// TestARefreshWhoseParentInstallationIsSuspendedReadsWithTheForksToken shows that a refresh of a
// row read via its fork, whose parent's installation is suspended, reads the pull request with the
// fork's installation token (installation 3) rather than giving up.
func TestARefreshWhoseParentInstallationIsSuspendedReadsWithTheForksToken(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 16)
	const sha = "2242422424224242242422424224242242422424"
	at := time.Now().Add(-2 * time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 22424, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(22424), ReadVia: forkRepo, EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store (%s, 22424): %v", parentRepo, err)
	}
	fake := newFakeGitHub(t)
	fake.suspendInstallation(parentRepo)
	fake.handle("GET /repos/acme/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 3, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	var reads []int64
	var mu sync.Mutex
	fake.handle("GET /repos/upstream/widgets/pulls/22424", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads = append(reads, installationIDFromToken(r))
		mu.Unlock()
		mustEncode(t, w, parentPullJSON(22424, "the work", "legion/"+issue, sha, "open"))
	})
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, parentRepo, 22424, time.Now()); err != nil {
		t.Fatalf("refresh (%s, 22424): %v", parentRepo, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(reads) != "[3]" {
		t.Fatalf("the refresh read %s#22424 with installations %v, want [3]: the fork's, the parent's being suspended", parentRepo, reads)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22424); creditedTo(row.issueKey) != issue {
		t.Fatalf("after the refresh (%s, 22424) is credited to %q, want %s", parentRepo, creditedTo(row.issueKey), issue)
	}
}

// TestAParentTokenAReadThroughCannotMintSkipsOnlyThatPullRequest shows that where the App is
// installed on the parent but the parent's installation token cannot be minted, the read-through
// stores nothing for that pull request and answers the failure, and that a rate limit on the mint
// is answered as a rate limit.
func TestAParentTokenAReadThroughCannotMintSkipsOnlyThatPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  int
		limited bool
	}{
		{"a refused mint", http.StatusInternalServerError, false},
		{"a rate-limited mint", http.StatusForbidden, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const sha = "2242522425224252242522425224252242522425"
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
			})
			fake.handle("POST /app/installations/2/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
				if tc.limited {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"message":"no token"}`)
			})
			serveForkOf(t, fake, forkRepo, parentRepo)
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{parentPullJSON(22425, "Fix the popup", "popup-fix", sha, "open")})
			})
			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if err == nil || written != 0 {
				t.Fatalf("the read-through wrote %d rows, %v; want none and the mint's failure", written, err)
			}
			if _, limited := githubapp.AsRateLimit(err); limited != tc.limited {
				t.Fatalf("the read-through's error %v reads as a rate limit: %v, want %v", err, limited, tc.limited)
			}
			if row, stored := readParentRow(t, ctx, pool, parentRepo, 22425); stored {
				t.Fatalf("(%s, 22425) = %+v is stored, want nothing", parentRepo, row)
			}
		})
	}
}

// TestAMergeOfAForkHeldParentPullRequestLeavesItsInputsFresh shows that storing a merged parent's
// pull request whose head row holds the issue a read held to the fork gave it does not mark the
// delivery row's inputs stale: its fork head attributes nobody for want of trust, which is no
// reason to read the inputs again. A head row credited to nobody stays fresh as well.
func TestAMergeOfAForkHeldParentPullRequestLeavesItsInputsFresh(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 17)
	at := time.Now().Add(-time.Hour)
	for number, credited := range map[int]*string{22426: &issue, 22427: nil} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: fmt.Sprintf("%040d", number), HeadRef: "popup-fix", BaseRef: "main",
			State: "merged", IssueKey: credited, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
			Title: "Fix the popup", URL: parentURL(number), ReadVia: forkRepo, MergedAt: &at, EventAt: &at, CheckedAt: &at,
		}); err != nil {
			t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
		}
		fork := forkRepo
		inputs := attributionInputsFrom(attributionFacts{Repo: parentRepo, URL: parentURL(number), Title: "Fix the popup", HeadRef: "popup-fix"})
		inputs.HeadRepo = &fork
		if _, err := NewAttributor().storeCompletedPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: parentRepo, Number: number, Title: "Fix the popup", URL: parentURL(number), Author: "octocat",
			CreatedAt: &at, MergedAt: &at, Attribution: &inputs,
		}, &at); err != nil {
			t.Fatalf("store the merge of #%d: %v", number, err)
		}
	}
	for number, want := range map[int]bool{22426: false, 22427: false} {
		var stale bool
		if err := pool.QueryRow(ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = $1 and number = $2`,
			parentRepo, number).Scan(&stale); err != nil {
			t.Fatalf("read #%d's stale mark: %v", number, err)
		}
		if stale != want {
			t.Errorf("#%d's inputs stale = %v, want %v", number, stale, want)
		}
	}
}

// TestAParentsPullRequestEventKeepsTheAttributionItsCommitsGave shows that a parent's own
// pull_request event, whose head is the fork's and so attributes nobody, leaves the issue the
// fork's commits gave a row read via that fork, and its read_via, and records no attribution move.
// Control: a row read via another repository than the event's head is credited to nobody by the
// same event, and loses its read_via, as any event's copy clears it.
func TestAParentsPullRequestEventKeepsTheAttributionItsCommitsGave(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 11)
	const sha = "2241722417224172241722417224172241722417"
	readAt := time.Now().Add(-time.Hour)
	const before = "1111111111111111111111111111111111111111"
	for _, row := range []struct {
		number        int
		readVia, head string
	}{{22417, forkRepo, sha}, {22418, "someone/else", sha}, {22419, forkRepo, before}} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: row.number, HeadSHA: row.head, HeadRef: "popup-fix", BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: string(sourceCommitMessage), AttributionComplete: true, Title: "Fix the popup",
			URL: parentURL(row.number), ReadVia: row.readVia, EventAt: &readAt, CheckedAt: &readAt,
		}); err != nil {
			t.Fatalf("store (%s, %d): %v", parentRepo, row.number, err)
		}
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the event of a pull request whose head is a fork's paged its commit messages")
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	for _, number := range []int{22417, 22418, 22419} {
		if _, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "edited", "repo": parentRepo, "number": strconv.Itoa(number),
			"title": "Fix the popup, and its border", "body": "", "head_ref": "popup-fix", "head_repo": forkRepo,
			"head_sha": sha, "base_ref": "main", "state": "open", "merged": "false", "url": parentURL(number),
			"updated_at": time.Now().UTC().Format(time.RFC3339),
		}, number); err != nil {
			t.Fatalf("record the parent's event of #%d: %v", number, err)
		}
	}
	row, stored := readParentRow(t, ctx, pool, parentRepo, 22417)
	if !stored || creditedTo(row.issueKey) != issue || row.source != string(sourceCommitMessage) || !row.complete ||
		row.readViaText() != forkRepo || row.checkedAt == nil {
		t.Fatalf("(%s, 22417) = %q by %q, complete %v, read via %q, read at %v (stored %v); want %s by its commit trailer, complete, read via %s, read",
			parentRepo, creditedTo(row.issueKey), row.source, row.complete, row.readViaText(), row.checkedAt, stored, issue, forkRepo)
	}
	if moved, _ := readParentRow(t, ctx, pool, parentRepo, 22419); creditedTo(moved.issueKey) != issue ||
		moved.readViaText() != forkRepo || moved.headSHA != sha || moved.checkedAt != nil {
		t.Fatalf("(%s, 22419) = %q, read via %q, at %s, read at %v; want %s, read via %s, at %s, and unread: the event moved its head",
			parentRepo, creditedTo(moved.issueKey), moved.readViaText(), moved.headSHA, moved.checkedAt, issue, forkRepo, sha)
	}
	control, _ := readParentRow(t, ctx, pool, parentRepo, 22418)
	if control.issueKey != nil || control.readVia != nil {
		t.Fatalf("control (%s, 22418) = %q, read via %q; want nobody and no read_via: its read_via is not the event's head",
			parentRepo, creditedTo(control.issueKey), control.readViaText())
	}
	var moves int
	if err := pool.QueryRow(ctx, `select count(*) from events where type = $1 and payload->>'number' = '22417'`,
		AttributionEventType).Scan(&moves); err != nil {
		t.Fatalf("count the attribution moves of #22417: %v", err)
	}
	if moves != 0 {
		t.Fatalf("the event recorded %d attribution moves of #22417, want none", moves)
	}
}

// TestAStoredPassLeavesTheIssueOfAMergedParentPullRequestItsForkGave shows that the stored
// pull requests pass does not move a merged head row whose head is a fork's to nobody: its issue
// came from a read held to that fork (read_via), and the delivery row's inputs, whose fork head
// attributes nobody, follow it instead.
func TestAStoredPassLeavesTheIssueOfAMergedParentPullRequestItsForkGave(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2120
	issue := m.issues.own
	pull := firstSourcePull{
		title: "Fix the popup", branch: "popup-fix", commits: []string{"Tidy the popup"}, merged: true, headRepo: "someone/gadgets",
	}
	at := firstSourceMerged
	if err := UpsertPullRequestHead(m.ctx, m.pool, nil, PullRequestHead{
		Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", IssueKey: &issue, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
		Title: pull.title, URL: firstSourceURL(number), ReadVia: "someone/gadgets", MergedAt: &at, EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store (acme/gadgets, %d): %v", number, err)
	}
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, nil)
	before := m.moves()
	m.stored()
	m.credited(number, "the stored pass", issue)
	if after := m.moves(); !sameCounts(after, before) {
		t.Fatalf("the stored pass appended attribution moves: %v before, %v after; want none", before, after)
	}
}

func TestAForksCIRecordMarksTheIssueOfTheParentsPullRequestItReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 5)
	const sha = "7070707070707070707070707070707070707070"
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 70, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(70), ReadVia: forkRepo, EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store (%s, 70): %v", parentRepo, err)
	}
	marks := func(write string, args ...any) int {
		t.Helper()
		if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
			t.Fatalf("clear the marks: %v", err)
		}
		if _, err := pool.Exec(ctx, write, args...); err != nil {
			t.Fatalf("write %q: %v", write, err)
		}
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
			t.Fatalf("count the marks of %s: %v", issue, err)
		}
		return count
	}
	const oweCommit = `select check_states_owe_commit($1, $2)`
	if got := marks(oweCommit, forkRepo, sha); got != 1 {
		t.Errorf("a change of the fork's record at %s marked %s %d times, want once", sha, issue, got)
	}
	if got := marks(settledPullRequestOwed, forkRepo, 70); got != 1 {
		t.Errorf("the settlement of the fork's #70 marked %s %d times, want once", issue, got)
	}
	if got := marks(settledPullRequestOwed, forkRepo, 71); got != 0 {
		t.Errorf("the settlement of the fork's #71 marked %s %d times, want none: no row holds it", issue, got)
	}
	if got := marks(settledPullRequestOwed, "other/fork", 70); got != 0 {
		t.Errorf("the settlement of other/fork#70 marked %s %d times, want none: the row is read through %s", issue, got, forkRepo)
	}
	if got := marks(oweCommit, "other/fork", sha); got != 0 {
		t.Errorf("a change of other/fork's record at %s marked %s %d times, want none: the row is read through %s", sha, issue, got, forkRepo)
	}
	if got := marks(oweCommit, forkRepo, "7171717171717171717171717171717171717171"); got != 0 {
		t.Errorf("a change of the fork's record at another commit marked %s %d times, want none", issue, got)
	}
}

func TestTheNewestHeadOfAParentsPullRequestIsTheForksCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 6)
	const head, merge = "8080808080808080808080808080808080808080", "8181818181818181818181818181818181818181"
	at := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 80, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "merged",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(80), ReadVia: forkRepo, MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store (%s, 80): %v", parentRepo, err)
	}
	newest, found, err := NewestPullRequestHead(ctx, pool, issue, HeadAnswers{})
	if err != nil || !found || newest.Repo != forkRepo || newest.Number != 80 || newest.HeadSHA != head {
		t.Fatalf("the newest head of %s = %+v (found %v, %v), want #80 at %s of %s", issue, newest, found, err, head, forkRepo)
	}
}

func TestTheMoveLeavesARowReplacedDuringItsGuardRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 7)
	readAt := time.Now().Add(-48 * time.Hour)
	storeForkKeyedRow(t, ctx, pool, 90, "https://github.com/acme/widgets/pull/90", "open", issue, readAt)
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	if moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 90, urlRepo: parentRepo}); err != nil || moved {
		t.Fatalf("move (%s, 90) = %v, %v; want no move and no error", forkRepo, moved, err)
	}
	if _, held := readParentRow(t, ctx, pool, parentRepo, 90); held {
		t.Fatalf("(%s, 90) was moved to %s, though its url names its own repository", forkRepo, parentRepo)
	}
	if row, held := readParentRow(t, ctx, pool, forkRepo, 90); !held || row.readVia != nil {
		t.Fatalf("(%s, 90) = %+v (held %v), want it as stored", forkRepo, row, held)
	}
}

// TestAnIssueThatLinksAParentsPullRequestHoldsItsHead shows that an issue whose external link names
// a parent's pull request holds that pull request's head, also once a fork's commit read keyed it
// under the parent with a read_via and credited it to nobody: the link is matched by the row's own
// key. Control: an issue whose link names another repository's pull request of the same number
// holds no head of the parent's row.
func TestAnIssueThatLinksAParentsPullRequestHoldsItsHead(t *testing.T) {
	t.Parallel()
	const siblingRepo = "sibling/widgets"
	pool, ctx := deliveryTestPool(t)
	linker, forkLinker := seedHeadIssue(t, ctx, pool, 12), seedHeadIssue(t, ctx, pool, 13)
	const head = "9797979797979797979797979797979797979797"
	at := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 97, HeadSHA: head, HeadRef: "popup-fix", BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), AttributionComplete: true, Title: "Fix the popup",
		URL: parentURL(97), ReadVia: forkRepo, EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store (%s, 97): %v", parentRepo, err)
	}
	for issue, url := range map[string]string{linker: parentURL(97), forkLinker: "https://github.com/" + siblingRepo + "/pull/97"} {
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
			t.Fatalf("link %s to %s: %v", issue, url, err)
		}
	}
	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, linker, HeadAnswers{})
	if err != nil {
		t.Fatalf("read the heads of %s: %v", linker, err)
	}
	if len(heads) != 1 || heads[0].Number != 97 || heads[0].HeadSHA != head || !strings.EqualFold(heads[0].LinkedRepo, parentRepo) {
		t.Fatalf("%s holds %+v, want the one head of %s#97 it links, at %s", linker, heads, parentRepo, head)
	}
	forkHeads, err := NewAttributor().HeadsAttributedTo(ctx, pool, forkLinker, HeadAnswers{})
	if err != nil {
		t.Fatalf("read the heads of %s: %v", forkLinker, err)
	}
	if len(forkHeads) != 0 {
		t.Fatalf("control: %s holds %+v, want none: its link names %s#97, the same number of another repository, which no row is", forkLinker, forkHeads, siblingRepo)
	}
}

// TestAParentsMergeIsNoMergeOfTheForkAndALinkedHead shows that a parent's merged pull request read
// via the fork is no merge of the issue that holds it, and that an issue linking the parent's pull
// request holds its head in the shape the holder's attributed head has: the fork as the commit's
// repository and the parent as the pull request's. Control: an issue whose link names the fork's
// pull request of the same number holds no head of it.
func TestAParentsMergeIsNoMergeOfTheForkAndALinkedHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	holder, linker, forkLinker := seedHeadIssue(t, ctx, pool, 8), seedHeadIssue(t, ctx, pool, 9), seedHeadIssue(t, ctx, pool, 10)
	const head, merge = "9595959595959595959595959595959595959595", "9696969696969696969696969696969696969696"
	at := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 95, HeadSHA: head, HeadRef: "legion/" + holder, BaseRef: "main", State: "merged",
		IssueKey: &holder, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(95), ReadVia: forkRepo, MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store (%s, 95): %v", parentRepo, err)
	}
	for issue, url := range map[string]string{linker: parentURL(95), forkLinker: "https://github.com/" + forkRepo + "/pull/95"} {
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
			t.Fatalf("link %s to %s: %v", issue, url, err)
		}
	}
	merges, err := NewAttributor().MergeOfIssue(ctx, pool, holder, HeadAnswers{})
	if err != nil || len(merges) != 0 {
		t.Fatalf("the merges of %s = %+v, %v; want none: the merge is the parent's", holder, merges, err)
	}
	headsOf := func(issue string) []AttributedHead {
		t.Helper()
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
		if err != nil {
			t.Fatalf("read the heads of %s: %v", issue, err)
		}
		return heads
	}
	held, linked := headsOf(holder), headsOf(linker)
	if len(held) != 1 || len(linked) != 1 || linked[0].Number != 95 || linked[0].HeadSHA != head {
		t.Fatalf("%s holds %+v and %s holds %+v, want each the one head of %s#95", holder, held, linker, linked, parentRepo)
	}
	t.Run("the linked head's repositories are the attributed head's", func(t *testing.T) {
		if linked[0].Repo != held[0].Repo || linked[0].PullRepo != held[0].PullRepo || held[0].Repo != forkRepo || held[0].PullRepo != parentRepo {
			t.Errorf("the linked head names %q and %q, the attributed one %q and %q; want both %s, the commit's, and %s, the pull request's",
				linked[0].Repo, linked[0].PullRepo, held[0].Repo, held[0].PullRepo, forkRepo, parentRepo)
		}
	})
	if heads := headsOf(forkLinker); len(heads) != 0 {
		t.Fatalf("control: %s holds %+v, want none: its link names %s#95, the fork's same number", forkLinker, heads, forkRepo)
	}
}

func storeParentRow(t *testing.T, ctx context.Context, pool *store.Pool, number int, head, issue string, readAt time.Time) {
	t.Helper()
	updated := time.Date(2026, 12, 10, 5, 13, 17, 0, time.UTC)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(number), ReadVia: forkRepo, EventAt: &updated, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
	}
}

func TestTheHeadPassLeavesOutAParentsPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	stamped := time.Now().Add(-2 * time.Hour)
	rows := []struct {
		repo    string
		number  int
		state   string
		readVia string
		read    *time.Time
		rule    int
	}{
		{parentRepo, 80, "open", forkRepo, nil, AttributionRuleVersion},
		{parentRepo, 81, "merged", forkRepo, nil, AttributionRuleVersion},
		{parentRepo, 82, "open", forkRepo, &stamped, AttributionRuleVersion - 1},
		{forkRepo, 83, "open", "", nil, AttributionRuleVersion},
		{forkRepo, 84, "merged", "", nil, AttributionRuleVersion},
		{forkRepo, 85, "open", "", &stamped, AttributionRuleVersion - 1},
	}
	for _, row := range rows {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
				attribution_source, title, url, read_via, event_at, checked_at, attribution_rule)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, 'branch', 'the work', $6, nullif($7, ''), $8, $9, $10)
		`, row.repo, row.number, fmt.Sprintf("%040x", row.number), row.state, issue,
			fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, row.number), row.readVia, stamped, row.read, row.rule); err != nil {
			t.Fatalf("store (%s, %d): %v", row.repo, row.number, err)
		}
	}

	stale, err := ListStalePullRequestHeads(ctx, pool, 100)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	offered := map[int]bool{}
	for _, head := range stale {
		offered[head.Number] = true
	}
	for _, number := range []int{83, 84, 85} {
		if !offered[number] {
			t.Fatalf("control: the head pass is not offered (%s, %d), which has no read_via; the query sees none of these rows", forkRepo, number)
		}
	}
	for _, number := range []int{80, 81, 82} {
		if offered[number] {
			t.Errorf("the head pass is offered (%s, %d), a parent's pull request read through %s", parentRepo, number, forkRepo)
		}
	}
}

func TestAFailedInstallationLookupOfAParentSkipsOnlyItsAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		suspended    bool
		status       int
		parentStatus int
		wantKey      string
		wantVia      string
	}{
		{name: "a failed lookup", status: http.StatusInternalServerError},
		{name: "a failed read of the fork's parent", parentStatus: http.StatusInternalServerError},
		{name: "a suspended installation", suspended: true, wantKey: parentRepo, wantVia: forkRepo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const sha = "6060606060606060606060606060606060606060"
			fake := newFakeGitHub(t)
			switch {
			case tc.suspended:
				fake.suspendInstallation(parentRepo)
			case tc.status != 0:
				fake.answerInstallation(parentRepo, tc.status)
			default:
				fake.answerInstallation(parentRepo, http.StatusNotFound)
			}
			if tc.parentStatus != 0 {
				fake.handle("GET /repos/"+forkRepo, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.parentStatus)
					fmt.Fprint(w, `{"message":"Server Error"}`)
				})
			} else {
				serveForkOf(t, fake, forkRepo, parentRepo)
			}
			own := parentPullJSON(61, "the work", "legion/"+issue, sha, "open")
			own["html_url"] = fmt.Sprintf("https://github.com/%s/pull/61", forkRepo)
			own["base"].(map[string]any)["repo"] = map[string]any{"full_name": forkRepo}
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{parentPullJSON(60, "the work", "legion/"+issue, sha, "open"), own})
			})

			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if tc.wantKey == "" && err == nil {
				t.Fatal("the read-through reported a complete discovery after a transient lookup failure")
			}
			if tc.wantKey != "" && err != nil {
				t.Fatalf("the read-through answered %v for a suspended installation, want no error", err)
			}
			if row, held := readParentRow(t, ctx, pool, forkRepo, 61); !held || creditedTo(row.issueKey) != issue {
				t.Fatalf("the fork's own (%s, 61) = %+v (held %v), want it stored as %s", forkRepo, row, held, issue)
			}
			if tc.wantKey == "" {
				if written != 1 {
					t.Fatalf("the read-through wrote %d rows, want 1: the parent's answer is skipped", written)
				}
				for _, repo := range []string{forkRepo, parentRepo} {
					if row, held := readParentRow(t, ctx, pool, repo, 60); held {
						t.Fatalf("a row is stored as (%s, 60): %+v; want none, its lookup failed", repo, row)
					}
				}
				return
			}
			if written != 2 {
				t.Fatalf("the read-through wrote %d rows, want 2", written)
			}
			row, held := readParentRow(t, ctx, pool, tc.wantKey, 60)
			if !held || row.readViaText() != tc.wantVia {
				t.Fatalf("(%s, 60) = %+v (held %v), want it read via %q", tc.wantKey, row, held, tc.wantVia)
			}
		})
	}
}

func TestARateLimitOnTheParentsReadsStopsTheReadThrough(t *testing.T) {
	t.Parallel()
	limit := func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}
	for _, tc := range []struct {
		name          string
		limitsParent  bool
		limitsInstall bool
	}{
		{name: "the read of the fork's parent", limitsParent: true},
		{name: "the installation lookup of the parent", limitsInstall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const sha = "6262626262626262626262626262626262626262"
			fake := newFakeGitHub(t)
			var parentReads, lookups atomic.Int32
			fake.handle("GET /repos/"+forkRepo, func(w http.ResponseWriter, _ *http.Request) {
				parentReads.Add(1)
				if tc.limitsParent {
					limit(w)
					return
				}
				mustEncode(t, w, map[string]any{"full_name": forkRepo, "fork": true, "parent": map[string]any{"full_name": parentRepo}})
			})
			fake.handle("GET /repos/"+parentRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
				lookups.Add(1)
				if tc.limitsInstall {
					limit(w)
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			})
			own := parentPullJSON(61, "the work", "legion/"+issue, sha, "open")
			own["html_url"] = fmt.Sprintf("https://github.com/%s/pull/61", forkRepo)
			own["base"].(map[string]any)["repo"] = map[string]any{"full_name": forkRepo}
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{own,
					parentPullJSON(66, "the work", "legion/"+issue, sha, "open"),
					parentPullJSON(67, "the work", "legion/"+issue, sha, "open")})
			})

			_, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if _, limited := githubapp.AsRateLimit(err); !limited {
				t.Fatalf("the read-through answered %v; want the rate limit, so its caller does not complete its claim", err)
			}
			if row, held := readParentRow(t, ctx, pool, forkRepo, 61); !held || creditedTo(row.issueKey) != issue {
				t.Fatalf("control: the fork's own (%s, 61), named before the limit, = %+v (held %v), want it stored as %s", forkRepo, row, held, issue)
			}
			for _, number := range []int{66, 67} {
				for _, repo := range []string{forkRepo, parentRepo} {
					if row, held := readParentRow(t, ctx, pool, repo, number); held {
						t.Errorf("a row is stored as (%s, %d): %+v; want none, the read stopped at the limit", repo, number, row)
					}
				}
			}
			if got := parentReads.Load(); got != 1 {
				t.Errorf("the read asked for the parent of %s %d times, want once: it stops at the limit", forkRepo, got)
			}
			if want := map[bool]int32{true: 1, false: 0}[tc.limitsInstall]; lookups.Load() != want {
				t.Errorf("the read looked up the installation of %s %d times, want %d", parentRepo, lookups.Load(), want)
			}
		})
	}
}

func TestAParentPullRequestIsCreditedByNoTextItsMaintainersEdit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	branched, cited := seedHeadIssue(t, ctx, pool, 3), seedHeadIssue(t, ctx, pool, 5)
	const citedIssue = "https://github.com/acme/widgets/issues/77"
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, cited, citedIssue); err != nil {
		t.Fatalf("link %s to %s: %v", cited, citedIssue, err)
	}
	const parentHead, ownHead = "4040404040404040404040404040404040404040", "4141414141414141414141414141414141414141"
	edited := func(pull map[string]any) map[string]any {
		pull["title"], pull["body"] = cited+": the popup", "Fixes "+citedIssue+"\n\nDispatch: "+cited
		return pull
	}
	own := edited(parentPullJSON(41, "", "legion/"+branched, ownHead, "open"))
	own["html_url"] = fmt.Sprintf("https://github.com/%s/pull/41", forkRepo)
	own["base"].(map[string]any)["repo"] = map[string]any{"full_name": forkRepo}
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("sha") {
		case parentHead:
			mustEncode(t, w, []any{edited(parentPullJSON(40, "", "legion/"+branched, parentHead, "open"))})
		case ownHead:
			mustEncode(t, w, []any{own})
		default:
			mustEncode(t, w, []any{})
		}
	})
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{parentRepo + "#40": edited(parentPullJSON(40, "", "legion/"+branched, parentHead, "open"))})
	client := fake.newTestClient()
	for _, commit := range []string{parentHead, ownHead} {
		if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, commit, time.Now()); err != nil {
			t.Fatalf("read through the fork's commit %s: %v", commit, err)
		}
	}
	if row, held := readParentRow(t, ctx, pool, forkRepo, 41); !held || creditedTo(row.issueKey) != cited || row.source != string(sourceGitHubIssueLink) {
		t.Fatalf("control: the fork's own (%s, 41) = %+v (held %v), want %s by the body's citation (%s)", forkRepo, row, held, cited, sourceGitHubIssueLink)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 40); !held || creditedTo(row.issueKey) != branched || row.source != string(sourceBranch) {
		t.Fatalf("the read-through stored (%s, 40) = %+v (held %v), want %s by its branch", parentRepo, row, held, branched)
	}

	if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = $3 where repo = $1 and number = $2`,
		parentRepo, 40, time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatalf("age the read of (%s, 40): %v", parentRepo, err)
	}
	if err := NewReconcile(pool, client, nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
		t.Fatalf("read the parent pull requests: %v", err)
	}
	if got := reads.of(parentRepo + "#40"); len(got) != 1 {
		t.Fatalf("the timer read %s#40 %d times, want once", parentRepo, len(got))
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 40); creditedTo(row.issueKey) != branched || row.source != string(sourceBranch) {
		t.Fatalf("after the timer's read (%s, 40) = %s by %q, want %s by its branch", parentRepo, creditedTo(row.issueKey), row.source, branched)
	}
}

// An event of the parent whose head is not the fork the row is read via (these writes name no
// forkHead, as the intake's write of a head in the parent itself does) clears the row's read_via;
// TestAParentsPullRequestEventKeepsTheAttributionItsCommitsGave covers an event whose head is it.
func TestAnEventOfTheParentClearsItsReadVia(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	readAgo := time.Now().Add(-2 * time.Hour)
	headOf := func(number int) string { return fmt.Sprintf("%040x", number) }
	for _, number := range []int{70, 71} {
		storeParentRow(t, ctx, pool, number, headOf(number), issue, readAgo)
	}
	eventAt := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	event := func(number int) error {
		return UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: headOf(number), HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
			AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work", URL: parentURL(number),
			EventAt: &eventAt, CheckedAt: &eventAt, FromEvent: true,
		})
	}

	if err := event(70); err != nil {
		t.Fatalf("write the parent's event of #70: %v", err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 70); !held || row.readVia != nil {
		t.Fatalf("after the parent's event (%s, 70) = %+v (held %v), want it read via none", parentRepo, row, held)
	}

	fake := newFakeGitHub(t)
	reads := &parentReads{}
	answered := parentPullJSON(71, "the work", "legion/"+issue, headOf(71), "open")
	answered["updated_at"] = "2026-12-14T00:00:01Z"
	fake.handle("GET /repos/upstream/widgets/pulls/71", func(w http.ResponseWriter, r *http.Request) {
		reads.add(parentRepo+"#71", installationIDFromToken(r))
		if err := event(71); err != nil {
			t.Errorf("write the parent's event of #71 during the refresh's read: %v", err)
		}
		mustEncode(t, w, answered)
	})
	if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
		t.Fatalf("read the parent pull requests: %v", err)
	}
	if got := reads.of(parentRepo + "#71"); len(got) != 1 || got[0] != 1 {
		t.Fatalf("control: the timer read %s#71 with installations %v, want once with the fork's, 1", parentRepo, got)
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, 71)
	if !held || row.readVia != nil {
		t.Fatalf("after a refresh the parent's event overtook, (%s, 71) = %+v (held %v), want it read via none", parentRepo, row, held)
	}
	if row.checkedAt != nil {
		t.Fatalf("a refresh the parent's event overtook left (%s, 71) read at %v, want it unread for the next pass", parentRepo, row.checkedAt)
	}
}

func TestARenamedForkKeepsItsParentPullRequestsIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const head = "7272727272727272727272727272727272727272"
	storeParentRow(t, ctx, pool, 72, head, issue, time.Now().Add(-2*time.Hour))
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	renamed := parentPullJSON(72, "the work", "legion/"+issue, head, "open")
	renamed["head"].(map[string]any)["repo"] = map[string]any{"full_name": "acme/omp"}
	renamed["updated_at"] = "2026-12-14T00:00:00Z"
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{parentRepo + "#72": renamed})

	if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
		t.Fatalf("read the parent pull requests: %v", err)
	}
	if got := reads.of(parentRepo + "#72"); len(got) != 1 {
		t.Fatalf("control: the timer read %s#72 %d times, want once", parentRepo, len(got))
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, 72)
	if !held || creditedTo(row.issueKey) != issue || row.source != string(sourceBranch) || row.readViaText() != forkRepo {
		t.Fatalf("after the read of the renamed fork's head (%s, 72) = %s by %q, read via %q (held %v); want %s by its branch, read via %s",
			parentRepo, creditedTo(row.issueKey), row.source, row.readViaText(), held, issue, forkRepo)
	}
}

func TestAParentsPullRequestAndTheForksOwnOfOneNumberAreTwoHeadsInOneOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Date(2026, 12, 10, 5, 13, 17, 0, time.UTC)
	const low, high = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0", "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	for _, tc := range []struct {
		name                string
		number              int
		ownHead, parentHead string
	}{
		{"one head", 50, low, low},
		{"the parent's head sorts first", 51, high, low},
		{"the fork's head sorts first", 52, low, high},
	} {
		issue := seedHeadIssue(t, ctx, pool, tc.number)
		for _, row := range []struct{ repo, readVia, head string }{{forkRepo, "", tc.ownHead}, {parentRepo, forkRepo, tc.parentHead}} {
			merge := fmt.Sprintf("%038x%02d", tc.number, len(row.readVia))
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: row.repo, Number: tc.number, HeadSHA: row.head, HeadRef: "legion/" + issue, BaseRef: "main", State: "merged",
				IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
				URL: fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, tc.number), ReadVia: row.readVia,
				MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
			}); err != nil {
				t.Fatalf("%s: store (%s, %d): %v", tc.name, row.repo, tc.number, err)
			}
		}
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
		if err != nil {
			t.Fatalf("%s: read the heads of %s: %v", tc.name, issue, err)
		}
		ranks := map[string]int{}
		for _, head := range heads {
			ranks[head.PullRepo] = head.MergeRank
		}
		if len(heads) != 2 || ranks[""] != 1 || ranks[parentRepo] != 2 {
			t.Errorf("%s: the heads of %s = %+v, want the fork's own #%d ranked 1 and the parent's ranked 2", tc.name, issue, heads, tc.number)
		}
	}
}
