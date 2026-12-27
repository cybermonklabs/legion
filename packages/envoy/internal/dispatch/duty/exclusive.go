package duty

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
)

// Leases is the slice of a connection pool a lease needs, named here so this package depends on no
// store: *pgxpool.Pool satisfies it, and the one the server passes is store.Pool.Leases, a pool of
// its own so a pass that runs for minutes holds none of the shared pool's connections.
type Leases interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

type trackedLeases interface {
	StartLeasePass(context.Context, *pgxpool.Conn) bool
	FinishLeasePass(*pgxpool.Conn) *pgx.Conn
}

const leaseNamespace int32 = 0x4C4F4F50

const (
	takeLease = `select pg_try_advisory_lock($1, hashtext($2))`
	freeLease = `select pg_advisory_unlock($1, hashtext($2))`
)

// LeaseReader is what LeaseHeld reads through: the shared pool, or a transaction its caller
// already holds. It is named here, as Leases is and for the same reason, so this package depends
// on no store; *store.Pool satisfies it.
type LeaseReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const leaseHeld = `
	select exists (
		select 1 from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = $1::oid and objid = hashtext($2)::oid)`

// LeaseHeld reports whether some session of the database holds name's lease right now. It is the
// read a diagnostic makes of a loop that holds its lease for as long as its pass runs: the CI
// reconcile's record of its passes reads a row with no end time as a pass still running only
// while this answers true, among other things (cireconcile.RecentPasses).
//
// It is a snapshot and never a guard. The lease can be taken or given back the moment after the
// read, and nothing here reserves it: a caller that needs the lease takes it with Exclusive,
// which is the only way two processes are kept out of one pass.
func LeaseHeld(ctx context.Context, db LeaseReader, name string) (bool, error) {
	var held bool
	if err := db.QueryRow(ctx, leaseHeld, leaseNamespace, name).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the lease %s is held: %w", name, err)
	}
	return held, nil
}

const (
	readPeriod = `select exists (
			select 1 from duty_passes
			where lease in ($1, $4) and period_ns = $2 and boundary >= $3)`
	recordPass = `with own as (
			insert into duty_passes (lease, boundary, period_ns) values ($1, $2, $3)
			on conflict (lease) do update set boundary = excluded.boundary)
		insert into duty_passes (lease, boundary, period_ns) values ($4, $2, $3)
		on conflict (lease) do update set boundary = excluded.boundary
			where duty_passes.period_ns = excluded.period_ns`
)

// PassKey is the duty_passes row that records name's passes at period: <name>/<period_ns>. No
// lease name holds a slash, so a period's key is never another lease's name.
func PassKey(name string, period time.Duration) string {
	return name + "/" + strconv.FormatInt(period.Nanoseconds(), 10)
}

func periodBoundary(due time.Time, period time.Duration) time.Time {
	ns, p := due.UnixNano(), period.Nanoseconds()
	start := ns - ns%p
	if ns%p < 0 {
		start -= p
	}
	return time.Unix(0, start)
}

const leaseCallTimeout = 5 * time.Second

// LeaseCall is the context of one statement on a session lock's own connection: a lease's, any
// lock FreeSessionLock gives back, the unlock of the migration key the store's runner sends on a
// concurrent build's connection before it closes it, and of the search index build's key on its
// builds' connection (internal/dispatch/store, freeKeyThenClose), and the rollback a room's batch
// of browser updates sends on its lock's connection before its unlock (internal/dispatch/docs,
// appendRoomTx), which must be bounded for the same reason the unlock is (leaseCallTimeout). Three
// statements outside that set also use it to run detached and
// bounded by leaseCallTimeout: a CI reconcile pass's start write
// (internal/dispatch/cireconcile, beginPass), and its end write and the prune of old rows that
// follows it on the same context (endPass). None may run on the pass's context, which a shutdown
// cancels. Its timeout runs on clock.Real().
func LeaseCall() (context.Context, context.CancelFunc) {
	return LeaseCallOn(clock.Real())
}

// LeaseCallOn is LeaseCall with its timeout on c, independent of the pass's context.
// A nil c means clock.Real().
func LeaseCallOn(c clock.Clock) (context.Context, context.CancelFunc) {
	return orReal(c).WithTimeout(context.Background(), leaseCallTimeout)
}

