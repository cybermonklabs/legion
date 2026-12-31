package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// BackgroundStepNames are the steps that run with Pool.InBackground, as the counts name them.
// InBackground refuses each other name, since the counts could not tell which step it is.
var BackgroundStepNames = []string{
	"block-index", "check-states", "decisions", "deleted-room", "delivery-sweep", "deploy-fan-out",
	"deployed-event", "edit-notices", "event-cursor", "graph-repair", "issue-ask-repair",
	"item-blocks", "item-windows", "merge-bot-tell", "parent-statuses", "pull-request-close",
	"pull-request-heads", "reference-excerpts", "references", "relay-intents", "role-copies",
	"search-windows", "stale-excerpts", "stored-attribution",
}

// BackgroundStep is one transaction of the server's own work that locks owners (Pool.InBackground).
//
// Name is the step in the counts, one of BackgroundStepNames. Subject is what it works on, such as a
// document's id: it goes in the log alone, and tells which ends at the limit are in a row. GiveWay is
// how long the step lets each write go before it, and Hold is how long it may keep its locks, from
// the first of them to the end of its commit. Its work is stopped a tenth of Hold before that, at
// most half a second, so that the commit fits. Zero is the time in TurnLimits, and less than zero is
// no time to give way, and no limit to hold. OutsidePlaces takes the step's wait at a lock in
// Postgres out of TurnLimits.Places: it is for a loop that runs one step at a time, and for a pass
// that runs once.
//
// Opening does what BeginInTurn's opening does. most is how many owners it may lock, and zero is as
// many as it wants. It shrinks each time the step does not get all its locks, so a step that can
// leave owners to its next run does so, and one that cannot ignores it. Work does the rest. It may
// end tx itself. InBackground commits a transaction that Work leaves open without an error, and
// rolls each other one back.
//
// Completes tells, after a run that ended without an error, whether the step is done with its
// subject. While it is not, the next end at the limit is still in a row with those before it. A step
// with none is done after each such run.
type BackgroundStep struct {
	Name          string
	Subject       string
	GiveWay       time.Duration
	Hold          time.Duration
	OutsidePlaces bool
	Options       pgx.TxOptions
	Opening       func(ctx context.Context, tx pgx.Tx, most int) error
	Work          func(ctx context.Context, tx pgx.Tx) error
	Completes     func() bool
}

// OwnersOfFirst answers how many of the first rows a step may work on that may lock most owners
// (BackgroundStep.Opening), and which owners those rows have. rows holds the owner of each row, and
// the zero Owner for a row without one.
func OwnersOfFirst(rows []Owner, most int) (taken int, owners []Owner) {
	held := map[Owner]struct{}{{}: {}}
	for _, owner := range rows {
		if _, found := held[owner]; !found {
			if most > 0 && len(owners) == most {
				break
			}
			held[owner] = struct{}{}
			owners = append(owners, owner)
		}
		taken++
	}
	return taken, owners
}

// HoldEndedError is the end of a step that kept its locks for as long as it may
// (BackgroundStep.Hold). Nothing of the step's transaction is stored.
type HoldEndedError struct {
	Step    string
	Subject string
	Limit   time.Duration
	err     error
}

func (e *HoldEndedError) Error() string {
	return fmt.Sprintf("%s of %s kept its locks for its %s and was stopped: %v", e.Step, e.Subject, e.Limit, e.err)
}

func (e *HoldEndedError) Unwrap() error { return e.err }

var errHoldEnded = errors.New("store: the step kept its locks for as long as it may")

const stepWithoutNumber = math.MaxUint64

// InBackground runs one step of the server's own work once it has its turn.
//
// For its first GiveWay the step has no place in the order: it goes only when no write of this
// process waits for a lock of its own, and when another process has one, it asks again later. Then it
// takes its place behind the writes that came before that moment. A step that needs several locks and
// does not have them after TurnLimits.Round begins again with half as many owners, and with one owner
// left it keeps its place. It gives its locks back whenever it has waited TurnLimits.Partial, or
// half of its Hold, with some of them.
//
// Each write that waits when the step gives its locks back, or begins again, and that only the step
// holds up, goes before the step takes one of those locks again. So the step delays such a write by
// one try at most, in this process and in Postgres's line. A write that needs the lock that the step
// waits for keeps its place in the order.
//
// A step that keeps its locks for Hold ends with a HoldEndedError, unless its work lifted the limit
// (LiftHold) or has begun to commit. A step that keeps them for longer than TurnLimits.Hold is
// logged and counted, whatever its own Hold is.
func (p *Pool) InBackground(ctx context.Context, step BackgroundStep) error {
	if !slices.Contains(BackgroundStepNames, step.Name) {
		return fmt.Errorf("store: BackgroundStepNames has no step %q", step.Name)
	}
	if err := p.guard(ctx); err != nil {
		return err
	}
	watchInTurn(p)
	w := &turnWriter{pool: p, queue: p.turns, limits: p.TurnLimits(), options: step.Options, step: &stepWait{step: step}}
	w.opening = func(ctx context.Context, tx pgx.Tx) error { return step.Opening(ctx, tx, w.step.most) }
	tx, err := w.begin(ctx)
	if err != nil {
		return err
	}
	return w.runStep(ctx, tx.(*turnTx))
}

