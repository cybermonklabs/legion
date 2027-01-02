package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An approval whose first read still gets the old review aggregate is covered by a census five
// minutes after the event, and the census does not list again for the same event.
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
			testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the census five minutes after the approval to cover it", func() bool {
				o := rig.observation(t)
				return o != nil && o.Review == "APPROVED"
			})
			rig.require(t, "APPROVED", "base", 2)
			rig.advance(t, 5*time.Minute)
			rig.require(t, "APPROVED", "base", 2)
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

func TestRunReadinessRepairsLandingPullAfterDefaultBranchPush(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, false)
	seedLandingReadinessPull(t, rig.r)
	listener := listenConn(t, t.Context(), rig.r.pool, MergeWindowRefreshChannel)
	rig.answer("APPROVED", "base-2")
	rig.pushBase(t, "readiness-base-push", "base", "base-2")
	if got := notificationsBeforeMarker(t, t.Context(), rig.r.pool, listener, MergeWindowRefreshChannel); len(got) != 1 || got[0].Payload != "" {
		t.Fatalf("a push with an active landing pull should wake readiness once, got %v", got)
	}
	if got := rig.observation(t); got == nil || got.Base != "base" {
		t.Fatalf("control: intake must leave the previous base in the raw observation, got %+v", got)
	}
	rig.advance(t, 2*windowWakeGap)
	rig.require(t, "APPROVED", "base-2", 1)
}

func TestRunReadinessRepairsStaleBaseOnThePullsOwnEvent(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, false)
	beforePush := rig.reads.Load()
	rig.answer("APPROVED", "base-2")
	rig.pushBase(t, "no-landing-base-push", "base", "base-2")
	rig.advance(t, 2*windowWakeGap)
	rig.require(t, "APPROVED", "base", 1)
	if got := rig.reads.Load() - beforePush; got != 0 {
		t.Fatalf("a push with no active landing pulls caused %d targeted reads", got)
	}
	rig.sendApproval(t)
	rig.advance(t, 2*windowWakeGap)
	rig.require(t, "APPROVED", "base-2", 1)
	if got := rig.reads.Load() - beforePush; got != 1 {
		t.Errorf("the pull's approval caused %d targeted reads, want one", got)
	}
}

// A force push from a commit that Dispatch never stored as the tip still stores the pushed commit,
// and the pull request is read at it.
func TestRunReadinessReadsAfterForcePushFromAnotherParent(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, false)
	ctx := t.Context()
	seedNativeConflictReadinessSubject(t, rig.r, "acme/widgets")
	if _, err := rig.r.pool.Exec(ctx, `update workflow_task_readiness_base_tips
		set sha = 'another-parent', observed_at = '-infinity'
		where repo = 'acme/widgets' and base_ref = 'main'`); err != nil {
		t.Fatal(err)
	}
	rig.answer("APPROVED", "base-2")
	body := windowPushBody("base", "base-2", "unrelated.txt")
	body["forced"] = true
	if _, err := rig.in.route(ctx, nil, windowBodyEnvelope(t, "force-push-base-tip", "push.branch.main", "push", body)); err != nil {
		t.Fatal(err)
	}
	var tip *string
	if err := rig.r.pool.QueryRow(ctx, `select workflow_task_readiness_base_tip(t.base_ref, t.sha, t.observed_at,
		w.default_branch, w.base_sha, greatest(w.read_at, w.base_moved_at))
		from workflow_task_readiness_base_tips t join merge_window_repositories w on w.repo = t.repo
		where t.repo = 'acme/widgets' and t.base_ref = 'main'`).Scan(&tip); err != nil || tip == nil || *tip != "base-2" {
		t.Fatalf("control: the force push must store the pushed commit as the tip, got %v, %v", tip, err)
	}
	rig.advance(t, 2*windowWakeGap)
	rig.sendApproval(t)
	rig.advance(t, 2*windowWakeGap)
	rig.require(t, "APPROVED", "base-2", 1)
}

func TestRunReadinessUsesOneFullQueryForAnInvalidatedPull(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "REVIEW_REQUIRED", true, false)
	beforeRead, beforeLight := rig.reads.Load(), rig.lightReads.Load()
	rig.answer("REVIEW_REQUIRED", "base-2")
	rig.pushBase(t, "noncandidate-base-push", "base", "base-2")
	rig.editPull(t, "noncandidate-edit")
	rig.advance(t, 2*windowWakeGap)
	rig.require(t, "REVIEW_REQUIRED", "base-2", 1)
	if full, light := rig.reads.Load()-beforeRead, rig.lightReads.Load()-beforeLight; full != 1 || light != 0 {
		t.Errorf("repair of a pull request still awaiting review used %d full and %d lightweight reads, want one full read", full, light)
	}
	beforeRead, beforeLight = rig.reads.Load(), rig.lightReads.Load()
	rig.answer("APPROVED", "base-3")
	rig.pushBase(t, "approved-base-push", "base-2", "base-3")
	rig.editPull(t, "approved-edit")
	rig.advance(t, 2*windowWakeGap)
	rig.require(t, "APPROVED", "base-3", 1)
	if full, light := rig.reads.Load()-beforeRead, rig.lightReads.Load()-beforeLight; full != 1 || light != 0 {
		t.Errorf("repair of a newly approved pull request used %d full and %d lightweight reads, want one full read", full, light)
	}
}

func TestReadinessRepairServesAnApprovalAfterOneFailure(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	rig := &readinessRunTest{r: r, fake: fake, wake: make(chan struct{}, 1)}
	rig.in = &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	rig.answer("REVIEW_REQUIRED", "base")
	primeReadiness(t, r)
	rig.editPull(t, "readiness-before-transient-failure")
	var reads atomic.Int32
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if strings.Contains(query, "p0:pullRequest") && reads.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	}
	r.logger = slog.New(slog.NewJSONHandler(&rig.logs, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, rig.wake)
	})
	rig.awaitRepairs(t, 1)
	if got := reads.Load(); got != 1 {
		t.Fatalf("control: expected exactly one failed request before the approval, got %d", got)
	}
	failedAt := clock.Now()
	retryAt := clock.AwaitArmed(t, "the first retry after a failed request", 1)[0]
	if delay := retryAt.Sub(failedAt); delay < windowReadinessRetryAfter || delay > windowReadinessRetryAfter+time.Second {
		t.Errorf("one failed request left the repository waiting %s, want %s", delay, windowReadinessRetryAfter)
	}
	rig.answer("APPROVED", "base")
	rig.sendApproval(t)
	clock.Set(failedAt.Add(3 * time.Second))
	rig.wake <- struct{}{}
	rig.awaitRepairs(t, 2)
	if held := rig.observation(t); held == nil || held.Review != "APPROVED" {
		t.Errorf("the approval was not stored on the wake after three seconds: %+v", held)
	}
	if got := reads.Load(); got != 2 {
		t.Errorf("the failed and successful reads made %d targeted GraphQL requests, the previous worker made two", got)
	}
}

func TestReadinessRepairRetriesAMinuteAfterEachFailure(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, t.Context(), r.pool)
	seedDueReadinessPulls(t, r, fake, 7, 7)
	rig := &readinessRunTest{r: r, fake: fake}
	var reads atomic.Int32
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if strings.Contains(query, "p0:pullRequest") && reads.Add(1) <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	}
	r.logger = slog.New(slog.NewJSONHandler(&rig.logs, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, nil)
	})
	for i, want := range []time.Duration{windowReadinessRetryAfter, windowReadinessRetryAfter} {
		rig.awaitRepairs(t, i+1)
		if got := reads.Load(); got != int32(i+1) || scaleReadinessStored(t, r, 7) {
			t.Fatalf("control: after %d failures, sent %d reads and want the pull still unread", i+1, got)
		}
		at := clock.AwaitArmed(t, "the retry after a targeted request failed", 1)[0]
		if delay := at.Sub(clock.Now()); delay != want {
			t.Fatalf("after %d failed reads, retry delay = %s, want %s", i+1, delay, want)
		}
		clock.Set(at)
	}
	rig.awaitRepairs(t, 3)
	if got := reads.Load(); got != 3 || !scaleReadinessStored(t, r, 7) {
		t.Fatalf("after two failures, %d reads left the pull without its expected readiness", got)
	}
}

