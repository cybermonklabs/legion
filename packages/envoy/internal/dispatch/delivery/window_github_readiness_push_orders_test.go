package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ordersStep = 5 * time.Second

// step moves the fixture on by d. Beside what advanceTo ages, it ages the times advanceTo leaves
// alone: invalidations, the fence's head repair and retry times, and head event times.
func (f *pushCensusFixture) step(t *testing.T, d time.Duration) {
	t.Helper()
	if _, err := f.r.pool.Exec(t.Context(), `update pull_request_window_facts set
		github_readiness_invalidated_at = github_readiness_invalidated_at - $2::interval,
		github_readiness_fence = github_readiness_fence
			|| case when github_readiness_fence->>'head_repair_at' is null then '{}'::jsonb else jsonb_build_object('head_repair_at',
				(github_readiness_fence->>'head_repair_at')::timestamptz - $2::interval) end
			|| case when github_readiness_fence->>'head_repair_held_at' is null then '{}'::jsonb else jsonb_build_object('head_repair_held_at',
				(github_readiness_fence->>'head_repair_held_at')::timestamptz - $2::interval) end
			|| case when github_readiness_fence->>'retry_at' is null then '{}'::jsonb else jsonb_build_object('retry_at',
				(github_readiness_fence->>'retry_at')::timestamptz - $2::interval) end
		where repo = $1 and (github_readiness_invalidated_at is not null
			or github_readiness_fence ?| array['head_repair_at', 'head_repair_held_at', 'retry_at'])`, pushCensusRepo, d); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.pool.Exec(t.Context(), `update pull_request_heads set event_at = event_at - $2::interval
		where repo = $1 and event_at is not null`, pushCensusRepo, d); err != nil {
		t.Fatal(err)
	}
	f.advanceTo(t, f.clock.Now().Add(d))
}

func newOrdersFixture(t *testing.T, branch string, pulls int) *pushCensusFixture {
	t.Helper()
	f := newPushCensusFixture(t, branch, pulls)
	if err := ConfigureTaskReadinessRepositories(t.Context(), f.r.pool, []string{pushCensusRepo}); err != nil {
		t.Fatal(err)
	}
	f.step(t, 6*time.Minute)
	f.pass(t)
	return f
}

func (f *pushCensusFixture) pass(t *testing.T) {
	t.Helper()
	start := f.clock.Now()
	if _, err := f.r.readOwedGitHubReadiness(t.Context()); err != nil && !errors.Is(err, errReadinessIncomplete) {
		t.Fatal(err)
	}
	f.age(t, f.clock.Now().Sub(start))
	for range 3 {
		next, err := f.r.refreshGitHubReadiness(t.Context())
		if err != nil && !errors.Is(err, errReadinessIncomplete) {
			t.Fatal(err)
		}
		if next.IsZero() {
			return
		}
	}
	t.Fatal("targeted repair did not finish after three passes")
}

func (f *pushCensusFixture) quiet(t *testing.T, d time.Duration, step time.Duration) {
	t.Helper()
	for end := f.clock.Now().Add(d); f.clock.Now().Before(end); {
		f.step(t, step)
		f.pass(t)
	}
}

func (f *pushCensusFixture) pushAt(t *testing.T, before, after string, ago time.Duration) {
	t.Helper()
	now, err := f.r.windowClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body := windowPushBody(before, after, "unrelated.txt")
	body["ref"] = "refs/heads/" + f.branch
	body["repository"].(map[string]any)["pushed_at"] = now.Add(-ago).Unix()
	delivery := fmt.Sprintf("orders-push-%s-%s-%s-%d", f.branch, before, after, now.UnixNano())
	if _, err := f.in.route(t.Context(), nil, windowBodyEnvelope(t, delivery, "push.branch."+f.branch, "push", body)); err != nil {
		t.Fatal(err)
	}
}

