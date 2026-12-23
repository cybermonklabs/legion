package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/provider/websocket"
)

// The store hold: no document socket receives an edit Postgres does not hold. ygo asks Dispatch
// about each message it is about to queue for one socket (Server.OnPeerSend): the relay of a
// peer's update, the answer to a SyncStep1, Server.BroadcastUpdate and the fan-out of Apply and of
// an injected update. A document message - a SyncStep2, which the answer to a SyncStep1 is, or an
// Update - gets a wait that closes only once the store holds every edit the room instance held
// when it was offered; ygo keeps the socket's held messages in order before its write queue, lets
// awareness, Pongs and Auth answers pass them, keeps every other message behind them, counts them
// against the socket's byte bound and drops them when the socket closes.
//
// Each room instance keeps all the hold knows of it in one place (roomDelivery): what the store
// holds of it, the repairs still open, its held messages, its failure and its sockets. So the
// failure closes exactly the sockets of the instance that failed, and nothing of an instance the
// room has since replaced.
//
// A message offered at the instance's commit position P (the last commit its note numbered) can
// carry nothing past P. It may go once every commit through P is classified, every update the
// instance listed as unstored through P is stored (awaitAppended), every repair the room took
// through P - a settlement's or the block-id backfill's, which the room sends its sockets before
// their transaction commits and never lists as unstored - has been committed by its writer, and
// every entry of parked bytes the instance queued for those commits is stored (parked_appender.go).
// The parked bytes are the structs and deletions a commit left waiting for an edit the room lacks:
// no commit's update carries them, but the answer to a SyncStep1 does, since it carries what the
// room holds parked (crdt.SplitStateAsUpdateV1), and only the room's appender stores them. Every
// change those read wakes the instance's notification (roomDelivery.stored), and a repair's own
// slot closes when its writer is done with it, so nothing polls.
//
// The hold judges a message by the room's own commits, so a message carrying bytes the room never
// applied would go out with them. Server.BroadcastUpdate sends such bytes, and each of its callers
// broadcasts only bytes the store holds already - a committed live write (publishLiveUpdate) and
// the stored rows a catch-up applies (catchUpRoom) - or repairs the room applied, a settlement's
// (commitRepairs, commitStamp) and the block-id backfill's (backfillBlockIDs), which wait on the
// instance's repair slots until their transaction commits.
//
// An instance fails once the store will never hold, or has not held within the delivery limit, an
// edit it took (failDelivery). From then on it sends no document message: the ones it holds are
// dropped and every later one is held for good, so no socket receives that edit, while awareness
// and Pongs still go out. Every failure starts the close of the instance's room in the same call
// (failInstance, failRoomLocked, the refusals' closes), and that close first closes every socket
// of the instance with 4412 and waits, bounded, for their close frames (awaitCloseFrames), then
// evicts or closes the room, which ends every socket of the room with no close frame. The delete's
// refusal of an append closes them with the delete's own codes instead, 4410 for a page with the
// capability (refuseDeletedDocumentAppend). A socket that joins the failed instance is closed with
// 4412 as it joins, or with the delete's code, and one that comes to it is refused at its upgrade
// (authorize). On 4412 the page reconnects and reads what the store holds.
//
// The receipt. A page deletes a saved row on the SyncStatus of 1 that answers the frame which
// carried it, so a SyncStatus waits too (holdAnswerLocked), whatever its flag, since the hook
// cannot tell a 0 from a 1, for what a document message offered when it was offered waits for:
// every commit through the instance's commit position classified, every update the instance
// listed through it stored, and every entry of parked bytes the instance had queued by then
// stored. The frame's own edits are among them: ygo offers its SyncStatus only once the frame's
// apply and its hook have run. ygo's own wait (Server.AnswerOnceStored) covers only the commits it
// numbered, and never the bytes a frame parks, which no commit carries. ygo keeps a SyncStatus
// behind the socket's held messages, so the answers stay in the order of the frames. A SyncStatus
// of a failed instance is held for good and dropped unsent by the 4412 close, so the page gets no 1
// for an edit the store dropped and keeps its row. A frame whose apply leaves part of it past the
// store - a guarded insert not yet judged, a parked deletion - is answered 0
// (Server.AnswerParkedNotApplied), whose wait is the same, and its rows go only on the 1 that
// answers the page's state once that part lands (parked_resync.go).

