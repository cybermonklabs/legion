package evals

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// The loop runs one pass at a time, so the page that serves a person's write, a save of the
// delivery settings or a move of a project's default repository, waits for what the pass is busy
// with when the write commits. Five works of a pass, each up to seconds on a large database,
// therefore yield to such a write, which so waits for a cancel alone: a page's work after its
// settings rewrite (page); each day of a walk in the open (walkBatch), of the delivery walk, whose
// first day of a whole build or of a walk begun again reads every deploy run of the history, and
// of each project's Legion walk; each project's fold of the figures of the days those walks wrote
// (foldWalked); each batch of the rebuild (rebuildBatch), a batch of its walk of a family's day
// rows (rebuildWalk), a batch of a project's figures walk (foldRebuild) and a check run or refold
// run before its flip (verifyQueued); and the flip's first transaction (flipRebuild, T0 below),
// which writes every day row, member, serving record and mark the rebuild staged.
//
//   - A write that waits as a pass begins is one that pass's pages serve, since they read every
//     change committed before them, so the pass takes it from its signal first
//     (RefresherDeps.Writes). Each page takes a write that waits just before it reads the delivery
//     settings, which it then reads whatever page of the pass it is, and it reads the projects'
//     default repositories after them (syncDefaults), so it serves that write too.
//   - A day of a walk in the open, a project's fold of the walked figures, a batch of the rebuild
//     (watchedBatch) and the flip before it would begin T0 each take a write that waits first,
//     whatever the pass has built, and so begin nothing: the pass ends with the walk's days left,
//     the walked figures' cuts marked or the rebuild pending and the walks' batch kept
//     (refreshed.yielded), so the next pass, which the write's own change wakes, serves the write's
//     page first and begins the work again after it. A pass that has held back or rolled back work
//     for a write (yieldToWrite) begins no later walk's day, fold of the walked figures, figures
//     batch or batch of the rebuild (refresh.yields, foldWalked), and no batch of the refold
//     (refoldStaleCuts).
//   - The work runs under a context of its own (watchWrites), which a write that arrives while it
//     runs cancels: pgx ends the statement in flight (it sends Postgres a CancelRequest and closes
//     the connection, so the backend aborts the transaction), and a loop of the work's Go code
//     stops at its next check of the context. A write that arrives after the last statement of the
//     work's last transaction and before its commit is sent rolls that transaction back at its
//     check before the commit (writeWatch.beforeCommit); once the commit is sent, nothing cancels
//     it, and the write waits on the signal for the next take. The pass then ends yielded, and the
//     work runs again in a later pass, after the write's page.
//
// What a cancel loses is safe to do again. T0 and each batch of the rebuild write in one
// transaction, which rolls back whole; what a batch reads and builds in Go before it writes
// nothing. A batch of a walk records the walk's position and the first input days it found
// (eval_rebuild_walks, eval_rebuild_firsts) with its staged rows, a batch of a figures walk the
// walk's position with its staged figures, and a check run its removal of its days from the
// rebuild's queue (dropVerified): so the walks, the queue and the staging stand as they stood
// before it, and the pass, which spends a batch's days of the walks' batch (gapBatch) only once it
// has committed, leaves them to the next pass to build again, the next batch of the batch's scope
// half as long as the one cancelled (gapBatch.sizes, rebuildBatch). A day of a walk in the open
// writes its rows in one transaction, its last, that moves the walk's record past it (walkWrite):
// the days of its batch before it stand, each committed in its own, and the batch records the walk
// at the day rolled back and spends the days before it alone (walkBatch), so the next pass builds
// that day and no day before it again. A project's fold of the walked figures writes them in one
// transaction, which rolls back whole: the projects folded before it stand, each committed, and
// the cuts of it and of each project after it are marked stale, once the watch has ended, for the
// refold to fold again in its budgeted batches (markWalked). A page's watch begins once its
// settings rewrite (syncSettings) has committed, the person's write's own work, which it never
// cancels, and covers syncKept, syncDefaults, apply and commitPage: what apply wrote before the
// cancel, in transactions of its own, the next pass writes again, since it reads the same changes
// from the cursor the page left, which only the page's commit moves.
//
// A page never cancels for a write it serves: a write it took before its read of the settings
// committed before that read. One that committed before the read though its notification reached
// the process after the page's take does cancel it, and the next pass reads the page's changes
// again: that window is the notification's own way from the commit to the process.
//
// The signal carries the notifications of those two writes alone: a save of the delivery settings
// notifies delivery.SettingsChannel (the trigger delivery_settings_changed, on a change of any
// column but its bookkeeping), and a move of a project's default repository notifies
// api.DefaultRepositoryChannel (writeProjectDefaultRepository, in the transaction that moves it).
// No writer of the refresher writes delivery_settings or projects.default_repo, or sends either
// notification: its writes notify delivery.ChangesChannel, which the loop's wake reads and no
// watch does. So no echo of the refresher's own writes cancels its work, and work no person's
// write interrupts runs to its commit. A notification the hub misses while it redials
// (pglisten.Hub) cancels nothing: that write's page waits for the work in flight.

