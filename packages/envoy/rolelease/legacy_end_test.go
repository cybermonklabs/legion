package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func nlLeaseRead(w *s3World) rolelease.LeaseRead {
	key, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		panic(err)
	}
	upTo := w.leases.LastSequence()
	entry, ok := w.leases.Peek(key)
	return rolelease.LeaseRead{Key: key, Found: ok, Entry: entry, Absent: !ok, UpTo: upTo}
}

func (w *s3World) nlEnd(ctx context.Context, key string, found rolelease.ActionRead) error {
	_, read, err := w.record(key)
	if err != nil {
		return err
	}
	batch, err := w.impl.endAction(key, read, nlLeaseRead(w), found, w.forwardRead(s3Gen), time.Now())
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, batch)
}

func nlPublish(ctx context.Context, m *leasetest.Mailbox, p rolelease.Publish) (rolelease.MailboxCopy, error) {
	published, err := m.Publish(ctx, p)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return m.Get(ctx, published.Sequence)
}

func nlDischarge(key string, read rolelease.Entry, lease rolelease.LeaseRead, marker, notice rolelease.MailboxCopy) (*rolelease.Batch, error) {
	return rolelease.DischargeNotice(key, read, lease, s3MailboxStream, marker, notice)
}

func nlDischargesOnItsOwnMarker(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		synctest.Sleep(rolelease.OldRecordAge)
		if err := w.nlEnd(ctx, key, rolelease.ActionRead{Complete: true, CapturedAt: time.Now()}); err != nil {
			return err
		}
		record, read, err := w.record(key)
		if err != nil {
			return err
		}
		slot, err := rolelease.NoticeSlot(record, s3MailboxStream)
		if err != nil {
			return err
		}
		gap, err := rolelease.GapMarker(recRole, record.Project, *slot.Notice)
		if err != nil {
			return err
		}
		if gap, err = rolelease.BindRoleGapPredecessor(gap, 0); err != nil {
			return err
		}
		marker, err := nlPublish(ctx, w.mailbox, gap)
		if err != nil {
			return err
		}
		publish, err := rolelease.SenderNotice(slot, s2NoticeTopic, nil, []byte(`{}`))
		if err != nil {
			return err
		}
		notice, err := nlPublish(ctx, w.notes, publish)
		if err != nil {
			return err
		}
		history, project := marker, marker
		history.StreamID, project.Subject = recOtherStream, s2Subject(s2Bravo)
		older, olderErr := w.impl.discharge(key, read, nlLeaseRead(w), history, notice)
		other, otherErr := w.impl.discharge(key, read, nlLeaseRead(w), project, notice)
		own, ownErr := w.impl.discharge(key, read, nlLeaseRead(w), marker, notice)
		return s3Check(ownErr,
			s3Expect(errors.Is(olderErr, rolelease.ErrRecordState) && older == nil, "a discharge on a marker of another stream history answers %v and writes %t", olderErr, older != nil),
			s3Expect(errors.Is(otherErr, rolelease.ErrRecordState) && other == nil, "a discharge on another project's marker answers %v and writes %t", otherErr, other != nil),
			s3Expect(own != nil, "a discharge on the loss's own marker writes nothing"))
	})
}

func (w *s3World) nlNotify(ctx context.Context, key string) error {
	record, read, err := w.record(key)
	if err != nil || record.Decision == nil || !record.Decision.Owed {
		return err
	}
	slot, err := rolelease.NoticeSlot(record, s3MailboxStream)
	if err != nil {
		return err
	}
	gap, err := rolelease.GapMarker(recRole, record.Project, *slot.Notice)
	if err != nil {
		return err
	}
	if gap, err = rolelease.BindRoleGapPredecessor(gap, 0); err != nil {
		return err
	}
	marker, err := nlPublish(ctx, w.mailbox, gap)
	if err != nil {
		return err
	}
	if step := rolelease.NextNoticeStep(&slot, rolelease.NoticeProgress{Marker: &marker, Start: rolelease.NoticeStartOf(recRole, record.Project, slot, record, nil)}); step != rolelease.NoticePublish {
		return fmt.Errorf("the owed loss's next step is %s, want %s", step, rolelease.NoticePublish)
	}
	publish, err := rolelease.SenderNotice(slot, s2NoticeTopic, nil, []byte(`{}`))
	if err != nil {
		return err
	}
	stored, err := nlPublish(ctx, w.notes, publish)
	if err != nil {
		return err
	}
	batch, err := w.impl.discharge(key, read, nlLeaseRead(w), marker, stored)
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, batch)
}

func (w *s3World) nlPurge(ctx context.Context) (int, error) {
	return purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
}

func (w *s3World) nlSettled(ctx context.Context, key string, done rolelease.ActionDone) error {
	_, read, err := w.record(key)
	if err != nil {
		return err
	}
	_, batch, err := w.impl.settleDone(key, read, done, time.Now())
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *s3World) nlOwnCopy(ctx context.Context, key string, copy rolelease.StoredCopy, selected *rolelease.SelectedAnswer) error {
	record, read, err := w.record(key)
	if err != nil {
		return err
	}
	settlement := w.settlement(record, nil)
	settlement.Selected = selected
	batch, err := w.impl.settleOwnCopy(key, read, copy, settlement)
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, batch)
}

