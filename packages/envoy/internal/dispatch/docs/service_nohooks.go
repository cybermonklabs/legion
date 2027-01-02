//go:build !testhooks

package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

func (TestHooks) state() *testHooks { return nil }

type faultDeps struct{}

func (faultDeps) roomFaults(TestHooks) *roombus.Faults { return nil }

func (*Service) parkCompactions(*PgVersioned) {}

type quiesceState struct{}

func (*quiesceState) active() bool { return false }

type serviceSeams struct{}

func (*serviceSeams) excerptHooks() duty.WokenHooks { return duty.WokenHooks{} }

func (*serviceSeams) runBeforeSettleStart(string) {}

func (*serviceSeams) runAfterSettleLock(string) {}

func (*serviceSeams) runAfterSettleVersionWrite(_ string, err error) error { return err }

func (*serviceSeams) runAfterEditNoticeIDs([]string) {}

func (*serviceSeams) runAfterEditNoticeRead(string) {}

func (*serviceSeams) runAfterSettleWarm(string) {}

func (*serviceSeams) runAfterReadWarm(string) {}

func (*serviceSeams) runAfterMarkMiss(string) {}

func (*serviceSeams) runAfterCaptureAuthorsTake(string) {}

func (*serviceSeams) runAfterForkAuthorsTake(string) {}

func (*serviceSeams) runBeforeCaptureMeasure(string) {}

func (*serviceSeams) runAfterCaptureFork(string) {}

func (*serviceSeams) runAfterForkRead(string) {}

func (*serviceSeams) runBeforePublish(*liveWrite) {}

func (*serviceSeams) runAfterSettleAuthorsTake(string) {}

func (*serviceSeams) runAfterSettleRead(string) {}

func (*serviceSeams) runAfterSettleReconcile(string) {}

func (*serviceSeams) runAfterSettleItemsCounted() {}

func (*serviceSeams) runAfterExcerptRead(string) {}

func (*serviceSeams) runAfterExcerptLock(string) {}

func (*serviceSeams) runBeforeIndexCheck(string) {}

func (*serviceSeams) runAfterLiveChange() {}

func (*serviceSeams) runAfterDocumentRead(string) {}

func (*serviceSeams) runBeforeSettleCommit(string) {}

func (*serviceSeams) runAfterSettleStamp(string) {}

func (*serviceSeams) runBeforeObserveUpdate(string) {}

func (*serviceSeams) runBeforeFlushMeasure(string) {}

func (*serviceSeams) runAfterPublishRefused(string) {}

func (*serviceSeams) runAfterStateLookup(string) {}

func (*serviceSeams) runBeforeCloseBehindHeadLock(string) {}

func (*serviceSeams) runAfterRoomCloseReserved(string) {}

func (*serviceSeams) runAfterRoomClosePinned(string) {}

func (*serviceSeams) runAfterRoomClosed(string) {}

func (*serviceSeams) runBeforeFailedEviction(string) {}

func (*serviceSeams) runAfterCommitFailed(string) {}

func (*serviceSeams) runAwaitingCloseFrames(string) {}

func (*serviceSeams) runBeforeParkedAppend(string) {}

func (*serviceSeams) runAwaitingParkedAppends() {}

func (*serviceSeams) runWhileComputing() {}

func (*serviceSeams) runSettlementWoke(string) {}

func (*serviceSeams) runAdmissionRendered(string) {}

func (*serviceSeams) runAfterSocketIssueRead(string) {}

func (*serviceSeams) runAfterLoadDeletesRead(string) {}

func (*serviceSeams) runAfterLoadRendered(string) {}

func (*serviceSeams) runAfterLoadDeletesVerified(string) {}

func (*serviceSeams) runAfterSocketAdmitted(string) {}

func (*serviceSeams) runBeforeUnloadEndsLoad(string) {}

func (*serviceSeams) runRetireEntered(string) {}

func (*serviceSeams) runAfterRetireLeft(string) {}

func (*serviceSeams) runAwaitingRetirement(string) {}

func (*serviceSeams) runAwaitingRecovery(string) {}

func (*serviceSeams) runAwaitingLoads(string) {}

func (*serviceSeams) runAwaitingBlockChange(string) {}

func (*serviceSeams) runInServiceTransaction(*crdt.Transaction) {}

func (*serviceSeams) runBeforePeerApply(string) {}

func (*serviceSeams) runBeforeBehindCopy(string) {}

func (*serviceSeams) runBeforeRowsBehindRead(string) {}

func (*serviceSeams) runBeforeRowsBehindDecode(string) {}

func (*serviceSeams) runAfterNew(*Service) {}

func (*serviceSeams) roomsSettledAtStop(rooms []string) []string { return rooms }

func (*serviceSeams) settlementAtStop(settle func()) func() { return settle }

func (*serviceSeams) runAfterAnchorRefresh(string, int) {}

func (*serviceSeams) runCheckRendering(string, *liveWrite) {}

func (*serviceSeams) runCheckKeptTree(*crdt.YXmlFragment, keptBlocks, pmdoc.ValidDocument) {}

func (*serviceSeams) runCheckRenderingAtCommit(*liveWrite) {}

func (*serviceSeams) runAfterSettleTreeRead(string, *pmdoc.Node) {}

func (*serviceSeams) runBeforeSettleVersionRender(string, *pmdoc.Node, bool) {}

func (*serviceSeams) runAfterSettleVersionRead(string, bool) {}

func (*serviceSeams) runAfterSettleCommitFailed(string, error) {}

func (*serviceSeams) runAfterCreditUpdate(string, bool) {}

func (*serviceSeams) runAfterLiveCommit([]string, error) {}

func (*serviceSeams) runBeforeRefusedAppendClose(string, uint32) {}

func (*serviceSeams) runAfterSocketPreload(string, *guardedLoadResult) {}

func (*serviceSeams) runAfterRetireReserved(string, *roomState) {}

func (*serviceSeams) runBootstrapping(string, []byte) {}

func (*serviceSeams) runPageCheckJudged(crdt.InsertedItem) {}

func (*serviceSeams) runAfterGuardedRefusal(string, []crdt.ID, error) {}