func (f *pushCensusFixture) invalidatePull(t *testing.T, number int) {
	t.Helper()
	if _, err := f.r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = $1 and number = $2`, pushCensusRepo, number); err != nil {
		t.Fatal(err)
	}
}

func (f *pushCensusFixture) answerPull(number int, pull map[string]any) {
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	f.fake.direct[number] = pull
	for i, listed := range f.fake.pulls {
		if listed["number"] == number {
			f.fake.pulls[i] = pull
		}
	}
}

func (f *pushCensusFixture) mergeableAt(t *testing.T, number int) (base string, mergeable bool) {
	t.Helper()
	if err := f.r.pool.QueryRow(t.Context(), `select coalesce(w.github_readiness->>'base', ''),
		coalesce(w.github_readiness->>'conflict' = 'MERGEABLE' and w.github_readiness->>'base' =
			workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at,
				r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)), false)
		from pull_request_heads h
		join pull_request_window_facts w on w.repo = lower(h.repo) and w.number = h.number
		join merge_window_repositories r on r.repo = lower(h.repo)
		left join workflow_task_readiness_base_tips tip on tip.repo = lower(h.repo) and tip.base_ref = h.base_ref
		where lower(h.repo) = $1 and h.number = $2`, pushCensusRepo, number).Scan(&base, &mergeable); err != nil {
		t.Fatal(err)
	}
	return base, mergeable
}

func (f *pushCensusFixture) conflictOf(t *testing.T, number int) (conflict string, pending bool) {
	t.Helper()
	if err := f.r.pool.QueryRow(t.Context(), `select coalesce(github_readiness->>'conflict', ''),
		coalesce(github_readiness->>'mergeability_pending' = 'true', false)
		from pull_request_window_facts where repo = $1 and number = $2`, pushCensusRepo, number).Scan(&conflict, &pending); err != nil {
		t.Fatal(err)
	}
	return conflict, pending
}

func (f *pushCensusFixture) follow(t *testing.T, number int, want string, limit, step time.Duration) (right, wrong time.Duration) {
	t.Helper()
	start := f.clock.Now()
	for f.clock.Now().Sub(start) < limit {
		f.step(t, step)
		f.pass(t)
		base, mergeable := f.mergeableAt(t, number)
		if mergeable && base == want {
			return f.clock.Now().Sub(start), wrong
		}
		if mergeable {
			wrong += step
		}
	}
	return -1, wrong
}

var ordersBranches = []string{"main", "release"}

// A read sees commit B before the push A to B arrives; then the push B to C arrives, and after it
// the push A to B. The pull request never counts as mergeable at B while the branch stands at C.
func TestGitHubReadinessOrderPushesInReverseOrderAfterARead(t *testing.T) {
	t.Parallel()
	for _, branch := range ordersBranches {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			f := newOrdersFixture(t, branch, 1)
			f.answer("rel-1")
			f.invalidatePull(t, 7)
			f.quiet(t, 10*time.Second, ordersStep)
			if got := f.evidenceBase(t, 7); got != "rel-1" {
				t.Fatalf("control: #7 was read at %q before the pushes, want rel-1", got)
			}
			f.answer("rel-2")
			f.pushAt(t, "rel-1", "rel-2", 0)
			f.pushAt(t, "base", "rel-1", 4*time.Second)
			right, wrong := f.follow(t, 7, "rel-2", 80*time.Minute, ordersStep)
			t.Logf("%s: mergeable at rel-2 after %s, at an old commit for %s", branch, right, wrong)
			if wrong != 0 {
				t.Errorf("#7 counted as mergeable at an old commit for %s while %s stood at rel-2, want never", wrong, branch)
			}
			if right < 0 || right > 6*time.Minute {
				t.Errorf("#7 was mergeable at rel-2 after %s, want within six minutes", right)
			}
		})
	}
}

// A landing pull request is current within seconds after two orders of pushes: a read sees B
// before the push A to B arrives, and the pushes A to B and B to A arrive before the reader runs.
// A pull request that does not land keeps its right evidence in the first order.
func TestGitHubReadinessOrderLandingPullsAfterLatePushes(t *testing.T) {
	t.Parallel()
	for _, branch := range ordersBranches {
		for _, tc := range []struct {
			name    string
			landing bool
			run     func(t *testing.T, f *pushCensusFixture) string
		}{
			{"landing, a read sees B before the push A to B arrives", true, func(t *testing.T, f *pushCensusFixture) string {
				f.answer("rel-1")
				f.invalidatePull(t, 7)
				f.quiet(t, 5*time.Second, ordersStep)
				f.pushAt(t, "base", "rel-1", 0)
				return "rel-1"
			}},
			{"landing, A to B and B to A arrive before the reader runs", true, func(t *testing.T, f *pushCensusFixture) string {
				f.invalidatePull(t, 7)
				f.quiet(t, 5*time.Second, ordersStep)
				f.pushAt(t, "base", "rel-1", time.Second)
				f.pushAt(t, "rel-1", "base", 0)
				return "base"
			}},
			{"not landing, a read sees B before the push A to B arrives", false, func(t *testing.T, f *pushCensusFixture) string {
				f.answer("rel-1")
				f.invalidatePull(t, 7)
				f.quiet(t, 5*time.Second, ordersStep)
				f.pushAt(t, "base", "rel-1", 0)
				return "rel-1"
			}},
		} {
			t.Run(branch+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				f := newOrdersFixture(t, branch, 1)
				if tc.landing {
					seedLandingReadinessPull(t, f.r)
					f.quiet(t, 20*time.Second, ordersStep)
				}
				want := tc.run(t, f)
				right, wrong := f.follow(t, 7, want, 80*time.Minute, ordersStep)
				t.Logf("%s, %s: mergeable at %s after %s, at another commit for %s", tc.name, branch, want, right, wrong)
				if right < 0 || right > 30*time.Second {
					t.Errorf("#7 on %s was mergeable at %s after %s, want within 30 seconds", branch, want, right)
				}
				if wrong != 0 {
					t.Errorf("#7 on %s counted as mergeable at another commit for %s, want never", branch, wrong)
				}
			})
		}
	}
}

// The tip is at B, the push B to C is lost, and an event of the pull request arrives within ten
// minutes of the push to B. GitHub answers C, which is not believed. The pull request is read by
// number twice, not on every pass, until the read wins.
func TestGitHubReadinessOrderARefusedReadWaitsAfterAnEvent(t *testing.T) {
	t.Parallel()
	for _, branch := range ordersBranches {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			f := newOrdersFixture(t, branch, 1)
			f.pushAt(t, "base", "rel-1", 0)
			f.answer("rel-1")
			f.quiet(t, 6*time.Minute, 10*time.Second)
			if got := f.evidenceBase(t, 7); got != "rel-1" {
				t.Fatalf("control: #7 was read at %q after the push, want rel-1", got)
			}
			f.answer("rel-2")
			before := f.named.Load()
			f.invalidatePull(t, 7)
			right, _ := f.follow(t, 7, "rel-2", 80*time.Minute, ordersStep)
			reads := f.named.Load() - before
			t.Logf("%s: mergeable at rel-2 after %s with %d reads by number", branch, right, reads)
			if reads > 3 {
				t.Errorf("%d reads by number on %s until #7 was current, want at most 3", reads, branch)
			}
			if right < 0 || right > 6*time.Minute {
				t.Errorf("#7 on %s was mergeable at rel-2 after %s, want within six minutes", branch, right)
			}
		})
	}
}

// The tip is at A for more than ten minutes. The push A to B is lost and a gap is recorded for it;
// then B to A arrives while GitHub still answers B for a minute. In 80 minutes the pull request
// never counts as mergeable at B.
func TestGitHubReadinessOrderAPushBackKeepsItsProtection(t *testing.T) {
	t.Parallel()
	for _, branch := range ordersBranches {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			f := newOrdersFixture(t, branch, 1)
			f.pushAt(t, "base", "rel-1", 0)
			f.answer("rel-1")
			f.quiet(t, 20*time.Minute, 10*time.Second)
			f.answer("rel-9")
			f.pushAt(t, "rel-9", "rel-1", 0)
			if err := recordWindowGap(t.Context(), f.r.pool, pushCensusRepo, "a lost push"); err != nil {
				t.Fatal(err)
			}
			start, wrong, right := f.clock.Now(), time.Duration(0), time.Duration(0)
			answered := false
			for f.clock.Now().Sub(start) < 80*time.Minute {
				if !answered && f.clock.Now().Sub(start) >= time.Minute {
					f.answer("rel-1")
					answered = true
				}
				f.step(t, 10*time.Second)
				f.pass(t)
				switch base, mergeable := f.mergeableAt(t, 7); {
				case mergeable && base == "rel-9":
					wrong += 10 * time.Second
				case mergeable && base == "rel-1":
					right += 10 * time.Second
				}
			}
			t.Logf("%s: in 80 minutes mergeable at rel-1 for %s, at rel-9 for %s", branch, right, wrong)
			if wrong != 0 {
				t.Errorf("#7 on %s counted as mergeable at rel-9 for %s after the push back to rel-1, want never", branch, wrong)
			}
			if right == 0 {
				t.Errorf("control: #7 on %s never counted as mergeable at rel-1 in 80 minutes", branch)
			}
		})
	}
}

func staleTestMerge(number int, branch, base string) map[string]any {
	pull := pullAt(number, branch, base, "REVIEW_REQUIRED")
	pull["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d-old", number), "parents": map[string]any{
		"nodes": []any{map[string]any{"oid": "older-" + base}, map[string]any{"oid": fmt.Sprintf("head-%d", number)}},
	}}
	return pull
}

// GitHub answers MERGEABLE with a test merge that stands on neither the branch tip nor the pull
// request's base, which Dispatch stores as an unknown conflict with no pending mergeability. A
// landing pull request off the default branch with that answer is read again after five minutes,
// not on every pass: two reads by number in ten minutes.
func TestGitHubReadinessOrderAStaleTestMergeOfALandingPull(t *testing.T) {
	t.Parallel()
	f := newOrdersFixture(t, "release", 1)
	seedLandingReadinessPull(t, f.r)
	f.answerPull(7, staleTestMerge(7, "release", "base"))
	before, requests := f.named.Load(), f.requests.Load()
	f.invalidatePull(t, 7)
	for start := f.clock.Now(); f.clock.Now().Sub(start) < 10*time.Minute; {
		f.step(t, ordersStep)
		f.pass(t)
	}
	if conflict, pending := f.conflictOf(t, 7); conflict != "UNKNOWN" || pending {
		t.Fatalf("control: the stale test merge was stored as %q with pending %t, want UNKNOWN and not pending", conflict, pending)
	}
	reads := f.named.Load() - before
	t.Logf("ten minutes of a stale test merge: %d reads by number, %d GraphQL requests", reads, f.requests.Load()-requests)
	if reads > 3 {
		t.Errorf("%d reads by number in ten minutes, want at most 3: one each five minutes", reads)
	}
}

// GitHub answers mergeable UNKNOWN for ten minutes and is right after that. A landing pull request
// off the default branch that is no candidate is read every five minutes meanwhile, so it is right
// within five minutes of GitHub, and is not read on every pass while the answer is unknown.
func TestGitHubReadinessOrderALandingPullAfterTenMinutesOfUnknown(t *testing.T) {
	t.Parallel()
	f := newOrdersFixture(t, "release", 1)
	seedLandingReadinessPull(t, f.r)
	unknown := pullAt(7, "release", "base", "REVIEW_REQUIRED")
	unknown["mergeable"] = "UNKNOWN"
	f.answerPull(7, unknown)
	before := f.named.Load()
	f.invalidatePull(t, 7)
	f.quiet(t, 10*time.Minute, ordersStep)
	if conflict, _ := f.conflictOf(t, 7); conflict != "UNKNOWN" {
		t.Fatalf("control: GitHub's unknown answer was stored as %q, want UNKNOWN", conflict)
	}
	reads := f.named.Load() - before
	f.answer("base")
	right, _ := f.follow(t, 7, "base", 15*time.Minute, ordersStep)
	t.Logf("%d reads by number in ten minutes of UNKNOWN; mergeable %s after GitHub was right", reads, right)
	if reads > 4 {
		t.Errorf("%d reads by number in ten minutes of UNKNOWN, want at most 4", reads)
	}
	if right < 0 || right > windowReadinessRetry+10*time.Second {
		t.Errorf("#7 was mergeable %s after GitHub was right, want within five minutes", right)
	}
}

func startOrdersRepair(t *testing.T, f *pushCensusFixture) <-chan struct{} {
	t.Helper()
	rests := make(chan struct{}, 1)
	setWaitingReadiness(t, f.r, func() {
		select {
		case rests <- struct{}{}:
		default:
		}
	})
	callers, err := f.r.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("readiness orders repair")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	f.r.splitReadinessWake(ctx, leases, nil)
	return rests
}

func (f *pushCensusFixture) nextLook(t *testing.T, what string, rests <-chan struct{}) time.Time {
	t.Helper()
	testwait.Receive(t, what, rests)
	armed := f.clock.Armed()
	if len(armed) == 0 {
		t.Fatalf("%s: the repair worker rests with no timer, so it looks at its due times only on a wake", what)
	}
	next := slices.MinFunc(armed, func(a, b time.Time) int { return a.Compare(b) })
	if wait := next.Sub(f.clock.Now()); wait > windowReadinessRetry {
		t.Fatalf("%s: the repair worker looks again after %s, want at most five minutes", what, wait)
	}
	return next
}

// The repair worker looks at its due times in PostgreSQL at least every five minutes, and a look
// with nothing due sends no GitHub request.
func TestGitHubReadinessRepairLooksAtItsDueTimesEveryFiveMinutes(t *testing.T) {
	t.Parallel()
	f := newOrdersFixture(t, "release", 1)
	due, err := f.r.nextGitHubReadinessDeadline(t.Context(), f.r.readiness, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !due.IsZero() && due.Before(f.clock.Now().Add(40*time.Minute)) {
		t.Fatalf("control: a repair falls due at %s, %s from now, want nothing due in the looks", due, due.Sub(f.clock.Now()))
	}
	rests := startOrdersRepair(t, f)
	next := f.nextLook(t, "the repair worker's first rest", rests)
	requests := f.fake.requests.Load()
	for look := range 6 {
		f.step(t, next.Sub(f.clock.Now()))
		next = f.nextLook(t, fmt.Sprintf("the repair worker's rest after look %d", look+1), rests)
	}
	if got := f.fake.requests.Load() - requests; got != 0 {
		t.Errorf("the repair worker made %d GitHub requests in six looks with nothing due, want none", got)
	}
}

// A new head of an open pull request that comes without an unread invalidation wakes nobody, as
// when a labeled event brings the head after a lost synchronize. The repair worker's next look
// still reads it within five minutes, on either branch.
func TestGitHubReadinessOrderANewHeadWithoutItsEvent(t *testing.T) {
	t.Parallel()
	for _, branch := range ordersBranches {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			f := newOrdersFixture(t, branch, 1)
			rests := startOrdersRepair(t, f)
			next := f.nextLook(t, "the repair worker's first rest", rests)
			moved := pullAt(7, branch, "base", "REVIEW_REQUIRED")
			moved["headRefOid"] = "head-7b"
			moved["potentialMergeCommit"] = map[string]any{"oid": "merge-7b", "parents": map[string]any{
				"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-7b"}},
			}}
			f.answerPull(7, moved)
			if _, err := f.r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = 'head-7b', checked_at = clock_timestamp()
				where repo = $1 and number = 7`, pushCensusRepo); err != nil {
				t.Fatal(err)
			}
			moves := f.clock.Now()
			for {
				var head string
				if err := f.r.pool.QueryRow(t.Context(), `select coalesce(github_readiness->>'head', '')
					from pull_request_window_facts where repo = $1 and number = 7`, pushCensusRepo).Scan(&head); err != nil {
					t.Fatal(err)
				}
				if head == "head-7b" {
					break
				}
				if waited := f.clock.Now().Sub(moves); waited > windowReadinessRetry+30*time.Second {
					t.Fatalf("the new head of #7 on %s was unread %s after it arrived, want within five minutes", branch, waited)
				}
				f.step(t, next.Sub(f.clock.Now()))
				next = f.nextLook(t, "the repair worker's rest after a look", rests)
			}
			t.Logf("the new head of #7 on %s was read %s after it arrived", branch, f.clock.Now().Sub(moves))
		})
	}
}