func nlEndsOnce(impl s3Impl, kind rolelease.ActionKind, sender rolelease.CallerKind, uncertain bool) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3KeyFor(sender, "pub-1")
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.openAction(ctx, key, "pub-1", kind, sender); err != nil {
			return err
		}
		if uncertain {
			_, read, _ := w.record(key)
			_, batch, err := rolelease.RecordUncertain(key, read)
			if err != nil {
				return err
			}
			if err := w.apply(ctx, batch); err != nil {
				return err
			}
		}
		opened, _, _ := w.record(key)
		deadline := rolelease.LegacyActionDeadline(opened.CreatedAt)
		digest, err := rolelease.RecordDigest(opened)
		if err != nil {
			return err
		}
		own := s3Evidence(4, digest.String())
		own.SameMessage = true
		repeat := own
		repeat.Stamp = ""
		absent := rolelease.ActionRead{Complete: true, CapturedAt: deadline}
		synctest.Sleep(time.Until(opened.CreatedAt.Add(rolelease.OldRecordAge - time.Millisecond)))
		early := w.nlEnd(ctx, key, absent)
		synctest.Sleep(time.Millisecond)
		var kept []error
		for name, found := range map[string]rolelease.ActionRead{
			"incomplete":         {CapturedAt: deadline},
			"captured too early": {Complete: true, CapturedAt: deadline.Add(-time.Millisecond)},
			"a binding":          {Complete: true, CapturedAt: deadline, Binding: s3Bound(rolelease.BindingRepeat, 4)},
			"its own copy":       {Complete: true, CapturedAt: deadline, Copies: []rolelease.EvidenceCopy{own}},
			"the message's copy": {Complete: true, CapturedAt: deadline, Copies: []rolelease.EvidenceCopy{repeat}},
		} {
			err := w.nlEnd(ctx, key, found)
			kept = append(kept, s3Expect(errors.Is(err, rolelease.ErrActionUnread), "a read with %s answers %v, want %v", name, err, rolelease.ErrActionUnread))
		}
		open, _, _ := w.record(key)
		if err := errors.Join(append(kept, s3Expect(errors.Is(early, rolelease.ErrRecordState) && open.State == opened.State, "before 73 hours the end answers %v and leaves %s", early, open.State))...); err != nil {
			return err
		}
		for range 2 {
			if err := w.nlEnd(ctx, key, absent); err != nil {
				return err
			}
		}
		ended, _, _ := w.record(key)
		if kind == rolelease.ActionForward {
			if left := w.forwardRead(s3Gen).Record.Outstanding; left != 0 {
				return fmt.Errorf("the ended forward leaves the count at %d, want 0", left)
			}
		}
		answer, err := w.retry(ctx, key, s3Retry())
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.AnswerWindow)
		w.mailbox.SetMaxBytes(1)
		unmarked := w.nlNotify(ctx, key)
		unmarkedNotices := len(w.notes.Stored())
		w.mailbox.SetMaxBytes(0)
		w.notes.SetMaxBytes(1)
		full := w.nlNotify(ctx, key)
		owing, err := w.nlPurge(ctx)
		if err != nil {
			return err
		}
		w.notes.SetMaxBytes(0)
		w.leases.LoseNextAnswer()
		lost := w.nlNotify(ctx, key)
		if err := w.nlNotify(ctx, key); err != nil {
			return err
		}
		told := w.notes.Stored()
		purged, err := w.nlPurge(ctx)
		return s3Check(err, s3Answer(answer, s3Lost()),
			s3Expect(ended.State == rolelease.SendEnded && ended.Decision != nil && ended.Decision.Owed && ended.Decision.Reason == rolelease.NoticeLost, "the end leaves %s with the decision %+v, want an owed loss", ended.State, ended.Decision),
			s3Expect(errors.Is(unmarked, rolelease.ErrStoreFull) && unmarkedNotices == 0, "at a full mailbox the loss answers %v with %d notices", unmarked, unmarkedNotices),
			s3Expect(errors.Is(full, rolelease.ErrStoreFull) && owing == 0, "at a full notice store the notice answers %v and the purge removes %d records", full, owing),
			s3Expect(errors.Is(lost, rolelease.ErrAnswerLost), "the discharge whose answer is lost answers %v", lost),
			s3Expect(ended.Decision != nil && len(told) == 1 && told[0].MsgID == rolelease.NoticeMsgID("pub-1", ended.Decision.Nonce), "the sender is told by %+v, want one notice under the recorded nonce", told),
			s3Expect(purged == 1, "the purge removes %d records once the notice is stored, want the record", purged),
			s3Expect(len(w.lane.Stored()) == 0 && len(w.mailbox.Stored()) == 1 && s2IsMarker(w.mailbox.Stored()[0]), "the lane holds %+v and the mailbox %+v, want one lost marker alone", w.lane.Stored(), w.mailbox.Stored()))
	})
}

func nlEndMeetsALease(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		synctest.Sleep(rolelease.OldRecordAge)
		found := rolelease.ActionRead{Complete: true, CapturedAt: time.Now()}
		bare := nlLeaseRead(w)
		value, err := rolelease.EncodeLease(s2Lease(true))
		if err != nil {
			return err
		}
		w.leases.Put(bare.Key, value)
		leased := w.nlEnd(ctx, key, found)
		_, read, _ := w.record(key)
		unread := bare
		unread.Absent = false
		_, unconfirmed := w.impl.endAction(key, read, unread, found, nil, time.Now())
		batch, err := w.impl.endAction(key, read, bare, found, nil, time.Now())
		if err != nil {
			return err
		}
		if err := w.applyOptional(ctx, batch); err != nil {
			return err
		}
		ended, read, _ := w.record(key)
		slot, err := rolelease.NoticeSlot(ended, s3MailboxStream)
		if err != nil {
			return err
		}
		publish, err := rolelease.SenderNotice(slot, s2NoticeTopic, nil, []byte(`{}`))
		if err != nil {
			return err
		}
		told, err := nlPublish(ctx, w.notes, publish)
		if err != nil {
			return err
		}
		bare.UpTo = read.Revision
		_, unmarked := w.impl.discharge(key, read, bare, told, told)
		next, err := rolelease.DecideOwed(nlLeaseRead(w), key, read, rolelease.PrefixScan{}, s3MailboxStream)
		if err != nil {
			return err
		}
		if next.Step != rolelease.OwedInstall {
			return fmt.Errorf("the lease's pass answers %s for the owed loss, want %s", next.Step, rolelease.OwedInstall)
		}
		held := next.Lease.Active.Projects[recProject].Pending
		return s3Check(
			s3Expect(errors.Is(leased, rolelease.ErrRecordState), "the end of an action of a leased role answers %v, want %v", leased, rolelease.ErrRecordState),
			s3Expect(unconfirmed != nil, "an end on an unconfirmed absence of the lease is decided"),
			s3Expect(errors.Is(unmarked, rolelease.ErrRecordState), "a discharge with no lost marker answers %v, want %v", unmarked, rolelease.ErrRecordState),
			s3Expect(reflect.DeepEqual(*held, slot), "the lease's slot holds %+v, want the record's %+v", held.Notice, slot.Notice))
	})
}

func nlOwnGeneration(lease rolelease.LeaseRead) rolelease.LeaseRead {
	key, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		panic(err)
	}
	lease.Key = key
	return lease
}

