package rolelease_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const rcOtherRole = "INFRA.tester"

func (w *rcWorld) second() (*rcWorld, error) {
	late := *w
	late.steps, late.crash, late.after, late.onReady, late.blind = nil, nil, nil, nil, nil
	return &late, late.takePin()
}

func (w *rcWorld) acceptUnleased(ctx context.Context, event string) (rolelease.MailboxCopy, error) {
	cut := w.leases.Cut()
	w.leases.Recreate()
	sent, err := rcOldSends(ctx, w, event)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	w.leases.Restore(cut)
	return sent[0], nil
}

func (w *rcWorld) runDecided(ctx context.Context) error {
	step := w.steps[len(w.steps)-1]
	if step.Write != nil {
		return w.applyStep(ctx, step.Write)
	}
	return w.publishStep(ctx, step)
}

func rcLateHelper(impl rcImpl) error {
	var errs []error
	for _, ended := range []bool{false, true} {
		for _, at := range []rolelease.RecoveryAction{rolelease.RecoverImportCopy, rolelease.RecoverImport} {
			for _, since := range []string{"nothing", "send-admitted", "lease-written", "moving-again"} {
				if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
					return rcLateRun(ctx, w, ended, at, since)
				}); err != nil {
					errs = append(errs, fmt.Errorf("old path ended it %t, stopped before %s, since then %s: %w", ended, at, since, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func rcLateRun(ctx context.Context, w *rcWorld, ended bool, at rolelease.RecoveryAction, since string) error {
	original, err := w.acceptUnleased(ctx, "a")
	if err != nil {
		return err
	}
	h, err := w.startMove(ctx, true)
	if err != nil {
		return err
	}
	late, err := w.second()
	if err != nil {
		return err
	}
	if err := late.drive(ctx, late.rc.decide, at); err != nil {
		return err
	}
	if ended {
		err = w.endOld(ctx, original.Sequence)
	} else {
		err = w.old.Lose(original.Sequence)
	}
	if err := errors.Join(err, w.finishMove(ctx, h)); err != nil {
		return err
	}
	var sent *s2Msg
	switch since {
	case "send-admitted":
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		sent = &m
	case "lease-written":
		w.put(w.lease())
	case "moving-again":
		value, err := rolelease.EncodeStamp(rolelease.MovingStamp(w.gen, "32", rcStreams(w.basis)))
		if err != nil {
			return err
		}
		w.leases.Put(rolelease.StampKey, value)
	}
	before := w.leases.LastSequence()
	err = late.runDecided(ctx)
	if err == nil {
		err = late.drive(ctx, late.rc.decide, rolelease.RecoverReady)
	}
	stopped := s2Expect(errors.Is(err, rolelease.ErrRecoveryOver) && w.leases.LastSequence() == before,
		"after the generation served the late helper answers %v and wrote %d entries, want ErrRecoveryOver and none", err, w.leases.LastSequence()-before)
	if since == "moving-again" {
		stopped = errors.Join(err, s2Expect(len(late.actions(rolelease.RecoverCommit)) == 0, "a scan from before the serving stamp was committed over a stamp that moves again"))
	}
	if sent != nil {
		copies := slices.DeleteFunc(w.roleCopies(), func(c rolelease.MailboxCopy) bool { return c.PublicationID != sent.pub })
		stopped = errors.Join(stopped, s2Expect(w.delivers(*sent) && len(copies) == 1, "the send admitted after the serving stamp has %d copies and is delivered %t, want its one", len(copies), w.delivers(*sent)))
	}
	n, err := w.deliveries(ctx, "a")
	return errors.Join(stopped, err,
		s2Expect(n == 0 && w.noticeCount("key-a") == 0, "the message that left the scan is delivered %d times with %d notices, want neither", n, w.noticeCount("key-a")),
		s2Expect(w.lease().Active != nil && w.lease().Active.PendingImport == nil, "the served lease is %+v", w.lease()))
}

func rcServeUnderThePin(impl rcImpl) error {
	var errs []error
	for _, other := range []bool{false, true} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			original, err := w.acceptUnleased(ctx, "a")
			if err != nil {
				return err
			}
			h, err := w.startMove(ctx, true)
			if err != nil {
				return err
			}
			late, err := w.second()
			if err != nil {
				return err
			}
			if err := late.drive(ctx, late.rc.decide, rolelease.RecoverImportCopy); err != nil {
				return err
			}
			if err := w.old.Lose(original.Sequence); err != nil {
				return err
			}
			w.onReady = func() error {
				if err := errors.Join(late.runDecided(ctx), late.drive(ctx, late.rc.decide, rolelease.RecoverMark)); err != nil || !other {
					return err
				}
				return w.guardOtherRole(ctx)
			}
			if err := w.finishMove(ctx, h); err != nil {
				return err
			}
			return errors.Join(rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"))
		}); err != nil {
			errs = append(errs, fmt.Errorf("with another role between %t: %w", other, err))
		}
	}
	return errors.Join(errs...)
}

func (w *rcWorld) guardOtherRole(ctx context.Context) error {
	in, err := w.roleInput(ctx, rcOtherRole, rolelease.RecoveryLanes{})
	if err != nil {
		return err
	}
	step, err := rolelease.DecideRecovery(in)
	if errors.Is(err, rolelease.ErrPinLost) {
		return w.takePin()
	}
	if err != nil || step.Action != rolelease.RecoverGuard {
		return fmt.Errorf("another role's recovery decides %s, %v; want its guard", step.Action, err)
	}
	return w.applyStep(ctx, step.Write)
}

func rcOldMailboxRead(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := w.acceptUnleased(ctx, "a"); err != nil {
			return err
		}
		h, err := w.startMove(ctx, true)
		if err != nil {
			return err
		}
		w.onReady = func() error {
			in, err := w.input(ctx)
			if err != nil {
				return err
			}
			live := w.eventCopies("a")[0]
			in.Mailbox.Sequence = live.Sequence - 1
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool { return c.Sequence >= live.Sequence })
			step, err := w.rc.decide(in)
			return s2Expect(errors.Is(err, rolelease.ErrReadBehind), "with a current listing and a mailbox read from before the copy at %d the recovery answers %q, %v; want ErrReadBehind", live.Sequence, step.Action, err)
		}
		return errors.Join(w.finishMove(ctx, h), rcOnce(ctx, w, "a"))
	})
}