func (w *turnWriter) runStep(ctx context.Context, tx *turnTx) error {
	step, locked := w.step.step, !w.firstHeld.IsZero()
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	tx.limit = &holdLimit{end: func() { cancel(errHoldEnded) }}
	step.Hold = w.stepHold()
	if locked && step.Hold > 0 {
		tx.limit.start(workTime(step.Hold) - time.Since(w.firstHeld))
	}
	defer tx.limit.stop()
	err := step.Work(work, tx)
	if err == nil && !tx.over {
		err = tx.Commit(work)
	}
	if !tx.over {
		_ = tx.Rollback(ctx)
	}
	held := tx.endedAt.Sub(w.firstHeld)
	ended := err != nil && errors.Is(context.Cause(work), errHoldEnded)
	if locked && held > w.limits.Hold {
		w.queue.noteHoldPassed(step, held, w.limits.Hold)
	}
	if ended {
		w.queue.noteHoldEnded(step, held)
		return &HoldEndedError{Step: step.Name, Subject: step.Subject, Limit: step.Hold, err: err}
	}
	if err == nil && (step.Completes == nil || step.Completes()) {
		w.queue.noteStepDone(step)
	}
	return err
}

func (w *turnWriter) stepHold() time.Duration {
	if w.step.step.Hold == 0 {
		return w.limits.Hold
	}
	return w.step.step.Hold
}

func workTime(hold time.Duration) time.Duration {
	return hold - min(hold/10, 500*time.Millisecond)
}

type holdLimit struct {
	mu     sync.Mutex
	timer  *time.Timer
	end    func()
	ended  bool
	lifted bool
}

func (l *holdLimit) start(left time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timer = time.AfterFunc(left, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if !l.lifted {
			l.ended = true
			l.end()
		}
	})
}

func (l *holdLimit) stop() (inTime bool) {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lifted = true
	if l.timer != nil {
		l.timer.Stop()
	}
	return !l.ended
}

// LiftHold takes the limit (BackgroundStep.Hold) off the step that runs in tx. Work calls it before
// it changes something that a rollback does not undo, and goes on only when it answers nil: any
// other answer says that the limit ended the step first.
func LiftHold(tx pgx.Tx) error {
	if turn := turnOf(tx); turn != nil && !turn.limit.stop() {
		return errHoldEnded
	}
	return nil
}

type stepWait struct {
	step   BackgroundStep
	most   int
	rounds int
	began  time.Time
	tries  time.Time
	busy   turnLock

	elsewhere bool
}

func (w *turnWriter) giveWay() time.Duration {
	if w.step.step.GiveWay == 0 {
		return w.limits.GiveWay
	}
	return max(0, w.step.step.GiveWay)
}

func (w *turnWriter) joinStep() *turn {
	w.step.began = time.Now()
	w.step.tries = w.step.began
	t := w.queue.join(nil, nil)
	t.step, t.outside = true, w.step.step.OutsidePlaces
	if w.giveWay() > 0 {
		w.queue.withoutNumber(t)
	}
	return t
}

func (w *turnWriter) roundLeft() (time.Duration, bool) {
	if w.queue.knownCount(w.turn) < 2 {
		return 0, false
	}
	return w.limits.Round - time.Since(w.step.tries), true
}

