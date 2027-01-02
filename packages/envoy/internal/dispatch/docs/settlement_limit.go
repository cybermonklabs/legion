package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

type settlementLimits struct {
	deadline  time.Duration
	hold      time.Duration
	finish    time.Duration
	write     time.Duration
	perBlock  time.Duration
	nextTry   time.Duration
	unsettled time.Duration
}

var defaultSettlementLimits = settlementLimits{
	deadline:  time.Minute,
	hold:      5 * time.Second,
	finish:    30 * time.Second,
	write:     30 * time.Second,
	perBlock:  900 * time.Microsecond,
	nextTry:   time.Minute,
	unsettled: time.Minute,
}

const (
	settlementStopsLogged  = 3
	settlementStopsDoubled = 6
	settlementStopTimeout  = 10 * time.Second
)

var (
	errSettlementDeadline = errors.New("the settlement ran for as long as it may before its first change")
	errSettlementHold     = errors.New("the settlement kept its lock for as long as it may before its first change")
	errSettlementFinish   = errors.New("the settlement changed the open document and did not finish in the time it has for that")
	errSettlementWrite    = errors.New("the settlement's last write took longer than it may")
)

type settlementPhase int

const (
	settlementReads settlementPhase = iota
	settlementChanges
	settlementWrites
)

type settlementLimit struct {
	clock  clock.Clock
	limits settlementLimits
	end    context.CancelCauseFunc

	mu     sync.Mutex
	phase  settlementPhase
	began  time.Time
	locked time.Time
	stops  int
	blocks int
	timer  clock.Timer
	armed  uint64
	cause  error
}

func (s *Service) limitSettlement(parent context.Context) (context.Context, *settlementLimit) {
	ctx, end := context.WithCancelCause(parent)
	l := &settlementLimit{clock: s.clock, limits: s.settlementLimits, end: end, began: s.clock.Now()}
	l.readsOn()
	return ctx, l
}

func (l *settlementLimit) close() {
	l.mu.Lock()
	l.disarmLocked()
	l.mu.Unlock()
	l.end(context.Canceled)
}

func (l *settlementLimit) disarmLocked() {
	l.armed++
	if l.timer != nil {
		l.timer.Stop()
	}
}

func (l *settlementLimit) armLocked(after time.Duration, cause error) {
	l.disarmLocked()
	if l.cause != nil {
		return
	}
	armed := l.armed
	l.timer = l.clock.AfterFunc(max(after, 0), func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.armed == armed {
			l.cause = cause
			l.end(cause)
		}
	})
}

func (l *settlementLimit) grown(limit time.Duration) time.Duration {
	return limit + time.Duration(l.blocks)*l.limits.perBlock
}

func (l *settlementLimit) longer(limit time.Duration) time.Duration {
	return limit << min(l.stops, settlementStopsDoubled)
}

func (l *settlementLimit) holdLocked() time.Duration {
	return min(l.longer(l.limits.hold), max(l.limits.hold, l.grown(l.limits.deadline)))
}

func (l *settlementLimit) armReadingLocked() {
	now := l.clock.Now()
	left, cause := l.longer(l.grown(l.limits.deadline))-now.Sub(l.began), errSettlementDeadline
	if !l.locked.IsZero() {
		if held := l.holdLocked() - now.Sub(l.locked); held < left {
			left, cause = held, errSettlementHold
		}
	}
	l.armLocked(left, cause)
}

func (l *settlementLimit) readsOn() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.phase, l.locked = settlementReads, time.Time{}
	l.armReadingLocked()
}

func (l *settlementLimit) allow(stops, blocks int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stops, l.blocks = stops, blocks
	l.armReadingLocked()
}

func (l *settlementLimit) hasLock(held time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.locked = l.clock.Now().Add(-held)
	l.armReadingLocked()
}

func (l *settlementLimit) pause() (goOn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.disarmLocked()
	since := l.clock.Now()
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.began = l.began.Add(l.clock.Now().Sub(since))
		l.armReadingLocked()
	}
}

func (l *settlementLimit) changes() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cause == nil && l.phase == settlementReads {
		l.phase = settlementChanges
		l.armLocked(l.limits.finish, errSettlementFinish)
	}
	return l.cause
}

func (l *settlementLimit) writes() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cause == nil {
		l.phase = settlementWrites
		l.armLocked(l.longer(l.grown(l.limits.write)), errSettlementWrite)
	}
	return l.cause
}

func (l *settlementLimit) ended() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cause
}

