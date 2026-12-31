package duty_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

var tickDue = time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

func leasesOf(t *testing.T, database *store.Store) *store.LeasePool {
	t.Helper()
	return storetest.Leases(t, database.Pool)
}

func TestTheLinesAboutATickNameItsDueAndItsPeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	var logs markedLog
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	const name, period = "search-term-stats", time.Hour
	due := time.Date(2026, 11, 7, 12, 37, 19, 0, time.UTC)

	if !duty.Exclusive(ctx, logger, leases, name, due, period, func(context.Context) {}) {
		t.Fatalf("the first tick did not run its pass:\n%s", logs.String())
	}
	ran := `msg="dispatch duty: leased pass ran" lease=` + name +
		` due=2026-11-07T12:37:19Z period=2026-11-07T12:00:00Z`
	if !strings.Contains(logs.String(), ran) {
		t.Errorf("the line a tick that ran wrote does not read %q:\n%s", ran, logs.String())
	}

	logs.Reset()
	if duty.Exclusive(ctx, logger, leases, name, due.Add(20*time.Minute), period, func(context.Context) {
		t.Error("a tick whose period another pass served ran a pass of its own")
	}) {
		t.Errorf("the tick whose period was served reported running:\n%s", logs.String())
	}
	skipped := `msg="dispatch duty: leased pass skipped" lease=` + name +
		` due=2026-11-07T12:57:19Z period=2026-11-07T12:00:00Z`
	if !strings.Contains(logs.String(), skipped) {
		t.Errorf("the line a tick that found its period served wrote does not read %q:\n%s", skipped, logs.String())
	}

	logs.Reset()
	if !duty.Exclusive(ctx, logger, leases, "delivery-consumer-delivery-jobs", time.Time{}, 0, func(context.Context) {}) {
		t.Fatalf("the periodless tick did not run its pass:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "due=") || strings.Contains(logs.String(), "period=") {
		t.Errorf("the line a periodless pass wrote names a due or a period:\n%s", logs.String())
	}
}

func TestExclusiveRefusesASecondCallerWhileTheFirstIsInsideItsPass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()

	inside, finish := make(chan struct{}), make(chan struct{})
	first := make(chan bool, 1)
	go func() {
		first <- duty.Exclusive(ctx, nil, leases, "compaction", time.Time{}, 0, func(context.Context) {
			close(inside)
			<-finish
		})
	}()
	defer func() {
		close(finish)
		if !testwait.Receive(t, "the first caller to report whether it ran its pass", first) {
			t.Error("the first caller did not take the lease")
		}
	}()
	testwait.Receive(t, "the first caller to enter its pass", inside)

	secondRan := false
	if duty.Exclusive(ctx, nil, leases, "compaction", time.Time{}, 0, func(context.Context) { secondRan = true }) {
		t.Error("the second caller took a lease the first holds")
	}
	if secondRan {
		t.Error("the second caller ran its pass while the first was inside its own")
	}
}

func TestExclusiveFreesTheLeaseWhenThePassReturns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()

	for pass := 1; pass <= 2; pass++ {
		ran := false
		if !duty.Exclusive(ctx, nil, leases, "compaction", time.Time{}, 0, func(context.Context) { ran = true }) || !ran {
			t.Fatalf("pass %d did not run under its own lease", pass)
		}
	}
}

func TestLeaseExitLetsThePoolCloseWhileTheCallbackStillHoldsItsLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	leases, otherLeases := leasesOf(t, database), leasesOf(t, other)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	const name, period = "exit-held-pass", time.Hour
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letPassReturn := sync.OnceFunc(func() { close(release) })
	var ran bool
	go func() {
		defer close(returned)
		ran = duty.Exclusive(ctx, nil, leases, name, tickDue, period, func(context.Context) {
			close(entered)
			<-release
		})
	}()
	defer func() {
		letPassReturn()
		testwait.Receive(t, "the leased pass to return", returned)
	}()
	testwait.Receive(t, "the leased callback to start", entered)

	stop()
	database.Pool.ArmLeaseExit(time.Now())
	testwait.Returns(t, "the pool to close while the callback is still held", database.Pool.Close)
	observer := testwait.Context(t)
	if held, err := duty.LeaseHeld(observer, other.Pool, name); err != nil || !held {
		t.Fatalf("lease held after the holder's pool closed = %t, %v; want true while the callback runs", held, err)
	}

	letPassReturn()
	testwait.Receive(t, "the cancelled pass to close its detached session", returned)
	if ran {
		t.Fatal("the cancelled pass reported that it served the period")
	}
	waitForRelease(t, other, name)
	if !duty.Exclusive(observer, nil, otherLeases, name, tickDue, period, func(context.Context) {}) {
		t.Fatal("the surviving process could not run the same period after the callback returned")
	}
}

