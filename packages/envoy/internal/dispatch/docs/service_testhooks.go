//go:build testhooks

package docs

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestHooks is the switch of the document service's test hooks (Deps.TestHooks). A service built
// with it off holds no hook state, and every hook answers ErrTestHooksOff.
type TestHooks bool

func (on TestHooks) state() *testHooks {
	if !on {
		return nil
	}
	return newTestHooks()
}

type faultDeps struct {
	RoomFaults roombus.FaultSettings
}

func (deps faultDeps) roomFaults(on TestHooks) *roombus.Faults {
	if !on {
		return nil
	}
	if err := CheckLegacyRoomChannels(deps.RoomFaults.DropLegacy); err != nil {
		panic(err)
	}
	faults, err := roombus.NewFaults(deps.RoomFaults)
	if err != nil {
		panic(err)
	}
	return faults
}

func (s *Service) parkCompactions(pg *PgVersioned) {
	if s.hooks != nil {
		pg.duringCompactionFold = s.parkCompaction
	}
}

type quiesceState struct {
	on atomic.Bool
}

func (q *quiesceState) active() bool {
	return q.on.Load()
}

func (s *Service) Quiesce(ctx context.Context) error {
	defer s.compactions.pause(ctx)()
	s.quiesce.on.Store(true)
	defer s.quiesce.on.Store(false)
	s.stopAllSettleTimers()
	var firstErr error
	s.rooms.Range(func(key, value any) bool {
		room := key.(string)
		state := value.(*roomState)
		state.mu.Lock()
		state.roomGeneration = s.nextRoomGeneration()
		s.stopSettleTimer(state.settle)
		state.settleFailures = 0
		state.mu.Unlock()
		if err := s.evictRoom(ctx, room, state); err != nil && firstErr == nil {
			firstErr = err
		}
		return true
	})
	s.waitSettles(ctx)
	s.waitEvictions(ctx)
	s.rooms.Range(func(key, _ any) bool {
		s.releaseIfUnused(key.(string))
		return true
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}

var newServiceHook func(*Service)

type serviceSeams struct {
	leaveOwedOnStop             bool
	excerptWaiting              func(at time.Time, ok bool)
	excerptIdle                 func()
	beforeSettleStart           func(room string)
	afterSettleLock             func(room string)
	afterSettleVersionWrite     func(room string) error
	afterEditNoticeIDs          func(ids []string)
	afterEditNoticeRead         func(artifactID string)
	afterSettleWarm             func(room string)
	beforeAwarenessWatch        func(room string, aw *awareness.Awareness)
	beforeAwarenessRecord       func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAwarenessAnswerRecord func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAwarenessResolve      func(room string, batch map[uint64]awarenessEntry)
	afterReadWarm               func(room string)
	afterMarkMiss               func(room string)
	afterCaptureAuthorsTake     func(room string)
	afterForkAuthorsTake        func(room string)
	beforeCaptureMeasure        func(room string)
	afterCaptureFork            func(room string)
	afterForkRead               func(room string)
	afterAnchorRefresh          func(artifactID string, refreshed int)
	checkRendering              func(at string, write *liveWrite)
	checkKeptTree               func(fragment *crdt.YXmlFragment, kept keptBlocks, read pmdoc.ValidDocument)
	beforePublish               func(write *liveWrite)
	afterSettleAuthorsTake      func(room string)
	afterSettleRead             func(room string)
	afterSettleTreeRead         func(room string, read *pmdoc.Node)
	beforeSettleVersionRender   func(room string, read *pmdoc.Node, reused bool)
	afterSettleReconcile        func(room string)
	afterSettleItemsCounted     func()
	afterSettleVersionRead      func(room string)
	afterExcerptRead            func(artifactID string)
	afterExcerptLock            func(artifactID string)
	beforeIndexCheck            func(owner string)
	afterLiveChange             func()
	afterDocumentRead           func(artifactID string)
	beforeSettleCommit          func(room string)
	afterSettleStamp            func(room string)
	afterSettleCommitFailed     func(room string)
	afterCommitFailed           func(room string)
	beforeObserveUpdate         func(room string)
	afterCreditUpdate           func(room string)
	afterLiveCommit             func(room string)
	beforeFlushMeasure          func(room string)
	afterPublishRefused         func(room string)
	afterStateLookup            func(room string)
	beforeCloseBehindHeadLock   func(room string)
	afterRoomCloseReserved      func(room string)
	afterRoomClosePinned        func(room string)
	afterRoomClosed             func(room string)
	beforeFailedEviction        func(room string)
	awaitingCloseFrames         func(room string)
	beforeRefusedAppendClose    func(room string)
	beforeParkedAppend          func(room string)
	awaitingParkedAppends       func()
	whileComputing              func()
	settlementWoke              func(room string)
	admissionRendered           func(room string)
	afterSocketIssueRead        func(room string)
	afterLoadDeletesRead        func(room string)
	afterLoadRendered           func(room string)
	afterLoadDeletesVerified    func(room string)
	afterSocketAdmitted         func(room string)
	afterSocketPreload          func(room string, loaded *persistence.LoadResult)
	beforeUnloadEndsLoad        func(room string)
	retireEntered               func(room string)
	afterRetireReserved         func(room string)
	afterRetireLeft             func(room string)
	awaitingRetirement          func(room string)
	awaitingRecovery            func(room string)
	awaitingLoads               func(room string)
	awaitingBlockChange         func(room string)
	bootstrapping               func(room string, state []byte)
	inServiceTransaction        func(txn *crdt.Transaction)
	pageCheckJudged             func(crdt.InsertedItem)
	afterGuardedRefusal         func(room string, won []crdt.ID, err error)
	beforePeerApply             func(room string)
	beforeBehindCopy            func(room string)
	beforeRowsBehindRead        func(room string)
	beforeRowsBehindDecode      func(room string)
}

func runHook[T any](hook func(T), value T) {
	if hook != nil {
		hook(value)
	}
}

// LeaveOwedSettlementsAtStopForTest makes Shutdown end without the settlements that the open documents owe,
// as a process that is killed leaves them.
func (s *Service) LeaveOwedSettlementsAtStopForTest() { s.leaveOwedOnStop = true }

// ShutCompactionQueueForTest ends the compaction queue, so that no compaction runs on its timer during what the
// test measures. A room that closes still folds its updates.
func (s *Service) ShutCompactionQueueForTest() { s.compactions.shutDown() }

func (h *serviceSeams) excerptHooks() duty.WokenHooks {
	return duty.WokenHooks{Waiting: h.excerptWaiting, Idle: h.excerptIdle}
}

func (h *serviceSeams) runBeforeSettleStart(room string) { runHook(h.beforeSettleStart, room) }

func (h *serviceSeams) runAfterSettleLock(room string) { runHook(h.afterSettleLock, room) }

func (h *serviceSeams) runAfterSettleVersionWrite(room string, err error) error {
	if err != nil || h.afterSettleVersionWrite == nil {
		return err
	}
	return h.afterSettleVersionWrite(room)
}

func (h *serviceSeams) runAfterEditNoticeIDs(ids []string) { runHook(h.afterEditNoticeIDs, ids) }

func (h *serviceSeams) runAfterEditNoticeRead(artifactID string) {
	runHook(h.afterEditNoticeRead, artifactID)
}

func (h *serviceSeams) runAfterSettleWarm(room string) { runHook(h.afterSettleWarm, room) }

func (h *serviceSeams) runAfterReadWarm(room string) { runHook(h.afterReadWarm, room) }

func (h *serviceSeams) runAfterMarkMiss(room string) { runHook(h.afterMarkMiss, room) }

func (h *serviceSeams) runAfterCaptureAuthorsTake(room string) {
	runHook(h.afterCaptureAuthorsTake, room)
}

func (h *serviceSeams) runAfterForkAuthorsTake(room string) { runHook(h.afterForkAuthorsTake, room) }

func (h *serviceSeams) runBeforeCaptureMeasure(room string) { runHook(h.beforeCaptureMeasure, room) }

func (h *serviceSeams) runAfterCaptureFork(room string) { runHook(h.afterCaptureFork, room) }

func (h *serviceSeams) runAfterForkRead(room string) { runHook(h.afterForkRead, room) }

func (h *serviceSeams) runBeforePublish(write *liveWrite) { runHook(h.beforePublish, write) }

func (h *serviceSeams) runAfterSettleAuthorsTake(room string) {
	runHook(h.afterSettleAuthorsTake, room)
}

func (h *serviceSeams) runAfterSettleRead(room string) { runHook(h.afterSettleRead, room) }

func (h *serviceSeams) runAfterSettleReconcile(room string) { runHook(h.afterSettleReconcile, room) }

func (h *serviceSeams) runAfterSettleItemsCounted() {
	if h.afterSettleItemsCounted != nil {
		h.afterSettleItemsCounted()
	}
}

func (h *serviceSeams) runAfterExcerptRead(artifactID string) {
	runHook(h.afterExcerptRead, artifactID)
}

func (h *serviceSeams) runAfterExcerptLock(artifactID string) {
	runHook(h.afterExcerptLock, artifactID)
}

func (h *serviceSeams) runBeforeIndexCheck(owner string) { runHook(h.beforeIndexCheck, owner) }

func (h *serviceSeams) runAfterLiveChange() {
	if h.afterLiveChange != nil {
		h.afterLiveChange()
	}
}

func (h *serviceSeams) runAfterDocumentRead(artifactID string) {
	runHook(h.afterDocumentRead, artifactID)
}

func (h *serviceSeams) runBeforeSettleCommit(room string) { runHook(h.beforeSettleCommit, room) }

func (h *serviceSeams) runAfterSettleStamp(room string) { runHook(h.afterSettleStamp, room) }

func (h *serviceSeams) runBeforeObserveUpdate(room string) { runHook(h.beforeObserveUpdate, room) }

func (h *serviceSeams) runBeforeFlushMeasure(room string) { runHook(h.beforeFlushMeasure, room) }

func (h *serviceSeams) runAfterPublishRefused(room string) { runHook(h.afterPublishRefused, room) }

func (h *serviceSeams) runAfterStateLookup(room string) { runHook(h.afterStateLookup, room) }

func (h *serviceSeams) runBeforeCloseBehindHeadLock(room string) {
	runHook(h.beforeCloseBehindHeadLock, room)
}

func (h *serviceSeams) runAfterRoomCloseReserved(room string) {
	runHook(h.afterRoomCloseReserved, room)
}

func (h *serviceSeams) runAfterRoomClosePinned(room string) { runHook(h.afterRoomClosePinned, room) }

func (h *serviceSeams) runAfterRoomClosed(room string) { runHook(h.afterRoomClosed, room) }

func (h *serviceSeams) runBeforeFailedEviction(room string) { runHook(h.beforeFailedEviction, room) }

func (h *serviceSeams) runAfterCommitFailed(room string) { runHook(h.afterCommitFailed, room) }

func (h *serviceSeams) runAwaitingCloseFrames(room string) { runHook(h.awaitingCloseFrames, room) }

func (h *serviceSeams) runBeforeParkedAppend(room string) { runHook(h.beforeParkedAppend, room) }

func (h *serviceSeams) runAwaitingParkedAppends() {
	if h.awaitingParkedAppends != nil {
		h.awaitingParkedAppends()
	}
}

func (h *serviceSeams) runWhileComputing() {
	if h.whileComputing != nil {
		h.whileComputing()
	}
}

func (h *serviceSeams) runSettlementWoke(room string) { runHook(h.settlementWoke, room) }

func (h *serviceSeams) runAdmissionRendered(room string) { runHook(h.admissionRendered, room) }

func (h *serviceSeams) runAfterSocketIssueRead(room string) { runHook(h.afterSocketIssueRead, room) }

func (h *serviceSeams) runAfterLoadDeletesRead(room string) { runHook(h.afterLoadDeletesRead, room) }

func (h *serviceSeams) runAfterLoadRendered(room string) { runHook(h.afterLoadRendered, room) }

func (h *serviceSeams) runAfterLoadDeletesVerified(room string) {
	runHook(h.afterLoadDeletesVerified, room)
}

func (h *serviceSeams) runAfterSocketAdmitted(room string) { runHook(h.afterSocketAdmitted, room) }

func (h *serviceSeams) runBeforeUnloadEndsLoad(room string) { runHook(h.beforeUnloadEndsLoad, room) }

func (h *serviceSeams) runRetireEntered(room string) { runHook(h.retireEntered, room) }

func (h *serviceSeams) runAfterRetireLeft(room string) { runHook(h.afterRetireLeft, room) }

func (h *serviceSeams) runAwaitingRetirement(room string) { runHook(h.awaitingRetirement, room) }

func (h *serviceSeams) runAwaitingRecovery(room string) { runHook(h.awaitingRecovery, room) }

func (h *serviceSeams) runAwaitingLoads(room string) { runHook(h.awaitingLoads, room) }

func (h *serviceSeams) runAwaitingBlockChange(room string) { runHook(h.awaitingBlockChange, room) }

func (h *serviceSeams) runInServiceTransaction(txn *crdt.Transaction) {
	runHook(h.inServiceTransaction, txn)
}

func (h *serviceSeams) runBeforePeerApply(room string) { runHook(h.beforePeerApply, room) }

func (h *serviceSeams) runBeforeBehindCopy(room string) { runHook(h.beforeBehindCopy, room) }

func (h *serviceSeams) runBeforeRowsBehindRead(room string) { runHook(h.beforeRowsBehindRead, room) }

func (h *serviceSeams) runBeforeRowsBehindDecode(room string) {
	runHook(h.beforeRowsBehindDecode, room)
}

func (*serviceSeams) runAfterNew(service *Service) {
	if newServiceHook != nil {
		newServiceHook(service)
	}
}

func (h *serviceSeams) roomsSettledAtStop(rooms []string) []string {
	if h.leaveOwedOnStop {
		return nil
	}
	return rooms
}

func (h *serviceSeams) settlementAtStop(settle func()) func() {
	if h.leaveOwedOnStop {
		return func() {}
	}
	return settle
}

func (h *serviceSeams) runAfterAnchorRefresh(artifactID string, refreshed int) {
	if h.afterAnchorRefresh != nil {
		h.afterAnchorRefresh(artifactID, refreshed)
	}
}

func (h *serviceSeams) runCheckRendering(at string, write *liveWrite) {
	if h.checkRendering != nil {
		h.checkRendering(at, write)
	}
}

func (h *serviceSeams) runCheckKeptTree(fragment *crdt.YXmlFragment, kept keptBlocks, read pmdoc.ValidDocument) {
	if h.checkKeptTree != nil {
		h.checkKeptTree(fragment, kept, read)
	}
}

func (h *serviceSeams) runCheckRenderingAtCommit(write *liveWrite) {
	if !write.finished {
		h.runCheckRendering("commit", write)
	}
}

func (h *serviceSeams) runAfterSettleTreeRead(room string, read *pmdoc.Node) {
	if h.afterSettleTreeRead != nil {
		h.afterSettleTreeRead(room, read)
	}
}

func (h *serviceSeams) runBeforeSettleVersionRender(room string, read *pmdoc.Node, reused bool) {
	if h.beforeSettleVersionRender != nil {
		h.beforeSettleVersionRender(room, read, reused)
	}
}

func (h *serviceSeams) runAfterSettleVersionRead(room string, repaired bool) {
	if repaired {
		runHook(h.afterSettleVersionRead, room)
	}
}

func (h *serviceSeams) runAfterSettleCommitFailed(room string, err error) {
	if err != nil {
		runHook(h.afterSettleCommitFailed, room)
	}
}

func (h *serviceSeams) runAfterCreditUpdate(room string, changed bool) {
	if changed {
		runHook(h.afterCreditUpdate, room)
	}
}

func (h *serviceSeams) runAfterLiveCommit(rooms []string, err error) {
	if err != nil {
		return
	}
	for _, room := range rooms {
		runHook(h.afterLiveCommit, room)
	}
}

func (h *serviceSeams) runBeforeRefusedAppendClose(room string, refusal uint32) {
	if refusal != appendCloseAccess {
		runHook(h.beforeRefusedAppendClose, room)
	}
}

func (h *serviceSeams) runAfterSocketPreload(room string, loaded *guardedLoadResult) {
	if h.afterSocketPreload != nil {
		result := loaded.loadResult()
		h.afterSocketPreload(room, &result)
	}
}

func (h *serviceSeams) runAfterRetireReserved(room string, reserved *roomState) {
	if reserved != nil {
		runHook(h.afterRetireReserved, room)
	}
}

func (h *serviceSeams) runBootstrapping(room string, state []byte) {
	if h.bootstrapping != nil {
		h.bootstrapping(room, state)
	}
}

func (h *serviceSeams) runPageCheckJudged(item crdt.InsertedItem) {
	if h != nil {
		runHook(h.pageCheckJudged, item)
	}
}

func (h *serviceSeams) runAfterGuardedRefusal(room string, won []crdt.ID, err error) {
	if h.afterGuardedRefusal != nil {
		h.afterGuardedRefusal(room, won, err)
	}
}

// SettleNow arms the settlement of artifactID with no delay.
func (s *Service) SettleNow(artifactID string) {
	if s.stopping.Load() || s.shuttingDown(artifactID) {
		return
	}
	state := s.lockState(artifactID)
	defer s.unlockState(artifactID, state)
	s.scheduleSettleAfterLocked(artifactID, state, 0)
}

func (s *Service) ReconcileReferenceExcerpts(ctx context.Context) (documents int, full bool, err error) {
	documents, full, _, _, err = s.reconcileReferenceExcerpts(ctx, referenceExcerptSchedule.retryBase)
	return documents, full, err
}

func (s *Service) ReconcileRefsForms(ctx context.Context, queue refs.OwedQueue, after refs.Owed, liveAhead formsLiveAhead) (RefsFormsTick, error) {
	tick, _, err := s.reconcileRefsForms(ctx, queue, after, liveAhead, 0, clock.Real())
	return tick, err
}