// The branch goes from A to B and back to A, and both push events are late. Pull 7 is read at B,
// then the read of pull 8 stores A. The late event A to B must not make pull 7's evidence at B count
// again, on either branch.
func TestGitHubReadinessOrderALatePushDoesNotRestoreEvidenceTheBranchLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		branch string
		lost   bool
	}{
		{branch: "release"},
		{branch: "release", lost: true},
		{branch: "main"},
		{branch: "main", lost: true},
	} {
		name := tc.branch + "/the event B to A comes 30 seconds later"
		if tc.lost {
			name = tc.branch + "/the event B to A is lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newOrdersFixture(t, tc.branch, 2)
			f.answerPull(7, pullAt(7, tc.branch, "rel-1", "REVIEW_REQUIRED"))
			f.invalidatePull(t, 7)
			f.quiet(t, ordersStep, ordersStep)
			if base, mergeable := f.mergeableAt(t, 7); base != "rel-1" || !mergeable {
				t.Fatalf("control: #7 counts %t at %q, want mergeable at rel-1", mergeable, base)
			}
			f.quiet(t, 10*time.Second, ordersStep)
			f.answer("base")
			f.invalidatePull(t, 8)
			f.quiet(t, ordersStep, ordersStep)
			if base, mergeable := f.mergeableAt(t, 8); base != "base" || !mergeable {
				t.Fatalf("control: #8 counts %t at %q, want mergeable at base", mergeable, base)
			}
			if base, mergeable := f.mergeableAt(t, 7); mergeable {
				t.Fatalf("control: #7 still counts at %q after the read of #8 stored base", base)
			}
			f.quiet(t, 10*time.Second, ordersStep)
			f.pushAt(t, "base", "rel-1", 45*time.Second)
			start, wrong := f.clock.Now(), time.Duration(0)
			if base, mergeable := f.mergeableAt(t, 7); mergeable && base == "rel-1" {
				wrong += ordersStep
			}
			pushedBack := tc.lost
			for f.clock.Now().Sub(start) < 15*time.Minute {
				if !pushedBack && f.clock.Now().Sub(start) >= 30*time.Second {
					f.pushAt(t, "rel-1", "base", 20*time.Second)
					pushedBack = true
				}
				f.step(t, ordersStep)
				f.pass(t)
				if base, mergeable := f.mergeableAt(t, 7); mergeable && base == "rel-1" {
					wrong += ordersStep
				}
			}
			t.Logf("%s: #7 counted as mergeable at rel-1 for %s while the branch stood at base", name, wrong)
			if wrong > 0 {
				t.Errorf("#7 counted as mergeable at rel-1 for %s while %s stood at base, want never", wrong, tc.branch)
			}
		})
	}
}

