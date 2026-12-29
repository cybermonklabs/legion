package delivery

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRunReadinessRepairsLaggingApproval(t *testing.T) {
	t.Parallel()
	for _, review := range []string{"REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		t.Run(review, func(t *testing.T) {
			rig := startReadinessRun(t, review, true, false)
			rig.sendApproval(t)
			rig.advance(t, 2*windowWakeGap)
			held := rig.observation(t)
			if held == nil || held.Review != review || !held.ReadAt.After(rig.boot.ReadAt) {
				t.Fatalf("control: the first read after approval must see the old %s aggregate, got %+v", review, held)
			}
			rig.answer("APPROVED", "base")
			rig.advance(t, 5*time.Minute)
			rig.require(t, "APPROVED", "base", 1)
		})
	}
}

func TestRunReadinessRepairsLostApproval(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "REVIEW_REQUIRED", true, false)
	rig.answer("APPROVED", "base")
	for range windowColdReadPeriods - 1 {
		rig.advance(t, 5*time.Minute)
	}
	rig.require(t, "REVIEW_REQUIRED", "base", 1)
	rig.advance(t, 5*time.Minute+time.Second)
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the hourly readiness pass to cover the lost approval", func() bool {
		o := rig.observation(t)
		return o != nil && o.Review == "APPROVED"
	})
	rig.require(t, "APPROVED", "base", 2)
}

func TestRunReadinessRepairsAfterOrdinaryPush(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, false)
	rig.answer("APPROVED", "base-2")
	push := windowBodyEnvelope(t, "readiness-base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))
	if _, err := rig.in.route(t.Context(), nil, push); err != nil {
		t.Fatal(err)
	}
	if got := rig.observation(t); got == nil || got.Base != "base" {
		t.Fatalf("control: intake must leave the previous base in the raw observation, got %+v", got)
	}
	rig.advance(t, 5*time.Minute+time.Second)
	rig.require(t, "APPROVED", "base-2", 1)
}

func TestRunReadinessRepairsAfterFalseEmptyListing(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, true)
	if got := rig.boot; got != nil {
		t.Fatalf("control: the empty listing returned evidence for a pull, got %+v", got)
	}
	rig.advance(t, 5*time.Minute+time.Second)
	rig.require(t, "APPROVED", "base", 1)
}

func TestRunReadinessRepairsWithoutEventFeed(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "REVIEW_REQUIRED", false, false)
	rig.sendApproval(t)
	rig.answer("APPROVED", "base")
	rig.advance(t, 5*time.Minute+time.Second)
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "readiness after an approval without an event feed", func() bool {
		o := rig.observation(t)
		return o != nil && o.Review == "APPROVED"
	})
	rig.require(t, "APPROVED", "base", 1)
}

