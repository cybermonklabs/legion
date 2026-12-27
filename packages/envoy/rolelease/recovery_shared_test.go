package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func rcClaimedOwnCopy(impl rcImpl) error {
	var errs []error
	for _, deleted := range []bool{false, true} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			original, err := w.acceptUnleased(ctx, "a")
			if err != nil {
				return err
			}
			if err := w.moved(ctx, rcMover); err != nil {
				return err
			}
			w.leases.Recreate()
			w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverLease }
			if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the recovery before its commit answers %v", err)
			}
			if err := w.endOld(ctx, original.Sequence); err != nil {
				return err
			}
			var claimed *rolelease.StoredCopy
			w.crash = func(step rolelease.RecoveryStep) bool {
				claimed = step.Delete
				return claimed != nil
			}
			if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the recovery that claims its own copy answers %v", err)
			}
			w.leases.Recreate()
			if deleted {
				if err := w.mailbox.Delete(claimed.Sequence); err != nil {
					return err
				}
			}
			if _, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "key-a", "a"); err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			if !deleted {
				if err := w.mailbox.Delete(claimed.Sequence); err != nil {
					return err
				}
			}
			return w.deliveredOnce(ctx, "after the second loss")
		}); err != nil {
			errs = append(errs, fmt.Errorf("its own copy deleted before the second recovery %t: %w", deleted, err))
		}
	}
	return errors.Join(errs...)
}

func rcSharedGuard(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := w.acceptUnleased(ctx, "a"); err != nil {
			return err
		}
		if err := w.moved(ctx, rcMover); err != nil {
			return err
		}
		w.leases.Recreate()
		h, err := w.startMove(ctx, true)
		if err != nil {
			return err
		}
		late, err := w.second()
		if err != nil {
			return err
		}
		if err := errors.Join(w.drive(ctx, w.rc.decide, rolelease.RecoverGuard), late.drive(ctx, late.rc.decide, rolelease.RecoverGuard)); err != nil {
			return err
		}
		if err := errors.Join(late.runDecided(ctx), w.runDecided(ctx)); err != nil {
			return err
		}
		guard := w.importActivation()
		if err := late.drive(ctx, late.rc.decide, rolelease.RecoverImport); err != nil {
			return err
		}
		if err := errors.Join(late.runDecided(ctx), w.finishMove(ctx, h)); err != nil {
			return err
		}
		log, err := w.fenceLog(ctx)
		mark := log.Last().Message
		return errors.Join(err, rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"),
			s2Expect(guard != "" && mark != nil && mark.ActivationID == guard, "two helpers that both drew a guard left the mark %+v, want one of the stored guard %s", mark, guard))
	})
}

func rcUnreadEvidence(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "a")
		if err != nil {
			return err
		}
		if err := errors.Join(w.abortedMove(ctx, "a"), w.moved(ctx, rcMover), w.old.Delete(sent[0].Sequence)); err != nil {
			return err
		}
		w.unread = true
		w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverFence }
		if err := w.recover(ctx, false); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the recovery behind its guard answers %v", err)
		}
		w.unread = false
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		return errors.Join(rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"),
			s2Expect(!w.basis.Lossy, "the later helper read the evidence and still counts a possible loss"),
			s2Expect(w.recovered() && !w.lease().Active.Recovered.Kept, "the later helper's evidence replaced the stored result: the lease is %+v", w.lease()))
	})
}

func (w *rcWorld) roleInput(ctx context.Context, role string, lanes rolelease.RecoveryLanes) (rolelease.RecoveryInput, error) {
	in, err := w.input(ctx)
	if err != nil {
		return in, err
	}
	key, err := rolelease.LeaseKey(w.gen, role)
	if err != nil {
		return in, err
	}
	in.Role, in.Lanes, in.Lease = role, lanes, rolelease.LeaseRead{Key: key, Absent: true}
	if entry, held := w.leases.Peek(key); held && !entry.Deleted {
		in.Lease = rolelease.LeaseRead{Key: key, Found: true, Entry: entry}
	}
	if in.Keys, err = w.leases.List(ctx, rolelease.RecoveryFilters(w.gen, role)...); err != nil {
		return in, err
	}
	in.Keys.Entries = slices.DeleteFunc(in.Keys.Entries, func(e rolelease.Entry) bool { return e.Deleted })
	in.Fence, err = w.roleFence(ctx, role)
	return in, err
}