type failingStatement struct {
	match  func(string) bool
	failed atomic.Bool
}

func (s *failingStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return s.fail(ctx, data.SQL)
}

func (s *failingStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart fails a batch that holds the statement: store.ReadLockedRows sends its read in one.
func (s *failingStatement) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return ctx
	}
	for _, queued := range data.Batch.QueuedQueries {
		if s.match(queued.SQL) {
			return s.fail(ctx, queued.SQL)
		}
	}
	return ctx
}

func (s *failingStatement) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *failingStatement) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *failingStatement) fail(ctx context.Context, sql string) context.Context {
	if s.match(sql) && s.failed.CompareAndSwap(false, true) {
		refused, cancel := context.WithCancel(ctx)
		cancel()
		return refused
	}
	return ctx
}

// A head that the repair confirms but cannot store stops the confirmation: the pass fails with
// errReadinessHeadNotStored and backs off, and does not report the pull request as an incomplete
// answer.
func TestGitHubReadinessAHeadThatIsNotStoredStopsTheConfirmation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake, _ := newPrimedReadinessIntake(t)
	p := readinessTestPull("MERGEABLE", "base")
	p["headRefOid"] = "head-7b"
	p["potentialMergeCommit"] = map[string]any{"oid": "merge-7b", "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-7b"}}}}
	fake.direct[7] = p
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
	fault := &failingStatement{match: func(sql string) bool {
		return strings.Contains(sql, "github_readiness_invalidated_at, '-infinity') > $3::timestamptz")
	}}
	r.pool = storetest.Traced(t, r.pool, fault, nil)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	progress, err := r.refreshGitHubReadinessPass(ctx, r.readiness)
	if !fault.failed.Load() {
		t.Fatal("control: the write of the confirmed head did not fail")
	}
	if got := readHead(t, ctx, r.pool, "acme/widgets", 7); got.HeadSHA != "head-7" {
		t.Fatalf("control: the failed write stored head %s", got.HeadSHA)
	}
	if !errors.Is(err, errReadinessHeadNotStored) || errors.Is(err, errReadinessIncomplete) {
		t.Errorf("the pass reported %v, want the unstored head and not an incomplete answer", err)
	}
	if !slices.Contains(progress.blocked, "acme/widgets") || slices.Contains(progress.served, "acme/widgets") {
		t.Errorf("the pass left acme/widgets blocked %v and served %v, want it blocked for a retry", progress.blocked, progress.served)
	}
}

