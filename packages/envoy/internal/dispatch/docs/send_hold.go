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

const documentStoreDeliveryLimit = 10 * time.Second

var (
	errStoreDropped = errors.New("the room holds an edit the store will never hold")
	errStoreLate    = errors.New("the store did not hold the room's edits within the delivery limit")
)

var heldForGood = make(chan struct{})

var releasedMoveHistory = func() <-chan struct{} {
	ready := make(chan struct{})
	close(ready)
	return ready
}()

type roomDelivery struct {
	deleteCloseSeams
	committed                  atomic.Uint64
	stored                     wakeSignal
	classified                 uint64
	repairs                    []openRepair
	failure                    error
	sockets                    map[*schemaAdmission]struct{}
	deleted                    bool
	peers                      map[any]*schemaAdmission
	refusedSenders             map[*schemaAdmission]struct{}
	waiting                    []*heldPosition
	releasing                  bool
	parkedQueued, parkedStored uint64
	parkedChecks               map[uint64]*schemaAdmission
	answers                    []*heldAnswer
	answering                  bool
}

type heldPosition struct {
	position uint64
	offered  time.Time
	release  chan struct{}
}

type heldAnswer struct {
	admission *schemaAdmission
	position  uint64
	offered   time.Time
	release   chan struct{}
	verdict   *answerVerdict
}

type openRepair struct {
	seq  uint64
	slot *suppressSlot
}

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

func (instance *roomInstance) hasOpenRepair() bool {
	if instance == nil {
		return false
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return len(instance.delivery.repairs) > 0
}

func (instance *roomInstance) unlistRepair(slot *suppressSlot) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.repairs = slices.DeleteFunc(instance.delivery.repairs, func(repair openRepair) bool { return repair.slot == slot })
}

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
	return !instance.repairsThroughLocked(position)
}

func (instance *roomInstance) repairsThroughLocked(position uint64) bool {
	return slices.ContainsFunc(instance.delivery.repairs, func(repair openRepair) bool { return repair.seq <= position })
}

func (instance *roomInstance) canStoreThrough(position uint64) bool {
	if instance.cursor.droppedRefusal() {
		return false
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.delivery.failure == nil && instance.delivery.classified >= position && !instance.repairsThroughLocked(position)
}

func (instance *roomInstance) storedThrough(position uint64) bool {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.delivery.failure == nil && instance.deliverableLocked(position, 0)
}

func (instance *roomInstance) deliveryFailure() error {
	if instance == nil {
		return nil
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.delivery.failure
}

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

func (instance *roomInstance) closeSocketLocked(admission *schemaAdmission) {
	delivery := &instance.delivery
	switch {
	case delivery.deleted:
		admission.closeFor(delivery.afterDeleteCode(deletedRoomClose(admission)))
	case delivery.failure != nil:
		admission.closeForStore(delivery.failure)
	}
}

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

func (instance *roomInstance) failDelivery(cause error) bool {
	if instance == nil {
		return false
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.failDeliveryLocked(cause)
}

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

func (instance *roomInstance) closeSocketsForStore() {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	for admission := range instance.delivery.sockets {
		instance.closeSocketLocked(admission)
	}
}

func (s *Service) liveInstance(room string) *roomInstance {
	if live := s.srv.GetDoc(room); live != nil {
		return s.instanceOf(live)
	}
	return nil
}

func (s *Service) failInstance(room string, instance *roomInstance, cause error) {
	if instance == nil {
		return
	}
	instance.failDelivery(cause)
	if instance.refusedAppendClose.Load() != appendCloseNone || instance.cursor.droppedRefusal() {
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

func (s *Service) onPeerSend(info websocket.PeerSendInfo) <-chan struct{} {
	instance := s.instanceOf(info.Doc)
	if instance == nil {
		return nil
	}
	admission := socketAdmissionOf(info.Context)
	if info.Kind == websocket.PeerSendAuth && admission != nil && admission.moveHistoryReply.Swap(false) {
		if info.Held != 0 {
			return releasedMoveHistory
		}
		return nil
	}
	document := info.Kind == websocket.PeerSendSyncStep2 || info.Kind == websocket.PeerSendUpdate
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
	}
	return s.safeDeleteHooks.AroundHold(info.Room, func() <-chan struct{} { return s.holdMessageLocked(info.Room, instance) })()
}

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

func (s *Service) failOnWait(room string, instance *roomInstance, err error, message string) {
	if errors.Is(err, errStoreLate) {
		err = fmt.Errorf("%w (%s)", err, s.storeDelivery)
	}
	if instance.failDelivery(err) {
		s.log().Warn(message, "room", room, "error", err)
		s.failInstance(room, instance, err)
	}
}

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

func (s *Service) repairStored(slot *suppressSlot) bool {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	return slot.update != nil && !slot.discarded
}