type rcPass struct {
	w     *rcWorld
	lanes map[string]rolelease.RecoveryLanes
	ready int
}

func (p *rcPass) step(ctx context.Context, roles []string) error {
	if p.ready == len(roles) {
		return nil
	}
	role, pins := roles[p.ready], p.w.pins
	in, err := p.w.roleInput(ctx, role, p.lanes[role])
	if err != nil {
		return err
	}
	step, err := p.w.rc.decide(in)
	switch {
	case errors.Is(err, rolelease.ErrPinLost):
		err = p.w.takePin()
	case err != nil:
	case step.Action == rolelease.RecoverReady:
		p.ready++
	case step.Action == rolelease.RecoverLanes:
		var lanes rolelease.RecoveryLanes
		lanes, err = p.w.scanOld(ctx)
		lanes.Candidates = nil
		p.lanes[role] = lanes
	case step.Write != nil:
		if err = p.w.applyStep(ctx, step.Write); p.w.pins == pins {
			p.w.steps = append(p.w.steps, step)
		}
	case step.Publish != nil:
		err = p.w.publishStep(ctx, step)
	default:
		err = fmt.Errorf("the recovery of %s, which has no lease, decides %s", role, step.Action)
	}
	if p.w.pins != pins {
		p.lanes, p.ready = map[string]rolelease.RecoveryLanes{}, 0
	}
	return err
}

func (w *rcWorld) guards(ctx context.Context) (int, error) {
	listing, err := w.leases.List(ctx, fmt.Sprintf("lease.%d.>", w.gen))
	n := 0
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		lease, err := rolelease.DecodeLease(e.Key, e.Value)
		if err != nil {
			return n, err
		}
		if lease.Activating != nil {
			n++
		}
	}
	return n, err
}

func rcTwoHelpersUnleased(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		roles := []string{recRole, rcOtherRole, "INFRA.planner"}
		h, err := w.startMove(ctx, true)
		if err != nil {
			return err
		}
		late, err := w.second()
		if err != nil {
			return err
		}
		first, second := &rcPass{w: w, lanes: map[string]rolelease.RecoveryLanes{}}, &rcPass{w: late, lanes: map[string]rolelease.RecoveryLanes{}}
		if err := first.step(ctx, roles); err != nil {
			return err
		}
		_, undecided := h.completeAt(ctx, w.pin)
		for turn := 0; turn < 100 && first.ready < len(roles); turn++ {
			if err := errors.Join(second.step(ctx, roles), first.step(ctx, roles)); err != nil {
				return err
			}
		}
		guards := len(w.actions(rolelease.RecoverGuard)) + len(late.actions(rolelease.RecoverGuard))
		decisions := len(w.actions(rolelease.RecoverUnleased)) + len(late.actions(rolelease.RecoverUnleased))
		if first.ready < len(roles) || guards != len(roles) || decisions != len(roles) {
			return fmt.Errorf("two helpers in turns found %d of %d roles with no lease ready, with %d guards and %d decisions; want each role guarded and decided once", first.ready, len(roles), guards, decisions)
		}
		_, incomplete := h.finishAt(ctx, w.pin)
		pin, err := h.completeAt(ctx, w.pin)
		if err != nil {
			return err
		}
		standing, err := w.guards(ctx)
		if err != nil {
			return err
		}
		_, guarded := h.stampAt(ctx, pin, rolelease.NewNonce())
		if pin, err = h.finishAt(ctx, pin); err != nil {
			return err
		}
		left, err := w.guards(ctx)
		if err != nil {
			return err
		}
		stamp, err := h.stampAt(ctx, pin, rolelease.NewNonce())
		if err != nil {
			return err
		}
		served := h.serve(ctx, stamp)
		_, turn := w.takeTurn(ctx)
		return errors.Join(served, turn, w.unleased(),
			s2Expect(errors.Is(undecided, rolelease.ErrIncompleteEvidence), "a generation with an undecided guard is completed with %v, want ErrIncompleteEvidence", undecided),
			s2Expect(errors.Is(incomplete, rolelease.ErrIncompleteEvidence), "the guards of a generation with no complete key are ended with %v, want ErrIncompleteEvidence", incomplete),
			s2Expect(errors.Is(guarded, rolelease.ErrIncompleteEvidence), "a serving stamp beside a guard answers %v, want ErrIncompleteEvidence", guarded),
			s2Expect(standing == len(roles) && left == 0, "behind the complete key %d guards stood, and %d at the serving stamp; want %d and none", standing, left, len(roles)))
	})
}