// A pull request the batch leaves unanswered keeps its missing-answer hold when another pull
// request of the batch stops the head confirmation, whichever of the two the batch reads first.
func TestGitHubReadinessAStoppedConfirmationKeepsAnotherPullsOmission(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]string{
		"confirmation_first": "clock_timestamp() - interval '1 millisecond'",
		"omission_first":     "clock_timestamp() - interval '1 hour'",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, fake, _ := newPrimedReadinessIntake(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["headRefOid"] = "head-7b"
			p["potentialMergeCommit"] = map[string]any{"oid": "merge-7b", "statusCheckRollup": nil,
				"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-7b"}}}}
			fake.direct[7] = p
			fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7b")
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
			fake.omitDirect = map[int]bool{8: true}
			if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ('acme/widgets', 8, 'head-8', jsonb_build_object('read_at', `+read+`, 'head', 'head-8', 'base_ref', 'main'))
				on conflict (repo, number) do update set github_readiness = excluded.github_readiness`); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
				where repo = 'acme/widgets' and number in (7, 8)`); err != nil {
				t.Fatal(err)
			}
			fault := &failingStatement{match: func(sql string) bool {
				return strings.Contains(sql, "github_readiness_invalidated_at, '-infinity') > $3::timestamptz")
			}}
			r.pool = storetest.Traced(t, r.pool, fault, nil)
			_, err := r.refreshGitHubReadinessPass(ctx, r.readiness)
			if !fault.failed.Load() || !errors.Is(err, errReadinessHeadNotStored) {
				t.Fatalf("control: the confirmed head of #7 was stored (%t) or the pass did not stop for it: %v", !fault.failed.Load(), err)
			}
			var held bool
			if err := r.pool.QueryRow(ctx, `select coalesce(github_readiness_fence ? 'head_repair_at'
				and github_readiness_fence->>'head_repair_sent' = 'false', false)
				from pull_request_window_facts where repo = 'acme/widgets' and number = 8`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if !held {
				t.Errorf("the batch left #8 unanswered and the stopped confirmation of #7 dropped its missing-answer hold: %v", err)
			}
		})
	}
}
