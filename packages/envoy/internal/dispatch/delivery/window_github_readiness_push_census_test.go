package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	pushCensusRepo     = "acme/widgets"
	pushCensusBound    = 5 * time.Minute
	pushCensusListTime = 3 * time.Second
)

func TestGitHubReadinessPushCensusSixPushes(t *testing.T) {
	t.Parallel()
	testPushCensusTraffic(t, 10)
}

func TestGitHubReadinessPushCensusKeepsFirstDeadline(t *testing.T) {
	t.Parallel()
	testPushCensusTraffic(t, 2)
}

func testPushCensusTraffic(t *testing.T, pushEveryMinutes int) {
	t.Helper()
	f := newPushCensusFixture(t, "main", 100)
	listener := listenConn(t, t.Context(), f.r.pool, MergeWindowReadinessBackstopChannel)
	start, before, base := f.clock.Now(), f.requests.Load(), "base"
	beforeListings := f.listings.Load()
	var firstUnobserved time.Time
	var longestCoverage time.Duration
	missedDeadline := false
	var targeted int32
	for minute := range 61 {
		f.advanceTo(t, start.Add(time.Duration(minute)*time.Minute))
		if minute < 60 && minute%pushEveryMinutes == 0 {
			if firstUnobserved.IsZero() {
				firstUnobserved = f.clock.Now()
				missedDeadline = false
			}
			tip := fmt.Sprintf("base-%d", minute)
			f.answer(tip)
			f.push(t, "main", base, tip)
			base = tip
			if minute == 0 {
				if got := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(got) == 0 || got[0].Payload != "" {
					t.Errorf("the first push did not wake the readiness census: %v", got)
				}
			}
		}
		if !firstUnobserved.IsZero() {
			targeted += f.runTargeted(t)
		}
		listed, duration := f.runDue(t)
		if firstUnobserved.IsZero() {
			continue
		}
		age := f.clock.Now().Sub(firstUnobserved)
		if listed && f.covered(t, base) == f.pulls {
			longestCoverage = max(longestCoverage, age)
			if age > pushCensusBound+duration && !missedDeadline {
				t.Errorf("census stored base %s after %s, want at most five minutes plus its %s duration", base, age, duration)
			}
			firstUnobserved = time.Time{}
		} else if age >= pushCensusBound && !missedDeadline {
			t.Errorf("no census covered the first unobserved push by %s; %d of %d pulls have base %s", age, f.covered(t, base), f.pulls, base)
			missedDeadline = true
		}
	}
	if requests, named := f.requests.Load()-before, f.named.Load(); requests > 24 || targeted != 0 || named != 0 {
		t.Errorf("main moved every %d minutes: %d GraphQL requests, %d by number and %d from targeted repair, want at most 24 total and zero targeted", pushEveryMinutes, requests, named, targeted)
	}
	f.requireBase(t, base)
	t.Logf("main moved every %d minutes: %d GraphQL requests, %d censuses, %d by-number reads, longest wait for coverage %s",
		pushEveryMinutes, f.requests.Load()-before, f.listings.Load()-beforeListings, f.named.Load(), longestCoverage)
}

// A push census lists at the next point of the grid that the census at start set, every five
// minutes from that census's start, where a census that lists every five minutes lists, and not
// five minutes after the push. So a pull request that is ready only between two points of that grid
// costs what it costs under the five-minute census, whose listings at those points both see it wait
// for review: no read of its detail.
//
// Fails where a push census lists five minutes after the push: after a push at minute 2 it lists at
// minute 7, off the grid, while #7 is ready, and reads #7's detail, which the five-minute census
// never reads.
func TestGitHubReadinessCensusListsOnlyOnItsStartGrid(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	before := f.requests.Load()
	var listedAt []time.Duration
	for minute := time.Minute; minute <= 10*time.Minute; minute += time.Minute {
		f.advanceTo(t, windowTestStart.Add(minute))
		switch minute {
		case 2 * time.Minute:
			f.answer("base-2")
			f.push(t, "main", "base", "base-2")
		case 6 * time.Minute, 8 * time.Minute:
			f.fake.mu.Lock()
			pull := f.fake.pulls[0]
			pull["reviewDecision"] = map[time.Duration]string{6 * time.Minute: "APPROVED", 8 * time.Minute: "REVIEW_REQUIRED"}[minute]
			pull["statusCheckRollup"] = nil
			pull["potentialMergeCommit"].(map[string]any)["statusCheckRollup"] = nil
			f.fake.mu.Unlock()
		}
		if listed, _ := f.runDue(t); listed {
			listedAt = append(listedAt, minute)
		}
	}
	if fmt.Sprint(listedAt) != fmt.Sprint([]time.Duration{pushCensusBound}) {
		t.Errorf("after the census at start, a push at 2m0s made censuses at %v, want one at 5m0s, the next point of its grid", listedAt)
	}
	if got := f.requests.Load() - before; got != 2 {
		t.Errorf("ten minutes with one push sent %d GraphQL requests, want 2, one census's queue and listing: a census every five "+
			"minutes lists at 5m0s and 10m0s while #7 waits for review, and reads no detail of it", got)
	}
	f.requireBase(t, "base-2")
}

func TestGitHubReadinessPushCensusIdleTimer(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 100)
	const barrierChannel = "test_readiness_push_census_barrier"
	hub := &pglisten.Hub{Owner: "readiness-push-census-test", Dial: f.r.pool.Listener}
	wakes := hub.Wake(MergeWindowReadinessBackstopChannel)
	var notified atomic.Bool
	hub.Handle(MergeWindowReadinessBackstopChannel, func(payload string) {
		if payload == "" {
			notified.Store(true)
		}
	})
	barrier := make(chan struct{})
	hub.Handle(barrierChannel, func(string) { close(barrier) })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the readiness listener to stop", done)
	})
	testwait.Receive(t, "the hub to start listening", wakes)
	startPushCensusSweep(t, f.r, "idle readiness census", wakes)
	idleDeadline := f.clock.AwaitArmed(t, "the already covered repository's timer", 1)[0]
	f.advanceTo(t, f.clock.Now().Add(time.Minute))
	pushed := f.clock.Now()
	f.answer("new-base")
	f.push(t, "main", "base", "new-base")
	notifyMarker(t, t.Context(), f.r.pool, barrierChannel)
	testwait.Receive(t, "the listener to reach the marker after the push", barrier)
	if !notified.Load() {
		t.Fatalf("the only push left the idle sweep waiting on its previous timer at %s; %d of %d pulls moved", idleDeadline, f.covered(t, "new-base"), f.pulls)
	}
	deadline := f.clock.AwaitArmedWhere(t, "the sweep to rearm its timer after the push", func(armed []time.Time) bool {
		return len(armed) == 1 && !armed[0].Equal(idleDeadline)
	})[0]
	f.requireTimerCoverage(t, deadline, pushed, "new-base")
}