func (w *rcWorld) leaveCopy(ctx context.Context) (rolelease.MailboxCopy, error) {
	original, err := w.acceptUnleased(ctx, "a")
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	h, err := w.startMove(ctx, true)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	late, err := w.second()
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if err := late.drive(ctx, late.rc.decide, rolelease.RecoverImportCopy); err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if err := errors.Join(w.old.Lose(original.Sequence), w.finishMove(ctx, h), late.runDecided(ctx)); err != nil {
		return rolelease.MailboxCopy{}, err
	}
	left := w.eventCopies("a")
	if len(left) != 1 {
		return rolelease.MailboxCopy{}, fmt.Errorf("the late helper left %d copies, want one", len(left))
	}
	return left[0], nil
}

func rcLeftCopy(impl rcImpl) error {
	return errors.Join(rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		left, err := w.leaveCopy(ctx)
		if err != nil {
			return err
		}
		owesNothing := func(when string) error {
			n, err := w.deliveries(ctx, "a")
			return errors.Join(err, s2Expect(n == 0 && w.recordOfCopy(left) == nil && w.noticeCount("key-a") == 0,
				"%s the copy that no import committed is delivered %d times, with the record %+v and %d notices; want none", when, n, w.recordOfCopy(left), w.noticeCount("key-a")))
		}
		if err := errors.Join(w.recover(ctx, false), w.finish(ctx), owesNothing("above the position")); err != nil {
			return err
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, m); err != nil {
			return fmt.Errorf("the copy at %d blocks the receipt of %d: %w", left.Sequence, m.seq, err)
		}
		return errors.Join(w.recover(ctx, false), w.finish(ctx), owesNothing("below the position"))
	}), rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		left, err := w.leaveCopy(ctx)
		if err != nil {
			return err
		}
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		send := rcSend("key-a", recProject)
		send.Envelope, send.OriginSubject = []byte(rcOldEnvelope("key-a", "a")), s2Header(left, native.HeaderOriginSubject)
		m, err := w.postSend(ctx, send)
		if err != nil {
			return fmt.Errorf("a send of the message of a copy that no import committed: %w", err)
		}
		return errors.Join(w.deliveredOnce(ctx, "sent again beside a copy that no import committed"),
			s2Expect(m.copy.Digest == left.Digest && m.seq > left.Sequence && w.delivers(m),
				"the send's own copy at %d has the digest %s and is delivered %t; want it stored after the copy at %d under the digest %s and delivered", m.seq, m.copy.Digest, w.delivers(m), left.Sequence, left.Digest))
	}))
}

func (w *rcWorld) loseRecord(ctx context.Context, c rolelease.MailboxCopy) error {
	key := rolelease.AdmissionKey(w.gen, rolelease.ImportedKeyHash(c.PublicationID))
	index := rolelease.IndexKey(w.gen, recRole, recProject, c.Sequence)
	gone := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge},
		rolelease.DeleteOp(key, w.entry(key).Revision), rolelease.DeleteOp(index, w.entry(index).Revision))
	return w.apply(ctx, &gone)
}

func (w *rcWorld) highest(event string) rolelease.MailboxCopy {
	return slices.MaxFunc(w.eventCopies(event), func(x, y rolelease.MailboxCopy) int { return cmp.Compare(x.Sequence, y.Sequence) })
}

func (w *rcWorld) deliveredOnce(ctx context.Context, when string) error {
	if err := w.finish(ctx); err != nil {
		return err
	}
	n, err := w.deliveries(ctx, "a")
	return errors.Join(err, s2Expect(n == 1 && w.noticeCount("key-a") == 0, "%s the message is delivered %d times with %d notices, want once and none", when, n, w.noticeCount("key-a")))
}

