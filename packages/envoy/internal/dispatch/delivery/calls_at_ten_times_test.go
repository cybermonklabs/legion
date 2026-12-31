package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	callsRepo         = "acme/widgets"
	openPulls         = 1707
	openPullsInAll    = 3500
	approvedPer1100   = 578
	parentPullsPer100 = 1
	headSHAOf         = `lpad(to_hex(n), 40, '0')`

	unreadHeadsAPassPer100000 = 139
)

func approvedPull(n int) bool { return n*approvedPer1100%1100 < approvedPer1100 }

type readinessShares struct {
	name                                string
	named, candidates, over100, over200 int
}

var installationReadinessShares = []readinessShares{
	{name: "no head has over 100 check runs", named: 94, candidates: 21},
	{name: "42 of 100 heads have over 100 check runs", named: 66, candidates: 17, over100: 42, over200: 3},
}

func (s readinessShares) candidate(n int) bool { return n*s.candidates%100 < s.candidates }

func (s readinessShares) checkPages(n int) int {
	switch place := (n - 1 + (n-1)/100*7) * 61 % 100; {
	case place < s.over200:
		return 3
	case place < s.over100:
		return 2
	}
	return 1
}

type gitHubCalls struct{ rest, graphQL int }

type gitHubCallCounts struct {
	mu        sync.Mutex
	of        map[string]gitHubCalls
	fileLists *regexp.Regexp
	listCalls int
}

var fileListCall = regexp.MustCompile(`/pulls/\d+(/files)?$`)

func (c *gitHubCallCounts) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	signedByTheApp := strings.HasPrefix(request.Header.Get("Authorization"), "Bearer eyJ")
	if signedByTheApp || err == nil && response.StatusCode == http.StatusNotModified {
		return response, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fileLists != nil && c.fileLists.MatchString(request.URL.Path) {
		c.listCalls++
		return response, err
	}
	if c.of == nil {
		c.of = map[string]gitHubCalls{}
	}
	caller := githubrate.CallerOf(request.Context())
	calls := c.of[caller]
	if githubtest.Path(request.URL.Path) == "/graphql" {
		calls.graphQL++
	} else {
		calls.rest++
	}
	c.of[caller] = calls
	return response, err
}

func (c *gitHubCallCounts) client(fake *fakeGitHub, options ...githubapp.Option) *githubapp.Client {
	return fake.newHoldingClient(append(options, githubapp.WithHTTPClient(&http.Client{Transport: c}))...)
}

func (c *gitHubCallCounts) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.of)
	c.listCalls = 0
}

func (c *gitHubCallCounts) requireNoRESTFileLists(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listCalls != 0 {
		t.Errorf("%d REST calls for file lists, want none: GraphQL answers each list whole", c.listCalls)
	}
}

func requireRenewedLists(t *testing.T, r *WindowReconcile, lists int) {
	t.Helper()
	var renewed int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_files where additions = 1 and read_at > clock_timestamp() - $1::interval`,
		windowFileMaxAge).Scan(&renewed); err != nil || renewed != lists {
		t.Errorf("%d lists are renewed, %v; want %d", renewed, err, lists)
	}
}

func (c *gitHubCallCounts) log(t *testing.T, unit string, open int, callers ...string) map[string]gitHubCalls {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, caller := range callers {
		line, err := json.Marshal(struct {
			Caller  string `json:"caller"`
			Unit    string `json:"unit"`
			Open    int    `json:"open"`
			REST    int    `json:"rest"`
			GraphQL int    `json:"graphql"`
		}{caller, unit, open, c.of[caller].rest, c.of[caller].graphQL})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s", line)
	}
	for caller, calls := range c.of {
		if !slices.Contains(callers, caller) {
			t.Errorf("%s made %d REST and %d GraphQL calls, and the test prints no line for it", caller, calls.rest, calls.graphQL)
		}
	}
	return maps.Clone(c.of)
}

func atTenTimes(t *testing.T, count func(t *testing.T, open int)) {
	t.Helper()
	atSizes(t, []int{openPulls, 10 * openPulls}, count)
}

func atTenTimesInAll(t *testing.T, count func(t *testing.T, open int)) {
	t.Helper()
	atSizes(t, []int{openPulls, 10 * openPulls, openPullsInAll, 10 * openPullsInAll}, count)
}

func atTenTimesOfEachInstallation(t *testing.T, count func(t *testing.T, shares readinessShares, open int)) {
	t.Helper()
	for _, shares := range installationReadinessShares {
		t.Run(shares.name, func(t *testing.T) {
			t.Parallel()
			atTenTimes(t, func(t *testing.T, open int) { count(t, shares, open) })
		})
	}
}

func atSizes(t *testing.T, sizes []int, count func(t *testing.T, open int)) {
	t.Helper()
	for _, open := range sizes {
		t.Run(fmt.Sprintf("%d open", open), func(t *testing.T) {
			t.Parallel()
			count(t, open)
		})
	}
}

func seedHeads(t *testing.T, ctx context.Context, pool *store.Pool, insert string, args ...any) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, insert, args...); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `analyze pull_request_heads`); err != nil {
		t.Fatal(err)
	}
}

func seedOpenHeads(t *testing.T, ctx context.Context, pool *store.Pool, open int) {
	t.Helper()
	seedHeads(t, ctx, pool, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, $2::integer) n
		on conflict (repo, number) do nothing`, callsRepo, open)
}