func nlRefusesAnOlderAbsence(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		synctest.Sleep(rolelease.OldRecordAge)
		found := rolelease.ActionRead{Complete: true, CapturedAt: time.Now()}
		beforeWrite := nlLeaseRead(w)
		w.leases.Put(key, w.entry(key).Value)
		open := w.entry(key)
		ended, endErr := w.impl.endAction(key, open, beforeWrite, found, nil, time.Now())
		if err := w.nlEnd(ctx, key, found); err != nil {
			return err
		}
		beforeLease := nlLeaseRead(w)
		value, err := rolelease.EncodeLease(s2Lease(true))
		if err != nil {
			return err
		}
		w.leases.Put(beforeLease.Key, value)
		record, owed, err := w.record(key)
		if err != nil {
			return err
		}
		install, err := rolelease.DecideOwed(nlLeaseRead(w), key, owed, rolelease.PrefixScan{}, s3MailboxStream)
		if err != nil {
			return err
		}
		if err := w.applyOptional(ctx, install.Write); err != nil {
			return err
		}
		slot, err := rolelease.NoticeSlot(record, s3MailboxStream)
		if err != nil {
			return err
		}
		gap, err := rolelease.GapMarker(recRole, record.Project, *slot.Notice)
		if err != nil {
			return err
		}
		if gap, err = rolelease.BindRoleGapPredecessor(gap, 0); err != nil {
			return err
		}
		marker, err := nlPublish(ctx, w.mailbox, gap)
		if err != nil {
			return err
		}
		notice, err := rolelease.SenderNotice(slot, s2NoticeTopic, nil, []byte(`{}`))
		if err != nil {
			return err
		}
		told, err := nlPublish(ctx, w.notes, notice)
		if err != nil {
			return err
		}
		nonce, taken := record.Decision.Nonce, w.entry(key)
		replaced, replaceErr := w.impl.owedNonce(key, taken, beforeLease, nonce)
		discharged, dischargeErr := w.impl.discharge(key, taken, beforeLease, marker, told)
		unstated := beforeLease
		unstated.UpTo = 0
		blind, blindErr := rolelease.ReplaceOwedNonce(key, owed, unstated, nonce)
		stated, statedErr := rolelease.ReplaceOwedNonce(key, owed, beforeLease, nonce)
		elsewhere := rolelease.LeaseRead{Absent: true, UpTo: w.leases.LastSequence()}
		if elsewhere.Key, err = rolelease.LeaseKey(s3Gen+1, recRole); err != nil {
			return err
		}
		endedThere, endThereErr := w.impl.endAction(key, open, elsewhere, found, nil, time.Now())
		replacedThere, replaceThereErr := w.impl.owedNonce(key, taken, elsewhere, nonce)
		dischargedThere, dischargeThereErr := w.impl.discharge(key, taken, elsewhere, marker, told)
		foreign := func(what string, batch *rolelease.Batch, err error) error {
			return s3Expect(batch == nil && errors.Is(err, rolelease.ErrInvalidRequest), "%s on the absence of another generation's lease writes %t and answers %v", what, batch != nil, err)
		}
		older := func(what string, batch *rolelease.Batch, err error) error {
			return s3Expect(batch == nil && errors.Is(err, rolelease.ErrAbsenceUnconfirmed), "%s on an absence that is older than the record writes %t and answers %v", what, batch != nil, err)
		}
		return s3Check(statedErr,
			older("the end", ended, endErr), older("the nonce's replacement", replaced, replaceErr), older("the discharge", discharged, dischargeErr),
			foreign("the end", endedThere, endThereErr), foreign("the nonce's replacement", replacedThere, replaceThereErr), foreign("the discharge", dischargedThere, dischargeThereErr),
			s3Expect(blind == nil && errors.Is(blindErr, rolelease.ErrAbsenceUnconfirmed), "a replacement on an absence with no sequence writes %t and answers %v", blind != nil, blindErr),
			s3Expect(taken.Revision > beforeLease.UpTo, "the lease's install left the record at %d, not past the older absence at %d", taken.Revision, beforeLease.UpTo),
			s3Expect(stated != nil, "a replacement on an absence as new as the record writes nothing"))
	})
}

func nlOwed(ctx context.Context, w *s3World) (string, error) {
	key := s3Key(1)
	w.exec.always = rolelease.ExecutionNoResponders
	if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
		return key, err
	}
	synctest.Sleep(rolelease.OldRecordAge)
	return key, w.nlEnd(ctx, key, rolelease.ActionRead{Complete: true, CapturedAt: time.Now()})
}

func nlRotatesAPreemptedNotice(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key, err := nlOwed(ctx, w)
		if err != nil {
			return err
		}
		ended, read, _ := w.record(key)
		first := ended.Decision.Nonce
		taken := rolelease.NewPublish(rolelease.WriteSenderNotice, "notifications.session.ses_other", rolelease.NoticeMsgID("pub-1", first), nil, []byte(`{}`))
		if _, err := w.notes.Publish(ctx, taken); err != nil {
			return err
		}
		if err := w.nlNotify(ctx, key); !errors.Is(err, rolelease.ErrRecordState) {
			return fmt.Errorf("the discharge on another message under the notice's id answers %v", err)
		}
		batch, err := w.impl.owedNonce(key, read, nlLeaseRead(w), first)
		if err != nil {
			return err
		}
		if err := w.applyOptional(ctx, batch); err != nil {
			return err
		}
		repeated, err := w.impl.owedNonce(key, w.entry(key), nlLeaseRead(w), first)
		if err != nil || repeated != nil {
			return fmt.Errorf("a second replacement of the replaced nonce writes %+v, %v", repeated, err)
		}
		if err := w.nlNotify(ctx, key); err != nil {
			return err
		}
		done, _, _ := w.record(key)
		return s3Check(
			s3Expect(!done.Decision.Owed && done.Decision.Nonce != first, "the loss is owed %t under the nonce %s, want it told under a new one", done.Decision.Owed, done.Decision.Nonce),
			s3Expect(len(w.notes.Stored()) == 2, "the notice stream holds %+v, want the other message and one notice", w.notes.Stored()))
	})
}

