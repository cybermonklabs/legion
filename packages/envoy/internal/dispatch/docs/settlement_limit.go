package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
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

const settlementStopsDoubled = 6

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