func TestGitHubReadinessPushCensusOrdinaryDiscovery(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	listener := listenConn(t, t.Context(), f.r.pool, MergeWindowReadinessBackstopChannel)
	f.answer("discovered-base")
	discovered, before := f.clock.Now(), f.requests.Load()
	if err := f.r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	ordinary := f.requests.Load() - before
	if ordinary == 0 {
		t.Fatal("control: the ordinary pass did not make any GraphQL requests")
	}
	var base string
	if err := f.r.pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1`, pushCensusRepo).Scan(&base); err != nil || base != "discovered-base" {
		t.Fatalf("control: the ordinary pass stored base %q, want discovered-base: %v", base, err)
	}
	if got := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(got) == 0 || got[0].Payload != "" {
		t.Errorf("ordinary discovery did not wake the readiness census: %v", got)
	}
	f.requireBase(t, "base")
	f.advanceTo(t, discovered.Add(pushCensusBound))
	listed, duration := f.runDue(t)
	if census := f.requests.Load() - before - ordinary; !listed || census != 2 || f.clock.Now().Sub(discovered) > pushCensusBound+duration {
		t.Errorf("after %d ordinary GraphQL requests, the deadline ran a census: %t (%d separate GraphQL requests, want two)", ordinary, listed, census)
	}
	f.requireBase(t, "discovered-base")
}

func TestGitHubReadinessPushCensusSurvivesRestart(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	stop := startPushCensusSweep(t, f.r, "first readiness census", nil)
	f.clock.AwaitArmed(t, "the first worker's hourly timer", 1)
	pushed := f.clock.Now()
	f.answer("restart-base")
	f.push(t, "main", "base", "restart-base")
	stop()
	f.requireBase(t, "base")
	f.advanceTo(t, pushed.Add(2*time.Minute))
	restarted := NewWindowReconcile(f.r.pool, f.r.github, f.r.ci, []string{pushCensusRepo}, nil).
		WithGitHubReadiness([]string{pushCensusRepo}, nil)
	restarted.clock = censusPacingClock{f.clock}
	startPushCensusSweep(t, restarted, "replacement readiness census", nil)
	deadline := f.clock.AwaitArmed(t, "the restarted sweep's timer with no new wake", 1)[0]
	f.requireTimerCoverage(t, deadline, pushed, "restart-base")
}

func TestGitHubReadinessPushCensusCoversMoveRecordedByOldWriter(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.advanceTo(t, f.clock.Now().Add(time.Minute))
	pushed := f.clock.Now()
	tag, err := f.r.pool.Exec(t.Context(), `update merge_window_repositories
		set base_sha = 'new-base', base_moved_at = clock_timestamp()
		where repo = $1 and github_readiness_push_at is null and github_readiness_census_push_at is null`, pushCensusRepo)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the default-branch move in the old writer's fields: %v, %v", tag, err)
	}
	f.answer("new-base")
	startPushCensusSweep(t, f.r, "first readiness census after rollout", nil)
	deadline := f.clock.AwaitArmed(t, "the timer for the move written before rollout", 1)[0]
	f.requireTimerCoverage(t, deadline, pushed, "new-base")
}

func TestGitHubReadinessPushCensusWakesSleepingWorkerAfterOldWriter(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.advanceTo(t, f.clock.Now().Add(time.Minute))
	startPushCensusSweep(t, f.r, "readiness census during a rolling deployment", nil)
	deadline := f.clock.AwaitArmed(t, "the idle readiness census timer", 1)[0]
	pushed := f.clock.Now()
	tag, err := f.r.pool.Exec(t.Context(), `update merge_window_repositories
		set base_sha = 'new-base', base_moved_at = clock_timestamp() - interval '1 second'
		where repo = $1 and github_readiness_push_at is null and github_readiness_census_push_at is null`, pushCensusRepo)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the move with the old writer while the census sleeps: %v, %v", tag, err)
	}
	f.answer("new-base")
	f.requireTimerCoverage(t, deadline, pushed, "new-base")
}

func TestGitHubReadinessPushCensusOwesPushDuringListing(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	listener := listenConn(t, t.Context(), f.r.pool, MergeWindowReadinessBackstopChannel)
	f.answer("first-base")
	f.push(t, "main", "base", "first-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	before := f.listings.Load()
	listing, release := make(chan struct{}), make(chan struct{})
	f.fake.mu.Lock()
	queryTime := f.fake.readinessQueryTime
	f.fake.readinessQueryTime = func(repo, query string) {
		if isReadinessRunListing(query) {
			close(listing)
			<-release
		}
		queryTime(repo, query)
	}
	f.fake.mu.Unlock()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	finished := make(chan error, 1)
	go func() {
		_, err := f.r.readOwedGitHubReadiness(t.Context())
		finished <- err
	}()
	select {
	case <-listing:
	case err := <-finished:
		t.Fatalf("the first push did not start a census by its deadline: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the first push did not reach the GitHub listing")
	}
	f.fake.mu.Lock()
	f.fake.readinessQueryTime = queryTime
	f.fake.mu.Unlock()
	pushed := f.clock.Now()
	f.push(t, "main", "first-base", "second-base")
	if wakes := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(wakes) == 0 || wakes[0].Payload != "" {
		t.Errorf("the initial push did not wake the census: %v", wakes)
	}
	close(release)
	released = true
	if err := testwait.Receive(t, "the first census to finish", finished); err != nil {
		t.Fatal(err)
	}
	f.age(t, f.clock.Now().Sub(pushed))
	f.requireBase(t, "first-base")
	f.answer("second-base")
	f.advanceTo(t, pushed.Add(pushCensusBound))
	listed, duration := f.runDue(t)
	if !listed || f.listings.Load()-before != 2 || f.clock.Now().Sub(pushed) > pushCensusBound+duration {
		t.Errorf("the push during the census received %d listings including the old-base listing, want two by its own deadline", f.listings.Load()-before)
	}
	f.requireBase(t, "second-base")
}

func TestGitHubReadinessPushCensusRecoversPushWithAStaleAnswer(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	started := f.clock.Now()
	f.answer("first-base")
	f.push(t, "main", "base", "first-base")
	f.advanceTo(t, started.Add(pushCensusBound-time.Second))
	f.push(t, "main", "first-base", "second-base")
	f.advanceTo(t, started.Add(pushCensusBound))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("control: the first push should start a census")
	}
	f.requireBase(t, "first-base")
	f.answer("second-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	f.runTargeted(t)
	f.runDue(t)
	if got := f.covered(t, "second-base"); got != 1 {
		t.Fatalf("a stale census answer left the new base uncovered after five minutes: covered=%d", got)
	}
}

func TestGitHubReadinessPushCensusRetriesOneStaleBase(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.push(t, "main", "base", "new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the single push should start a census")
	}
	f.requireBase(t, "base")
	f.answer("new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the stale census answer left the push waiting longer than five minutes")
	}
	f.requireBase(t, "new-base")
}

func TestGitHubReadinessPushCensusKeepsKnownReleaseTipAfterStaleAnswer(t *testing.T) {
	t.Parallel()
	testGitHubReadinessPushCensusKeepsKnownReleaseTip(t, false)
}

func TestGitHubReadinessPushCensusKeepsReleaseTipObservedBeforePush(t *testing.T) {
	t.Parallel()
	testGitHubReadinessPushCensusKeepsKnownReleaseTip(t, true)
}

func testGitHubReadinessPushCensusKeepsKnownReleaseTip(t *testing.T, observedBeforePush bool) {
	t.Helper()
	ctx := t.Context()
	f := newPushCensusFixture(t, "release", 1)
	if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	if observedBeforePush {
		f.answer("release-new")
		f.advanceTo(t, f.clock.Now().Add(time.Hour+time.Second))
		if listed, _ := f.runDue(t); !listed {
			t.Fatal("control: the hourly census did not see the release commit before the push")
		}
		f.requireBase(t, "release-new")
	}
	f.push(t, "release", "base", "release-new")
	requireTip := func() {
		t.Helper()
		var got string
		if err := f.r.pool.QueryRow(ctx, `select coalesce(sha, '') from workflow_task_readiness_base_tips
			where repo = $1 and base_ref = 'release'`, pushCensusRepo).Scan(&got); err != nil || got != "release-new" {
			t.Fatalf("recorded release tip = %q, want release-new: %v", got, err)
		}
	}
	requireTip()
	f.pulls = 2
	f.answer("base")
	f.fake.mu.Lock()
	f.fake.pulls[0], f.fake.pulls[1] = f.fake.pulls[1], f.fake.pulls[0]
	f.fake.mu.Unlock()
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	before := f.requests.Load()
	_, err := f.r.readOwedGitHubReadiness(ctx)
	if (err != nil && !errors.Is(err, errReadinessIncomplete)) || f.requests.Load()-before != 2 {
		t.Fatalf("the stale census sent %d GraphQL requests, want two: %v", f.requests.Load()-before, err)
	}
	if got := f.covered(t, "base"); got != 0 {
		t.Fatalf("the stale listing made %d pulls ready to reuse their old base evidence", got)
	}
	requireTip()

	f.answer("release-new")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	before = f.requests.Load()
	f.runTargeted(t)
	f.runDue(t)
	f.requireBase(t, "release-new")
	if got := f.requests.Load() - before; got == 0 || got > 2 {
		t.Fatalf("release tip recovery sent %d GraphQL requests, want one or two", got)
	}
}

// A listing that starts just after a push can still get the old commit from GitHub. The pulls of
// that branch must then be read at the pushed commit within the push's five minutes, whether the
// push stored the commit or another pull's read had stored it before the push arrived.
func TestGitHubReadinessRereadsTargetBranchAfterStaleListingAtPush(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "release"} {
		for _, readBeforePush := range []bool{false, true} {
			name := branch + "/the push stored the commit"
			if readBeforePush {
				name = branch + "/another pull's read stored the commit before the push"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				waited, requests := readAfterStaleListingAtPush(t, branch, "base", readBeforePush)
				t.Logf("pull #7 was read at the pushed commit %s after the push; %d GraphQL requests", waited, requests)
				if waited > pushCensusBound+30*time.Second {
					t.Fatalf("pull #7 waited %s after the push for a read at the pushed commit, want at most %s",
						waited, pushCensusBound+30*time.Second)
				}
			})
		}
	}
}

// A push can arrive before the push that made its parent commit. The push still stores its
// commit, and a listing that starts just after the push can still get the old commit from GitHub.
// The pulls of that branch must still be read at the pushed commit within five minutes.
func TestGitHubReadinessRereadsTargetBranchAfterStaleListingAtOutOfOrderPush(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "release"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			waited, requests := readAfterStaleListingAtPush(t, branch, "mid-tip", false)
			t.Logf("pull #7 was read at the pushed commit %s after the push; %d GraphQL requests", waited, requests)
			if waited > pushCensusBound+30*time.Second {
				t.Fatalf("pull #7 waited %s after the push for a read at the pushed commit, want at most %s",
					waited, pushCensusBound+30*time.Second)
			}
		})
	}
}

func readAfterStaleListingAtPush(t *testing.T, branch, pushedFrom string, readBeforePush bool) (time.Duration, int32) {
	t.Helper()
	ctx := t.Context()
	f := newPushCensusFixture(t, branch, 1)
	if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	booted := f.clock.Now()
	if readBeforePush {
		f.advanceTo(t, booted.Add(50*time.Minute))
		if _, err := f.r.pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
			values ($1, 8, 'head-8', 'branch-8', $2, 'open', clock_timestamp())`, pushCensusRepo, branch); err != nil {
			t.Fatal(err)
		}
		f.pulls = 2
		f.answer("new-tip")
		before := f.named.Load()
		f.runTargeted(t)
		if f.named.Load() == before || f.storedTip(t) != "new-tip" || f.evidenceBase(t, 8) != "new-tip" || f.evidenceBase(t, 7) != "base" {
			t.Fatalf("control: the read of #8 should store the new commit and leave #7 at the old one: reads=%d tip=%q #8=%q #7=%q",
				f.named.Load()-before, f.storedTip(t), f.evidenceBase(t, 8), f.evidenceBase(t, 7))
		}
		f.answer("base")
	}
	f.advanceTo(t, booted.Add(time.Hour+time.Second))
	f.push(t, branch, pushedFrom, "new-tip")
	if got := f.storedTip(t); got != "new-tip" {
		t.Fatalf("control: the push from %q left the stored tip at %q, want the pushed commit", pushedFrom, got)
	}
	pushed, before := f.clock.Now(), f.requests.Load()
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("control: the hourly listing did not start just after the push")
	}
	if got := f.evidenceBase(t, 7); got != "base" {
		t.Fatalf("control: the stale listing left #7 at %q, want the old commit", got)
	}
	f.answer("new-tip")
	for f.evidenceBase(t, 7) != "new-tip" {
		if waited := f.clock.Now().Sub(pushed); waited > time.Hour+5*time.Minute {
			t.Fatalf("pull #7 was not read at the pushed commit %s after the push", waited)
		}
		f.advanceTo(t, f.clock.Now().Add(10*time.Second))
		f.runTargeted(t)
		f.runDue(t)
	}
	return f.clock.Now().Sub(pushed), f.requests.Load() - before
}

