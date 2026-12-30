package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

// rcEarlierNotice counts every end notice as one that lies after each fence.
func rcEarlierNotice(in *rolelease.RecoveryInput) {
	in.Lanes.Candidates = cloneLanes(in.Lanes.Candidates)
	eachOccurrence(in.Lanes.Candidates, func(o *rolelease.ImportedOccurrence) {
		if o.Left == rolelease.ImportEnded {
			o.EndSequence = in.Lanes.Boundary.Sequence + 1000
		}
	})
}

// rcTwoAttempts keeps a message twice. The old path ends the first attempt before or after stage takes its
// fence, and the later attempt leaves the lanes with no end.
func rcTwoAttempts(ctx context.Context, w *rcWorld, after bool, first rolelease.MailboxCopy, stage func() error) error {
	later, err := w.keep(ctx, rcFormerLane, rolelease.OccurrenceTakeover, "key-a", "a")
	if err != nil {
		return err
	}
	end := func() error { return w.endOld(ctx, first.Sequence) }
	if after {
		return errors.Join(stage(), end(), w.old.Delete(later.Sequence))
	}
	return errors.Join(end(), stage(), w.old.Delete(later.Sequence))
}

func rcOnlyBeforeTheFence(ctx context.Context, w *rcWorld, after bool) error {
	want := 1
	if after {
		want = 0
	}
	n, err := w.deliveries(ctx, "a")
	return errors.Join(err, s2Expect(n == want && w.noticeCount("key-a") == 0, "with the first attempt ended after the fence %t the message is delivered %d times and its sender told %d times more, want %d and none", after, n, w.noticeCount("key-a"), want))
}

func rcEachEnd(run func(after bool) error) error {
	return errors.Join(run(false), run(true))
}

func rcHalfEndedOwnStage(impl rcImpl) error {
	return rcEachEnd(func(after bool) error {
		return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			first, err := w.acceptUnleased(ctx, "a")
			if err != nil {
				return err
			}
			stage := func() error {
				if err := w.moved(ctx, rcMover); err != nil {
					return err
				}
				w.leases.Recreate()
				w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverLease }
				if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the recovery before its commit answers %v", err)
				}
				return nil
			}
			return errors.Join(rcTwoAttempts(ctx, w, after, first, stage), w.recover(ctx, true), w.finish(ctx), rcOnlyBeforeTheFence(ctx, w, after))
		})
	})
}

func rcHalfEndedImport(impl rcImpl) error {
	return rcEachEnd(func(after bool) error {
		return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			sent, err := rcOldSends(ctx, w, "a")
			if err != nil {
				return err
			}
			stage := func() error { return errors.Join(w.abortedMove(ctx, "a"), w.moved(ctx, rcMover)) }
			return errors.Join(rcTwoAttempts(ctx, w, after, sent[0], stage), w.recover(ctx, true), w.finish(ctx), rcOnlyBeforeTheFence(ctx, w, after))
		})
	})
}

// rcCopyAloneOfAGoneAttempt is a helper that stopped before it wrote the record and the group.
func rcCopyAloneOfAGoneAttempt(impl rcImpl) error {
	return rcEachEnd(func(after bool) error {
		return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			sent, err := rcOldSends(ctx, w, "a")
			if err != nil {
				return err
			}
			w.lossless = time.Time{}
			stage := func() error {
				err := w.abortedMove(ctx, "a")
				w.leases.Recreate()
				return err
			}
			if err := errors.Join(rcTwoAttempts(ctx, w, after, sent[0], stage), w.recover(ctx, true), w.unleased()); err != nil {
				return err
			}
			want := 1
			if after {
				want = 0
			}
			synctest.Sleep(time.Until(sent[0].StoredAt.Add(rolelease.CopyWindow - time.Second)))
			early := errors.Join(w.lose(ctx), s2Expect(w.noticeCount("key-a") == 0 && len(w.eventCopies("a")) == 1, "before its deadline the copy has %d notices and %d copies, want none and one", w.noticeCount("key-a"), len(w.eventCopies("a"))))
			synctest.Sleep(time.Second)
			if err := errors.Join(early, w.lose(ctx), w.lose(ctx)); err != nil {
				return err
			}
			notice, body, _ := w.noticeOf("key-a")
			return s2Expect(w.noticeCount("key-a") == want && (after || s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeLost) && body["read_state"] == string(rolelease.ReadUnknown)),
				"with the first attempt ended after the fence %t the sender has %d notices, the first %q with read_state %q, want %d lost of an unknown one", after, w.noticeCount("key-a"), s2Header(notice, s2ReasonHeader), body["read_state"], want)
		})
	})
}

func TestAStagedCopyIsJudgedByItsFenceAlone(t *testing.T) {
	earlier := rcInputWith(rcEarlierNotice)
	recRunRows(t, rcReal(), []recRow[rcImpl]{
		{"own-stage-whose-later-attempt-is-gone", rcHalfEndedOwnStage},
		{"lost-import-whose-later-attempt-is-gone", rcHalfEndedImport},
		{"copy-alone-whose-later-attempt-is-gone", rcCopyAloneOfAGoneAttempt},
	}, []recFault[rcImpl]{
		{"count-an-earlier-attempts-notice", "own-stage-whose-later-attempt-is-gone", earlier},
		{"count-an-earlier-attempts-notice", "lost-import-whose-later-attempt-is-gone", earlier},
		{"count-an-earlier-attempts-notice", "copy-alone-whose-later-attempt-is-gone", earlier},
	})
}