// ExclusiveFunc is Exclusive's signature. A loop that gates its passes on a lease takes one of
// these and is handed Exclusive itself (RunLeased, RunWoken, the webhook redelivery sweep's
// Run), and a test of that loop's schedule hands it a lease of its own making instead: the
// schedule is then a loop, a fake clock and nothing else, which is what lets it run inside a
// synctest bubble, where a Postgres connection may not go (a bubbled goroutine blocked on a
// socket never blocks durably, so the clock never advances past the statement it waits on).
type ExclusiveFunc func(ctx context.Context, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool

// Exclusive runs pass exactly when this process takes the lease named name and that loop's period
// is not already served, and reports whether it ran. It is the once-per-period guard a periodic
// maintenance loop needs once two envoy-dispatch processes serve one database: each process fires
// a pass of its own on a timer of its own, and the two timers are out of phase - each draws its
// phase at boot (RunJittered), and a rolling update starts the second process minutes after the
// first - so their passes almost never overlap and a guard that only excluded concurrent passes
// would let every process run the whole pass every period.
//
// period is the span one pass serves, and due is the moment this tick was scheduled for - the
// value its ticker delivered (RunLeased) or its timer delivered (RunJittered,
// RunLeasedAfterEachPass), not the moment the pass got round to running. A loop hands a period no
// longer than the least time it leaves between two of its due times, so that its own previous pass
// never refuses its tick: RunLeased's ticks are its interval apart, and it hands the interval;
// RunLeasedAfterEachPass hands the wait before the tick; and a RunJittered loop's due times are
// more than LeasePeriod(interval) apart, so it hands that, and not the interval its waits are
// drawn under.
// The tick is placed in the period-aligned bucket due falls in, and that bucket is compared
// against the database's record of the bucket this lease's last pass at that period served
// (duty_passes, migration 0115; readPeriod). A period of zero or less is no period at all -
// mutual exclusion and nothing else - which is what a delivery intake's take-over of its durable
// wants (delivery.consumerLease): it is not a periodic loop but a step a process makes only while
// it holds the durable's Hold and the durable does not deliver to it yet. Such a pass reads and
// records nothing, and due is not read.
//
// The lease is a session-level two-key advisory lock, leaseNamespace and the name's hashtext, taken
// on a connection of its own with pg_try_advisory_lock: a lease the database reports held elsewhere
// is a skip and not a queue, because the other process is running that very pass and waiting for it
// would only run the same work again, late. The lease's own statements run under LeaseCall, never
// ctx, so a shutdown ends no statement on that connection. A shutdown that Exclusive sees after the
// take or after the period read starts no pass; one that comes later is the pass's own to see. The
// pass is called on ctx, and the lease is given back when it returns, however it returns.
//
// Everything the period decides happens under the lease: the record is read after the lease is
// taken and written before it is given back, so the two processes' passes are ordered by the one
// thing both wait on. A pass skipped because the period is already served reports itself with the
// same line as one skipped because the lease was held - both are this tick doing no work another
// pass has not already done. Nothing here is leadership: no process holds the loop, and a process
// that dies mid-pass costs that loop one period rather than a hand-over.
//
// It opens no transaction. A pass runs for as long as its work takes, and a pass that held its
// lease inside a transaction could hold a lock a booting migration waits behind until that
// migration's lock timeout ends its attempt.
//
// Because the lock belongs to the session, Postgres drops it when that session's backend exits: a
// process killed in the middle of a pass - a task replaced by a deploy, an out-of-memory kill -
// leaves no lease behind, and the surviving process takes it on its next tick. A lease row in a
// table would instead have to be waited out.
//
// Every line it writes - a skip, a pass that ran or was cut short, a failure to take, read, record
// or give back the lease - goes to logger. A nil logger is the default logger as it is when the
// line is written.
//
// The bound of each lease statement (LeaseCall) runs on the wall clock, clock.Real().
func Exclusive(ctx context.Context, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	return exclusiveOn(ctx, clock.Real(), logger, leases, name, due, period, pass)
}

func exclusiveOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		reportFailure(logger, name, "dispatch duty: take the lease", err)
		return false
	}
	var held bool
	takeCtx, cancelTake := LeaseCallOn(c)
	err = conn.QueryRow(takeCtx, takeLease, leaseNamespace, name).Scan(&held)
	cancelTake()
	if err != nil {
		conn.Release()
		reportFailure(logger, name, "dispatch duty: take the lease", err)
		return false
	}
	if !held {
		conn.Release()
		logTo(logger).Info("dispatch duty: leased pass skipped", "lease", name)
		return false
	}
	var detached *pgx.Conn
	defer func() {
		if detached == nil {
			freeLeaseOn(c, logger, conn, name)
			return
		}
		closeCtx, cancel := LeaseCallOn(c)
		defer cancel()
		if err := detached.Close(closeCtx); err != nil {
			reportFailure(logger, name, "dispatch duty: close the detached lease session", err)
		}
	}()
	if ctx.Err() != nil {
		return false
	}
	readCtx, cancelRead := LeaseCallOn(c)
	boundary, served, err := periodServed(readCtx, conn, name, due, period)
	cancelRead()
	if err != nil {
		reportFailure(logger, name, "dispatch duty: read the loop's last pass", err)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	if served {
		logTo(logger).Info("dispatch duty: leased pass skipped", "lease", name, tickDue(due, boundary), servedPeriod(boundary))
		return false
	}
	if tracked, ok := leases.(trackedLeases); ok && ctx.Done() != nil {
		if !tracked.StartLeasePass(ctx, conn) {
			return false
		}
		func() {
			defer func() { detached = tracked.FinishLeasePass(conn) }()
			pass(ctx)
		}()
	} else {
		pass(ctx)
	}
	if detached != nil || ctx.Err() != nil {
		logTo(logger).Info("dispatch duty: leased pass cut short by shutdown; its period is left unserved", "lease", name)
		return false
	}
	recordPassOn(c, logger, conn, name, boundary, period)
	logTo(logger).Info("dispatch duty: leased pass ran", "lease", name, tickDue(due, boundary), servedPeriod(boundary))
	return true
}