// An empty listing while the repository owes a census must not also read the known pulls by
// number. The census retries every five minutes, which is as often as main lists, so the
// by-number reads would be requests that main does not send.
func TestGitHubReadinessFalseZeroWhileCensusOwedSendsNoReadsByNumber(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "release"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			f := newPushCensusFixture(t, branch, 3)
			if err := ConfigureTaskReadinessRepositories(t.Context(), f.r.pool, []string{pushCensusRepo}); err != nil {
				t.Fatal(err)
			}
			f.advanceTo(t, f.clock.Now().Add(time.Minute))
			f.push(t, branch, "base", "new-tip")
			f.answer("new-tip")
			f.fake.mu.Lock()
			f.fake.reply = func(w http.ResponseWriter, _, query string) bool {
				if !isReadinessRunListing(query) {
					return false
				}
				mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{
					"nameWithOwner": pushCensusRepo,
					"pullRequests":  map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
				}}})
				return true
			}
			f.fake.mu.Unlock()
			pushed, listings, named, requests := f.clock.Now(), f.listings.Load(), f.named.Load(), f.requests.Load()
			for f.clock.Now().Before(pushed.Add(30 * time.Minute)) {
				f.advanceTo(t, f.clock.Now().Add(20*time.Second))
				f.runTargeted(t)
				f.runDue(t)
			}
			listings, named, requests = f.listings.Load()-listings, f.named.Load()-named, f.requests.Load()-requests
			t.Logf("30 minutes of empty listings after the push: %d listings, %d reads by number, %d GraphQL requests",
				listings, named, requests)
			if listings < 5 || listings > 7 {
				t.Fatalf("control: %d listings in 30 minutes, want the census retried every five minutes", listings)
			}
			if named != 0 {
				t.Errorf("%d reads by number while the census was owed, want none", named)
			}
		})
	}
}

func (f *pushCensusFixture) evidenceBase(t *testing.T, number int) string {
	t.Helper()
	var base string
	if err := f.r.pool.QueryRow(t.Context(), `select coalesce((select github_readiness->>'base' from pull_request_window_facts
		where repo = $1 and number = $2), '')`, pushCensusRepo, number).Scan(&base); err != nil {
		t.Fatal(err)
	}
	return base
}

func (f *pushCensusFixture) storedTip(t *testing.T) string {
	t.Helper()
	var sha string
	if err := f.r.pool.QueryRow(t.Context(), `select coalesce((select sha from workflow_task_readiness_base_tips
		where repo = $1 and base_ref = $2), '')`, pushCensusRepo, f.branch).Scan(&sha); err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestGitHubReadinessPendingPushCensusCandidateWaitsForCoverage(t *testing.T) {
	t.Parallel()
	testPendingPushCensusCandidateWaitsForCoverage(t, false)
}

func TestGitHubReadinessHourlyCensusClaimingPushDefersPendingRetry(t *testing.T) {
	t.Parallel()
	testPendingPushCensusCandidateWaitsForCoverage(t, true)
}

func testPendingPushCensusCandidateWaitsForCoverage(t *testing.T, hourly bool) {
	t.Helper()
	f := newPushCensusFixture(t, "main", 1)
	approve := func() {
		f.fake.mu.Lock()
		defer f.fake.mu.Unlock()
		pull := f.fake.direct[7]
		pull["reviewDecision"], pull["statusCheckRollup"] = "APPROVED", nil
		if merge, ok := pull["potentialMergeCommit"].(map[string]any); ok {
			merge["statusCheckRollup"] = nil
		}
	}
	f.answer("new-base")
	approve()
	f.fake.mu.Lock()
	f.fake.direct[7]["mergeable"] = "UNKNOWN"
	f.fake.direct[7]["potentialMergeCommit"] = nil
	f.fake.mu.Unlock()
	delay := pushCensusBound + time.Second
	if hourly {
		f.advanceTo(t, f.clock.Now().Add(58*time.Minute))
		delay = 2*time.Minute + time.Second
	}
	f.push(t, "main", "base", "new-base")
	f.advanceTo(t, f.clock.Now().Add(delay))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("control: the push should start a census")
	}
	if got := readGitHubReadinessTest(t, f.r); got["mergeability_pending"] != true ||
		got["review"] != "APPROVED" || got["non_candidate"] == true || got["rules"] == nil {
		t.Fatalf("control: the census should store pending mergeability and rules for an approved candidate, got %v", got)
	}
	if next, err := f.r.nextPendingGitHubReadiness(t.Context()); err != nil || next.IsZero() ||
		next.After(f.clock.Now().Add(windowConflictRetry.Ceiling(1)+time.Second)) {
		t.Errorf("the census candidate's next read is due at %s, want main's first conflict retry: %v", next, err)
	}

	f.answer("new-base")
	approve()
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	before := f.named.Load()
	f.runTargeted(t)
	if got := readGitHubReadinessTest(t, f.r); got["conflict"] != "MERGEABLE" || f.named.Load()-before != 1 {
		t.Fatalf("the conflict retry sent %d by-number reads and stored %v, want one read with settled mergeability", f.named.Load()-before, got)
	}
}

func TestGitHubReadinessPushCensusCoversPendingNonCandidateWithoutDirectRetry(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.answer("pending-base")
	f.fake.mu.Lock()
	f.fake.pulls[0]["mergeable"] = "UNKNOWN"
	f.fake.pulls[0]["potentialMergeCommit"] = nil
	f.fake.mu.Unlock()
	f.push(t, "main", "base", "pending-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("control: the first push should start a census")
	}
	var pending bool
	if err := f.r.pool.QueryRow(t.Context(), `select github_readiness->>'non_candidate' = 'true'
		and github_readiness->>'mergeability_pending' = 'true'
		from pull_request_window_facts where repo = $1 and number = 7`, pushCensusRepo).Scan(&pending); err != nil || !pending {
		t.Fatalf("control: the census should store pending mergeability for the non-candidate: %v", err)
	}
	f.answer("new-base")
	f.push(t, "main", "pending-base", "new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	f.runTargeted(t)
	if got := f.named.Load(); got != 0 {
		t.Errorf("the pending pull sent %d by-number reads when its new-base census was already due, want zero", got)
	}
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the push should start the census for the pending pull")
	}
	f.requireBase(t, "new-base")
}

func TestGitHubReadinessWaitsForOwedCensusBeforeReadingByNumber(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"stale_base_answer", "pending_mergeability"} {
		t.Run(reason, func(t *testing.T) {
			f := newPushCensusFixture(t, "main", 1)
			ctx := t.Context()
			f.advanceTo(t, f.clock.Now().Add(pushCensusBound+2*time.Second))
			if reason == "stale_base_answer" {
				if _, err := f.r.pool.Exec(ctx, `update merge_window_repositories
					set base_sha = 'new-base', base_moved_at = clock_timestamp() - interval '7 minutes'
					where repo = $1`, pushCensusRepo); err != nil {
					t.Fatal(err)
				}
				f.answer("new-base")
			} else {
				if _, err := f.r.pool.Exec(ctx, `update pull_request_window_facts
					set github_readiness = github_readiness || '{"mergeability_pending":true}'::jsonb
					where repo = $1 and number = 7`, pushCensusRepo); err != nil {
					t.Fatal(err)
				}
			}
			tag, err := f.r.pool.Exec(ctx, `update merge_window_repositories
				set github_readiness_push_at = clock_timestamp() where repo = $1`, pushCensusRepo)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("record the owed census: %v, %v", tag, err)
			}
			if requests := f.runTargeted(t); requests != 0 {
				t.Fatalf("the targeted worker sent %d requests while a census was owed, want zero", requests)
			}
			f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
			if listed, _ := f.runDue(t); !listed {
				t.Fatal("the owed census did not run")
			}
			base := "base"
			if reason == "stale_base_answer" {
				base = "new-base"
			}
			f.requireBase(t, base)
		})
	}
}