func TestReadinessBackstopShortensReservationAfterCancellation(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	clearReadinessCoverage(t, r)
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	fake.beforeList = cancel
	if _, err := r.readOwedGitHubReadiness(readCtx); err == nil || readCtx.Err() == nil {
		t.Fatalf("control: cancel the listing after it reserves retry time; got %v and %v", err, readCtx.Err())
	}
	var seconds float64
	if err := r.pool.QueryRow(ctx, `select extract(epoch from github_readiness_retry_at - clock_timestamp())
		from merge_window_repositories where repo = 'acme/widgets'`).Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	if delay := time.Duration(seconds * float64(time.Second)); delay < 4*time.Minute || delay > windowReadinessRetry {
		t.Errorf("shutdown left a retry delay of %s, want about %s", delay, windowReadinessRetry)
	}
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

func TestRunReadinessStopsReadingClosedHead(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"CLOSED", "MERGED"} {
		t.Run(state, func(t *testing.T) {
			rig := startReadinessRun(t, "REVIEW_REQUIRED", true, true)
			ctx := t.Context()
			if _, err := rig.r.pool.Exec(ctx, `delete from pull_request_reviews where repo = 'acme/widgets' and number = 7`); err != nil {
				t.Fatal(err)
			}
			p := readinessTestPull("MERGEABLE", "base")
			p["state"] = state
			rest := windowRESTPullAt(7, "a change", "main", "head-7")
			rest["state"], rest["merged"] = "closed", state == "MERGED"
			rig.fake.mu.Lock()
			rig.fake.pulls, rig.fake.direct[7], rig.fake.rest[7] = nil, p, rest
			rig.fake.mu.Unlock()
			rig.advance(t, 5*time.Minute+time.Second)
			if got := rig.reads.Load(); got != 1 || rig.observation(t) != nil {
				t.Fatalf("control: the first named read must find the pull %s without storing ready evidence, got %d reads", state, got)
			}
			for range 3 {
				rig.advance(t, windowWakeGap)
			}
			var stored string
			if err := rig.r.pool.QueryRow(ctx, `select state from pull_request_heads
				where repo = 'acme/widgets' and number = 7`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if got := rig.reads.Load(); got != 1 || !strings.EqualFold(stored, state) {
				t.Errorf("three more repair passes made %d named reads in all, stored state %q, observation %+v; want one read and state %s",
					got, stored, rig.observation(t), state)
			}
		})
	}
}

func TestRunReadinessPacesInvalidatedTerminalHeads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state string
		native      bool
	}{
		{"merged", "merged", false},
		{"wrong native identity", "open", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := startReadinessRun(t, "REVIEW_REQUIRED", true, false)
			ctx := t.Context()
			if tc.native {
				seedNativeConflictReadinessSubject(t, rig.r, "acme/widgets")
			}
			if _, err := rig.r.pool.Exec(ctx, `delete from pull_request_reviews where repo = 'acme/widgets' and number = 7;
				update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
				where repo = 'acme/widgets' and number = 7`); err != nil {
				t.Fatal(err)
			}
			p := readinessTestPull("MERGEABLE", "base")
			p["state"], p["fullDatabaseId"] = "MERGED", "701"
			p["repository"] = map[string]any{"fullDatabaseId": "300"}
			rest := windowRESTPullAt(7, "a change", "main", "head-7")
			rest["state"], rest["merged"] = "closed", true
			rest["id"] = 701
			rest["base"].(map[string]any)["repo"].(map[string]any)["id"] = 300
			rig.fake.mu.Lock()
			rig.fake.pulls, rig.fake.direct[7], rig.fake.rest[7] = nil, p, rest
			rig.fake.mu.Unlock()
			beforeRead := rig.reads.Load()
			rig.advance(t, 2*windowWakeGap)
			if got := rig.reads.Load() - beforeRead; got != 1 {
				t.Fatalf("the invalidation caused %d named reads, want one", got)
			}
			next, err := rig.r.nextPendingGitHubReadiness(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.native {
				if now := rig.run.clock.Now(); next.IsZero() || next.Before(now.Add(windowReadinessRetryAfter-5*time.Second)) ||
					next.After(now.Add(windowReadinessRetryAfter+5*time.Second)) {
					t.Errorf("unverified native identity should stay due a minute later, next deadline %s", next)
				}
			} else if !next.IsZero() {
				t.Errorf("a verified merged pull request still has a readiness deadline %s", next)
			}
			for range 3 {
				rig.advance(t, windowWakeGap)
			}
			if got := rig.reads.Load() - beforeRead; got != 1 {
				t.Errorf("three more wakes caused %d named reads in all, want one", got)
			}
			var state string
			if err := rig.r.pool.QueryRow(ctx, `select state from pull_request_heads
				where repo = 'acme/widgets' and number = 7`).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != tc.state {
				t.Errorf("stored state %q, want %q", state, tc.state)
			}
		})
	}
}

func TestReadinessDoesNotLetTerminalHeadsStarveOtherRepairs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	next := windowRepairReads + 1
	if _, err := r.pool.Exec(ctx, `with heads as (
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
			select 'acme/widgets', n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, $1::integer) n
			on conflict do nothing
		)
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at)
		select 'acme/widgets', n, 'head-' || n, clock_timestamp() from generate_series(1, $1::integer) n
		on conflict (repo, number) do update set github_readiness = null,
			github_readiness_invalidated_at = excluded.github_readiness_invalidated_at`, next); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness =
		jsonb_build_object('read_at', clock_timestamp() - interval '1 minute', 'head', head_sha,
			'base_ref', 'main', 'base', 'base', 'review', 'REVIEW_REQUIRED', 'non_candidate', true)
		where repo = 'acme/widgets' and number = $1`, next); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	head := fmt.Sprintf("head-%d", next)
	approval := windowBodyEnvelope(t, "paged-approval", fmt.Sprintf("pr.%d.review", next), "pull_request_review",
		windowReviewBody(next, 701, "alice", "approved", head, head, "2026-09-03T12:03:00Z"))
	if _, err := in.route(ctx, nil, approval); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= next; n++ {
		p := readinessTestPull("MERGEABLE", "base")
		head := fmt.Sprintf("head-%d", n)
		p["number"], p["headRefOid"], p["headRefName"] = n, head, fmt.Sprintf("branch-%d", n)
		p["latestOpinionatedReviews"] = windowTestPullAt(n, "main", head)["latestOpinionatedReviews"]
		p["potentialMergeCommit"].(map[string]any)["parents"] =
			map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}
		if n != next {
			p["state"] = "MERGED"
			rest := windowRESTPullAt(n, "a change", "main", head)
			rest["state"], rest["merged"] = "closed", true
			fake.rest[n] = rest
		}
		fake.direct[n] = p
	}
	if next, err := r.refreshGitHubReadiness(ctx); err != nil || next.IsZero() {
		t.Fatalf("control: the first pass must leave work for the next pass, next=%v, %v", next, err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	firstReads, nextReads := fake.initialReads[1], fake.initialReads[next]
	fake.mu.Unlock()
	if firstReads != 1 || nextReads != 1 {
		t.Errorf("pull #1 had %d reads and pull #%d had %d reads across both passes, want one each", firstReads, next, nextReads)
	}
	var review *string
	if err := r.pool.QueryRow(ctx, `select github_readiness->>'review' from pull_request_window_facts
		where repo = 'acme/widgets' and number = $1`, next).Scan(&review); err != nil {
		t.Fatal(err)
	}
	if review == nil || *review != "APPROVED" {
		t.Errorf("pull #%d did not record the unrelated approval", next)
	}
}

func TestRunReadinessWaitsToRetryHeadConfirmation(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "REVIEW_REQUIRED", true, true)
	if _, err := rig.r.pool.Exec(t.Context(), `delete from pull_request_reviews where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	p := readinessTestPull("MERGEABLE", "base")
	p["state"] = "CLOSED"
	rig.fake.mu.Lock()
	rig.fake.pulls, rig.fake.direct[7] = nil, p
	rig.fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7")
	rig.fake.mu.Unlock()
	rig.advance(t, 5*time.Minute+time.Second)
	for range 3 {
		rig.advance(t, windowWakeGap)
	}
	if got := rig.reads.Load(); got != 1 || rig.observation(t) != nil {
		t.Fatalf("the disagreement made %d named reads before the retry deadline; want one and no observation", got)
	}
	rig.fake.mu.Lock()
	rig.fake.rest[7]["state"] = "closed"
	rig.fake.mu.Unlock()
	rig.advance(t, 5*time.Minute+time.Second)
	var state string
	if err := rig.r.pool.QueryRow(t.Context(), `select state from pull_request_heads
		where repo = 'acme/widgets' and number = 7`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if got := rig.reads.Load(); got != 2 || state != "closed" {
		t.Errorf("after the deadline got %d named reads and state %q; want two reads and closed", got, state)
	}
}

