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

// Leases is the slice of a connection pool a lease needs, named here so this package depends on no
// store: *pgxpool.Pool satisfies it, and the one the server passes is a reservation of its lease
// pool (LeasePoolName, store.LeaseCallers.For), a pool of its own so a pass that runs for minutes
// holds none of the shared pool's connections.
type Leases interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

// LeasePoolName names the server's lease pool: the pool a periodic maintenance loop takes the
// connection it holds its lease on from, so that only one process runs each pass (Exclusive). The
// lease is a session-level advisory lock, so it lives on one connection for the length of the pass
// and dies with it; a connection of the shared pool held that long would be one fewer for every
// request, and a pass that then read through the shared pool - which is what a pass does - would
// be a caller holding two of its connections (poolguard.ErrNestedAcquire). The intakes - the delivery
// intakes and the Legion state intake - and the keyword fill take and renew their holds here too
// (Hold), so a renewal never waits behind a request for a shared connection, and the keyword fill
// writes its batches here beside its hold. cmd/dispatch declares the pool as a store.Purpose of
// this name and LeasePoolSize, and hands it out only as reservations (store.NewLeaseCallers).
const LeasePoolName = "loop leases"

// LeasePoolSize bounds the lease pool (LeasePoolName): the pool the once-overall leases
// (Exclusive), the intakes' holds (Hold: the two delivery intakes', the Legion state intake's and
// the CI intake's) and the keyword fill's hold are taken on, and the keyword fill's batches run on.
// The requirement is one connection per caller that can be using one at the same moment, and it is
// a caller and not a lease or a hold that needs one.
//
// Exclusive takes its connection before it learns whether the lease is held, so a pass that skips
// because the other process holds the lease holds a connection for that round trip too.
// Thirty-three names are leased. The fourteen timer loops also record each pass in duty_passes
// (migration 0115), in a row per lease and period:
//   - delivery-reconcile: the delivery reconcile.
//   - architecture-import: the architecture import.
//   - webhook-redelivery: the GitHub webhook redelivery sweep.
//   - ci-reconcile: the CI reconcile pass (cireconcile.Lease), beside the redelivery sweep in
//     what it recovers.
//   - document-compaction: the hourly document compaction sweep
//     (docs.Service.RunCompactionSweep), first tick at start, with or without NATS.
//   - block-index: the block-index reconciliation.
//   - refs-forms-one-source: the reference forms drain (docs.RefsFormsLease), at the block index's
//     pace, on a goroutine of its own, one lease for its five live queues and two bootstrap
//     queues and one pass of each active queue per tick.
//   - search-term-stats: the term-statistics refresh.
//   - issue-ask-repair: the repair of closed and reopened issues' asks (api.RunIssueAskRepair).
//   - suggestion-outcomes: the keyed writes' maintenance sweep (api.RunMaintenanceSweep).
//   - settlement-resumption: the document settlement resumption
//     (docs.Service.RunSettlementResumption).
//   - server-processes: the server process registry's prune (processes.RunPrune).
//   - text-tree-fill: the display tree fill (texttreefill.Run, texttreefill.fillLease).
//   - hnsw-freeze: the HNSW freeze (hnswfreeze.Lease).
//
// The three leased woken loops bring those loops' names to seventeen:
//   - reference-excerpts: the reference-excerpt reconciliation.
//   - edit-notices: the edit-notice sweep.
//   - legion-facts: the per-issue Legion facts (legionfacts.Lease), a pass on each of its three feeds' wakes,
//     one PassRetry after a pass that failed and one soon after a pass whose safe horizon held an
//     event back.
//
// The other leased names are:
//   - ci-verify: the CI verify loop (cireconcile.VerifyLease), taken only by a pass that lists a
//     request to answer, beside a reconcile pass that holds its own for minutes.
//   - delivery-consumer-delivery-events, delivery-consumer-delivery-jobs and
//     delivery-consumer-legion-state-events: one per durable for its intake's take-over
//     (delivery.consumerLease), the two delivery durables and the Legion state intake's
//     legion-state-events.
//   - embeddings-project-key-fill: the embeddings project_key fill
//     (api.RunEmbeddingProjectKeyFill).
//   - meaning-vectors-fill: the meaning vector fill (api.RunMeaningVectorsFill).
//   - search-items-fill: the search items fill (api.RunSearchItemsFill), then the BM25 counts fill
//     (api.RunBM25CountsFill), which its caller runs once that fill's loop has returned.
//   - search-word-counts-fill: the search word counts' walk (api.RunSearchWordCountsFill), which
//     the same caller runs once the BM25 counts fill has returned, so the one caller is inside one
//     of the two names at a time.
//   - parent-status-repair-once-ready, retire-plain-refresh-tokens, restore-decided-wordings and
//     fill-review-content-hashes: the four sequential boot repairs (bootRepairJobs in
//     cmd/dispatch), which share one caller.
//   - merge-window-reconcile: the merge window reconcile (delivery.WindowReconcile).
//   - merge-window-github-readiness-repair: event-driven reads that can run while a census holds its lease.
//   - merge-window-github-readiness-sweep: the independent completeness census and check reads.
//   - merge-window: the merge window's evaluator (mergewindow.Run).
//
// Each name has one caller; each intake takes its own durable's name from its own goroutine,
// so each of them can be inside Exclusive at once.
// The embeddings, meaning vector and search items fills are not loops of a cadence: each runs
// until its progress row reads done. Each holds a connection for its pass and retries after a
// failed or skipped pass; the meaning fill can pause while an operator takes a backup. Each
// connection goes back once its pass is done, so each fill is counted like any other caller.
// The search items worker (api.RunSearchItemsWorker) is not among them: it takes no
// lease, since the transaction lock each of its batches and each of the fill's batches takes
// serialises them by itself. Nor is the suggestion outcome sweep: it takes no lease, since the
// cursor row each of its pages holds for update serialises two processes by itself
// (api/suggestion_outcomes.go).
//
// The check states settler (api's runCheckStates) is one caller too, with leases of a name per
// issue rather than one name: each settle of an issue holds that issue's lease
// (check-states:<issue>) on a connection of this pool while its computation reads through the
// shared pool, which a connection of the shared pool held that long could not do
// (poolguard.ErrNestedAcquire). Its passes run one at a time on its one goroutine, the pass after
// each LISTEN of the process's hub that settles a mark whose notification no process received
// among them, so one connection serves it.
//
// Each of the three take-over intakes holds its durable's hold, every statement of which runs alone
// on a connection of this pool. Two can be in flight per intake at once: the hold's renewal
// goroutine (Hold's renew, every 5 s, each bounded by the renew interval), and the intake's own
// goroutine (HoldToken, TryHold, SetToken, Release, one at a time), whose SetToken runs inside the
// take-over beside its lease's connection. That is six more callers. The CI copy, receipt, and
// repair holds each have two callers: renewal and the intake goroutine, with no take-over
// (delivery.ReserveCIIntakeLeases).
//
// The keyword fill (textversions.Run) holds a hold of its own, search-text-versions-fill, for as
// long as its process fills the keyword table. Its own goroutine takes and releases the hold and
// runs the fill's batches and reads on this pool, one statement or one batch's transaction at a
// time, and the hold's renewal goroutine renews it beside them, so a renewal never waits behind a
// batch: that is two more callers (textversions.ReserveLeases).
//
// LeasePoolSize is exactly those callers: the headroom is zero. A renewal that waited
// for a connection behind a compaction pass, which holds its lease for minutes, would see its hold
// reported lost at the loss deadline and the durable's delivery stop, so the next caller added
// here - a leased loop, or another hold - takes a connection of its own in this count. They
// cannot come from the shared pool: a lease is held for the whole pass, which is minutes for the
// compaction, and the shared pool's store.SharedPoolSize connections are what every request reads
// through. The document compaction holds only its lease here: each document it compacts reads and
// writes on the compaction pool (docs.CompactionPurpose).
//
// The Legion state intake (legion.Intake) is three of those callers - its durable's consumer
// lease, its hold's statements and its hold's renewal (legion.ReserveLeases) - the keyword fill's
// hold two more, the CI verify loop one more, the reference forms drain one more, the per-issue
// Legion facts one more, the merge window reconcile one more, the merge window's evaluator one
// more, the search items fill one more, the meaning vector fill one more, the check states settler
// one more, the HNSW freeze one more, the four sequential boot repairs one more, the three CI
// intake holds and renewals six more, and the push sender's hold and renewal two more
// (push.ReserveLeases). The parent status repair before a process serves uses issue owner locks
// instead of a lease. The merge window readiness repair and sweep reserve two more leases. The
// HNSW freeze also opens one direct work connection (hnswfreeze.Connections), so a serving process
// opens at most 138 connections (testlimits.ConnectionsPerProcess, including the health probe's
// retirement allowance, which store.SharedPoolSize gives up). Count serving, surge and terminating
// pods and other clients together, and read SHOW max_connections before changing a deployment's
// replica or roll limits, as store.SharedPoolSize's note says.
//
// Nothing counts the callers by hand. Each of them reserves one of these connections by name
// before the server starts any of its loops, whether or not this configuration runs that loop
// (store.LeaseCallers.For, cmd/dispatch/startup_leases.go), and the server refuses to serve unless the
// reservations are exactly LeasePoolSize (store.LeaseCallers.Complete). So a leased loop or a hold
// added without a connection here, and a connection added here without a caller, stops the
// process at its start rather than leaving a renewal to wait behind a pass that runs for
// minutes.
//
// The check sees only callers that reserve a name. store.LeaseCallers.For hands every name the same
// pool, so a goroutine added inside a caller that has reserved already, and one reservation passed
// to a second consumer, take a connection nothing counted, and the count still matches: each
// caller that can hold a connection while another does needs a reservation of its own.
const LeasePoolSize = 46

// LeasePoolMinSize is the fewest connections the lease pool serves its callers with, the floor a
// test process's connection budget scales it to (store.Purpose.MinSize): an intake's take-over
// holds its consumer lease's connection while its SetToken takes a second, and the three intakes -
// the two delivery intakes and the Legion state intake, which runs with or without the GitHub App -
// take their durables over independently, so three connections can be held while all three
// take-overs wait for a fourth. Every other caller, the CI intake's hold among them, holds one at a
// time.
const LeasePoolMinSize = 4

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

func recordPassOn(c clock.Clock, logger *slog.Logger, conn *pgxpool.Conn, name string, boundary time.Time, period time.Duration) {
	if period <= 0 {
		return
	}
	ctx, cancel := LeaseCallOn(c)
	defer cancel()
	if _, err := conn.Exec(ctx, recordPass, passKey(name, period), boundary, period.Nanoseconds(), name); err != nil {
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
