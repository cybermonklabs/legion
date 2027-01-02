package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

// BackgroundStepNames are the steps that run with Pool.InBackground, or tell of a long hold with
// Pool.NoteHold and of a stop with Pool.NoteStopped, as the counts name them.
// InBackground refuses each other name, since the counts could not tell which step it is.
var BackgroundStepNames = []string{
	"architecture-sync", "block-index", "check-states", "ci-head-records", "deleted-room", "delivery-sweep",
	"deploy-fan-out", "deployed-event", "edit-notices", "event-cursor", "graph-backfill", "graph-repair",
	"graph-store-copy", "issue-ask-repair", "item-blocks", "item-windows", "link-read-parking",
	"meaning-graph-first-try", "meaning-vector-attach", "merge-bot-tell", "merge-groups", "moved-texts",
	"moved-windows", "parent-pull-request-move", "parent-statuses", "private-projects", "production-deploys",
	"project-order", "project-owners", "pull-request-close", "pull-request-heads", "reference-excerpts", "references",
	"references-rebuild", "repository-branch", "role-copies", "search-windows", "settlement", "stack-lending",
	"staging-half-retirement", "stale-excerpts", "stored-attribution", "tester-wait-notices",
}

// BackgroundStep is one transaction of the server's own work that locks owners (Pool.InBackground).
//
// Name is the step in the counts, one of BackgroundStepNames. Subject is what it works on, such as a
// document's id: it goes in the log alone, and tells which ends at the limit are in a row. All ends of
// a step without one count as in a row. GiveWay is how long the step lets each write go before it, at
// most half of the time that its context has left, and in a pass at most what the steps before it left
// (WithBackgroundPass). Hold is how long it may keep its locks, from
// the first of them to the end of its commit. That time begins anew with each try of its opening. Its
// opening and its work are stopped a tenth of Hold before that, at most half a second, so that the
// commit fits. Zero is the time in TurnLimits, and less than zero is
// no time to give way, and no limit to hold. Wait limits the time until the step has its turn and its
// opening is done, the time in which it gives way included: a step that needs longer ends with
// ErrStepWaited. Zero is no limit, and GiveWay is at most half of Wait too. OutsidePlaces takes the
// step's wait at a lock in Postgres out of TurnLimits.Places: it is for a step that locks many owners in
// one call and for a pass that runs once, not for a loop that runs one step at a time. Settings are sent
// behind the begin of each transaction that the step opens, as Pool.BeginSet sends them.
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
	Wait          time.Duration
	OutsidePlaces bool
	Options       pgx.TxOptions
	Settings      string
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

// ErrStepWaited is the end of a step that did not get its turn within its BackgroundStep.Wait.
var ErrStepWaited = errors.New("store: the step waited for its turn for as long as it may")

var errHoldEnded = errors.New("store: the step kept its locks for as long as it may")

const stepWithoutNumber = math.MaxUint64

type backgroundPassKey struct{}

type backgroundPass struct {
	gaveWay atomic.Int64
	last    atomic.Value
}

// WithBackgroundPass makes the steps that run with the context it returns one pass: together they let
// the writes go first for no longer than one step may (BackgroundStep.GiveWay), and once that time is
// used up each step takes its place in the order at once. Steps that run at once each start with what
// was left then, so together they can give way for up to two times that time. A loop that runs one step
// after another needs it, since each item of the loop waits while a step before it gives way. A step
// with the Subject of the step before it starts that time again: it is the next batch of one item, and
// the writes that waited for the batch before it go first. A step that kept its locks for a tenth of
// TurnLimits.Hold or longer gives the pass as much of that time back, so that those writes also go
// before the next step of another item. A pass within a pass is part of the outer one.
func WithBackgroundPass(ctx context.Context) context.Context {
	if backgroundPassOf(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, backgroundPassKey{}, &backgroundPass{})
}

func backgroundPassOf(ctx context.Context) *backgroundPass {
	pass, _ := ctx.Value(backgroundPassKey{}).(*backgroundPass)
	return pass
}

func (p *backgroundPass) begin(step BackgroundStep) {
	batch := [2]string{step.Name, step.Subject}
	if p.last.Swap(batch) == batch && step.Subject != "" {
		p.gaveWay.Store(0)
	}
}

func (p *backgroundPass) giveBack(held time.Duration) {
	for {
		gave := p.gaveWay.Load()
		if p.gaveWay.CompareAndSwap(gave, max(0, gave-int64(held))) {
			return
		}
	}
}