func rcPassedCopy(impl rcImpl) error {
	var errs []error
	for name, change := range map[string]func(m *leasetest.Mailbox, seq uint64) error{
		"stands": func(*leasetest.Mailbox, uint64) error { return nil }, "was deleted": (*leasetest.Mailbox).Delete, "was lost": (*leasetest.Mailbox).Lose,
	} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			left, err := w.leaveCopy(ctx)
			if err != nil {
				return err
			}
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if err := errors.Join(w.receive(ctx, m), change(w.mailbox, left.Sequence)); err != nil {
				return err
			}
			if _, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "key-a", "a"); err != nil {
				return err
			}
			if err := errors.Join(w.recover(ctx, true), w.deliveredOnce(ctx, "imported again")); err != nil {
				return err
			}
			if err := errors.Join(w.loseRecord(ctx, w.highest("a")), w.recover(ctx, true)); err != nil {
				return err
			}
			return w.deliveredOnce(ctx, "with the good copy's record lost")
		}); err != nil {
			errs = append(errs, fmt.Errorf("the passed copy %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func rcTwoOpenCopies(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := w.leaveCopy(ctx); err != nil {
			return err
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		unread := w.lease()
		if err := w.receive(ctx, m); err != nil {
			return err
		}
		synctest.Sleep(rolelease.CopyWindow - time.Hour)
		again, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "key-a", "a")
		if err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.deliveredOnce(ctx, "imported again")); err != nil {
			return err
		}
		synctest.Sleep(2 * time.Hour)
		if err := errors.Join(w.loseRecord(ctx, w.highest("a")), w.old.Lose(again.Sequence)); err != nil {
			return err
		}
		restored := w.lease()
		restored.Active.Projects = unread.Active.Projects
		w.put(restored)
		if len(w.eventCopies("a")) != 2 {
			return fmt.Errorf("the mailbox holds %d copies of the message, want two", len(w.eventCopies("a")))
		}
		return errors.Join(w.recover(ctx, true), w.deliveredOnce(ctx, "with both copies open and the lower one overdue"))
	})
}

func (w *rcWorld) importActivation() string {
	lease := w.lease()
	switch {
	case lease.Activating != nil:
		return lease.Activating.ActivationID
	case lease.Active != nil && lease.Active.PendingImport != nil:
		return lease.Active.PendingImport.ActivationID
	}
	return ""
}

func rcSecondLoss(impl rcImpl) error {
	var errs []error
	for _, at := range []rolelease.RecoveryAction{rolelease.RecoverImport, rolelease.RecoverImportCompletion} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			if _, err := w.acceptUnleased(ctx, "a"); err != nil {
				return err
			}
			if err := w.moved(ctx, rcMover); err != nil {
				return err
			}
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			w.leases.Recreate()
			w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == at }
			if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the recovery before the second loss answers %v", err)
			}
			first := w.importActivation()
			w.leases.Recreate()
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			log, err := w.fenceLog(ctx)
			if err != nil {
				return err
			}
			active, last := w.lease().Active, log.Last().Message
			if active == nil || active.PendingImport != nil || last == nil || last.Kind != rolelease.TurnCommit {
				return fmt.Errorf("after the second loss the lease is %+v and the last message of the fence subject %+v, want an Active lease behind its commit mark", w.lease(), last)
			}
			return errors.Join(w.deliveredOnce(ctx, "after the second loss"),
				s2Expect(first != "" && first != last.ActivationID && w.recovered(), "the recovery imported under %s before the second loss and under %s after it, and the lease names %+v as complete; want two ids of one recovery", first, last.ActivationID, active.Recovered),
				s2Expect(w.delivers(m), "after the second loss the unread message at %d is delivered to nobody", m.seq))
		}); err != nil {
			errs = append(errs, fmt.Errorf("a loss before %s: %w", at, err))
		}
	}
	return errors.Join(errs...)
}

func rcBesideCanonical(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		left, err := w.leaveCopy(ctx)
		if err != nil {
			return err
		}
		send := rcSend("key-a", recProject)
		send.Envelope = []byte(rcOldEnvelope("key-a", "a"))
		m, err := w.postSend(ctx, send)
		if err != nil {
			return err
		}
		if m.copy.Digest == left.Digest {
			return errors.New("the canonical copy and the uncommitted one name the same origin subject")
		}
		return errors.Join(w.recover(ctx, true), w.deliveredOnce(ctx, "beside its canonical copy"))
	})
}

func rcStoppedEarly(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		original, err := w.acceptUnleased(ctx, "a")
		if err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		if err := errors.Join(w.old.Lose(original.Sequence), w.loseRecord(ctx, w.highest("a"))); err != nil {
			return err
		}
		w.unread = true
		w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverRebuild }
		if err := w.recover(ctx, false); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the recovery that stops before it makes the record again answers %v", err)
		}
		w.unread = false
		advanced(w.obj, w.gen+1)
		return errors.Join(w.recover(ctx, false), w.deliveredOnce(ctx, "after a recovery that stopped early"))
	})
}

func rcCompleteUnderThePin(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		original, err := w.acceptUnleased(ctx, "a")
		if err != nil {
			return err
		}
		h, err := w.startMove(ctx, true)
		if err != nil {
			return err
		}
		late, err := w.second()
		if err != nil {
			return err
		}
		if err := late.drive(ctx, late.rc.decide, rolelease.RecoverImportCopy); err != nil {
			return err
		}
		if err := errors.Join(w.old.Lose(original.Sequence), w.drive(ctx, w.rc.decide, rolelease.RecoverReady)); err != nil {
			return err
		}
		h.before = func(*rolelease.Batch) error {
			h.before = nil
			return errors.Join(late.runDecided(ctx), late.drive(ctx, late.rc.decide, rolelease.RecoverMark))
		}
		_, completed := w.rc.complete(h, ctx, w.pin)
		advanced(w.obj, w.gen+1)
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		active := w.lease().Active
		return errors.Join(rcOnce(ctx, w, "a"),
			s2Expect(errors.Is(completed, rolelease.ErrConditionFailed), "the generation is completed over another helper's import with %v, want a failed condition", completed),
			s2Expect(active != nil && active.PendingImport == nil, "the next recovery left the lease %+v, want no pending import", w.lease()))
	})
}

