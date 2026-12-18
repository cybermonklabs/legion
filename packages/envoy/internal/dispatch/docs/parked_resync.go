package docs

import (
	"math"
	"sync"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
)

// The resync of a frame answered 0. Dispatch runs ygo with Server.AnswerParkedNotApplied, so a
// page's frame whose apply leaves part of it past the document's store - a guarded insert whose
// predecessor the room lacks, not yet judged, or a deletion parked in the ordinary pending queue -
// is answered 0, and the page keeps its row (INFRA-9179 R1, R2): a 1 would delete a row whose edit
// the room has not applied, and whose guarded part a landing can still refuse. The page sends
// nothing again by itself while its socket stays open, so once those parts become applied - a
// landing judges the guarded part applied, or the struct a parked deletion waits for integrates -
// the room asks the sender for its state again (Server.ResyncPeer): the page answers the room's
// SyncStep1 with a SyncStep2, which the room answers 1 once it holds and has stored all of it, and
// that 1 deletes the page's rows (pending-sync.ts, clearThrough). A part the room refuses instead
// gets the refusal: the sender is asked for its state as well, and its SyncStep2, which carries
// the refused struct again, is refused at once with the refusal message
// (refuseRefusedSuffixes). A part never judged leaves its frame answered 0 and its rows kept; the
// socket's later frames and the other pages' edits still flow, since nothing is held for it.
//
// ygo decides the 0 under the document's lock, inside the frame's apply: a struct or a deleted
// clock of the frame is past the clock the store holds of its client (crdt.ApplyOutcome.Parked).
// Each page frame is listed here while its apply runs (beginFrame), with its reach. The frame's own
// commit, noted under the same hold of the lock (noteCommit), reads the same decision off the
// store; an apply that commits nothing changed nothing, and the frame's end (endFrame) reads it off
// the store as it is then. A frame answered 0 leaves its sender owed a resync, and every later
// commit checks, under the document's lock, whether the store now holds all an owed sender's
// frames reach; a refusal checks whether it took part of one (refusedSuffix). Both a commit and a
// frame's end read the store under the document's lock and this registry under its own, so a
// commit that lands a part either sees the sender owed or is seen by the frame's end.
//
// One case is left to the page's next connection: a frame whose apply commits nothing - a resend
// of a deletion the room already parked - whose parked deletion another commit applies after the
// resend's apply has decided its 0 and before the room has finished with the frame (endFrame: ygo
// answers the frame only once Dispatch's hook, onPeerUpdate, has returned and ended it). The
// frame's end then finds the store holding all the frame reaches, and cannot tell that from a
// deletion applied before the apply, which ygo answered 1; resyncing on every commit in that window
// would resync a page on each keystroke of another. The room still resyncs the page in two cases:
// the commit that applies the deletion is a guarded landing (sawLanding), or the same socket
// already waits for a resync that the commit completes (noteCommit's owed senders). Otherwise the
// page keeps the row, and its next connection's SyncStep2 is answered 1.

// resyncReach is, by client, the clock just past the last struct and the last deleted clock of that
// client a page's frame carries, Skip structs left out (frameReach).
type resyncReach map[crdt.ClientID]uint64

// frameReach is the reach of update, a page's V1 update: what ygo scans to decide whether part of
// it is past the store (updatePastStore in ygo's crdt/apply_outcome.go), each client's structs and
// deleted clocks. An update that does not decode reaches nothing, as ygo reads it.
func frameReach(update []byte) resyncReach {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return nil
	}
	var reach resyncReach
	for _, set := range [2]*crdt.IDSet{ids.Inserts, ids.Deletes} {
		for _, client := range set.Clients() {
			for _, span := range set.Ranges(client) {
				if span.Len == 0 {
					continue
				}
				end := uint64(math.MaxUint64)
				if span.Clock <= math.MaxUint64-span.Len {
					end = span.Clock + span.Len
				}
				if reach == nil {
					reach = make(resyncReach)
				}
				reach[client] = max(reach[client], end)
			}
		}
	}
	return reach
}

// pastStore reports whether reach holds a clock past what sv, a document's state vector, holds of
// its client: a struct the store lacks, or a deletion of one, which waits outside the store.
func (reach resyncReach) pastStore(sv crdt.StateVector) bool {
	for client, end := range reach {
		if end > sv[client] {
			return true
		}
	}
	return false
}

