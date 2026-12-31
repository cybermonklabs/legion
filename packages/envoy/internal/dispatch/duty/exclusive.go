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
	"github.com/sjawhar/envoy/poolguard"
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
	return fmt.Sprintf(`%[1]s.locktype = 'advisory' and %[1]s.granted and %[1]s.mode = 'ExclusiveLock' and %[1]s.objsubid = 2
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
	return runExclusive(ctx, c, logger, leases, name, due, period, fenced, nil, func(ctx context.Context, _ func(context.Context) error) time.Time {
		pass(ctx)
		return due
	})
}

// ExclusiveWatched runs pass under the exclusive advisory lease and cancels its
// context when the observer cannot confirm that the same session still holds
// the lock. Pass can request a fresh check and returns the due time of the last
// completed tick, or the zero time to leave the period unserved.
func ExclusiveWatched(ctx context.Context, logger *slog.Logger, leases Leases, observer LeaseReader, name string, due time.Time, period time.Duration, pass func(context.Context, func(context.Context) error) time.Time) bool {
	if observer == nil {
		reportFailure(logger, name, "dispatch duty: verify the lease owner", errors.New("no lease observer"))
		return false
	}
	return runExclusive(ctx, clock.Real(), logger, leases, name, due, period, true, observer, pass)
}

func runExclusive(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, fenced bool, observer LeaseReader, pass func(context.Context, func(context.Context) error) time.Time) bool {
	acquireCtx := ctx
	cancelAcquire := func() {}
	if observer != nil {
		acquireCtx, cancelAcquire = context.WithTimeout(ctx, leaseCallTimeout)
	}
	conn, err := leases.Acquire(acquireCtx)
	cancelAcquire()
	if err != nil {
		reportFailure(logger, name, "dispatch duty: take the lease", err)
		return false
	}
	takeCtx, cancelTake := LeaseCallOn(c)
	held, err := advisorystore.LockDutyLease(name).Try(takeCtx, conn)
	cancelTake()
	if err != nil {
		if observer != nil && !conn.Conn().IsClosed() {
			closeLeaseOn(c, logger, conn.Hijack(), name, "dispatch duty: close the unverified lease session")
		} else {
			conn.Release()
		}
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
		closeLeaseOn(c, logger, detached, name, "dispatch duty: close the detached lease session")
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
	run := func() time.Time { return pass(passCtx, nil) }
	if observer != nil {
		ownerCtx, cancelOwner := context.WithTimeout(ctx, leaseCallTimeout)
		var owner leaseOwner
		err := conn.QueryRow(ownerCtx, leaseSession).Scan(&owner.pid, &owner.started)
		cancelOwner()
		if err != nil {
			reportFailure(logger, name, "dispatch duty: read the lease session", err)
			return false
		}
		passCtx = context.WithValue(passCtx, watchedLeaseKey{}, watchedLease{conn: conn, owner: owner, name: name})
		run = func() time.Time { return owner.runWatched(passCtx, logger, observer, name, pass) }
	}
	var lastServed time.Time
	if tracked, ok := leases.(trackedLeases); ok && ctx.Done() != nil {
		if !tracked.StartLeasePass(ctx, conn) {
			return false
		}
		func() {
			defer func() { detached = tracked.FinishLeasePass(conn) }()
			lastServed = run()
		}()
	} else {
		lastServed = run()
	}
	if detached != nil || ctx.Err() != nil {
		logTo(logger).Info("dispatch duty: leased pass cut short by shutdown; its period is left unserved", "lease", name)
		return false
	}
	if errors.Is(context.Cause(passCtx), ErrFenced) {
		logTo(logger).Warn("dispatch duty: leased pass ended by a later holder of its lease; its period is left unserved", "lease", name)
		return false
	}
	recordCtx := context.Background()
	if observer != nil {
		if lastServed.IsZero() {
			return false
		}
		due = lastServed
		if period > 0 {
			boundary = periodBoundary(due, period)
		}
		recordCtx = ctx
	}
	if recorded := recordPassOn(recordCtx, c, logger, conn, name, boundary, period); !recorded && observer != nil {
		return false
	}
	logTo(logger).Info("dispatch duty: leased pass ran", "lease", name, tickDue(due, boundary), servedPeriod(boundary))
	return true
}

const leaseSession = `
	select pid, backend_start from pg_catalog.pg_stat_activity where pid = pg_backend_pid()`

const leaseOwnerHeld = `
	select exists (
		select 1 from pg_catalog.pg_locks l
		join pg_catalog.pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.granted and l.mode = 'ExclusiveLock' and l.objsubid = 2
		  and l.database = (select oid from pg_catalog.pg_database where datname = current_database())
		  and l.classid = $1::oid and l.objid = hashtext($2)::oid
		  and l.pid = $3 and a.backend_start = $4)`

const leaseWatchInterval = time.Second

var errLeaseOwnerLost = errors.New("the lease session no longer holds its advisory lock")

type leaseOwner struct {
	pid     int32
	started time.Time
}

type watchedLeaseKey struct{}

type watchedLease struct {
	conn  *pgxpool.Conn
	owner leaseOwner
	name  string
}

// WatchedLeaseGeneration returns the generation of the current watched pass, or zero outside a pass.
func WatchedLeaseGeneration(ctx context.Context) int64 {
	fence, _ := ctx.Value(fenceKey{}).(heldFence)
	return fence.generation
}

// WatchedLeaseTransaction changes state on the session that holds the watched lease.
// Its transaction checks the owner and holds its generation until it commits.
// A caller outside a watched pass uses the supplied ordinary writer.
func WatchedLeaseTransaction(ctx context.Context, db Writer, change func(pgx.Tx) error) error {
	lease, ok := ctx.Value(watchedLeaseKey{}).(watchedLease)
	if !ok {
		return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, change)
	}
	tx, err := BeginFenced(ctx, lease.conn, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollback(ctx, tx)
	if err := lease.owner.check(ctx, tx, lease.name); err != nil {
		return err
	}
	if err := change(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (owner leaseOwner) check(ctx context.Context, observer LeaseReader, name string) error {
	ctx, cancel := context.WithTimeout(ctx, leaseCallTimeout)
	defer cancel()
	var held bool
	if err := observer.QueryRow(ctx, leaseOwnerHeld, advisorystore.LeaseNamespace, name, owner.pid, owner.started).Scan(&held); err != nil {
		return fmt.Errorf("verify ownership of lease %s: %w", name, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("verify ownership of lease %s: %w", name, err)
	}
	if !held {
		return errLeaseOwnerLost
	}
	return nil
}

func (owner leaseOwner) runWatched(ctx context.Context, logger *slog.Logger, observer LeaseReader, name string, pass func(context.Context, func(context.Context) error) time.Time) time.Time {
	passCtx, cancelPass := context.WithCancelCause(ctx)
	defer cancelPass(nil)
	checkOwner := func(ctx context.Context) error {
		if err := context.Cause(passCtx); err != nil {
			return err
		}
		if err := owner.check(ctx, observer, name); err != nil {
			cancelPass(err)
		}
		return context.Cause(passCtx)
	}
	if err := checkOwner(passCtx); err != nil {
		reportFailure(logger, name, "dispatch duty: verify the lease before its pass", err)
		return time.Time{}
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		watchCtx := poolguard.ForConcurrentWorker(passCtx)
		defer close(stopped)
		ticker := time.NewTicker(leaseWatchInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-passCtx.Done():
				return
			case <-ticker.C:
				select {
				case <-stop:
					return
				default:
				}
				if checkOwner(watchCtx) != nil {
					return
				}
			}
		}
	}()
	lastServed := func() time.Time {
		defer func() {
			close(stop)
			<-stopped
		}()
		return pass(passCtx, checkOwner)
	}()
	err := context.Cause(passCtx)
	if err == nil && !lastServed.IsZero() {
		err = checkOwner(passCtx)
	}
	if err != nil {
		reportFailure(logger, name, "dispatch duty: watched pass left its period unserved", err)
		return time.Time{}
	}
	return lastServed
}

func closeLeaseOn(c clock.Clock, logger *slog.Logger, conn *pgx.Conn, name, message string) {
	ctx, cancel := LeaseCallOn(c)
	defer cancel()
	if err := conn.Close(ctx); err != nil {
		reportFailure(logger, name, message, err)
	}
	advisorystore.ReportClosed(conn)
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

func recordPassOn(ctx context.Context, c clock.Clock, logger *slog.Logger, conn *pgxpool.Conn, name string, boundary time.Time, period time.Duration) bool {
	if period <= 0 {
		return true
	}
	ctx, cancel := orReal(c).WithTimeout(ctx, leaseCallTimeout)
	defer cancel()
	if _, err := conn.Exec(ctx, recordPass, PassKey(name, period), boundary, period.Nanoseconds(), name); err != nil {
		logTo(logger).Error("dispatch duty: record the pass", "lease", name, "error", err)
		return false
	}
	return true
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