func rcCrashBehindComplete(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		h, err := w.startMove(ctx, true)
		if err != nil {
			return err
		}
		if err := w.drive(ctx, w.rc.decide, rolelease.RecoverReady); err != nil {
			return err
		}
		roles := make([]string, rolelease.MaxBatchOps+200)
		for n := range roles {
			roles[n] = fmt.Sprintf("INFRA.r%04d", n)
			decided := w.lease()
			decided.Role = roles[n]
			key, err := decided.Key()
			if err != nil {
				return err
			}
			value, err := rolelease.EncodeLease(decided)
			if err != nil {
				return err
			}
			w.leases.Put(key, value)
		}
		pin, err := h.completeAt(ctx, w.pin)
		if err != nil {
			return err
		}
		batches := 0
		h.before = func(*rolelease.Batch) error {
			if batches++; batches > 1 {
				return errS3Crash
			}
			return nil
		}
		if _, err := h.finishAt(ctx, pin); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the helper that stops between two batches of guards answers %v", err)
		}
		left, err := w.guards(ctx)
		if err != nil {
			return err
		}
		w.steps = nil
		next, err := w.startMove(ctx, true)
		if err != nil {
			return err
		}
		for _, role := range []string{roles[0], roles[len(roles)-1]} {
			in, err := w.roleInput(ctx, role, rolelease.RecoveryLanes{})
			if err != nil {
				return err
			}
			if step, err := w.rc.decide(in); err != nil || step.Action != rolelease.RecoverReady {
				return fmt.Errorf("behind the complete key the next helper decides %s for %s, %v; want it ready", step.Action, role, err)
			}
		}
		if err := w.finishMove(ctx, next); err != nil {
			return err
		}
		after, err := w.guards(ctx)
		return errors.Join(err, w.unleased(),
			s2Expect(left == len(roles)+1-(rolelease.MaxBatchOps-1) && after == 0, "the crash left %d of %d guards and the next helper %d, want one batch ended and then none", left, len(roles)+1, after),
			s2Expect(len(w.actions(rolelease.RecoverGuard)) == 0, "the next helper guarded the role again"))
	})
}

func rcEndedOwnStage(impl rcImpl) error {
	var errs []error
	for _, staged := range []bool{false, true} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			original, err := w.acceptUnleased(ctx, "a")
			if err != nil {
				return err
			}
			if err := w.moved(ctx, rcMover); err != nil {
				return err
			}
			w.leases.Recreate()
			w.crash = func(step rolelease.RecoveryStep) bool {
				return step.Action == map[bool]rolelease.RecoveryAction{false: rolelease.RecoverImport, true: rolelease.RecoverLease}[staged]
			}
			if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the recovery before its commit answers %v", err)
			}
			if err := errors.Join(w.endOld(ctx, original.Sequence), w.recover(ctx, true), w.finish(ctx)); err != nil {
				return err
			}
			n, err := w.deliveries(ctx, "a")
			return errors.Join(err, rcCommitted(ctx, w, 1),
				s2Expect(n == 0 && len(w.eventCopies("a")) == 0 && w.noticeCount("key-a") == 0,
					"a message that the old path ended is delivered %d times from %d copies with %d more notices, want none of them", n, len(w.eventCopies("a")), w.noticeCount("key-a")))
		}); err != nil {
			errs = append(errs, fmt.Errorf("its copy has a record %t: %w", staged, err))
		}
	}
	return errors.Join(errs...)
}

func rcUnchangedStreams(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		restored := w.basis
		w.still = true
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(!restored.Lossy, "the recovery of the mailbox alone counts as one that can have lost records"),
			s2Expect(w.basis.StreamID == restored.StreamID && w.basis.Lossy, "a recovery with both streams as the last move left them and the older recovery record beside them counts as a possible loss: %t, want true", w.basis.Lossy))
	})
}