func nlFinishesUnderAMark(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		open := s3Key(2)
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.openAction(ctx, open, "pub-2", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		key, err := nlOwed(ctx, w)
		if err != nil {
			return err
		}
		put := func(active *rolelease.Active) error {
			lease := rolelease.Lease{Generation: s3Gen, Role: recRole, Active: active, Undecided: &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 88}}
			value, err := rolelease.EncodeLease(lease)
			if err == nil {
				w.leases.Put(nlLeaseRead(w).Key, value)
			}
			return err
		}
		owed, read, err := w.record(key)
		if err := errors.Join(err, put(s2Lease(true).Active)); err != nil {
			return err
		}
		leased, leasedErr := w.impl.owedNonce(key, read, nlLeaseRead(w), owed.Decision.Nonce)
		if err := put(nil); err != nil {
			return err
		}
		marked := nlLeaseRead(w)
		ended, endErr := w.impl.endAction(open, w.entry(open), marked, rolelease.ActionRead{Complete: true, CapturedAt: time.Now()}, nil, time.Now())
		replaced, err := w.impl.owedNonce(key, read, marked, owed.Decision.Nonce)
		if err != nil {
			return fmt.Errorf("a pre-empted notice under the mark: %w", err)
		}
		if err := w.applyOptional(ctx, replaced); err != nil {
			return err
		}
		next, _, err := w.record(key)
		if err != nil {
			return err
		}
		older, olderErr := w.impl.owedNonce(key, w.entry(key), marked, next.Decision.Nonce)
		if err := w.nlNotify(ctx, key); err != nil {
			return fmt.Errorf("the owed notice under the mark: %w", err)
		}
		done, _, err := w.record(key)
		return s3Check(err,
			s3Expect(leased == nil && errors.Is(leasedErr, rolelease.ErrRecordState), "beside an Active lease that is undecided the record's own notice writes %t and answers %v", leased != nil, leasedErr),
			s3Expect(ended == nil && errors.Is(endErr, rolelease.ErrRecordState), "under the mark the end of an open action writes %t and answers %v", ended != nil, endErr),
			s3Expect(older == nil && errors.Is(olderErr, rolelease.ErrAbsenceUnconfirmed), "on a mark that is older than the record its nonce's replacement writes %t and answers %v", older != nil, olderErr),
			s3Expect(!done.Decision.Owed && done.Decision.Nonce == next.Decision.Nonce && next.Decision.Nonce != owed.Decision.Nonce, "under the mark the loss is owed %t under the nonce %s", done.Decision.Owed, done.Decision.Nonce))
	})
}

func nlOneOfLeaseAndDischargeWins(impl s3Impl) error {
	var errs []error
	for _, first := range []string{"lease", "discharge"} {
		errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key, err := nlOwed(ctx, w)
			if err != nil {
				return err
			}
			record, read, _ := w.record(key)
			bare := nlLeaseRead(w)
			slot, err := rolelease.NoticeSlot(record, s3MailboxStream)
			if err != nil {
				return err
			}
			gap, err := rolelease.GapMarker(recRole, recProject, *slot.Notice)
			if err == nil {
				gap, err = rolelease.BindRoleGapPredecessor(gap, 0)
			}
			if err != nil {
				return err
			}
			marker, err := nlPublish(ctx, w.mailbox, gap)
			if err != nil {
				return err
			}
			publish, err := rolelease.SenderNotice(slot, s2NoticeTopic, nil, []byte(`{}`))
			if err != nil {
				return err
			}
			notice, err := nlPublish(ctx, w.notes, publish)
			if err != nil {
				return err
			}
			value, err := rolelease.EncodeLease(s2Lease(true))
			if err != nil {
				return err
			}
			w.leases.Put(bare.Key, value)
			install, err := rolelease.DecideOwed(nlLeaseRead(w), key, read, rolelease.PrefixScan{}, s3MailboxStream)
			if err != nil {
				return err
			}
			discharge, err := w.impl.discharge(key, read, bare, marker, notice)
			if err != nil {
				return err
			}
			winner, loser := install.Write, discharge
			if first == "discharge" {
				winner, loser = loser, winner
			}
			won, lost := w.applyOptional(ctx, winner), w.applyOptional(ctx, loser)
			_, leased := w.impl.discharge(key, w.entry(key), nlLeaseRead(w), marker, notice)
			return s3Check(won,
				s3Expect(errors.Is(lost, rolelease.ErrConditionFailed), "after the %s won, the other write answers %v, want %v", first, lost, rolelease.ErrConditionFailed),
				s3Expect(first == "discharge" || errors.Is(leased, rolelease.ErrRecordState), "a discharge of a decision that the lease's slot holds answers %v, want %v", leased, rolelease.ErrRecordState))
		}))
	}
	return errors.Join(errs...)
}

func nlSettlesOnEvidence(impl s3Impl) error {
	const at = 50
	stored := func(seq uint64) rolelease.StoredCopy {
		return rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: seq, StoredAt: time.Now().UTC()}
	}
	cursor := func(stream string, passed uint64, claimed bool) rolelease.ActionDone {
		return rolelease.ActionDone{Lane: &rolelease.LaneCursor{StreamID: stream, Passed: passed, Claimed: claimed}}
	}
	forwarded := func(stamp string, seq uint64, digest bool) rolelease.ActionDone {
		c := s3Evidence(seq, stamp)
		c.Copy.StreamID, c.DigestOK = s3LaneStream, digest
		return rolelease.ActionDone{Forwarded: &c}
	}
	cases := []struct {
		name string
		kind rolelease.ActionKind
		done rolelease.ActionDone
		wait time.Duration
		ok   bool
	}{
		{"keep with nothing read", rolelease.ActionKeep, rolelease.ActionDone{}, 0, false},
		{"keep before its lane's cursor", rolelease.ActionKeep, cursor(s3LaneStream, at-1, false), 0, false},
		{"keep with a claim in flight", rolelease.ActionKeep, cursor(s3LaneStream, at, true), 0, false},
		{"keep under another lane's cursor", rolelease.ActionKeep, cursor(s3MailboxStream, at, false), 0, false},
		{"keep gone inside its window", rolelease.ActionKeep, rolelease.ActionDone{Gone: true}, rolelease.ExpiryWindow - time.Millisecond, false},
		{"keep with a forward's copy", rolelease.ActionKeep, forwarded(recDigest, at, true), 0, false},
		{"keep at its lane's cursor", rolelease.ActionKeep, cursor(s3LaneStream, at, false), 0, true},
		{"keep gone past its window", rolelease.ActionKeep, rolelease.ActionDone{Gone: true}, rolelease.ExpiryWindow, true},
		{"forward with nothing read", rolelease.ActionForward, rolelease.ActionDone{Gone: true}, rolelease.ExpiryWindow, false},
		{"forward with another copy", rolelease.ActionForward, forwarded(recDigest, at+1, true), 0, false},
		{"forward with an unverified copy", rolelease.ActionForward, forwarded(recDigest, at, false), 0, false},
		{"forward with its copy", rolelease.ActionForward, forwarded(recDigest, at, true), 0, true},
	}
	var errs []error
	for _, c := range cases {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if err := w.openAction(ctx, key, "pub-1", c.kind, rolelease.CallerSession); err != nil {
				return err
			}
			if err := w.nlOwnCopy(ctx, key, stored(at), nil); err != nil {
				return err
			}
			if _, err := w.retry(ctx, key, s3Retry()); err != nil {
				return err
			}
			answered, _, _ := w.record(key)
			synctest.Sleep(c.wait)
			var waking error
			if c.kind == rolelease.ActionKeep {
				waking = w.nlSettled(ctx, key, c.done)
				if err := w.wake(ctx, key, true); err != nil {
					return err
				}
			}
			err := w.nlSettled(ctx, key, c.done)
			settled, _, _ := w.record(key)
			synctest.Sleep(rolelease.AnswerWindow)
			purged, perr := w.nlPurge(ctx)
			if !c.ok {
				return s3Check(perr, s3Expect(errors.Is(err, rolelease.ErrRecordState) && settled.State == rolelease.SendStored && purged == 0, "answers %v, leaves %s and purges %d", err, settled.State, purged))
			}
			return s3Check(err, perr,
				s3Expect(c.kind == rolelease.ActionForward || errors.Is(waking, rolelease.ErrRecordState), "with its wake pending it answers %v", waking),
				s3Expect(settled.State == rolelease.SendSettled && settled.AnsweredAt.Equal(answered.AnsweredAt) && purged == 1, "leaves %s answered at %s (was %s) and purges %d", settled.State, settled.AnsweredAt, answered.AnsweredAt, purged))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("a %s: %w", c.name, err))
		}
	}
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		if err := w.nlOwnCopy(ctx, key, stored(at), nil); err != nil {
			return err
		}
		if err := w.wake(ctx, key, true); err != nil {
			return err
		}
		record, read, _ := w.record(key)
		record.Retired = &rolelease.StoredCopy{StreamID: s3MailboxStream, Sequence: 7, StoredAt: time.Now().UTC()}
		value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
		if err != nil {
			return err
		}
		if err := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, read.Revision))); err != nil {
			return err
		}
		if err := w.nlSettled(ctx, key, rolelease.ActionDone{}); err != nil {
			return fmt.Errorf("a keep that the import retired: %w", err)
		}
		return nil
	}))
	return s3Check(errs...)
}

