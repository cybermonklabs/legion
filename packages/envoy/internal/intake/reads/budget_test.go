//go:build unix

package reads_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The paths a row's reads and reconcile call, one each, so the fake GitHub tells their calls apart.
const (
	readsPath     = "/repos/acme/widgets/pulls/1"
	reconcilePath = "/repos/acme/widgets/pulls"
)

// call makes one call of caller's at path, and answers the budget's hold where it held it.
func call(t *testing.T, caller *reads.Caller, path string) *reads.HeldError {
	t.Helper()
	client, _, err := caller.Client(rigOwner, "widgets")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Get(t.Context(), github.Template(path), rigOwner, path)
	if held, ok := reads.Held(err); ok {
		return held
	}
	if err != nil {
		t.Fatalf("the call of %s failed: %v", path, err)
	}
	return nil
}

// limitOf100 answers each call with a limit of 100 an hour, none used by another caller.
func limitOf100(clock func() time.Time) func() http.Header {
	return func() http.Header {
		header := http.Header{}
		header.Set("X-RateLimit-Limit", "100")
		header.Set("X-RateLimit-Used", "0")
		header.Set("X-RateLimit-Remaining", "100")
		header.Set("X-RateLimit-Reset", strconv.FormatInt(clock().Add(time.Hour).Unix(), 10))
		return header
	}
}

// requireWithinTheHalf requires that in every 60 minutes of the test clock the calls fakes
// received are at most half of the limit of 100, and the reconcile's at most a fifth.
func requireWithinTheHalf(t *testing.T, fakes ...*proctest.FakeGitHub) {
	t.Helper()
	var all, reconcile []time.Time
	for _, fake := range fakes {
		for _, request := range fake.Received() {
			all = append(all, request.At)
			if request.Path == reconcilePath {
				reconcile = append(reconcile, request.At)
			}
		}
	}
	for _, check := range []struct {
		name  string
		at    []time.Time
		bound int
	}{{"the processor's own calls", all, 50}, {"the reconcile's calls", reconcile, 20}} {
		sort.Slice(check.at, func(i, j int) bool { return check.at[i].Before(check.at[j]) })
		for i := range check.at {
			within := 0
			for j := i; j < len(check.at) && check.at[j].Sub(check.at[i]) < reads.Window; j++ {
				within++
			}
			if within > check.bound {
				t.Fatalf("%d of %s in the 60 minutes from %s, want at most %d", within, check.name, check.at[i], check.bound)
			}
		}
	}
}

// keepOnce writes loop's calls key of budget and reads the other loop's, once, as the holder of
// loop's lease does each KeepEvery (Budget.Keep).
func keepOnce(budget *reads.Budget, loop reads.Loop) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	budget.Keep(ended, loop)
}