func (w *turnWriter) awaitStep(ctx context.Context, elsewhere turnLock) (inLine bool, err error) {
	if elsewhere != (turnLock{}) {
		w.step.busy, w.step.elsewhere = elsewhere, true
	} else if busy := w.queue.busiest(w.turn); busy != (turnLock{}) {
		w.step.busy = busy
	}
	if left, ends := w.roundLeft(); ends && left <= 0 {
		if w.step.most == 1 {
			if w.step.elsewhere || w.queue.waitsInMemory(w.turn) {
				w.queue.yield(w.turn)
			}
			w.step.tries, w.step.elsewhere = time.Now(), false
		} else {
			w.nextRound()
		}
		return false, nil
	}
	if w.queue.hasNoNumber(w.turn) {
		left := w.giveWay() - time.Since(w.step.began)
		if left > 0 {
			return false, w.pauseStep(ctx, elsewhere, left)
		}
		w.queue.takeNumber(w.turn)
	}
	left, ends := w.roundLeft()
	var expired <-chan time.Time
	if ends {
		timer := time.NewTimer(left)
		defer timer.Stop()
		expired = timer.C
	}
	if err := w.queue.wait(ctx, w.turn, expired); err != nil {
		if errors.Is(err, errTurnExpired) {
			return false, nil
		}
		return false, err
	}
	if elsewhere == (turnLock{}) {
		return false, nil
	}
	if !elsewhere.rows && w.queue.claimKnown(w.turn, true) {
		return true, nil
	}
	return false, w.pauseStep(ctx, elsewhere, time.Hour)
}

func (w *turnWriter) pauseStep(ctx context.Context, elsewhere turnLock, left time.Duration) error {
	if elsewhere != (turnLock{}) {
		left = min(left, 10*time.Millisecond+rand.N(20*time.Millisecond))
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	if elsewhere != (turnLock{}) {
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := w.queue.wait(ctx, w.turn, timer.C); err != nil && !errors.Is(err, errTurnExpired) {
		return err
	}
	return nil
}

func (w *turnWriter) nextRound() {
	asked := w.queue.knownOwners(w.turn)
	if w.step.most > 0 {
		asked = min(asked, w.step.most)
	}
	w.step.most = max(1, asked/2)
	w.step.rounds++
	if w.step.rounds >= 3 {
		w.queue.noteLongWait(w.step.step, w.step.rounds, w.step.busy, time.Since(w.started))
	}
	w.queue.end(w.turn)
	w.turn = w.joinStep()
}

func (w *turnWriter) partialLeft(locks int) (time.Duration, bool) {
	left, limited := w.roundLeft()
	if w.queue.knownCount(w.turn) < 2 || w.firstHeld.IsZero() && locks < 2 {
		return left, limited
	}
	held := w.limits.Partial
	if hold := w.stepHold(); hold > 0 {
		held = min(held, hold/2)
	}
	if !w.firstHeld.IsZero() {
		held -= time.Since(w.firstHeld)
	}
	if limited {
		held = min(held, left)
	}
	return held, true
}

func (q *turnQueue) withoutNumber(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.number = stepWithoutNumber
}

func (q *turnQueue) hasNoNumber(t *turn) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return t.number == stepWithoutNumber
}

func (q *turnQueue) takeNumber(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.last++
	t.number = q.last
}

func (q *turnQueue) knownCount(t *turn) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(t.known)
}

func (q *turnQueue) knownOwners(t *turn) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	owners := 0
	for lock := range t.known {
		if lock.owner != (Owner{}) {
			owners++
		}
	}
	return owners
}

// holdEndsKept is longer than the longest wait between two tries of a step, 6 h for the excerpts of a
// document that failed before, so that the ends of a step that is still owed stay in a row.
const holdEndsKept = 24 * time.Hour

type holdEnds struct {
	inARow int
	last   time.Time
}

func (q *turnQueue) noteHoldEnded(step BackgroundStep, held time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(q.holdsEnded, func(_ [2]string, ends holdEnds) bool { return now.Sub(ends.last) > holdEndsKept })
	key := [2]string{step.Name, step.Subject}
	ends := holdEnds{inARow: q.holdsEnded[key].inARow + 1, last: now}
	q.holdsEnded[key] = ends
	q.metrics.holdEnded(step.Name, ends.inARow, now)
	slog.Warn("dispatch: a step kept its locks for as long as it may and was stopped",
		"step", step.Name, "subject", step.Subject, "held", held, "limit", step.Hold, "in_a_row", ends.inARow)
}

func (q *turnQueue) noteHoldPassed(step BackgroundStep, held, usual time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.metrics.holdPassed(step.Name)
	slog.Warn("dispatch: a step kept its locks for longer than a step usually may",
		"step", step.Name, "subject", step.Subject, "held", held, "usual", usual, "limit", step.Hold)
}

func (q *turnQueue) noteStepDone(step BackgroundStep) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.holdsEnded, [2]string{step.Name, step.Subject})
}

func (q *turnQueue) noteLongWait(step BackgroundStep, rounds int, busy turnLock, waited time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.metrics.longWait(step.Name)
	slog.Warn("dispatch: a step does not get its locks",
		"step", step.Name, "subject", step.Subject, "busy", busy.name(), "rounds", rounds, "waited", waited)
}
