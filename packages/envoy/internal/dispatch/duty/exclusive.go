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
)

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

type LeaseReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const leaseHeld = `
	select exists (
		select 1 from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = $1::oid and objid = hashtext($2)::oid)`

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

func passKey(name string, period time.Duration) string {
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

func PeriodEnd(due time.Time, period time.Duration) time.Time {
	return periodBoundary(due, period).Add(period)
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
	return exclusiveOn(ctx, clock.Real(), logger, leases, name, due, period, pass)
}

func exclusiveOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	outcome := attemptOn(ctx, c, logger, leases, name, due, period, func(ctx context.Context) bool {
		pass(ctx)
		return true
	})
	return outcome == Ran || outcome == RecordFailed
}

// Outcome reports whether an attempt ran work and durably recorded its period.
type Outcome int

const (
	// NotRun is an attempt that ran no pass and did not find the period served: another session
	// holds the lease, the lease or the record of the period could not be taken or read, or a
	// shutdown ended the attempt before the pass or while it ran. The period may still be owed.
	NotRun Outcome = iota
	// AlreadyServed is an attempt that took the lease and found that a pass of some process had
	// served the period, so it ran none.
	AlreadyServed
	// Incomplete is an attempt whose pass ran and answered false: it did not do the work of its
	// period. The period is left unserved, so the next attempt inside it runs the pass again.
	Incomplete
	// Ran is an attempt whose pass ran to its end and recorded the period as served.
	Ran
	// RecordFailed is a completed pass whose period write failed. Callers retain their completed
	// work and retry under the lease without repeating that work.
	RecordFailed
)

// String is the constant's name, so a line or a failed check that prints an outcome reads it.
func (o Outcome) String() string {
	switch o {
	case NotRun:
		return "NotRun"
	case AlreadyServed:
		return "AlreadyServed"
	case Incomplete:
		return "Incomplete"
	case Ran:
		return "Ran"
	case RecordFailed:
		return "RecordFailed"
	}
	return "Outcome(" + strconv.Itoa(int(o)) + ")"
}

// ExclusiveAttempt is Exclusive for a pass that can end without having done the work of its
// period: pass answers whether it completed, and an answer of false leaves the period unserved,
// where Exclusive records the period of every pass that returns while ctx lives. Every other rule
// of Exclusive's comment holds as it is written: the lease, the period's record read under it and
// written before it is given back, the lines to logger, the bounds of the lease's statements on
// clock.Real(), and a pass cut short by shutdown, which serves no period either.
//
// Ran and AlreadyServed allow the caller to wait until its next period.
// NotRun, Incomplete and RecordFailed require another attempt. After RecordFailed, pass must
// retain its completed work so the next attempt records completion without repeating it.
func ExclusiveAttempt(ctx context.Context, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context) (completed bool)) Outcome {
	return attemptOn(ctx, clock.Real(), logger, leases, name, due, period, pass)
}

// ExclusiveAttemptForPeriod uses ExclusiveAttempt's outcomes with exclusion under name and
// completion recorded under periodKey. Callers sharing name cannot overlap when period keys differ.
func ExclusiveAttemptForPeriod(ctx context.Context, logger *slog.Logger, leases Leases, name, periodKey string, due time.Time, period time.Duration, pass func(context.Context) bool) Outcome {
	return attemptForPeriodOn(ctx, clock.Real(), logger, leases, name, periodKey, due, period, pass)
}

func attemptOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context) bool) Outcome {
	return attemptForPeriodOn(ctx, c, logger, leases, name, name, due, period, pass)
}

func attemptForPeriodOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name, periodKey string, due time.Time, period time.Duration, pass func(context.Context) bool) Outcome {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		reportFailure(logger, name, "dispatch duty: take the lease", err)
		return NotRun
	}
	var held bool
	takeCtx, cancelTake := LeaseCallOn(c)
	err = conn.QueryRow(takeCtx, takeLease, leaseNamespace, name).Scan(&held)
	cancelTake()
	if err != nil {
		conn.Release()
		reportFailure(logger, name, "dispatch duty: take the lease", err)
		return NotRun
	}
	if !held {
		conn.Release()
		logTo(logger).Info("dispatch duty: leased pass skipped", "lease", name)
		return NotRun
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
		return NotRun
	}
	readCtx, cancelRead := LeaseCallOn(c)
	boundary, served, err := periodServed(readCtx, conn, periodKey, due, period)
	cancelRead()
	if err != nil {
		reportFailure(logger, name, "dispatch duty: read the loop's last pass", err)
		return NotRun
	}
	if ctx.Err() != nil {
		return NotRun
	}
	if served {
		logTo(logger).Info("dispatch duty: leased pass skipped", "lease", name, tickDue(due, boundary), servedPeriod(boundary))
		return AlreadyServed
	}
	var completed bool
	if tracked, ok := leases.(trackedLeases); ok && ctx.Done() != nil {
		if !tracked.StartLeasePass(ctx, conn) {
			return NotRun
		}
		func() {
			defer func() { detached = tracked.FinishLeasePass(conn) }()
			completed = pass(ctx)
		}()
	} else {
		completed = pass(ctx)
	}
	if detached != nil || ctx.Err() != nil {
		logTo(logger).Info("dispatch duty: leased pass cut short by shutdown; its period is left unserved", "lease", name)
		return NotRun
	}
	if !completed {
		logTo(logger).Info("dispatch duty: leased pass incomplete; its period is left unserved", "lease", name, tickDue(due, boundary), servedPeriod(boundary))
		return Incomplete
	}
	if err := recordPassOn(c, logger, conn, periodKey, boundary, period); err != nil {
		return RecordFailed
	}
	logTo(logger).Info("dispatch duty: leased pass ran", "lease", name, tickDue(due, boundary), servedPeriod(boundary))
	return Ran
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
	err = conn.QueryRow(ctx, readPeriod, passKey(name, period), period.Nanoseconds(), boundary, name).Scan(&served)
	return boundary, served, err
}

func PeriodServed(ctx context.Context, db LeaseReader, name string, due time.Time, period time.Duration) (bool, error) {
	if period <= 0 {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, leaseCallTimeout)
	defer cancel()
	var served bool
	err := db.QueryRow(ctx, readPeriod, passKey(name, period), period.Nanoseconds(), periodBoundary(due, period), name).Scan(&served)
	return served, err
}

func recordPassOn(c clock.Clock, logger *slog.Logger, conn *pgxpool.Conn, name string, boundary time.Time, period time.Duration) error {
	if period <= 0 {
		return nil
	}
	ctx, cancel := LeaseCallOn(c)
	defer cancel()
	if _, err := conn.Exec(ctx, recordPass, passKey(name, period), boundary, period.Nanoseconds(), name); err != nil {
		logTo(logger).Error("dispatch duty: record the pass", "lease", name, "error", err)
		return err
	}
	return nil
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