// Over any 60 minutes the processor's own calls on an installation are at most half of the hourly
// limit its answers give, the reconcile's at most a fifth, and no call starts while the newest
// answer shows 80% of the limit used, until its reset (R10). The fake GitHub serves a limit of 100,
// and each row counts the calls of each loop in each 60 minutes of the test clock. Its rows are
// restart (the reads stopped after 50 calls and a new process takes their lease), lease moved (the
// reads in one process, the reconcile in another, whose calls after its key's last write the reads
// count at the reconcile's rate), lost write (a holder stopped 9 seconds after its last write of
// its key) and two processes (only the holder of lease.reads answers).
func TestTheProcessorLeavesHalfOfEachInstallation(t *testing.T) {
	t.Parallel()

	t.Run("the half and the fifth", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, 1000)
		r.github.SetRate(limitOf100(r.clock.Now))
		if err := r.budget.Take(reads.LoopReads, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := r.budget.Take(reads.LoopReconcile, time.Time{}); err != nil {
			t.Fatal(err)
		}
		readsCaller := r.newCaller(reads.LoopReads, r.budget, r.github, 1000)
		reconcileCaller := r.newCaller(reads.LoopReconcile, r.budget, r.github, 1000)
		end := r.clock.Now().Add(2 * time.Hour)
		for r.clock.Now().Before(end) {
			reconciled := call(t, reconcileCaller, reconcilePath)
			read := call(t, readsCaller, readsPath)
			r.clock.Advance(time.Second)
			if reconciled != nil && read != nil {
				r.clock.Set(read.Until)
			}
		}
		requireWithinTheHalf(t, r.github)
		if got := r.github.CountWhere(func(request proctest.Received) bool { return request.At.Before(harnessStart.Add(time.Hour)) }); got != 50 {
			t.Fatalf("the first hour holds %d calls, want the half of 50", got)
		}
	})

	t.Run("the 80% stop", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, 1000)
		reset := r.clock.Now().Add(10 * time.Minute)
		r.github.SetRate(func() http.Header {
			header := http.Header{}
			header.Set("X-RateLimit-Limit", "100")
			header.Set("X-RateLimit-Used", "80")
			header.Set("X-RateLimit-Remaining", "20")
			header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			return header
		})
		caller := r.newCaller(reads.LoopReads, r.budget, r.github, 1000)
		if held := call(t, caller, readsPath); held != nil {
			t.Fatalf("the first call was held: %v", held)
		}
		held := call(t, caller, readsPath)
		if held == nil || !held.Until.Equal(reset) {
			t.Fatalf("the call after an answer that shows 80%% used was held %v, want until the reset %s", held, reset)
		}
		r.clock.Set(reset.Add(-time.Second))
		if call(t, caller, readsPath) == nil || len(r.github.Received()) != 1 {
			t.Fatal("a call started before the reset of an answer that shows 80% used")
		}
		r.clock.Set(reset)
		if held := call(t, caller, readsPath); held != nil {
			t.Fatalf("the call at the reset was held: %v", held)
		}
	})

	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, 1000)
		r.github.SetRate(limitOf100(r.clock.Now))
		first := r.newBudget()
		if err := first.Take(reads.LoopReads, time.Time{}); err != nil {
			t.Fatal(err)
		}
		caller := r.newCaller(reads.LoopReads, first, r.github, 1000)
		for n := range 50 {
			if held := call(t, caller, readsPath); held != nil {
				t.Fatalf("read %d was held: %v", n+1, held)
			}
			if n%10 == 0 {
				keepOnce(first, reads.LoopReads)
			}
			r.clock.Advance(time.Second)
		}
		// The process stops with no last write; its lease ends a term after its last renewal.
		deadline := r.clock.Now().Add(reads.LeaseTerm)
		r.clock.Set(deadline)
		restarted := r.newBudget()
		if err := restarted.Take(reads.LoopReads, deadline); err != nil {
			t.Fatal(err)
		}
		again := r.newCaller(reads.LoopReads, restarted, r.github, 1000)
		for r.clock.Now().Before(harnessStart.Add(90 * time.Minute)) {
			call(t, again, readsPath)
			r.clock.Advance(time.Minute)
		}
		requireWithinTheHalf(t, r.github)
	})

	t.Run("lease moved", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, 1000)
		r.github.SetRate(limitOf100(r.clock.Now))
		reconciling, reading := r.newBudget(), r.newBudget()
		if err := reconciling.Take(reads.LoopReconcile, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := reading.Take(reads.LoopReads, time.Time{}); err != nil {
			t.Fatal(err)
		}
		keepOnce(reconciling, reads.LoopReconcile)
		keepOnce(reading, reads.LoopReads)
		reconcileCaller := r.newCaller(reads.LoopReconcile, reconciling, r.github, 1000)
		for n := range 20 {
			if held := call(t, reconcileCaller, reconcilePath); held != nil {
				t.Fatalf("reconcile call %d was held: %v", n+1, held)
			}
			r.clock.Advance(500 * time.Millisecond)
		}
		readsCaller := r.newCaller(reads.LoopReads, reading, r.github, 1000)
		for r.clock.Now().Before(harnessStart.Add(30 * time.Minute)) {
			call(t, readsCaller, readsPath)
			r.clock.Advance(time.Second)
		}
		requireWithinTheHalf(t, r.github)
	})

	t.Run("lost write", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, 1000)
		r.github.SetRate(limitOf100(r.clock.Now))
		stopped := r.newBudget()
		if err := stopped.Take(reads.LoopReads, time.Time{}); err != nil {
			t.Fatal(err)
		}
		caller := r.newCaller(reads.LoopReads, stopped, r.github, 1000)
		for n := range 20 {
			call(t, caller, readsPath)
			if n%10 == 0 {
				keepOnce(stopped, reads.LoopReads)
			}
			r.clock.Advance(time.Second)
		}
		keepOnce(stopped, reads.LoopReads)
		// Nine seconds after its last write it calls at its rate, and stops.
		for range 9 {
			call(t, caller, readsPath)
			r.clock.Advance(time.Second)
		}
		deadline := r.clock.Now().Add(reads.LeaseTerm)
		r.clock.Set(deadline)
		taking := r.newBudget()
		if err := taking.Take(reads.LoopReads, deadline); err != nil {
			t.Fatal(err)
		}
		next := r.newCaller(reads.LoopReads, taking, r.github, 1000)
		for r.clock.Now().Before(harnessStart.Add(30 * time.Minute)) {
			call(t, next, readsPath)
			r.clock.Advance(time.Second)
		}
		requireWithinTheHalf(t, r.github)
	})

	t.Run("two processes", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, 0)
		other := proctest.NewFakeGitHub(t, r.clock.Now)
		var fakes []*proctest.FakeGitHub
		for i, fake := range []*proctest.FakeGitHub{r.github, other} {
			held, err := lease.New(lease.Config{State: r.state.Legacy(), Name: reads.LeaseName, Holder: "process-" + strconv.Itoa(i), Term: reads.LeaseTerm, Clock: r.clock})
			if err != nil {
				t.Fatal(err)
			}
			budget := r.newBudget()
			answers, err := reads.New(reads.Config{Open: r.open, GitHub: r.newCaller(reads.LoopReads, budget, fake, 0), Pulls: r.pulls,
				Lease: held, Budget: budget, Clock: r.clock, Logger: r.slogger()})
			if err != nil {
				t.Fatal(err)
			}
			runReads(t, answers)
			fakes = append(fakes, fake)
		}
		var heads []contracts.CIHead
		for n := 1; n <= 4; n++ {
			head := rigHead("widgets", n)
			heads = append(heads, head)
			r.writeVerify(head)
		}
		testwait.Until(t, "every request answered by the holder of the reads' lease", func() (int, bool) {
			pending := 0
			for _, head := range heads {
				if r.verifyPending(head) {
					pending++
				}
			}
			if pending > 0 {
				r.clock.Advance(reads.VerifyInterval)
			}
			return pending, pending == 0
		})
		if a, b := len(fakes[0].Received()), len(fakes[1].Received()); (a == 0) == (b == 0) {
			t.Fatalf("the two processes called GitHub %d and %d times, want one of them alone", a, b)
		}
	})
}

