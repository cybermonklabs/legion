package cireconcile

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (h *harness) passWhoseLeaseASuccessorTakes(path string, successor func(ctx context.Context), then func()) {
	h.t.Helper()
	leases := storetest.Leases(h.t, h.pool)
	asked, answer, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(answer) })
	h.github.onRequest(path, func() {
		close(asked)
		<-answer
	})
	go func() {
		defer close(ended)
		duty.ExclusiveFenced(h.ctx, nil, leases, Lease, time.Time{}, 0, h.reconciler.Pass)
	}()
	defer func() {
		letGo()
		testwait.Receive(h.t, "the end of the pass that lost its lease", ended)
	}()
	testwait.Receive(h.t, "the pass's request for "+path, asked)
	dutytest.LoseLease(h.t, h.pool, Lease)
	if !duty.ExclusiveFenced(h.ctx, nil, storetest.Leases(h.t, h.pool), Lease, time.Time{}, 0, successor) {
		h.t.Fatal("no other process took the lease that the pass lost")
	}
	then()
}

func TestOneProcessServesEachPeriod(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	other := h.replica()
	leases := storetest.Leases(t, h.pool)

	due := harnessStart
	for i, period := range []struct {
		name   string
		due    time.Time
		first  *Reconciler
		second *Reconciler
	}{
		{name: "the first period", due: due, first: h.reconciler, second: other},
		{name: "the period after it", due: due.Add(Interval), first: other, second: h.reconciler},
	} {
		pull := head(int64(31 + i))
		h.listHeads(pull)
		h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(int64(100+i), "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
		before := h.github.count()
		if ran := duty.Exclusive(h.ctx, nil, leases, Lease, period.due, Interval, period.first.Pass); !ran {
			t.Fatalf("%s: the process that took the lease ran no pass", period.name)
		}
		served := h.github.count()
		if served == before {
			t.Fatalf("%s: the process that served it sent GitHub nothing", period.name)
		}
		if ran := duty.Exclusive(h.ctx, nil, leases, Lease, period.due, Interval, period.second.Pass); ran {
			t.Fatalf("%s: both processes ran a pass", period.name)
		}
		if sent := h.github.count(); sent != served {
			t.Fatalf("%s: the process whose pass was refused sent GitHub %d requests", period.name, sent-served)
		}
	}
}

func TestARecordedLimitStopsEveryProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window bool
	}{
		{"a refusal that names no window", false},
		{"a refusal that names its window", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			other := h.replica()
			if row.window {
				h.github.countable, h.github.used = true, 1
				for _, reconciler := range []*Reconciler{h.reconciler, other} {
					reconciler.GitHub = h.github.client(reconciler.Limits, githubapp.WithRateCounter(githubrate.NewCounterWithClock(h.github.clock.Now)))
				}
			}
			for i, reconciler := range []*Reconciler{h.reconciler, other} {
				pull := head(int64(41 + i))
				h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(int64(200+i), "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
				h.listHeads(pull)
				reconciler.Pass(h.ctx)
			}

			limited := head(43)
			h.listHeads(limited)
			h.github.setCheckRuns(gitHubRepository, limited.sha, atHead(gitHubRepository, limited.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
			h.github.rateLimitNext(runsOf(limited))

			h.pass()

			installation := githubapp.InstallationScope(h.github.installationID())
			held, unheld := installation, githubapp.WindowScope(installation, githubrate.Core, h.github.coreReset())
			if row.window {
				held, unheld = unheld, installation
			}
			limit, found, err := h.reconciler.Limits.Get(h.ctx, held)
			if err != nil {
				t.Fatalf("read the shared GitHub rate limits: %v", err)
			}
			if !found {
				t.Fatalf("github_rate_limits holds no limit under %s", held)
			}
			if limit.Wait <= 0 {
				t.Fatalf("the limit under %s has %s left, want one still in force", held, limit.Wait)
			}
			if _, found, err := h.reconciler.Limits.Get(h.ctx, unheld); err != nil || found {
				t.Fatalf("github_rate_limits holds a limit under %s too (%t, %v), want the refusal's alone under %s", unheld, found, err, held)
			}
			if read := h.ciReadSHA(gitHubRepository, limited.number); read != "" {
				t.Fatalf("the head the limit stopped the read of is stamped read at %s, want it unread for a later pass", read)
			}

			h.github.forgetRequests()

			h.pass()
			other.Pass(h.ctx)

			if sent := h.github.count(); sent != 0 {
				t.Fatalf("the two processes sent GitHub %d requests under a limit in force: %+v", sent, h.github.received())
			}
		})
	}
}

func TestTheStopIsInThePassLine(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"),
	)
	h.github.rateLimitNext(checkRunsPath)

	h.pass()

	lines := h.lines("ci reconcile pass")
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d pass lines, want exactly one:\n%s", len(lines), h.logs.String())
	}
	line := lines[0]
	if line["rate_limited"] != true {
		t.Fatalf("the pass line reports rate_limited = %v, want true: %v", line["rate_limited"], line)
	}
	scope := githubapp.InstallationScope(h.github.installationID())
	if line["rate_limit_scope"] != scope {
		t.Fatalf("the pass line names scope %v, want %s, the installation the head's read was budgeted under: %v",
			line["rate_limit_scope"], scope, line)
	}
	text, ok := line["rate_limit_until"].(string)
	if !ok {
		t.Fatalf("the pass line says when the limit ends: %v", line)
	}
	until, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatalf("the pass line's rate_limit_until is not RFC3339: %v", err)
	}
	if held := ratelimittest.RecordedWait(t, &store.Store{Pool: h.pool}, scope); held != 90*time.Second {
		t.Fatalf("the ledger holds a limit of %s under %s, want the stand-in's 90 s", held, scope)
	}
	at := h.ciClock.Now()
	if want := at.Add(90 * time.Second); !until.Equal(want) {
		t.Fatalf("the pass line says the limit ends at %s, %s after the pass's clock, want %s, the stand-in's 90 s after it",
			text, until.Sub(at), want.UTC().Format(time.RFC3339))
	}
}
