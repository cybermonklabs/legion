package roleepoch_test

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const lrFenceSubject = "notifications.envoy.kept.fence." + lrRole

var lrOldPathActions = []rolelease.RecoveryAction{
	rolelease.RecoverGuard, rolelease.RecoverFence, rolelease.RecoverUnleased, rolelease.RecoverCoverage, rolelease.RecoverSequence, rolelease.RecoverMark, rolelease.RecoverImportCompletion,
}

func (w *lrWorld) withEmptyOldPath(in rolelease.RecoveryInput) (rolelease.RecoveryInput, error) {
	info, err := w.notes.Info(w.ctx)
	if err != nil {
		return in, err
	}
	fences, err := w.notes.Copies(w.ctx, lrFenceSubject, 0, lrMaxCopies)
	if err != nil {
		return in, err
	}
	in.Read, in.Activation, in.Now = true, fmt.Sprintf("%032x", 0xac0000+in.Basis.Generation), w.now()
	in.Fence = rolelease.FenceLog{Read: true, Role: lrRole, Subject: lrFenceSubject, StreamID: info.StreamID}
	for _, c := range fences {
		turn, err := rolelease.DecodeRoleTurn(c.Body)
		if err != nil {
			return in, err
		}
		in.Fence.Messages = append(in.Fence.Messages, rolelease.StoredTurn{RoleTurn: turn, Sequence: c.Sequence, StoredAt: c.StoredAt})
	}
	in.Lanes = rolelease.RecoveryLanes{
		Scan: rolelease.MoveScan{Complete: true, CapturedAt: w.now()}, ScanID: fmt.Sprintf("%032x", 0x5ca0000+info.LastSequence), Pin: in.Pin, First: info.LastSequence + 1,
		Boundary: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, LegacyBase: rolelease.LegacyBase{Revision: 1, Absent: true},
	}
	return in, nil
}

func (w *lrWorld) recoveryStream(action rolelease.RecoveryAction) *leasetest.Mailbox {
	if slices.Contains([]rolelease.RecoveryAction{rolelease.RecoverFence, rolelease.RecoverMark}, action) {
		return w.notes
	}
	return w.mailbox
}