// PersonWrite is one notification of a person's write the refresher's work yields to: the channel
// it came on, its payload (the project whose default repository moved; empty for the delivery
// settings, which are the deployment's), and when the process received it, the moment the write
// is known.
type PersonWrite struct {
	Channel, Project string
	At               time.Time
}

// PersonWrites is the signal of a person's write (RefresherDeps.Writes): a buffer of one, whose
// write waits until a pass takes it, a later write folding into it.
type PersonWrites chan PersonWrite

// NewPersonWrites is an empty signal.
func NewPersonWrites() PersonWrites {
	return make(PersonWrites, 1)
}

// Note is the handler of channel's notifications (pglisten.Hub.Handle): each records a person's
// write of the project its payload names, received now, and never blocks, as a hub handler must
// not. A write already waiting keeps its place and its time, the earlier of the two.
func (w PersonWrites) Note(channel string) func(payload string) {
	return func(payload string) {
		select {
		case w <- PersonWrite{Channel: channel, Project: payload, At: time.Now()}:
		default:
		}
	}
}

// takeWrite takes the person's write that waits on the pass's signal, false where none does.
func (r *refresh) takeWrite() (PersonWrite, bool) {
	select {
	case write := <-r.writes:
		return write, true
	default:
		return PersonWrite{}, false
	}
}

// yieldToWrite records that the pass held back or rolled back work for a person's write: the pass
// is yielded, so its walks and the rebuild's batches stop at their next check (yields), its fold
// of the walked figures folds no further project and marks the cuts of those left (foldWalked),
// and its refold begins no batch (refoldStaleCuts, writeYielded), where a pass an owed wake
// stopped still folds one.
func (r *refresh) yieldToWrite() {
	r.report.yielded, r.writeYielded = true, true
}

// flipAttempts is the loop's count of the first transactions of a rebuild's flip (seeding.flips),
// which their lines log: the rebuild they are of, how many began, how many a person's write rolled
// back, how many times a pass held one back for a write that waited, how many rolled back for a
// definition change queued since the pass verified the rebuild (redefined, definitionsQueued), and
// when the first began.
type flipAttempts struct {
	rebuild                           int64
	began, cancelled, held, redefined int
	first                             time.Time
}

// of is the count of the rebuild rb, begun anew where it counted another.
func (f *flipAttempts) of(rb int64) *flipAttempts {
	if f.rebuild != rb {
		*f = flipAttempts{rebuild: rb}
	}
	return f
}

// begin counts one more first transaction, begun at at, and answers its number, from 1.
func (f *flipAttempts) begin(at time.Time) int {
	if f.began == 0 {
		f.first = at
	}
	f.began++
	return f.began
}

// writeYield is what rolled back a watched work: the person's write, when the work was told to end
// for it (its context cancelled, or its check before the commit taking the write), and the
// statement or step it was sending then.
type writeYield struct {
	write     PersonWrite
	cancelled time.Time
	statement string
}

// errWriteYielded is a watched work's answer, at its check before its commit, to a person's write
// that arrived while it ran.
var errWriteYielded = errors.New("a person's write arrived while the refresher's work ran")

// writeWatch is the watch of one work (watchWrites). statement is what the work sends now, which a
// yield names; yield is set once, by the watch's goroutine or by the check before the commit,
// under mu. done ends the goroutine, which closes exited as it returns.
type writeWatch struct {
	writes    <-chan PersonWrite
	cancel    context.CancelFunc
	done      chan struct{}
	exited    chan struct{}
	once      sync.Once
	mu        sync.Mutex
	statement string
	yield     *writeYield
}

// watchKey is the context key a watched work's context carries its watch under (watchOf).
type watchKey struct{}

