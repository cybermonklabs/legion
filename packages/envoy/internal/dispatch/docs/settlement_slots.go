package docs

import (
	"context"
	"slices"
	"sync"
	"time"
)

const settlementSlotCount = 4

type settlementPlace struct {
	number uint64
	since  time.Time
}

type settlementSlots struct {
	mu      sync.Mutex
	limit   int
	last    uint64
	running int
	kept    map[string]bool
	waiting []*settlementSlot
}

type settlementSlot struct {
	slots   *settlementSlots
	place   settlementPlace
	held    bool
	keepFor string
	granted chan struct{}
}

func newSettlementSlots(limit int) *settlementSlots {
	return &settlementSlots{limit: limit, kept: map[string]bool{}}
}

func (q *settlementSlots) newPlace(now time.Time) settlementPlace {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.last++
	return settlementPlace{number: q.last, since: now}
}

func (q *settlementSlots) counts() (running, waiting int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running, len(q.waiting)
}

func (q *settlementSlots) grantLocked() {
	for q.running < q.limit {
		var next *settlementSlot
		for _, slot := range q.waiting {
			if !q.kept[slot.keepFor] && (next == nil || slot.place.number < next.place.number) {
				next = slot
			}
		}
		if next == nil {
			return
		}
		q.dropWaitingLocked(next)
		next.held = true
		q.running++
		if next.keepFor != "" {
			q.kept[next.keepFor] = true
		}
		close(next.granted)
	}
}

func (q *settlementSlots) dropWaitingLocked(slot *settlementSlot) {
	q.waiting = slices.DeleteFunc(q.waiting, func(other *settlementSlot) bool { return other == slot })
}

func (s *settlementSlot) take(ctx context.Context, keepFor string, mayWait bool) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	q := s.slots
	q.mu.Lock()
	if s.held && (keepFor == "" || s.keepFor == keepFor) {
		q.mu.Unlock()
		return nil
	}
	s.giveBackLocked()
	s.keepFor, s.granted = keepFor, make(chan struct{})
	q.waiting = append(q.waiting, s)
	q.grantLocked()
	if !s.held && !mayWait {
		q.dropWaitingLocked(s)
		q.mu.Unlock()
		return errSettlementWaited
	}
	q.mu.Unlock()
	select {
	case <-s.granted:
		return nil
	case <-ctx.Done():
		q.mu.Lock()
		defer q.mu.Unlock()
		q.dropWaitingLocked(s)
		return context.Cause(ctx)
	}
}

func (s *settlementSlot) giveBack() {
	s.slots.mu.Lock()
	defer s.slots.mu.Unlock()
	s.giveBackLocked()
	s.slots.grantLocked()
}

func (s *settlementSlot) giveBackLocked() {
	if !s.held {
		return
	}
	s.held = false
	s.slots.running--
	delete(s.slots.kept, s.keepFor)
}