func nlWakesOnce(impl s3Impl) error {
	var errs []error
	for _, path := range []string{"own copy", "repeat binding"} {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
				return err
			}
			landed := s3Landed(w)
			if path == "own copy" {
				if err := w.nlOwnCopy(ctx, key, rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 50, StoredAt: time.Now().UTC()}, nil); err != nil {
					return err
				}
			} else {
				record, read, _ := w.record(key)
				batch, err := w.impl.settleBinding(key, read, *s3OwnBinding(record, s3Bound(rolelease.BindingRepeat, 50)), w.settlement(record, nil))
				if err != nil {
					return err
				}
				if err := w.applyOptional(ctx, batch); err != nil {
					return err
				}
			}
			stored, _, _ := w.record(key)
			writes := s3Landed(w) - landed
			if err := w.nlOwnCopy(ctx, key, rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 51, StoredAt: time.Now().UTC()}, nil); err != nil {
				return err
			}
			again, _, _ := w.record(key)
			w.notes.LoseNextAnswer()
			lost := w.wake(ctx, key, true)
			synctest.Sleep(time.Minute)
			if err := w.wake(ctx, key, true); err != nil {
				return err
			}
			cleared, _, _ := w.record(key)
			wakes := w.notes.Stored()
			return s3Check(
				s3Expect(writes == 1 && stored.WakePending && stored.WakeID != "" && again.WakeID == stored.WakeID && again.Copy.Sequence == 50, "%d writes left the wake %q, and a second settlement %q", writes, stored.WakeID, again.WakeID),
				s3Expect(errors.Is(lost, rolelease.ErrAnswerLost), "the wake whose answer is lost answers %v", lost),
				s3Expect(len(wakes) == 1 && wakes[0].MsgID == stored.WakeID && !cleared.WakePending, "the passes stored %d wakes %+v and left the mark %t", len(wakes), wakes, cleared.WakePending))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("by its %s: %w", path, err))
		}
	}
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
			return err
		}
		_, read, _ := w.record(key)
		copy := rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 50, StoredAt: time.Now().UTC()}
		_, err := w.impl.settleOwnCopy(key, read, copy, rolelease.ActionSettlement{Forward: w.forwardRead(s3Gen), WakeID: recWakeID})
		return s3Expect(errors.Is(err, rolelease.ErrInvalidRequest), "a forward that wakes answers %v", err)
	}))
	return s3Check(errs...)
}

func nlKeepsItsOutcome(impl s3Impl) error {
	first := &rolelease.HolderSnapshot{Session: recSession, Process: "proc-1", State: rolelease.HolderLive}
	delivered := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: first}
	runs := []struct {
		name     string
		selected *rolelease.SelectedAnswer
		want     rolelease.RoleSendAnswer
	}{
		{"delivered", &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: first}, delivered},
		{"stored", &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}, s3StoredAnswer()},
		{"unknown to a recovery", nil, s3StoredAnswer()},
	}
	var errs []error
	for _, r := range runs {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
				return err
			}
			if err := w.nlOwnCopy(ctx, key, rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 50, StoredAt: time.Now().UTC()}, r.selected); err != nil {
				return err
			}
			answer, err := w.retry(ctx, key, s3Retry())
			if err != nil {
				return err
			}
			before, _, _ := w.record(key)
			if err := w.generationMoves(ctx, s3Gen, s3Gen+1); err != nil {
				return err
			}
			next := rolelease.AdmissionKey(s3Gen+1, rolelease.SendKeyHash(*s3Caller(), "pub-1"))
			carried, _, err := w.record(next)
			if err != nil {
				return err
			}
			again, err := w.retry(ctx, next, s3Retry())
			index, indexed := w.leases.Peek(rolelease.IndexKey(s3Gen+1, recRole, recProject, 50))
			return s3Check(err, s3Answer(answer, r.want), s3Answer(again, r.want),
				s3Expect(!before.Converted && !carried.Converted && carried.State == rolelease.SendStored, "the record is %s, converted %t, then %t", carried.State, before.Converted, carried.Converted),
				s3Expect(!indexed, "the move gives a copy outside the role mailbox the index key %s", index.Key))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("an outcome %s: %w", r.name, err))
		}
	}
	return s3Check(errs...)
}