func logTo(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}

func servedPeriod(boundary time.Time) slog.Attr {
	if boundary.IsZero() {
		return slog.Attr{}
	}
	return slog.String("period", boundary.UTC().Format(time.RFC3339Nano))
}

func tickDue(due time.Time, boundary time.Time) slog.Attr {
	if boundary.IsZero() {
		return slog.Attr{}
	}
	return slog.String("due", due.UTC().Format(time.RFC3339Nano))
}

func periodServed(ctx context.Context, conn *pgxpool.Conn, name string, due time.Time, period time.Duration) (boundary time.Time, served bool, err error) {
	if period <= 0 {
		return time.Time{}, false, nil
	}
	boundary = periodBoundary(due, period)
	err = conn.QueryRow(ctx, readPeriod, PassKey(name, period), period.Nanoseconds(), boundary, name).Scan(&served)
	return boundary, served, err
}

// PeriodServed reports whether a pass of the lease name has served the period of period that due
// falls in, whichever process ran it: the record Exclusive reads before a pass and writes after
// one (readPeriod). It is the evidence a loop whose Exclusive answered false reads to tell a period
// another process served from a lease another process holds for other work under the same name,
// which serves no period. A period of zero or less is never served. The read ends with ctx or at
// leaseCallTimeout, the bound of Exclusive's own read of the record: a woken loop's context has no
// deadline, and a read with none waits on a half-open connection until TCP gives up.
func PeriodServed(ctx context.Context, db LeaseReader, name string, due time.Time, period time.Duration) (bool, error) {
	if period <= 0 {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, leaseCallTimeout)
	defer cancel()
	var served bool
	err := db.QueryRow(ctx, readPeriod, PassKey(name, period), period.Nanoseconds(), periodBoundary(due, period), name).Scan(&served)
	return served, err
}

func recordPassOn(c clock.Clock, logger *slog.Logger, conn *pgxpool.Conn, name string, boundary time.Time, period time.Duration) {
	if period <= 0 {
		return
	}
	ctx, cancel := LeaseCallOn(c)
	defer cancel()
	if _, err := conn.Exec(ctx, recordPass, PassKey(name, period), boundary, period.Nanoseconds(), name); err != nil {
		logTo(logger).Error("dispatch duty: record the pass", "lease", name, "error", err)
	}
}

func reportFailure(logger *slog.Logger, name, message string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	logTo(logger).Error(message, "lease", name, "error", err)
}

func freeLeaseOn(c clock.Clock, logger *slog.Logger, conn *pgxpool.Conn, name string) {
	if err := FreeSessionLockOn(c, conn, freeLease, leaseNamespace, name); err != nil {
		logTo(logger).Error("dispatch duty: free the lease", "lease", name, "error", err)
	}
}