func TestExclusiveWatchedCancelsWhenASuccessorTakesTheLease(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	leases := leasesOf(t, database)
	ctx, stop := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
	defer stop()
	queryCtx := testwait.Context(t)
	const name, period = "watched-owner-loss", time.Hour

	unrelated := watchedTestSession(t, other)
	successor := watchedTestSession(t, other)
	reader := gatedWatchReader{
		LeaseReader: database.Pool,
		checks:      make(chan chan struct{}),
	}
	entered, returned := make(chan context.Context, 1), make(chan struct{})
	var ran bool
	go func() {
		defer close(returned)
		ran = duty.ExclusiveWatched(ctx, nil, leases, reader, name, tickDue, period,
			func(passCtx context.Context, _ func(context.Context) error) time.Time {
				tx, err := database.Pool.Begin(passCtx)
				if err != nil {
					t.Errorf("begin a transaction in the watched callback: %v", err)
					return time.Time{}
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				entered <- passCtx
				<-passCtx.Done()
				return tickDue
			})
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the watched pass to return", returned)
	}()
	close(testwait.Receive(t, "the ownership check before the callback", reader.checks))
	passCtx := testwait.Receive(t, "the verified callback to start", entered)
	var ownerPID int32
	if err := other.Pool.QueryRow(queryCtx, `
		select pid from pg_locks
		where locktype = 'advisory' and granted and mode = 'ExclusiveLock' and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid = $1::oid and objid = hashtext($2)::oid`,
		advisorystore.LeaseNamespace, name).Scan(&ownerPID); err != nil {
		t.Fatalf("read the watched lease owner's process ID: %v", err)
	}

	next := testwait.Receive(t, "the first periodic ownership check", reader.checks)
	terminateWatchedTestSession(t, other, int32(unrelated.PgConn().PID()))
	close(next)
	afterLoss := testwait.Receive(t, "another periodic check after the unrelated session ended", reader.checks)
	if err := passCtx.Err(); err != nil {
		t.Fatalf("unrelated session loss cancelled the watched callback: %v", context.Cause(passCtx))
	}

	terminateWatchedTestSession(t, other, ownerPID)
	if _, err := successor.Exec(queryCtx, `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, name); err != nil {
		t.Fatalf("successor could not take the lease before the next check: %v", err)
	}
	if held, err := duty.LeaseHeld(queryCtx, other.Pool, name); err != nil || !held {
		t.Fatalf("the same lease name held by the successor reads as held = %t, %v", held, err)
	}
	close(afterLoss)
	select {
	case <-returned:
	case <-reader.checks:
		t.Fatal("the callback stayed active after checking the successor's lease")
	case <-queryCtx.Done():
		t.Fatalf("wait for the watched pass to return after losing its lease: %v", queryCtx.Err())
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("the root context ended before the watcher detected owner loss: %v", err)
	}
	if cause := context.Cause(passCtx); !errors.Is(cause, duty.ErrLeaseOwnerLostForTest) {
		t.Fatalf("the watched callback ended with %v, want lease loss", cause)
	}
	if ran {
		t.Error("the pass whose lease was lost reported serving the period")
	}
	if got := recordedPasses(t, other, name); got != 0 {
		t.Errorf("the pass whose lease was lost recorded %d rows, want none", got)
	}
}

func TestExclusiveWatchedRecordsTheLatestCompletedTick(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	const name, period = "watched-latest-tick", time.Hour
	latest := tickDue.Add(period)
	if !duty.ExclusiveWatched(t.Context(), nil, leases, database.Pool, name, tickDue, period,
		func(ctx context.Context, checkOwner func(context.Context) error) time.Time {
			if err := checkOwner(ctx); err != nil {
				t.Fatalf("fresh ownership check during a healthy pass: %v", err)
			}
			return latest
		}) {
		t.Fatal("the watched pass did not report serving the latest completed tick")
	}
	if boundary, _ := previousBuildsRow(t, database, name); !boundary.Equal(latest) {
		t.Fatalf("recorded boundary = %s, want %s", boundary, latest)
	}
	if served, err := duty.PeriodServed(t.Context(), database.Pool, name, latest, period); err != nil || !served {
		t.Fatalf("the latest tick reads as served = %t, %v", served, err)
	}
}

type gatedWatchReader struct {
	duty.LeaseReader
	checks chan chan struct{}
}

func (r gatedWatchReader) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	resume := make(chan struct{})
	select {
	case r.checks <- resume:
		select {
		case <-resume:
		case <-ctx.Done():
		}
	case <-ctx.Done():
	}
	return r.LeaseReader.QueryRow(ctx, sql, args...)
}

func watchedTestSession(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	pooled, err := database.Pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatalf("acquire a test PostgreSQL session: %v", err)
	}
	conn := pooled.Hijack()
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func terminateWatchedTestSession(t *testing.T, database *store.Store, pid int32) {
	t.Helper()
	var ended bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select pg_terminate_backend($1, 4000)`, pid).Scan(&ended); err != nil || !ended {
		t.Fatalf("terminate test backend %d: ended %t, %v", pid, ended, err)
	}
}

func TestExclusiveLeasesOfDifferentNamesDoNotExcludeEachOther(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()

	otherRan := false
	held := duty.Exclusive(ctx, nil, leases, "compaction", time.Time{}, 0, func(context.Context) {
		otherRan = duty.Exclusive(ctx, nil, leases, "redelivery sweep", time.Time{}, 0, func(context.Context) {})
	})
	if !held {
		t.Fatal("the first lease was not taken")
	}
	if !otherRan {
		t.Error("a second lease name was refused while the first was held")
	}
}

func TestExclusiveTakesALeaseWhoseHolderDiedWithoutUnlocking(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()
	const name = "architecture import"

	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the dying holder's connection: %v", err)
	}
	var locked bool
	if err := holder.QueryRow(ctx, duty.TakeLease, advisorystore.LeaseNamespace, name).Scan(&locked); err != nil || !locked {
		holder.Release()
		t.Fatalf("hold the lease: %v (%t)", err, locked)
	}
	dead := holder.Hijack()
	if err := dead.Close(ctx); err != nil {
		t.Fatalf("close the holder's connection: %v", err)
	}
	waitForRelease(t, database, name)

	ran := false
	if !duty.Exclusive(ctx, nil, leases, name, time.Time{}, 0, func(context.Context) { ran = true }) || !ran {
		t.Fatal("the dead holder's lease was not free for the next pass")
	}
}