// The reads, the reconcile and the sweep share each installation's backoff (R10): the reads meet a
// 429 with Retry-After, the reconcile meets a secondary rate limit, and then the reads meet one,
// each answered from GitHub's captured answers, and no caller of the installation calls before the
// time GitHub named. A rate limit the sweep meets, kept in backoff.app, holds each call of the App's
// JSON Web Token, the sweep's own and every other caller's, beside the installation's backoff.
func TestTheReadsTheReconcileAndTheSweepShareOneBackoff(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1000)
	readsCaller := r.newCaller(reads.LoopReads, r.budget, r.github, 1000)
	reconcileCaller := r.newCaller(reads.LoopReconcile, r.budget, r.github, 1000)
	for _, step := range []struct {
		name          string
		limitedPath   string
		capture       string
		heldPath      string
		wait          time.Duration
		limitedCaller *reads.Caller
		heldCaller    *reads.Caller
	}{
		{"the reads meet a 429 with Retry-After", readsPath, "ratelimit-429.txt", reconcilePath, 60 * time.Second, readsCaller, reconcileCaller},
		{"the reconcile meets a secondary rate limit", reconcilePath, "ratelimit-403-secondary.txt", readsPath, time.Minute, reconcileCaller, readsCaller},
		{"the reads meet a secondary rate limit", readsPath, "ratelimit-403-secondary.txt", reconcilePath, time.Minute, readsCaller, reconcileCaller},
	} {
		r.github.Capture(step.limitedPath, 1, step.capture)
		limitedAt := r.clock.Now()
		held := call(t, step.limitedCaller, step.limitedPath)
		if held == nil || !held.Until.Equal(limitedAt.Add(step.wait)) || !held.Sent {
			t.Fatalf("%s: the limited call answered %v, want a hold until %s", step.name, held, limitedAt.Add(step.wait))
		}
		r.github.Capture(step.limitedPath, 1, "")
		before := len(r.github.Received())
		r.clock.Set(limitedAt.Add(step.wait - time.Second))
		for _, c := range []struct {
			caller *reads.Caller
			path   string
		}{{step.heldCaller, step.heldPath}, {step.limitedCaller, step.limitedPath}} {
			if held := call(t, c.caller, c.path); held == nil || held.Sent {
				t.Fatalf("%s: a call of %s before GitHub's time was not held: %v", step.name, c.path, held)
			}
		}
		if got := len(r.github.Received()); got != before {
			t.Fatalf("%s: GitHub received %d calls before the time it named", step.name, got-before)
		}
		r.clock.Set(limitedAt.Add(step.wait))
		if held := call(t, step.heldCaller, step.heldPath); held != nil {
			t.Fatalf("%s: the call at GitHub's time was held: %v", step.name, held)
		}
	}

	// The sweep's limit, written in backoff.app, holds the App's calls.
	testnats.CreateKeyValueOn(t, r.conn, &nats.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, Storage: nats.FileStorage, Replicas: 1})
	records, err := bus.OpenKeyValue(testwait.Context(t), r.conn, r.js, bus.WebhookRedeliveryBucket)
	if err != nil {
		t.Fatal(err)
	}
	hook := proctest.FirstApp.Hook
	held, err := lease.New(lease.Config{State: r.state.Legacy(), Name: sweep.LeaseName(hook), Holder: "sweeping", Term: sweep.LeaseTerm, Clock: r.clock})
	if err != nil {
		t.Fatal(err)
	}
	r.github.Capture("/app/hook/deliveries", 1, "ratelimit-429.txt")
	swept, err := sweep.New(sweep.Config{Hook: hook, GitHub: r.github.Transport(), APIBase: r.github.URL, Lease: held, State: r.state, Records: records, Clock: r.clock, Logger: r.slogger()})
	if err != nil {
		t.Fatal(err)
	}
	sweptAt := r.clock.Now()
	if report, _ := swept.Pass(r.ctx); !report.WaitUntil.Equal(sweptAt.Add(60 * time.Second)) {
		t.Fatalf("the sweep's limit holds it until %s, want %s", report.WaitUntil, sweptAt.Add(60*time.Second))
	}
	recorder := github.NewRecorder(github.RecorderConfig{AppID: hook.AppID, State: r.state, Clock: r.clock, Logger: r.slogger()})
	request, err := http.NewRequest(http.MethodGet, r.github.URL+"/app/hook/deliveries", nil)
	if err != nil {
		t.Fatal(err)
	}
	before := len(r.github.Received())
	_, err = recorder.Transport(r.github.Transport(), github.CallAdmin, github.AuthAppJWT).RoundTrip(request)
	var limited *github.LimitedError
	if !errors.As(err, &limited) || !limited.Until.Equal(sweptAt.Add(60*time.Second)) || len(r.github.Received()) != before {
		t.Fatalf("a call of the App's token under the sweep's limit answered %v and reached GitHub %d times, want it held until %s",
			err, len(r.github.Received())-before, sweptAt.Add(60*time.Second))
	}
}

