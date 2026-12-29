package docs

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type settlementLimits struct {
	giveWay   time.Duration
	deadline  time.Duration
	hold      time.Duration
	finish    time.Duration
	write     time.Duration
	perBlock  time.Duration
	nextTry   time.Duration
	unsettled time.Duration
}

var defaultSettlementLimits = settlementLimits{
	giveWay:   10 * time.Second,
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
)

var (
	errSettlementDeadline  = errors.New("the settlement ran for as long as it may")
	errSettlementFinish    = errors.New("the settlement changed the open document and did not finish in the time it has for that")
	errSettlementWrite     = errors.New("the settlement's last write took longer than it may")
	errSettlementOvertaken = errors.New("a newer settlement of the document takes this one's place")
	errSettlementWaited    = errors.New("the issue's close has waited for its settlements for as long as it may")
	errSettlementsStopped  = errors.New("the process stops, and the next one settles the document")
)

type settlementPhase int

const (
	settlementWaits settlementPhase = iota
	settlementReads
	settlementChanges
	settlementWrites
)

type settlementLimit struct {
	clock    clock.Clock
	limits   settlementLimits
	end      context.CancelCauseFunc
	released []func() bool

	mu      sync.Mutex
	phase   settlementPhase
	changed bool
	cause   error
	timer   clock.Timer
	armed   uint64
	slotted time.Time
	stops   int
	blocks  int
}

func (s *Service) limitSettlement(parent context.Context) (context.Context, *settlementLimit) {
	ctx, end := context.WithCancelCause(context.WithoutCancel(parent))
	l := &settlementLimit{clock: s.clock, limits: s.settlementLimits, end: end}
	l.released = []func() bool{
		context.AfterFunc(parent, func() {
			l.stopWhere(context.Cause(parent), func() bool { return !l.changed })
		}),
		context.AfterFunc(s.accepting, func() { l.leave(errSettlementsStopped) }),
	}
	if wait := settlementWaitOf(parent); wait != nil && wait.left > 0 && !store.Fault("a-close-waits-without-limit") {
		timer := s.clock.AfterFunc(wait.left, func() { l.leave(errSettlementWaited) })
		l.released = append(l.released, timer.Stop)
	}
	return ctx, l
}

func (l *settlementLimit) close() {
	for _, release := range l.released {
		release()
	}
	l.mu.Lock()
	l.disarmLocked()
	l.mu.Unlock()
	l.end(context.Canceled)
}

func (l *settlementLimit) stopWhere(cause error, holds func() bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cause != nil || !holds() {
		return false
	}
	l.cause = cause
	l.end(cause)
	return true
}

func (l *settlementLimit) leave(cause error) {
	l.stopWhere(cause, func() bool { return l.phase == settlementWaits })
}

func (l *settlementLimit) disarmLocked() {
	l.armed++
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
}

func (l *settlementLimit) armLocked(after time.Duration, cause error) {
	l.disarmLocked()
	armed := l.armed
	l.timer = l.clock.AfterFunc(max(after, 0), func() {
		l.stopWhere(cause, func() bool { return l.armed == armed })
	})
}

func (l *settlementLimit) grown(limit time.Duration) time.Duration {
	if store.Fault("the-deadline-does-not-grow") {
		return limit
	}
	return limit + time.Duration(l.blocks)*l.limits.perBlock
}

func (l *settlementLimit) longer(limit time.Duration) time.Duration {
	if store.Fault("the-same-time-each-try") {
		return limit
	}
	return limit << min(l.stops, settlementStopsDoubled)
}

func (l *settlementLimit) armDeadlineLocked() {
	if !l.slotted.IsZero() {
		l.armLocked(l.longer(l.grown(l.limits.deadline))-l.clock.Now().Sub(l.slotted), errSettlementDeadline)
	}
}

func (l *settlementLimit) hasSlot() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.slotted.IsZero() {
		l.slotted = l.clock.Now()
		l.armDeadlineLocked()
	}
}

func (l *settlementLimit) gaveSlotBack() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.slotted = time.Time{}
	l.disarmLocked()
}

func (l *settlementLimit) stoppedBefore(stops int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stops = stops
	l.armDeadlineLocked()
}

func (l *settlementLimit) holdsBlocks(blocks int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.blocks = blocks
	l.armDeadlineLocked()
}

func (l *settlementLimit) hold() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return min(l.longer(l.limits.hold), max(l.limits.hold, l.grown(l.limits.deadline)))
}

func (l *settlementLimit) hasLock() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cause == nil {
		l.phase = settlementReads
	}
	return l.cause
}

func (l *settlementLimit) changes() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cause != nil || l.changed {
		return l.cause
	}
	l.changed = true
	if l.phase < settlementChanges && !store.Fault("the-deadline-holds-after-a-change") {
		l.phase = settlementChanges
		l.armLocked(l.limits.finish, errSettlementFinish)
	}
	return nil
}

func (l *settlementLimit) writes() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cause != nil {
		return l.cause
	}
	l.phase = settlementWrites
	if !store.Fault("the-deadline-holds-in-the-last-write") {
		l.armLocked(l.longer(l.grown(l.limits.write)), errSettlementWrite)
	}
	return nil
}

func (l *settlementLimit) ended() (cause error, changed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cause, l.changed
}

func endedByTime(cause, err error, changed bool) bool {
	if errors.Is(cause, errSettlementDeadline) || errors.Is(cause, errSettlementFinish) || errors.Is(cause, errSettlementWrite) {
		return true
	}
	var held *store.HoldEndedError
	return errors.As(err, &held) || cause == nil && !changed && store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}

type settlementWait struct{ left time.Duration }

type settlementWaitKey struct{}

func withSettlementWait(ctx context.Context, wait *settlementWait) context.Context {
	return context.WithValue(ctx, settlementWaitKey{}, wait)
}

func settlementWaitOf(ctx context.Context) *settlementWait {
	wait, _ := ctx.Value(settlementWaitKey{}).(*settlementWait)
	return wait
}