func waitForRelease(t *testing.T, database *store.Store, name string) {
	t.Helper()
	ctx := testwait.Context(t)
	waiter, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection to wait on the lease: %v", err)
	}
	defer waiter.Release()
	if _, err := waiter.Exec(ctx, `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, name); err != nil {
		t.Fatalf("wait for the dead holder's %q lease: %v", name, err)
	}
	var freed bool
	if err := waiter.QueryRow(ctx, duty.FreeLease, advisorystore.LeaseNamespace, name).Scan(&freed); err != nil || !freed {
		t.Fatalf("give the waited-for lease back: %v (%t)", err, freed)
	}
}

func TestExclusiveSkipsASecondProcessInsideThePeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	leases, otherLeases := leasesOf(t, database), leasesOf(t, second)
	ctx := context.Background()
	const name = "webhook-redelivery"
	const period = time.Hour

	ran := false
	if !duty.Exclusive(ctx, nil, leases, name, tickDue, period, func(context.Context) { ran = true }) || !ran {
		t.Fatal("the first process's pass did not run")
	}

	otherRan := false
	if duty.Exclusive(ctx, nil, otherLeases, name, tickDue, period, func(context.Context) { otherRan = true }) {
		t.Error("the second process took the pass inside a period the first one had served")
	}
	if otherRan {
		t.Error("the second process ran the whole pass again inside the period the first one served")
	}

	movePassBack(t, database, name, 2*period)
	if !duty.Exclusive(ctx, nil, otherLeases, name, tickDue, period, func(context.Context) { otherRan = true }) || !otherRan {
		t.Error("no pass ran once the recorded one was older than the period")
	}
}

func TestExclusiveLeavesThePeriodUnservedWhenShutdownCutsThePassShort(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	const name = "architecture-import"
	const period = time.Hour

	stopping, stop := context.WithCancel(context.Background())
	cut := false
	if duty.Exclusive(stopping, nil, leases, name, tickDue, period, func(context.Context) {
		cut = true
		stop()
	}) {
		t.Error("a pass its shutdown cut short was reported as a pass that ran")
	}
	if !cut {
		t.Fatal("the pass never ran, so this row measures nothing")
	}

	ran := false
	if !duty.Exclusive(context.Background(), nil, leases, name, tickDue, period, func(context.Context) { ran = true }) || !ran {
		t.Error("the next tick skipped a period the cut-short pass never served")
	}
}

func TestExclusiveFreesTheLeaseWhenShutdownInterruptsThePeriodRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	reads := make(periodReads, 2)
	leases := storetest.Leases(t, storetest.Traced(t, database.Pool, reads, nil))
	var logs logtest.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	ctx := testwait.Context(t)
	const name = "search-term-stats"

	if !duty.Exclusive(ctx, logger, leases, "edit-notices", tickDue, time.Hour, func(context.Context) {}) {
		t.Fatal("the first gate did not run, so the lease connection has no prepared period read")
	}
	testwait.Receive(t, "the first gate's period read", reads)

	holder := beginPassTableHolder(t, ctx, database)
	if _, err := holder.Exec(ctx, lockPassTable); err != nil {
		t.Fatalf("hold duty_passes: %v", err)
	}

	stopping, stop := context.WithCancel(ctx)
	defer stop()
	passRan := false
	answered := make(chan bool, 1)
	fake := clocktest.New(tickDue)
	gateLeases := pidLeases{Leases: leases, pids: make(chan uint32, 1)}
	go func() {
		answered <- duty.ExclusiveOn(stopping, fake, logger, gateLeases, name, tickDue, time.Hour, func(context.Context) { passRan = true })
	}()
	gatePID := testwait.Receive(t, "the gate's lease connection PID", gateLeases.pids)
	if ran, early := storetest.WaitForQueuedBehind(t, holder, gatePID, answered); early {
		t.Fatalf("the gate answered (ran %t) before its period read queued behind duty_passes:\n%s", ran, logs.String())
	}
	readCtx := testwait.Receive(t, "the gate's period read", reads)
	beside, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection of the read beside the gate's: %v", err)
	}
	defer beside.Release()
	cut := make(chan error, 1)
	go func() {
		_, err := beside.Exec(stopping, `select from duty_passes`)
		cut <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, beside.Conn().PgConn().PID(), cut); early {
		t.Fatalf("the read beside the gate's ended with %v before it queued behind duty_passes", err)
	}
	stop()
	if err := readCtx.Err(); err != nil {
		t.Fatalf("the stop ended the context of the gate's period read: %v", err)
	}
	if err := testwait.Receive(t, "the stop to end the read beside the gate's", cut); !errors.Is(err, context.Canceled) {
		t.Fatalf("the read on the stopped context ended with %v, want context.Canceled", err)
	}
	select {
	case ran := <-answered:
		t.Fatalf("the gate answered (ran %t) while its period read waited on duty_passes:\n%s", ran, logs.String())
	default:
	}
	if waiting, err := storetest.QueuedBehind(ctx, holder, gatePID); err != nil || !waiting {
		t.Fatalf("the gate's period read stopped waiting on duty_passes at the cancel (backend %d waiting %t, read error %v)", gatePID, waiting, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release duty_passes: %v", err)
	}

	if ran := testwait.Receive(t, "the stopped gate's answer after duty_passes is released", answered); ran {
		t.Error("a gate stopped while it read its period reported a pass that ran")
	}
	if passRan {
		t.Error("the gate started its pass after shutdown")
	}
	if output := logs.String(); strings.Contains(output, `msg="dispatch duty: free the lease"`) {
		t.Fatalf("the stopped gate could not unlock its lease:\n%s", output)
	}
	if stat := leases.Stat(); stat.TotalConns() != 1 || stat.IdleConns() != 1 {
		t.Fatalf("lease pool after the stopped gate: total %d, idle %d; want its connection returned",
			stat.TotalConns(), stat.IdleConns())
	}
	if !tryLeaseAfterBound(t, ctx, database, name) {
		t.Fatal("another session could not take the lease the stopped gate gave back")
	}
}

type periodReads chan context.Context

func (r periodReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from duty_passes") {
		r <- ctx
	}
	return ctx
}

func (periodReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type pidLeases struct {
	duty.Leases
	pids chan uint32
}

func (l pidLeases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := l.Leases.Acquire(ctx)
	if err == nil {
		l.pids <- conn.Conn().PgConn().PID()
	}
	return conn, err
}

func TestExclusiveWithoutAPeriodRunsWheneverTheLeaseIsFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()
	const name = "delivery-consumer-delivery-events"

	for pass := 1; pass <= 3; pass++ {
		ran := false
		if !duty.Exclusive(ctx, nil, leases, name, time.Time{}, 0, func(context.Context) { ran = true }) || !ran {
			t.Fatalf("pass %d did not run with no period and the lease free", pass)
		}
	}
	if recorded := recordedPasses(t, database, name); recorded != 0 {
		t.Errorf("a loop with no period recorded %d passes; it has no period for one to serve", recorded)
	}
}

func TestExclusiveAPeriodHoldsBackOnlyItsOwnLoop(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()
	const period = time.Hour

	if !duty.Exclusive(ctx, nil, leases, "document-compaction", tickDue, period, func(context.Context) {}) {
		t.Fatal("the first loop's pass did not run")
	}
	ran := false
	if !duty.Exclusive(ctx, nil, leases, "webhook-redelivery", tickDue, period, func(context.Context) { ran = true }) || !ran {
		t.Error("a loop's pass was refused by another loop's period")
	}
}

func TestExclusiveDoesNotLockOutALoopWhosePeriodGrows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()
	const name = "reference-excerpts"
	const step, interval = 2 * time.Second, 5 * time.Minute

	stepped := false
	if !duty.Exclusive(ctx, nil, leases, name, tickDue, step, func(context.Context) { stepped = true }) || !stepped {
		t.Fatal("the drift step's own pass did not run, so this row measures nothing")
	}
	ran := false
	if !duty.Exclusive(ctx, nil, leases, name, tickDue, interval, func(context.Context) { ran = true }) || !ran {
		t.Error("the loop's full-interval tick was refused by the pass its own shorter-period tick recorded; no later tick of that loop can ever run")
	}
}

func TestExclusiveRunsEachPeriodOfOneLeaseOncePerItsOwnPeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	leases, otherLeases := leasesOf(t, database), leasesOf(t, second)
	ctx := context.Background()
	const name = "webhook-redelivery"
	const short, long = time.Minute, 5 * time.Minute
	const tick, span = 30 * time.Second, 10 * time.Minute

	shortRuns, longRuns := map[int]int{}, map[int]int{}
	for elapsed := time.Duration(0); elapsed <= span; elapsed += tick {
		if elapsed > 0 && elapsed%short == 0 {
			crossBoundary(t, database, name, short)
		}
		if elapsed > 0 && elapsed%long == 0 {
			crossBoundary(t, database, name, long)
		}
		duty.Exclusive(ctx, nil, leases, name, tickDue, short, func(context.Context) { shortRuns[int(elapsed/short)]++ })
		duty.Exclusive(ctx, nil, otherLeases, name, tickDue, long, func(context.Context) { longRuns[int(elapsed/long)]++ })
	}

	for index := 0; index <= int(span/short); index++ {
		if runs := shortRuns[index]; runs != 1 {
			t.Errorf("the one-minute process ran %d times in minute %d; want once", runs, index)
		}
	}
	for index := 0; index <= int(span/long); index++ {
		if runs := longRuns[index]; runs != 1 {
			t.Errorf("the five-minute process ran %d times in five-minute period %d; want once", runs, index)
		}
	}
}

func TestExclusiveCountsThePreviousBuildsPassAtItsOwnPeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()
	const name = "document-compaction"
	const period, other = time.Hour, 5 * time.Minute

	recordAsThePreviousBuild(t, database, name, tickDue, period)
	if !duty.Exclusive(ctx, nil, leases, name, tickDue, other, func(context.Context) {}) {
		t.Fatal("a tick at another period was refused, so this row measures nothing")
	}
	ran := false
	if duty.Exclusive(ctx, nil, leases, name, tickDue, period, func(context.Context) { ran = true }) || ran {
		t.Error("this build ran a pass inside a period the previous build had served at the same period")
	}
}

func TestExclusiveRecordsAPassThePreviousBuildReadsAtTheSamePeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	const name = "architecture-import"
	const period = time.Hour

	if !duty.Exclusive(context.Background(), nil, leases, name, tickDue, period, func(context.Context) {}) {
		t.Fatal("the pass did not run, so this row measures nothing")
	}
	if !servedForThePreviousBuild(t, database, name, tickDue, period) {
		t.Error("the previous build reads the period this build served as unserved, so it runs the pass again")
	}
}

func TestExclusiveNeitherWaitsOnNorOverwritesThePreviousBuildsPassAtAnotherPeriod(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	const name = "reference-excerpts"
	const previous, own = 5 * time.Minute, time.Minute

	recordAsThePreviousBuild(t, database, name, tickDue, previous)
	boundary, periodNS := previousBuildsRow(t, database, name)
	ran := false
	if !duty.Exclusive(context.Background(), nil, leases, name, tickDue, own, func(context.Context) { ran = true }) || !ran {
		t.Error("the previous build's pass at another period held this build's tick back")
	}
	afterBoundary, afterPeriodNS := previousBuildsRow(t, database, name)
	if !afterBoundary.Equal(boundary) || afterPeriodNS != periodNS {
		t.Errorf("this build rewrote the previous build's pass from boundary %s at %d ns to boundary %s at %d ns; want it left as it was",
			boundary, periodNS, afterBoundary, afterPeriodNS)
	}
}

const (
	previousBuildReadPeriod = `select exists (
			select 1 from duty_passes
			where lease = $1 and period_ns = $2 and boundary >= $3)`
	previousBuildRecordPass = `insert into duty_passes (lease, boundary, period_ns) values ($1, $2, $3)
		on conflict (lease) do update set boundary = excluded.boundary,
			period_ns = excluded.period_ns`
)

func recordAsThePreviousBuild(t *testing.T, database *store.Store, name string, due time.Time, period time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), previousBuildRecordPass,
		name, duty.PeriodBoundary(due, period), period.Nanoseconds()); err != nil {
		t.Fatalf("record a %s pass as the previous build: %v", name, err)
	}
}

func servedForThePreviousBuild(t *testing.T, database *store.Store, name string, due time.Time, period time.Duration) bool {
	t.Helper()
	var served bool
	if err := database.Pool.QueryRow(context.Background(), previousBuildReadPeriod,
		name, period.Nanoseconds(), duty.PeriodBoundary(due, period)).Scan(&served); err != nil {
		t.Fatalf("read the %s period as the previous build: %v", name, err)
	}
	return served
}

func previousBuildsRow(t *testing.T, database *store.Store, name string) (boundary time.Time, periodNS int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select boundary, period_ns from duty_passes where lease = $1`, name).Scan(&boundary, &periodNS); err != nil {
		t.Fatalf("read the previous build's %s row: %v", name, err)
	}
	return boundary, periodNS
}