// documentStoreDeliveryLimit is how long a document message may wait for the store to hold the
// edits it carries: two of the 5 s bounds one server transaction may take, since a settlement can
// hold the room's persistence for one transaction.
const documentStoreDeliveryLimit = 10 * time.Second

var (
	// errStoreDropped is why an instance fails when the store will never hold an edit it took.
	errStoreDropped = errors.New("the room holds an edit the store will never hold")
	// errStoreLate is why it fails when the store has not held such an edit by the delivery
	// limit.
	errStoreLate = errors.New("the store did not hold the room's edits within the delivery limit")
)

// heldForGood is the wait of a document message to a socket of a failed instance: it never closes,
// and the socket's close drops the message.
var heldForGood = make(chan struct{})

// roomDelivery is one room instance's state for the store hold. The instance's unstoredMu guards
// it, but for committed.
type roomDelivery struct {
	// committed is the commit position of the last commit the room's commit note numbered
	// (roomRendering.note), which writes it under the document's lock: no document message the
	// room is about to send can be past it.
	committed atomic.Uint64
	// stored wakes every wait on the instance's stores (awaitAppended, awaitStored, the releaser)
	// each time an update leaves the instance's unstored updates, a drain classifies a commit, or
	// the instance fails.
	stored wakeSignal
	// classified is the position of the last commit a drain of the room's update log classified
	// (classifyDrained).
	classified uint64
	// repairs is every repair the room took whose writer may not have committed it yet: its slot
	// is listed here, on the instance whose room took it (classifyDrained).
	repairs []openRepair
	// failure is why the instance failed (failDelivery), nil while it has not.
	failure error
	// sockets is every document socket that joined the instance and has not ended
	// (bindSocketLocked): the sockets the close of its failed room closes with 4412
	// (awaitCloseFrames, closeSocketsForStore), and a delete's close with each one's own code
	// (closeSocketsForDelete).
	sockets map[*schemaAdmission]struct{}
	// deleted is set once a delete closed the instance's sockets (closeSocketsForDelete), or the
	// delete's refusal of its append failed it (failDeliveryForDelete), and deletedEarlier4410 is
	// whether that close gives an earlier page 4410: a socket that joins later is closed as it
	// joins, with that code.
	deleted, deletedEarlier4410 bool
	// peers is each socket of the instance that has sent the room an update, by the origin ygo
	// applies the socket's updates with (notePeer): a guarded entry names its sender by it
	// (queueParked).
	peers map[any]*schemaAdmission
	// refusedSenders is each socket a refusal cut an update of while the update waited for its
	// store (refuseSender): the hold keeps every SyncStatus offered to it for good, and the
	// refused-update close drops them.
	refusedSenders map[*schemaAdmission]struct{}
	// waiting is the instance's held document messages, one wait per commit position in the order
	// they were offered, and releasing whether a releaser runs for them (releaseHeld).
	waiting   []*heldPosition
	releasing bool
	// parkedQueued is how many entries of parked bytes the instance has queued for the room's
	// appender (queueParked), each numbered in turn from 1, and parkedStored the last of them up to
	// which every one is stored (storedParked).
	parkedQueued, parkedStored uint64
	// parkedChecks tracks socket entries not yet stored. A later apply can integrate their
	// bytes before the parked appender stores them, so its append also checks their callers.
	parkedChecks map[uint64]*schemaAdmission
	// answers is the instance's held SyncStatus messages, in the order they were offered, and
	// answering whether a releaser runs for them (releaseAnswers).
	answers   []*heldAnswer
	answering bool
}

// heldPosition is the wait the messages offered at one commit position share: release is closed
// once the store holds every edit of the instance through position and every entry of parked
// bytes the instance queued for those commits, and offered is when the first of them was offered,
// from which the delivery limit counts. The parked entries are read once every commit through
// position is classified (releaseHeld), so a message offered later at the same position shares
// the wait.
type heldPosition struct {
	position uint64
	offered  time.Time
	release  chan struct{}
}