func TestRunReadinessKeepsWorkingAfterAnUnansweredPull(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	last := windowRepairReads + 1
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		select 'acme/widgets', n, 'head-' || n, 'branch-' || n, 'main', 'open', now() - interval '6 minutes'
		from generate_series(1, $1::integer) n
		on conflict (repo, number) do update set checked_at = excluded.checked_at, event_at = null`, last); err != nil {
		t.Fatal(err)
	}
	fake.omitDirect = map[int]bool{1: true}
	for n := 2; n <= last; n++ {
		p := windowTestPullAt(n, "main", fmt.Sprintf("head-%d", n))
		p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
		p["reviewDecision"], p["mergeable"] = "REVIEW_REQUIRED", "UNKNOWN"
		fake.direct[n] = p
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, nil)
	})
	retry := windowTestStart.Add(windowWakeGap)
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	armed := clock.AwaitArmed(t, "the continuation past one unanswered pull", 1)
	if len(armed) != 1 || !armed[0].Equal(retry) {
		t.Fatalf("one unanswered pull moved the backlog deadline to %v, want [%s]", armed, retry)
	}
	clock.Set(retry)
	testwait.Until(t, "the remaining answered pulls to have stored readiness", func() (int, bool) {
		var covered int
		if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
			where repo = 'acme/widgets' and github_readiness->>'review' = 'REVIEW_REQUIRED'`).Scan(&covered); err != nil {
			t.Fatal(err)
		}
		return covered, covered == last-1
	})
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := fake.initialReads[1]; got != 1 {
		t.Errorf("the unanswered pull was read %d times before its retry deadline, want once", got)
	}
}

func TestRunReadinessKeepsAnUnrelatedDeadlineAfterAMissingPull(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	fake.omitDirect = map[int]bool{8: true}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_heads set event_at = null, checked_at = now() - interval '4 minutes 40 seconds'
		where repo = 'acme/widgets' and number = 7;
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at)
		values ('acme/widgets', 8, 'head-8', now())`); err != nil {
		t.Fatal(err)
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, nil)
	})
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	armed := clock.AwaitArmed(t, "the deadline of pull #7 after GitHub omitted #8", 1)
	if len(armed) != 1 || armed[0].Before(windowTestStart.Add(windowWakeGap)) || armed[0].After(windowTestStart.Add(20*time.Second)) {
		t.Fatalf("one unanswered pull moved its neighbor's deadline to %v, want within 20 seconds", armed)
	}
	next := armed[0]
	if _, err := r.pool.Exec(ctx, `update pull_request_heads set checked_at = checked_at - interval '20 seconds'
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	clock.Set(next)
	testwait.Until(t, "the timer to store pull #7's readiness", func() (string, bool) {
		var review string
		if err := r.pool.QueryRow(ctx, `select coalesce((select github_readiness->>'review'
			from pull_request_window_facts where repo = 'acme/widgets' and number = 7), '')`).Scan(&review); err != nil {
			t.Fatal(err)
		}
		return review, review == "APPROVED"
	})
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := fake.initialReads[8]; got != 1 {
		t.Errorf("the unanswered pull was read %d times before its own deadline, want once", got)
	}
}

func TestReadinessWakesForLandingWhenOrdinaryPassDiscoversABase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake, _ := newPrimedReadinessIntake(t)
	conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); len(got) != 0 {
		t.Fatalf("control: an unchanged pass notified the readiness worker: %v", got)
	}
	fake.base = "base-2"
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var base string
	if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base != "base-2" {
		t.Fatalf("control: ordinary reconciliation stored %q, want base-2", base)
	}
	if got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); len(got) != 0 {
		t.Fatalf("a discovered base with no landing members notified readiness: %v", got)
	}
	seedLandingReadinessPull(t, r)
	fake.base = "base-3"
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel)
	if len(got) != 1 || got[0].Payload != "" {
		t.Fatalf("after storing a new base without a push delivery, got %v, want one wake that names no repository", got)
	}
}

func seedLandingReadinessPull(t *testing.T, r *WindowReconcile) {
	t.Helper()
	_, err := r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base',
			'[{"number":7,"head":"head-7"}]', '[]', 'passed')`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadinessPrunesExpiredCheckRunsWithoutTheFeed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, _ := newPrimedReadinessIntake(t)
	if _, err := r.pool.Exec(ctx, `insert into merge_window_readiness_check_runs (repo, sha, name, app, recorded_at, witness)
		values ('acme/widgets', 'old', 'ci-ok', 1, now() - $1::interval, '{}'),
			('acme/widgets', 'new', 'ci-ok', 1, now(), '{}')`, windowGapKeep+time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var kept []string
	if err := r.pool.QueryRow(ctx, `select array_agg(sha order by sha) from merge_window_readiness_check_runs
		where repo = 'acme/widgets'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0] != "new" {
		t.Errorf("check runs after reconciliation without the feed = %v, want only the recent row", kept)
	}
}

func TestReadinessHeadMetadataDoesNotPostponeAPendingRepair(t *testing.T) {
	t.Parallel()
	for _, hasOldObservation := range []bool{false, true} {
		t.Run(fmt.Sprintf("old observation=%t", hasOldObservation), func(t *testing.T) {
			ctx := t.Context()
			r, fake, _ := newPrimedReadinessIntake(t)
			fake.direct[7] = fake.pulls[0]
			if _, err := r.pool.Exec(ctx, `update pull_request_heads
				set event_at = now(), checked_at = now()
				where repo = 'acme/widgets' and number = 7;
				update merge_window_repositories
				set github_readiness_complete_at = now() - interval '6 minutes'
				where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
				set github_readiness = case when $1 then github_readiness || jsonb_build_object(
					'head', 'previous-head', 'read_at', now() - interval '6 minutes') end
				where repo = 'acme/widgets' and number = 7`, hasOldObservation); err != nil {
				t.Fatal(err)
			}
			if _, err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if got := readGitHubReadinessTest(t, r); got["head"] != "head-7" {
				t.Errorf("a head metadata update postponed the due observation: %v", got)
			}
		})
	}
}

func TestRunReadinessRepairsStaleStoredHead(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, false)
	p := readinessTestPull("MERGEABLE", "base")
	p["headRefOid"] = "head-7b"
	p["potentialMergeCommit"] = map[string]any{"oid": "new-merge", "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-7b"}}}}
	rig.fake.mu.Lock()
	rig.fake.direct[7], rig.fake.pulls = p, []map[string]any{p}
	rig.fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	rig.fake.mu.Unlock()
	if _, err := rig.r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	rig.advance(t, 2*windowWakeGap)
	got := rig.observation(t)
	var head string
	if err := rig.r.pool.QueryRow(t.Context(), `select head_sha from pull_request_heads
		where repo = 'acme/widgets' and number = 7`).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if head != "head-7b" || got == nil || got.Head != head || got.Review != "APPROVED" {
		t.Errorf("stored head %q, readiness %+v, want head-7b and its approval", head, got)
	}
}

