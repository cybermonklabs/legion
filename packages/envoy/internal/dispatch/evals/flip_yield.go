package evals

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// A rebuild's flip begins with one short transaction (flipRebuild, T0 below), which writes every
// day row, member, serving record and mark the rebuild staged, and on a large database runs for
// seconds. The loop runs one pass at a time, so the page that serves a person's write, a save of
// the delivery settings or a move of a project's default repository, waits for the pass T0 runs
// in. T0 therefore yields to such a write:
//
//   - A write that waits as a pass begins is one that pass's pages serve, since they read every
//     change committed before them, so the pass takes it from its signal first
//     (RefresherDeps.Writes). The pass that would begin T0 then takes a write that came since: it
//     begins no T0, and ends with the rebuild pending and the walks' batch kept
//     (refreshed.yielded), so the next pass, which the write's own change wakes, serves the
//     write's page first and begins T0 after it.
//   - T0's statements run under a context of their own (watchWrites), which a person's write that
//     arrives while they run cancels: pgx ends the statement in flight (it sends Postgres a
//     CancelRequest and closes the connection, so the backend aborts the transaction), and T0
//     rolls back whole. A write that arrives after T0's last statement and before its commit is
//     sent rolls T0 back at its check before the commit (flipWatch.beforeCommit); once the commit
//     is sent, nothing cancels it. The pass then ends as one that held T0 back does, and T0 runs
//     again in a later pass, after the write's page. The write waits for the cancel alone.
//
// The signal carries the notifications of those two writes alone: a save of the delivery settings
// notifies delivery.SettingsChannel (the trigger delivery_settings_changed, on a change of any
// column but its bookkeeping), and a move of a project's default repository notifies
// api.DefaultRepositoryChannel (writeProjectDefaultRepository, in the transaction that moves it).
// No writer of the refresher writes delivery_settings or projects.default_repo, or sends either
// notification: its writes notify delivery.ChangesChannel, which the loop's wake reads and T0
// never does. So no echo of the refresher's own writes cancels T0, and a T0 no person's write
// interrupts runs to its commit. A notification the hub misses while it redials (pglisten.Hub)
// reaches no T0: that write's page waits for T0's commit.

// PersonWrite is one notification of a person's write a flip's first transaction yields to: the
// channel it came on, its payload (the project whose default repository moved; empty for the
// delivery settings, which are the deployment's), and when the process received it, the moment
// the write is known.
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

// flipAttempts is the loop's count of the first transactions of a rebuild's flip (seeding.flips),
// which their lines log: the rebuild they are of, how many began, how many a person's write rolled
// back, how many times a pass held one back for a write that waited, and when the first began.
type flipAttempts struct {
	rebuild                int64
	began, cancelled, held int
	first                  time.Time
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

// flipYield is what rolled back a first transaction: the person's write, when the transaction was
// told to end for it (its context cancelled, or its check before the commit taking the write), and
// the statement it was sending then.
type flipYield struct {
	write     PersonWrite
	cancelled time.Time
	statement string
}

// errFlipYielded is the first transaction's answer, at its check before its commit, to a person's
// write that arrived while it ran.
var errFlipYielded = errors.New("a person's write arrived during the flip's first transaction")

// flipWatch is the watch of one first transaction (watchWrites). statement is what the
// transaction sends now, which a yield names; yield is set once, by the watch's goroutine or by
// the check before the commit, under mu.
type flipWatch struct {
	writes    <-chan PersonWrite
	cancel    context.CancelFunc
	done      chan struct{}
	watched   chan struct{}
	once      sync.Once
	mu        sync.Mutex
	statement string
	yield     *flipYield
}

// watchWrites answers the first transaction's own context, a child of ctx, and its watch: until
// the watch is stopped, the first person's write that arrives on the pass's signal cancels that
// context, and the watch records it.
func (r *refresh) watchWrites(ctx context.Context) (context.Context, *flipWatch) {
	t0, cancel := context.WithCancel(ctx)
	w := &flipWatch{writes: r.writes, cancel: cancel, done: make(chan struct{}), watched: make(chan struct{})}
	if w.writes == nil {
		close(w.watched)
		return t0, w
	}
	go func() {
		defer close(w.watched)
		select {
		case write := <-w.writes:
			w.yielded(write)
			cancel()
		case <-w.done:
		}
	}()
	return t0, w
}

// sending records the statement the transaction sends next.
func (w *flipWatch) sending(what string) {
	w.mu.Lock()
	w.statement = what
	w.mu.Unlock()
}

// yielded records that write rolls the transaction back, as of now, at the statement it sends.
func (w *flipWatch) yielded(write PersonWrite) {
	w.mu.Lock()
	w.yield = &flipYield{write: write, cancelled: time.Now(), statement: w.statement}
	w.mu.Unlock()
}

// stop ends the watch, once, and answers the write that rolls the transaction back, nil where none
// does: from its first answer on, no write cancels the transaction's context.
func (w *flipWatch) stop() *flipYield {
	w.once.Do(func() {
		close(w.done)
		<-w.watched
		w.cancel()
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.yield
}

// beforeCommit is the transaction's check before its commit: it stops the watch, and answers
// errFlipYielded where a write cancelled the transaction or waits on the pass's signal, which it
// then takes, so the transaction rolls back with its commit not sent.
func (w *flipWatch) beforeCommit() error {
	if w.stop() != nil {
		return errFlipYielded
	}
	select {
	case write := <-w.writes:
		w.yielded(write)
		return errFlipYielded
	default:
		return nil
	}
}

// flipEnded waits until the transaction that holds the row lock of the rebuild rb has ended, and
// answers when it had: a transaction of its own reads the row for share and rolls back. The flip's
// first transaction takes that lock at its first statement, and Postgres releases it only once
// that transaction has rolled back, which for a statement cancelled in flight is the end of a
// backend whose connection is gone.
func (s *Store) flipEnded(ctx context.Context, rb int64) (time.Time, error) {
	tx, err := s.database.Pool.Begin(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("begin the wait for the end of the flip's first transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from eval_rebuilds where id = $1 for share`, rb); err != nil {
		return time.Time{}, fmt.Errorf("wait for the end of the flip's first transaction: %w", err)
	}
	return time.Now(), nil
}

// msSince is the milliseconds from from to to, to the microsecond.
func msSince(from, to time.Time) float64 {
	return float64(to.Sub(from).Microseconds()) / 1000
}