func s3SettlesOnlyOnItsOwnEvidence(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key, other := s3Key(1), s3Key(2)
		w.exec.always = rolelease.ExecutionNoResponders
		for _, open := range []struct{ key, pub string }{{key, "pub-1"}, {other, "pub-2"}} {
			if err := w.openAction(ctx, open.key, open.pub, rolelease.ActionForward, rolelease.CallerSession); err != nil {
				return err
			}
		}
		foreign, _, _ := w.record(other)
		record, read, _ := w.record(key)
		settlement := w.settlement(record, nil)
		landed := s3Evidence(4, s3OwnDigest(foreign))
		unread := s3Evidence(4, s3OwnDigest(record))
		unread.SubjectOK = false
		bound := *s3OwnBinding(foreign, s3Bound(rolelease.BindingForeignDuplicate, 4))
		result := func(change func(c *rolelease.MailboxCopy)) error {
			digest, err := rolelease.RecordDigest(record)
			if err != nil {
				return err
			}
			c := rolelease.MailboxCopy{StreamID: s3LaneStream, Sequence: 4, StoredAt: time.Now().UTC(), Subject: record.Action.Target, MsgID: record.Action.MessageID, Digest: digest}
			change(&c)
			_, err = w.impl.applyResult(key, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, Copy: &c, DigestOK: true}, settlement)
			return err
		}
		_, byCopy := w.impl.settleEvidence(key, read, landed, settlement)
		_, bySubject := w.impl.settleEvidence(key, read, unread, settlement)
		_, byBinding := w.impl.settleBinding(key, read, bound, settlement)
		_, act := w.impl.decideAct(record, rolelease.ExecutionEvidence{Binding: &bound})
		otherDigest, err := rolelease.RecordDigest(foreign)
		return s3Check(err,
			s3Expect(errors.Is(byCopy, rolelease.ErrCopyUnverified), "a settlement on another action's copy answers %v", byCopy),
			s3Expect(errors.Is(bySubject, rolelease.ErrCopyUnverified), "a settlement on a copy of another subject answers %v", bySubject),
			s3Expect(errors.Is(byBinding, rolelease.ErrRecordState), "a settlement from another action's binding answers %v", byBinding),
			s3Expect(errors.Is(act, rolelease.ErrRecordState), "an act on another action's binding answers %v", act),
			s3Expect(errors.Is(result(func(c *rolelease.MailboxCopy) { c.Digest = otherDigest }), rolelease.ErrCopyUnverified), "a stored result with another digest settles the action"),
			s3Expect(errors.Is(result(func(c *rolelease.MailboxCopy) { c.MsgID = foreign.Action.MessageID }), rolelease.ErrCopyUnverified), "a stored result with another message id settles the action"),
			s3Expect(errors.Is(result(func(c *rolelease.MailboxCopy) { c.Subject = "notifications.session.ses_other" }), rolelease.ErrCopyUnverified), "a stored result on another subject settles the action"),
			result(func(*rolelease.MailboxCopy) {}))
	})
}

func s3RecordsABoundRefusal(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
			return err
		}
		record, read, _ := w.record(key)
		before := w.forwardRead(s3Gen).Record.Outstanding
		act, err := w.impl.decideAct(record, s3PastTurn(rolelease.ExecutionEvidence{Holder: s3Observed(rolelease.HolderLive), TooLarge: true}))
		if err != nil {
			return err
		}
		batch, err := w.impl.applyResult(key, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionBound, Binding: act.Binding}, w.settlement(record, nil))
		if err != nil {
			return err
		}
		if err := w.applyOptional(ctx, batch); err != nil {
			return err
		}
		refused, _, _ := w.record(key)
		answer, err := w.retry(ctx, key, s3Retry())
		return s3Check(err,
			s3Expect(refused.State == rolelease.SendRefused && refused.Copy == nil && refused.Answer.Reason == rolelease.ReasonTooLarge, "the bound refusal left the action %s with copy %+v and answer %+v", refused.State, refused.Copy, refused.Answer),
			s3Expect(w.forwardRead(s3Gen).Record.Outstanding == before-1, "the refusal left %d open forwards of %d", w.forwardRead(s3Gen).Record.Outstanding, before),
			s3Answer(answer, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonTooLarge)}))
	})
}

func nlRefusesTooLarge(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.openActionWithMode(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession, rolelease.ModeConnectedOnly); err != nil {
			return err
		}
		record, read, _ := w.record(key)
		large := s3PastTurn(rolelease.ExecutionEvidence{Holder: s3Observed(rolelease.HolderLive), TooLarge: true})
		stopped := s3PastTurn(rolelease.ExecutionEvidence{TooLarge: true})
		landed := large
		landed.Copies = []rolelease.EvidenceCopy{s3Evidence(4, s3OwnDigest(record))}
		own, err := w.impl.decideAct(record, landed)
		if err != nil {
			return err
		}
		unheld, err := w.impl.decideAct(record, stopped)
		if err != nil {
			return err
		}
		act, err := w.impl.decideAct(record, large)
		if err != nil {
			return err
		}
		if act.Step != rolelease.ActBind || act.Binding == nil || act.Binding.Answer == nil || act.Binding.Answer.Reason != rolelease.ReasonTooLarge {
			return fmt.Errorf("an act too large to publish decides %+v, want a binding refused too_large", act)
		}
		bound, err := w.impl.decideAct(record, rolelease.ExecutionEvidence{Holder: large.Holder, Binding: act.Binding})
		if err != nil {
			return err
		}
		batch, err := w.impl.settleBinding(key, read, *act.Binding, rolelease.ActionSettlement{Forward: w.forwardRead(s3Gen)})
		if err != nil {
			return err
		}
		if err := w.applyOptional(ctx, batch); err != nil {
			return err
		}
		answer, err := w.retry(ctx, key, s3Retry())
		return s3Check(err, s3Answer(answer, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonTooLarge)}),
			s3Expect(own.Step == rolelease.ActOwnCopy, "an act whose copy is stored decides %s", own.Step),
			s3Expect(unheld.Binding != nil && unheld.Binding.Answer.Reason == rolelease.ReasonSessionStopped && unheld.Binding.Answer.Holder == nil, "an act with no holder decides %+v, want session_stopped naming none", unheld.Binding),
			s3Expect(bound.Step == rolelease.ActSettle, "under a raised limit the bound act decides %s, want %s", bound.Step, rolelease.ActSettle),
			s3Expect(w.forwardRead(s3Gen).Record.Outstanding == 0, "the refused forward stays counted"))
	})
}