func TestReadinessPacesAPullWithAnUnansweredDismissal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, in := newPrimedReadinessIntake(t)
	if _, err := in.route(ctx, nil, readinessDismissal(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("control: the first read must leave the stale approval unread, got %v", err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_heads set checked_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatalf("another wake immediately retried the fenced dismissal: %v", err)
	}
	if at, err := r.nextPendingGitHubReadiness(ctx); err != nil || at.Before(r.clock.Now().Add(windowReadinessRetryAfter-5*time.Second)) ||
		at.After(r.clock.Now().Add(windowReadinessRetryAfter+5*time.Second)) {
		t.Errorf("the unanswered dismissal should have its own one-minute retry, got %s, %v", at, err)
	}
}

func TestReadinessKeepsTheOpenHeadWhenGitHubDisagrees(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake, _ := newPrimedReadinessIntake(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["headRefOid"] = "head-7b"
	fake.direct[7] = p
	rest := windowRESTPullAt(7, "a change", "main", "head-7")
	rest["state"] = "closed"
	fake.rest[7] = rest
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
		set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("control: the mismatched REST answer must leave the observation unread, got %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#7"]; got != 1 {
		t.Fatalf("control: expected one REST confirmation, got %d", got)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 7); got.State != "open" || got.HeadSHA != "head-7" {
		t.Errorf("GitHub did not agree to change the head, but Dispatch stored %s at %s", got.State, got.HeadSHA)
	}
}

func TestReadinessRejectsAHeadConfirmationForAnotherPull(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake, _ := newPrimedReadinessIntake(t)
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	p := readinessTestPull("MERGEABLE", "base")
	p["state"] = "CLOSED"
	fake.direct[7] = p
	rest := windowRESTPullAt(8, "another change", "main", "head-8")
	rest["state"] = "closed"
	fake.rest[7] = rest
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
		set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("control: the other pull cannot confirm #7, got %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#7"]; got != 1 {
		t.Fatalf("control: expected one REST confirmation, got %d", got)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 8); got.State != "open" {
		t.Errorf("the confirmation for #7 changed #8 to %s", got.State)
	}
}

func TestReadinessRejectsATerminalReadOvertakenByOpenEvidence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake, _ := newPrimedReadinessIntake(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["state"] = "CLOSED"
	fake.direct[7] = p
	rest := windowRESTPullAt(7, "a change", "main", "head-7")
	rest["state"] = "closed"
	fake.rest[7] = rest
	fake.beforeREST = func() {
		if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
			set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(clock_timestamp()))
			where repo = 'acme/widgets' and number = 7`); err != nil {
			t.Error(err)
		}
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("control: the overtaken response should leave readiness unread, got %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#7"]; got != 1 {
		t.Fatalf("control: expected one REST confirmation, got %d", got)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 7); got.State != "open" {
		t.Errorf("the overtaken terminal answer changed #7 to %s", got.State)
	}
}

func TestReadinessRejectsAHeadConfirmationForAnotherRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake, _ := newPrimedReadinessIntake(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["state"] = "CLOSED"
	p["repository"] = map[string]any{"fullDatabaseId": "300"}
	fake.direct[7] = p
	rest := windowRESTPullAt(7, "another change", "main", "head-7")
	rest["state"] = "closed"
	rest["base"].(map[string]any)["repo"].(map[string]any)["id"] = 400
	fake.rest[7] = rest
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Errorf("the other repository cannot confirm #7, got %v", err)
	}
	if got := windowRESTReads(fake)["acme/widgets#7"]; got != 1 {
		t.Fatalf("control: expected one REST confirmation, got %d", got)
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 7); got.State != "open" {
		t.Errorf("the other repository's terminal answer changed #7 to %s", got.State)
	}
}

// Without the event feed no repair runs: the census lists every five minutes, and the listing five
// minutes after the boot's reads the approval. That is two listings, the count of a census every
// five minutes from the boot.
//
// Fails where the census lists more often than every five minutes without the feed, or where no
// listing reads the approval within five minutes.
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
	rig.require(t, "APPROVED", "base", 2)
}

func TestReadinessResumesPendingMergeabilityAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	first, fake := newReadinessTestReconcile(t)
	pending := readinessTestPull("UNKNOWN", "base")
	fake.pulls, fake.direct[7] = []map[string]any{pending}, pending
	fake.reply = func(w http.ResponseWriter, _, _ string) bool {
		w.Header().Set("Connection", "close")
		return false
	}
	primeReadiness(t, first)
	releaseSlot, err := first.pool.TakeGraphQLSlot(ctx, fake.app.installID, false)
	if err != nil {
		t.Fatalf("open the targeted GitHub rate pool before starting the workers: %v", err)
	}
	releaseSlot()

	var deadline time.Time
	var fenceHead string
	err = first.pool.QueryRow(ctx, `update pull_request_window_facts
		set github_readiness_fence = coalesce(github_readiness_fence, '{}') ||
			jsonb_build_object('head', github_readiness->'head', 'retry', true, 'retries', 1, 'retry_at',
				(github_readiness->>'read_at')::timestamptz + interval '10 seconds')
		where repo = 'acme/widgets' and number = 7
		returning (github_readiness_fence->>'retry_at')::timestamptz,
			github_readiness_fence->>'head'`).Scan(&deadline, &fenceHead)
	if err != nil {
		t.Fatalf("persist the pending mergeability fence: %v", err)
	}
	observation := func() mergewindow.GitHubReadiness {
		t.Helper()
		var got mergewindow.GitHubReadiness
		if err := first.pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts
			where repo = 'acme/widgets' and number = 7`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	initial := observation()
	if initial.Conflict != "UNKNOWN" || !initial.MergeabilityPending ||
		initial.Head != "head-7" || initial.Base != "base" || initial.BaseRef != "main" || initial.Review != "APPROVED" || initial.NonCandidate {
		t.Fatalf("control: expected pending mergeability for approved head-7 against main at base, got %+v", initial)
	}
	if fenceHead != initial.Head || deadline.Sub(initial.ReadAt) != 10*time.Second {
		t.Fatalf("control: fence head=%q retry at %s, want %q ten seconds after the current observation at %s",
			fenceHead, deadline, initial.Head, initial.ReadAt)
	}

	counts := func() (byNumber, listings int) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.initialReads[7], fake.listReads
	}
	setupReads, setupListings := counts()
	if setupListings == 0 {
		t.Fatal("control: the setup census did not register in the listing counter")
	}

	run := func(name string, worker *WindowReconcile, afterBoot func(testing.TB, *clocktest.Fake, time.Time, func(int))) (scheduled bool) {
		t.Helper()
		callers, err := worker.pool.Leases()
		if err != nil {
			t.Fatal(err)
		}
		leases, err := callers.For(name + " readiness restart test")
		if err != nil {
			t.Fatal(err)
		}
		conn, err := leases.Acquire(ctx)
		if err != nil {
			t.Fatalf("open the lease pool before starting the %s worker: %v", name, err)
		}
		conn.Release()
		beforeBoot, err := worker.windowClock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Bubble(t, func(t testing.TB) {
			workerCtx, stop := context.WithCancel(t.Context())
			defer stop()
			var logs lockedBuffer
			worker.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			clock := clocktest.New(windowTestStart)
			worker.clock = clock
			idle := make(chan struct{}, 1)
			setWaitingReadiness(t, worker, func() {
				select {
				case idle <- struct{}{}:
				default:
				}
			})
			worker.splitReadinessWake(workerCtx, leases, nil)
			awaitPass := func(want int) {
				t.Helper()
				testwait.Until(t, fmt.Sprintf("%s targeted worker's pass %d", name, want), func() (int, bool) {
					passes := 0
					for _, entry := range loggedRecords(&logs) {
						if entry["msg"] == "dispatch duty: leased pass ran" && entry["lease"] == windowReadinessRepairLease {
							passes++
						}
					}
					return passes, passes >= want
				})
			}
			awaitPass(1)
			armed := testwait.Until(t, name+" worker's first timer or idle signal", func() ([]time.Time, bool) {
				armed := clock.Armed()
				return armed, len(armed) != 0 || len(idle) != 0
			})
			now, err := worker.windowClock(ctx)
			if err != nil || !now.Before(deadline) {
				t.Fatalf("%s worker did not reach its startup wait before the database deadline: now=%s deadline=%s error=%v", name, now, deadline, err)
			}
			if reads, listings := counts(); reads != setupReads || listings != setupListings {
				t.Fatalf("%s worker read before the deadline: by-number=%d, listings=%d", name, reads-setupReads, listings-setupListings)
			}
			var timerAt time.Time
			if len(armed) != 0 {
				timerAt = armed[0]
				delay := timerAt.Sub(clock.Now())
				earliest := max(windowWakeGap, deadline.Sub(now))
				latest := max(windowWakeGap, deadline.Sub(beforeBoot))
				if len(armed) != 1 || delay < earliest-time.Millisecond || delay > latest+time.Millisecond {
					t.Fatalf("%s worker armed %v with delay %s for database deadline %s", name, armed, delay, deadline)
				}
				scheduled = true
			}
			t.Logf("%s worker finished its startup pass at %s before persisted deadline %s, timer=%t",
				name, now, deadline, scheduled)
			afterBoot(t, clock, timerAt, awaitPass)
		})
		return scheduled
	}

	firstScheduled := run("first", first, func(testing.TB, *clocktest.Fake, time.Time, func(int)) {})
	t.Log("first targeted worker cancelled and joined before starting its replacement")
	replacement := NewWindowReconcile(first.pool, first.github, first.ci, first.repos, nil)
	replacement.readiness = first.readiness
	var elapsedDeadline time.Time
	restartedScheduled := run("replacement", replacement, func(t testing.TB, clock *clocktest.Fake, timerAt time.Time, awaitPass func(int)) {
		var dbNow, fallback time.Time
		err := first.pool.QueryRow(ctx, `with age(delta) as (
				select greatest(interval '0', $1::timestamptz - statement_timestamp()) + interval '1 second'
			)
			update pull_request_window_facts set
				github_readiness = `+shiftedReadinessObservation("age.delta")+`,
				github_readiness_fence = jsonb_set(github_readiness_fence, '{retry_at}',
					to_jsonb((github_readiness_fence->>'retry_at')::timestamptz - age.delta))
			from age where repo = 'acme/widgets' and number = 7
			returning statement_timestamp(),
				(github_readiness_fence->>'retry_at')::timestamptz,
				(github_readiness->>'read_at')::timestamptz + interval '15 seconds'`,
			deadline).Scan(&dbNow, &elapsedDeadline, &fallback)
		if err != nil || !elapsedDeadline.Before(dbNow) || !fallback.After(dbNow) {
			t.Fatalf("advance only the persisted deadline to due: fence=%s fallback=%s now=%s err=%v", elapsedDeadline, fallback, dbNow, err)
		}
		fake.mu.Lock()
		fake.direct[7] = readinessTestPull("MERGEABLE", "base")
		fake.mu.Unlock()
		if timerAt.IsZero() {
			clock.Advance(15 * time.Second)
		} else {
			clock.Set(timerAt)
			awaitPass(2)
		}
	})
	got := observation()
	reads, listings := counts()
	reads, listings = reads-setupReads, listings-setupListings
	t.Logf("after the persisted deadline without a wake: conflict=%s pending=%t by-number=%d listings=%d (setup listings=%d)",
		got.Conflict, got.MergeabilityPending, reads, listings, setupListings)
	if !firstScheduled || !restartedScheduled || reads != 1 || listings != 0 ||
		got.Conflict != "MERGEABLE" || got.MergeabilityPending || got.Head != "head-7" || got.Base != "base" ||
		got.BaseRef != "main" || got.Review != "APPROVED" || got.ReadAt.Before(elapsedDeadline) {
		t.Fatalf("pending mergeability did not resume at the persisted deadline: first timer=%t replacement timer=%t, by-number=%d want 1, listings=%d want 0, readiness=%+v",
			firstScheduled, restartedScheduled, reads, listings, got)
	}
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
			jsonb_set(github_readiness, '{read_at}', to_jsonb(clock_timestamp() - interval '6 minutes')),
			github_readiness_fence = jsonb_set(github_readiness_fence - 'head_repair_at', '{retry_at}',
				to_jsonb(clock_timestamp() - interval '6 minutes'), false)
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

func TestReadinessLateIncompleteReadKeepsTheNewerPendingMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("UNKNOWN", "base")}
	primeReadiness(t, r)
	repo := "acme/widgets"
	var held mergewindow.GitHubReadiness
	if err := r.pool.QueryRow(ctx, `select github_readiness from pull_request_window_facts
		where repo = $1 and number = 7`, repo).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !held.MergeabilityPending || held.NonCandidate || held.Rules == nil || held.HeadChecks == nil {
		t.Fatalf("control: want covered readiness for a pending merge, got %+v", held)
	}
	older := held
	older.ReadAt = held.ReadAt.Add(-time.Second)
	pull := windowGitHubPull{Number: 7, State: "OPEN", Head: held.Head, BaseRef: held.BaseRef, Mergeable: "UNKNOWN", ReviewsUnread: true}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	if covered, err := r.storeReadinessSubject(ctx, windowReadinessRepo{windowRepo: parsed, trunk: "main"}, pull, older.ReadAt, &older, nil); err != nil || !covered {
		t.Errorf("an older unread review left the newer read incomplete: covered=%t, %v", covered, err)
	}
	if err := r.reserveReadinessHeadRepair(ctx, repo, windowReadinessRepair{number: 7, head: held.Head, baseRef: held.BaseRef}, older.ReadAt, false); err != nil {
		t.Fatal(err)
	}
	var repairAt *time.Time
	if err := r.pool.QueryRow(ctx, `select (github_readiness_fence->>'head_repair_at')::timestamptz
		from pull_request_window_facts where repo = $1 and number = 7`, repo).Scan(&repairAt); err != nil || repairAt != nil {
		t.Errorf("an older missing answer set a retry on the newer read, got %v, %v", repairAt, err)
	}
}

