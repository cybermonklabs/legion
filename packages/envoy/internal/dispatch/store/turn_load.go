package store

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// TurnLoad is what a write loads into memory before its transaction (Pool.BeginInTurnLoading). Owner
// is the owner whose turn the write needs, and Key names what it loads. Needed tells whether the write
// has anything to load once it may go, and Load loads it.
type TurnLoad struct {
	Owner  Owner
	Key    string
	Needed func() bool
	Load   func(ctx context.Context) error
}

// BeginInTurnLoading is BeginInTurn for a write that loads something first, with no transaction and no
// lock. The write waits for load.Owner from its arrival, and its opening locks that owner. When it may
// go, it loads once, however often its opening then runs, and goes on in the place that it had.
//
// Writes that load one Key go one at a time, in their order, from the start of the load to the end of
// the turn. While one loads, neither it nor one that waits for it holds up any other write of the
// owner. A load is no wait: no limit ends it, and it counts toward none. Its error ends the write.
func (p *Pool) BeginInTurnLoading(ctx context.Context, load TurnLoad, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	return p.beginInTurn(ctx, turnWriter{load: &load, opening: opening})
}

func (w *turnWriter) loadFirst(ctx context.Context) error {
	if w.load == nil {
		return nil
	}
	for !w.queue.claimKnown(w.turn, false) {
		w.queue.giveBack(w.turn)
		if _, err := w.await(ctx, turnLock{}); err != nil {
			return err
		}
	}
	if !w.load.Needed() {
		return nil
	}
	w.queue.startLoad(w.turn)
	w.stopAging()
	began := time.Now()
	defer func() {
		w.started = w.started.Add(time.Since(began))
		w.startAging()
		w.queue.giveBack(w.turn)
	}()
	return w.load.Load(ctx)
}

func (q *turnQueue) learnLoad(t *turn, load *TurnLoad) {
	t.load = turnLock{owner: load.Owner, load: load.Key}
	q.learn(t, turnLock{owner: load.Owner}, turnExclusive, turnAsk{rank: turnRanks[load.Owner.Kind], several: true})
	q.learn(t, t.load, turnExclusive, turnAsk{})
}

func (q *turnQueue) startLoad(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.state = turnLoading
	clear(t.claims)
	t.claims[t.load] = turnExclusive
	q.loads[t.load] = true
	for _, lock := range t.order {
		t.waits[lock] = true
	}
	var passed []turnLock
	for _, behind := range q.byLock[t.load] {
		for _, lock := range behind.order {
			if !slices.Contains(passed, lock) {
				passed = append(passed, lock)
			}
		}
	}
	q.wakeOn(passed)
}

func (q *turnQueue) standsAside(t *turn, lock turnLock) bool {
	return lock != t.load && q.loads[t.load]
}
