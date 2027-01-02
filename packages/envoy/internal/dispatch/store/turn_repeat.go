package store

import (
	"context"
	"sync"
)

type turnRepeatKey struct{}

type turnRepeat struct {
	outer *turnRepeat
	again func() bool
	mu    sync.Mutex
	place *keptPlace
}

type keptPlace struct {
	queue     *turnQueue
	turn      *turn
	committed func()
	ofCall    bool
	yielded   bool
}

// KeepPlaceForRepeat marks ctx as that of a step that runs again, in a new transaction, for as long
// as again answers true. A write of the step (Pool.BeginInTurn) that ends uncommitted while again is
// true keeps its place in line until the next write of the step has its turn, so no writer of this
// process that came later goes between the two. One that needs none of the step's documents
// (ClaimDocument) can, while the repeat loads its document (Pool.BeginInTurnLoading) or an earlier
// write reads one that the step needs. One that came earlier and gave way can go between them,
// because the repeat can wait for it. The caller calls release once the step runs no more.
//
// What the step waits for before that next write must not itself wait behind that place. The next write
// goes on with what the check before a write (WithBeforeWrite) answered the first. A step of the
// server (Pool.InBackground) keeps no place, and takes a kept one out of the line before it joins.
func KeepPlaceForRepeat(ctx context.Context, again func() bool) (_ context.Context, release func()) {
	repeat := &turnRepeat{outer: turnRepeatOf(ctx), again: again}
	return context.WithValue(ctx, turnRepeatKey{}, repeat), repeat.leavePlace
}

// WithTurnCall marks ctx as one write that its caller sends again, in a new request (WithTurnRequest),
// when the last one has waited for as long as the caller lets it (WithTurnWait). Between two tries the
// write keeps its place at the lock that was busy, with no connection, so that no writer of this
// process that came later goes before it there. It holds up nobody at its other locks, and at a lock
// that is no owner's nobody who shares it. The waits of its tries count together toward
// TurnLimits.Release. The caller calls end once it tries no more. A ctx that has the mark keeps it.
func WithTurnCall(ctx context.Context) (_ context.Context, end func()) {
	if turnCallOf(ctx) != nil {
		return ctx, func() {}
	}
	call := &turnRepeat{outer: turnRepeatOf(ctx)}
	return context.WithValue(WithTurnClock(ctx), turnRepeatKey{}, call), call.leavePlace
}

// KeepsTurnPlace tells whether the write of ctx (WithTurnCall) has a place in line that it keeps for its
// next try. Its caller then tries again at once: until it does, the place holds up later writers.
func KeepsTurnPlace(ctx context.Context) bool {
	call := turnCallOf(ctx)
	if call == nil {
		return false
	}
	call.mu.Lock()
	defer call.mu.Unlock()
	return call.place != nil && !call.place.yielded
}

// YieldTurnPlace lets each other writer pass the write of ctx (WithTurnCall) until its next try, which
// still counts from the write's arrival. A caller that has to wait for something else between two tries
// calls it.
func YieldTurnPlace(ctx context.Context) {
	if call := turnCallOf(ctx); call != nil {
		call.yield()
	}
}

func turnCallOf(ctx context.Context) *turnRepeat {
	repeat := turnRepeatOf(ctx)
	for repeat != nil && !repeat.isCall() {
		repeat = repeat.outer
	}
	return repeat
}

func (r *turnRepeat) isCall() bool { return r.again == nil }

func turnRepeatOf(ctx context.Context) *turnRepeat {
	repeat, _ := ctx.Value(turnRepeatKey{}).(*turnRepeat)
	return repeat
}

func (r *turnRepeat) keep(w *turnWriter) bool {
	for ; r != nil; r = r.outer {
		switch {
		case r.isCall() && !w.outwaited:
			r.yield()
		case (r.isCall() || r.again()) && r.take(w):
			return true
		}
	}
	return false
}

func (r *turnRepeat) yield() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.place != nil {
		r.place.yielded = true
		r.place.queue.end(r.place.turn)
	}
}

func (r *turnRepeat) take(w *turnWriter) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isCall() {
		w.queue.age(w.turn)
	} else if r.place != nil {
		return false
	}
	if !w.queue.keepPlace(w.turn, r.isCall()) {
		return false
	}
	if before := r.place; before != nil {
		before.queue.end(before.turn)
	}
	r.place = &keptPlace{queue: w.queue, turn: w.turn, committed: w.committed, ofCall: r.isCall()}
	return true
}

func (r *turnRepeat) placeIn(queue *turnQueue) *keptPlace {
	for ; r != nil; r = r.outer {
		r.mu.Lock()
		place := r.place
		r.mu.Unlock()
		if place != nil && place.queue == queue {
			return place
		}
	}
	return nil
}

func (r *turnRepeat) leavePlaces() {
	for ; r != nil; r = r.outer {
		r.leavePlace()
	}
}

func (r *turnRepeat) leavePlace() {
	r.mu.Lock()
	place := r.place
	r.place = nil
	r.mu.Unlock()
	if place != nil {
		place.queue.end(place.turn)
	}
}
