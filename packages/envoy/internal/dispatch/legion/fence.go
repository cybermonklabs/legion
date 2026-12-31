package legion

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// Fence is one project's fence: Epoch is 0, and RaisedAt and RaisedBy nil, where no raise set it.
// It is not the generation of the intake's hold (duty.Fence), under which this package's intake applies what it reads.
type Fence struct {
	Project  string
	Epoch    int64
	RaisedAt *time.Time
	RaisedBy *string
}

// The two advisory-lock namespaces of the fence, each a first key of its own in the module's
// two-key lock space.
const (
	// FenceGateNamespace is the first key of a project's fence gate ("FENC"), its second the
	// hashtext of the project's key. A daemon write's transaction that wrote holds it shared from
	// its step to its commit (TransactionStep), and a raise to a higher epoch holds it exclusively
	// (RaiseFence), so that raise waits for every transaction that passed its check under an older
	// epoch and took the gate before it. A transaction lock: it ends with the transaction, and it
	// writes nothing to the heap. A raise can wait behind a writer that holds the gate while that
	// writer waits for a lock its commit takes, up to RaiseLockTimeout. The controller's
	// publication and a write the controller rule admits each take the project's owner lock before
	// the gate, so no wait closes a cycle through project_controllers. Two projects whose keys hash
	// to one value share a gate: their writers hold it together, a raise of either waits for the
	// writers of both, and a writer of either that asks for the gate while a raise waits for it
	// queues behind that raise.
	FenceGateNamespace = advisorystore.FenceGateNamespace
	// FenceActivationNamespace and FenceActivationKey are the two keys of the fence's activation
	// lock ("FENA", 0): a raise to a higher epoch takes it shared before it reads the registry for
	// a process of a build that does not check the fence (processes.EarlierFenceBuilds), and the
	// database's trigger on server_processes takes it exclusively for the registration of such a
	// process, one with no row in server_process_fence_protocols at 1
	// (public.legion_fence_activation, which spells the keys again), so the two never both pass on
	// what the other has not committed. Raises of two projects take it shared together and wait on
	// each other for it only where such a registration waits for it between them: PostgreSQL queues
	// a new shared request behind a waiting exclusive one, so a raise that comes later waits behind
	// that registration, which waits for the raise that holds the lock, and the later raise waits
	// up to RaiseLockTimeout.
	FenceActivationNamespace = advisorystore.FenceActivationNamespace
	FenceActivationKey       = advisorystore.FenceActivationKey
)

// The SQLSTATEs with which the trigger of migration 20261208055908 refuses the registration of a
// process of a build that does not check the fence (one that registered no row in
// server_process_fence_protocols at 1), in the class LF, which none of PostgreSQL's takes:
// SQLStateActivationIsolation for one at an isolation level other than read committed, whatever
// the fences, and SQLStateActivationBesideAFence for one while any fence stands, its message naming
// the first fence by project.
const (
	SQLStateActivationIsolation    = "LF001"
	SQLStateActivationBesideAFence = "LF002"
)

// RaiseLockTimeout bounds each lock wait of a raise (RaiseFence): the activation lock, the gate and
// the fence's row. It is the lock wait Dispatch gives a migration's statements (pgmigrate.LockTimeout,
// spelled again here). A raise whose wait
// outlasts it answers ErrFenceBusy.
const RaiseLockTimeout = 5 * time.Second

// StaleEpochError is a daemon write's transaction refused because its project's fence stands above
// the write's epoch. The API answers it 409 STALE_EPOCH where it reaches the handler as the write's
// own refusal.
type StaleEpochError struct {
	Project string
	Epoch   int64
	Fence   int64
}

func (e *StaleEpochError) Error() string {
	return fmt.Sprintf("the Legion fence of %s stands at epoch %d, above this write's epoch %d: a newer daemon leader of the project raised it",
		e.Project, e.Fence, e.Epoch)
}

// ErrFenceIsolation is a daemon write's transaction that wrote at an isolation level other than
// read committed, where the fence's check cannot hold: its read of the fence would read the
// transaction's snapshot, which can be older than a raise that committed while it waited for the
// gate. A FenceIsolationError, which names the level, is it (errors.Is). The API answers it 500
// where it reaches the handler as the write's own refusal.
var ErrFenceIsolation = errors.New("a Legion daemon's write wrote in a transaction at an isolation level other than read committed, where the fence's check cannot hold")