// A bucket that partly overlaps the rolling window counts whole, both in memory and after the
// holder writes its counts and a new process takes them.
func TestTheBudgetKeepsThePartiallyOverlappingMinute(t *testing.T) {
	t.Parallel()
	for _, loop := range []reads.Loop{reads.LoopReads, reads.LoopReconcile} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", loop, restart), func(t *testing.T) {
				t.Parallel()
				r := newRig(t, 1000)
				r.github.SetRate(limitOf100(r.clock.Now))
				r.clock.Advance(30 * time.Second)
				start := r.clock.Now()
				budget := r.budget
				if err := budget.Take(loop, time.Time{}); err != nil {
					t.Fatal(err)
				}
				caller := r.newCaller(loop, budget, r.github, 1000)
				bound, path := 50, readsPath
				if loop == reads.LoopReconcile {
					bound, path = 20, reconcilePath
				}
				for range bound {
					if held := call(t, caller, path); held != nil {
						t.Fatalf("a call inside the initial share was held: %v", held)
					}
				}
				r.clock.Set(start.Add(reads.Window - time.Second))
				keepOnce(budget, loop)
				if restart {
					budget = r.newBudget()
					if err := budget.Take(loop, r.clock.Now()); err != nil {
						t.Fatal(err)
					}
					caller = r.newCaller(loop, budget, r.github, 1000)
				}
				if held := call(t, caller, path); held == nil || held.Sent {
					t.Fatalf("a call inside the partly overlapping minute escaped the share: %v", held)
				}
				if got := len(r.github.Received()); got != bound {
					t.Fatalf("GitHub received %d calls before the boundary minute expired, want %d", got, bound)
				}
				r.clock.Set(harnessStart.Add(reads.Window + time.Minute))
				if held := call(t, caller, path); held != nil {
					t.Fatalf("a call after the boundary minute expired was held: %v", held)
				}
				requireWithinTheHalf(t, r.github)
			})
		}
	}
}