func rcReplacedMailbox(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		h, err := w.startMove(ctx, false)
		if err != nil {
			return err
		}
		began, moving := w.basis, w.gen
		w.onReady = func() error {
			entry, _ := w.leases.Peek(rolelease.StampKey)
			for _, c := range []struct {
				name   string
				change func(b *rolelease.RecoveryBasis)
				want   error
			}{
				{"with no bucket identity", func(b *rolelease.RecoveryBasis) { b.LeaseStreamID = "" }, rolelease.ErrIncompleteEvidence},
				{"with a malformed one", func(b *rolelease.RecoveryBasis) { b.LeaseStreamID = "00" }, rolelease.ErrIncompleteEvidence},
				{"with no mailbox identity", func(b *rolelease.RecoveryBasis) { b.StreamID = "" }, rolelease.ErrIncompleteEvidence},
				{"of the generation before it", func(b *rolelease.RecoveryBasis) { b.Generation-- }, rolelease.ErrRecoveryOver},
				{"over another bucket", func(b *rolelease.RecoveryBasis) { b.LeaseStreamID = rcNewStream }, rolelease.ErrStreamReplaced},
				{"over another mailbox", func(b *rolelease.RecoveryBasis) { b.StreamID = rcNewStream }, rolelease.ErrStreamReplaced},
			} {
				basis := began
				c.change(&basis)
				if _, err := rolelease.PinRecovery(basis, rolelease.KeyRead{Entry: entry, Found: true}); !errors.Is(err, c.want) {
					return fmt.Errorf("a recovery takes the pin on a basis %s with %v; want %v", c.name, err, c.want)
				}
			}
			w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
			return nil
		}
		if err := w.finishMove(ctx, h); err != nil {
			return err
		}
		key, _ := rolelease.CompleteKey(moving)
		entry, _ := w.leases.Peek(key)
		kept, err := rolelease.DecodeComplete(key, entry.Value)
		if err != nil {
			return err
		}
		return s2Expect(kept.MailboxStreamID == began.StreamID, "the completed generation keeps the mailbox identity %s, want %s, which its recovery began with", kept.MailboxStreamID, began.StreamID)
	})
}

func rcSharedRows() []recRow[rcImpl] {
	return []recRow[rcImpl]{
		{"unchanged-streams-after-a-restored-mailbox", rcUnchangedStreams},
		{"mailbox-replaced-while-moving", rcReplacedMailbox},
		{"own-stage-whose-original-the-old-path-ended", rcEndedOwnStage},
		{"second-loss-beside-its-own-claimed-copy", rcClaimedOwnCopy},
		{"two-helpers-and-one-guard", rcSharedGuard},
		{"helper-that-read-no-evidence", rcUnreadEvidence},
		{"two-helpers-over-roles-with-no-lease", rcTwoHelpersUnleased},
		{"crash-behind-the-complete-key", rcCrashBehindComplete},
	}
}

func rcOneGuardID() rcImpl {
	return rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverGuard {
			return step, nil
		}
		var err error
		step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) { l.Activating.ActivationID = in.Activation })
		return step, err
	})
}