type readinessRunTest struct {
	r          *WindowReconcile
	fake       *windowTestGitHub
	in         *Intake
	run        *windowRunLoop
	wake       chan struct{}
	logs       lockedBuffer
	lists      atomic.Int32
	reads      atomic.Int32
	lightReads atomic.Int32
	boot       *mergewindow.GitHubReadiness
	hasFeed    bool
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
		} else if strings.Contains(query, "p0:pullRequest") {
			if strings.Contains(query, "readinessHead:statusCheckRollup") {
				rig.reads.Add(1)
			} else if strings.Contains(query, "potentialMergeCommit") {
				rig.lightReads.Add(1)
			}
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

func (rig *readinessRunTest) pushBase(t *testing.T, delivery, before, after string) {
	t.Helper()
	now, err := rig.r.windowClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body := windowPushBody(before, after, "unrelated.txt")
	body["repository"].(map[string]any)["pushed_at"] = now.Unix()
	push := windowBodyEnvelope(t, delivery, "push.branch.main", "push", body)
	if _, err := rig.in.route(t.Context(), nil, push); err != nil {
		t.Fatal(err)
	}
}

func (rig *readinessRunTest) editPull(t *testing.T, delivery string) {
	t.Helper()
	ctx := t.Context()
	now, err := rig.r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	body := windowPullRequestBody("edited", 7, "head-7", now.UTC().Format(time.RFC3339Nano), 1, 2, 1)
	body["changes"] = map[string]any{"title": map[string]any{"from": "the old title"}}
	if _, err := rig.in.route(ctx, nil, windowBodyEnvelope(t, delivery, "pr.7", "pull_request", body)); err != nil {
		t.Fatal(err)
	}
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
	rig.ageReadinessFacts(t, d)
	before := rig.repairPasses()
	rig.run.clock.Advance(d)
	rig.wake <- struct{}{}
	if rig.hasFeed {
		rig.awaitRepairs(t, before+1)
	}
	rig.run.next(t, "the ordinary Run loop after advancing the clock")
}

func (rig *readinessRunTest) ageReadinessFacts(t *testing.T, d time.Duration) {
	t.Helper()
	_, err := rig.r.pool.Exec(t.Context(), `
		with shifted_heads as (
			update pull_request_heads set checked_at = checked_at - $1::interval
			where lower(repo) = 'acme/widgets'
		)
		update pull_request_window_facts set
			github_readiness = `+shiftedReadinessObservation("$1::interval")+`,
			github_readiness_fence = case when github_readiness_fence is not null then
				(github_readiness_fence - 'head_repair_at' - 'head_repair_held_at' - 'retry_at') || jsonb_strip_nulls(jsonb_build_object(
					'head_repair_at', (github_readiness_fence->>'head_repair_at')::timestamptz - $1::interval,
					'head_repair_held_at', (github_readiness_fence->>'head_repair_held_at')::timestamptz - $1::interval,
					'retry_at', (github_readiness_fence->>'retry_at')::timestamptz - $1::interval))
				end,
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
	if _, err := rig.r.pool.Exec(t.Context(), `update merge_window_events
		set recorded_at = recorded_at - $1::interval, event_at = event_at - $1::interval
		where repo = 'acme/widgets' and kind = 'main_push'`, d); err != nil {
		t.Fatal(err)
	}
}

// shiftedReadinessObservation is the stored observation github_readiness with its read time and
// the census it owes (census_owed_from) moved back by the interval by, as a test moves the
// database's times back to stand for time that passed.
func shiftedReadinessObservation(by string) string {
	return `(github_readiness - 'read_at' - 'census_owed_from') || jsonb_strip_nulls(jsonb_build_object(
		'read_at', (github_readiness->>'read_at')::timestamptz - ` + by + `,
		'census_owed_from', (github_readiness->>'census_owed_from')::timestamptz - ` + by + `))`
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

// TestReadinessWaitAfterAFailedReadArmsItsMinute refuses each targeted read of #7, so the repair
// holds acme/widgets for one minute (windowReadinessRetryAfter). Before that retry the window's row
// of the repository is deleted, as before the window's first read: at the retry the repair reads
// nothing from GitHub and arms its next pass a minute later, not at the refused read's retry, which
// has then passed.
func TestReadinessWaitAfterAFailedReadArmsItsMinute(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	seedDueReadinessPulls(t, r, fake, 7, 7)
	var refusing, refuse atomic.Bool
	refusing.Store(true)
	fake.beforeDirectOf = func(repo string) {
		if repo == "acme/widgets" && refusing.Load() {
			refuse.Store(true)
		}
	}
	fake.reply = func(w http.ResponseWriter, _, _ string) bool {
		if refuse.Swap(false) {
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		return false
	}
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.clock = censusPacingClock{r.clock.(*clocktest.Fake)}
		r.splitReadinessWake(ctx, leases, nil)
	})
	passes := func(want int) {
		t.Helper()
		testwait.Until(t, "the readiness repair's pass to release its lease", func() (int, bool) {
			runs := 0
			for _, record := range loggedRecords(&logs) {
				if record["msg"] == "dispatch duty: leased pass ran" && record["lease"] == windowReadinessRepairLease {
					runs++
				}
			}
			return runs, runs >= want
		})
	}
	passes(1)
	retry := clock.AwaitArmed(t, "the retry of the refused read", 1)[0]
	if delay := retry.Sub(clock.Now()); delay != windowReadinessRetryAfter || scaleReadinessStored(t, r, 7) {
		t.Fatalf("control: the refused read armed a %s retry and stored #7 %t, want the %s wait and #7 unread",
			delay, scaleReadinessStored(t, r, 7), windowReadinessRetryAfter)
	}
	refusing.Store(false)
	if _, err := r.pool.Exec(ctx, `delete from merge_window_repositories where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	requests := fake.requests.Load()
	clock.Set(retry)
	passes(2)
	next := clock.AwaitArmed(t, "the pass after the wait for the window's first read", 1)[0]
	if delay := next.Sub(clock.Now()); delay != windowReadinessRetryAfter {
		t.Fatalf("after a refused read, a repository that waits for the window's first read armed its next pass %s later, want %s",
			delay, windowReadinessRetryAfter)
	}
	if got := fake.requests.Load() - requests; got != 0 {
		t.Fatalf("the repair sent %d GitHub requests while it waited for the window's first read, want none", got)
	}
}

// A read the repair fails, as a refused request, holds its repository for a minute, but another
// pull request of that repository whose conflict retry falls due sooner is read at its own time,
// on the database clock: #7, due when the failed pass selected it, waits for the hold.
func TestReadinessRepairKeepsAnotherPullsRetryAfterAFailedRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	seedDueReadinessPulls(t, r, fake, 7, 8)
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if !scaleReadinessStored(t, r, 7) || !scaleReadinessStored(t, r, 8) {
		t.Fatal("control: the first read did not store #7 and #8")
	}
	before, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set
		github_readiness_fence = case when number = 8 then coalesce(github_readiness_fence, '{}') || jsonb_build_object(
			'retry', true, 'retries', 1, 'retry_at', clock_timestamp() + interval '30 seconds') else github_readiness_fence end,
		github_readiness_invalidated_at = case when number = 7 then clock_timestamp() else github_readiness_invalidated_at end
		where repo = 'acme/widgets' and number in (7, 8)`); err != nil {
		t.Fatal(err)
	}
	var refused atomic.Int32
	fake.mu.Lock()
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !strings.Contains(query, "pullRequest(number:") {
			return false
		}
		refused.Add(1)
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	fake.mu.Unlock()
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.clock = censusPacingClock{r.clock.(*clocktest.Fake)}
		r.splitReadinessWake(ctx, leases, nil)
	})
	awaitLeaseLine(t, &logs, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	next := clock.AwaitArmed(t, "the pass after the refused read of #7", 1)[0]
	if refused.Load() == 0 {
		t.Fatal("control: the repair did not ask GitHub for #7")
	}
	after, err := r.windowClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := after.Sub(before)
	if delay := next.Sub(clock.Now()); delay < 30*time.Second-elapsed || delay > 30*time.Second+elapsed {
		t.Fatalf("after a refused read of #7 the repair armed its next pass %s later, want #8's conflict retry 30s after the setup, %s of database time ago", delay, elapsed)
	}
}

// A repair read that answers a pull request less than five minutes after its invalidation owes the
// census a listing (windowReadinessEventCensus), so the repair wakes the census: the census then
// counts its deadline from that read, not from a look it took while the pull request was unread.
// A repair read long after the invalidation owes no listing and wakes nothing.
//
// Fails where the repair stores a read that owes a listing without waking the census, or wakes it
// for a read that owes none.
func TestReadinessRepairWakesTheCensusForAnEventItRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	listener := listenConn(t, ctx, r.pool, MergeWindowReadinessBackstopChannel)
	seedDueReadinessPulls(t, r, fake, 7, 7)
	if _, err := r.refreshGitHubReadiness(ctx); err != nil && !errors.Is(err, errReadinessIncomplete) {
		t.Fatal(err)
	}
	if !scaleReadinessStored(t, r, 7) {
		t.Fatal("control: the repair did not store #7")
	}
	if got := notificationsBeforeMarker(t, ctx, r.pool, listener, MergeWindowReadinessBackstopChannel); len(got) == 0 || got[0].Payload != "" {
		t.Errorf("the repair read of #7 right after its invalidation did not wake the census: %v", got)
	}
	tag, err := r.pool.Exec(ctx, `update pull_request_window_facts set
		github_readiness_invalidated_at = github_readiness_invalidated_at - interval '10 minutes',
		github_readiness = jsonb_set(github_readiness, '{census_owed_from}',
			to_jsonb((github_readiness->>'census_owed_from')::timestamptz - interval '10 minutes')),
		github_readiness_fence = jsonb_build_object('head', head_sha, 'retry', true, 'retries', 1,
			'retry_at', clock_timestamp() - interval '1 second')
		where repo = 'acme/widgets' and number = 7 and github_readiness ? 'census_owed_from'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("setup: owe #7 a retry ten minutes after its invalidation: %v, %v", tag, err)
	}
	reads := readinessReadsOfSeven(fake)
	if _, err := r.refreshGitHubReadiness(ctx); err != nil && !errors.Is(err, errReadinessIncomplete) {
		t.Fatal(err)
	}
	again := readinessReadsOfSeven(fake) - reads
	if again == 0 {
		t.Fatal("control: the repair did not read #7 for its retry")
	}
	requireNotifiedBeforeMarker(t, ctx, r.pool, listener, MergeWindowReadinessBackstopChannel,
		"a repair read ten minutes after the invalidation", false)
}