func TestGitHubReadinessStopsRepairingAgainstAnOldRepositoryTip(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	ctx := t.Context()
	if _, err := f.r.pool.Exec(ctx, `update merge_window_repositories
		set base_sha = 'old-base', base_moved_at = clock_timestamp() - interval '7 minutes'
		where repo = $1`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.requireBase(t, "base")
	for range 3 {
		f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
		f.runTargeted(t)
	}
	if requests := f.named.Load(); requests != 0 {
		t.Fatalf("the targeted worker sent %d by-number reads against an old repository tip, want zero", requests)
	}
}

func TestGitHubReadinessRepairsPendingPullWhileItsCensusBacksOff(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	ctx := t.Context()
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	if _, err := f.r.pool.Exec(ctx, `update pull_request_window_facts
		set github_readiness = github_readiness || '{"mergeability_pending":true}'::jsonb,
			github_readiness_fence = coalesce(github_readiness_fence, '{}') || jsonb_build_object('head', 'head-7', 'retry', true,
				'retries', 1, 'retry_at', clock_timestamp())
		where repo = $1 and number = 7`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.pool.Exec(ctx, `update merge_window_repositories
		set github_readiness_census_push_at = clock_timestamp() - interval '5 minutes',
			github_readiness_retry_at = clock_timestamp() + interval '5 minutes',
			github_readiness_census_failures = 1
		where repo = $1`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.runTargeted(t)
	if requests := f.named.Load(); requests != 1 {
		t.Fatalf("the pending pull received %d by-number reads during the census backoff, want one", requests)
	}
	f.requireBase(t, "base")
}

func TestGitHubReadinessPushCensusTargetBranch(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "release", 1)
	listener := listenConn(t, t.Context(), f.r.pool, MergeWindowReadinessBackstopChannel)
	if _, err := f.r.pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		values ($1, 8, 'head-8', 'branch-8', 'unused', 'closed')`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.push(t, "unused", "unused-base", "unused-new-base")
	requireNotifiedBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel, "push to a branch without open pulls", false)
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	if listed, _ := f.runDue(t); listed {
		t.Error("a push to a branch without open pulls triggered a census")
	}
	f.requireBase(t, "base")
	pushed := f.clock.Now()
	f.answer("release-base")
	f.push(t, "release", "base", "release-base")
	if got := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(got) == 0 || got[0].Payload != "" {
		t.Errorf("a push to the release branch with an open pull did not wake the census: %v", got)
	}
	f.advanceTo(t, pushed.Add(pushCensusBound))
	if listed, duration := f.runDue(t); !listed || f.clock.Now().Sub(pushed) > pushCensusBound+duration {
		t.Error("the open release pull did not get a census by the push deadline")
	}
	f.requireBase(t, "release-base")
}

func TestGitHubReadinessPushCensusStopsWhenNoPullsRemain(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	if _, err := f.r.pool.Exec(t.Context(), `update pull_request_heads set state = 'closed'
		where repo = $1 and number = 7`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.fake.mu.Lock()
	f.fake.pulls, f.fake.base = nil, "new-base"
	f.fake.mu.Unlock()
	f.push(t, "main", "base", "new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the push never ran the initial empty census")
	}
	var emptyAfterComplete bool
	if err := f.r.pool.QueryRow(t.Context(), `select github_readiness_empty_at > github_readiness_complete_at
		from merge_window_repositories where repo = $1`, pushCensusRepo).Scan(&emptyAfterComplete); err != nil || !emptyAfterComplete {
		t.Fatalf("control: the listing should record an empty attempt without advancing complete coverage: %v", err)
	}
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	if listed, _ := f.runDue(t); listed {
		t.Fatal("a confirmed empty repository repeated its push census")
	}
}

func TestGitHubReadinessPushCensusWakesLandingAfterOutOfOrderPush(t *testing.T) {
	t.Parallel()
	for _, watched := range []bool{false, true} {
		name := "repository not watched for task readiness"
		if watched {
			name = "repository watched for task readiness"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPushCensusFixture(t, "main", 1)
			if watched {
				if err := ConfigureTaskReadinessRepositories(t.Context(), f.r.pool, []string{pushCensusRepo}); err != nil {
					t.Fatal(err)
				}
			}
			seedLandingReadinessPull(t, f.r)
			f.answer("new-base")
			f.push(t, "main", "unseen-intermediate", "new-base")
			var storedBase string
			if err := f.r.pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1`,
				pushCensusRepo).Scan(&storedBase); err != nil || storedBase != "base" {
				t.Fatalf("control: the push should leave the ordinary repository base at base, got %q: %v", storedBase, err)
			}
			if watched && f.storedTip(t) != "new-base" {
				t.Fatalf("control: the out-of-order push left the stored tip at %q, want the pushed commit", f.storedTip(t))
			}
			f.runTargeted(t)
			if pulled, reads := f.covered(t, "new-base"), f.named.Load(); pulled != 1 || reads != 1 {
				t.Fatalf("the out-of-order push should make the landing pull due immediately: covered=%d by-number=%d", pulled, reads)
			}
			f.runTargeted(t)
			if reads := f.named.Load(); reads != 1 {
				t.Fatalf("the landing pull was already read for the current base, got %d by-number reads", reads)
			}
		})
	}
}

// A push whose before-commit Dispatch never saw still stores the pushed release commit, and the
// landing pull request is read at it with one read by number.
func TestGitHubReadinessLandingReadsReleaseTipAfterOutOfOrderPush(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPushCensusFixture(t, "release", 1)
	if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	seedLandingReadinessPull(t, f.r)
	f.answer("release-new")
	f.push(t, "release", "unseen-intermediate", "release-new")
	if got := f.tipOf(t, "release"); got != "release-new" {
		t.Fatalf("control: the out-of-order push left the release tip at %q, want the pushed commit", got)
	}
	before := f.named.Load()
	f.runTargeted(t)
	f.requireBase(t, "release-new")
	f.runTargeted(t)
	if got := f.named.Load() - before; got != 1 {
		t.Fatalf("the unknown release tip sent %d by-number reads, want one", got)
	}
}

// After an out-of-order release push, a landing read that still gets the old commit is not
// believed: the pull request keeps its old evidence, and the push's listing reads it at the
// pushed commit.
func TestGitHubReadinessCensusReplacesStaleAnswerAfterOutOfOrderReleasePush(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPushCensusFixture(t, "release", 1)
	if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	seedLandingReadinessPull(t, f.r)
	f.push(t, "release", "unseen-intermediate", "release-new")
	if got := f.tipOf(t, "release"); got != "release-new" {
		t.Fatalf("control: the push with an unmatched predecessor left the release tip at %q, want the pushed commit", got)
	}
	evidence := func() string {
		t.Helper()
		var text string
		if err := f.r.pool.QueryRow(ctx, `select coalesce(github_readiness::text, '') from pull_request_window_facts
			where repo = $1 and number = 7`, pushCensusRepo).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	held, before := evidence(), f.named.Load()
	f.runTargeted(t)
	if f.named.Load()-before != 1 {
		t.Fatalf("control: expected one immediate landing read, sent %d", f.named.Load()-before)
	}
	if got := evidence(); got != held || f.evidenceBase(t, 7) == "release-new" {
		t.Fatalf("the old landing answer changed #7's evidence:\nbefore %s\nafter  %s", held, got)
	}
	if got := f.tipOf(t, "release"); got != "release-new" {
		t.Fatalf("the old landing answer replaced the pushed release tip with %q", got)
	}

	f.answer("release-new")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the push did not start its census")
	}
	f.requireBase(t, "release-new")
}

// A landing pull is read by number as soon as an out-of-order push stores its branch's new tip.
// When that read and the hourly listing just after it both get the old commit from GitHub, the
// pulls of that branch must still be read at the pushed commit within five minutes.
func TestGitHubReadinessRereadsAfterStaleLandingReadAtOutOfOrderPush(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "release"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newPushCensusFixture(t, branch, 1)
			if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
				t.Fatal(err)
			}
			seedLandingReadinessPull(t, f.r)
			f.advanceTo(t, f.clock.Now().Add(time.Hour+time.Second))
			f.push(t, branch, "unseen-intermediate", "branch-new")
			if got := f.storedTip(t); got != "branch-new" {
				t.Fatalf("control: the out-of-order push left the %s tip at %q, want the pushed commit", branch, got)
			}
			pushed, before := f.clock.Now(), f.named.Load()
			f.runTargeted(t)
			if got := f.named.Load() - before; got != 1 || f.evidenceBase(t, 7) != "base" {
				t.Fatalf("control: the landing pull should be read once by number at the old commit: reads=%d #7=%q", got, f.evidenceBase(t, 7))
			}
			if listed, _ := f.runDue(t); !listed {
				t.Fatal("control: the hourly listing did not start just after the push")
			}
			if got := f.evidenceBase(t, 7); got != "base" {
				t.Fatalf("control: the stale listing left #7 at %q, want the old commit", got)
			}
			f.answer("branch-new")
			for f.evidenceBase(t, 7) != "branch-new" {
				if waited := f.clock.Now().Sub(pushed); waited > time.Hour+5*time.Minute {
					t.Fatalf("pull #7 was not read at the pushed commit %s after the push", waited)
				}
				f.advanceTo(t, f.clock.Now().Add(10*time.Second))
				f.runTargeted(t)
				f.runDue(t)
			}
			waited := f.clock.Now().Sub(pushed)
			t.Logf("pull #7 was read at the pushed commit %s after the push", waited)
			if waited > pushCensusBound+30*time.Second {
				t.Fatalf("pull #7 waited %s after the push for a read at the pushed commit, want at most %s",
					waited, pushCensusBound+30*time.Second)
			}
		})
	}
}