// A stale write can have a full share in expired rows and a long unwritten interval with recent
// calls. The taker must charge that recent suffix, placing capped inference late enough to remain
// conservative as the window moves, including when the previous deadline is still in the future.
func TestTheLeaseTakerChargesRecentUnwrittenCalls(t *testing.T) {
	t.Parallel()
	for _, loop := range []reads.Loop{reads.LoopReads, reads.LoopReconcile} {
		for _, future := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/future_deadline=%t", loop, future), func(t *testing.T) {
				t.Parallel()
				r := newRig(t, 1000)
				r.github.SetRate(limitOf100(r.clock.Now))
				if err := r.budget.Take(loop, time.Time{}); err != nil {
					t.Fatal(err)
				}
				caller := r.newCaller(loop, r.budget, r.github, 1000)
				bound, path := 50, readsPath
				if loop == reads.LoopReconcile {
					bound, path = 20, reconcilePath
				}
				for range bound {
					if held := call(t, caller, path); held != nil {
						t.Fatalf("the earlier holder's initial call was held: %v", held)
					}
				}
				keepOnce(r.budget, loop)
				r.clock.Advance(69 * time.Minute)
				for range bound {
					if held := call(t, caller, path); held != nil {
						t.Fatalf("the earlier holder's recent unwritten call was held: %v", held)
					}
				}
				r.clock.Advance(reads.LeaseTerm)
				deadline := r.clock.Now()
				if future {
					deadline = deadline.Add(time.Minute)
				}
				taker := r.newBudget()
				if err := taker.Take(loop, deadline); err != nil {
					t.Fatal(err)
				}
				next := r.newCaller(loop, taker, r.github, 1000)
				if held := call(t, next, path); held == nil || held.Sent {
					t.Fatalf("the taker did not charge the recent unwritten calls: %v", held)
				}
				// Even at the end of the inferred window the latest possible calls still count.
				r.clock.Set(deadline.Add(reads.Window - time.Second))
				if held := call(t, next, path); held == nil || held.Sent {
					t.Fatalf("the inferred calls expired before the deadline's window: %v", held)
				}
				if got := len(r.github.Received()); got != 2*bound {
					t.Fatalf("GitHub received %d calls while the taker should be held, want %d", got, 2*bound)
				}
				r.clock.Set(deadline.Add(reads.Window))
				if held := call(t, next, path); held != nil {
					t.Fatalf("the taker remained held after its inferred calls expired: %v", held)
				}
				requireWithinTheHalf(t, r.github)
			})
		}
	}
}

func TestTheEightyPercentStopSurvivesRestartAndHoldsTheOtherLoop(t *testing.T) {
	t.Parallel()
	for _, observing := range []reads.Loop{reads.LoopReads, reads.LoopReconcile} {
		t.Run(string(observing), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1000)
			reset := r.clock.Now().Add(10 * time.Minute)
			r.github.SetPull(rigOwner, "widgets", 1, "open", rigHead("widgets", 1).SHA)
			r.github.SetRate(budgetHeaders(100, 80, reset))
			first := r.newCaller(observing, r.budget, r.github, 1000)
			client, _, err := first.Client(rigOwner, "widgets")
			if err != nil {
				t.Fatal(err)
			}
			answer, err := client.Get(r.ctx, github.Template(readsPath), rigOwner, readsPath)
			var body struct {
				Number int `json:"number"`
			}
			if err != nil || answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &body) != nil || body.Number != 1 {
				t.Fatalf("the successful answer that first showed 80%% was discarded: status %d, body %s, error %v", answer.Status, answer.Body, err)
			}
			// No counts write or orderly Release: the stop must already be in shared state.
			var restarted *reads.Caller
			for _, loop := range []reads.Loop{reads.LoopReads, reads.LoopReconcile} {
				for _, budget := range []*reads.Budget{r.budget, r.newBudget()} {
					if err := budget.Take(loop, time.Time{}); err != nil {
						t.Fatal(err)
					}
					caller := r.newCaller(loop, budget, r.github, 1000)
					if held := call(t, caller, readsPath); held == nil || held.Sent || !held.Until.Equal(reset) {
						t.Fatalf("%s did not share the 80%% stop until %s: %v", loop, reset, held)
					}
					restarted = caller
				}
			}
			r.clock.Set(reset.Add(-time.Second))
			if held := call(t, restarted, readsPath); held == nil || held.Sent {
				t.Fatalf("the restarted caller escaped just before reset: %v", held)
			}
			if got := len(r.github.Received()); got != 1 {
				t.Fatalf("GitHub received %d calls before reset, want the successful first answer alone", got)
			}
			r.clock.Set(reset)
			r.github.SetRate(budgetHeaders(100, 0, reset.Add(time.Hour)))
			if held := call(t, restarted, readsPath); held != nil {
				t.Fatalf("the restarted caller was still held at reset: %v", held)
			}
			if got := len(r.github.Received()); got != 2 {
				t.Fatalf("GitHub received %d calls after reset, want two", got)
			}
		})
	}
}