// A repair read answers #7 right after its invalidation, so the census owes a listing five minutes
// after its last attempt (windowReadinessEventCensus). A census attempt then starts less than five
// minutes after that invalidation, which leaves the listing owed. Another event then makes #7
// unread again. A review event clears only the review, so the early read's conflict answer stays:
// the census still owes its listing at most five minutes after its last attempt, as main's census
// every five minutes would list. In the control a push to #7 clears every answer of the early read,
// and no listing is owed for it.
//
// Fails where a later invalidation that keeps an early read's answers takes away the listing that
// read owes, which leaves those answers uncorrected until the hourly census.
func TestGitHubReadinessAnEventThatKeepsAnEarlyReadsAnswersKeepsItsCensus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		p    map[string]string
		owed bool
	}{
		{"a review keeps the conflict answer", map[string]string{"kind": "review", "number": "7", "action": "submitted", "state": "approved", "head_sha": "head-7"}, true},
		{"control, a push to the pull clears every answer", map[string]string{"kind": "pr", "number": "7", "action": "synchronize"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			seedWindowRepository(t, ctx, r.pool)
			seedDueReadinessPulls(t, r, fake, 7, 7)
			if _, err := r.refreshGitHubReadiness(ctx); err != nil && !errors.Is(err, errReadinessIncomplete) {
				t.Fatal(err)
			}
			if !scaleReadinessStored(t, r, 7) {
				t.Fatal("control: the repair did not store #7")
			}
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories set github_readiness_complete_at = clock_timestamp()
				where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			owed := func() (string, time.Duration) {
				t.Helper()
				scopes, err := r.owedReadinessScopes(ctx, []string{"acme/widgets"})
				if err != nil || len(scopes) != 1 {
					t.Fatalf("read the census due of acme/widgets: %v, %v", scopes, err)
				}
				return scopes[0].reason, scopes[0].due.Sub(r.clock.Now())
			}
			if reason, _ := owed(); reason != "pull request event" {
				t.Fatalf("control: after an early read of #7 and a census attempt inside its five minutes the census is due for %q; want a listing for the event", reason)
			}
			tx, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := invalidateWindowReadiness(ctx, tx, windowSource{repo: "acme/widgets", p: tc.p}); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var unread bool
			if err := r.pool.QueryRow(ctx, `select github_readiness_invalidated_at > (github_readiness->>'read_at')::timestamptz
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&unread); err != nil || !unread {
				t.Fatalf("control: the event did not make #7 unread: %t, %v", unread, err)
			}
			reason, wait := owed()
			if tc.owed && (reason != "pull request event" || wait > windowReadinessPushDelay) {
				t.Errorf("after an event that keeps the early read's answers the census is due for %q in %s; want the listing for the early read within %s", reason, wait, windowReadinessPushDelay)
			}
			if !tc.owed && reason == "pull request event" {
				t.Errorf("after an event that clears every answer of the early read the census still owes a listing for it, in %s", wait)
			}
		})
	}
}

func primeNativeReviewPolicyPull(t *testing.T, mergeable string, more ...int) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, t.Context(), r.pool)
	seedNativeConflictReadinessSubject(t, r, "acme/widgets")
	p := readinessTestPull(mergeable, "base")
	p["reviewDecision"], p["fullDatabaseId"] = "REVIEW_REQUIRED", "700"
	p["repository"] = map[string]any{"fullDatabaseId": "300"}
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "QUEUED", "", 9511)
	fake.pulls, fake.direct[7] = []map[string]any{p}, p
	for _, number := range more {
		seedNativeReviewPolicySubject(t, r, fake, number, mergeable)
	}
	primeReadiness(t, r)
	held := readGitHubReadinessTest(t, r)
	if rules, _ := held["rules"].(map[string]any); held["non_candidate"] != true || held["review"] != "REVIEW_REQUIRED" ||
		rules == nil || held["head_checks"] == nil {
		t.Fatalf("control: expected a native review-policy pull with its rules and head checks, got %v", held)
	}
	return r, fake
}

func seedNativeReviewPolicySubject(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, number int, mergeable string) {
	t.Helper()
	ctx := t.Context()
	issue, head := fmt.Sprintf("LINK-%d", number), fmt.Sprintf("head-%d", number)
	seedWindowHead(t, ctx, r.pool, "acme/widgets", number, "main")
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'LINK', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)`, []any{issue, number}},
		{`update pull_request_heads set pull_repository_id = 300, pull_request_id = $2
			where repo = 'acme/widgets' and number = $1`, []any{number, 100 * number}},
		{`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default/work', 'work')`, []any{issue}},
		{`insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
			values ('acme/widgets', $1, $2, 'default/work')`, []any{number, issue}},
	} {
		if _, err := r.pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	p := windowTestPull(number, "main")
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	p["reviewDecision"], p["mergeable"], p["fullDatabaseId"] = "REVIEW_REQUIRED", mergeable, fmt.Sprint(100*number)
	p["repository"] = map[string]any{"fullDatabaseId": "300"}
	p["statusCheckRollup"] = readinessCheckRollup(head, "ci-ok", "QUEUED", "", int64(9500+number))
	p["potentialMergeCommit"] = map[string]any{"oid": "test-merge-" + head, "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
	fake.pulls, fake.direct[number] = append(fake.pulls, p), p
}

const (
	readinessCensusAt = `(select greatest(github_readiness_complete_at, github_readiness_empty_at)
		from merge_window_repositories where repo = 'acme/widgets')`
	staleReadinessRead  = readinessCensusAt + ` - interval '5 minutes 1 second'`
	periodReadinessRead = readinessCensusAt
	fiveMinuteBoundary  = `date_bin('5 minutes', now(), timestamptz '2000-01-01 00:00:00+00')`
)

func setReadinessRead(t *testing.T, r *WindowReconcile, number int, at string) {
	t.Helper()
	var read *time.Time
	if err := r.pool.QueryRow(t.Context(), `update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(`+at+`))
		where repo = 'acme/widgets' and number = $1
		returning (github_readiness->>'read_at')::timestamptz`, number).Scan(&read); err != nil || read == nil {
		t.Fatalf("set the readiness read of #%d to %s: %v, %v", number, at, read, err)
	}
}

func setReadinessPeriod(t *testing.T, r *WindowReconcile, census, read string) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `delete from merge_window_event_gaps where repo = 'acme/widgets' or repo is null;
		update merge_window_repositories set github_readiness_complete_at = `+census+`, github_readiness_empty_at = null,
			base_moved_at = null, github_readiness_push_at = null, github_readiness_census_push_at = null,
			github_readiness_retry_at = null, github_readiness_census_failures = null
		where repo = 'acme/widgets';
		update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(`+read+`))
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessRepairReadsTheRollupOfAPendingNativeReviewPolicyPull(t *testing.T) {
	t.Parallel()
	r, fake := primeNativeReviewPolicyPull(t, "UNKNOWN")
	if held := readGitHubReadinessTest(t, r); held["mergeability_pending"] != true {
		t.Fatalf("control: expected pending mergeability, got %v", held)
	}
	setReadinessRead(t, r, 7, staleReadinessRead)
	before := fake.initialReads[7]
	if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fake.initialReads[7] - before; got != 1 {
		t.Fatalf("the repair read #7 %d times, want 1", got)
	}
	if held := readGitHubReadinessTest(t, r); held["head_checks"] == nil {
		t.Fatalf("the repair of a native review-policy pull dropped its head checks: %v", held)
	}
}

func TestReadinessRereadsANativeReviewPolicyPullEveryFiveMinutes(t *testing.T) {
	t.Parallel()
	r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE")
	if held := readGitHubReadinessTest(t, r); held["mergeability_pending"] == true {
		t.Fatalf("control: expected settled mergeability, got %v", held)
	}
	for _, step := range []struct {
		read string
		want int
	}{{periodReadinessRead, 0}, {staleReadinessRead, 1}} {
		setReadinessRead(t, r, 7, step.read)
		before := fake.initialReads[7]
		if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := fake.initialReads[7] - before; got != step.want {
			t.Fatalf("after a read at %s, got %d by-number reads, want %d", step.read, got, step.want)
		}
	}
}

func TestReadinessRereadsStaggeredNativeReviewPolicyPullsTogether(t *testing.T) {
	t.Parallel()
	r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE", 8)
	var stored bool
	if err := r.pool.QueryRow(t.Context(), `select github_readiness->>'non_candidate' = 'true'
		and github_readiness->>'review' = 'REVIEW_REQUIRED' and github_readiness->>'pull_id' = '800'
		from pull_request_window_facts where repo = 'acme/widgets' and number = 8`).Scan(&stored); err != nil || !stored {
		t.Fatalf("control: #8 is not stored as a native review-policy pull: %t, %v", stored, err)
	}
	setReadinessRead(t, r, 7, staleReadinessRead)
	setReadinessRead(t, r, 8, readinessCensusAt+` - interval '1 second'`)
	var queries, rules atomic.Int64
	fake.mu.Lock()
	fake.readinessQueryTime = func(string, string) { queries.Add(1) }
	fake.readinessRuleTime = func(string) { rules.Add(1) }
	before7, before8 := fake.initialReads[7], fake.initialReads[8]
	fake.mu.Unlock()
	if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got7, got8 := readinessByNumberReads(fake, 7)-before7, readinessByNumberReads(fake, 8)-before8; got7 != 1 || got8 != 1 {
		t.Fatalf("the repair read #7 %d times and #8 %d times, want each once", got7, got8)
	}
	if queries.Load() != 1 || rules.Load() > 1 {
		t.Fatalf("the repair of two review-policy pulls sent %d GraphQL queries and %d rules reads, want one query and at most one rules read",
			queries.Load(), rules.Load())
	}
}

func TestReadinessLeavesANativeReviewPolicyPullToItsCensus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setup, read string
		want              int
	}{
		{"an owed event gap", `insert into merge_window_event_gaps (repo, reason, recorded_at)
			values ('acme/widgets', 'test gap', clock_timestamp())`, staleReadinessRead, 0},
		{"an hourly recovery", `update merge_window_repositories set github_readiness_complete_at = clock_timestamp() - interval '61 minutes',
			github_readiness_empty_at = null where repo = 'acme/widgets'`, staleReadinessRead, 0},
		{"a failing census due to retry", `insert into merge_window_event_gaps (repo, reason, recorded_at)
			values ('acme/widgets', 'test gap', clock_timestamp());
			update merge_window_repositories set github_readiness_census_failures = 1 where repo = 'acme/widgets'`, staleReadinessRead, 0},
		{"a failing hourly census due to retry", `update merge_window_repositories
			set github_readiness_complete_at = clock_timestamp() - interval '65 minutes', github_readiness_empty_at = null,
				github_readiness_census_failures = 1, github_readiness_retry_at = clock_timestamp() - interval '1 second'
			where repo = 'acme/widgets'`, staleReadinessRead, 0},
		{"a failing census waiting to retry", `insert into merge_window_event_gaps (repo, reason, recorded_at)
			values ('acme/widgets', 'test gap', clock_timestamp());
			update merge_window_repositories set github_readiness_census_failures = 1,
				github_readiness_retry_at = clock_timestamp() + interval '5 minutes' where repo = 'acme/widgets'`, staleReadinessRead, 1},
		{"a closed task issue", `update issues set closed_at = clock_timestamp(), status = 'done' where key = 'LINK-1'`, staleReadinessRead, 0},
		{"an incomplete census waiting to retry", `insert into merge_window_event_gaps (repo, reason, recorded_at)
			values ('acme/widgets', 'test gap', clock_timestamp());
			update merge_window_repositories set github_readiness_retry_at = clock_timestamp() + interval '5 minutes'
			where repo = 'acme/widgets'`, staleReadinessRead, 1},
		{"an empty listing just after the read", `update merge_window_repositories set github_readiness_empty_at = clock_timestamp()
			where repo = 'acme/widgets'`, readinessCensusAt + ` - interval '1 second'`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE")
			if _, err := r.pool.Exec(t.Context(), tc.setup); err != nil {
				t.Fatal(err)
			}
			setReadinessRead(t, r, 7, tc.read)
			before := readinessByNumberReads(fake, 7)
			if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := readinessByNumberReads(fake, 7) - before; got != tc.want {
				t.Fatalf("with %s the repair read #7 %d times, want %d", tc.name, got, tc.want)
			}
		})
	}
}

func TestReadinessLeavesTheLastPeriodOfAnHourToItsCensus(t *testing.T) {
	t.Parallel()
	r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE")
	for _, step := range []struct {
		census, read string
		want         int
	}{
		{fiveMinuteBoundary + ` - interval '30 minutes'`, fiveMinuteBoundary + ` - interval '30 minutes 1 second'`, 1},
		{fiveMinuteBoundary + ` - interval '55 minutes 0.001 seconds'`, fiveMinuteBoundary + ` - interval '0.001 seconds'`, 0},
	} {
		for attempt := 0; ; attempt++ {
			setReadinessPeriod(t, r, step.census, step.read)
			before := readinessByNumberReads(fake, 7)
			if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := readinessByNumberReads(fake, 7) - before
			var crossed bool
			if err := r.pool.QueryRow(t.Context(), `select clock_timestamp() >= github_readiness_complete_at + interval '1 hour'
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&crossed); err != nil {
				t.Fatal(err)
			}
			if crossed && attempt < 2 {
				continue
			}
			if got != step.want || crossed {
				t.Fatalf("with the census at %s and a read at %s, the repair read #7 %d times, want %d (hour passed: %t)",
					step.census, step.read, got, step.want, crossed)
			}
			break
		}
	}
}