// refusedPart reports whether reach holds a clock of client at or past from, the start of the
// suffix the document refused of client.
func (reach resyncReach) refusedPart(client crdt.ClientID, from uint64) bool {
	end, ok := reach[client]
	return ok && end > from
}

// parkedResyncs is one room instance's record of the page frames whose apply runs now, and of the
// senders owed a resync. mu guards the maps; active is whether either holds anything, so a commit
// with nothing to check reads one atomic. resync is ygo's Server.ResyncPeer, set once before the
// instance is listed (keepInstance); nil for an instance no room load made, which resyncs no one.
type parkedResyncs struct {
	mu     sync.Mutex
	active atomic.Bool
	resync func(origin any) bool
	// frames is each page frame whose apply runs, by the origin ygo applies it with: a socket's
	// frames are applied one at a time, on its read loop.
	frames map[any]*resyncFrame
	// owed is each sender answered 0 for a frame that left part of it past the store, by origin,
	// with the reach of every such frame of it.
	owed map[any]*owedResync
}

// resyncFrame is one page frame whose apply runs: its socket and its reach; whether its own commit
// has been noted (decided) and the frame then reached past the store (past); whether a guarded
// landing was noted while it ran (sawLanding); and whether a refusal took part of it (refused).
type resyncFrame struct {
	admission                          *schemaAdmission
	reach                              resyncReach
	decided, past, sawLanding, refused bool
}

// owedResync is a sender owed a resync: its socket, which unbindSocket forgets it by, and the reach
// of its frames answered 0.
type owedResync struct {
	admission *schemaAdmission
	reach     resyncReach
}

// beginFrame lists the page frame update, which ygo is about to apply with origin, for admission's
// socket: from here its own commit is noted (noteCommit) until its end (endFrame). A frame that
// reaches nothing - an empty SyncStep2, or one that does not decode - cannot be answered 0 for a
// part past the store, and a frame of no admission has no socket whose end would forget it: neither
// is listed. A nil instance lists nothing.
func (instance *roomInstance) beginFrame(origin any, admission *schemaAdmission, update []byte) {
	if instance == nil || admission == nil {
		return
	}
	reach := frameReach(update)
	if len(reach) == 0 {
		return
	}
	r := &instance.resyncs
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.frames == nil {
		r.frames = make(map[any]*resyncFrame)
	}
	r.frames[origin] = &resyncFrame{admission: admission, reach: reach}
	r.active.Store(true)
}

// noteCommit is the resync's part of the room's commit note (roomRendering.note), which runs under
// the document's write lock with view, a read of the state the commit left. The commit of a listed
// frame's own apply (txn.Origin is the frame's) decides it: the frame reached past the store, and
// ygo answers it 0, where the store lacks part of its reach now, as ygo read it before the commit
// under the same hold of the lock. Any other commit resyncs each listed frame decided past and
// each owed sender whose reach the store now holds all of, and a guarded landing is noted on each
// listed frame not decided yet (endFrame). The resyncs go on goroutines of their own, so no call
// into the server is made under the document's lock or this registry's.
func (instance *roomInstance) noteCommit(txn *crdt.Transaction, view *crdt.ApplyView) {
	if instance == nil {
		return
	}
	r := &instance.resyncs
	if !r.active.Load() {
		return
	}
	var sv crdt.StateVector
	read := func() crdt.StateVector {
		if sv == nil {
			sv = view.StateVector()
		}
		return sv
	}
	var landed []any
	r.mu.Lock()
	for origin, frame := range r.frames {
		// The listed origins are ygo's peers, pointers: a commit's origin of any other type is
		// unequal without being compared.
		if !frame.decided && txn.Origin == origin {
			frame.decided, frame.past = true, frame.reach.pastStore(read())
			continue
		}
		frame.sawLanding = frame.sawLanding || isGuardedLanding(txn.Origin)
		if frame.decided && frame.past && !frame.reach.pastStore(read()) {
			frame.past = false
			landed = append(landed, origin)
		}
	}
	for origin, owed := range r.owed {
		if !owed.reach.pastStore(read()) {
			delete(r.owed, origin)
			landed = append(landed, origin)
		}
	}
	r.updateActiveLocked()
	r.mu.Unlock()
	for _, origin := range landed {
		go r.resyncPeer(origin)
	}
}