func TestGitHubReadinessPushCensusLandingMovesBeforeHeadRetry(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	seedLandingReadinessPull(t, f.r)
	tag, err := f.r.pool.Exec(t.Context(), `update pull_request_window_facts
		set github_readiness_fence = jsonb_build_object(
			'retry', true, 'incomplete', true, 'head_repair_head', 'head-7',
			'head_repair_base_ref', 'main', 'head_repair_at', clock_timestamp() - interval '1 second')
		where repo = $1 and number = 7`, pushCensusRepo)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record a failed read for the landing pull: %v, %v", tag, err)
	}
	if got := f.runTargeted(t); got != 0 {
		t.Fatalf("control: the same base should keep the head retry delay, got %d requests", got)
	}
	f.answer("new-base")
	f.push(t, "main", "base", "new-base")
	f.runTargeted(t)
	if pulled, reads := f.covered(t, "new-base"), f.named.Load(); pulled != 1 || reads != 1 {
		t.Fatalf("the new landing base should make the pull due before its head retry: covered=%d by-number=%d", pulled, reads)
	}
}

func TestGitHubReadinessLandingRetriesAfterOutOfOrderBaseMove(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	ctx := t.Context()
	if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	seedLandingReadinessPull(t, f.r)
	if _, err := f.r.pool.Exec(ctx, `update pull_request_window_facts
		set github_readiness_invalidated_at = clock_timestamp() where repo = $1 and number = 7`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.fake.mu.Lock()
	f.fake.direct[7]["state"] = "CLOSED"
	f.fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7")
	f.fake.mu.Unlock()
	if _, err := f.r.refreshGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) || f.named.Load() != 1 {
		t.Fatalf("control: conflicting GraphQL and REST state should leave one head retry owed: %v, requests=%d", err, f.named.Load())
	}
	if requests := f.runTargeted(t); requests != 0 {
		t.Fatalf("control: the same base should keep the head retry delay, made %d requests", requests)
	}
	f.answer("new-base")
	f.push(t, "main", "unseen-intermediate", "new-base")
	var ordinaryBase, tip string
	var tipNewer bool
	if err := f.r.pool.QueryRow(ctx, `select w.base_sha, coalesce(tip.sha, ''),
		tip.observed_at > greatest(w.read_at, w.base_moved_at)
		from merge_window_repositories w
		join workflow_task_readiness_base_tips tip on tip.repo = w.repo and tip.base_ref = w.default_branch
		where w.repo = $1`, pushCensusRepo).Scan(&ordinaryBase, &tip, &tipNewer); err != nil {
		t.Fatal(err)
	}
	if ordinaryBase != "base" || tip != "new-base" || !tipNewer {
		t.Fatalf("control: the late push should leave ordinary base %q and record the newer pushed tip, got %q, tip=%q newer=%t",
			"base", ordinaryBase, tip, tipNewer)
	}
	f.runTargeted(t)
	if covered, reads := f.covered(t, "new-base"), f.named.Load(); covered != 1 || reads != 2 {
		t.Fatalf("the out-of-order move left landing coverage=%d with %d total by-number requests, want coverage and a second read", covered, reads)
	}
}

// TestGitHubReadinessLandingReadsAgainAtTheRepositoryBase checks that a landing pull whose evidence
// and the newer stored tip name one commit, while the repository's record of the default branch
// names another, is read again 15 seconds after its last read, as main reads a landing pull whose
// evidence differs from that record.
func TestGitHubReadinessLandingReadsAgainAtTheRepositoryBase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPushCensusFixture(t, "main", 1)
	if err := ConfigureTaskReadinessRepositories(ctx, f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	seedLandingReadinessPull(t, f.r)
	if _, err := f.r.pool.Exec(ctx, `
		with tip as (
			insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
			values ($1, 'main', 'tip-b', clock_timestamp())
			on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at
		)
		update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{base}', '"tip-b"')
		where repo = $1 and number = 7`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	before := f.named.Load()
	f.runTargeted(t)
	if got := f.named.Load() - before; got != 0 || f.evidenceBase(t, 7) != "tip-b" {
		t.Fatalf("control: within 15 seconds of its last read the landing pull was read %d times and names %q", got, f.evidenceBase(t, 7))
	}
	f.advanceTo(t, f.clock.Now().Add(windowReadinessRefusedRetry+time.Second))
	f.runTargeted(t)
	if got, base := f.named.Load()-before, f.evidenceBase(t, 7); got != 1 || base != "base" {
		t.Fatalf("the landing pull at the newer tip was read %d times and names %q, want one read at the repository base", got, base)
	}
	f.runTargeted(t)
	if got := f.named.Load() - before; got != 1 {
		t.Fatalf("the landing pull read at the repository base was read again: %d reads", got)
	}
}

func TestGitHubReadinessStoresAttemptedBaseForIncompleteLandingRead(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	seedLandingReadinessPull(t, f.r)
	f.push(t, "main", "base", "attempted-base")
	if _, err := f.r.pool.Exec(t.Context(), `update pull_request_window_facts
		set github_readiness_invalidated_at = clock_timestamp() where repo = $1 and number = 7`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.fake.mu.Lock()
	pull := f.fake.direct[7]
	pull["reviewDecision"] = "APPROVED"
	pull["potentialMergeCommit"] = map[string]any{"oid": "unmatched-merge",
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "another-base"}, map[string]any{"oid": "head-7"}}}}
	f.fake.mu.Unlock()
	_, err := f.r.refreshGitHubReadiness(t.Context())
	if !errors.Is(err, errReadinessIncomplete) || f.named.Load() != 1 {
		t.Fatalf("want one answered but incomplete targeted read, got %d reads and %v", f.named.Load(), err)
	}
	var attempted, facts, fence string
	var storedAtRead bool
	if err := f.r.pool.QueryRow(t.Context(), `select coalesce(github_readiness_fence->>'head_repair_base_sha', ''),
		coalesce((github_readiness_fence->>'head_repair_at')::timestamptz = (github_readiness->>'read_at')::timestamptz
			and github_readiness->>'base' = 'another-base', false), coalesce(github_readiness::text, ''), coalesce(github_readiness_fence::text, '')
		from pull_request_window_facts where repo = $1 and number = 7`, pushCensusRepo).Scan(&attempted, &storedAtRead, &facts, &fence); err != nil {
		t.Fatal(err)
	}
	if attempted != "attempted-base" || !storedAtRead {
		t.Fatalf("incomplete observation for the old base was not stored with the attempted base, read stored=%t, attempt=%q; facts %s; fence %s",
			storedAtRead, attempted, facts, fence)
	}
}

func TestGitHubReadinessPushCensusRetriesFalseZero(t *testing.T) {
	t.Parallel()
	testReadinessPushCensusRetriesFalseZero(t, false)
}

func TestGitHubReadinessPushCensusRetriesFalseZeroAfterOldWriter(t *testing.T) {
	t.Parallel()
	testReadinessPushCensusRetriesFalseZero(t, true)
}

func TestGitHubReadinessInitialCensusRetriesFalseZeroAfterOldWriter(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	if _, err := f.r.pool.Exec(t.Context(), `update merge_window_repositories
		set github_readiness_complete_at = null, github_readiness_empty_at = null where repo = $1`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.recordOldWriterMove(t)
	f.requireCensusRetryAfterFalseZero(t)
}

func TestGitHubReadinessCensusRetriesFalseZeroAfterOldWriterDuringClaim(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	clock := &pushCensusClaimClock{censusPacingClock: censusPacingClock{f.clock}, afterClaim: func() {
		f.recordOldWriterMove(t)
	}}
	f.r.clock = clock
	f.advanceTo(t, f.clock.Now().Add(time.Hour+time.Second))
	f.requireCensusRetryAfterFalseZero(t)
	if clock.afterClaim != nil {
		t.Fatal("control: the old writer did not run after the census claim")
	}
}

// TestGitHubReadinessCensusRetriesStaleAnswerAfterOldWriterDuringClaim checks that a census whose
// listing names the pull requests at the old base keeps an older writer's base move owed, though
// the listing renews the repository's coverage: the next census lists again within five minutes.
func TestGitHubReadinessCensusRetriesStaleAnswerAfterOldWriterDuringClaim(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	clock := &pushCensusClaimClock{censusPacingClock: censusPacingClock{f.clock}, afterClaim: func() {
		f.recordOldWriterMove(t)
	}}
	f.r.clock = clock
	f.answer("base")
	f.advanceTo(t, f.clock.Now().Add(time.Hour+time.Second))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("control: the hourly census did not run")
	}
	if clock.afterClaim != nil {
		t.Fatal("control: the old writer did not run after the census claim")
	}
	f.requireBase(t, "base")
	if listed, _ := f.runDue(t); listed {
		t.Fatal("a stale listing immediately repeated its census")
	}
	f.answer("new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the stale listing lost the older writer's move; no census ran within five minutes")
	}
	f.requireBase(t, "new-base")
}