// FenceIsolationError is ErrFenceIsolation for one transaction: the project whose fence refused it
// and the isolation level it ran at, as transaction_isolation names it.
type FenceIsolationError struct {
	Project string
	Level   string
}

func (e *FenceIsolationError) Error() string {
	return fmt.Sprintf("the Legion fence of %s refused a transaction that wrote at %s: the fence's check holds only at read committed",
		e.Project, e.Level)
}

// Is makes a FenceIsolationError ErrFenceIsolation.
func (e *FenceIsolationError) Is(target error) bool { return target == ErrFenceIsolation }

// FenceNotCheckedError is a raise refused because a server process of a build that does not check
// the fence may still serve: Processes is each row of the registry whose process registered no
// fence protocol (processes.EarlierFenceBuilds), live or not yet pruned. The fence is left as it
// stood. The API answers it 503 FENCE_NOT_CHECKED.
type FenceNotCheckedError struct {
	Project   string
	Epoch     int64
	Processes []processes.EarlierFenceBuild
}

func (e *FenceNotCheckedError) Error() string {
	named := make([]string, 0, len(e.Processes))
	for _, p := range e.Processes {
		named = append(named, fmt.Sprintf("%s (%s, last heartbeat %s)", p.ID, p.Build(), p.HeartbeatAt.UTC().Format(time.RFC3339)))
	}
	return fmt.Sprintf("the Legion fence of %s was not raised to %d: %d server process(es) of a build that does not check the fence may still serve: %s; "+
		"a raise is refused until each has stopped and its row has left the registry",
		e.Project, e.Epoch, len(e.Processes), strings.Join(named, ", "))
}

// ErrFenceBusy is a raise whose wait for one of its locks outlasted RaiseLockTimeout: a daemon
// write's transaction or another raise held the gate, or a registration held the activation lock
// or waited for it, for longer. The raise changed nothing. The API answers it 503 FENCE_BUSY.
var ErrFenceBusy = errors.New("the raise of the Legion fence waited longer than its bound for a lock")

const selectFence = `select epoch, raised_at, raised_by from legion_fences where project_key = $1`

// ReadFence is project's fence, read in one statement through db, the pool or a transaction a
// caller holds: no row is a fence of 0, with no time and no raiser.
func ReadFence(ctx context.Context, db store.Queryer, project string) (Fence, error) {
	fence := Fence{Project: project}
	var raisedAt time.Time
	var raisedBy string
	err := db.QueryRow(ctx, selectFence, project).Scan(&fence.Epoch, &raisedAt, &raisedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return fence, nil
	}
	if err != nil {
		return Fence{}, fmt.Errorf("read the Legion fence of %s: %w", project, err)
	}
	fence.RaisedAt, fence.RaisedBy = &raisedAt, &raisedBy
	return fence, nil
}

const (
	fenceStepGate = `
		select state.wrote, state.isolation,
			(case when state.wrote and state.isolation = 'read committed'
				then pg_advisory_xact_lock_shared($1, hashtext($2::text)) end) is not null as gated
		from (select txid_current_if_assigned() is not null as wrote,
			current_setting('transaction_isolation') as isolation) as state`
	fenceStepRead = `select coalesce((select epoch from legion_fences where project_key = $1), 0)`
)

// The outcomes TransactionStep counts a transaction that wrote by, as the API's counter of the
// fence's checks names them under check="transaction"; the API's first check counts OutcomePassed
// and OutcomeStaleEpoch under check="request" too.
const (
	OutcomePassed     = "passed"
	OutcomeStaleEpoch = "stale_epoch"
	OutcomeIsolation  = "isolation"
)