func TestTheNewestLimitWinsOverOlderHigherSnapshots(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		for _, takeover := range []bool{false, true} {
			t.Run(fmt.Sprintf("legacy=%t/takeover=%t", legacy, takeover), func(t *testing.T) {
				t.Parallel()
				r := newRig(t, 1000)
				stale := r.newBudget()
				if err := stale.Take(reads.LoopReconcile, time.Time{}); err != nil {
					t.Fatal(err)
				}
				r.github.SetRate(budgetHeaders(1000, 0, r.clock.Now().Add(time.Hour)))
				if held := call(t, r.newCaller(reads.LoopReconcile, stale, r.github, 1000), reconcilePath); held != nil {
					t.Fatal(held)
				}
				keepOnce(stale, reads.LoopReconcile)
				r.clock.Advance(time.Second)
				current := r.newBudget()
				if err := current.Take(reads.LoopReads, time.Time{}); err != nil {
					t.Fatal(err)
				}
				r.github.SetRate(limitOf100(r.clock.Now))
				caller := r.newCaller(reads.LoopReads, current, r.github, 1000)
				if held := call(t, caller, readsPath); held != nil {
					t.Fatal(held)
				}
				keepOnce(current, reads.LoopReads)
				r.clock.Advance(time.Second)
				// The old observation is rewritten after the fresh lower answer.
				keepOnce(stale, reads.LoopReconcile)
				if legacy {
					entry, err := r.state.Get(reads.CallsKey(rigInstallation, reads.LoopReconcile))
					if err != nil {
						t.Fatal(err)
					}
					var value map[string]any
					if err := json.Unmarshal(entry.Value(), &value); err != nil {
						t.Fatal(err)
					}
					delete(value, "limit_at")
					delete(value, "limit_before")
					data, err := json.Marshal(value)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := r.state.Put(reads.CallsKey(rigInstallation, reads.LoopReconcile), data); err != nil {
						t.Fatal(err)
					}
				}
				heldAny := false
				for range 60 {
					keepOnce(current, reads.LoopReads)
					if takeover {
						current = r.newBudget()
						if err := current.Take(reads.LoopReads, r.clock.Now()); err != nil {
							t.Fatal(err)
						}
						caller = r.newCaller(reads.LoopReads, current, r.github, 1000)
					}
					heldAny = call(t, caller, readsPath) != nil || heldAny
				}
				if got := len(r.github.Received()); !heldAny || got != 50 {
					t.Fatalf("the old higher snapshot allowed %d calls (any held: %t), want the half of 50", got, heldAny)
				}
				requireWithinTheHalf(t, r.github)
			})
		}
	}
}

// budgetHeaders supplies ordinary GitHub rate headers without reporting a server rate limit.
func budgetHeaders(limit, used int, reset time.Time) func() http.Header {
	return func() http.Header {
		header := http.Header{}
		header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
		header.Set("X-RateLimit-Used", strconv.Itoa(used))
		header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-used))
		header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		return header
	}
}

// delayedBudgetGets delays answers from the real KV bucket, not replacement data. Only the first
// remaining reads of key are held, so subsequent admission retries read NATS normally.
type delayedBudgetGets struct {
	nats.KeyValue
	ctx       context.Context
	key       string
	mu        sync.Mutex
	remaining int
	entered   chan struct{}
	release   <-chan struct{}
}

func (kv *delayedBudgetGets) Get(key string) (nats.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	kv.mu.Lock()
	hold := key == kv.key && kv.remaining > 0
	if hold {
		kv.remaining--
	}
	kv.mu.Unlock()
	if hold {
		kv.entered <- struct{}{}
		select {
		case <-kv.release:
		case <-kv.ctx.Done():
			return nil, kv.ctx.Err()
		}
	}
	return entry, err
}

func budgetCallAsync(t *testing.T, caller *reads.Caller, path string) <-chan error {
	t.Helper()
	client, _, err := caller.Client(rigOwner, "widgets")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := client.Get(ctx, github.Template(path), rigOwner, path)
		result <- err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the asynchronous budget call to end", done)
	})
	return result
}

