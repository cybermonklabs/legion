package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
)

func rcOneAttempt(in *rolelease.RecoveryInput) {
	if len(in.Lanes.Candidates) != 0 && !rcStands(in.Lanes, "a") {
		in.Keys.Entries = oneAttempt(in.Keys.Entries)
	}
}

func rcNoOlderGroups(in *rolelease.RecoveryInput) {
	in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
		info, err := rolelease.ParseKey(e.Key)
		return err == nil && info.Kind == rolelease.KindImportGroup && info.Generation < in.Basis.Generation
	})
}

func (w *rcWorld) halfEnd(ctx context.Context, first, later rolelease.MailboxCopy) error {
	return errors.Join(w.endOld(ctx, first.Sequence), w.old.Delete(later.Sequence))
}

func rcHalfEndedOwnStage(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.acceptUnleased(ctx, "a")
		if err != nil {
			return err
		}
		later, err := w.keep(ctx, rcFormerLane, rolelease.OccurrenceTakeover, "key-a", "a")
		if err := errors.Join(err, w.moved(ctx, rcMover)); err != nil {
			return err
		}
		w.leases.Recreate()
		w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverLease }
		if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the recovery before its commit answers %v", err)
		}
		if err := errors.Join(w.halfEnd(ctx, first, later), w.recover(ctx, true)); err != nil {
			return err
		}
		return errors.Join(w.finish(ctx), rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"))
	})
}

func rcHalfEndedImport(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "a")
		if err != nil {
			return err
		}
		later, err := w.keep(ctx, rcFormerLane, rolelease.OccurrenceTakeover, "key-a", "a")
		if err := errors.Join(err, w.abortedMove(ctx, "a"), w.moved(ctx, rcMover)); err != nil {
			return err
		}
		if err := errors.Join(w.halfEnd(ctx, sent[0], later), w.recover(ctx, true)); err != nil {
			return err
		}
		return errors.Join(w.finish(ctx), rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"))
	})
}

func TestARecoveryKeepsAMessageUntilEveryAttemptHasItsEnd(t *testing.T) {
	recRunRows(t, rcReal(), []recRow[rcImpl]{
		{"own-stage-whose-later-attempt-is-gone", rcHalfEndedOwnStage},
		{"lost-import-whose-later-attempt-is-gone", rcHalfEndedImport},
	}, []recFault[rcImpl]{
		{"one-end-is-enough", "own-stage-whose-later-attempt-is-gone", rcInputWith(rcOneAttempt)},
		{"one-end-is-enough", "lost-import-whose-later-attempt-is-gone", rcInputWith(rcOneAttempt)},
		{"leave-out-the-groups-of-older-generations", "lost-import-whose-later-attempt-is-gone", rcInputWith(rcNoOlderGroups)},
	})
}