// TestGitHubReadinessCensusListsAgainForAPullTheRepairCannotRead checks that a listing that leaves
// unanswered an open pull request Dispatch holds no head for owes another census within five
// minutes: the repair reads only pull requests whose heads Dispatch holds.
func TestGitHubReadinessCensusListsAgainForAPullTheRepairCannotRead(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.answer("base")
	f.fake.mu.Lock()
	pull := windowTestPull(8, "main")
	pull["reviewDecision"], pull["mergeable"] = "APPROVED", "MERGEABLE"
	pull["baseRefOid"] = "base"
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	pull["statusCheckRollup"] = nil
	pull["potentialMergeCommit"] = map[string]any{"oid": "test-merge-8", "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-8"}}}}
	f.fake.pulls = append(f.fake.pulls, pull)
	f.fake.direct[8] = pull
	f.fake.omitDirect = map[int]bool{8: true}
	f.fake.mu.Unlock()
	f.advanceTo(t, f.clock.Now().Add(time.Hour+time.Second))
	before, start := f.listings.Load(), f.clock.Now()
	next, err := f.r.readOwedGitHubReadiness(t.Context())
	delay := next.Sub(start)
	f.age(t, f.clock.Now().Sub(start))
	if !errors.Is(err, errReadinessIncomplete) || f.listings.Load()-before != 1 || delay != pushCensusBound || f.evidenceBase(t, 8) != "" {
		t.Fatalf("control: the hourly census should list once, leave #8 unanswered and owe a census in five minutes: listings=%d next=%s #8 base=%q err=%v",
			f.listings.Load()-before, delay, f.evidenceBase(t, 8), err)
	}
	if listed, _ := f.runDue(t); listed {
		t.Fatal("the census immediately repeated its listing")
	}
	f.fake.mu.Lock()
	delete(f.fake.omitDirect, 8)
	f.fake.mu.Unlock()
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	before = f.listings.Load()
	if _, err := f.r.readOwedGitHubReadiness(t.Context()); err != nil || f.listings.Load()-before != 1 {
		t.Fatalf("the census left a pull request the repair cannot read for the hourly recovery: listings=%d err=%v",
			f.listings.Load()-before, err)
	}
	if got := f.evidenceBase(t, 8); got != "base" {
		t.Fatalf("the census listed again but #8 stored base %q, want base", got)
	}
}

// Events on many pull requests, one every seven seconds, each read right after it, owe censuses at
// least five minutes apart, no more than main's census every five minutes, and one at least five
// minutes after the first event; the repair owes no read of each pull request again after its
// event: a read of each again would send a request for each of them.
func TestGitHubReadinessCensusListsOnceInFiveMinutesForEventsOnManyPulls(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 6)
	f.advanceTo(t, f.clock.Now().Add(10*time.Minute))
	if listed, _ := f.runDue(t); listed {
		t.Fatal("control: the census listed with no event owed")
	}
	start := f.clock.Now()
	var listed []time.Duration
	for step := 0; f.clock.Now().Sub(start) <= 10*time.Minute+10*time.Second; step++ {
		if _, err := f.r.pool.Exec(t.Context(), `update pull_request_window_facts
			set github_readiness_invalidated_at = clock_timestamp(),
				github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(clock_timestamp() + interval '1 millisecond'))
			where repo = $1 and number = $2`, pushCensusRepo, 7+step%f.pulls); err != nil {
			t.Fatal(err)
		}
		if did, _ := f.runDue(t); did {
			listed = append(listed, f.clock.Now().Sub(start))
		}
		due, err := f.r.nextGitHubReadinessDeadline(t.Context(), f.r.readiness, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !due.IsZero() && due.Before(f.clock.Now().Add(time.Hour)) {
			t.Fatalf("after an event on #%d the repair owes a read %s later, want the census to cover it", 7+step%f.pulls, due.Sub(f.clock.Now()))
		}
		f.advanceTo(t, f.clock.Now().Add(7*time.Second))
	}
	if len(listed) < 2 || len(listed) > 3 || listed[len(listed)-1] < 5*time.Minute {
		t.Fatalf("events every seven seconds for ten minutes listed at %v after the first, want two or three listings, one at least five minutes after it", listed)
	}
	for i := 1; i < len(listed); i++ {
		if listed[i]-listed[i-1] < 5*time.Minute {
			t.Fatalf("events every seven seconds listed at %v, want listings at least five minutes apart", listed)
		}
	}
}

// A census at start that reads the repository after a push serves that push: the census worker
// does not list again for it.
func TestGitHubReadinessStartCensusServesAnOwedPush(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.answer("new-base")
	f.push(t, "main", "base", "new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	var owed bool
	if err := f.r.pool.QueryRow(t.Context(), `select github_readiness_push_at is not null from merge_window_repositories
		where repo = $1`, pushCensusRepo).Scan(&owed); err != nil || !owed {
		t.Fatalf("control: the push owes no census (%t, %v)", owed, err)
	}
	before := f.listings.Load()
	if err := f.r.sweepGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.listings.Load() == before {
		t.Fatal("control: the census at start did not list")
	}
	f.requireBase(t, "new-base")
	if listed, _ := f.runDue(t); listed {
		t.Fatal("the census worker listed again for the push the census at start served")
	}
}

// A push that arrives while the census at start lists stays owed: the census at start claims the
// pushes it serves before it lists, as the census worker does, so it clears no push it did not
// list after.
//
// Fails where the census at start clears a second push of a release branch that came while it
// listed: the push before it kept the repository's push time, and the census's coverage cleared it.
func TestGitHubReadinessStartCensusKeepsAPushDuringItsListingOwed(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "release", 1)
	f.answer("release-base")
	f.push(t, "release", "base", "release-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	before := f.listings.Load()
	listing, release := make(chan struct{}), make(chan struct{})
	f.fake.mu.Lock()
	queryTime := f.fake.readinessQueryTime
	f.fake.readinessQueryTime = func(repo, query string) {
		if isReadinessRunListing(query) {
			close(listing)
			<-release
		}
		queryTime(repo, query)
	}
	f.fake.mu.Unlock()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	finished := make(chan error, 1)
	go func() { finished <- f.r.sweepGitHubReadiness(t.Context()) }()
	select {
	case <-listing:
	case err := <-finished:
		t.Fatalf("control: the census at start did not list: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("control: the census at start did not reach the GitHub listing")
	}
	f.fake.mu.Lock()
	f.fake.readinessQueryTime = queryTime
	f.fake.mu.Unlock()
	pushed := f.clock.Now()
	f.push(t, "release", "release-base", "second-release-base")
	close(release)
	released = true
	if err := testwait.Receive(t, "the census at start to finish", finished); err != nil {
		t.Fatal(err)
	}
	f.age(t, f.clock.Now().Sub(pushed))
	f.requireBase(t, "release-base")
	f.answer("second-release-base")
	f.advanceTo(t, pushed.Add(pushCensusBound))
	if listed, _ := f.runDue(t); !listed || f.listings.Load()-before != 2 {
		t.Errorf("the push during the census at start received %d listings including the census at start's, want two by its own deadline", f.listings.Load()-before)
	}
	f.requireBase(t, "second-release-base")
}

// A default-branch move an older worker commits after the census read the repository's row, and
// before it stores its coverage, keeps a census owed when the census read another commit: the
// coverage it stores does not serve the move.
func TestGitHubReadinessCensusKeepsAMoveCommittedUnderItOwed(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.advanceTo(t, f.clock.Now().Add(10*time.Minute))
	var moved atomic.Bool
	f.fake.mu.Lock()
	f.fake.beforeList = func() {
		if !moved.CompareAndSwap(false, true) {
			return
		}
		if _, err := f.r.pool.Exec(t.Context(), `update merge_window_repositories
			set base_sha = 'new-base', base_moved_at = clock_timestamp() - interval '1 minute' where repo = $1`, pushCensusRepo); err != nil {
			t.Errorf("move the base under the census: %v", err)
		}
	}
	f.fake.mu.Unlock()
	f.advanceTo(t, f.clock.Now().Add(time.Hour))
	if listed, _ := f.runDue(t); !listed || !moved.Load() {
		t.Fatalf("control: the hourly census listed %t and moved the base %t", listed, moved.Load())
	}
	if listed, _ := f.runDue(t); listed {
		t.Fatal("the census listed again at once")
	}
	f.answer("new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the census stored coverage at the old commit for a move committed under it and owes no census")
	}
	f.requireBase(t, "new-base")
}

type pushCensusClaimClock struct {
	censusPacingClock
	afterClaim func()
}

func (c *pushCensusClaimClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d >= windowReadinessSweepTimeout && c.afterClaim != nil {
		afterClaim := c.afterClaim
		c.afterClaim = nil
		afterClaim()
	}
	return c.censusPacingClock.WithTimeout(ctx, d)
}

func (f *pushCensusFixture) recordOldWriterMove(t *testing.T) {
	t.Helper()
	tag, err := f.r.pool.Exec(t.Context(), `update merge_window_repositories
		set base_sha = 'new-base', base_moved_at = clock_timestamp()
		where repo = $1 and github_readiness_push_at is null and github_readiness_census_push_at is null`, pushCensusRepo)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the move using the old writer's columns: %v, %v", tag, err)
	}
}

