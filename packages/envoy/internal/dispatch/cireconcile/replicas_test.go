package cireconcile

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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
	h.reconciler.retryNow = nil
	h.listHead()
	h.github.failNext(checkRunsPath)
	other := h.replica()
	other.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	other.retryNow = nil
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

func TestReconcileReopenResetsSharedReadBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.reconciler.now = time.Now
	h.reconciler.retryNow = nil
	h.listHead()
	h.exec(`update pull_request_heads set
		ci_reconcile_retry_at = now() + interval '1 hour',
		ci_reconcile_read_failures = 1, ci_reconcile_workflow_failures = 1
		where repo = $1 and number = 7`, gitHubRepository)
	work, err := h.reconciler.schedule(h.ctx)
	if err != nil || !work.pending || work.ready() {
		t.Fatalf("before reopening, the head is not waiting on its retry deadline: %+v, %v", work, err)
	}
	var before int64
	if err := h.pool.QueryRow(h.ctx, `select ci_head_version from pull_request_heads where repo = $1 and number = 7`,
		gitHubRepository).Scan(&before); err != nil {
		t.Fatal(err)
	}
	h.exec(`update pull_request_heads set opened_at = coalesce(opened_at, now()) + interval '1 second'
		where repo = $1 and number = 7`, gitHubRepository)
	var after int64
	var failures, workflows int
	if err := h.pool.QueryRow(h.ctx, `select ci_head_version, ci_reconcile_read_failures, ci_reconcile_workflow_failures
		from pull_request_heads where repo = $1 and number = 7`, gitHubRepository).Scan(&after, &failures, &workflows); err != nil {
		t.Fatal(err)
	}
	if after != before+1 {
		t.Fatalf("reopening at the same SHA changed head version from %d to %d, want one increment", before, after)
	}
	work, err = h.reconciler.schedule(h.ctx)
	if err != nil || !work.ready() || failures != 0 || workflows != 0 {
		t.Fatalf("the reopened head inherited its previous version's retry: schedule %+v, read failures %d, workflow failures %d, error %v",
			work, failures, workflows, err)
	}
}

func TestReconcileDoesNotDeferStartupRollupsPastAnEmptyPass(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		name string
		run  func(*harness)
	}{
		{name: "scheduled startup", run: func(h *harness) {
			ticks := clock.NewTicker(clocktest.New(time.Now()), Interval, true)
			h.reconciler.runStartup(h.ctx, storetest.Leases(h.t, h.pool), ticks)
		}},
		{name: "leased pass", run: func(h *harness) { h.pass() }},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			first.run(h)
			if got := h.github.count(); got != 0 {
				t.Fatalf("empty first pass sent %d GitHub requests, want none", got)
			}
			left, right := head(101), head(102)
			h.listHeads(left, right)
			for _, pull := range []fakePull{left, right} {
				h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha,
					checkRun(pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
			}
			h.pass()
			if got := h.github.countPath(graphQLPath); got != 0 {
				t.Errorf("the first nonempty pass after an empty start sent %d startup rollup queries, want none", got)
			}
			for _, pull := range []fakePull{left, right} {
				if got := h.github.countPath(runsOf(pull)); got != 1 {
					t.Errorf("the owed head of #%d got %d check-run reads, want one", pull.number, got)
				}
			}
		})
	}
}

func TestReconcileStartupRepairsAHeadThatBecomesEligibleBeforeFirstTick(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	h.restart()
	carried := head(301)
	h.staleHead(carried, h.databaseTime(9*time.Minute), h.marked(h.runningRecord()))
	leases := storetest.Leases(t, h.pool)
	wall := clocktest.New(time.Now())
	ticks := clock.NewTicker(wall, Interval, false)
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.reconciler.runStartup(ctx, leases, ticks)
	}()
	t.Cleanup(func() {
		testwait.ReceiveInCleanup(t, "the startup pass to stop", done)
	})
	h.exec(`update pull_request_heads set event_at = now() - interval '14 minutes'
		where repo = $1 and number = $2`, gitHubRepository, carried.number)

	wall.Advance(Interval)
	testwait.Receive(t, "the first startup pass to finish", done)
	if got := h.github.countPath(graphQLPath); got != 1 {
		t.Errorf("the first eligible startup pass sent %d rollup queries, want one", got)
	}
	if got := h.github.countPath(runsOf(carried)); got != 1 {
		t.Errorf("the first eligible startup pass sent %d check-run reads, want one", got)
	}
	wantRunCompleted(t, h.stateAt(gitHubRepository, carried.number, carried.sha), "after the startup pass")
}