func rcSharedFaults() []recFault[rcImpl] {
	return []recFault[rcImpl]{
		{"count-the-record-alone-as-proof", "unchanged-streams-after-a-restored-mailbox", rcReal().with(func(i *rcImpl) {
			i.capture = func(copy rolelease.GenerationCopy, info rolelease.MailboxInfo, e rolelease.RecoveryEvidence, start time.Time) (rolelease.RecoveryBasis, error) {
				if complete, err := rolelease.DecodeComplete(e.Complete.Entry.Key, e.Complete.Entry.Value); err == nil {
					complete.MailboxStreamID = recOtherStream
					if e.Complete.Entry.Value, err = rolelease.EncodeComplete(complete); err != nil {
						return rolelease.RecoveryBasis{}, err
					}
				}
				return rolelease.CaptureRecovery(copy, info, e, start)
			}
		})},
		{"read-the-mailboxs-identity-again-at-the-end", "mailbox-replaced-while-moving", rcReal().with(func(i *rcImpl) {
			i.complete = func(h *helper, ctx context.Context, pin rolelease.RecoveryPin) (rolelease.RecoveryPin, error) {
				h.before = func(batch *rolelease.Batch) error {
					complete, err := rolelease.DecodeComplete(batch.Ops[0].Key, batch.Ops[0].Value)
					if err != nil {
						return err
					}
					complete.MailboxStreamID = rcNewStream
					batch.Ops[0].Value, err = rolelease.EncodeComplete(complete)
					return err
				}
				defer func() { h.before = nil }()
				return h.completeAt(ctx, pin)
			}
		})},
		{"commit-an-own-stage-after-its-end-notice", "own-stage-whose-original-the-old-path-ended", rcInputWith(func(in *rolelease.RecoveryInput) { in.Lanes.Candidates = nil })},
		{"keep-one-id-over-every-loss", "second-loss-beside-its-own-claimed-copy", rcOneGuardID()},
		{"import-under-an-id-of-its-own", "two-helpers-and-one-guard", rcInputWith(func(in *rolelease.RecoveryInput) {
			rcChangeLease(in, func(l *rolelease.Lease) {
				if l.Activating != nil {
					l.Activating.ActivationID = rolelease.NewNonce()
				}
			})
		})},
		{"take-the-later-evidence-over-the-stored-result", "helper-that-read-no-evidence", rcInputWith(func(in *rolelease.RecoveryInput) {
			rcChangeLease(in, func(l *rolelease.Lease) {
				if l.Activating != nil {
					l.Activating.Recovery.Kept = true
				}
				if l.Active != nil && l.Active.PendingImport != nil && l.Active.PendingImport.Recovery != nil {
					l.Active.PendingImport.Recovery.Kept = true
				}
			})
		})},
		{"end-the-guard-at-the-decision", "two-helpers-over-roles-with-no-lease", rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action == rolelease.RecoverUnleased {
				batch := *step.Write
				batch.Ops = slices.Clone(batch.Ops)
				batch.Ops[0] = rolelease.DeleteOp(batch.Ops[0].Key, batch.Ops[0].Revision)
				step.Write = &batch
			}
			return step, nil
		})},
		{"leave-the-guards-out-of-the-moves-listing", "two-helpers-over-roles-with-no-lease", rcReal().with(func(i *rcImpl) {
			i.listed = func(l *rolelease.Listing) {
				l.Entries = slices.DeleteFunc(l.Entries, func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "lease.") })
			}
		})},
		{"end-the-guards-before-the-complete-key", "two-helpers-over-roles-with-no-lease", rcReal().with(func(i *rcImpl) {
			i.listed = func(l *rolelease.Listing) {
				in := rolelease.RecoveryInput{Keys: *l, Basis: rolelease.RecoveryBasis{LeaseStreamID: rcLossyStream(s3Gen + 1)}}
				if rcAddComplete(&in, s3Gen+1) {
					*l = in.Keys
				}
			}
		})},
		{"guard-a-role-again-behind-the-complete-key", "crash-behind-the-complete-key", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				info, err := rolelease.ParseKey(e.Key)
				return err == nil && info.Kind == rolelease.KindComplete && info.Generation == in.Basis.Generation
			})
		})},
	}
}

func TestHelpersOfOneRecoveryShareWhatItStored(t *testing.T) {
	recRunRows(t, rcReal(), rcSharedRows(), rcSharedFaults())
}

type lossEvidence func(copy rolelease.GenerationCopy, info rolelease.MailboxInfo, evidence rolelease.RecoveryEvidence, start time.Time) (rolelease.RecoveryBasis, error)