func TestReadinessNotifiesOnceForPendingListing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	one, two := readinessTestPull("UNKNOWN", "base"), readinessTestPull("UNKNOWN", "base")
	two["number"], two["headRefOid"], two["headRefName"] = 8, "head-8", "branch-8"
	fake.pulls = []map[string]any{one, two}
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	listener := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	marker := notifyMarker(t, ctx, r.pool, MergeWindowRefreshChannel)
	wakes := 0
	for nextNotification(t, listener, "readiness listing or its trailing marker").Payload != marker {
		wakes++
	}
	var pending int
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
		where repo = 'acme/widgets' and github_readiness->>'mergeability_pending' = 'true'`).Scan(&pending); err != nil || pending != 2 {
		t.Fatalf("control: pending candidates = %d, want 2: %v", pending, err)
	}
	if wakes != 1 {
		t.Errorf("two pending candidates in one listing sent %d wakes, want one", wakes)
	}
}

func TestReadinessRetriesWhenPendingMergeSettlesWithoutRules(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("UNKNOWN", "base")}
	primeReadiness(t, r)
	ageObservation := func() {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness =
			jsonb_set(github_readiness, '{read_at}', to_jsonb(clock_timestamp() - interval '6 minutes'))
			where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Fatal(err)
		}
	}
	ageObservation()
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	fake.readinessBranchRules = []any{42}
	if _, err := r.refreshGitHubReadiness(ctx); err == nil {
		t.Fatal("control: the pending merge settled on a read whose rules response failed, want incomplete coverage")
	}
	if got := readGitHubReadinessTest(t, r); got["mergeability_pending"] == true || got["rules"] != nil {
		t.Fatalf("control: want a settled merge without rules, got %v", got)
	}
	if at, err := r.nextPendingGitHubReadiness(ctx); err != nil || at.Before(r.clock.Now().Add(4*time.Minute)) {
		t.Errorf("incomplete observation's next repair = %s, want a deadline about five minutes away: %v", at, err)
	}
	ageObservation()
	fake.readinessBranchRules = nil
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r); got["rules"] == nil {
		t.Fatalf("rules stayed unread after the incomplete observation became due: %v", got)
	}
}

func TestReadinessLateWriteKeepsNewerRetry(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	started, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	newer := &mergewindow.GitHubReadiness{Head: "head-7", BaseRef: "main", Base: "base",
		Review: "APPROVED", Conflict: "MERGEABLE", ReadAt: started.Add(time.Second)}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts
		(repo, number, head_sha, github_readiness, github_readiness_fence)
		values ($1, 7, 'head-7', $2, '{"head":"head-7","retry":true}')`, repo, newer); err != nil {
		t.Fatal(err)
	}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	older := &mergewindow.GitHubReadiness{Head: "head-7", BaseRef: "main", Base: "base",
		Review: "REVIEW_REQUIRED", Conflict: "UNKNOWN", ReadAt: started}
	pull := windowGitHubPull{Number: 7, State: "OPEN", Draft: true, Head: "head-7", BaseRef: "main", Mergeable: "MERGEABLE"}
	if _, err := r.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"}, pull, started, older, nil); err != nil {
		t.Fatal(err)
	}
	var retry bool
	if err := r.pool.QueryRow(ctx, `select coalesce((github_readiness_fence->>'retry')::boolean, false)
		from pull_request_window_facts where repo = $1 and number = 7`, repo).Scan(&retry); err != nil || !retry {
		t.Fatalf("late draft answer cleared the newer retry, got %t: %v", retry, err)
	}
}

type readinessRunTest struct {
	r       *WindowReconcile
	fake    *windowTestGitHub
	in      *Intake
	run     *windowRunLoop
	wake    chan struct{}
	logs    lockedBuffer
	lists   atomic.Int32
	boot    *mergewindow.GitHubReadiness
	hasFeed bool
}

func startReadinessRun(t *testing.T, review string, hasFeed, empty bool) *readinessRunTest {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	if hasFeed {
		r.WithEventFeed(CaughtUpWindowEventFeed())
	}
	seedWindowRepository(t, t.Context(), r.pool)
	rig := &readinessRunTest{r: r, fake: fake, wake: make(chan struct{}, 1), hasFeed: hasFeed}
	rig.in = &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	rig.answer(review, "base")
	fake.readinessQueryTime = func(_, query string) {
		if isReadinessRunListing(query) {
			rig.lists.Add(1)
		}
	}
	if empty {
		var first = true
		fake.reply = func(w http.ResponseWriter, _ string, query string) bool {
			if !first || !isReadinessRunListing(query) {
				return false
			}
			first = false
			mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{
				"nameWithOwner": "acme/widgets", "pullRequests": map[string]any{
					"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{},
				},
			}}})
			return true
		}
	}
	r.logger = slog.New(slog.NewJSONHandler(&rig.logs, nil))
	rig.run = startWindowRun(t, r, rig.wake)
	rig.run.next(t, "the ordinary Run loop after its boot pass")
	awaitLeaseLine(t, &rig.logs, "dispatch duty: leased pass ran", windowReadinessSweepLease)
	if hasFeed {
		rig.awaitRepairs(t, 1)
	}
	rig.boot = rig.observation(t)
	if rig.lists.Load() != 1 || !empty && (rig.boot == nil || rig.boot.Review != review) {
		t.Fatalf("control: boot listed %d times and stored %+v, want one listing and review %q unless the listing was empty", rig.lists.Load(), rig.boot, review)
	}
	return rig
}