func TestReconcileReopenIgnoresUnpublishedRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.reconciler.now = time.Now
	h.reconciler.retryNow = nil
	h.listHead()
	r := h.reconciler
	unread := func() []unreadHead {
		t.Helper()
		heads, err := r.unreadHeads(h.ctx, UnreadGrace, 2, r.waitingHeads(r.clock(), false))
		if err != nil {
			t.Fatal(err)
		}
		return heads
	}
	original := unread()
	if len(original) != 1 {
		t.Fatalf("before failing the retry writes, got %d unread heads, want one", len(original))
	}
	refused, cancel := context.WithCancel(h.ctx)
	cancel()
	for _, want := range []time.Duration{10 * time.Minute, 20 * time.Minute} {
		if got := r.holdHeadAfterFailure(refused, original[0], true); got != want {
			t.Fatalf("retry after a refused write = %s, want %s", got, want)
		}
	}
	if heads := unread(); len(heads) != 0 {
		t.Fatalf("local wait did not hold its own version, got %d unread heads", len(heads))
	}
	h.exec(`update pull_request_heads set opened_at = coalesce(opened_at, now()) + interval '1 second'
		where repo = $1 and number = 7`, gitHubRepository)
	work, err := r.schedule(h.ctx)
	if err != nil || !work.ready() {
		t.Errorf("reopened head is held by its previous version's local wait: %+v, %v", work, err)
	}
	heads := unread()
	if len(heads) != 1 || heads[0].headVersion.Int64 != original[0].headVersion.Int64+1 {
		t.Errorf("local wait excluded the reopened version: %+v", heads)
		heads, err = r.unreadHeads(h.ctx, UnreadGrace, 2, pendingHeads{})
		if err != nil || len(heads) != 1 {
			t.Fatalf("read the reopened version without the prior version's wait: %+v, %v", heads, err)
		}
	}
	if got := r.holdHeadAfterFailure(h.ctx, heads[0], true); got != 10*time.Minute {
		t.Errorf("first retry of the reopened version = %s, want 10 minutes", got)
	}
	var workflows int
	if err := h.pool.QueryRow(h.ctx, `select ci_reconcile_workflow_failures
		from pull_request_heads where repo = $1 and number = 7`, gitHubRepository).Scan(&workflows); err != nil || workflows != 1 {
		t.Fatalf("published workflow failures = %d, %v, want one", workflows, err)
	}
}

func TestReconcileProcessesRecordExpiryWhileGitHubRetryWaits(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.reconciler.now = time.Now
	h.reconciler.retryNow = nil
	h.listHead()
	h.exec(`update pull_request_heads set
		ci_read_sha = head_sha, ci_read_version = ci_head_version, ci_record_expires_at = now() - interval '1 second',
		ci_reconcile_retry_at = now() + interval '1 hour', ci_reconcile_read_failures = 1
		where repo = $1 and number = 7`, gitHubRepository)
	work, err := h.reconciler.schedule(h.ctx)
	if err != nil || !work.ready() {
		t.Errorf("the expired CI record is hidden by GitHub's retry deadline: schedule %+v, error %v", work, err)
	}
	before := h.github.count()
	h.pass()
	if got := h.ciRow(gitHubRepository, 7); got.read != "" || got.expires.InfinityModifier != pgtype.NegativeInfinity {
		t.Errorf("expiry left the missing record stamped or still due: %+v", got)
	}
	if got := h.github.count(); got != before {
		t.Errorf("the expiry pass made %d GitHub requests while the retry was held", got-before)
	}
	work, err = h.reconciler.schedule(h.ctx)
	if err != nil || !work.pending || work.ready() {
		t.Errorf("after marking expiry, the head does not wait for its GitHub retry: schedule %+v, error %v", work, err)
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