func copyReadPull(t *testing.T, ctx context.Context, pool *store.Pool, read int, others []int) {
	t.Helper()
	for _, table := range []string{"pull_request_window_facts", "pull_request_reviews"} {
		copied, err := pool.Exec(ctx, fmt.Sprintf(`
			insert into %[1]s
			select c.* from %[1]s r cross join unnest($2::integer[]) n
			cross join lateral jsonb_populate_record(null::%[1]s, replace(to_jsonb(r)::text, 'head-' || $1::integer, 'head-' || n)::jsonb
				|| jsonb_build_object('number', n, 'review_id', n, 'approval_check_run_id', n)) c
			where r.number = $1`, table), read, others)
		if err != nil || copied.RowsAffected() != int64(len(others)) {
			t.Fatalf("copied %d rows of %s for %d pull requests: %v", copied.RowsAffected(), table, len(others), err)
		}
	}
}

type countedWindow struct {
	r      *WindowReconcile
	fake   *windowTestGitHub
	counts *gitHubCallCounts
	pulls  []map[string]any
}

func newCountedWindow(t *testing.T, open int) countedWindow {
	t.Helper()
	ctx := t.Context()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clock, callsRepo)
	counts := &gitHubCallCounts{fileLists: fileListCall}
	r.github = counts.client(fake.app, githubapp.WithRateLimitClock(clock))
	r.WithApprovalCheck(windowTestApprovalCheck)
	seedOpenHeads(t, ctx, r.pool, open)
	pulls := make([]map[string]any, 0, open)
	var approved []int
	for n := 1; n <= open; n++ {
		head := fmt.Sprintf("head-%d", n)
		pull := windowTestPull(n, "main")
		pull["mergeable"] = "MERGEABLE"
		pull["commits"] = approvalCheckAnswer(head)
		pull["changedFiles"], pull["additions"], pull["deletions"] = 1, 1, 0
		pull["files"] = map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
			"nodes": []any{map[string]any{"path": "a.go", "changeType": "MODIFIED"}}}
		if approvedPull(n) {
			approved = append(approved, n)
			fake.direct[n] = pull
			pull["commits"] = approvalCheckAnswer(head, approvalCheckSuite(windowTestApprovalCheck.AppID, head, approvalCheckRun(int64(n), "success")))
		} else {
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		}
		fake.rest[n] = map[string]any{"number": n, "state": "open", "changed_files": 1,
			"head": map[string]any{"sha": head, "ref": fmt.Sprintf("branch-%d", n)}, "base": map[string]any{"ref": "main"}}
		pulls = append(pulls, pull)
	}
	fake.readinessBranchRules = []any{windowCodeOwnersRule}
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !strings.Contains(query, "object(expression:") {
			return false
		}
		base := fake.base
		if base == "" {
			base = "base"
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1}, "repository": map[string]any{
			"root": map[string]any{"oid": base}, "b": map[string]any{"__typename": "Blob", "text": "* @alice\n"}}}})
		return true
	}
	fake.app.handle("GET /repos/{owner}/{repo}/pulls/{number}/files", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"filename": "a.go", "status": "modified", "changes": 1}})
	})
	fake.pulls = pulls[approved[0]-1 : approved[0]]
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	copyReadPull(t, ctx, r.pool, approved[0], approved[1:])
	if _, err := r.pool.Exec(ctx, `
			insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
			select $1, n, 'head-' || n, 'main', '{a.go}', '', clock_timestamp() - ($2::interval + $3::interval) * place / cardinality($4::integer[])
			from unnest($4::integer[]) with ordinality listed(n, place)
			on conflict (repo, number) do update set read_at = excluded.read_at,
				changed_files = excluded.changed_files, additions = excluded.additions, deletions = excluded.deletions`,
		callsRepo, windowFileMaxAge, WindowReconcileInterval, approved); err != nil {
		t.Fatal(err)
	}
	counts.reset()
	return countedWindow{r, fake, counts, pulls}
}

