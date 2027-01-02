package store

import (
	"context"
	"sync"
)

type turnRepeatKey struct{}

type turnRepeat struct {
	again func() bool
	mu    sync.Mutex
	place *keptPlace
}

type keptPlace struct {
	queue     *turnQueue
	turn      *turn
	committed func()
}

// KeepPlaceForRepeat marks ctx as that of a step that runs again, in a new transaction, for as long
// as again answers true. A write of the step (Pool.BeginInTurn) that ends uncommitted while again is
// true keeps its place in line until the next write of the step has its turn, so no writer of this
// process that came later goes between the two. A write that needs none of the step's documents
// (ClaimDocument) can, while the repeat loads its document (Pool.BeginInTurnLoading) or an earlier
// write reads one that the step needs. One that came earlier and gave way can go between them,
// because the repeat can wait for it. The caller calls release once the step runs no more.
//
// What the step waits for before that next write must not itself wait behind that place. The next write
// goes on with what the check before a write (WithBeforeWrite) answered the first. A step of the
// server (Pool.InBackground) keeps no place, and takes a kept one out of the line before it joins.
func KeepPlaceForRepeat(ctx context.Context, again func() bool) (_ context.Context, release func()) {
	repeat := &turnRepeat{again: again}
	return context.WithValue(ctx, turnRepeatKey{}, repeat), repeat.leavePlace
}

func turnRepeatOf(ctx context.Context) *turnRepeat {
	repeat, _ := ctx.Value(turnRepeatKey{}).(*turnRepeat)
	return repeat
}

func (r *turnRepeat) keep(w *turnWriter) bool {
	if r == nil || !r.again() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.place != nil || !w.queue.keepPlace(w.turn) {
		return false
	}
	r.place = &keptPlace{queue: w.queue, turn: w.turn, committed: w.committed}
	return true
}

func (r *turnRepeat) placeIn(queue *turnQueue) *keptPlace {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.place == nil || r.place.queue != queue {
		return nil
	}
	return r.place
}

func (r *turnRepeat) leavePlace() {
	if r == nil {
		return
	}
	r.mu.Lock()
	place := r.place
	r.place = nil
	r.mu.Unlock()
	if place != nil {
		place.queue.end(place.turn)
	}
}
