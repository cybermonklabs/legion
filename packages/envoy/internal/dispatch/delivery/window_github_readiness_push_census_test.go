package delivery

import (
	"context"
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
				if got := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(got) == 0 || got[0].Payload != pushCensusRepo {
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

func TestGitHubReadinessPushCensusIdleTimer(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 100)
	const barrierChannel = "test_readiness_push_census_barrier"
	hub := &pglisten.Hub{Owner: "readiness-push-census-test", Dial: f.r.pool.Listener}
	wakes := hub.Wake(MergeWindowReadinessBackstopChannel)
	var notified atomic.Bool
	hub.Handle(MergeWindowReadinessBackstopChannel, func(payload string) {
		if payload == pushCensusRepo {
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
	hourly := f.clock.AwaitArmed(t, "the already covered repository's timer", 1)[0]
	f.advanceTo(t, f.clock.Now().Add(time.Minute))
	pushed := f.clock.Now()
	f.answer("new-base")
	f.push(t, "main", "base", "new-base")
	notifyMarker(t, t.Context(), f.r.pool, barrierChannel)
	testwait.Receive(t, "the listener to reach the marker after the push", barrier)
	if !notified.Load() {
		t.Fatalf("the only push left the idle sweep waiting for its timer at %s; %d of %d pulls moved", hourly, f.covered(t, "new-base"), f.pulls)
	}
	deadline := f.clock.AwaitArmedWhere(t, "the sweep to replace its hourly timer after the push", func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].Before(hourly)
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
	if got := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(got) == 0 || got[0].Payload != pushCensusRepo {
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
	if wakes := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(wakes) == 0 || wakes[0].Payload != pushCensusRepo {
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
	if got := notificationsBeforeMarker(t, t.Context(), f.r.pool, listener, MergeWindowReadinessBackstopChannel); len(got) == 0 || got[0].Payload != pushCensusRepo {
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
	f := newPushCensusFixture(t, "main", 1)
	seedLandingReadinessPull(t, f.r)
	f.answer("new-base")
	f.push(t, "main", "unseen-intermediate", "new-base")
	var storedBase string
	if err := f.r.pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1`,
		pushCensusRepo).Scan(&storedBase); err != nil || storedBase != "base" {
		t.Fatalf("control: the push should leave the ordinary repository base at base, got %q: %v", storedBase, err)
	}
	f.runTargeted(t)
	if pulled, reads := f.covered(t, "new-base"), f.named.Load(); pulled != 1 || reads != 1 {
		t.Fatalf("the out-of-order push should make the landing pull due immediately: covered=%d by-number=%d", pulled, reads)
	}
	f.runTargeted(t)
	if reads := f.named.Load(); reads != 1 {
		t.Fatalf("the landing pull was already read for the current base, got %d by-number reads", reads)
	}
}

func TestGitHubReadinessPushCensusRetriesFalseZero(t *testing.T) {
	t.Parallel()
	f := newPushCensusFixture(t, "main", 1)
	f.answer("new-base")
	f.push(t, "main", "base", "new-base")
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
	f.advanceTo(t, f.clock.Now().Add(pushCensusBound))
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
			if delay := retry.Sub(f.clock.Now()); delay < windowWakeGap || delay > 3*time.Second {
				t.Fatalf("the interrupted census armed a %s retry, want two to three seconds", delay)
			}
			listener := listenConn(t, ctx, f.r.pool, MergeWindowRefreshChannel)
			f.advanceTo(t, retry)
			notice := nextNotification(t, listener, "the census coverage after retry")
			if notice.Payload != pushCensusRepo || f.listings.Load()-before != 2 {
				t.Fatalf("the retry produced %v with %d listings including the interruption, want two", notice, f.listings.Load()-before)
			}
			f.requireBase(t, "new-base")
		})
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
	columns := append(pushClocks, "github_readiness_complete_at", "github_readiness_empty_at", "github_readiness_retry_at", "read_at", "base_moved_at")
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
		update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{read_at}',
			to_jsonb((github_readiness->>'read_at')::timestamptz - $2::interval))
		where repo = $1 and github_readiness->>'read_at' is not null
	), tips as (
		update workflow_task_readiness_base_tips set observed_at = observed_at - $2::interval where repo = $1
	), pushes as (
		update merge_window_events set recorded_at = recorded_at - $2::interval, event_at = event_at - $2::interval
		where repo = $1 and kind = 'main_push'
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
		more, err := f.r.refreshGitHubReadiness(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !more {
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
	listener := listenConn(t, t.Context(), f.r.pool, MergeWindowRefreshChannel)
	before := f.listings.Load()
	f.advanceTo(t, deadline)
	notification := nextNotification(t, listener, "the census completion after the idle timer fires")
	if notification.Payload != pushCensusRepo || f.listings.Load()-before != 1 {
		t.Fatalf("the idle timer produced notification %v and %d listings, want one census for %s", notification, f.listings.Load()-before, pushCensusRepo)
	}
	f.requireBase(t, base)
}