// InBackground runs one step of the server's own work once it has its turn.
//
// For its GiveWay, or half of the time that ctx has left if that is less, the step has no place in the
// order: it goes only when no write of this process waits for a lock of its own, and when another
// process has one, it asks again later and goes once it has found them free two times in a row: between
// two writes that wait in the other process they are free for a moment. Then it takes its place behind
// the writes that came before that moment. A step that needs several locks and does not have them after
// TurnLimits.Round begins again with half as many owners, and with one owner left it keeps its place.
// Such a step leaves Postgres's line after TurnLimits.Partial, or when it has had some of its locks for
// half of its Hold.
//
// When the step gives its locks back, each write and each other step that waits and that only this
// step holds up goes before the step takes one of those locks again. So such a write waits for one
// try of the step, and not for the lock that the step needs. A write that needs that lock too keeps
// its place in the order. A lock that another turn of this process works under is such a lock for
// one TurnLimits.Round, and then the step keeps its place at all its locks, so that it gets its turn
// while writes of each of them go on.
//
// When the step ends, the steps that wait behind it for one of its locks take their places anew,
// behind the writes that wait then. So such a write waits for no second step of this process.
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
	turnRepeatOf(ctx).leavePlace()
	pass := backgroundPassOf(ctx)
	if pass != nil {
		pass.begin(step)
	}
	w := &turnWriter{pool: p, queue: p.turns, limits: p.TurnLimits(), options: BeginOptions{TxOptions: step.Options, Settings: step.Settings}, step: &stepWait{step: step, pass: pass}}
	w.start = func(ctx context.Context, _ pgx.Tx) (context.Context, func(), error) {
		bounded, end := context.WithCancelCause(ctx)
		w.step.limit = &holdLimit{end: end}
		return bounded, func() { end(nil) }, nil
	}
	w.opening = func(ctx context.Context, tx pgx.Tx) error { return step.Opening(ctx, tx, w.step.most) }
	waiting := ctx
	if step.Wait > 0 {
		var stop context.CancelFunc
		waiting, stop = context.WithTimeoutCause(ctx, step.Wait, ErrStepWaited)
		defer stop()
	}
	tx, err := w.begin(waiting)
	w.endGivingWay()
	if err != nil {
		if errors.Is(err, errHoldEnded) {
			return w.noteHold(time.Since(w.firstHeld), true, err)
		}
		if errors.Is(context.Cause(waiting), ErrStepWaited) {
			return fmt.Errorf("%w: %w", ErrStepWaited, err)
		}
		return err
	}
	return w.runStep(ctx, tx.(*turnTx))
}

func (w *turnWriter) runStep(ctx context.Context, tx *turnTx) error {
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	tx.limit = w.step.limit
	tx.limit.endWith(cancel)
	defer tx.limit.stop()
	err := runWork(ctx, work, tx, w.step.step.Work)
	ended := err != nil && errors.Is(context.Cause(work), errHoldEnded)
	completes := w.step.step.Completes
	if err = w.noteHold(tx.endedAt.Sub(w.firstHeld), ended, err); err == nil && (completes == nil || completes()) {
		w.queue.noteStepDone(w.step.step)
	}
	return err
}

func (w *turnWriter) noteHold(held time.Duration, ended bool, err error) error {
	step := w.step.step
	step.Hold = w.stepHold()
	if !w.firstHeld.IsZero() && held > w.limits.Hold {
		w.queue.noteHoldPassed(step, held, w.limits.Hold)
	}
	if pass := w.step.pass; pass != nil && !w.firstHeld.IsZero() && held >= w.limits.Hold/10 {
		pass.giveBack(held)
	}
	if !ended {
		return err
	}
	w.queue.noteHoldEnded(step, held)
	return &HoldEndedError{Step: step.Name, Subject: step.Subject, Limit: step.Hold, err: err}
}

func runWork(ctx, work context.Context, tx *turnTx, do func(context.Context, pgx.Tx) error) error {
	defer func() {
		if !tx.over {
			_ = tx.Rollback(ctx)
		}
	}()
	if err := do(work, tx); err != nil || tx.over {
		return err
	}
	return tx.Commit(work)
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
	end    context.CancelCauseFunc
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
			l.end(errHoldEnded)
		}
	})
}

func (l *holdLimit) endWith(end context.CancelCauseFunc) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.end = end
	if l.ended {
		end(errHoldEnded)
	}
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
	pass   *backgroundPass
	most   int
	rounds int
	began  time.Time
	gives  time.Duration
	waited bool
	tries  time.Time
	lined  time.Time
	busy   turnLock
	again  turnLock
	limit  *holdLimit
}

func (w *turnWriter) giveWay(ctx context.Context) time.Duration {
	gives := w.step.step.GiveWay
	if gives == 0 {
		gives = w.limits.GiveWay
	}
	if pass := w.step.pass; pass != nil {
		gives -= time.Duration(pass.gaveWay.Load())
	}
	if ends, limited := ctx.Deadline(); limited {
		gives = min(gives, time.Until(ends)/2)
	}
	return max(0, gives)
}