func rcLossUnderAnOrdinaryMove(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		original, err := w.acceptUnleased(ctx, "a")
		if err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.old.Lose(original.Sequence)); err != nil {
			return err
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if _, err := w.startMove(ctx, false); err != nil {
			return err
		}
		kept := w.basis
		w.leases.Recreate()
		h, err := w.startMove(ctx, false)
		if err != nil {
			return err
		}
		if kept.Lossy || !w.basis.Lossy {
			return fmt.Errorf("the recovery counts as one that can have lost records: %t before the loss of the bucket and %t after it, want only after it", kept.Lossy, w.basis.Lossy)
		}
		w.basis = kept
		if err := w.finishMove(ctx, h); err != nil {
			return err
		}
		_, forward := w.leases.Peek(rolelease.ForwardKey(w.gen))
		return errors.Join(rcCommitted(ctx, w, 2), w.deliveredOnce(ctx, "after a loss under an ordinary move"),
			s2Expect(forward && w.recovered() && !w.lease().Active.Recovered.Kept, "a helper from before the loss left a forward record %t and the lease %+v, want one and a possible loss", forward, w.lease()),
			s2Expect(w.delivers(m), "after the loss the unread message at %d is delivered to nobody", m.seq))
	})
}

func rcPausedCleanup(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "a")
		if err != nil {
			return err
		}
		if err := errors.Join(w.abortedMove(ctx, "a"), w.old.Lose(sent[0].Sequence)); err != nil {
			return err
		}
		w.put(rolelease.Lease{Generation: w.gen, Role: recRole, Activating: quiesced(recOtherMove, rolelease.MoverFirstUse, time.Now().Add(rolelease.ActivationWindow), drainEvidence())})
		var claimed []rolelease.StoredCopy
		for range 3 {
			lease, err := w.read().Record()
			if err != nil {
				return err
			}
			keys, err := w.leases.List(ctx)
			if err != nil {
				return err
			}
			info, err := w.mailbox.Info(ctx)
			if err != nil {
				return err
			}
			d, err := rolelease.DecideDisposal(lease, recOtherMove, rolelease.ImportStageRead{
				Read: true, Listing: keys, Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Copies: w.roleCopies(),
			})
			if err != nil {
				return err
			}
			if claimed = d.Copies; len(claimed) != 0 {
				break
			}
			if err := w.apply(ctx, d.Write); err != nil {
				return err
			}
		}
		if len(claimed) != 1 {
			return fmt.Errorf("the cleanup claimed the copies %+v, want the aborted move's one", claimed)
		}
		w.leases.Recreate()
		if _, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "key-a", "a"); err != nil {
			return err
		}
		if err := errors.Join(w.moved(ctx, recOtherMove), w.recover(ctx, true), w.mailbox.Delete(claimed[0].Sequence)); err != nil {
			return err
		}
		return w.deliveredOnce(ctx, "after the cleanup's late delete")
	})
}

func rcSecondLossUnleased(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		if _, err := rcOldSends(ctx, w, "a"); err != nil {
			return err
		}
		w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverReady }
		if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the recovery that stops before serving answers %v", err)
		}
		if _, err := w.takeTurn(ctx); !errors.Is(err, errOldRefused) {
			return fmt.Errorf("beside the decided guard of a generation that moves the old path answers %w", errors.Join(err, errors.New("want its turn refused")))
		}
		w.leases.Recreate()
		turn, err := w.takeTurn(ctx)
		if err != nil {
			return fmt.Errorf("the old path after the second loss: %w", err)
		}
		var late error
		w.steps, w.after = nil, func(step rolelease.RecoveryStep) error {
			if step.Action == rolelease.RecoverLanes {
				w.after = nil
				_, late = w.writeUnder(ctx, turn, "key-late", "late")
			}
			return nil
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		guards, decisions := len(w.actions(rolelease.RecoverGuard)), len(w.actions(rolelease.RecoverUnleased))
		return errors.Join(w.unleased(), rcOnce(ctx, w, "a"),
			s2Expect(guards == 1 && decisions == 1, "after the second loss the recovery stored its guard %d times and its decision %d times, want one round", guards, decisions),
			s2Expect(errors.Is(late, errOldStale), "a turn from before the second loss writes after the scan with %v, want it stale", late))
	})
}

func rcReusedCopy(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "a")
		if err != nil {
			return err
		}
		if err := errors.Join(w.abortedMove(ctx, "a"), w.moved(ctx, recOtherMove), w.old.Lose(sent[0].Sequence), w.recover(ctx, true)); err != nil {
			return err
		}
		return w.deliveredOnce(ctx, "after another activation committed the copy")
	})
}