func TestARecoveryProvesWhatItsCauseKept(t *testing.T) {
	const generation = 7
	complete := func(of uint64, mailbox string) rolelease.KeyRead {
		key, _ := rolelease.CompleteKey(of)
		value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: of, From: of - 1, StreamID: leaseStream, MailboxStreamID: mailbox})
		if err != nil {
			t.Fatal(err)
		}
		return rolelease.KeyRead{Found: true, Entry: rolelease.Entry{Key: key, Value: value, Revision: 9}}
	}
	info := rolelease.MailboxInfo{StreamID: s3MailboxStream, LastSequence: 4}
	row := func(name string, lossy bool, change func(copy *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence)) recRow[lossEvidence] {
		return recRow[lossEvidence]{name, func(capture lossEvidence) error {
			copy := rcMovingCopy(generation)
			e := rolelease.RecoveryEvidence{Complete: complete(generation-1, recOtherStream), LeaseStreamID: leaseStream, MailboxRecord: s3MailboxStream}
			change(&copy, &e)
			basis, err := capture(copy, info, e, time.Now())
			return errors.Join(err, s2Expect(basis.Lossy == lossy, "the recovery counts as one that can have lost records: %t, want %t", basis.Lossy, lossy))
		}}
	}
	real := lossEvidence(rolelease.CaptureRecovery)
	forging := func(change func(copy *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence)) lossEvidence {
		return func(copy rolelease.GenerationCopy, info rolelease.MailboxInfo, e rolelease.RecoveryEvidence, start time.Time) (rolelease.RecoveryBasis, error) {
			change(&copy, &e)
			return real(copy, info, e, start)
		}
	}
	rows := []recRow[lossEvidence]{
		row("mailbox-restored-alone", false, func(*rolelease.GenerationCopy, *rolelease.RecoveryEvidence) {}),
		row("nothing-read", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { *e = rolelease.RecoveryEvidence{} }),
		row("first-generation", true, func(copy *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
			*copy, e.Complete = rcMovingCopy(1), rolelease.KeyRead{}
		}),
		row("generation-before-that-stopped-early", true, func(copy *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
			from := uint64(generation - 2)
			copy.Body.From, e.Complete = &from, complete(from, recOtherStream)
		}),
		row("complete-key-unread", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { e.Complete = rolelease.KeyRead{} }),
		row("complete-key-that-does-not-decode", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
			e.Complete.Entry.Value = []byte(`{"generation":6,"from":5,"stream_id":"` + leaseStream + `"}`)
		}),
		row("neither-stream-with-a-new-identity", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
			e.Complete, e.MailboxRecord = complete(generation-1, s3MailboxStream), ""
		}),
		row("older-record-beside-an-unchanged-mailbox", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
			e.Complete = complete(generation-1, s3MailboxStream)
		}),
		row("mailbox-with-no-recovery-record", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { e.MailboxRecord = "" }),
		row("bucket-with-another-identity", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { e.LeaseStreamID = leaseStream2 }),
		row("bucket-identity-unread", true, func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { e.LeaseStreamID = "" }),
	}
	generationBefore := forging(func(copy *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
		from := uint64(generation - 1)
		copy.Body.From, e.Complete = &from, complete(from, recOtherStream)
	})
	sameBucket := forging(func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { e.LeaseStreamID = leaseStream })
	recRunRows(t, real, rows, []recFault[lossEvidence]{
		{"count-every-recovery-as-a-possible-loss", "mailbox-restored-alone", forging(func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { *e = rolelease.RecoveryEvidence{} })},
		{"leave-out-the-generation-before", "generation-before-that-stopped-early", generationBefore},
		{"leave-out-the-generation-before", "complete-key-unread", generationBefore},
		{"leave-out-the-generation-before", "complete-key-that-does-not-decode", generationBefore},
		{"take-unchanged-identities-as-proof", "neither-stream-with-a-new-identity", forging(func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
			e.Complete, e.MailboxRecord = complete(generation-1, recOtherStream), s3MailboxStream
		})},
		{"count-the-record-alone-as-proof", "older-record-beside-an-unchanged-mailbox", forging(func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) {
			e.Complete = complete(generation-1, recOtherStream)
		})},
		{"leave-out-the-recovery-record", "mailbox-with-no-recovery-record", forging(func(_ *rolelease.GenerationCopy, e *rolelease.RecoveryEvidence) { e.MailboxRecord = s3MailboxStream })},
		{"leave-out-the-buckets-identity", "bucket-with-another-identity", sameBucket},
		{"leave-out-the-buckets-identity", "bucket-identity-unread", sameBucket},
	})
	for name, id := range map[string]string{"empty": "", "over its bound": strings.Repeat("r", rolelease.MaxRecoveryIDBytes+1), "with a control character": "advance\n7"} {
		copy := rcMovingCopy(generation)
		copy.Body.RecoveryID = id
		if _, err := rolelease.CaptureRecovery(copy, info, rolelease.RecoveryEvidence{}, time.Now()); !errors.Is(err, rolelease.ErrInvalidRequest) {
			t.Errorf("a recovery id %s is captured with %v, want ErrInvalidRequest", name, err)
		}
	}
}
