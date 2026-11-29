package docs

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// excerptLeases is the pool a reconciliation pass takes its lease on, the one cmd/dispatch gives
// the loop.
func excerptLeases(t *testing.T, database *store.Store) *pgxpool.Pool {
	t.Helper()
	return storetest.Leases(t, database.Pool)
}

// countExcerptLeaseLines counts the lease lines of logged carrying message for lease.
func countExcerptLeaseLines(logged, message, lease string) int {
	count := 0
	for line := range strings.Lines(logged) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, "lease="+lease) {
			count++
		}
	}
	return count
}

// requireHeldLeaseRetries checks that a woken loop on fake which finds lease held elsewhere tries
// it again twice, each retry armed between gap and gap plus a tenth and after one more skip line
// is written, and moves fake to the first retry. It returns the second retry's moment, which fake
// has not reached.
func requireHeldLeaseRetries(t *testing.T, fake *clocktest.Fake, logs *storetest.LockedLog, lease string, gap time.Duration) time.Time {
	t.Helper()
	var retry time.Time
	for skipped := 1; skipped <= 2; skipped++ {
		armed := fake.AwaitArmed(t, "the "+lease+" loop's retry timer after it found the lease held", 1)
		if len(armed) != 1 {
			t.Fatalf("the %s loop armed %v after it found the lease held; want one retry timer", lease, armed)
		}
		retry = armed[0]
		if wait := retry.Sub(fake.Now()); wait < gap || wait > gap+gap/10 {
			t.Fatalf("the %s loop's retry %d waits %v; want its gap %v plus up to a tenth", lease, skipped, wait, gap)
		}
		// The loop arms the retry after the attempt returns and writes its skip line.
		if got := countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass skipped", lease); got != skipped {
			t.Fatalf("the %s loop found the lease held %d times; want %d once its retry is armed", lease, got, skipped)
		}
		if skipped == 1 {
			fake.Set(retry)
		}
	}
	return retry
}

// excerptLeasePassBackend identifies the backend that runs the first runner's marking statement.
type excerptLeasePassBackend struct {
	once sync.Once
	pid  chan uint32
}

func (p *excerptLeasePassBackend) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "update refs r set excerpt_version = null") {
		p.once.Do(func() { p.pid <- conn.PgConn().PID() })
	}
	return ctx
}

func (*excerptLeasePassBackend) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func newExcerptLeaseRunner(t *testing.T, database *store.Store, fake *clocktest.Fake, logger *slog.Logger) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock, deps.Logger = time.Hour, fake, logger
	service := New(deps)
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
	return service
}

func runExcerptLeaseLoop(t *testing.T, service *Service, leases *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunReferenceExcerptReconciliation(ctx, leases, nil)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the excerpt reconciliation to return once its context ended", done)
	})
}

// Two envoy-dispatch processes reconcile one database's reference excerpts, each through
// RunReferenceExcerptReconciliation itself and each on a pool of its own (storetest.SecondProcess,
// as a second process has): one takes the reference-excerpts lease and runs its pass, and the
// other finds it held and does not run the same pass beside it. The first pass is held inside its
// own first statement by a lock this test takes on refs, which is the moment the lease is about -
// both processes' loops woken at once. The second keeps trying, and once the first pass is done
// it runs a pass of its own: the first may have read before whatever woke the second, so a woken
// loop never gives its pass up to another process's.
func TestTwoExcerptReconciliationRunnersNeverPassAtOnceAndBothPass(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	firstLeases, secondLeases := excerptLeases(t, database), excerptLeases(t, second)
	document := createProjectDocument(t, database, "# Document\n\nSee dispatch://CORE-1 here.\n")
	if _, err := database.Pool.Exec(ctx,
		`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-1')`, document); err != nil {
		t.Fatalf("index the document's mention: %v", err)
	}
	logs, logger := testLogger(slog.LevelInfo)
	boot := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	firstClock, secondClock := clocktest.New(boot), clocktest.New(boot)
	started := &excerptLeasePassBackend{pid: make(chan uint32, 1)}
	first := newExcerptLeaseRunner(t, storetest.TracedStore(t, database, started), firstClock, logger)
	other := newExcerptLeaseRunner(t, second, secondClock, logger)
	firstPassed := make(chan struct{})
	reportFirstPass := sync.OnceFunc(func() { close(firstPassed) })
	first.excerptWaiting = func(at time.Time, ok bool) {
		if !ok || !at.IsZero() { // The boot attempt is reported as an armed zero-time timer.
			reportFirstPass()
		}
	}

	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction holding refs: %v", err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, `lock table refs in exclusive mode`); err != nil {
		t.Fatalf("hold refs: %v", err)
	}

	runExcerptLeaseLoop(t, first, firstLeases)
	pid := testwait.Receive(t, "the first runner's marking statement to identify its backend", started.pid)
	if _, early := storetest.WaitForQueuedBehind(t, gate, pid, firstPassed); early {
		t.Fatalf("the first runner finished its attempt before backend %d queued behind the refs gate", pid)
	}
	runExcerptLeaseLoop(t, other, secondLeases)
	// The second runner's boot attempt and first retry both find the lease held.
	retry := requireHeldLeaseRetries(t, secondClock, logs, referenceExcerptLease, referenceExcerptSchedule.minGap)
	if ran := countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass ran", referenceExcerptLease); ran != 0 {
		t.Fatalf("%d passes ran while the first one was held inside its pass; want none:\n%s", ran, logs.Lines("lease="))
	}

	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release refs: %v", err)
	}
	// The first runner reports its next wait only after the pass returns the lease.
	testwait.Receive(t, "the first runner to finish its pass and return the lease", firstPassed)
	secondClock.Set(retry)
	testwait.Until(t, "both runners to run a pass of their own", func() (int, bool) {
		ran := countExcerptLeaseLines(logs.String(), "dispatch duty: leased pass ran", referenceExcerptLease)
		return ran, ran == 2
	})
	if isOwed(t, database, document) {
		t.Fatal("the document's mention is still owed after both passes")
	}
}