func rcAfterTheSweep(impl rcImpl) error {
	var errs []error
	for _, lossy := range []bool{true, false} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			if _, err := w.acceptUnleased(ctx, "a"); err != nil {
				return err
			}
			lanes, err := w.scanOld(ctx)
			if err != nil {
				return err
			}
			lease, err := w.read().Record()
			if err != nil {
				return err
			}
			records, err := w.leases.List(ctx)
			if err != nil {
				return err
			}
			plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: w.gen, ActivationID: recOtherMove, Lease: lease, Restored: true, Candidates: lanes.Candidates, Records: records, Copies: w.roleCopies()})
			if err != nil {
				return err
			}
			late, err := plans[0].Copy(s3MailboxStream)
			if err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			taken := w.highest("a")
			if err := w.receive(ctx, s2Msg{key: w.byPub["key-a"], pub: "key-a", project: recProject, seq: taken.Sequence, copy: taken}); err != nil {
				return err
			}
			if err := errors.Join(w.settle(ctx, "key-a"), w.mailbox.Delete(taken.Sequence)); err != nil {
				return err
			}
			if _, err := w.mailbox.Publish(ctx, late); err != nil {
				return fmt.Errorf("the late copy after the sweep: %w", err)
			}
			if lossy {
				key := w.byPub["key-a"]
				gone := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(key, w.entry(key).Revision))
				if err := w.apply(ctx, &gone); err != nil {
					return err
				}
			}
			if err := errors.Join(w.recover(ctx, lossy), w.finish(ctx)); err != nil {
				return err
			}
			n, err := w.deliveries(ctx, "a")
			return errors.Join(err, s2Expect(n <= 1 && (lossy || n == 0) && w.noticeCount("key-a") == 0, "the late copy is delivered %d times with %d notices, want at most one repeat, and none where no write was lost", n, w.noticeCount("key-a")))
		}); err != nil {
			errs = append(errs, fmt.Errorf("a recovery that can lose writes %t: %w", lossy, err))
		}
	}
	return errors.Join(errs...)
}

func rcOlderListing(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		info, err := w.mailbox.Info(ctx)
		if err != nil {
			return err
		}
		if err := w.putComplete(w.gen-1, w.gen-2, recOtherStream); err != nil {
			return err
		}
		evidence, err := w.evidence(w.gen-1, info.StreamID)
		if err != nil {
			return err
		}
		if w.basis, err = rolelease.CaptureRecovery(rcMovingCopy(w.gen), info, evidence, time.Now()); err != nil {
			return err
		}
		if _, err := w.input(ctx); err != nil {
			return err
		}
		cut := w.leases.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.put(w.lease())
		if err := w.mailbox.Lose(m.seq); err != nil {
			return err
		}
		w.leases.Lag(cut, 1)
		older, err := w.input(ctx)
		if err != nil {
			return err
		}
		step, behind := w.rc.decide(older)
		current, err := w.input(ctx)
		if err != nil {
			return err
		}
		next, err := w.rc.decide(current)
		partial := current
		partial.Keys, err = w.leases.List(ctx, rolelease.RoleFilters(w.gen, recRole)...)
		if err != nil {
			return err
		}
		omitted, unasked := w.rc.decide(partial)
		return errors.Join(
			s2Expect(errors.Is(behind, rolelease.ErrReadBehind), "on a listing from before the lease's last write the recovery answers %q, %v; want ErrReadBehind", step.Action, behind),
			s2Expect(next.Action == rolelease.RecoverLossMarker, "on the current listing the recovery answers %q, want the marker of the lost copy", next.Action),
			s2Expect(errors.Is(unasked, rolelease.ErrIncompleteEvidence), "on a listing that was not asked for the stamp the recovery answers %q, %v; want ErrIncompleteEvidence", omitted.Action, unasked))
	})
}

func rcOwedWritesLease(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		if err := w.finish(ctx); err != nil {
			return err
		}
		if w.noticeCount(m.pub) != 1 {
			return fmt.Errorf("the expiry of %s stored %d notices", m.pub, w.noticeCount(m.pub))
		}
		for _, c := range w.notes.Stored() {
			if rcIsNotice(c) {
				if err := w.notes.Lose(c.Sequence); err != nil {
					return err
				}
			}
		}
		var before uint64
		owed := 0
		w.blind = func(*rolelease.RecoveryInput) { before = w.revision() }
		w.after = func(step rolelease.RecoveryStep) error {
			if !rcMakesOwed(step) {
				return nil
			}
			owed++
			return s2Expect(w.revision() != before, "the step %s made a decision owed and left the lease at %d, so a compaction decided before it still lands", step.Action, before)
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		return s2Expect(owed > 0, "no step of the recovery made the untold decision owed")
	})
}

func rcMakesOwed(step rolelease.RecoveryStep) bool {
	return step.Write != nil && slices.ContainsFunc(step.Write.Ops, func(op rolelease.KeyOp) bool {
		record, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
		return err == nil && record.Send != nil && record.Send.Decision != nil && record.Send.Decision.Owed
	})
}

func rcWithoutOp(drops func(step rolelease.RecoveryStep, op rolelease.KeyOp) bool) rcImpl {
	return rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Write == nil {
			return step, nil
		}
		batch := *step.Write
		batch.Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool { return drops(step, op) })
		step.Write = &batch
		return step, nil
	})
}