func TestReadinessReadsOnlyAMissedReviewPolicyPullWhileItsCensusWaitsToRetry(t *testing.T) {
	t.Parallel()
	r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE", 8)
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts
			set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(case number when 7 then now() - interval '10 minutes'
				else `+fiveMinuteBoundary+` - interval '1 second' end))
			where repo = 'acme/widgets' and number in (7, 8);
		insert into merge_window_event_gaps (repo, reason, recorded_at) values ('acme/widgets', 'test gap', now());
		update merge_window_repositories set github_readiness_retry_at = now() + interval '4 minutes 59 seconds'
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	before7, before8 := readinessByNumberReads(fake, 7), readinessByNumberReads(fake, 8)
	if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got7, got8 := readinessByNumberReads(fake, 7)-before7, readinessByNumberReads(fake, 8)-before8; got7 != 1 || got8 != 0 {
		t.Fatalf("while an incomplete census waits to retry, the repair read the missed #7 %d times and the served #8 %d times, want 1 and 0",
			got7, got8)
	}
}

func TestReadinessCensusForAGapTakesThePlaceOfTheNextPeriodRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setup string
		more        []int
		read        string
		wait        time.Duration
	}{
		{"a gap after a read in this period", "", nil, `now() - interval '1 minute'`, 3 * time.Minute},
		{"a gap beside a closed pull read in an earlier period", `update issues set closed_at = now(), status = 'done' where key = 'LINK-8';
			update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(now() - interval '6 minutes'))
			where repo = 'acme/widgets' and number = 8;`, []int{8}, `now() - interval '1 minute'`, 3 * time.Minute},
		{"a gap beside an open pull read in an earlier period", `update pull_request_window_facts
			set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(now() - interval '6 minutes'))
			where repo = 'acme/widgets' and number = 8;`, []int{8}, `now() - interval '1 minute'`, 0},
		{"a gap after the period of the read ended", "", nil, `now() - interval '6 minutes'`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE", tc.more...)
			setReadinessPeriod(t, r, `now() - interval '7 minutes'`, tc.read)
			forgetReadinessCensusStarts(r)
			if _, err := r.pool.Exec(t.Context(), tc.setup+`
				insert into merge_window_event_gaps (repo, reason, recorded_at) values ('acme/widgets', 'test gap', now())`); err != nil {
				t.Fatal(err)
			}
			var rules atomic.Int64
			fake.mu.Lock()
			fake.readinessRuleTime = func(string) { rules.Add(1) }
			reads, lists := fake.initialReads[7], fake.listReads
			fake.mu.Unlock()
			count := func() (int, int) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				return fake.initialReads[7] - reads, fake.listReads - lists
			}
			next, err := r.readOwedGitHubReadiness(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
				t.Fatal(err)
			}
			read, listed := count()
			if tc.wait == 0 {
				if listed != 1 || read != 1 || rules.Load() != 1 {
					t.Fatalf("with %s, the census and the repair listed %d times, read #7 %d times and read the rules %d times, want 1 of each",
						tc.name, listed, read, rules.Load())
				}
				return
			}
			if wait := next.Sub(r.clock.Now()); listed != 0 || read != 0 || rules.Load() != 0 || wait <= tc.wait-10*time.Second || wait > tc.wait {
				t.Fatalf("with %s, the census and the repair listed %d times, read #7 %d times and read the rules %d times, "+
					"and set the census %s ahead; want none and %s", tc.name, listed, read, rules.Load(), wait, tc.wait)
			}
			shift := fmt.Sprintf("interval '%d seconds'", int((tc.wait+time.Second)/time.Second))
			if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories
					set github_readiness_complete_at = github_readiness_complete_at - `+shift+` where repo = 'acme/widgets';
				update pull_request_window_facts set github_readiness = `+shiftedReadinessObservation(shift)+` where repo = 'acme/widgets';
				update merge_window_event_gaps set recorded_at = recorded_at - `+shift+` where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			if _, err := r.readOwedGitHubReadiness(t.Context()); err != nil {
				t.Fatal(err)
			}
			if read, listed = count(); listed != 1 || read != 1 || rules.Load() != 1 {
				t.Fatalf("at the deadline, the census listed %d times, read #7 %d times and read the rules %d times, want 1 of each",
					listed, read, rules.Load())
			}
		})
	}
}