// endFrame ends the listing of the page frame ygo applied with origin, once its apply has returned,
// stood whether the room took it (the apply returned nil, or only the drain of the pending queue
// was taken back, crdt.ErrApplyCheckDrain). A frame the room took and ygo answered 0 leaves its
// sender owed a resync, or resyncs it at once where a refusal took part of the frame meanwhile. A
// frame whose own commit was noted was decided there, and every commit after it was checked
// against it. One whose apply committed nothing is decided here, off the store as it is now: the
// apply changed nothing, so the store held then what it holds now, unless a guarded landing noted
// since the frame was listed landed what it waited for after ygo answered it; such a frame, which
// the store now holds all of, is resynced at once, as it may have been answered 0. The store is
// read and the sender owed under the document's read lock, so no commit falls between them.
func (instance *roomInstance) endFrame(live *crdt.Doc, origin any, stood bool) {
	if instance == nil {
		return
	}
	r := &instance.resyncs
	r.mu.Lock()
	frame, listed := r.frames[origin]
	if !listed {
		r.mu.Unlock()
		return
	}
	resync := false
	if !stood || frame.decided {
		delete(r.frames, origin)
		if stood && frame.past {
			resync = r.oweLocked(origin, frame)
		}
		r.updateActiveLocked()
		r.mu.Unlock()
	} else {
		r.mu.Unlock()
		live.View(func(view *crdt.ApplyView) {
			past := frame.reach.pastStore(view.StateVector())
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.frames, origin)
			switch {
			case past:
				resync = r.oweLocked(origin, frame)
			case frame.sawLanding:
				resync = true
			}
			r.updateActiveLocked()
		})
	}
	if resync {
		r.resyncPeer(origin)
	}
}

// oweLocked records frame's sender, origin, as owed a resync for frame, which ygo answered 0, and
// reports whether to resync it at once instead: a refusal took part of the frame while it was
// listed, and the sender's state, which carries the refused struct, is refused at once. r.mu is
// held.
func (r *parkedResyncs) oweLocked(origin any, frame *resyncFrame) bool {
	if frame.refused {
		return true
	}
	if r.owed == nil {
		r.owed = make(map[any]*owedResync)
	}
	owed, known := r.owed[origin]
	if !known {
		r.owed[origin] = &owedResync{admission: frame.admission, reach: frame.reach}
		return false
	}
	for client, end := range frame.reach {
		owed.reach[client] = max(owed.reach[client], end)
	}
	return false
}

// refusedSuffix resyncs each owed sender with a frame that carries part of client's suffix from
// from on, which the document refused, and marks each listed frame that does: the sender's state
// carries the refused struct again, and the room refuses it at once with the refusal message
// (refuseRefusedSuffixes), as it refuses a resend of it. The caller has recorded the refusal on
// the instance first (roomInstance.refuseSuffix), and holds none of its locks.
func (instance *roomInstance) refusedSuffix(client crdt.ClientID, from uint64) {
	if instance == nil {
		return
	}
	r := &instance.resyncs
	if !r.active.Load() {
		return
	}
	var refused []any
	r.mu.Lock()
	for origin, owed := range r.owed {
		if owed.reach.refusedPart(client, from) {
			delete(r.owed, origin)
			refused = append(refused, origin)
		}
	}
	for _, frame := range r.frames {
		if frame.reach.refusedPart(client, from) {
			frame.refused = true
		}
	}
	r.updateActiveLocked()
	r.mu.Unlock()
	for _, origin := range refused {
		r.resyncPeer(origin)
	}
}

// forgetSocket drops what the registry holds of admission's socket, which has ended.
func (instance *roomInstance) forgetSocket(admission *schemaAdmission) {
	r := &instance.resyncs
	if !r.active.Load() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for origin, owed := range r.owed {
		if owed.admission == admission {
			delete(r.owed, origin)
		}
	}
	for origin, frame := range r.frames {
		if frame.admission == admission {
			delete(r.frames, origin)
		}
	}
	r.updateActiveLocked()
}

// updateActiveLocked records whether the registry holds anything. r.mu is held.
func (r *parkedResyncs) updateActiveLocked() {
	r.active.Store(len(r.frames)+len(r.owed) > 0)
}

// resyncPeer asks the sender ygo applies origin's updates with for its state again
// (Server.ResyncPeer): ygo sends it the room's SyncStep1 after every answer it owes the sender. A
// sender whose socket has closed is asked nothing.
func (r *parkedResyncs) resyncPeer(origin any) {
	if r.resync != nil {
		r.resync(origin)
	}
}