// heldAnswer is one SyncStatus the instance holds for admission's socket: it may go once the
// store holds every edit of the instance through position, as it stood when the answer was
// offered, and every entry of parked bytes the instance has queued by the time it is released
// (awaitQueuedParked). Its delivery limit counts from offered. verdict is the test hooks' record of
// it, nil without them.
type heldAnswer struct {
	admission *schemaAdmission
	position  uint64
	offered   time.Time
	release   chan struct{}
	verdict   *answerVerdict
}

// openRepair is a repair the room took at commit position seq, whose writer holds slot until its
// transaction has committed the repair or given it up.
type openRepair struct {
	seq  uint64
	slot *suppressSlot
}

// listRepair records a repair room's instance took at seq (classifyDrained), which a document
// message offered at or past seq waits for until its writer has committed it; the writer's commit
// takes it off again (finishSuppressedPersistence), whether or not a message waits for it. A repair
// its writer committed already is not listed. Lock order: the instance's unstoredMu, then
// suppressMu.
func (s *Service) listRepair(instance *roomInstance, seq uint64, slot *suppressSlot) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	s.suppressMu.Lock()
	committed := slot.update != nil
	if !committed {
		slot.instance = instance
	}
	s.suppressMu.Unlock()
	if !committed {
		instance.delivery.repairs = append(instance.delivery.repairs, openRepair{seq: seq, slot: slot})
	}
}

// unlistRepair forgets the repair slot holds once its writer committed it.
func (instance *roomInstance) unlistRepair(slot *suppressSlot) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.repairs = slices.DeleteFunc(instance.delivery.repairs, func(repair openRepair) bool { return repair.slot == slot })
}

// deliverableLocked reports whether a message the instance offered at commit position, with parked
// the instance's count of queued entries of parked bytes it waits for, may go now: every commit
// through position is classified, every update it listed through position is stored, no repair it
// took through position is open, and every entry of parked bytes through parked is stored. A
// document message and a SyncStatus both wait for it. The instance's unstoredMu is held.
func (instance *roomInstance) deliverableLocked(position, parked uint64) bool {
	delivery := &instance.delivery
	if delivery.classified < position || delivery.parkedStored < parked {
		return false
	}
	for _, class := range instance.unstored {
		if class.seq > position {
			break
		}
		if !class.stored.Load() {
			return false
		}
	}
	return !slices.ContainsFunc(delivery.repairs, func(repair openRepair) bool { return repair.seq <= position })
}

// deliveryFailure is why the instance failed, nil while it has not or for a nil instance.
func (instance *roomInstance) deliveryFailure() error {
	if instance == nil {
		return nil
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.delivery.failure
}

// bindSocketLocked takes admission's socket among the instance's sockets, the ones the close of
// its failed room closes (closeSocketsForStore) and a delete's close closes
// (closeSocketsForDelete), and closes a socket that joins the instance once a delete closed it, or
// once it has failed, at once (closeSocketLocked): it receives none of it. A nil admission is a
// socket no admission of this service made. The instance's unstoredMu is held.
func (instance *roomInstance) bindSocketLocked(admission *schemaAdmission) {
	if admission == nil {
		return
	}
	delivery := &instance.delivery
	if _, bound := delivery.sockets[admission]; bound {
		return
	}
	if delivery.sockets == nil {
		delivery.sockets = make(map[*schemaAdmission]struct{})
	}
	delivery.sockets[admission] = struct{}{}
	admission.instance.Store(instance)
	instance.closeSocketLocked(admission)
}

// closeSocketLocked closes admission's socket for the state of the instance: with the delete's own
// code where a delete marked the instance (delivery.deleted, deletedRoomClose), else with the store
// hold's where it has failed (closeForStore), else not at all. A delete's close comes first, since
// an instance whose append a delete refused has failed too (refuseDeletedDocumentAppend), and a
// socket's first close stands. The instance's unstoredMu is held.
func (instance *roomInstance) closeSocketLocked(admission *schemaAdmission) {
	delivery := &instance.delivery
	switch {
	case delivery.deleted:
		admission.closeFor(deletedRoomClose(admission, delivery.deletedEarlier4410))
	case delivery.failure != nil:
		admission.closeForStore(delivery.failure)
	}
}

// unbindSocket forgets admission's socket, which has ended, among the instance's sockets, its
// senders (notePeer), its refused senders (refuseSender) and the senders owed a resync
// (forgetSocket).
func (instance *roomInstance) unbindSocket(admission *schemaAdmission) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	delete(instance.delivery.sockets, admission)
	delete(instance.delivery.refusedSenders, admission)
	for origin, peer := range instance.delivery.peers {
		if peer == admission {
			delete(instance.delivery.peers, origin)
		}
	}
	instance.forgetSocket(admission)
}