func rcLateRows() []recRow[rcImpl] {
	return []recRow[rcImpl]{
		{"late-helper-after-the-serving-stamp", rcLateHelper},
		{"serve-only-under-the-pin", rcServeUnderThePin},
		{"old-mailbox-read", rcOldMailboxRead},
		{"copy-that-no-import-committed", rcLeftCopy},
		{"passed-copy-of-a-message-found-again", rcPassedCopy},
		{"two-open-copies-the-lower-overdue", rcTwoOpenCopies},
		{"second-loss-while-moving", rcSecondLoss},
		{"second-loss-of-a-role-with-no-lease", rcSecondLossUnleased},
		{"uncommitted-copy-beside-a-canonical-one", rcBesideCanonical},
		{"recovery-that-stopped-early", rcStoppedEarly},
		{"complete-only-under-the-pin", rcCompleteUnderThePin},
		{"bucket-lost-under-an-ordinary-move", rcLossUnderAnOrdinaryMove},
		{"paused-cleanup-of-an-aborted-copy", rcPausedCleanup},
		{"copy-reused-by-a-later-activation", rcReusedCopy},
		{"late-copy-after-the-sweep", rcAfterTheSweep},
		{"older-listing", rcOlderListing},
		{"owed-decision-writes-the-lease", rcOwedWritesLease},
		{"late-copy-over-a-role-with-no-lease", rcLateCopy},
		{"copy-planned-before-its-pin", rcOldPlan},
	}
}

func (w *rcWorld) stopAtCopy(ctx context.Context) (rolelease.CopyPlan, rolelease.RecoveryPin, error) {
	var plan rolelease.CopyPlan
	var pin rolelease.RecoveryPin
	take := w.rc.take
	w.rc.take = func(due rolelease.CopyPlan, _ int, at rolelease.RecoveryPin) (rolelease.Batch, error) {
		plan, pin = due, at
		return rolelease.Batch{}, errS3Crash
	}
	_, err := w.startMove(ctx, true)
	w.rc.take = take
	if !errors.Is(err, errS3Crash) {
		return plan, pin, fmt.Errorf("the move that stops before its copy answers %v", err)
	}
	return plan, pin, nil
}

func rcLateCopy(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: rcMover}); err != nil {
			return err
		}
		plan, pin, err := w.stopAtCopy(ctx)
		if err != nil {
			return err
		}
		w.leases.Recreate()
		if err := errors.Join(w.recover(ctx, true), w.unleased(), s2Expect(len(w.actions(rolelease.RecoverUnleased)) == 1, "the second helper decided nothing about the role")); err != nil {
			return err
		}
		if _, err := w.oldSend(ctx, "key-a", "a"); err != nil {
			return err
		}
		before, err := w.leases.List(ctx)
		if err != nil {
			return err
		}
		var errs []error
		for n := range plan.Batches {
			batch, err := impl.take(plan, n, pin)
			if err != nil {
				return err
			}
			_, late := w.leases.Apply(ctx, batch)
			errs = append(errs, s2Expect(errors.Is(late, rolelease.ErrConditionFailed), "the late copy batch %d answers %v, want a failed condition", n, late))
		}
		after, err := w.leases.List(ctx)
		return errors.Join(errors.Join(errs...), err, w.unleased(), rcOnce(ctx, w, "a"),
			s2Expect(len(plan.Batches) > 0 && reflect.DeepEqual(before.Entries, after.Entries), "%d late batches changed the served bucket of %d keys, which holds %d", len(plan.Batches), len(before.Entries), len(after.Entries)))
	})
}

func rcOldPlan(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		plan, own, err := w.stopAtCopy(ctx)
		if err != nil {
			return err
		}
		rewritten, err := rolelease.ReconcileCopy(plan, w.basis, w.roleCopies())
		if err != nil {
			return err
		}
		if _, err := impl.take(rewritten, 0, own); err != nil {
			return fmt.Errorf("the reconciled plan at the pin of its own listing answers %w", err)
		}
		w.leases.Recreate()
		h, err := w.startMove(ctx, true)
		if err != nil {
			return err
		}
		batch, late := impl.take(plan, 0, w.pin)
		if late == nil {
			if _, err := w.leases.Apply(ctx, batch); err != nil {
				return err
			}
		}
		return errors.Join(w.finishMove(ctx, h), w.unleased(),
			s2Expect(errors.Is(late, rolelease.ErrPinLost), "a plan from before the loss of the bucket, at a pin from after it, answers %v, want ErrPinLost", late))
	})
}