func isReadinessRunListing(query string) bool {
	return strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "potentialMergeCommit")
}

func (rig *readinessRunTest) answer(review, base string) {
	pull := readinessTestPull("MERGEABLE", base)
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
	pull["reviewDecision"] = review
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	rig.fake.base = base
	rig.fake.pulls = []map[string]any{pull}
	rig.fake.direct[7] = pull
}

func (rig *readinessRunTest) sendApproval(t *testing.T) {
	t.Helper()
	approval := windowBodyEnvelope(t, "readiness-approval", "pr.7.review", "pull_request_review",
		windowReviewBody(7, 701, "alice", "approved", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	if _, err := rig.in.route(t.Context(), nil, approval); err != nil {
		t.Fatal(err)
	}
}

func (rig *readinessRunTest) advance(t *testing.T, d time.Duration) {
	t.Helper()
	_, err := rig.r.pool.Exec(t.Context(), `
		update pull_request_window_facts set
			github_readiness = case when github_readiness->>'read_at' is not null then
				jsonb_set(github_readiness, '{read_at}', to_jsonb((github_readiness->>'read_at')::timestamptz - $1::interval))
				else github_readiness end,
			github_readiness_invalidated_at = github_readiness_invalidated_at - $1::interval
		where repo = 'acme/widgets';
	`, d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rig.r.pool.Exec(t.Context(), `update merge_window_repositories set
		github_readiness_complete_at = github_readiness_complete_at - $1::interval,
		github_readiness_empty_at = github_readiness_empty_at - $1::interval,
		read_at = read_at - $1::interval,
		base_moved_at = base_moved_at - $1::interval where repo = 'acme/widgets'`, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.r.pool.Exec(t.Context(), `update workflow_task_readiness_base_tips set
		observed_at = observed_at - $1::interval where repo = 'acme/widgets'`, d); err != nil {
		t.Fatal(err)
	}
	before := rig.repairPasses()
	rig.run.clock.Advance(d)
	rig.wake <- struct{}{}
	if rig.hasFeed {
		rig.awaitRepairs(t, before+1)
	}
	rig.run.next(t, "the ordinary Run loop after advancing the clock")
}

func (rig *readinessRunTest) observation(t *testing.T) *mergewindow.GitHubReadiness {
	t.Helper()
	var got *mergewindow.GitHubReadiness
	if err := rig.r.pool.QueryRow(t.Context(), `select (select github_readiness from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func (rig *readinessRunTest) require(t *testing.T, review, base string, lists int32) {
	t.Helper()
	if got := rig.observation(t); got == nil || got.Review != review || got.Base != base {
		t.Errorf("readiness at %s = %+v, want %s at %s", rig.run.clock.Now(), got, review, base)
	}
	if got := rig.lists.Load(); got != lists {
		t.Errorf("readiness listings = %d, want %d", got, lists)
	}
}

func (rig *readinessRunTest) repairPasses() int {
	n := 0
	for _, entry := range loggedRecords(&rig.logs) {
		if entry["msg"] == "dispatch duty: leased pass ran" && entry["lease"] == windowReadinessRepairLease {
			n++
		}
	}
	return n
}

func (rig *readinessRunTest) awaitRepairs(t *testing.T, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("at least %d readiness repair passes", want), func() (any, bool) {
		got := rig.repairPasses()
		return got, got >= want
	})
}