func testReadinessPushCensusRetriesFalseZero(t *testing.T, oldWriter bool) {
	t.Helper()
	f := newPushCensusFixture(t, "main", 1)
	if oldWriter {
		f.recordOldWriterMove(t)
	} else {
		f.push(t, "main", "base", "new-base")
	}
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	f.requireCensusRetryAfterFalseZero(t)
}

func (f *pushCensusFixture) requireCensusRetryAfterFalseZero(t *testing.T) {
	t.Helper()
	f.answer("new-base")
	f.fake.mu.Lock()
	f.fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !isReadinessRunListing(query) {
			return false
		}
		f.fake.reply = nil
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{
			"nameWithOwner": pushCensusRepo,
			"pullRequests":  map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
		}}})
		return true
	}
	f.fake.mu.Unlock()
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the push did not start its census by the deadline")
	}
	f.requireBase(t, "base")
	if listed, _ := f.runDue(t); listed {
		t.Fatal("an empty listing with an open pull immediately repeated its census")
	}
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	if listed, _ := f.runDue(t); !listed {
		t.Error("the false zero lost the push's census debt; no retry ran within five minutes")
	}
	f.requireBase(t, "new-base")
}

func TestGitHubReadinessCensusRetriesFalseZeroAfterEventGap(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	ctx := t.Context()
	if err := recordWindowGap(ctx, f.r.pool, pushCensusRepo, "test delivery gap"); err != nil {
		t.Fatal(err)
	}
	f.advanceTo(t, f.clock.Now().Add(6*time.Minute))
	f.fake.mu.Lock()
	known := f.fake.pulls
	f.fake.pulls = nil
	f.fake.mu.Unlock()
	started := f.clock.Now()
	next, err := f.r.readOwedGitHubReadiness(ctx)
	if err != nil || f.listings.Load() != 2 {
		t.Fatalf("control: the event gap should start one empty census: %v, total listings=%d", err, f.listings.Load())
	}
	f.age(t, f.clock.Now().Sub(started))
	f.fake.mu.Lock()
	f.fake.pulls = known
	f.fake.mu.Unlock()
	f.requireBase(t, "base")
	if deadline := next.Sub(f.clock.Now()); deadline <= 0 || deadline > pushCensusBound {
		t.Fatalf("the empty census left the event gap waiting %s, want the next census within five minutes", deadline)
	}
	f.pulls = 2
	f.answer("base")
	f.advanceTo(t, next)
	if listed, _ := f.runDue(t); !listed {
		t.Fatal("the empty census lost the event gap's retry")
	}
	f.requireBase(t, "base")
}

func TestGitHubReadinessCensusConfirmsAnEmptyGapTwice(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	ctx := t.Context()
	if _, err := f.r.pool.Exec(ctx, `update pull_request_heads set state = 'closed' where repo = $1`, pushCensusRepo); err != nil {
		t.Fatal(err)
	}
	f.fake.mu.Lock()
	f.fake.pulls = nil
	f.fake.mu.Unlock()
	if err := recordWindowGap(ctx, f.r.pool, pushCensusRepo, "test delivery gap"); err != nil {
		t.Fatal(err)
	}
	f.advanceTo(t, f.clock.Now().Add(6*time.Minute))
	before := f.listings.Load()
	var last time.Time
	for attempt := 1; attempt <= 2; attempt++ {
		last = f.clock.Now()
		if listed, _ := f.runDue(t); !listed || f.listings.Load()-before != int32(attempt) {
			t.Fatalf("empty attempt %d: got %d listings since the gap, want %d", attempt, f.listings.Load()-before, attempt)
		}
		f.advanceTo(t, f.clock.Now().Add(pushCensusBound+time.Second))
	}
	if listed, _ := f.runDue(t); listed || f.listings.Load()-before != 2 {
		t.Fatalf("one gap ran %d listings, want two followed by hourly recovery", f.listings.Load()-before)
	}
	f.advanceTo(t, last.Add(59*time.Minute))
	if listed, _ := f.runDue(t); listed {
		t.Fatal("the next empty census ran before the hour since the second listing")
	}
	f.advanceTo(t, last.Add(time.Hour+time.Second))
	if listed, _ := f.runDue(t); !listed || f.listings.Load()-before != 3 {
		t.Fatalf("got %d listings including hourly recovery, want three", f.listings.Load()-before)
	}
}

func TestGitHubReadinessPushCensusRetriesInterruptedListing(t *testing.T) {
	t.Parallel()
	for _, loseLease := range []bool{false, true} {
		t.Run(map[bool]string{false: "failed_request", true: "lost_lease"}[loseLease], func(t *testing.T) {
			f := newPushCensusFixture(t, "main", 1)
			ctx := t.Context()
			var logs lockedBuffer
			f.r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			f.answer("new-base")
			f.push(t, "main", "base", "new-base")
			f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
			before := f.listings.Load()
			var interrupted atomic.Bool
			f.fake.mu.Lock()
			if loseLease {
				f.fake.beforeList = func() {
					if interrupted.CompareAndSwap(false, true) {
						if _, err := duty.AdvanceGeneration(ctx, f.r.pool, windowReadinessSweepLease); err != nil {
							t.Errorf("advance the census lease generation: %v", err)
						}
					}
				}
			} else {
				f.fake.reply = func(w http.ResponseWriter, _, query string) bool {
					if !isReadinessRunListing(query) || !interrupted.CompareAndSwap(false, true) {
						return false
					}
					w.WriteHeader(http.StatusInternalServerError)
					return true
				}
			}
			f.fake.mu.Unlock()
			began := f.clock.Now()
			startPushCensusSweep(t, f.r, "interrupted readiness census", nil)
			testwait.Until(t, "the census worker to finish its startup pass", func() ([]map[string]any, bool) {
				records := loggedRecords(&logs)
				for _, record := range records {
					if record["lease"] == windowReadinessSweepLease && (record["msg"] == "dispatch duty: leased pass ran" ||
						record["msg"] == "dispatch duty: leased pass ended by a later holder of its lease; its period is left unserved") {
						return records, true
					}
				}
				return records, false
			})
			if listings := f.listings.Load() - before; !interrupted.Load() || listings != 1 {
				t.Fatalf("the push did not start one census to interrupt: listings=%d interrupted=%t", listings, interrupted.Load())
			}
			f.requireBase(t, "base")
			retry := f.clock.AwaitArmed(t, "the interrupted push census's retry deadline", 1)[0]
			if loseLease {
				if delay := retry.Sub(f.clock.Now()); delay < windowWakeGap || delay > 3*time.Second {
					t.Fatalf("a lost lease armed a %s retry, want two to three seconds", delay)
				}
			} else if delay := retry.Sub(began); delay != pushCensusBound {
				t.Fatalf("a failed census armed its retry %s after it began, want five minutes, the next point of its grid", delay)
			}
			f.advanceTo(t, retry)
			f.awaitCensus(t, before, 2, "new-base", "the census coverage after retry, with the interrupted listing")
		})
	}
}

func TestGitHubReadinessIncompleteCensusThenRequestFailureKeepsCadence(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	ctx := t.Context()
	f.answer("new-base")
	f.fake.mu.Lock()
	f.fake.pulls[0]["reviewDecision"] = "APPROVED"
	f.fake.omitDirect = map[int]bool{7: true}
	f.fake.mu.Unlock()
	f.push(t, "main", "base", "new-base")
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
	began := f.clock.Now()
	next, err := f.r.readOwedGitHubReadiness(ctx)
	if delay := next.Sub(began); delay != pushCensusBound || !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("control: the missing pull answer armed %s after the census began, want an incomplete census and five minutes: %v", delay, err)
	}
	var failures int
	f.fake.mu.Lock()
	f.fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !isReadinessRunListing(query) {
			return false
		}
		failures++
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	f.fake.mu.Unlock()
	f.advanceTo(t, next)
	began = f.clock.Now()
	next, err = f.r.readOwedGitHubReadiness(ctx)
	f.fake.mu.Lock()
	failed := failures
	f.fake.mu.Unlock()
	if err == nil || errors.Is(err, errReadinessIncomplete) || failed == 0 {
		t.Fatalf("control: the second census should get a request failure, sent %d failing requests: %v", failed, err)
	}
	if delay := next.Sub(began); delay != pushCensusBound {
		t.Fatalf("the first request failure after an incomplete census armed its retry %s after it began, want %s", delay, pushCensusBound)
	}
}