func rcLateFaults() []recFault[rcImpl] {
	ownCompletion := func(in *rolelease.RecoveryInput) {
		rcChangeLease(in, func(l *rolelease.Lease) {
			if l.Active != nil {
				l.Active.Recovered = rcRef(*in)
			}
		})
	}
	completeBefore := rcInputWith(func(in *rolelease.RecoveryInput) {
		if rcAddComplete(in, in.Basis.Generation-1) {
			in.Basis.Lossy = false
		}
	})
	absentAsDecided := rcInputWith(func(in *rolelease.RecoveryInput) {
		if !in.Lease.Found {
			in.Fence.Messages = slices.DeleteFunc(in.Fence.Messages, func(m rolelease.StoredTurn) bool { return m.Kind == rolelease.TurnCommit })
			rcAddComplete(in, in.Basis.Generation)
		}
	})
	return []recFault[rcImpl]{
		{"write-a-step-without-the-pin", "late-helper-after-the-serving-stamp", rcWithoutOp(func(_ rolelease.RecoveryStep, op rolelease.KeyOp) bool { return op.Key == rolelease.StampKey })},
		{"take-a-serving-stamp-for-a-moving-one", "late-helper-after-the-serving-stamp", rcInputWith(func(in *rolelease.RecoveryInput) {
			at := slices.IndexFunc(in.Keys.Entries, func(e rolelease.Entry) bool { return e.Key == rolelease.StampKey })
			value, err := rolelease.EncodeStamp(rolelease.MovingStamp(in.Basis.Generation, "32", rcStreams(in.Basis)))
			if err != nil || at < 0 {
				return
			}
			in.Keys.Entries = slices.Clone(in.Keys.Entries)
			in.Keys.Entries[at].Value = value
			in.Pin, _ = rolelease.PinRecovery(in.Basis, rolelease.KeyRead{Entry: in.Keys.Entries[at], Found: true})
			if in.Lanes.ScanID != "" {
				in.Lanes.Pin = in.Pin
			}
		})},
		{"serve-at-a-stamp-read-after-ready", "serve-only-under-the-pin", rcReal().with(func(i *rcImpl) {
			i.servePin = func(w *rcWorld) (rolelease.RecoveryPin, error) {
				err := w.takePin()
				return w.pin, err
			}
		})},
		{"take-an-old-mailbox-read-as-current", "old-mailbox-read", rcInputWith(func(in *rolelease.RecoveryInput) { in.Mailbox.Sequence += 1000 })},
		{"take-an-uncommitted-copy-for-an-import", "copy-that-no-import-committed", rcInputWith(ownCompletion)},
		{"take-an-absent-lease-for-a-decision", "second-loss-while-moving", absentAsDecided},
		{"take-an-absent-lease-for-a-decision", "second-loss-of-a-role-with-no-lease", absentAsDecided},
		{"keep-one-id-over-every-loss", "second-loss-while-moving", rcOneGuardID()},
		{"keep-one-id-over-every-loss", "second-loss-of-a-role-with-no-lease", rcOneGuardID()},
		{"forget-the-decision-for-no-lease", "second-loss-of-a-role-with-no-lease", rcInputWith(func(in *rolelease.RecoveryInput) {
			rcChangeLease(in, func(l *rolelease.Lease) {
				if l.Activating != nil && l.Activating.Phase == rolelease.PhaseUnleased {
					l.Activating.Phase = rolelease.PhaseGuard
				}
			})
		})},
		{"compare-a-canonical-copy-by-its-digest", "uncommitted-copy-beside-a-canonical-one", rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				apart := in
				apart.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
					_, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body)
					return !s2IsMarker(c) && err == nil && wrapper.Anchor == nil
				})
				apart.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
					record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
					return err == nil && record.Send != nil && record.Send.Anchor == nil
				})
				if step, err := rolelease.DecideRecovery(apart); err == nil && step.Action == rolelease.RecoverRebuild {
					return step, nil
				}
				return rolelease.DecideRecovery(in)
			}
		})},
		{"judge-the-loss-by-the-last-cause-alone", "recovery-that-stopped-early", completeBefore},
		{"complete-before-the-records-are-made-again", "recovery-that-stopped-early", rcReal().with(func(i *rcImpl) {
			i.copied = func(w *rcWorld, ctx context.Context, h *helper) (err error) {
				w.pin, err = h.completeAt(ctx, w.pin)
				return err
			}
		})},
		{"judge-the-loss-at-the-start-alone", "bucket-lost-under-an-ordinary-move", completeBefore},
		{"complete-outside-the-pin", "complete-only-under-the-pin", rcReal().with(func(i *rcImpl) {
			i.complete = func(h *helper, ctx context.Context, pin rolelease.RecoveryPin) (rolelease.RecoveryPin, error) {
				if between := h.before; between != nil {
					h.before = func(batch *rolelease.Batch) error {
						batch.Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool { return op.Key == rolelease.StampKey })
						return between(batch)
					}
				}
				next, err := h.completeAt(ctx, pin)
				if errors.Is(err, rolelease.ErrInvalidRequest) {
					return pin, nil
				}
				return next, err
			}
		})},
		{"take-a-copy-that-an-earlier-generation-knew", "paused-cleanup-of-an-aborted-copy", rcInputWith(func(in *rolelease.RecoveryInput) {
			activation := in.Activation
			if lease, err := rcInputLease(*in); err == nil && lease.Activating != nil {
				activation = lease.Activating.ActivationID
			}
			in.Copies = slices.Clone(in.Copies)
			for n, c := range in.Copies {
				if digest, stored, ok := native.ParseRoleCopyMsgID(c.MsgID); ok && stored != "" {
					in.Copies[n].MsgID, _ = native.RoleCopyMsgID(digest, activation)
				}
			}
		})},
		{"take-a-passed-copy-for-a-committed-import", "passed-copy-of-a-message-found-again", rcInputWith(func(in *rolelease.RecoveryInput) {
			lowest, record := rcLowestImport(*in)
			if record == nil {
				return
			}
			key := rolelease.AdmissionKey(in.Basis.Generation, rolelease.ImportedKeyHash(record.PublicationID))
			if slices.ContainsFunc(in.Keys.Entries, func(e rolelease.Entry) bool { return e.Key == key && !e.Deleted }) || lowest.Sequence > in.Basis.Tail {
				return
			}
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: record})
			if err != nil {
				panic(fmt.Sprintf("a fault's record does not encode: %v", err))
			}
			in.Keys.Entries = append(slices.Clone(in.Keys.Entries), rolelease.Entry{Key: key, Value: value, Revision: in.Keys.LastSequence})
		})},
		{"take-the-lowest-open-copy", "two-open-copies-the-lower-overdue", rcInputWith(func(in *rolelease.RecoveryInput) {
			if lowest, record := rcLowestImport(*in); record != nil {
				in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
					return c.PublicationID == lowest.PublicationID && c.Sequence > lowest.Sequence && !s2IsMarker(c)
				})
			}
		})},
		{"ask-for-the-mark-of-the-ids-activation", "copy-reused-by-a-later-activation", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
				_, activation, ok := native.ParseRoleCopyMsgID(c.MsgID)
				return ok && activation != "" && in.Fence.Find(rolelease.TurnCommit, activation) == nil
			})
		})},
		{"take-an-uncommitted-copy-for-an-import", "late-copy-after-the-sweep", rcInputWith(func(in *rolelease.RecoveryInput) {
			if in.Basis.Lossy {
				return
			}
			ownCompletion(in)
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
				return err == nil && record.Send != nil && record.Send.State == rolelease.SendSettled
			})
		})},
		{"decide-on-an-older-listing", "older-listing", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Keys.Tail = in.Keys.LastSequence
			for _, e := range in.Keys.Entries {
				if e.Key == in.Lease.Key {
					in.Lease = rolelease.LeaseRead{Key: e.Key, Found: true, Entry: e}
				}
			}
		})},
		{"make-a-decision-owed-beside-the-lease", "owed-decision-writes-the-lease", rcWithoutOp(func(step rolelease.RecoveryStep, op rolelease.KeyOp) bool {
			info, err := rolelease.ParseKey(op.Key)
			return err == nil && info.Kind == rolelease.KindLease && rcMakesOwed(step)
		})},
		{"write-the-copy-with-no-stamp", "late-copy-over-a-role-with-no-lease", rcReal().with(func(i *rcImpl) { i.take = rcUnheldBatch })},
		{"take-a-plan-whatever-its-listing", "copy-planned-before-its-pin", rcReal().with(func(i *rcImpl) {
			i.take = func(plan rolelease.CopyPlan, n int, pin rolelease.RecoveryPin) (rolelease.Batch, error) {
				for plan.Stamp = 1; ; plan.Stamp++ {
					if batch, err := plan.Take(n, pin); !errors.Is(err, rolelease.ErrPinLost) {
						return batch, err
					}
				}
			}
		})},
	}
}