func TestDelayedBudgetReadsDoNotBunchOutboundRequests(t *testing.T) {
	t.Parallel()
	for _, loop := range []reads.Loop{reads.LoopReads, reads.LoopReconcile} {
		t.Run(string(loop), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 0)
			total := 2 * loop.Rate()
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			delayed := &delayedBudgetGets{KeyValue: r.state.Legacy(), ctx: t.Context(), key: reads.BackoffKey(rigInstallation),
				remaining: total, entered: make(chan struct{}, total), release: gate}
			state := bus.NewKeyValue(delayed, r.state.WatchHandle(), r.state.Streams())
			budget, err := reads.NewBudget(reads.BudgetConfig{State: state, Installations: rigInstallations, Clock: r.clock, Logger: r.slogger()})
			if err != nil {
				t.Fatal(err)
			}
			caller := r.newCaller(loop, budget, r.github, 0)
			var results []<-chan error
			for range total {
				results = append(results, budgetCallAsync(t, caller, readsPath))
			}
			for range loop.Rate() {
				testwait.Receive(t, "the first second's budget reads to block", delayed.entered)
			}
			// These reads are held by the test, not by a timer, so time can move while they wait.
			r.clock.Advance(time.Second)
			for range loop.Rate() {
				testwait.Receive(t, "the second second's budget reads to block", delayed.entered)
			}
			release()
			testwait.Until(t, "each delayed call to reach GitHub or wait for its final pace", func() (int, bool) {
				settled := len(r.github.Received()) + len(r.clock.Armed())
				return settled, settled >= total
			})
			if got := len(r.github.Received()); got != loop.Rate() {
				t.Fatalf("GitHub received %d requests together after the delayed KV answers, want %d", got, loop.Rate())
			}
			r.clock.Advance(time.Second)
			for _, result := range results {
				if err := testwait.Receive(t, "the delayed budget call to finish", result); err != nil {
					t.Fatal(err)
				}
			}
			received := r.github.Received()
			if len(received) != total {
				t.Fatalf("GitHub received %d requests, want %d", len(received), total)
			}
			for _, start := range received {
				within := r.github.CountWhere(func(request proctest.Received) bool {
					return !request.At.Before(start.At) && request.At.Sub(start.At) < time.Second
				})
				if within > loop.Rate() {
					t.Fatalf("GitHub received %d requests within a second from %s, want at most %d", within, start.At, loop.Rate())
				}
			}
		})
	}
}

func TestAPacedCallRechecksTheStopBeforeItStarts(t *testing.T) {
	t.Parallel()
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprintf("other_process=%t", remote), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1000)
			r.github.SetRate(limitOf100(r.clock.Now))
			caller := r.newCaller(reads.LoopReads, r.budget, r.github, 1)
			if held := call(t, caller, readsPath); held != nil {
				t.Fatal(held)
			}
			queued := budgetCallAsync(t, caller, readsPath)
			next := r.clock.Now().Add(time.Second)
			r.clock.AwaitArmedAt(t, "the next call to wait for a pace slot", next)
			reset := r.clock.Now().Add(10 * time.Minute)
			r.github.SetRate(budgetHeaders(100, 80, reset))
			observer := r.budget
			if remote {
				observer = r.newBudget()
			}
			if held := call(t, r.newCaller(reads.LoopReconcile, observer, r.github, 1000), reconcilePath); held != nil {
				t.Fatalf("the successful answer that observed the stop was discarded: %v", held)
			}
			r.clock.Set(next)
			err := testwait.Receive(t, "the queued call to recheck the stop", queued)
			if held, ok := reads.Held(err); !ok || held.Sent || !held.Until.Equal(reset) {
				t.Fatalf("the queued call escaped the newly observed stop: %v", err)
			}
			if got := len(r.github.Received()); got != 2 {
				t.Fatalf("GitHub received %d calls, want only the two before the stop", got)
			}
			r.clock.Set(reset)
			r.github.SetRate(limitOf100(r.clock.Now))
			if held := call(t, caller, readsPath); held != nil {
				t.Fatalf("a call at reset was held: %v", held)
			}
		})
	}
}