// watchWrites answers the work's own context, a child of ctx that carries the watch (watchOf), and
// its watch: until the watch ends, the first person's write that arrives on the pass's signal
// cancels that context, and the watch records it.
func (r *refresh) watchWrites(ctx context.Context) (context.Context, *writeWatch) {
	watched, cancel := context.WithCancel(ctx)
	w := &writeWatch{writes: r.writes, cancel: cancel, done: make(chan struct{}), exited: make(chan struct{})}
	watched = context.WithValue(watched, watchKey{}, w)
	if w.writes == nil {
		close(w.exited)
		return watched, w
	}
	go func() {
		defer close(w.exited)
		select {
		case write := <-w.writes:
			w.yielded(write)
			cancel()
		case <-w.done:
		}
	}()
	return watched, w
}

// watchOf is the watch of the work ctx is the context of (watchWrites), nil where it is none's.
func watchOf(ctx context.Context) *writeWatch {
	w, _ := ctx.Value(watchKey{}).(*writeWatch)
	return w
}

// sending records the statement or step the work sends next; a nil watch records nothing.
func (w *writeWatch) sending(what string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.statement = what
	w.mu.Unlock()
}

// yielded records that write rolls the work back, as of now, at the statement it sends.
func (w *writeWatch) yielded(write PersonWrite) {
	w.mu.Lock()
	w.yield = &writeYield{write: write, cancelled: time.Now(), statement: w.statement}
	w.mu.Unlock()
}

