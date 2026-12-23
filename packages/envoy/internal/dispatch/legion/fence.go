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
)

// The Legion fence (migration 20261202165325_legion_fences): each Legion daemon project has one,
// the highest epoch a daemon leader of the project raised it to, 0 until a raise sets it. A write
// of the project's daemon names its epoch (Legion-Epoch), or none while the fence is 0, and
// Dispatch refuses an epoch below the fence (409 STALE_EPOCH) before the write has any effect, and again
// before each transaction of the write that wrote commits (TransactionStep). A new leader raises
// the fence before its first write (RaiseFence), and the raise returns only once no transaction
// that passed its check under an older epoch can still commit. This file holds the fence's SQL:
// its record, its gate and its activation lock, the transaction step, and the raise.

// Fence is one project's fence: Epoch is 0, and RaisedAt and RaisedBy nil, where no raise set it.
type Fence struct {
	Project string
	Epoch   int64
	// RaisedAt is when the raise that set the fence wrote it, holding the gate, just before its
	// commit, by the database's clock, and RaisedBy the session that raised it.
	RaisedAt *time.Time
	RaisedBy *string
}

// The two advisory-lock namespaces of the fence, each a first key of its own in the module's
// two-key lock space (store.OwnerLockNamespace's list).
const (
	// FenceGateNamespace is the first key of a project's fence gate ("FENC"), its second the
	// hashtext of the project's key, as an owner lock's is. A daemon write's transaction that wrote
	// holds it shared from its step to its commit (TransactionStep), and a raise holds it
	// exclusively (RaiseFence), so a raise waits for every transaction that passed its check under
	// an older epoch. A transaction lock: it ends with the transaction, and it writes nothing to the
	// heap. A writer takes it after each lock it holds before its commit, and after it only the locks
	// its own commit takes: its key's row of request_keys for the commit mark, and the locks its
	// deferred constraint triggers take at its COMMIT. Those are row locks on rows that only the
	// triggers and the server's background fills write, or that the transaction wrote itself; the
	// key-share locks their foreign keys take on referenced rows, which conflict with no lock a
	// request statement takes (none takes FOR UPDATE on, deletes or rekeys an issues row); and the
	// deployment-wide advisory lock priority_members_lock() (migration
	// 20261203101732_priority_members), which the recomputes of priority_members and issue_resolved
	// take exclusive, and the triggers that refresh a member's stored fields and events_session_title
	// take shared through priority_members_lock_shared() (migration
	// 20261206010100_priority_members_fields), or exclusive in a transaction that also queued an
	// exclusive recompute; each batch of the background fills takes it exclusive too. The trigger
	// projects_made_private_reached takes accessrule.SessionOwnerLock locks and writes
	// session_reached_projects as request statements do, but it fires only on a project made private
	// (access.SetVisibility), which no route writes. A writer waiting at the gate and a raise hold
	// none of them, nor any lock that conflicts with one, so a raise waits for none of them, and no
	// wait closes a cycle with a writer; a raise can wait behind a writer that holds the gate while
	// that writer waits for one of them, held by a fill's batch or another writer's commit, up to
	// RaiseLockTimeout. Two projects whose keys hash to one value share a gate: their writers never
	// wait on each other, and a raise of either waits for the writers of both.
	FenceGateNamespace int32 = 0x46454E43
	// FenceActivationNamespace and FenceActivationKey are the two keys of the fence's activation
	// lock ("FENA", 0): a raise takes it shared before it reads the registry for a process of a
	// build that does not check the fence (processes.EarlierFenceBuilds), and the database's
	// trigger on server_processes takes it exclusively for the registration of such a process, one
	// with no row in server_process_fence_protocols at 1 (public.legion_fence_activation,
	// which spells the keys again), so the two never both pass on what the other has not
	// committed. Raises of two projects take it shared together and wait on each other only where
	// such a registration waits for it between them: PostgreSQL queues a new shared request behind
	// a waiting exclusive one, so a raise that comes later waits behind that registration, which
	// waits for the raise that holds the lock, and the later raise waits up to RaiseLockTimeout.
	FenceActivationNamespace int32 = 0x46454E41
	FenceActivationKey       int32 = 0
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
// spelled again here so this package does not take the migration runner). A raise whose wait
// outlasts it answers ErrFenceBusy.
const RaiseLockTimeout = 5 * time.Second

// StaleEpochError is a daemon write's transaction refused because its project's fence stands above
// the write's epoch: a newer daemon leader raised it, so this write's daemon is deposed. The API
// answers it 409 STALE_EPOCH.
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
// gate. A FenceIsolationError, which names the level, is it (errors.Is). The API answers it 500.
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
	Processes []processes.Process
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
// write's transaction or another raise held the gate, or a registration held the activation lock,
// for longer. The raise changed nothing. The API answers it 503 FENCE_BUSY.
var ErrFenceBusy = errors.New("the raise of the Legion fence waited longer than its bound for a lock")

// selectFence is ReadFence's statement: the one row of the project's fence, by its primary key.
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

// The transaction step's two statements, sent in one batch (TransactionStep). The first reads
// whether the transaction wrote (it holds a transaction id) and its isolation level, and takes the
// project's gate shared ($1 FenceGateNamespace, $2 the project) only where it wrote at read
// committed: gated answers whether it did. The second reads the fence. They stay two statements:
// at read committed the second takes its snapshot once the first's wait for the gate has ended, so
// it reads a raise that committed during that wait, which a lock and a read in one statement would
// not (store.LockOwner).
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

// TransactionStep is the step of the Legion fence that each transaction of a daemon write of
// project at epoch takes before its COMMIT (WithTransactionStep): epoch is the write's
// Legion-Epoch, 0 for a write that names none. A transaction that wrote nothing, a read-only
// snapshot inside the write among them, commits as it would with no step, and is counted nowhere.
// A transaction that wrote is judged on the fence read after the gate, held shared to its commit:
//
//   - at an isolation level other than read committed it is refused (*FenceIsolationError, which
//     is ErrFenceIsolation), counted OutcomeIsolation, whatever its epoch, and logged with the
//     project, the write's epoch, the fence and the level: the API answers it 500 and logs nothing
//     of it, since a handler's error can carry a caller's words;
//   - below the fence it is refused (*StaleEpochError), counted OutcomeStaleEpoch and handed to
//     count with that refusal, whose project, epoch and fence the API's refusal line names;
//   - at or above it, it is counted OutcomePassed, and testAfterGate, when not nil, runs then,
//     with the gate held and before the step returns: a test's barrier between the step and the
//     COMMIT.
//
// A refusal is the step's error, which the transaction's Commit returns as it is once it has rolled
// the transaction back, before any COMMIT (store.BeforeCommit); the step hands each error it
// returns to the call its context carries first (WithRefusal). "Wrote" is
// txid_current_if_assigned() alone, so a transaction that only took a row lock (SELECT ... FOR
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
	check := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(fenceStepGate, FenceGateNamespace, project)
		batch.Queue(fenceStepRead, project)
		results := tx.SendBatch(ctx, batch)
		var wrote, gated bool
		var isolation string
		if err := results.QueryRow().Scan(&wrote, &isolation, &gated); err != nil {
			_ = results.Close()
			return fmt.Errorf("take the Legion fence's gate of %s: %w", project, err)
		}
		var fence int64
		if err := results.QueryRow().Scan(&fence); err != nil {
			_ = results.Close()
			return fmt.Errorf("read the Legion fence of %s: %w", project, err)
		}
		if err := results.Close(); err != nil {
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
	return func(ctx context.Context, tx pgx.Tx) error {
		err := check(ctx, tx)
		if refused, _ := ctx.Value(refusalKey{}).(func(error)); refused != nil && err != nil {
			refused(err)
		}
		return err
	}
}

// transactionStepKey carries a daemon write's step of the fence (WithTransactionStep), and
// refusalKey the call that step makes with its refusal (WithRefusal).
type (
	transactionStepKey struct{}
	refusalKey         struct{}
)

// WithTransactionStep returns ctx carrying step, the fence's step of a daemon's write
// (TransactionStep), which the fence's first check (api's fenceDaemonWrites) registers on the
// write's request before the keyed layer registers its commit mark: an ordinary commit step
// (store.WithBeforeCommit) of every transaction opened on ctx, or on a context derived from it,
// which runs it, before the commit mark, once the transaction holds a write that survived. No
// option that a bookkeeping transaction of a daemon write takes removes the fence's check; the
// transactions of admitConditionalEdit and insertRelatedChecks each run it, and under a raise each
// is refused with 409 STALE_EPOCH and stores nothing. insertRelatedChecks' transaction runs the
// step at its commit, as every transaction of the request's that writes a row of its own does.
// admitConditionalEdit's writes only rows the store classes as bookkeeping (store.Bookkeeping),
// which run no commit step, so it runs the step itself before its commit (CheckFence). A transaction
// that holds no surviving write commits no effect, and runs no step. ctx also keeps step for
// TransactionStepOf, so a write of the request's that commits later on a context of its own takes
// the step over (api's retryRecord). A nil step leaves ctx as it is.
func WithTransactionStep(ctx context.Context, step store.BeforeCommit) context.Context {
	if step == nil {
		return ctx
	}
	return context.WithValue(store.WithBeforeCommit(ctx, step), transactionStepKey{}, step)
}

// TransactionStepOf is the fence's step ctx carries (WithTransactionStep), nil where it carries
// none.
func TransactionStepOf(ctx context.Context) store.BeforeCommit {
	step, _ := ctx.Value(transactionStepKey{}).(store.BeforeCommit)
	return step
}

// CheckFence runs the fence's step ctx carries (WithTransactionStep) in tx, with its gate and its
// read, for a transaction of a daemon's write whose commit runs no step: one whose writes the store
// classes as bookkeeping (docs' admitConditionalEdit). Called once tx has written and just before
// its commit, it holds the gate shared to that commit, so a raise refuses the transaction as the
// step refuses one at its COMMIT. A ctx that carries no step, a write of no daemon's, checks
// nothing.
func CheckFence(ctx context.Context, tx pgx.Tx) error {
	if step := TransactionStepOf(ctx); step != nil {
		return step(ctx, tx)
	}
	return nil
}

// WithRefusal returns ctx carrying refused, which the fence's step (TransactionStep), run by the
// Commit of a transaction called with ctx or a context derived from it, calls with each error it
// returns, before it returns it: so while the transaction still holds every lock it took, since its
// Commit rolls it back only once the step has returned (store.BeforeCommit). A caller that moved
// state of its own in memory on the commit's behalf before calling Commit sets it back there, where
// no writer waiting on one of those locks can read it yet: the document ledger sets back the room
// cursors it advanced for the commit (docs' roomCursorMarks). The step reads it from the context it
// runs on, which is its Commit's own.
func WithRefusal(ctx context.Context, refused func(error)) context.Context {
	return context.WithValue(ctx, refusalKey{}, refused)
}

// RaiseResult is what a raise did: whether it moved the fence, and the fence as the raise leaves
// it. A raise refused after its read at once answers that read's fence beside its error, for its
// caller's log.
type RaiseResult struct {
	Raised bool
	Fence  Fence
}

// RaiseHooks are a test's barriers in a raise (RaiseFence); each may be nil. BeforeLocks runs once
// the raise's read at once has found its epoch above the fence, before the raise's transaction
// takes its first lock; AfterGate runs once it holds the gate, between the gate and its commit.
type RaiseHooks struct {
	BeforeLocks func()
	AfterGate   func()
}

// The raise's statements (RaiseFence).
const (
	raiseLockTimeout = `select set_config('lock_timeout', $1, true)`
	raiseActivation  = `select pg_advisory_xact_lock_shared($1, $2)`
	raiseGate        = `select pg_advisory_xact_lock($1, hashtext($2::text))`
	// raiseWrite writes the raised epoch, and changes nothing where the stored fence is at or
	// above it already: the raise reads the fence under the gate first, so it writes only above it.
	// Its time is clock_timestamp(), the time of the write under the gate; now() is the start of
	// the raise's transaction, before its wait for the gate.
	raiseWrite = `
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
// keys share. RaiseFence is the one writer of legion_fences outside the migrations (the
// fencewriter analyzer, under internal/lint).
func RaiseFence(ctx context.Context, pool *store.Pool, project string, epoch int64, by string, hooks RaiseHooks) (RaiseResult, error) {
	read, err := ReadFence(ctx, pool, project)
	if err != nil {
		return RaiseResult{}, fmt.Errorf("raise the Legion fence of %s to %d: %w", project, epoch, err)
	}
	if epoch <= read.Epoch {
		return RaiseResult{Fence: read}, nil
	}
	if hooks.BeforeLocks != nil {
		hooks.BeforeLocks()
	}
	// failed is the raise's answer to err, which names the step that failed: ErrFenceBusy beside
	// it where that step's lock wait outlasted RaiseLockTimeout.
	failed := func(err error) (RaiseResult, error) {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return RaiseResult{Fence: read}, fmt.Errorf("raise the Legion fence of %s to %d: %w: %w", project, epoch, ErrFenceBusy, err)
		}
		return RaiseResult{Fence: read}, fmt.Errorf("raise the Legion fence of %s to %d: %w", project, epoch, err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return failed(fmt.Errorf("begin: %w", err))
	}
	// A no-op once the transaction has committed.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	batch := &pgx.Batch{}
	store.QueueExec(batch, "bound its lock waits", raiseLockTimeout, fmt.Sprintf("%dms", RaiseLockTimeout.Milliseconds()))
	store.QueueExec(batch, "take the fence's activation lock", raiseActivation, FenceActivationNamespace, FenceActivationKey)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return failed(err)
	}
	earlier, err := processes.EarlierFenceBuilds(ctx, tx)
	if err != nil {
		return failed(err)
	}
	if len(earlier) > 0 {
		return RaiseResult{Fence: read}, &FenceNotCheckedError{Project: project, Epoch: epoch, Processes: earlier}
	}
	if _, err := tx.Exec(ctx, raiseGate, FenceGateNamespace, project); err != nil {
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