func TestAPacedCallCountsInItsAdmissionMinute(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1000)
	r.github.SetRate(limitOf100(r.clock.Now))
	if err := r.budget.Take(reads.LoopReads, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Minute - 500*time.Millisecond)
	paced := r.newCaller(reads.LoopReads, r.budget, r.github, 1)
	if held := call(t, paced, readsPath); held != nil {
		t.Fatal(held)
	}
	queued := budgetCallAsync(t, paced, readsPath)
	next := r.clock.Now().Add(time.Second)
	r.clock.AwaitArmedAt(t, "the call to cross a minute while waiting for its pace", next)
	r.clock.Set(next)
	if err := testwait.Receive(t, "the call admitted in the next minute", queued); err != nil {
		t.Fatal(err)
	}
	caller := r.newCaller(reads.LoopReads, r.budget, r.github, 1000)
	for range 48 {
		if held := call(t, caller, readsPath); held != nil {
			t.Fatalf("a call within the half was held: %v", held)
		}
	}
	r.clock.Set(harnessStart.Add(reads.Window + time.Minute + 250*time.Millisecond))
	if held := call(t, caller, readsPath); held != nil {
		t.Fatalf("the single call freed by the expired first minute was held: %v", held)
	}
	if held := call(t, caller, readsPath); held == nil || held.Sent {
		t.Fatalf("the paced call was charged in the earlier minute, allowing an extra call: %v", held)
	}
	if got := len(r.github.Received()); got != 51 {
		t.Fatalf("GitHub received %d calls across the two windows, want 51", got)
	}
	requireWithinTheHalf(t, r.github)
}

// A genuinely newer snapshot can raise or lower the limit. Missing headers on subsequent
// responses leave the snapshot as the source of the limit being exercised.
func TestTheBudgetOrdersSnapshotLimitsByObservation(t *testing.T) {
	t.Parallel()
	for _, newer := range []int{100, 1000} {
		t.Run(strconv.Itoa(newer), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1000)
			older := 100
			if newer == older {
				older = 1000
			}
			if err := r.budget.Take(reads.LoopReads, time.Time{}); err != nil {
				t.Fatal(err)
			}
			r.github.SetRate(budgetHeaders(older, 0, r.clock.Now().Add(time.Hour)))
			caller := r.newCaller(reads.LoopReads, r.budget, r.github, 1000)
			if held := call(t, caller, readsPath); held != nil {
				t.Fatal(held)
			}
			r.clock.Advance(time.Second)
			other := r.newBudget()
			if err := other.Take(reads.LoopReconcile, time.Time{}); err != nil {
				t.Fatal(err)
			}
			r.github.SetRate(budgetHeaders(newer, 0, r.clock.Now().Add(time.Hour)))
			if held := call(t, r.newCaller(reads.LoopReconcile, other, r.github, 1000), reconcilePath); held != nil {
				t.Fatal(held)
			}
			keepOnce(other, reads.LoopReconcile)
			keepOnce(r.budget, reads.LoopReads)
			r.github.SetRate(nil)
			heldAny := false
			for range 60 {
				heldAny = call(t, caller, readsPath) != nil || heldAny
			}
			want := 62
			if newer == 100 {
				want = 50
			}
			if got := len(r.github.Received()); got != want || heldAny != (newer == 100) {
				t.Fatalf("newest snapshot limit %d allowed %d calls (any held: %t), want %d", newer, got, heldAny, want)
			}
			if newer == 100 {
				requireWithinTheHalf(t, r.github)
			}
		})
	}
}

// A holder that has only a legacy limit must preserve its bound and its uncertain age when it
// writes a snapshot for its successor, even when subsequent answers supply no rate headers.
func TestLegacyBudgetLimitsSurviveSnapshotRewrites(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1000)
	data, err := json.Marshal(map[string]any{
		"written_at": r.clock.Now(), "limit": 100, "minutes": map[string]float64{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.state.Put(reads.CallsKey(rigInstallation, reads.LoopReads), data); err != nil {
		t.Fatal(err)
	}
	current := r.newBudget()
	if err := current.Take(reads.LoopReads, time.Time{}); err != nil {
		t.Fatal(err)
	}
	for range 60 {
		keepOnce(current, reads.LoopReads)
		r.clock.Advance(time.Second)
		current = r.newBudget()
		if err := current.Take(reads.LoopReads, r.clock.Now().Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
		call(t, r.newCaller(reads.LoopReads, current, r.github, 1000), readsPath)
	}
	if got := len(r.github.Received()); got != 50 {
		t.Fatalf("successors of a legacy snapshot sent %d calls, want its half of 50", got)
	}
	requireWithinTheHalf(t, r.github)
	entry, err := r.state.Get(reads.CallsKey(rigInstallation, reads.LoopReads))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		WrittenAt   time.Time `json:"written_at"`
		LimitAt     time.Time `json:"limit_at"`
		LimitBefore time.Time `json:"limit_before"`
	}
	if err := json.Unmarshal(entry.Value(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if !snapshot.LimitAt.IsZero() || !snapshot.LimitBefore.Equal(harnessStart) || !snapshot.WrittenAt.After(harnessStart) {
		t.Fatalf("a snapshot rewrite invented a new GitHub observation: %+v", snapshot)
	}
}