// end ends the watch, once, and answers the write that rolls the work back, nil where none does:
// from its first answer on, no write cancels the work's context, which it leaves as it is, so a
// commit sent under that context runs to its end.
func (w *writeWatch) end() *writeYield {
	w.once.Do(func() {
		close(w.done)
		<-w.exited
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.yield
}

// stop ends the watch (end), releases the work's context, and answers the write that rolls the
// work back, nil where none does.
func (w *writeWatch) stop() *writeYield {
	yield := w.end()
	w.cancel()
	return yield
}

// beforeCommit is the check before the commit of the work's last transaction: it ends the watch,
// and answers errWriteYielded where a write cancelled the work or waits on the pass's signal,
// which it then takes, so the transaction rolls back with its commit not sent. A nil watch, a
// context no watch runs, answers nil.
func (w *writeWatch) beforeCommit() error {
	if w == nil {
		return nil
	}
	w.sending("its check before the commit")
	if w.end() != nil {
		return errWriteYielded
	}
	select {
	case write := <-w.writes:
		w.yielded(write)
		return errWriteYielded
	default:
		return nil
	}
}

// watchLockNamespace is the first key of the watch's lock ("YELD"), the transaction advisory lock
// (watchLockNamespace, 0) that every transaction of a watched page, batch of the rebuild, day of a
// walk in the open or fold of the walked figures takes in share mode as its first statement
// (joinWatch) and holds to its end, so the line a cancel logs can say when Postgres ended the
// transaction the cancel rolled back (watchEnded). No other family of the module's two-key locks
// takes this first key (duty.leaseNamespace lists them). No other transaction takes the lock, so it
// is in no step of the eval tables' lock order (defaults.go): a watched transaction waits for it
// only behind the wait of watchEnded, which holds no other lock, and runs only once the pass's
// watched work has answered, when the pass has no watched transaction open.
const watchLockNamespace int32 = 0x59454C44

// joinWatch takes, in tx, the watch's lock in share mode (watchLockNamespace), where ctx is the
// context of a work a watch with a signal runs (watchOf), and does nothing otherwise.
func joinWatch(ctx context.Context, tx pgx.Tx) error {
	if w := watchOf(ctx); w == nil || w.writes == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared($1, 0)`, watchLockNamespace); err != nil {
		return fmt.Errorf("take the lock of a watched transaction: %w", err)
	}
	return nil
}

// watchEnded waits until every transaction of a watched work has ended (joinWatch), and answers
// when they had: a transaction of its own takes the watch's lock, which Postgres grants once each
// of them has rolled back, which for a statement cancelled in flight is the end of a backend whose
// connection is gone, and rolls back.
func (s *Store) watchEnded(ctx context.Context) (time.Time, error) {
	return s.endedBehind(ctx, "a watched work's transactions", `select pg_advisory_xact_lock($1, 0)`, watchLockNamespace)
}

// flipEnded waits until the transaction that holds the row lock of the rebuild rb has ended, and
// answers when it had: a transaction of its own reads the row for share and rolls back. The flip's
// first transaction takes that lock at its first statement, and Postgres releases it only once
// that transaction has rolled back, which for a statement cancelled in flight is the end of a
// backend whose connection is gone.
func (s *Store) flipEnded(ctx context.Context, rb int64) (time.Time, error) {
	return s.endedBehind(ctx, "the flip's first transaction", `select 1 from eval_rebuilds where id = $1 for share`, rb)
}

// endedBehind runs wait, with arg, in a transaction of its own, which it then rolls back, and
// answers when wait answered: when what it waits behind had ended (watchEnded, flipEnded), which
// what names in its errors.
func (s *Store) endedBehind(ctx context.Context, what, wait string, arg any) (time.Time, error) {
	tx, err := s.database.Pool.Begin(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("begin the wait for the end of %s: %w", what, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, wait, arg); err != nil {
		return time.Time{}, fmt.Errorf("wait for the end of %s: %w", what, err)
	}
	return time.Now(), nil
}

// watchedBatch runs run, one batch of the pass's work that yields to a person's write, a batch of
// the rebuild (rebuildBatch), a day of a walk in the open (walkBatch) or a project's fold of the
// walked figures (foldWalked), under a watch of the pass's signal (watchWrites), and answers
// whether a write ended the pass, and whether it did so by rolling the batch back; fields name the
// batch in the lines it logs. The batch's transaction, where it writes, is its last: it takes the
// watch's lock (joinWatch) and ends with the watch's check before its commit
// (writeWatch.beforeCommit). A write that waits as the batch would begin holds it back: it begins
// nothing, and one line is logged. One that arrives while it runs cancels it, its reads, the loops
// of its builds and its transaction, which rolls back whole at its next statement or at its check
// before the commit, and one line logs the rollback (logRollback). Either way the pass is yielded
// to the write (yieldToWrite). A write the watch took after the batch's last statement, where the
// batch then answered nil, ends the pass the same way, a rollback whose cause is errWriteYielded:
// the batch committed nothing, since its check before the commit answers that error once a write
// has come.
func (r *refresh) watchedBatch(ctx context.Context, run func(context.Context) error, fields ...any) (yielded, rolledBack bool, err error) {
	if write, waits := r.takeWrite(); waits {
		r.yieldToWrite()
		slog.Info("dispatch: the eval day-row refresher held a batch back for a person's write",
			append(fields, "channel", write.Channel, "project", write.Project, "known_ms", msSince(write.At, time.Now()))...)
		return true, false, nil
	}
	began := time.Now()
	watched, watch := r.watchWrites(ctx)
	watch.sending("its reads")
	err = run(watched)
	yield := watch.stop()
	if yield == nil {
		return false, false, err
	}
	if err == nil {
		err = errWriteYielded
	}
	r.logRollback("dispatch: the eval day-row refresher rolled back a batch for a person's write", began, yield, err,
		func() (time.Time, error) { return r.store.watchEnded(ctx) }, fields...)
	return true, true, nil
}

// logRollback logs message, one line of a watched work begun at began that yield rolled back,
// cause its answer, fields first: the pass is yielded to the write (yieldToWrite), and the line
// states the write and how long the rollback took from the moment the write was known (its
// notification reached the process): to the moment the work was told to end (its context
// cancelled, or its check before the commit taking the write), to its answer here (pgx's answer to
// the cancel, which sends Postgres a CancelRequest and closes the connection, or the rollback's),
// and to the end of its rollback on Postgres, which ended answers.
func (r *refresh) logRollback(message string, began time.Time, yield *writeYield, cause error, ended func() (time.Time, error), fields ...any) {
	returned := time.Now()
	r.yieldToWrite()
	known := yield.write.At
	fields = append(fields, "channel", yield.write.Channel, "project", yield.write.Project, "statement", yield.statement,
		"ran_ms", msSince(began, returned), "known_to_cancel_ms", msSince(known, yield.cancelled), "known_to_return_ms", msSince(known, returned))
	if at, err := ended(); err != nil {
		fields = append(fields, "known_to_rollback_ms", "unknown", "rollback_wait_error", err.Error())
	} else {
		fields = append(fields, "known_to_rollback_ms", msSince(known, at))
	}
	slog.Info(message, append(fields, "error", cause.Error())...)
}

// msSince is the milliseconds from from to to, to the microsecond.
func msSince(from, to time.Time) float64 {
	return float64(to.Sub(from).Microseconds()) / 1000
}
