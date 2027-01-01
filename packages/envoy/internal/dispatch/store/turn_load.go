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
// Writes that load or claim one Key (ClaimDocument) go one at a time, in their order, from the start of
// the load to the end of the turn. While one loads, neither it nor one that waits for it holds up any
// other write of the owner. A load is no wait: no limit ends it, and it counts toward none. Its error
// ends the write.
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
	began := time.Now()
	defer func() {
		w.started = w.started.Add(time.Since(began))
		w.queue.giveBack(w.turn)
	}()
	return w.load.Load(ctx)
}

func (q *turnQueue) learnLoad(t *turn, load *TurnLoad) {
	t.load = turnLock{owner: load.Owner, load: load.Key}
	q.learn(t, turnLock{owner: load.Owner}, turnExclusive, turnAsk{rank: turnRanks[load.Owner.Kind], listed: true})
	q.learn(t, t.load, turnExclusive, turnAsk{})
}

func (q *turnQueue) startLoad(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.state = turnLoading
	clear(t.claims)
	t.claims[t.load] = turnExclusive
	for _, lock := range t.order {
		t.waits[lock] = true
	}
	q.holdAside(t, t.load)
}

func (q *turnQueue) holdAside(t *turn, documents ...turnLock) {
	for _, document := range documents {
		q.loads[document] = t
	}
	q.wakeAll()
}

func (q *turnQueue) standsAside(t *turn, lock turnLock) bool {
	return len(q.loads) > 0 && slices.ContainsFunc(t.order, func(known turnLock) bool {
		return known.load != "" && known != lock && q.loads[known] != nil
	})
}

func (q *turnQueue) leaveOwners(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !t.ended || t.holds != 1 {
		return
	}
	var documents, left []turnLock
	for _, lock := range t.order {
		if lock.load != "" {
			documents = append(documents, lock)
		} else {
			left = append(left, lock)
		}
	}
	t.order = documents
	q.leave(t, left)
	q.holdAside(t, documents...)
}

// ClaimDocument claims a document of owner for a write that changes it, in the opening of the write's
// transaction (Pool.BeginInTurn). The claim is in this process's memory alone. It lasts as long as the
// write's turn, also past LeaveOwners, and it is the claim of the TurnLoad with the same Owner and Key.
// Outside an opening it does nothing.
//
// A write of several documents names them all in one call. It then has its place at each from its first
// try on: with a call for each, it would not have asked yet for those after the first busy one, and
// later writes of them would go first.
func ClaimDocument(tx pgx.Tx, owner Owner, documents ...string) error {
	return ClaimDocumentsOf(tx, OwnerDocuments{Owner: owner, Documents: documents})
}

// OwnerDocuments names documents of one owner for ClaimDocumentsOf.
type OwnerDocuments struct {
	Owner     Owner
	Documents []string
}

// ClaimDocumentsOf is ClaimDocument for a write that changes documents of several owners.
func ClaimDocumentsOf(tx pgx.Tx, owners ...OwnerDocuments) error {
	var locks []turnLock
	for _, of := range owners {
		for _, document := range of.Documents {
			locks = append(locks, turnLock{owner: of.Owner, load: document})
		}
	}
	turn := openingTurn(tx)
	switch {
	case turn == nil:
		return nil
	case turn.busy:
		return errTurnBusy
	case len(locks) == 0:
		return nil
	}
	if !turn.writer.queue.claim(turn.writer.turn, locks, turnExclusive, false, turn.reached) {
		turn.busy = true
		return errTurnBusy
	}
	return nil
}

// LeaveOwners gives back each lock of the turn of tx's write but the documents that it claimed
// (ClaimDocument). A write calls it once its transaction has ended and it has published what it
// changed, and then reads its documents again. While it does, neither it nor a write that waits for
// one of them holds up any other write of the owner. It does nothing where more than one HoldTurn
// keeps the turn.
func LeaveOwners(tx pgx.Tx) {
	if turn := turnOf(tx); turn != nil {
		turn.writer.queue.leaveOwners(turn.writer.turn)
	}
}