// TestTheWindowsCompleteReadCallsAtTenTimes counts a pass that reads every open pull request. Its lines
// hold no REST call for a file list, since the budget table counts those by their cause, so it checks
// apart that there is none. It seeds the heads without their triggers, whose work for one row grows with
// the table, and copies the rows of one approved pull request to the others: a pass writes one pull
// request at a time, and over all of them it takes half of the test's minute.
func TestTheWindowsCompleteReadCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	atTenTimes(t, func(t *testing.T, open int) {
		ctx := t.Context()
		w := newCountedWindow(t, open)
		r, fake := w.r, w.fake
		fake.mu.Lock()
		fake.base = "base-2"
		fake.pulls = w.pulls
		for _, pull := range w.pulls {
			pull["mergeable"] = "UNKNOWN"
		}
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		var base string
		var unknownReads int64
		if err := r.pool.QueryRow(ctx, `select base_sha, mergeable_unknown_reads from merge_window_repositories where repo = $1`, callsRepo).
			Scan(&base, &unknownReads); err != nil || base != "base-2" || unknownReads != 1 {
			t.Fatalf("the pass recorded the base %q and %d reads that GitHub answered UNKNOWN, %v; want the pushed base, read whole once", base, unknownReads, err)
		}
		counted := w.counts.log(t, "pass", open, mergewindow.GitHubCaller, mergewindow.GitHubListCaller)
		if list := counted[mergewindow.GitHubListCaller]; list.graphQL < (open+99)/100 {
			t.Errorf("a pass read %d open pull requests in %d queries", open, list.graphQL)
		}
		w.counts.requireNoRESTFileLists(t)
		requireRenewedLists(t, r, windowAgedFileReads)
	})
}

func TestTheWindowsRefreshCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	for _, event := range []struct {
		name  string
		owe   func(t *testing.T, w countedWindow, number int)
		done  string
		lists int
	}{
		{"after an approval", func(t *testing.T, w countedWindow, number int) {
			approved := w.pulls[number-1]
			approved["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{windowReviewNode("alice", number, number)}}
			w.fake.direct[number] = approved
			recordWindowApproval(t, w.r, "alice", number, number)
		}, `select exists (select from pull_request_reviews where repo = $1 and number = $2 and write_access)`, 1},
		{"after a queue move", func(t *testing.T, w countedWindow, number int) {
			head := fmt.Sprintf("head-%d", number)
			w.fake.queue = []any{windowQueueEntryNode("group", number, head, "AWAITING_CHECKS", 1)}
			recordWindowPayload(t, t.Context(), w.r.pool, map[string]any{"kind": "pr", "action": "enqueued", "number": fmt.Sprint(number), "head_sha": head})
		}, `select queued from pull_request_window_facts where repo = $1 and number = $2`, 0},
	} {
		t.Run(event.name, func(t *testing.T) {
			t.Parallel()
			atTenTimes(t, func(t *testing.T, open int) {
				w := newCountedWindow(t, open)
				number := open
				for approvedPull(number) {
					number--
				}
				event.owe(t, w, number)
				if err := w.r.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				var done bool
				if err := w.r.pool.QueryRow(t.Context(), event.done, callsRepo, number).Scan(&done); err != nil || !done {
					t.Fatalf("the refresh left #%d unread: %v", number, err)
				}
				w.counts.log(t, "event", open, mergewindow.GitHubCaller)
				w.counts.requireNoRESTFileLists(t)
				requireRenewedLists(t, w.r, event.lists)
			})
		})
	}
}