func TestReadinessDoesNotRereadAServedReviewPolicyPullBesideAMissingOne(t *testing.T) {
	t.Parallel()
	r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE", 8)
	setReadinessPeriod(t, r, `now() - interval '6 minutes'`, `now() - interval '6 minutes 1 second'`)
	setReadinessRead(t, r, 8, staleReadinessRead)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	before7, before8, lists := fake.initialReads[7], fake.initialReads[8], fake.listReads
	fake.mu.Unlock()
	for pass := range 3 {
		_, err := r.refreshGitHubReadiness(t.Context())
		switch {
		case pass == 0 && !errors.Is(err, errReadinessIncomplete):
			t.Fatalf("the first repair, which GitHub answered without #7, returned %v, want an incomplete read", err)
		case pass > 0 && err != nil:
			t.Fatalf("repair %d: %v", pass+1, err)
		}
		switch pass {
		case 0:
			var reserved bool
			if err := r.pool.QueryRow(t.Context(), `select github_readiness_fence->>'head_repair_at' is not null
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&reserved); err != nil || !reserved {
				t.Fatalf("the first repair reserved no retry for the missing #7: %t, %v", reserved, err)
			}
		case 1:
			if _, err := r.pool.Exec(t.Context(), `insert into merge_window_event_gaps (repo, reason, recorded_at)
				values ('acme/widgets', 'test gap', now())`); err != nil {
				t.Fatal(err)
			}
			next, err := r.readOwedGitHubReadiness(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if wait := next.Sub(r.clock.Now()); wait < 3*time.Minute {
				t.Fatalf("a gap after the second repair set the census %s ahead, want at least 3m: the retry of #7 and the next period of #8", wait)
			}
		}
	}
	fake.mu.Lock()
	listed := fake.listReads - lists
	fake.mu.Unlock()
	if got7, got8 := readinessByNumberReads(fake, 7)-before7, readinessByNumberReads(fake, 8)-before8; got7 != 1 || got8 != 1 || listed != 0 {
		t.Fatalf("beside a pull GitHub left out and a gap, three repairs and a census asked for #7 %d times, read #8 %d times "+
			"and listed %d times, want each pull once and no listing", got7, got8, listed)
	}
}

func TestReadinessReadsEachOfFortyOneReviewPolicyPullsOnce(t *testing.T) {
	t.Parallel()
	more := make([]int, 0, windowRepairReads)
	for number := 8; number < 8+windowRepairReads; number++ {
		more = append(more, number)
	}
	last := more[len(more)-1]
	r, fake := primeNativeReviewPolicyPull(t, "MERGEABLE", more...)
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(`+staleReadinessRead+`)),
			github_readiness_fence = case when number = $1 then coalesce(github_readiness_fence, '{}'::jsonb) ||
				jsonb_build_object('head_repair_at', clock_timestamp() - interval '6 minutes') else github_readiness_fence end
		where repo = 'acme/widgets'`, last); err != nil {
		t.Fatal(err)
	}
	var rules atomic.Int64
	fake.mu.Lock()
	fake.readinessRuleTime = func(string) { rules.Add(1) }
	before := maps.Clone(fake.initialReads)
	fake.mu.Unlock()
	for pass := range 2 {
		if _, err := r.refreshGitHubReadiness(t.Context()); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	var current bool
	if err := r.pool.QueryRow(t.Context(), `select coalesce(jsonb_typeof(f.github_readiness->'rules') = 'object'
			and jsonb_typeof(f.github_readiness->'head_checks') = 'object'
			and (f.github_readiness#>>'{rules,read_at}')::timestamptz >= coalesce(
				(select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = f.repo), '-infinity')
			and (f.github_readiness->>'read_at')::timestamptz > `+readinessCensusAt+`, false)
		from pull_request_window_facts f where f.repo = 'acme/widgets' and f.number = $1`, last).Scan(&current); err != nil || !current {
		t.Errorf("#%d holds no fresh rules and head checks read under the current policy: %t, %v", last, current, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, number := range append([]int{7}, more...) {
		if got := fake.initialReads[number] - before[number]; got != 1 {
			t.Errorf("two repairs read #%d %d times, want 1", number, got)
		}
	}
	if rules.Load() != 2 {
		t.Errorf("two repairs of %d review-policy pulls read the rules %d times, want once each", 1+len(more), rules.Load())
	}
}
