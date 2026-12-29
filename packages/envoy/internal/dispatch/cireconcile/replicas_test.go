package cireconcile

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func TestReconcileDoesNotSpendItsPeriodOnAnotherScheduleRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	fault := &beforePassScheduleFault{calls: h.github.count}
	h.reconciler.Pool = storetest.TracedStore(t, &store.Store{Pool: h.pool}, fault).Pool
	leases := storetest.Leases(t, h.pool)
	period := time.Now()

	h.reconciler.runScheduled(h.ctx, leases)

	if count := h.github.countPath(checkRunsPath); count != 1 {
		served, err := duty.PeriodServed(h.ctx, h.pool, Lease, period, h.reconciler.period())
		t.Fatalf("the leased attempt read %d heads, want one (injected a second schedule failure: %t, period served: %t, probe error: %v)", count, fault.injected, served, err)
	}
}

type beforePassScheduleFault struct {
	calls    func() int
	reads    int
	injected bool
}

func (f *beforePassScheduleFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == readSchedule {
		f.reads++
		if f.reads == 2 && f.calls() == 0 {
			f.injected = true
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			return ctx
		}
	}
	return ctx
}

func (*beforePassScheduleFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestReconcileReplicaHonorsAnEarlierHoldersReadBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.reconciler.now = time.Now
	h.listHead()
	h.github.failNext(checkRunsPath)
	other := h.replica()
	other.now = time.Now
	leases := storetest.Leases(t, h.pool)
	boundary := time.Now().Truncate(Interval)

	if !duty.ExclusiveFenced(h.ctx, nil, leases, Lease, boundary, Interval, h.reconciler.Pass) {
		t.Fatal("the first process did not take the reconcile lease")
	}
	if count := h.github.countPath(checkRunsPath); count != 1 {
		t.Fatalf("the first process made %d check-runs requests, want one failed request", count)
	}
	work, err := other.schedule(h.ctx)
	if err != nil || !work.pending || work.ready() {
		t.Errorf("the successor sees schedule %+v (%v), want work waiting for the failed head's retry deadline", work, err)
	}
	if !duty.ExclusiveFenced(h.ctx, nil, leases, Lease, boundary.Add(Interval), Interval, other.Pass) {
		t.Fatal("the other process did not take the reconcile lease in the next period")
	}
	if count := h.github.countPath(checkRunsPath); count != 1 {
		t.Fatalf("two holders made %d check-runs requests inside one head's retry wait, want one", count)
	}
}

func TestARecordedLimitStopsEveryProcess(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	other := h.replica()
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

	scope := githubapp.InstallationScope(h.github.installationID())
	limit, found, err := h.reconciler.Limits.Get(h.ctx, scope)
	if err != nil {
		t.Fatalf("read the shared GitHub rate limits: %v", err)
	}
	if !found {
		t.Fatalf("github_rate_limits holds no limit under %s", scope)
	}
	if limit.Wait <= 0 {
		t.Fatalf("the limit under %s has %s left, want one still in force", scope, limit.Wait)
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