func (l *settlementLimit) named(err error) error {
	if cause := l.ended(); cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

type settlementWait struct{ left time.Duration }

func (w *settlementWait) lasts() bool { return w == nil || w.left > 0 }

type settlementWaitKey struct{}

func withSettlementWait(ctx context.Context, wait *settlementWait) context.Context {
	return context.WithValue(ctx, settlementWaitKey{}, wait)
}

func settlementWaitOf(ctx context.Context) *settlementWait {
	wait, _ := ctx.Value(settlementWaitKey{}).(*settlementWait)
	return wait
}

func (s *Service) countWait(wait *settlementWait) (waited func()) {
	if wait == nil {
		return func() {}
	}
	began := s.clock.Now()
	return sync.OnceFunc(func() { wait.left -= s.clock.Now().Sub(began) })
}

func (st *settlement) mayGoEarly() bool {
	return settlementWaitOf(st.parent) != nil || onPeerReadLoop(st.parent) || st.service.shuttingDown(st.room)
}

func (st *settlement) endedByTime(err error) bool {
	return st.limit.ended() != nil || st.parent.Err() == nil && store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}

func (st *settlement) wasStopped(outcome settleOutcome) bool {
	return outcome.next == settleStopped || outcome.next == settleRoomFailed && st.limit.ended() != nil
}

func (st *settlement) overtakenLocked() bool {
	return st.state.roomGeneration != st.generation && !(st.owed && st.state.onlyEditsSinceLocked(st.generation))
}

func (s *Service) scheduleSettleAfter(room string, prepareLocked func(state *roomState)) {
	if s.stopping.Load() || s.quiesce.active() || s.shuttingDown(room) {
		return
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	prepareLocked(state)
	s.scheduleSettleLocked(room, state)
}

func (s *Service) settlePauseLocked(room string, state *roomState) time.Duration {
	now := s.clock.Now()
	if state.unsettledSince.IsZero() {
		state.unsettledSince = now
	}
	if state.settling > 0 || s.settleLines.waits(room) {
		return s.settle
	}
	if !state.settleNext.IsZero() {
		return 0
	}
	return min(s.settle, max(0, s.latestSettleLocked(state).Sub(now)))
}

func (s *Service) latestSettleLocked(state *roomState) time.Time {
	return state.unsettledSince.Add(max(s.settlementLimits.unsettled, s.settle))
}

func (s *Service) owesTryLocked(state *roomState) bool {
	return !state.settleNext.IsZero() || !state.unsettledSince.IsZero() && !s.clock.Now().Before(s.latestSettleLocked(state))
}

func (s *Service) pauseOwedTryLocked(state *roomState) {
	if next := s.clock.Now().Add(s.settle); s.owesTryLocked(state) && state.settleNext.Before(next) {
		state.settleNext = next
	}
}

func (s *Service) startsLocked(state *roomState, generation uint64) bool {
	return state.roomGeneration == generation || s.owesTryLocked(state) && state.onlyEditsSinceLocked(generation)
}

func (st *settlement) takeUnsettled() {
	st.state.mu.Lock()
	defer st.state.mu.Unlock()
	if st.unsettledSince.IsZero() {
		st.unsettledSince = st.state.unsettledSince
	}
	st.state.unsettledSince = time.Time{}
}

func (st *settlement) endTryLocked() {
	if !st.unsettledSince.IsZero() {
		st.state.unsettledSince = st.unsettledSince
	}
	st.service.pauseOwedTryLocked(st.state)
}

func (state *roomState) raiseByEditLocked(generation uint64) {
	if state.roomGeneration != state.editsThrough {
		state.editsFrom = state.roomGeneration
	}
	state.roomGeneration, state.editsThrough = generation, generation
}

func (state *roomState) onlyEditsSinceLocked(generation uint64) bool {
	return state.roomGeneration == state.editsThrough && generation >= state.editsFrom
}

func (r *roomRendering) blockCount(live *crdt.Doc) (blocks int) {
	live.View(func(*crdt.ApplyView) {
		blocks = len(r.blocks)
		if r.rendering != nil {
			blocks = max(blocks, len(r.rendering.offsets))
		}
	})
	return blocks
}

func (st *settlement) mayTry(ctx context.Context) (settleStep, settleOutcome) {
	next, err := st.readStops(ctx)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if !st.mayGoEarly() && next.After(st.service.clock.Now()) {
		return settleDone, settleOutcome{next: settleLater}
	}
	st.owed = st.owed || st.stops > 0
	st.limit.allow(st.stops, 0)
	return settleOn, settleOutcome{}
}

func (st *settlement) readStops(ctx context.Context) (next time.Time, err error) {
	var retryAt *time.Time
	err = st.service.store.Pool.QueryRow(ctx, `select stops, retry_at from doc_settlements_pending where artifact_id = $1`, st.room).Scan(&st.stops, &retryAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("read how often the document's settlement was stopped: %w", err)
	}
	if retryAt != nil {
		next = *retryAt
	}
	st.setNext(next)
	return next, nil
}

func (st *settlement) setNext(next time.Time) {
	st.state.mu.Lock()
	st.state.settleNext = next
	st.service.unlockState(st.room, st.state)
}

func (st *settlement) noteIfStopped(outcome settleOutcome) settleOutcome {
	if st.wasStopped(outcome) {
		st.noteStop(outcome.err)
	}
	return outcome
}

func (st *settlement) noteStop(cause error) {
	s := st.service
	next := s.clock.Now().Add(s.settlementLimits.nextTry)
	ctx, cancel := s.clock.WithTimeout(poolguard.WithTransactionTracking(store.AsideFromRequest(context.WithoutCancel(st.parent))), settlementStopTimeout)
	defer cancel()
	stops := st.stops + 1
	if err := s.store.Pool.QueryRow(ctx, `
		insert into doc_settlements_pending as p (artifact_id, last_actor, stops, retry_at)
		select a.id, (select kept.last_actor from doc_closed_edit_sources kept where kept.artifact_id = a.id), 1, $2
		from artifacts a where a.id = $1
			and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		on conflict (artifact_id) do update set stops = p.stops + 1, retry_at = excluded.retry_at
		returning stops
	`, st.room, next).Scan(&stops); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log().Warn("dispatch: store that a document's settlement was stopped", "room", st.room, "error", LoggedError(err))
	}
	st.setNext(next)
	level, message := slog.LevelWarn, "dispatch: a document's settlement was stopped at its time limit; it runs again later with more time"
	if stops >= settlementStopsLogged {
		level, message = slog.LevelError, "dispatch: a document does not get its settlement; each try was stopped at its time limit"
	}
	s.log().Log(context.Background(), level, message, "room", st.room, "stops_in_a_row", stops, "next_try", next, "error", LoggedError(cause))
}