// notePeer records admission's socket as the sender of the updates ygo applies with origin, the
// first time the socket sends the room one, before its apply: a guarded entry that apply queues
// names the socket by it (queueParked), whichever drain classifies the commit, so a refusal that
// cuts the entry can refuse the socket (refuseSender). A nil instance or admission records nothing.
func (instance *roomInstance) notePeer(origin any, admission *schemaAdmission) {
	if instance == nil || admission == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	if instance.delivery.peers == nil {
		instance.delivery.peers = make(map[any]*schemaAdmission)
	}
	if _, known := instance.delivery.peers[origin]; !known {
		instance.delivery.peers[origin] = admission
	}
}

func (instance *roomInstance) senderAdmission(origin any) *schemaAdmission {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.delivery.peers[origin]
}

// refuseSender marks admission's socket as one a refusal cut an update of while the update
// waited for its store (storeParkedEntry). The hold keeps every SyncStatus offered to the socket
// from then on for good (holdAnswerLocked), and every one it already holds (releaseAnswersLocked),
// and the refused-update close the caller sends next drops them all. Under
// Server.AnswerOnceStored that close goes out only after every answer the socket is owed, and the
// cut frame's own answer can still wait in ygo for the store of the socket's earlier frames: it is
// offered after the cut entry counts stored, and without the mark it would go out as a 1 before
// the close. A nil admission, a sender the instance does not know, marks nothing.
func (instance *roomInstance) refuseSender(admission *schemaAdmission) {
	if admission == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	if instance.delivery.refusedSenders == nil {
		instance.delivery.refusedSenders = make(map[*schemaAdmission]struct{})
	}
	instance.delivery.refusedSenders[admission] = struct{}{}
}