const ofLease = `(lease = $1 or starts_with(lease, $1 || '/'))`

func TestExclusiveCountsALateTickInThePeriodItWasDueIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx := context.Background()
	const name = "suggestion-outcomes"
	const period = time.Hour
	const early = 200 * time.Millisecond

	due := databasePeriodBoundary(t, database, period).Add(-early)
	if !duty.Exclusive(ctx, nil, leases, name, due, period, func(context.Context) {}) {
		t.Fatal("the first tick did not run, so this row measures nothing")
	}
	next := due.Add(period)
	ran := false
	if !duty.Exclusive(ctx, nil, leases, name, next, period, func(context.Context) { ran = true }) || !ran {
		t.Errorf("the tick due %s was refused after the late tick due %s ran; a lone loop lost that period",
			next.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
	}
}

func databasePeriodBoundary(t *testing.T, database *store.Store, period time.Duration) time.Time {
	t.Helper()
	return duty.PeriodBoundary(databaseNow(t, database), period)
}

func movePassBack(t *testing.T, database *store.Store, name string, age time.Duration) {
	t.Helper()
	moved, err := database.Pool.Exec(context.Background(),
		`update duty_passes set boundary = boundary - make_interval(secs => $2) where `+ofLease,
		name, age.Seconds())
	if err != nil {
		t.Fatalf("move the recorded %s pass back: %v", name, err)
	}
	if moved.RowsAffected() == 0 {
		t.Fatalf("moved no recorded %s pass back; the pass that ran recorded none", name)
	}
}

