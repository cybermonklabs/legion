package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The appender of a room's parked bytes. A commit can park bytes - structs or deletions that wait
// for an edit the room has not received - which no OnUpdate hands the room's persistence, so the
// drain that classified the commit queues them on the room's record (classifyDrained) and the
// room's appender stores them on their own. The peer's read loop that applied the commit hands
// them off (onPeerUpdate) and never waits for their store: a read loop held by a store would
// answer no Ping, and a store can wait for the document's lock while a settlement holds it.
//
// Each entry is numbered on the instance that parked it (queueParked), and the instance knows the
// last entry up to which every one is stored (storedParked): a SyncStatus waits until every entry
// its instance had queued when it was offered is stored (holdAnswerLocked), and a document message
// until every entry the commits through its position queued is (holdMessageLocked), since the
// answer to a SyncStep1 carries what the room holds parked. The room keeps one queue for all its
// sockets, so an entry one socket's apply queued can be taken by the appender another socket's
// hand-off started; the count is the instance's, and the wait covers it whoever took it. A failed
// append fails the entry's instance as a failed commit append does (appendFailed): its room's
// close, with 4412, drops the messages that waited for it.
// A frame that leaves a part waiting is answered 0 (Server.AnswerParkedNotApplied); once the part
// applies, the room asks the page for its state again and answers the resync 1 when stored
// (parked_resync.go).

// errFailNextAppend is the failure the safe-delete switch fail_next_append gives the room's next
// append (safedeletehooks.Switches.FailNextAppend).
var errFailNextAppend = errors.New("the safe-delete switch fail_next_append failed this append")

// failNextAppend is errFailNextAppend where the safe-delete switches fail room's next append, nil
// otherwise and always in production. Each of the room's own appends asks it before it runs: the
// batch of its browser updates (StoreUpdateStored) and each entry of its parked bytes
// (storeParkedEntry).
func (s *Service) failNextAppend(room string) error {
	if s.safeDeleteHooks.FailNextAppend(room) {
		return errFailNextAppend
	}
	return nil
}

// queueParked numbers the next entry of parked bytes the instance queues, from 1. A nil instance,
// a rendering state no room load made, numbers none.
func (instance *roomInstance) queueParked() uint64 {
	if instance == nil {
		return 0
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.parkedQueued++
	return instance.delivery.parkedQueued
}

// queueGuarded numbers the next entry of parked bytes as queueParked does, for bytes a page's
// judged apply guarded, and answers the socket that sent them, the one whose updates apply with
// origin (notePeer), nil where the instance knows none. A nil instance numbers none.
func (instance *roomInstance) queueGuarded(origin any) (uint64, *schemaAdmission) {
	if instance == nil {
		return 0, nil
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.parkedQueued++
	return instance.delivery.parkedQueued, instance.delivery.peers[origin]
}

// storedParked records that a committed transaction holds the instance's parked entry seq, and
// wakes every wait on its stores. Only the entry just after the last stored one moves the count:
// an entry left unstored before it, which only a failure of the instance leaves (storeParkedEntry),
// is never covered by a later one.
func (instance *roomInstance) storedParked(seq uint64) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	if seq == instance.delivery.parkedStored+1 {
		instance.delivery.parkedStored = seq
	}
	instance.delivery.stored.wake()
}

// handOffParked starts room's appender where the room has queued parked bytes and no appender
// runs (roomState.appendingParked); a running one takes them in its next batch. It never waits for
// a store.
func (s *Service) handOffParked(room string) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	start := len(state.parked) > 0 && !state.appendingParked
	if start {
		state.appendingParked = true
	}
	s.unlockState(room, state)
	if start {
		s.parkedAppends.Go(func() { s.appendParked(room, state) })
	}
}

// appendParked is room's appender, on state, the record it was started on: it takes every entry
// the room has queued as one batch, waits out parked_append_pause, and stores them in the order
// they were queued, until it finds none queued. A record the service has let go (a failed room's,
// handed over) stops it: what that record still queues is the failed instance's, which stores
// nothing more.
func (s *Service) appendParked(room string, state *roomState) {
	for {
		state.mu.Lock()
		if state.released || len(state.parked) == 0 {
			state.appendingParked = false
			s.unlockState(room, state)
			return
		}
		batch := state.parked
		state.parked = nil
		state.mu.Unlock()
		s.safeDeleteHooks.AwaitParkedAppend(context.Background(), room)
		for _, entry := range batch {
			s.storeParkedEntry(room, entry)
		}
	}
}