type pushCensusFixture struct {
	r                     *WindowReconcile
	in                    *Intake
	fake                  *windowTestGitHub
	clock                 *clocktest.Fake
	branch                string
	pulls                 int
	requests              atomic.Int32
	listings              atomic.Int32
	named                 atomic.Int32
	shiftRepositoryClocks string
}

func newPushCensusFixture(t *testing.T, branch string, pulls int) *pushCensusFixture {
	t.Helper()
	clock := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, censusPacingClock{clock})
	seedWindowRepository(t, t.Context(), r.pool)
	clearReadinessCoverage(t, r)
	f := &pushCensusFixture{r: r, fake: fake, clock: clock, branch: branch, pulls: pulls,
		in: &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{pushCensusRepo},
			heldDurable: heldDurable{tuning: tuningFor(t)}}}
	if _, err := r.pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		select $1, n, 'head-' || n, 'branch-' || n, $2, 'open', clock_timestamp()
		from generate_series(7, $3::integer) n
		on conflict (repo, number) do update set base_ref = excluded.base_ref, checked_at = excluded.checked_at`,
		pushCensusRepo, branch, pulls+6); err != nil {
		t.Fatal(err)
	}
	var pushClocks []string
	if err := r.pool.QueryRow(t.Context(), `select array(select attname::text from pg_attribute
		where attrelid = 'merge_window_repositories'::regclass and not attisdropped
		and attname in ('github_readiness_push_at', 'github_readiness_census_push_at'))`).Scan(&pushClocks); err != nil {
		t.Fatal(err)
	}
	columns := append(pushClocks, "github_readiness_complete_at", "github_readiness_empty_at", "github_readiness_prior_empty_at",
		"github_readiness_retry_at", "read_at", "base_moved_at")
	shifts := make([]string, 0, len(columns))
	for _, column := range columns {
		shifts = append(shifts, column+" = "+column+" - $2::interval")
	}
	f.shiftRepositoryClocks = strings.Join(shifts, ", ")
	fake.readinessQueryTime = func(_, query string) {
		f.requests.Add(1)
		if strings.Contains(query, "pullRequest(number:") {
			f.named.Add(1)
		}
		if isReadinessRunListing(query) {
			f.listings.Add(1)
			clock.Advance(pushCensusListTime)
		}
	}
	f.answer("base")
	if listed, _ := f.runDue(t); !listed || f.listings.Load() != 1 || f.requests.Load() != 2 {
		t.Fatalf("control: boot made %d listings with %d GraphQL requests, want one listing and two requests", f.listings.Load(), f.requests.Load())
	}
	f.requireBase(t, "base")
	return f
}

func (f *pushCensusFixture) answer(base string) {
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	if f.branch == "main" {
		f.fake.base = base
	}
	f.fake.pulls = make([]map[string]any, 0, f.pulls)
	for n := 7; n < 7+f.pulls; n++ {
		pull := windowTestPull(n, f.branch)
		pull["reviewDecision"], pull["mergeable"] = "REVIEW_REQUIRED", "MERGEABLE"
		pull["baseRefOid"] = base
		pull["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
		pull["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d-%s", n, base), "parents": map[string]any{
			"nodes": []any{map[string]any{"oid": base}, map[string]any{"oid": pull["headRefOid"]}},
		}}
		f.fake.pulls = append(f.fake.pulls, pull)
		f.fake.direct[n] = pull
	}
}

func (f *pushCensusFixture) push(t *testing.T, branch, before, after string) {
	t.Helper()
	now, err := f.r.windowClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body := windowPushBody(before, after, "unrelated.txt")
	body["ref"] = "refs/heads/" + branch
	body["repository"].(map[string]any)["pushed_at"] = now.Unix()
	push := windowBodyEnvelope(t, "census-push-"+branch+"-"+after, "push.branch."+branch, "push", body)
	if _, err := f.in.route(t.Context(), nil, push); err != nil {
		t.Fatal(err)
	}
}

func (f *pushCensusFixture) advanceTo(t *testing.T, at time.Time) {
	t.Helper()
	elapsed := at.Sub(f.clock.Now())
	f.age(t, elapsed)
	f.clock.Advance(elapsed)
}

func (f *pushCensusFixture) age(t *testing.T, by time.Duration) {
	t.Helper()
	if by < 0 {
		t.Fatalf("cannot move the fixture back by %s", -by)
	}
	if by == 0 {
		return
	}
	if _, err := f.r.pool.Exec(t.Context(), `with heads as (
		update pull_request_heads set checked_at = checked_at - $2::interval where repo = $1
	), facts as (
		-- One update of each row: a second update of the same row in this statement would do nothing.
		update pull_request_window_facts set
			github_readiness = `+shiftedReadinessObservation("$2::interval")+`,
			github_readiness_fence = case when github_readiness_fence is null then null
				else (github_readiness_fence - 'refused_at' - 'retry_at' - 'head_repair_at' - 'head_repair_held_at') || jsonb_strip_nulls(jsonb_build_object(
					'refused_at', (github_readiness_fence->>'refused_at')::timestamptz - $2::interval,
					'retry_at', (github_readiness_fence->>'retry_at')::timestamptz - $2::interval,
					'head_repair_at', (github_readiness_fence->>'head_repair_at')::timestamptz - $2::interval,
					'head_repair_held_at', (github_readiness_fence->>'head_repair_held_at')::timestamptz - $2::interval)) end,
			github_readiness_invalidated_at = github_readiness_invalidated_at - $2::interval
		where repo = $1 and (github_readiness->>'read_at' is not null or github_readiness_invalidated_at is not null
			or github_readiness_fence ?| array['refused_at', 'retry_at', 'head_repair_at', 'head_repair_held_at'])
	), tips as (
		update workflow_task_readiness_base_tips
		set observed_at = observed_at - $2::interval, pushed_at = pushed_at - $2::interval where repo = $1
	), pushes as (
		update merge_window_events set recorded_at = recorded_at - $2::interval, event_at = event_at - $2::interval
		where repo = $1 and kind = 'main_push'
	), gaps as (
		update merge_window_event_gaps set recorded_at = recorded_at - $2::interval where repo = $1
	)
	update merge_window_repositories set `+f.shiftRepositoryClocks+` where repo = $1`, pushCensusRepo, by); err != nil {
		t.Fatal(err)
	}
}

func (f *pushCensusFixture) runDue(t *testing.T) (listed bool, elapsed time.Duration) {
	t.Helper()
	before, start := f.listings.Load(), f.clock.Now()
	if _, err := f.r.readOwedGitHubReadiness(t.Context()); err != nil {
		t.Fatal(err)
	}
	elapsed = f.clock.Now().Sub(start)
	f.age(t, elapsed)
	return f.listings.Load() > before, elapsed
}

func (f *pushCensusFixture) runTargeted(t *testing.T) int32 {
	t.Helper()
	before := f.requests.Load()
	for range 3 {
		next, err := f.r.refreshGitHubReadiness(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if next.IsZero() {
			return f.requests.Load() - before
		}
	}
	t.Fatal("targeted repair did not finish after three passes")
	return 0
}

func (f *pushCensusFixture) covered(t *testing.T, base string) int {
	t.Helper()
	var count int
	if err := f.r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts
		where repo = $1 and github_readiness->>'base_ref' = $2 and github_readiness->>'base' = $3
		and github_readiness->>'review' = 'REVIEW_REQUIRED' and github_readiness->>'non_candidate' = 'true'
		and github_readiness->>'mergeability_pending' is distinct from 'true'`, pushCensusRepo, f.branch, base).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *pushCensusFixture) requireBase(t *testing.T, base string) {
	t.Helper()
	if got := f.covered(t, base); got != f.pulls {
		t.Fatalf("stored readiness for %d of %d review-required pulls at %s, want all", got, f.pulls, base)
	}
}

func startPushCensusSweep(t *testing.T, r *WindowReconcile, worker string, wake <-chan struct{}) (stop func()) {
	t.Helper()
	callers, err := r.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For(worker)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.runGitHubReadinessSweep(ctx, leases, wake)
	}()
	stop = func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the readiness sweep to stop", done)
	}
	t.Cleanup(stop)
	return stop
}

func (f *pushCensusFixture) requireTimerCoverage(t *testing.T, deadline, pushed time.Time, base string) {
	t.Helper()
	if !deadline.After(f.clock.Now()) || deadline.After(pushed.Add(pushCensusBound)) {
		t.Fatalf("the idle sweep armed its timer %s after the push, want a future timer within five minutes", deadline.Sub(pushed))
	}
	f.requireBase(t, "base")
	before := f.listings.Load()
	f.advanceTo(t, deadline)
	f.awaitCensus(t, before, 1, base, "the census after the idle timer fires")
}

// awaitCensus waits for the sweep's census to list and store base for every pull: a complete census
// wakes the ordinary refresh only for pull requests it left unread, so no notice marks its end.
func (f *pushCensusFixture) awaitCensus(t *testing.T, before int32, listings int32, base, what string) {
	t.Helper()
	testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, what, func() bool {
		return f.listings.Load()-before >= listings && f.covered(t, base) == f.pulls
	})
	if got := f.listings.Load() - before; got != listings {
		t.Fatalf("%s: %d listings, want %d for %s", what, got, listings, pushCensusRepo)
	}
	f.requireBase(t, base)
}