func crossBoundary(t *testing.T, database *store.Store, name string, period time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update duty_passes set boundary = boundary - make_interval(secs => $2)
		where `+ofLease+` and period_ns = $3`,
		name, period.Seconds(), period.Nanoseconds()); err != nil {
		t.Fatalf("move the %s passes recorded at %s back one period: %v", name, period, err)
	}
}

func recordedPasses(t *testing.T, database *store.Store, name string) int {
	t.Helper()
	var recorded int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from duty_passes where `+ofLease, name).Scan(&recorded); err != nil {
		t.Fatalf("count the recorded %s passes: %v", name, err)
	}
	return recorded
}

func TestALeaseHeldInAnotherDatabaseIsNotHeldHere(t *testing.T) {
	t.Parallel()
	const name = "ci-reconcile"
	database := storetest.Open(t)
	elsewhere := storetest.Open(t)
	elsewhereLeases := leasesOf(t, elsewhere)
	taken, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		duty.Exclusive(t.Context(), nil, elsewhereLeases, name, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	defer func() {
		close(release)
		testwait.Receive(t, "the other database's lease call to return after releasing its pass", done)
	}()
	testwait.Receive(t, "the other database's caller to take the lease and enter its pass", taken)

	if held, err := duty.LeaseHeld(t.Context(), elsewhere.Pool, name); err != nil || !held {
		t.Fatalf("the lease reads as held = %v in the database whose session holds it: %v", held, err)
	}
	held, err := duty.LeaseHeld(t.Context(), database.Pool, name)
	if err != nil {
		t.Fatalf("read whether the lease is held: %v", err)
	}
	if held {
		t.Fatal("a lease another database's session holds reads as held here: pg_locks is the whole server's, and this read is not kept to this database")
	}
}

// A pass and a transaction take a lease in exclusive mode, so a session that holds its lock in shared
// mode is no holder of the lease.
//
// Negative control: a read that asks for no mode answers that the lease is held.
func TestALeaseHeldInSharedModeIsNotHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	const name = "search-items-worker"
	for _, row := range []struct {
		take string
		held bool
	}{
		{`select pg_advisory_xact_lock_shared($1, hashtext($2))`, false},
		{`select pg_advisory_xact_lock($1, hashtext($2))`, true},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, row.take, advisorystore.LeaseNamespace, name); err != nil {
			t.Fatalf("%s: %v", row.take, err)
		}
		if held, err := duty.LeaseHeld(ctx, database.Pool, name); err != nil || held != row.held {
			t.Errorf("beside a session that ran %s, LeaseHeld answers %v, %v; want %v", row.take, held, err, row.held)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
