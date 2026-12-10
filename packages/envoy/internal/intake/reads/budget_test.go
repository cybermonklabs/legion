//go:build unix

package reads_test

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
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