func (w *turnWriter) endGivingWay() {
	if w.step.pass != nil && w.step.waited {
		w.step.pass.gaveWay.Add(int64(time.Since(w.step.began)))
	}
	w.step.waited = false
}

func (w *turnWriter) joinStep(ctx context.Context) *turn {
	w.step.began, w.step.gives = time.Now(), w.giveWay(ctx)
	w.step.tries = w.step.began
	t := w.queue.join(nil, 0, nil)
	t.step, t.outside = true, w.step.step.OutsidePlaces
	if w.step.gives > 0 {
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
		w.step.busy = elsewhere
	} else if busy := w.queue.busiest(w.turn); busy != (turnLock{}) {
		w.step.busy = busy
	}
	if w.queue.hasNoNumber(w.turn) {
		w.step.waited = true
	}
	if left, ends := w.roundLeft(); ends && left <= 0 {
		if w.hasOneOwner() {
			w.queue.endRound(w.turn)
			w.step.tries = time.Now()
		} else {
			w.nextRound(ctx)
		}
		return false, nil
	}
	if w.queue.hasNoNumber(w.turn) {
		left := w.step.gives - time.Since(w.step.began)
		if left > 0 {
			return false, w.pauseStep(ctx, elsewhere, left)
		}
		w.endGivingWay()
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
	if !elsewhere.rows && w.queue.mayStand(w.turn) {
		w.step.lined = time.Now()
		return true, nil
	}
	return false, w.pauseStep(ctx, elsewhere, time.Hour)
}

func (w *turnWriter) pauseStep(ctx context.Context, elsewhere turnLock, left time.Duration) error {
	if elsewhere != (turnLock{}) {
		return clock.Real().Sleep(ctx, min(left, elsewherePause()))
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	if err := w.queue.wait(ctx, w.turn, timer.C); err != nil && !errors.Is(err, errTurnExpired) {
		return err
	}
	return nil
}

func (w *turnWriter) hasOneOwner() bool {
	return w.step.most == 1 || w.queue.knownOwners(w.turn) == 1
}

func (w *turnWriter) nextRound(ctx context.Context) {
	asked := w.queue.knownOwners(w.turn)
	if w.step.most > 0 {
		asked = min(asked, w.step.most)
	}
	w.step.most = max(1, asked/2)
	w.step.rounds++
	if w.step.rounds >= 3 {
		w.queue.noteLongWait(w.step.step, w.step.rounds, w.step.busy, time.Since(w.started))
	}
	w.endGivingWay()
	w.queue.end(w.turn)
	w.turn = w.joinStep(ctx)
}

func (w *turnWriter) partialLeft(locks int) (time.Duration, bool) {
	left, limited := w.roundLeft()
	if !limited {
		return 0, false
	}
	left = min(left, w.limits.Partial-time.Since(w.step.lined))
	if hold := w.stepHold(); hold > 0 && !w.firstHeld.IsZero() {
		left = min(left, hold/2-time.Since(w.firstHeld))
	} else if hold > 0 && locks > 1 {
		left = min(left, hold/2)
	}
	return left, true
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
	q.placeLast(t)
}

func (q *turnQueue) placeLast(t *turn) {
	q.last++
	t.number = q.last
}

// placeStepsAnew places the steps that wait behind ended for one of its locks behind the writes that
// wait now. They keep their order among each other, and only a step that came before another one moves
// it, so each still gets its turn.
func (q *turnQueue) placeStepsAnew(ended *turn) {
	shared := maps.Clone(ended.known)
	for _, t := range slices.SortedStableFunc(slices.Values(q.turns), inPlaceOrder) {
		if !t.step || !t.waiting() || t.number == stepWithoutNumber || t.number < ended.number ||
			!slices.ContainsFunc(t.order, func(lock turnLock) bool { return shared[lock] != 0 }) {
			continue
		}
		q.placeLast(t)
		maps.Copy(shared, t.known)
	}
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
		if lock.ofOwner() {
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

// NoteHold logs and counts step, work of the server that does not run with InBackground, if it kept
// its locks for longer than TurnLimits.Hold.
func (p *Pool) NoteHold(step BackgroundStep, held time.Duration) {
	if usual := p.TurnLimits().Hold; held > usual {
		p.turns.noteHoldPassed(step, held, usual)
	}
}

// NoteStopped counts that step, work of the server that does not run with InBackground, was stopped at
// a limit of its own. inARow says how often in a row that happened to the same item, this stop included.
func (p *Pool) NoteStopped(step string, inARow int) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	p.turns.metrics.holdEnded(step, inARow, time.Now())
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
