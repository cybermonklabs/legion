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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type Leases interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

// HeldLease is Leases that keeps in Conn the connection its last Acquire answered, for a pass that
// writes on the connection which holds its lease, or asks it whether the lease still runs.
type HeldLease struct {
	Leases
	Conn *pgxpool.Conn
}

// Acquire answers Leases' connection and keeps it.
func (l *HeldLease) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := l.Leases.Acquire(ctx)
	l.Conn = conn
	return conn, err
}

type trackedLeases interface {
	StartLeasePass(context.Context, *pgxpool.Conn) bool
	FinishLeasePass(*pgxpool.Conn) *pgx.Conn
}

type LeaseReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LeaseHeldCondition is the SQL condition that a row of pg_locks is the lease named name, held in
// this database: granted, and in the exclusive mode in which a pass (Exclusive) and a transaction
// (TryTransactionLease) take it. lock is the alias of pg_locks in the caller's statement, and name
// an SQL expression of type text, such as a parameter or a quoted literal.
func LeaseHeldCondition(lock, name string) string {
	return lock + `.mode = 'ExclusiveLock' and ` + LeaseTakenCondition(lock, name)
}

// LeaseTakenCondition is LeaseHeldCondition in the shared mode too, in which a program beside Dispatch
// can take a lease, as the rebuild of search_items does.
func LeaseTakenCondition(lock, name string) string {
	return fmt.Sprintf(`%[1]s.locktype = 'advisory' and %[1]s.granted and %[1]s.objsubid = 2
		  and %[1]s.database = (select oid from pg_database where datname = current_database())
		  and %[1]s.classid = %[2]d::oid and %[1]s.objid = hashtext(%[3]s)::oid`, lock, advisorystore.LeaseNamespace, name)
}

var leaseHeld = `select exists (select from pg_locks l where ` + LeaseHeldCondition("l", "$1") + `)`

func LeaseHeld(ctx context.Context, db LeaseReader, name string) (bool, error) {
	var held bool
	if err := db.QueryRow(ctx, leaseHeld, name).Scan(&held); err != nil {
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

func LeaseCall() (context.Context, context.CancelFunc) {
	return LeaseCallOn(clock.Real())
}

func LeaseCallOn(c clock.Clock) (context.Context, context.CancelFunc) {
	return orReal(c).WithTimeout(context.Background(), leaseCallTimeout)
}

type ExclusiveFunc func(ctx context.Context, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool

func Exclusive(ctx context.Context, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	return ExclusiveOn(ctx, clock.Real(), logger, leases, name, due, period, pass)
}

// ExclusiveOn is Exclusive with the limits of its lease calls on c.
func ExclusiveOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	return exclusiveOn(ctx, c, logger, leases, name, due, period, false, pass)
}

// ExclusiveFenced is Exclusive for a loop whose write after its lease ends would do harm. Once it
// holds the lease, and before the pass, it advances the lease's generation (AdvanceGeneration) on
// the lease's connection, and runs the pass under a context that carries that generation
// (WithFence), so each write the pass makes through BeginFenced, ExecFenced or CollectFenced
// commits only while no later holder has advanced it. A pass that a fenced write ended leaves its period unserved.
func ExclusiveFenced(ctx context.Context, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	return ExclusiveFencedOn(ctx, clock.Real(), logger, leases, name, due, period, pass)
}

// ExclusiveFencedOn is ExclusiveFenced with the limits of its lease calls on c.
func ExclusiveFencedOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	return exclusiveOn(ctx, c, logger, leases, name, due, period, true, pass)
}

func exclusiveOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, fenced bool, pass func(context.Context)) bool {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		reportFailure(logger, name, "dispatch duty: take the lease", err)
		return false
	}
	takeCtx, cancelTake := LeaseCallOn(c)
	held, err := advisorystore.LockDutyLease(name).Try(takeCtx, conn)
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
		advisorystore.ReportClosed(detached)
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
	passCtx := ctx
	if fenced {
		advanceCtx, cancelAdvance := LeaseCallOn(c)
		fence, err := AdvanceGeneration(advanceCtx, conn, name)
		cancelAdvance()
		if err != nil {
			reportFailure(logger, name, "dispatch duty: advance the lease's generation", err)
			return false
		}
		var endFence context.CancelFunc
		passCtx, endFence = WithFence(ctx, fence)
		defer endFence()
	}
	if tracked, ok := leases.(trackedLeases); ok && ctx.Done() != nil {
		if !tracked.StartLeasePass(ctx, conn) {
			return false
		}
		func() {
			defer func() { detached = tracked.FinishLeasePass(conn) }()
			pass(passCtx)
		}()
	} else {
		pass(passCtx)
	}
	if detached != nil || ctx.Err() != nil {
		logTo(logger).Info("dispatch duty: leased pass cut short by shutdown; its period is left unserved", "lease", name)
		return false
	}
	if errors.Is(context.Cause(passCtx), ErrFenced) {
		logTo(logger).Warn("dispatch duty: leased pass ended by a later holder of its lease; its period is left unserved", "lease", name)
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
	if err := FreeSessionUnlockOn(c, conn, advisorystore.LockDutyLease(name).Unlock()); err != nil {
		logTo(logger).Error("dispatch duty: free the lease", "lease", name, "error", err)
	}
}