func rcLowestImport(in rolelease.RecoveryInput) (rolelease.MailboxCopy, *rolelease.SendRecord) {
	for _, c := range in.Copies {
		envelope, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body)
		if s2IsMarker(c) || err != nil || wrapper.Anchor == nil {
			continue
		}
		return c, &rolelease.SendRecord{
			State: rolelease.SendStored, PublicationID: wrapper.PublicationID, StatedSender: native.StatedSender(envelope), SenderKind: wrapper.SenderKind,
			Route: wrapper.Route, Role: wrapper.Role, Project: wrapper.Project, Path: rolelease.PathCanonical, OriginSubject: s2Header(c, native.HeaderOriginSubject),
			Copy: &rolelease.StoredCopy{StreamID: s2Header(c, native.HeaderMailboxStreamID), Sequence: c.Sequence, StoredAt: c.StoredAt}, CreatedAt: c.StoredAt,
			ReadUnknown: true, Anchor: wrapper.Anchor, Answer: &wrapper.Answer,
			Source: &rolelease.NoticeSource{EventID: "a", SourceEventID: "se-a", Source: "agent", Naming: contracts.NoticeNaming{Form: contracts.NoticeNamingSummary}},
		}
	}
	return rolelease.MailboxCopy{}, nil
}

func TestALateRecoveryHelperChangesNoServedRole(t *testing.T) {
	recRunRows(t, rcReal(), rcLateRows(), rcLateFaults())
}

func TestARecoveryOfALargeImportStaysWithinTheBatchLimit(t *testing.T) {
	recBubble(t, "restored-pending-import-and-its-retry", func(t *testing.T) {
		const messages = 500
		ctx := t.Context()
		w, err := newRCWorld(rcReal(), rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: quiesced(recActivation, rolelease.MoverFirstUse, recAt(rolelease.ActivationWindow), drainEvidence())})
		if err != nil {
			t.Fatal(err)
		}
		putClosedHead(w.leases, s3Gen, recRole, recActivation)
		manyStages(t, w.leases, w.mailbox, messages)
		stageCommit(t, w.leases, w.mailbox)
		if _, err := w.startMove(ctx, true); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := w.takePin(); err != nil {
				t.Fatal(err)
			}
			if err := w.drive(ctx, w.rc.decide, rolelease.RecoverImportCompletion); err != nil {
				t.Fatal(err)
			}
			if err := w.runDecided(ctx); err != nil {
				t.Fatal(err)
			}
		}
		log, err := w.fenceLog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		fence, mark := log.Find(rolelease.TurnFence, rcActivation(w.gen)), log.Find(rolelease.TurnCommit, recActivation)
		if fence == nil || mark == nil || mark.Sequence < fence.Sequence || log.Last().Sequence != mark.Sequence {
			t.Fatalf("the fence subject holds %+v; want the pending import's own mark behind the recovery's fence", log.Messages)
		}
		if lease, err := w.read().Record(); err != nil || !lease.Commits(recActivation) {
			t.Fatalf("the lease is %+v, %v; want the import still under the activation that committed it", lease, err)
		}
	})
}