// failDelivery records cause as the instance's failure, unless it failed already: every document
// message and every SyncStatus it holds is dropped and every later one is held for good, so none
// of what the store does not hold goes out, and no answer of it either, while awareness and Pongs
// still do. Its sockets stay open until the close of its room, which every failure starts
// (failInstance, the refusals' closes), closes them with the store hold's code before it ends them
// (awaitCloseFrames). It reports whether this call failed the instance. A nil instance is one no
// load made.
func (instance *roomInstance) failDelivery(cause error) bool {
	if instance == nil {
		return false
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.failDeliveryLocked(cause)
}

// failDeliveryLocked is failDelivery with the instance's unstoredMu held.
func (instance *roomInstance) failDeliveryLocked(cause error) bool {
	delivery := &instance.delivery
	if delivery.failure != nil {
		return false
	}
	delivery.failure = cause
	clear(delivery.waiting)
	delivery.waiting = nil
	clear(delivery.answers)
	delivery.answers = nil
	delivery.stored.wake()
	return true
}

// closeSocketsForStore closes every socket of the failed instance with the store hold's code
// (storeHoldClose): ygo drops what each holds and sends it the close frame from the socket's
// context watcher. An instance a delete marked (delivery.deleted: the delete refused its append,
// refuseDeletedDocumentAppend) gives each socket the delete's own code instead
// (closeSocketLocked), since a socket's first close stands. A socket that joins later is closed as
// it joins (bindSocketLocked).
func (instance *roomInstance) closeSocketsForStore() {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	for admission := range instance.delivery.sockets {
		instance.closeSocketLocked(admission)
	}
}

// liveInstance is the instance of the room ygo holds under room now, nil while it holds none or
// one still loading.
func (s *Service) liveInstance(room string) *roomInstance {
	if live := s.srv.GetDoc(room); live != nil {
		return s.instanceOf(live)
	}
	return nil
}

// failInstance fails instance (failDelivery), a room instance of room, and then fails the room
// while it still holds instance and no close of it is owed already: an append the gate refused for
// the closed issue or the delete closes the room itself (refuseClosedIssueAppend,
// refuseDeletedDocumentAppend), and a failed room is being evicted. So a failed instance always
// leaves its room, and a late failure of an instance the room no longer holds touches nothing but
// that instance's own sockets.
func (s *Service) failInstance(room string, instance *roomInstance, cause error) {
	if instance == nil {
		return
	}
	instance.failDelivery(cause)
	if instance.issueCloseStarted.Load() || instance.deleteCloseStarted.Load() || instance.cursor.droppedRefusal() {
		return
	}
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	defer s.unlockState(room, state)
	if s.liveInstance(room) == instance {
		s.failRoomLocked(room, state, cause)
	}
}

// joinDelivery is ygo's OnPeerJoin: the socket that joined room is one of the room instance's
// sockets from here (bindSocketLocked). ygo runs the hook on a goroutine of its own once the peer
// is in the room, so a message can be offered to the socket first; onPeerSend binds it then, and
// this bind finds it bound.
func (s *Service) joinDelivery(ctx context.Context, room string) {
	admission := socketAdmissionOf(ctx)
	if admission == nil {
		return
	}
	if instance := s.liveInstance(room); instance != nil {
		instance.unstoredMu.Lock()
		instance.bindSocketLocked(admission)
		instance.unstoredMu.Unlock()
	}
}

// onPeerSend is ygo's OnPeerSend. It runs with the socket's write lock held, so it only reads the
// room instance and takes locks no call into the server is made under, and returns at once: the
// socket that sent an edit is never held up by the relay of that edit, nor by the store of it. The
// socket is one of the instance's from its first message on, as from its join (joinDelivery). A
// document message to any socket, with the document-delete capability or without it, gets the
// wait of its commit position (holdMessageLocked), nil once the store holds everything it may
// carry, and a SyncStatus the wait of the receipt (holdAnswerLocked); every other message gets
// nil, which ygo still keeps behind the socket's held messages, but for awareness, a Pong and an
// Auth answer. hold_off_artifact gives one document's document messages nil, and leaves its
// SyncStatus messages held.
func (s *Service) onPeerSend(info websocket.PeerSendInfo) <-chan struct{} {
	instance := s.instanceOf(info.Doc)
	if instance == nil {
		return nil
	}
	admission := socketAdmissionOf(info.Context)
	document := info.Kind == websocket.PeerSendSyncStep2 || info.Kind == websocket.PeerSendUpdate
	hold := document && s.safeDeleteHooks.HoldOn(info.Room)
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.bindSocketLocked(admission)
	switch {
	case info.Kind == websocket.PeerSendSyncStatus:
		return s.holdAnswerLocked(info.Room, instance, admission)
	case !document:
		return nil
	case instance.delivery.failure != nil:
		return heldForGood
	case !hold:
		return nil
	}
	return s.holdMessageLocked(info.Room, instance)
}

// holdAnswerLocked is the wait of a SyncStatus room's instance offers now to admission's socket:
// nil where the store holds every edit of the instance through its commit position and every
// entry of parked bytes it has queued, else a wait of its own that a releaser of the instance's
// answers closes (releaseAnswers), started here where none runs; for a failed instance, and for
// a socket a refusal cut an update of (refuseSender), it never closes. Positions are taken under
// the instance's lock, so the waits stand in the order offered. The instance's unstoredMu is held.
func (s *Service) holdAnswerLocked(room string, instance *roomInstance, admission *schemaAdmission) <-chan struct{} {
	delivery := &instance.delivery
	verdict := s.hooks.offerAnswer(room, admission)
	if _, refused := delivery.refusedSenders[admission]; refused || delivery.failure != nil {
		return heldForGood
	}
	position, parked := delivery.committed.Load(), delivery.parkedQueued
	if instance.deliverableLocked(position, parked) {
		verdict.release()
		return nil
	}
	held := &heldAnswer{admission: admission, position: position, offered: s.clock.Now(), release: make(chan struct{}), verdict: verdict}
	delivery.answers = append(delivery.answers, held)
	if !delivery.answering {
		delivery.answering = true
		go s.releaseAnswers(room, instance)
	}
	return held.release
}

// holdMessageLocked is the wait of a document message room's instance offers now: nil where it may
// go at once, else the wait of the instance's commit position, which every message offered at that
// position shares, and which a releaser of the instance closes (releaseHeld), started here where
// none runs. A message that may go at once finds every commit through the position classified, so
// every entry of parked bytes those commits queued is counted in parkedQueued. Positions are taken
// under the instance's lock, so the waits stand in commit order. The instance's unstoredMu is held.
func (s *Service) holdMessageLocked(room string, instance *roomInstance) <-chan struct{} {
	delivery := &instance.delivery
	position := delivery.committed.Load()
	if instance.deliverableLocked(position, delivery.parkedQueued) {
		return nil
	}
	if last := len(delivery.waiting) - 1; last >= 0 && delivery.waiting[last].position == position {
		return delivery.waiting[last].release
	}
	held := &heldPosition{position: position, offered: s.clock.Now(), release: make(chan struct{})}
	delivery.waiting = append(delivery.waiting, held)
	if !delivery.releasing {
		delivery.releasing = true
		go s.releaseHeld(room, instance)
	}
	return held.release
}

// releaseHeld lets room's instance's held messages go, the oldest first: it waits until the store
// holds everything the oldest may carry (awaitRelease), then closes its wait and that of every
// later one that may go too, and goes on to the next, until none is held. It holds no socket's
// lock and writes to no socket, so a socket that stopped reading delays no other: ygo moves each
// socket's released messages into its own queue.
//
// A wait that ends past the delivery limit of the oldest message, or on a repair its writer did not
// store, is a failure the releaser alone finds: it fails the instance, and the room with it
// (failInstance). A wait that ends because the instance has failed already leaves the room to the
// code that failed it, which knows how the room ends: an append the closed issue or the delete
// refused closes the room itself (appendFailed), and a failed room is evicted.
func (s *Service) releaseHeld(room string, instance *roomInstance) {
	delivery := &instance.delivery
	for {
		instance.unstoredMu.Lock()
		if delivery.failure != nil || len(delivery.waiting) == 0 {
			delivery.releasing = false
			instance.unstoredMu.Unlock()
			return
		}
		oldest := delivery.waiting[0]
		instance.unstoredMu.Unlock()
		if !s.awaitRelease(room, instance, oldest.position, oldest.offered, true,
			"dispatch: closed a document room's sockets: an edit they were to receive is not stored") {
			continue
		}
		instance.unstoredMu.Lock()
		instance.releaseThroughLocked(oldest.position, s.clock.Now(), s.storeDelivery, &s.holdTimings)
		instance.unstoredMu.Unlock()
	}
}

// awaitRelease is the wait of a releaser's oldest held message, which room's instance offered at
// position at offered: until the store holds every edit of the instance through position
// (awaitStored, or awaitDeliverable where timed, which counts the hold's own part of the wait in
// its timings), then every entry of parked bytes the instance has queued by then
// (awaitQueuedParked), within the delivery limit counted from offered. It answers whether the
// message may go. A wait that fails is the releaser's to answer (failOnWait, which logs message):
// it fails the instance and its room, or leaves an instance that failed already to the code that
// failed it.
func (s *Service) awaitRelease(room string, instance *roomInstance, position uint64, offered time.Time, timed bool, message string) bool {
	ctx, cancel := s.clock.WithDeadline(context.Background(), offered.Add(s.storeDelivery))
	var err error
	if timed {
		err = s.awaitDeliverable(ctx, instance, position)
	} else {
		_, err = s.awaitStored(ctx, instance, position)
	}
	if err == nil {
		err = s.awaitQueuedParked(ctx, room, instance)
	}
	cancel()
	if err != nil {
		s.failOnWait(room, instance, err, message)
		return false
	}
	return true
}

// releaseThroughLocked lets go the held messages of the oldest commit position, oldest, whose wait
// the store has met, and with them each later one that may go now and whose own limit, counted
// from when it was offered, has not passed by now: a later message whose limit has passed is the
// next oldest, whose wait answers late (awaitDeliverable). A later one waits for every parked entry
// queued by now: the entries of its own commits may have been queued after its offer. It counts
// each position it lets go once in timings' held part, from its offer to now. The instance's
// unstoredMu is held.
func (instance *roomInstance) releaseThroughLocked(oldest uint64, now time.Time, limit time.Duration, timings *holdTimings) {
	delivery := &instance.delivery
	released := 0
	for _, held := range delivery.waiting {
		if held.position > oldest && (now.After(held.offered.Add(limit)) || !instance.deliverableLocked(held.position, delivery.parkedQueued)) {
			break
		}
		close(held.release)
		timings.record(holdHeld, now.Sub(held.offered))
		released++
	}
	clear(delivery.waiting[:released])
	delivery.waiting = delivery.waiting[released:]
}

// awaitDeliverable waits until the store holds everything a document message instance offered at
// position may carry (awaitStored), and counts the hold's own part of that wait in its timings.
func (s *Service) awaitDeliverable(ctx context.Context, instance *roomInstance, position uint64) error {
	classes, err := s.awaitStored(ctx, instance, position)
	if err != nil {
		return err
	}
	var lastCommit int64
	for _, class := range classes {
		lastCommit = max(lastCommit, class.committedAt.Load())
	}
	if lastCommit > 0 {
		s.holdTimings.record(holdReleased, time.Since(time.Unix(0, lastCommit)))
	}
	return nil
}

// failOnWait answers err, the end of a releaser's wait for instance's stores: a wait past the
// delivery limit, or on a store that never will be, is a failure the releaser alone finds, so it
// fails the instance, and the room with it (failInstance), logging message. A wait that ends
// because the instance has failed already leaves the room to the code that failed it.
func (s *Service) failOnWait(room string, instance *roomInstance, err error, message string) {
	if errors.Is(err, errStoreLate) {
		err = fmt.Errorf("%w (%s)", err, s.storeDelivery)
	}
	if instance.failDelivery(err) {
		s.log().Warn(message, "room", room, "error", err)
		s.failInstance(room, instance, err)
	}
}

// awaitQueuedParked waits until every entry of parked bytes instance has queued by now is stored
// (awaitParked), and starts room's appender where one of them is not stored yet (handOffParked
// starts one only where entries wait and none runs). A releaser calls it once every commit through
// its oldest message's position is classified, since only then is each entry those commits parked
// queued: another drain of the room's log (a readPoint) can take a frame's commit off the log
// before the frame's observers run, and queue its entry after the message was offered, past a
// hand-off that found nothing queued. The count only grows, so the entries queued by then are all
// the message may carry or answer for.
func (s *Service) awaitQueuedParked(ctx context.Context, room string, instance *roomInstance) error {
	instance.unstoredMu.Lock()
	parked := instance.delivery.parkedQueued
	unstored := instance.delivery.parkedStored < parked
	instance.unstoredMu.Unlock()
	if unstored {
		s.handOffParked(room)
	}
	return awaitParked(ctx, instance, parked)
}

// releaseAnswers lets room's instance's held SyncStatus messages go, the oldest first, as
// releaseHeld lets its document messages go: it waits until the store holds everything the oldest
// answers for (awaitRelease), then closes its wait and that of every later one that may go too,
// until none is held. A wait past the oldest's delivery limit, or on a store that never will be,
// fails the instance and its room (failOnWait), whose close drops the held answers.
func (s *Service) releaseAnswers(room string, instance *roomInstance) {
	delivery := &instance.delivery
	for {
		instance.unstoredMu.Lock()
		if delivery.failure != nil || len(delivery.answers) == 0 {
			delivery.answering = false
			instance.unstoredMu.Unlock()
			return
		}
		oldest := delivery.answers[0]
		instance.unstoredMu.Unlock()
		if !s.awaitRelease(room, instance, oldest.position, oldest.offered, false,
			"dispatch: closed a document room's sockets: an edit their answer waits for is not stored") {
			continue
		}
		instance.unstoredMu.Lock()
		instance.releaseAnswersLocked(oldest, s.clock.Now(), s.storeDelivery)
		instance.unstoredMu.Unlock()
	}
}

// releaseAnswersLocked lets go the oldest held SyncStatus, whose wait the store has met, and with
// it each later one that may go now and whose own limit has not passed by now. A later one waits
// for every parked entry queued by now: the entries of its own commits may have been queued after
// its offer (releaseAnswers). One held for a socket a refusal cut an update of (refuseSender)
// leaves the list unreleased: the refused-update close drops it. The instance's unstoredMu is
// held.
func (instance *roomInstance) releaseAnswersLocked(oldest *heldAnswer, now time.Time, limit time.Duration) {
	delivery := &instance.delivery
	released := 0
	for _, held := range delivery.answers {
		if held != oldest && (now.After(held.offered.Add(limit)) || !instance.deliverableLocked(held.position, delivery.parkedQueued)) {
			break
		}
		released++
		if _, refused := delivery.refusedSenders[held.admission]; refused {
			continue
		}
		close(held.release)
		held.verdict.release()
	}
	clear(delivery.answers[:released])
	delivery.answers = delivery.answers[released:]
}

// awaitParked waits until every entry of parked bytes instance queued through parked is stored
// (storedParked). It answers errStoreDropped once the instance fails, and errStoreLate once ctx
// ends first, or ends before the wait returns.
func awaitParked(ctx context.Context, instance *roomInstance, parked uint64) error {
	delivery := &instance.delivery
	for {
		instance.unstoredMu.Lock()
		failed, stored := delivery.failure != nil, delivery.parkedStored >= parked
		var wake <-chan struct{}
		if !failed && !stored {
			wake = delivery.stored.wait()
		}
		instance.unstoredMu.Unlock()
		switch {
		case failed:
			return errStoreDropped
		case stored && ctx.Err() != nil:
			return errStoreLate
		case stored:
			return nil
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return errStoreLate
		}
	}
}

// awaitStored waits until the store holds everything a message instance offered at position may
// carry, and answers the updates it waited for: every commit through position classified, every
// repair the room took through it committed by its writer, and every update it listed through it
// stored. It answers errStoreDropped where one of them never will be or the instance failed, and
// errStoreLate once ctx ends first, or ends before the wait returns: a store that ends past the
// limit releases nothing.
func (s *Service) awaitStored(ctx context.Context, instance *roomInstance, position uint64) ([]*queuedClass, error) {
	delivery := &instance.delivery
	var classes []*queuedClass
	var repairs []openRepair
	for {
		instance.unstoredMu.Lock()
		failed := delivery.failure != nil
		classified := delivery.classified >= position
		var wake <-chan struct{}
		switch {
		case failed:
		case classified:
			for _, class := range instance.unstored {
				if class.seq > position {
					break
				}
				classes = append(classes, class)
			}
			for _, repair := range delivery.repairs {
				if repair.seq <= position {
					repairs = append(repairs, repair)
				}
			}
		default:
			wake = delivery.stored.wait()
		}
		instance.unstoredMu.Unlock()
		if failed {
			return nil, errStoreDropped
		}
		if classified {
			break
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, errStoreLate
		}
	}
	for _, repair := range repairs {
		select {
		case <-repair.slot.ready:
		case <-ctx.Done():
			return nil, errStoreLate
		}
		if !s.repairStored(repair.slot) {
			return nil, errStoreDropped
		}
		instance.unlistRepair(repair.slot)
	}
	appended, err := awaitAppended(ctx, instance, classes)
	switch {
	case err != nil, ctx.Err() != nil:
		return nil, errStoreLate
	case !appended:
		return nil, errStoreDropped
	}
	return classes, nil
}

// repairStored reports whether the writer of the repair slot held stored it: it finished the slot
// once its transaction committed (finishSuppressedPersistence), where a writer that gave the
// repair up discarded it and a failed room let it go. slot.ready is closed.
func (s *Service) repairStored(slot *suppressSlot) bool {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	return slot.update != nil && !slot.discarded
}