// TestTheWindowsReadinessReadCallsAtTenTimes sweeps with the shares of each of production's two
// installations. A task names as many of 100 open pull requests as can be: the part of the installation's
// largest repository that belongs to an open issue. Further pages of check runs are read for the
// candidates alone. The triggers of the facts send nothing to GitHub and take more than half of a sweep's
// time, so they are off.
func TestTheWindowsReadinessReadCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	atTenTimesOfEachInstallation(t, func(t *testing.T, shares readinessShares, open int) {
		ctx := t.Context()
		clock := censusPacingClock{clocktest.New(windowTestStart)}
		r, fake := newReadinessTestReconcileWithClock(t, clock)
		var counts gitHubCallCounts
		r.github = counts.client(fake.app, githubapp.WithRateLimitClock(clock))
		seedOpenHeads(t, ctx, r.pool, open)
		fake.pulls = make([]map[string]any, 0, open)
		fake.readinessPages = map[string]map[string]any{}
		for n := 1; n <= open; n++ {
			head, merge := fmt.Sprintf("head-%d", n), fmt.Sprintf("merge-%d", n)
			pull := windowTestPull(n, "main")
			pull["mergeable"], pull["reviewDecision"] = "MERGEABLE", "REVIEW_REQUIRED"
			pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
			pull["potentialMergeCommit"] = map[string]any{"oid": merge, "statusCheckRollup": nil,
				"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
			if shares.candidate(n) {
				pull["reviewDecision"] = "APPROVED"
				checks := []string{"ci-ok"}
				for page := range shares.checkPages(n) - 1 {
					checks = append(checks, fmt.Sprintf("optional-%d", page+1))
				}
				for place, name := range checks {
					page := map[string]any{"commit": map[string]any{"oid": head}, "contexts": map[string]any{"totalCount": len(checks),
						"pageInfo": map[string]any{"hasNextPage": place+1 < len(checks), "endCursor": fmt.Sprint(place + 1)},
						"nodes": []any{map[string]any{"id": fmt.Sprintf("%d:%d", n, place), "__typename": "CheckRun",
							"databaseId": n*10 + place, "name": name, "status": "COMPLETED", "conclusion": "SUCCESS"}}}}
					if place == 0 {
						pull["statusCheckRollup"] = page
					} else {
						fake.readinessPages[head+":"+fmt.Sprint(place)] = page
					}
				}
			}
			fake.pulls = append(fake.pulls, pull)
			fake.direct[n] = pull
		}
		if _, err := r.pool.Exec(ctx, `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', 'base', '{ci-ok}', now())`, callsRepo); err != nil {
			t.Fatal(err)
		}
		seedLinkIssues(t, ctx, r.pool, 1)
		if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{callsRepo}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `insert into workflow_task_slots (issue_key, task_key, task_id) values ('LINK-1', 'default/work', 'work')`); err != nil {
			t.Fatal(err)
		}
		seedHeads(t, ctx, r.pool, `
			insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			select $1, n, 'LINK-1', 'default/work' from generate_series(1, $2::integer) n where n % 100 < $3`, callsRepo, open, shares.named)
		var reviewed []int
		for n := 1; n <= open; n++ {
			if n%100 < shares.named {
				reviewed = append(reviewed, n)
			}
		}
		startReadinessReviews(t, r, reviewed...)
		if _, err := r.pool.Exec(ctx, `alter table pull_request_window_facts disable trigger user`); err != nil {
			t.Fatal(err)
		}
		if err := r.sweepGitHubReadiness(ctx); err != nil {
			t.Fatal(err)
		}
		counted := counts.log(t, "pass", open, mergewindow.GitHubCaller)
		const most = 26
		if queries, least := counted[mergewindow.GitHubCaller].graphQL, min(open/100*shares.named/windowReadinessCheckBatch, most); queries < least || queries > most {
			t.Errorf("a sweep of %d pull requests, %d of 100 named by a task, sent %d queries, want %d to %d", open, shares.named, queries, least, most)
		}
	})
}

func TestTheParentPullRequestReadCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	atTenTimesInAll(t, func(t *testing.T, open int) {
		pool, ctx := deliveryTestPool(t)
		fake := newFakeGitHub(t)
		fake.answerInstallation(parentRepo, http.StatusNotFound)
		serveForkOf(t, fake, forkRepo, parentRepo)
		parents, pulls := open*parentPullsPer100/100, map[string]map[string]any{}
		for n := 1; n <= parents; n++ {
			pulls[fmt.Sprintf("%s#%d", parentRepo, n)] = parentPullJSON(n, "the work", "topic", fmt.Sprintf("%040x", n), "open")
		}
		servePulls(t, fake, &parentReads{}, pulls)
		fake.handle("GET /repos/"+parentRepo+"/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
			encodeCommitPage(t, w, []string{"the work"})
		})
		now := time.Now()
		seedHeads(t, ctx, pool, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, read_via, attribution_source,
				attribution_complete, attribution_rule, event_at, checked_at)
			select $1, n, `+headSHAOf+`, 'topic', 'main', 'open', 'the work', 'https://github.com/' || $1 || '/pull/' || n, $2, 'none', true, $3,
				$4::timestamptz - interval '1 day', $4::timestamptz - ($5::interval + $6::interval) * n / $7::integer
			from generate_series(1, $7::integer) n`,
			parentRepo, forkRepo, AttributionRuleVersion, now, ParentPullRequestReadEvery, ReconcileInterval, parents)
		due, err := listDueParentPullRequests(ctx, pool, now.Add(-ParentPullRequestReadEvery), ParentPullRequestBatch)
		if err != nil || len(due) == 0 {
			t.Fatalf("%d of %d parent pull requests are due a read, %v", len(due), parents, err)
		}
		var counts gitHubCallCounts
		if err := NewReconcile(pool, counts.client(fake), events.NewBroker(), NewAttributor()).ReadParentPullRequests(ctx, now); err != nil {
			t.Fatal(err)
		}
		counted := counts.log(t, "pass", open, ParentPullRequestsCaller)
		if calls := counted[ParentPullRequestsCaller].rest; calls < len(due) {
			t.Errorf("a pass read %d parent pull requests in %d calls", len(due), calls)
		}
	})
}

// TestTheDeliveryReconcileCallsAtTenTimes counts a pass over the pull requests whose stored facts are not
// whole. Their share of the open ones is the most that one installation's passes read in an hour of
// fifteen without an outage, each request counted as a head.
func TestTheDeliveryReconcileCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	atTenTimesInAll(t, func(t *testing.T, open int) {
		pool, ctx := deliveryTestPool(t)
		unread := (open*unreadHeadsAPassPer100000 + 99_999) / 100_000
		seedHeads(t, ctx, pool, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, attribution_source,
				attribution_complete, attribution_rule, read_inputs_digest, base_sha_head, event_at, checked_at)
			select $1, n, `+headSHAOf+`, 'topic', 'main', 'open', 'the work', 'https://github.com/' || $1 || '/pull/' || n, 'none',
				true, $2, 'digest', `+headSHAOf+`, now() - interval '1 day', case when n <= $3::integer then null else now() end
			from generate_series(1, $4::integer) n`, callsRepo, AttributionRuleVersion, unread, open)
		stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil || len(stale) != unread {
			t.Fatalf("a pass has %d heads to read again, %v; want the %d unread ones of %d", len(stale), err, unread, open)
		}
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
			var n int
			_, _ = fmt.Sscan(r.PathValue("number"), &n)
			mustEncode(t, w, map[string]any{"number": n, "title": "the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/" + r.PathValue("number"),
				"state": "open", "merged": false, "updated_at": time.Now().UTC().Format(time.RFC3339),
				"head": map[string]any{"ref": "topic", "sha": fmt.Sprintf("%040x", n), "repo": map[string]any{"full_name": callsRepo}},
				"base": map[string]any{"ref": "main", "sha": strings.Repeat("b", 40), "repo": map[string]any{"full_name": callsRepo}}})
		})
		fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
			encodeCommitPage(t, w, []string{"the work"})
		})
		var counts gitHubCallCounts
		NewReconcile(pool, counts.client(fake), events.NewBroker(), NewAttributor()).runOnce(ctx)
		if stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch); err != nil || len(stale) > 0 {
			t.Fatalf("the pass left %d heads unread, %v", len(stale), err)
		}
		caller := string(githubreads.DeliveryReconcile)
		calls := counts.of[caller].rest
		if calls != unread {
			t.Errorf("a pass read %d heads in %d calls, want one for each", unread, calls)
		}
		counts.of[caller] = gitHubCalls{rest: calls / unread}
		counts.log(t, "event", open, caller)
	})
}

func TestAPushsIntakeCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	const issue = 1
	toPull := func(branch string) map[string]any {
		return map[string]any{
			"action": "synchronize", "number": 1, "before": strings.Repeat("a", 40), "after": strings.Repeat("d", 40),
			"repository": map[string]any{"full_name": callsRepo, "default_branch": "main"},
			"pull_request": map[string]any{
				"id": testPullRequestID(callsRepo, 1), "number": 1, "title": "the work", "body": "",
				"html_url": "https://github.com/acme/widgets/pull/1", "user": map[string]any{"login": "author"},
				"state": "open", "merged": false, "draft": false, "updated_at": time.Now().UTC().Format(time.RFC3339),
				"head": map[string]any{"sha": strings.Repeat("d", 40), "ref": branch, "repo": map[string]any{"full_name": callsRepo}},
				"base": map[string]any{"ref": "main", "sha": strings.Repeat("b", 40), "repo": map[string]any{"full_name": callsRepo, "id": testRepositoryID(callsRepo)}},
			},
		}
	}
	for _, push := range []struct {
		name  string
		event string
		body  map[string]any
		calls int
	}{
		{"to the base", "push", map[string]any{
			"ref": "refs/heads/main", "before": "base", "after": strings.Repeat("c", 40), "forced": false,
			"repository":  map[string]any{"full_name": callsRepo, "default_branch": "main"},
			"head_commit": map[string]any{"message": "the work (#1)"},
		}, 0},
		{"to a pull request", "pull_request", toPull("branch-1"), 1},
		{"to a pull request that names an issue", "pull_request", toPull(fmt.Sprintf("HEAD-%d", issue)), 0},
	} {
		t.Run(push.name, func(t *testing.T) {
			t.Parallel()
			atTenTimes(t, func(t *testing.T, open int) {
				pool, ctx := deliveryTestPool(t)
				seedHeadIssue(t, ctx, pool, issue)
				seedOpenHeads(t, ctx, pool, open)
				if _, err := pool.Exec(ctx, `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{ci-ok}', now())`, callsRepo); err != nil {
					t.Fatal(err)
				}
				fake := newFakeGitHub(t)
				fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
					encodeCommitPage(t, w, []string{"the work"})
				})
				fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{"total_commits": 1, "commits": []any{headReadCommit(strings.Repeat("d", 40), "the work")}})
				})
				var counts gitHubCallCounts
				intake := newIntake(tuningFor(t), nil, pool, nil, counts.client(fake), events.NewBroker(), nil, NewAttributor())
				intake.windowRepos = []string{callsRepo}
				envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: push.event, Delivery: "calls-" + push.event, Body: push.body})
				if _, err := intake.route(githubrate.WithCaller(ctx, IntakeCaller), nil, &envelope); err != nil {
					t.Fatal(err)
				}
				if calls := counts.log(t, "event", open, IntakeCaller)[IntakeCaller].rest; calls != push.calls {
					t.Errorf("a push %s made %d calls, want %d", push.name, calls, push.calls)
				}
			})
		})
	}
}

func TestTheShadowReportsCallsAtTenTimes(t *testing.T) {
	t.Parallel()
	const hundreds, caller = 5, "api"
	day := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	runs := repeatRunItems(100*hundreds, 1)
	for i, run := range runs {
		run["created_at"] = day.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
	}
	slices.Reverse(runs)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/ci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		page := onePage(w, r, runs)
		mustEncode(t, w, map[string]any{"total_count": len(runs), "workflow_runs": page})
	})
	calls := &gitHubCallCounts{}
	listed, err := ListWorkflowEventRuns(githubrate.WithCaller(t.Context(), caller), calls.client(fake), "acme", "widgets", "ci.yaml", "merge_group", day, day.Add(24*time.Hour-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if asked := calls.of[caller].rest; len(listed) != len(runs) || asked != hundreds {
		t.Errorf("listed %d of %d runs in %d requests, want one for each hundred", len(listed), len(runs), asked)
	}
	calls.of[caller] = gitHubCalls{rest: calls.of[caller].rest / hundreds}
	calls.log(t, "event", 0, caller)
}