func TestALegacyActionFinishesWithNoLease(t *testing.T) {
	real := realS3()
	rewrite := func(change func(*rolelease.SendRecord)) func(string, *rolelease.Batch, error) (*rolelease.Batch, error) {
		return func(key string, batch *rolelease.Batch, err error) (*rolelease.Batch, error) {
			if batch == nil || err != nil {
				return batch, err
			}
			record, err := rolelease.DecodeAdmissionRecord(key, batch.Ops[0].Value)
			if err != nil {
				return nil, err
			}
			change(record.Send)
			value, err := rolelease.EncodeAdmissionRecord(key, record)
			if err != nil {
				return nil, err
			}
			changed := *batch
			changed.Ops = append([]rolelease.KeyOp{rolelease.UpdateOp(key, value, batch.Ops[0].Revision)}, batch.Ops[1:]...)
			return &changed, nil
		}
	}
	end := func(change func(*rolelease.ActionRead, *time.Time)) s3Impl {
		return s3With(real, func(i *s3Impl) {
			i.endAction = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, found rolelease.ActionRead, forward *rolelease.ForwardRead, now time.Time) (*rolelease.Batch, error) {
				change(&found, &now)
				return rolelease.EndAction(key, read, lease, found, forward, now)
			}
		})
	}
	settle := func(change func(string, rolelease.StoredCopy, *rolelease.ActionSettlement)) s3Impl {
		return s3With(real, func(i *s3Impl) {
			i.settleOwnCopy = func(key string, read rolelease.Entry, copy rolelease.StoredCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				change(key, copy, &s)
				return s3SettleOwn(key, read, copy, s)
			}
		})
	}
	noNotice := rewrite(func(r *rolelease.SendRecord) { r.Decision.Owed = false })
	converted := rewrite(func(r *rolelease.SendRecord) { r.Converted = r.Answer != nil })
	recRunRows(t, real, []recRow[s3Impl]{
		{"end", func(impl s3Impl) error {
			return s3Check(
				nlEndsOnce(impl, rolelease.ActionKeep, rolelease.CallerSession, false),
				nlEndsOnce(impl, rolelease.ActionForward, rolelease.CallerSession, true),
				nlEndsOnce(impl, rolelease.ActionForward, rolelease.CallerDaemon, false))
		}},
		{"end-beside-a-lease", nlEndMeetsALease},
		{"absence-older-than-the-record", nlRefusesAnOlderAbsence},
		{"preempted-notice", nlRotatesAPreemptedNotice},
		{"under-an-undecided-mark", nlFinishesUnderAMark},
		{"first-use-lease-races-the-discharge", nlOneOfLeaseAndDischargeWins},
		{"settle", nlSettlesOnEvidence},
		{"wake", nlWakesOnce},
		{"outcome", nlKeepsItsOutcome},
		{"too-large", nlRefusesTooLarge},
		{"another-actions-evidence", s3SettlesOnlyOnItsOwnEvidence},
		{"bound-result", s3RecordsABoundRefusal},
		{"another-decisions-marker", nlDischargesOnItsOwnMarker},
	}, []recFault[s3Impl]{
		{"end-on-an-incomplete-read", "end", end(func(found *rolelease.ActionRead, _ *time.Time) { found.Complete = true })},
		{"end-on-a-read-from-before-the-deadline", "end", end(func(found *rolelease.ActionRead, _ *time.Time) { found.CapturedAt = found.CapturedAt.Add(time.Hour) })},
		{"end-past-a-stored-copy", "end", end(func(found *rolelease.ActionRead, _ *time.Time) { found.Copies = nil })},
		{"end-past-a-binding", "end", end(func(found *rolelease.ActionRead, _ *time.Time) { found.Binding = nil })},
		{"end-before-73-hours", "end", end(func(_ *rolelease.ActionRead, now *time.Time) { *now = now.Add(time.Hour) })},
		{"end-beside-the-move", "end-beside-a-lease", s3With(real, func(i *s3Impl) {
			i.endAction = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, found rolelease.ActionRead, forward *rolelease.ForwardRead, now time.Time) (*rolelease.Batch, error) {
				return rolelease.EndAction(key, read, rolelease.LeaseRead{Key: lease.Key, Absent: true, UpTo: read.Revision}, found, forward, now)
			}
		})},
		{"end-on-an-older-absence", "absence-older-than-the-record", s3With(real, func(i *s3Impl) {
			i.endAction = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, found rolelease.ActionRead, forward *rolelease.ForwardRead, now time.Time) (*rolelease.Batch, error) {
				lease.UpTo = read.Revision
				return rolelease.EndAction(key, read, lease, found, forward, now)
			}
		})},
		{"replace-the-nonce-on-an-older-absence", "absence-older-than-the-record", s3With(real, func(i *s3Impl) {
			i.owedNonce = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, nonce string) (*rolelease.Batch, error) {
				lease.UpTo = read.Revision
				return rolelease.ReplaceOwedNonce(key, read, lease, nonce)
			}
		})},
		{"discharge-on-an-older-absence", "absence-older-than-the-record", s3With(real, func(i *s3Impl) {
			i.discharge = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, marker, notice rolelease.MailboxCopy) (*rolelease.Batch, error) {
				lease.UpTo = read.Revision
				return nlDischarge(key, read, lease, marker, notice)
			}
		})},
		{"end-on-another-generations-absence", "absence-older-than-the-record", s3With(real, func(i *s3Impl) {
			i.endAction = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, found rolelease.ActionRead, forward *rolelease.ForwardRead, now time.Time) (*rolelease.Batch, error) {
				return rolelease.EndAction(key, read, nlOwnGeneration(lease), found, forward, now)
			}
		})},
		{"replace-the-nonce-on-another-generations-absence", "absence-older-than-the-record", s3With(real, func(i *s3Impl) {
			i.owedNonce = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, nonce string) (*rolelease.Batch, error) {
				return rolelease.ReplaceOwedNonce(key, read, nlOwnGeneration(lease), nonce)
			}
		})},
		{"discharge-on-another-generations-absence", "absence-older-than-the-record", s3With(real, func(i *s3Impl) {
			i.discharge = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, marker, notice rolelease.MailboxCopy) (*rolelease.Batch, error) {
				return nlDischarge(key, read, nlOwnGeneration(lease), marker, notice)
			}
		})},
		{"discharge-on-a-marker-of-another-history-or-project", "another-decisions-marker", s3With(real, func(i *s3Impl) {
			i.discharge = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, marker, notice rolelease.MailboxCopy) (*rolelease.Batch, error) {
				marker.StreamID, marker.Subject = s3MailboxStream, s3Mailbox
				return nlDischarge(key, read, lease, marker, notice)
			}
		})},
		{"keep-the-preempted-nonce", "preempted-notice", s3With(real, func(i *s3Impl) {
			i.owedNonce = func(string, rolelease.Entry, rolelease.LeaseRead, string) (*rolelease.Batch, error) { return nil, nil }
		})},
		{"hold-an-owed-notice-until-the-role-is-decided", "under-an-undecided-mark", s3With(real, func(i *s3Impl) {
			i.owedNonce = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, nonce string) (*rolelease.Batch, error) {
				if held, err := lease.Record(); err == nil && held.State == rolelease.RecordUndecided {
					return nil, rolelease.ErrRecordState
				}
				return rolelease.ReplaceOwedNonce(key, read, lease, nonce)
			}
		})},
		{"end-an-action-of-an-undecided-role", "under-an-undecided-mark", s3With(real, func(i *s3Impl) {
			i.endAction = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, found rolelease.ActionRead, forward *rolelease.ForwardRead, now time.Time) (*rolelease.Batch, error) {
				if held, err := lease.Record(); err == nil && held.State == rolelease.RecordUndecided {
					lease = rolelease.LeaseRead{Key: lease.Key, Absent: true, UpTo: max(lease.UpTo, lease.Entry.Revision)}
				}
				return rolelease.EndAction(key, read, lease, found, forward, now)
			}
		})},
		{"take-an-undecided-lease-for-a-bare-mark", "under-an-undecided-mark", s3With(real, func(i *s3Impl) {
			i.owedNonce = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, nonce string) (*rolelease.Batch, error) {
				if held, err := lease.Record(); err == nil && held.Lease.Undecided != nil {
					lease = rolelease.LeaseRead{Key: lease.Key, Absent: true, UpTo: max(lease.UpTo, lease.Entry.Revision)}
				}
				return rolelease.ReplaceOwedNonce(key, read, lease, nonce)
			}
		})},
		{"discharge-on-the-record-as-it-stands", "first-use-lease-races-the-discharge", s3With(real, func(i *s3Impl) {
			i.discharge = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, marker, notice rolelease.MailboxCopy) (*rolelease.Batch, error) {
				batch, err := nlDischarge(key, read, rolelease.LeaseRead{Key: lease.Key, Absent: true, UpTo: read.Revision}, marker, notice)
				if batch != nil {
					batch.Ops[0].Revision++
				}
				return batch, err
			}
		})},
		{"settle-on-any-named-copy", "another-actions-evidence", s3With(real, func(i *s3Impl) {
			i.settleEvidence = func(key string, read rolelease.Entry, c rolelease.EvidenceCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				return s3SettleOwn(key, read, c.Copy, s)
			}
		})},
		{"settle-on-any-binding", "another-actions-evidence", s3With(real, func(i *s3Impl) {
			i.settleBinding = func(key string, read rolelease.Entry, b rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return nil, err
				}
				b.Digest = s3OwnDigest(*record.Send)
				return rolelease.SettleBinding(key, read, b, s)
			}
		})},
		{"settle-on-any-stored-result", "another-actions-evidence", s3With(real, func(i *s3Impl) {
			i.applyResult = func(key string, read rolelease.Entry, result rolelease.ExecutionResult, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				return s3SettleOwn(key, read, rolelease.StoredCopy{StreamID: result.Copy.StreamID, Sequence: result.Copy.Sequence, StoredAt: result.Copy.StoredAt}, s)
			}
		})},
		{"ignore-a-refused-result", "bound-result", s3With(real, func(i *s3Impl) {
			i.applyResult = func(key string, read rolelease.Entry, result rolelease.ExecutionResult, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				if result.Outcome != rolelease.ExecutionStored {
					return nil, nil
				}
				return rolelease.ApplyExecutionResult(key, read, result, s)
			}
		})},
		{"end-without-owing-the-notice", "end", s3With(real, func(i *s3Impl) {
			i.endAction = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, found rolelease.ActionRead, forward *rolelease.ForwardRead, now time.Time) (*rolelease.Batch, error) {
				batch, err := rolelease.EndAction(key, read, lease, found, forward, now)
				return noNotice(key, batch, err)
			}
		})},
		{"end-outside-the-forward-batch", "end", s3With(real, func(i *s3Impl) {
			i.endAction = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, found rolelease.ActionRead, forward *rolelease.ForwardRead, now time.Time) (*rolelease.Batch, error) {
				return s3DropForwardOp(rolelease.EndAction(key, read, lease, found, forward, now))
			}
		})},
		{"purge-an-owed-notice", "end", s3With(real, func(i *s3Impl) {
			i.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.Batch{}, err
				}
				record.Send.Decision.Owed = false
				if read.Value, err = rolelease.EncodeAdmissionRecord(key, record); err != nil {
					return rolelease.Batch{}, err
				}
				return rolelease.PurgeSendRecord(key, read, index, group, lease, now)
			}
		})},
		{"discharge-under-a-fresh-nonce", "end", s3With(real, func(i *s3Impl) {
			i.discharge = func(key string, read rolelease.Entry, _ rolelease.LeaseRead, _, _ rolelease.MailboxCopy) (*rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return nil, err
				}
				record.Send.Decision.Nonce = strings.Repeat("e", 32)
				value, err := rolelease.EncodeAdmissionRecord(key, record)
				batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, read.Revision))
				return &batch, err
			}
		})},
		{"settle-with-no-evidence", "settle", s3With(real, func(i *s3Impl) {
			i.settleDone = func(key string, read rolelease.Entry, _ rolelease.ActionDone, now time.Time) (rolelease.SendRecord, rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil || record.Send.WakePending {
					return rolelease.SendRecord{}, rolelease.Batch{}, errors.Join(err, rolelease.ErrRecordState)
				}
				record.Send.State = rolelease.SendSettled
				value, err := rolelease.EncodeAdmissionRecord(key, record)
				return *record.Send, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, read.Revision)), err
			}
		})},
		{"settle-inside-the-keep-window", "settle", s3With(real, func(i *s3Impl) {
			i.settleDone = func(key string, read rolelease.Entry, done rolelease.ActionDone, now time.Time) (rolelease.SendRecord, rolelease.Batch, error) {
				return rolelease.SettleAction(key, read, done, now.Add(time.Second))
			}
		})},
		{"wake-under-a-fresh-id", "wake", s3With(real, func(i *s3Impl) {
			wakes := 0
			i.roleWake = func(r rolelease.SendRecord, subject string, body []byte) (rolelease.Write, error) {
				wakes++
				r.WakeID = s3Hex(0xa000 + wakes)
				return rolelease.RoleWake(r, subject, body)
			}
		})},
		{"answer-from-a-later-holder", "outcome", settle(func(_ string, _ rolelease.StoredCopy, s *rolelease.ActionSettlement) {
			s.Selected = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: &rolelease.HolderSnapshot{Session: "ses_03newer", State: rolelease.HolderLive}}
		})},
		{"drop-the-selected-outcome", "outcome", settle(func(_ string, _ rolelease.StoredCopy, s *rolelease.ActionSettlement) { s.Selected = nil })},
		{"read-a-selected-outcome-as-a-conversion", "outcome", s3With(real, func(i *s3Impl) {
			i.settleOwnCopy = func(key string, read rolelease.Entry, copy rolelease.StoredCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				batch, err := s3SettleOwn(key, read, copy, s)
				return converted(key, batch, err)
			}
		})},
		{"publish-past-the-limit", "too-large", s3With(real, func(i *s3Impl) {
			i.decideAct = func(record rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
				ev.TooLarge = false
				return rolelease.DecideAct(record, ev)
			}
		})},
	})
}