// TransactionStep is the step of the Legion fence that each transaction opened on the context of a
// daemon write of project at epoch, other than the raise of the fence, takes before its COMMIT
// (store.WithFenceStep): epoch is the write's Legion-Epoch, 0 for a write that names none. A
// transaction that wrote nothing, a read-only snapshot inside the write among them, commits as it
// would with no step, and is counted nowhere.
// A transaction that wrote is judged so, at read committed on the fence read after the gate, which
// it holds shared to its commit:
//
//   - at an isolation level other than read committed it is refused (*FenceIsolationError, which
//     is ErrFenceIsolation), counted OutcomeIsolation, whatever its epoch, and logged with the
//     project, the write's epoch, the fence and the level: where it reaches the handler as the
//     write's own refusal, the API answers it 500 and logs nothing of it, since a handler's error
//     can carry a caller's words;
//   - below the fence it is refused (*StaleEpochError), counted OutcomeStaleEpoch and handed to
//     count with that refusal, whose project, epoch and fence the API's refusal line names;
//   - at or above it, it is counted OutcomePassed, and testAfterGate, when not nil, runs then,
//     with the gate held and before the step returns: a test's barrier between the step and the
//     COMMIT.
//
// The wait for the gate lifts the session's default statement_timeout and keeps any bound the
// transaction set of its own (store.QueueLockWait).
//
// A refusal rolls the transaction back before its COMMIT (store.BeforeCommitError). "Wrote"
// is txid_current_if_assigned() alone, so a transaction that only took a row lock (SELECT ... FOR
// UPDATE) counts as one that wrote: a read-only snapshot cannot take one. count, which may be nil,
// is called once for each transaction that wrote and whose step read the fence, with its outcome
// and, for OutcomeStaleEpoch alone, the refusal; a step that fails at the gate or the read (its
// context ended, the database refused it) returns that error and counts nothing.
func TransactionStep(project string, epoch int64, count func(outcome string, stale *StaleEpochError), testAfterGate func()) store.BeforeCommit {
	counted := func(outcome string, stale *StaleEpochError) {
		if count != nil {
			count(outcome, stale)
		}
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		var wrote, gated bool
		var isolation string
		var fence int64
		batch := &store.LockBatch{}
		store.QueueLockWait(batch, "", fenceStepGate, FenceGateNamespace, project).QueryRow(func(row pgx.Row) error {
			if err := row.Scan(&wrote, &isolation, &gated); err != nil {
				return fmt.Errorf("take the Legion fence's gate of %s: %w", project, err)
			}
			return nil
		})
		batch.Queue(fenceStepRead, project).QueryRow(func(row pgx.Row) error {
			if err := row.Scan(&fence); err != nil {
				return fmt.Errorf("read the Legion fence of %s: %w", project, err)
			}
			return nil
		})
		if err := store.SendBatch(ctx, tx, batch); err != nil {
			return fmt.Errorf("check the Legion fence of %s: %w", project, err)
		}
		switch {
		case !wrote:
			return nil
		case !gated:
			counted(OutcomeIsolation, nil)
			slog.Error("dispatch: a Legion daemon's write wrote at an isolation level the fence does not check, and was rolled back",
				"project", project, "epoch", epoch, "fence", fence, "isolation", isolation)
			return &FenceIsolationError{Project: project, Level: isolation}
		case fence > epoch:
			stale := &StaleEpochError{Project: project, Epoch: epoch, Fence: fence}
			counted(OutcomeStaleEpoch, stale)
			return stale
		}
		counted(OutcomePassed, nil)
		if testAfterGate != nil {
			testAfterGate()
		}
		return nil
	}
}

// RaiseResult is what a raise did: whether it moved the fence, and the fence as the raise leaves
// it. A raise refused after its read at once answers that read's fence beside its error, for its
// caller's log.
type RaiseResult struct {
	Raised bool
	Fence  Fence
}

// RaiseHooks are a test's barriers and failure observer in a raise (RaiseFence); each may be nil.
// BeforeLocks runs after the initial read and before BeginTx; AfterGate holds the gate before
// commit. SetupFailed identifies errors originating in the initial read, transaction start,
// activation setup or registry read, excluding lock-timeout refusals and gate or post-gate errors.
type RaiseHooks struct {
	BeforeLocks func()
	AfterGate   func()
	SetupFailed func(error)
}

func (h RaiseHooks) setupFailed(err error) {
	if err == nil || h.SetupFailed == nil {
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return
	}
	h.SetupFailed(err)
}

const (
	raiseLockTimeout = `select set_config('lock_timeout', $1, true)`
	raiseWrite       = `
		insert into legion_fences (project_key, epoch, raised_at, raised_by) values ($1, $2, clock_timestamp(), $3)
		on conflict (project_key) do update
			set epoch = excluded.epoch, raised_at = excluded.raised_at, raised_by = excluded.raised_by
			where legion_fences.epoch < excluded.epoch
		returning epoch, raised_at, raised_by`
)