// storeParkedEntry stores one entry of parked bytes with no class, no credit and no settlement
// owed, gated on the cursor of the room instance that parked it: ordinary parked bytes with
// AppendParkedUpdate, and the guarded bytes a page's judged apply parked with AppendGuardedUpdate,
// which stores their markers in the same transaction. They changed nothing the room renders, and
// the commit that integrates them marks the document owed. A load of the stored history parks
// ordinary bytes again and integrates them once their predecessor arrives, which a browser that
// reconnects sends; the commit that integrates them stores them a second time, in its own update,
// which a load applies to no effect, since a struct a document already holds is skipped. A load
// cuts guarded bytes out by their markers and guards them again (onRoomReady); the landing commit
// that integrates them stores them in its own update, whose append moves them out of the row that
// guarded them and deletes their markers (landedGuardRewrites), so the store holds them once. The
// bytes are bounded by the room's pending queue (MaxPendingItems), which refuses an update that
// would park past it, and a struct sent again parks only once, so a peer that keeps sending what
// cannot integrate cannot grow the store past that bound per room instance.
//
// The bytes carry no observed time, so the gate refuses them once the document's issue is closed,
// whenever the room took them (observedBeforeClose), and once the document is deleted. On either
// refusal (ErrIssueClosed, ErrDocumentDeleted), and on any other failed append, appendFailed fails
// the instance, as StoreUpdateStored's failure of a browser update does. Such a refusal drops bytes
// that are in no tree, so it does not mark the instance (roomCursor.refusalDropped). Bytes of a
// marked instance are dropped unstored, as every later update of it is: the read here only spares
// the append its transaction, and the append reads the mark again once it holds the document's
// lock (appendRoomTx), where it stores nothing and answers version 0. The refusal that marks the
// instance takes the mark under that lock. The drain that marks an instance for a commit ygo
// logged unobserved does so without that lock (classifyDrained): that commit queues no bytes, and
// the drain marks the instance before it queues any later bytes of it, so the read here finds the
// mark for each of them. An entry left unstored here is never counted stored (storedParked): the
// room's failure, or the refusal that marked the instance, fails the instance, and its SyncStatus
// messages with it. Bytes wait for an edit the room lacks and can build on the update the store
// never takes as well; the browser that reconnects to the room loaded after the close sends them
// again with the edit they wait for.
func (s *Service) storeParkedEntry(room string, entry parkedBytes) {
	if s.roomFailed(room) || entry.instance.cursor.droppedRefusal() {
		return
	}
	if s.beforeParkedAppend != nil {
		s.beforeParkedAppend(room)
	}
	err := s.failNextAppend(room)
	var version persistence.Version
	// cut is the refused suffixes a guarded append found the entry holds a struct of and cut out
	// under the document's lock (cutRefusedGuards): all of the entry, or part of it.
	var cut [][2]uint64
	if err == nil {
		ctx := withRoomCursor(context.Background(), &entry.instance.cursor)
		if entry.guarded {
			version, cut, err = s.persistence.AppendGuardedUpdate(ctx, room, entry.update)
		} else {
			version, err = s.persistence.AppendParkedUpdate(ctx, room, entry.update)
		}
	}
	if err != nil {
		s.appendFailed(room, entry.instance, fmt.Errorf("store the parked bytes of a document update: %w", err))
		return
	}
	if len(cut) > 0 {
		// A refusal that committed while the append waited cut this guarded entry, all of it, or
		// part of it with the rest stored. The frame that carried the entry must get no 1: the
		// page deletes a row on a 1 to a frame that carried it, and that row holds the cut part,
		// which Postgres never holds. So the sender is refused before the entry counts as stored
		// (or, cut to nothing, as settled, so no other socket's SyncStatus waits on it and the
		// room does not fail).
		s.refuseCutSender(entry, cut)
	} else if version == 0 {
		// An instance the append found marked answers version 0, and is failed instead
		// (droppedRefusal); so is a failed room.
		return
	}
	entry.instance.storedParked(entry.seq)
}

// refuseCutSender refuses the sender of entry, a guarded entry the refused suffixes cut took all
// or part of while its append waited, before the entry counts as stored (storedParked), so the
// frame that carried it gets no 1.
//
// The room's instance learns the suffixes first (refuseSuffix). A refusal another process
// committed reaches this room by nothing else, and without them a frame of that suffix on the
// page's next connection would be guarded and cut again, with no refusal message: with them it is
// refused at once, with the message (refuseRefusedSuffixes), and the page parks the row.
//
// Under Server.AnswerOnceStored, ygo's ClosePeer does not close at once: it queues the close
// behind every SyncStatus the peer is owed for frames it sent before the call. The cut frame's own
// SyncStatus can still be in ygo's own wait for the store of the sender's earlier frames, which
// the room's batch lingers over, so the hold has not been offered it yet, and once storedParked
// counts the entry the hold would let it go as a 1 before the close. So the sender is marked
// refused first (refuseSender): the hold keeps every SyncStatus the sender is offered from then
// on, and every one it holds already, and the refused-update close drops them. ClosePeer sends no
// refusal message, so the page keeps the row as unsent; its next connection's resend of it is
// refused at once with the message, and the page parks it then: one reconnect later, with no
// typing lost.
func (s *Service) refuseCutSender(entry parkedBytes, cut [][2]uint64) {
	for _, pair := range cut {
		entry.instance.refuseSuffix(crdt.ClientID(pair[0]), pair[1])
	}
	entry.instance.refuseSender(entry.admission)
	s.srv.ClosePeer(entry.origin, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason)
}
