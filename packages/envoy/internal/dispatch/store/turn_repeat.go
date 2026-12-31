package store

import (
	"context"
	"sync"
)

type turnRepeatKey struct{}

type turnRepeat struct {
	again func() bool
	mu    sync.Mutex
	queue *turnQueue
	place *turn
}

// KeepPlaceForRepeat marks ctx as that of a step that runs again, in a new transaction, for as long
// as again answers true. A write of the step (Pool.BeginInTurn) that ends uncommitted while again is
// true keeps its place in line until the next write of the step has its turn, so no writer of this
// process that came later goes between the two, except while the repeat loads its document
// (Pool.BeginInTurnLoading). The caller calls release once the step runs no more.
//
// What the step waits for before that next write must not itself wait behind that place.
func KeepPlaceForRepeat(ctx context.Context, again func() bool) (_ context.Context, release func()) {
	repeat := &turnRepeat{again: again}
	return context.WithValue(ctx, turnRepeatKey{}, repeat), repeat.leavePlace
}

func turnRepeatOf(ctx context.Context) *turnRepeat {
	repeat, _ := ctx.Value(turnRepeatKey{}).(*turnRepeat)
	return repeat
}

func (r *turnRepeat) keep(queue *turnQueue, t *turn) bool {
	if r == nil || !r.again() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.place != nil || !queue.keepPlace(t) {
		return false
	}
	r.queue, r.place = queue, t
	return true
}

func (r *turnRepeat) number(queue *turnQueue) uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.place == nil || r.queue != queue {
		return 0
	}
	return r.place.number
}

func (r *turnRepeat) leavePlace() {
	if r == nil {
		return
	}
	r.mu.Lock()
	place, queue := r.place, r.queue
	r.place, r.queue = nil, nil
	r.mu.Unlock()
	if place != nil {
		queue.end(place)
	}
}