// RaiseFence raises project's fence to epoch, as the session by, and answers the fence as it leaves
// it. It first reads the fence with no lock: a raise to an epoch at or below it is answered at once
// with that fence and changes nothing (Raised false), since a fence it reads was written by a raise
// that had waited.
//
// Any other raise runs one transaction at read committed, each of whose lock waits is bounded at
// RaiseLockTimeout, in this order:
//
//   - the activation lock, shared (FenceActivationNamespace), and then the registry: any process
//     of a build that does not check the fence (processes.EarlierFenceBuilds), live or not yet
//     pruned, refuses the raise (*FenceNotCheckedError);
//   - the project's gate, exclusively (FenceGateNamespace), which waits for every daemon write's
//     transaction that holds it shared;
//   - the fence, read again, and then the raised epoch, written where it is above it: where a raise
//     to that epoch or above committed while this one waited, it changes nothing and answers the
//     fence as it stands (Raised false);
//   - the commit.
//
// A wait that outlasts its bound (55P03 lock_not_available) answers ErrFenceBusy, and the raise
// changes nothing. A raise of one project takes no lock of another's, but a gate two projects'
// keys share. RaiseFence is the one writer of legion_fences outside the migrations and
// tests.
func RaiseFence(ctx context.Context, pool *store.Pool, project string, epoch int64, by string, hooks RaiseHooks) (RaiseResult, error) {
	read, err := ReadFence(ctx, pool, project)
	hooks.setupFailed(err)
	if err != nil {
		return RaiseResult{}, fmt.Errorf("raise the Legion fence of %s to %d: %w", project, epoch, err)
	}
	if epoch <= read.Epoch {
		return RaiseResult{Fence: read}, nil
	}
	if hooks.BeforeLocks != nil {
		hooks.BeforeLocks()
	}
	failed := func(err error) (RaiseResult, error) {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return RaiseResult{Fence: read}, fmt.Errorf("raise the Legion fence of %s to %d: %w: %w", project, epoch, ErrFenceBusy, err)
		}
		return RaiseResult{Fence: read}, fmt.Errorf("raise the Legion fence of %s to %d: %w", project, epoch, err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		hooks.setupFailed(err)
		return failed(fmt.Errorf("begin: %w", err))
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	batch := &pgx.Batch{}
	bound := batch.Queue(raiseLockTimeout, fmt.Sprintf("%dms", RaiseLockTimeout.Milliseconds()))
	bound.Fn = queuedFailure("bound its lock waits")
	activation := advisorystore.LockLegionFenceActivation()
	sql, args := activation.SQL()
	taken := batch.Queue(sql, args...)
	taken.Fn = queuedFailure("take the fence's activation lock")
	var locks advisorystore.Batch
	locks.Track(taken, activation)
	if err := locks.Send(ctx, tx, batch).Close(); err != nil {
		hooks.setupFailed(err)
		return failed(err)
	}
	earlier, err := processes.EarlierFenceBuilds(ctx, tx)
	if err != nil {
		hooks.setupFailed(err)
		return failed(err)
	}
	if len(earlier) > 0 {
		return RaiseResult{Fence: read}, &FenceNotCheckedError{Project: project, Epoch: epoch, Processes: earlier}
	}
	if _, err := advisorystore.LockLegionFenceGate(project).Exec(ctx, tx); err != nil {
		return failed(fmt.Errorf("take the fence's gate: %w", err))
	}
	if hooks.AfterGate != nil {
		hooks.AfterGate()
	}
	fence, err := ReadFence(ctx, tx, project)
	if err != nil {
		return failed(err)
	}
	raised := epoch > fence.Epoch
	if raised {
		var raisedAt time.Time
		var raisedBy string
		if err := tx.QueryRow(ctx, raiseWrite, project, epoch, by).Scan(&fence.Epoch, &raisedAt, &raisedBy); err != nil {
			return failed(fmt.Errorf("write the fence: %w", err))
		}
		fence.RaisedAt, fence.RaisedBy = &raisedAt, &raisedBy
	}
	if err := tx.Commit(ctx); err != nil {
		return failed(fmt.Errorf("commit: %w", err))
	}
	return RaiseResult{Raised: raised, Fence: fence}, nil
}

func queuedFailure(what string) func(pgx.BatchResults) error {
	return func(results pgx.BatchResults) error {
		if _, err := results.Exec(); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
}
