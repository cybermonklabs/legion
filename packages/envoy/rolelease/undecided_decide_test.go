package rolelease_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func rcHolderAfterLoss(in rolelease.HolderAfterLossInput) (rolelease.HolderAfterLoss, error) {
	records, err := in.Records.All()
	if err != nil {
		return rolelease.HolderAfterLoss{}, err
	}
	var out rolelease.HolderAfterLoss
	var best *rolelease.SuspendedRole
	var by string
	unnamed := false
	for _, record := range records {
		form := record.LastComplete()
		if form == nil {
			continue
		}
		at := slices.IndexFunc(form.Roles, func(r rolelease.SuspendedRole) bool { return r.Role == in.Role })
		if at < 0 {
			unnamed = unnamed || record.State == rolelease.SuspendComplete && in.Restored != nil && in.Restored.Holder != nil && in.Restored.Holder.Session == record.Session
			continue
		}
		if held := form.Roles[at]; best == nil || best.Leaving && !held.Leaving || best.Leaving == held.Leaving && best.Pair.Compare(held.Pair) < 0 {
			best, by = &held, record.Session
		}
	}
	switch a := in.Restored; {
	case best != nil && (a == nil || a.Pair.Compare(best.Pair) <= 0):
		out.Proved, out.Pair = true, best.Pair
		if best.Leaving {
			out.Lost = []string{by}
			return out, nil
		}
		out.Holder = &rolelease.Holder{Session: by, ClientInstanceID: best.ClientInstanceID, LivePushContext: best.LivePushContext, Context: best.Context, ClaimedAt: rolelease.RecordTime(best.ClaimedAt)}
	case best == nil && unnamed:
		out.Lost = []string{a.Holder.Session}
	case best != nil:
		out.Proved, out.Holder, out.Pair = true, a.Holder, a.Pair
	}
	return out, nil
}

func rcCopyExpiry(in rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
	held, err := in.Records.Of(in.Copy)
	if err != nil {
		return rolelease.CopyExpiryStep{}, err
	}
	write := func(record rolelease.CopyRecord) (rolelease.CopyExpiryStep, error) {
		op, kind, err := rolelease.CopyRecordWrite(in.Records, record)
		if err != nil {
			return rolelease.CopyExpiryStep{}, err
		}
		lease, err := rolelease.EncodeLease(in.Lease.Lease)
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{kind}, op, rolelease.UpdateOp(in.Lease.Key, lease, in.Lease.Revision))
		return rolelease.CopyExpiryStep{Write: &batch}, err
	}
	switch {
	case held == nil:
		return write(rolelease.CopyRecord{State: rolelease.CopyPending, StreamID: in.Copy.StreamID, Sequence: in.Copy.Sequence, StoredAt: in.Copy.StoredAt.UTC(), Nonce: rolelease.NewNonce()})
	case held.State == rolelease.CopyTold:
		return rolelease.CopyExpiryStep{Told: true}, nil
	}
	key, err := rolelease.ParseKey(in.Send.Key)
	if err != nil {
		return rolelease.CopyExpiryStep{}, err
	}
	notice := rolelease.PendingNotice{
		PublicationID: in.Copy.PublicationID, Digest: in.Copy.Digest.String(), IDHash: key.IDHash, Sequence: in.Copy.Sequence, Reason: rolelease.NoticeExpired,
		ReadState: rolelease.ReadUnknown, Nonce: held.Nonce, EvidenceStreamID: in.Copy.StreamID,
	}
	at := slices.IndexFunc(in.Notices.Sent, func(sent rolelease.SentNotice) bool {
		return sent.MsgID == rolelease.NoticeMsgID(notice.PublicationID, notice.Nonce) || sent.PublicationID == notice.PublicationID && sent.Original != nil && sent.Original.Sequence == in.Copy.Sequence
	})
	if at < 0 {
		original := fmt.Sprintf("%s %d", s2Header(in.Copy, native.HeaderMailboxStreamID), in.Copy.Sequence)
		headers := native.Headers{{Name: s2ReasonHeader, Value: string(notice.Reason)}, {Name: s2OriginalHeader, Value: original}}
		p, err := rolelease.SenderNotice(rolelease.PendingSlot{Notice: &notice}, s2NoticeTopic, headers, s2NoticeBody("session", notice.PublicationID, notice.PublicationID, notice.ReadState))
		return rolelease.CopyExpiryStep{Publish: &p}, err
	}
	if !slices.ContainsFunc(in.Copies, func(c rolelease.MailboxCopy) bool {
		return s2IsMarker(c) && s2Header(c, native.HeaderGapSeq) == fmt.Sprint(in.Copy.Sequence)
	}) {
		p, err := rolelease.GapMarker(in.Lease.Lease.Role, recProject, notice)
		return rolelease.CopyExpiryStep{Publish: &p}, err
	}
	told := held.CopyRecord
	told.State, told.EndedBy = rolelease.CopyTold, &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: in.Notices.Sent[at].StreamID, Sequence: in.Notices.Sent[at].Sequence}
	return write(told)
}

func (w *rcWorld) decideMarked(ctx context.Context) error {
	w.deciding, w.pin, w.lanes, w.reads, w.actionOf = true, rolelease.RecoveryPin{}, rolelease.RecoveryLanes{}, nil, nil
	defer func() { w.deciding = false }()
	return w.drive(ctx, func(reads rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
		in, err := w.markedInput(ctx, reads)
		if err != nil {
			return rolelease.RecoveryStep{}, err
		}
		return w.rc.undecided(in)
	}, rolelease.RecoverReady)
}

func (w *rcWorld) markedInput(ctx context.Context, reads rolelease.RecoveryInput) (rolelease.UndecidedInput, error) {
	object, err := w.obj.Read(ctx)
	return rolelease.UndecidedInput{Object: object, History: rolelease.StreamHistory{StreamID: reads.Mailbox.StreamID, Recoveries: w.recoveries}, Reads: reads}, err
}

func (w *rcWorld) copyRecords(ctx context.Context) ([]rolelease.HeldCopyRecord, error) {
	keys, err := w.leases.List(ctx, rolelease.RoleFilters(w.gen, recRole)...)
	if err != nil {
		return nil, err
	}
	records, err := rolelease.ReadCopyRecords(w.gen, recRole, keys)
	if err != nil {
		return nil, err
	}
	all, err := records.All()
	return slices.SortedFunc(slices.Values(all), func(a, b rolelease.HeldCopyRecord) int { return cmp.Compare(a.Sequence, b.Sequence) }), errors.Join(err)
}

func (w *rcWorld) markAt(at rolelease.StreamPosition, loss bool) error {
	want, held := rolelease.Undecided{StreamID: at.StreamID, Sequence: at.Sequence, PossibleLoss: loss}, w.lease().Undecided
	return s2Expect(held != nil && *held == want, "the role's mark is %+v, want %+v", held, want)
}

func (w *rcWorld) opened(ctx context.Context) error {
	log, err := w.fenceLog(ctx)
	last, lease := log.Last().Message, w.lease()
	return errors.Join(err,
		s2Expect(lease.Active != nil && lease.Undecided == nil, "the decided role's lease is %+v, want an Active one with no mark", lease),
		s2Expect(last != nil && last.Kind == rolelease.TurnCommit, "the last message of the fence subject is %+v, want a commit mark", last))
}

func (w *rcWorld) dropKey(ctx context.Context, key string) error {
	gone := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(key, w.entry(key).Revision))
	return w.apply(ctx, &gone)
}

func (w *rcWorld) stepAt(action rolelease.RecoveryAction) int {
	return slices.IndexFunc(w.steps, func(s rolelease.RecoveryStep) bool { return s.Action == action })
}

func (w *rcWorld) inMailbox(c rolelease.MailboxCopy) rolelease.StreamPosition {
	return rolelease.StreamPosition{StreamID: w.basis.StreamID, Sequence: c.Sequence}
}

func rcUnreadable(copies ...rolelease.MailboxCopy) map[uint64]bool {
	unreadable := map[uint64]bool{}
	for _, c := range copies {
		unreadable[c.Sequence] = true
	}
	return unreadable
}

func rcBadCopyOfALease(impl rcImpl) error {
	var errs []error
	for name, plant := range map[string]func(ctx context.Context, w *rcWorld) (rolelease.MailboxCopy, error){
		"no build reads it": func(ctx context.Context, w *rcWorld) (rolelease.MailboxCopy, error) {
			return w.badCopy(ctx, recProject)
		},
		"it names another role": func(ctx context.Context, w *rcWorld) (rolelease.MailboxCopy, error) { return w.misplacedCopy(ctx) },
	} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			bad, err := plant(ctx, w)
			if err := errors.Join(err, w.dropKey(ctx, m.key)); err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			read, err := w.obj.Read(ctx)
			return errors.Join(err, w.markAt(w.inMailbox(bad), true),
				s2Expect(read.Body.State == rolelease.GenerationServing, "beside a marked role the generation is %s, want it serving", read.Body.State),
				s2Expect(w.lease().Active != nil && w.lease().Active.Holder != nil && w.lease().Active.Holder.Session == s2Holder, "the mark changed the lease beside it to %+v", w.lease().Active),
				s2Expect(len(w.actions(rolelease.RecoverRebuild)) == 0 && w.stepAt(rolelease.RecoverMark) < 0, "the recovery rebuilt %d records and stored a mark at step %d before the role is decided, want neither", len(w.actions(rolelease.RecoverRebuild)), w.stepAt(rolelease.RecoverMark)))
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func rcBadCopyWithNoLease(impl rcImpl) error {
	var errs []error
	for _, lossy := range []bool{true, false} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			bad, err := w.badCopy(ctx, recProject)
			if err != nil {
				return err
			}
			if err := w.recover(ctx, lossy); err != nil {
				return err
			}
			log, err := w.fenceLog(ctx)
			last := log.Last().Message
			_, turn := w.takeTurn(ctx)
			return errors.Join(err, w.markAt(w.inMailbox(bad), lossy),
				s2Expect(w.lease().Active == nil && w.lease().Activating == nil, "the marked role has the lease %+v, want the mark alone", w.lease()),
				s2Expect(last != nil && last.Kind == rolelease.TurnFence, "the last message of the fence subject is %+v, want the recovery's fence", last),
				s2Expect(errors.Is(turn, errOldRefused), "over a marked role the old path answers %v, want its turn refused", turn))
		}); err != nil {
			errs = append(errs, fmt.Errorf("a recovery that can lose writes %t: %w", lossy, err))
		}
	}
	return errors.Join(errs...)
}

func rcDueBadCopy(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		bad, err := w.badCopy(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow - 2*time.Minute)
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(2 * time.Minute)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		records, err := w.copyRecords(ctx)
		if err != nil || len(records) != 1 {
			return errors.Join(err, fmt.Errorf("the role holds the copy records %+v, want one", records))
		}
		got := records[0]
		return errors.Join(w.opened(ctx), s2Expect(w.delivers(m), "the role no longer delivers the copy after the unreadable one"),
			s2Expect(got.State == rolelease.CopyUnread && got.Sequence == bad.Sequence && got.StreamID == bad.StreamID && got.StoredAt.Equal(bad.StoredAt), "the unreadable copy's record is %+v, want it unread at %d", got.CopyRecord, bad.Sequence))
	})
}

func rcUnknownMarkReleased(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		if _, err := w.badCopy(ctx, recProject); err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: w.gen}); err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		log, err := w.fenceLog(ctx)
		records, readErr := w.copyRecords(ctx)
		last := log.Last().Message
		return errors.Join(err, readErr, w.unleased(),
			s2Expect(last != nil && last.Kind != rolelease.TurnUnknown, "the unknown mark is still the last message of the fence subject: %+v", last),
			s2Expect(len(records) == 1 && records[0].State == rolelease.CopyUnread, "the due unreadable copy has the records %+v, want one that says unread", records))
	})
}

func rcRoleBound(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		var last rolelease.MailboxCopy
		for range 17 {
			var err error
			if last, err = w.badCopy(ctx, recProject); err != nil {
				return err
			}
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		records, err := w.copyRecords(ctx)
		return errors.Join(err, w.markAt(w.inMailbox(last), true), s2Expect(len(records) == 16, "the role holds %d unread records, want 16", len(records)))
	})
}

func (w *rcWorld) fillStack(streamID string) error {
	for n := range 256 {
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindCopyRecord, Generation: w.gen, Role: fmt.Sprintf("INFRA.r%d", n/16), Sequence: uint64(9000 + n)})
		if err != nil {
			return err
		}
		value, err := rolelease.EncodeCopyRecord(key, rolelease.CopyRecord{State: rolelease.CopyUnread, StreamID: streamID, Sequence: uint64(9000 + n), StoredAt: time.Now().UTC(), Nonce: s3Hex(n)})
		if err != nil {
			return err
		}
		w.leases.Put(key, value)
	}
	return nil
}

func rcStackBound(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if err := w.fillStack(s3MailboxStream); err != nil {
			return err
		}
		bad, err := w.badCopy(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		records, err := w.copyRecords(ctx)
		return errors.Join(err, w.markAt(w.inMailbox(bad), true), s2Expect(len(records) == 0, "beside 256 unread records of the stack the role got %d", len(records)))
	})
}

func rcOldLaneUnreadable(impl rcImpl) error {
	at := rolelease.StreamPosition{StreamID: rcOldStream, Sequence: 1}
	blind := func(in *rolelease.RecoveryInput) {
		if in.Lanes.Scan.Complete {
			in.Lanes.Unreadable = []rolelease.StreamPosition{at}
		}
	}
	return errors.Join(
		rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			if _, err := rcOldSends(ctx, w, "a"); err != nil {
				return err
			}
			w.lossless, w.blind = time.Time{}, blind
			if err := errors.Join(w.abortedMove(ctx, "a"), w.recover(ctx, true)); err != nil {
				return err
			}
			if err := errors.Join(w.markAt(at, true), w.decideMarked(ctx), w.markAt(at, true)); err != nil {
				return fmt.Errorf("while the look meets the message: %w", err)
			}
			w.blind = nil
			if err := w.decideMarked(ctx); err != nil {
				return err
			}
			record, err := w.recordAt("key-a")
			records, recordsErr := w.copyRecords(ctx)
			return errors.Join(err, recordsErr, w.unleased(), rcOnce(ctx, w, "a"), s2Expect(record.StageDebt, "the staged copy's record keeps no debt: %+v", record),
				s2Expect(len(records) == 0, "an old-lane message got the copy records %+v", records))
		}),
		rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			if _, err := rcOldSends(ctx, w, "a"); err != nil {
				return err
			}
			w.blind = blind
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			return errors.Join(w.unleased(), rcOnce(ctx, w, "a"))
		}))
}

func rcBothStreamsUnreadable(impl rcImpl) error {
	at := rolelease.StreamPosition{StreamID: rcOldStream, Sequence: 1}
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		if _, err := rcOldSends(ctx, w, "a"); err != nil {
			return err
		}
		w.lossless, w.blind = time.Time{}, func(in *rolelease.RecoveryInput) {
			if in.Lanes.Scan.Complete {
				in.Lanes.Unreadable = []rolelease.StreamPosition{at}
			}
		}
		if err := w.abortedMove(ctx, "a"); err != nil {
			return err
		}
		bad, err := w.badCopy(ctx, recProject)
		if err := errors.Join(err, w.recover(ctx, true), w.markAt(w.inMailbox(bad), true)); err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if err := errors.Join(w.decideMarked(ctx), w.markAt(at, true)); err != nil {
			return fmt.Errorf("with the mailbox copy at 72 hours: %w", err)
		}
		w.blind = nil
		return errors.Join(w.decideMarked(ctx), w.unleased())
	})
}

func rcDueWithNoLease(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		w.leases.Recreate()
		for _, when := range []string{"after the recovery", "after the next recovery"} {
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			records, err := w.copyRecords(ctx)
			notice, body, _ := w.noticeOf(m.pub)
			if err := errors.Join(err, w.unleased(),
				s2Expect(len(records) == 1 && records[0].State == rolelease.CopyTold && records[0].Sequence == m.seq, "%s the copies' records are %+v, want one told record at %d", when, records, m.seq),
				s2Expect(w.noticeCount(m.pub) == 1 && s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeExpired) && body["read_state"] == string(rolelease.ReadUnknown),
					"%s the due copy's sender has %d notices, the first %q with read_state %q; want one expired with an unknown one", when, w.noticeCount(m.pub), s2Header(notice, s2ReasonHeader), body["read_state"])); err != nil {
				return err
			}
		}
		_, turn := w.takeTurn(ctx)
		return turn
	})
}

func rcMarkOutlivesTheNextMove(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		bad, err := w.badCopy(ctx, recProject)
		if err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.recover(ctx, false)); err != nil {
			return err
		}
		still := w.markAt(w.inMailbox(bad), true)
		synctest.Sleep(rolelease.ExpiryWindow)
		w.steps = nil
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		guard := w.actions(rolelease.RecoverGuard)
		if len(guard) != 1 {
			return errors.Join(still, fmt.Errorf("the recovery that finds nothing unreadable took %d guards over the bare mark, want one", len(guard)))
		}
		lease, err := rolelease.DecodeLease(guard[0].Write.Ops[0].Key, guard[0].Write.Ops[0].Value)
		return errors.Join(still, err, w.unleased(), s2Expect(lease.Activating != nil && !lease.Activating.Recovery.Kept, "the guard over the mark is %+v, want the mark's possible loss in it", lease.Activating))
	})
}

func rcNoRoleSubject(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		stray := rolelease.MailboxCopy{StreamID: s3MailboxStream, Sequence: 1, StoredAt: time.Now(), Subject: native.RoleMailboxPrefix + "INFRA"}
		w.blind = func(in *rolelease.RecoveryInput) { in.Copies = append(in.Copies, stray) }
		err := w.recover(ctx, true)
		var refusal *rolelease.RecoveryRefusal
		return s2Expect(errors.As(err, &refusal) && refusal.Sequence == stray.Sequence, "a message whose subject names no role gives %v, want a refusal of the generation at it", err)
	})
}

func rcUndecidedRows() []recRow[rcImpl] {
	return []recRow[rcImpl]{
		{"young-unreadable-copy-of-a-leased-role", rcBadCopyOfALease},
		{"young-unreadable-copy-of-a-role-with-no-lease", rcBadCopyWithNoLease},
		{"unreadable-copy-at-72-hours", rcDueBadCopy},
		{"unreadable-copy-at-72-hours-under-an-unknown-mark", rcUnknownMarkReleased},
		{"sixteen-unread-records-of-a-role", rcRoleBound},
		{"256-unread-records-of-a-stack", rcStackBound},
		{"unreadable-message-on-an-old-lane", rcOldLaneUnreadable},
		{"mark-carried-into-the-next-generation", rcMarkOutlivesTheNextMove},
		{"subject-that-names-no-role", rcNoRoleSubject},
	}
}

func rcSkipBad(in *rolelease.RecoveryInput) {
	in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
		_, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body)
		return !s2IsMarker(c) && (err != nil || wrapper.Role != recRole)
	})
}

func rcHideCopyRecords(hides func(info rolelease.KeyInfo) bool) func(in *rolelease.RecoveryInput) {
	return func(in *rolelease.RecoveryInput) {
		in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
			info, err := rolelease.ParseKey(e.Key)
			return err == nil && info.Kind == rolelease.KindCopyRecord && hides(info)
		})
	}
}

func rcMarkedWith(change func(in *rolelease.UndecidedInput)) rcImpl {
	return rcReal().with(func(i *rcImpl) {
		i.undecided = func(in rolelease.UndecidedInput) (rolelease.RecoveryStep, error) {
			change(&in)
			return rolelease.DecideUndecided(in)
		}
	})
}

func rcMarkedStep(change func(in rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error)) rcImpl {
	return rcReal().with(func(i *rcImpl) {
		i.undecided = func(in rolelease.UndecidedInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideUndecided(in)
			if err != nil {
				return step, err
			}
			return change(in, step)
		}
	})
}

func rcUndecidedFaults() []recFault[rcImpl] {
	skip := rcInputWith(rcSkipBad)
	marked := func(in rolelease.RecoveryInput) bool {
		lease, err := rcInputLease(in)
		return err == nil && lease.Undecided != nil
	}
	noLoss := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		switch {
		case step.Action != rolelease.RecoverUndecided:
			return step, nil
		case marked(in):
			return rcReady(), nil
		}
		var err error
		step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) { l.Undecided.PossibleLoss = false })
		return step, err
	})
	clearsLanes := func(in *rolelease.RecoveryInput) { in.Lanes.Unreadable = nil }
	skipsLanes := rcInputWith(clearsLanes)
	skipsLanes.undecided = rcMarkedWith(func(in *rolelease.UndecidedInput) { clearsLanes(&in.Reads) }).undecided
	return []recFault[rcImpl]{
		{"skip-an-unreadable-copy-in-silence", "young-unreadable-copy-of-a-leased-role", skip},
		{"skip-an-unreadable-copy-in-silence", "young-unreadable-copy-of-a-role-with-no-lease", skip},
		{"let-the-mark-keep-nothing-of-the-loss", "young-unreadable-copy-of-a-leased-role", noLoss},
		{"decide-the-rest-of-the-role-before-its-mark", "young-unreadable-copy-of-a-leased-role", rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				bare := in
				rcSkipBad(&bare)
				if step, err := rolelease.DecideRecovery(bare); err == nil && step.Action != rolelease.RecoverReady && !marked(in) {
					return step, nil
				}
				return rolelease.DecideRecovery(in)
			}
		})},
		{"close-the-role-past-72-hours", "unreadable-copy-at-72-hours", rcInputWith(func(in *rolelease.RecoveryInput) { in.Now = in.Now.Add(-time.Hour) })},
		{"keep-a-due-copy-with-no-record", "unreadable-copy-at-72-hours", skip},
		{"leave-the-unknown-mark", "unreadable-copy-at-72-hours-under-an-unknown-mark", rcPretend(rolelease.RecoverFence, rolelease.TurnFence, func(string, rolelease.RecoveryInput) bool { return true })},
		{"write-a-seventeenth-record", "sixteen-unread-records-of-a-role", rcInputWith(func(in *rolelease.RecoveryInput) {
			first := slices.IndexFunc(in.Keys.Entries, func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "copy.") })
			if first < 0 {
				return
			}
			record, err := rolelease.DecodeCopyRecord(in.Keys.Entries[first].Key, in.Keys.Entries[first].Value)
			if err != nil {
				return
			}
			in.Keys.Entries = slices.Delete(slices.Clone(in.Keys.Entries), first, first+1)
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool { return c.Sequence == record.Sequence })
		})},
		{"count-the-roles-own-records-alone", "256-unread-records-of-a-stack", rcInputWith(rcHideCopyRecords(func(info rolelease.KeyInfo) bool { return info.Role != recRole }))},
		{"skip-an-unreadable-old-message", "unreadable-message-on-an-old-lane", skipsLanes},
		{"close-a-role-that-needs-no-look", "unreadable-message-on-an-old-lane", rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				if marked(in) && len(in.Copies) == 0 {
					return rcReady(), nil
				}
				step, err := rolelease.DecideRecovery(in)
				if err != nil || step.Action != rolelease.RecoverUnleased || len(in.Lanes.Unreadable) == 0 {
					return step, err
				}
				mark := in.Lanes.Unreadable[0]
				value, err := rolelease.EncodeLease(rolelease.Lease{Generation: in.Basis.Generation, Role: in.Role, Undecided: &rolelease.Undecided{StreamID: mark.StreamID, Sequence: mark.Sequence}})
				step.Write.Ops[0].Value = value
				return rolelease.RecoveryStep{Action: rolelease.RecoverUndecided, Write: step.Write}, err
			}
		})},
		{"let-the-mark-keep-nothing-of-the-loss", "mark-carried-into-the-next-generation", noLoss},
		{"take-the-guard-with-no-loss", "mark-carried-into-the-next-generation", rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action != rolelease.RecoverGuard {
				return step, nil
			}
			var err error
			step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) { l.Activating.Recovery.Kept = true })
			return step, err
		})},
		{"skip-a-message-that-names-no-role", "subject-that-names-no-role", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool { _, ok := rolelease.CopyProject(c); return !ok })
		})},
	}
}

func TestAnUnreadableMessageClosesItsRoleAndNoOther(t *testing.T) {
	recRunRows(t, rcReal(), rcUndecidedRows(), rcUndecidedFaults())
}

func rcMarkedLease(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		n, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.unreadable = rcUnreadable(m.copy, n.copy)
		if err := errors.Join(w.recover(ctx, true), w.markAt(w.inMailbox(m.copy), true), w.decideMarked(ctx), w.markAt(w.inMailbox(m.copy), true)); err != nil {
			return fmt.Errorf("with two unreadable copies: %w", err)
		}
		w.unreadable = rcUnreadable(n.copy)
		if err := errors.Join(w.decideMarked(ctx), w.markAt(w.inMailbox(n.copy), true)); err != nil {
			return fmt.Errorf("with the second alone unreadable: %w", err)
		}
		w.unreadable, w.steps = nil, nil
		if err := w.decideMarked(ctx); err != nil {
			return err
		}
		return errors.Join(w.opened(ctx), s2Expect(w.delivers(m) && w.delivers(n), "the opened role delivers its copies %t and %t, want both", w.delivers(m), w.delivers(n)),
			s2Expect(w.stepAt(rolelease.RecoverMark) >= 0 && w.stepAt(rolelease.RecoverMark) < w.stepAt(rolelease.RecoverOpen), "the commit mark is step %d and the clear step %d, want the mark first", w.stepAt(rolelease.RecoverMark), w.stepAt(rolelease.RecoverOpen)))
	})
}

func rcMarkedAlone(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.leases.Recreate()
		w.unreadable = rcUnreadable(m.copy)
		if err := errors.Join(w.recover(ctx, true), w.markAt(w.inMailbox(m.copy), true)); err != nil {
			return err
		}
		w.unreadable, w.steps = nil, nil
		if err := w.decideMarked(ctx); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		order := []int{w.stepAt(rolelease.RecoverLease), w.stepAt(rolelease.RecoverMark), w.stepAt(rolelease.RecoverOpen)}
		return errors.Join(err, w.opened(ctx), s2Expect(w.delivers(m), "the role that its canonical copy proves does not deliver it"),
			s2Expect(!record.Rebuilt && record.AnsweredAt.Equal(time.Now()), "the record rebuilt in a serving generation counts as answered at %s, still to be stamped %t; want it answered now", record.AnsweredAt, record.Rebuilt),
			s2Expect(order[0] >= 0 && order[0] < order[1] && order[1] < order[2], "the lease, the commit mark and the clear are the steps %v, want them in this order", order),
			s2Expect(w.lease().Active != nil && w.lease().Active.Pair == rolelease.FirstPair(w.gen, false), "the lease has the pair %+v, want the first vacant one", w.lease().Active.Pair))
	})
}

func rcMarkedUnproved(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		if _, err := w.badCopy(ctx, recProject); err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow - time.Hour)
		turn, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: time.Second})
		if err != nil {
			return err
		}
		if _, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a", Releases: turn}); err != nil {
			return err
		}
		synctest.Sleep(time.Hour)
		if err := w.decideMarked(ctx); err != nil {
			return err
		}
		log, err := w.fenceLog(ctx)
		if err != nil {
			return err
		}
		fence := slices.IndexFunc(log.Messages, func(m rolelease.StoredTurn) bool { return m.Kind == rolelease.TurnFence })
		last := log.Last().Message
		_, admitted := w.takeTurn(ctx)
		return errors.Join(w.unleased(), admitted,
			s2Expect(fence >= 0 && last.Kind == rolelease.TurnRelease && last.Releases == log.Messages[fence].Sequence, "the last message of the fence subject is %+v, want the release of the recovery's fence", last))
	})
}

func rcTwoDeciders(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.unreadable = rcUnreadable(m.copy)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		var late *rolelease.Batch
		w.crash = func(step rolelease.RecoveryStep) bool {
			late = step.Write
			return step.Action == rolelease.RecoverCopyRecord
		}
		if err := w.decideMarked(ctx); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the replica that cannot read the copy answers %v, want its record", err)
		}
		stamped := slices.ContainsFunc(late.Ops, func(op rolelease.KeyOp) bool { return op.Key == rolelease.StampKey })
		w.unreadable = nil
		if err := errors.Join(w.decideMarked(ctx), w.opened(ctx)); err != nil {
			return err
		}
		_, err = w.leases.Apply(ctx, *late)
		return errors.Join(s2Expect(stamped, "the write of an unread record leaves out the stamp, which every replica's rests on"),
			s2Expect(errors.Is(err, rolelease.ErrConditionFailed), "the late replica's record of a copy that is decided lands with %v, want a failed condition", err))
	})
}

func rcDueWhileMarked(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		handled, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, handled); err != nil {
			return err
		}
		due, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(40 * time.Hour)
		bad, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.unreadable = rcUnreadable(bad.copy)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		before := w.state(recProject)
		synctest.Sleep(rolelease.ExpiryWindow - 40*time.Hour)
		if err := errors.Join(w.decideMarked(ctx), w.decideMarked(ctx)); err != nil {
			return err
		}
		records, err := w.copyRecords(ctx)
		after := w.state(recProject)
		if err := errors.Join(err, w.markAt(w.inMailbox(bad.copy), true),
			s2Expect(len(records) == 1 && records[0].State == rolelease.CopyTold && records[0].Sequence == due.seq, "the copies' records are %+v, want one told record of the copy at %d", records, due.seq),
			s2Expect(w.noticeCount(due.pub) == 1 && w.noticeCount(handled.pub) == 0, "the due copy's sender has %d notices and the handled one's %d, want one and none", w.noticeCount(due.pub), w.noticeCount(handled.pub)),
			s2Expect(after.Floor == before.Floor && after.Handled == before.Handled, "the expiry of a single copy moved the floor and the position from %d and %d to %d and %d", before.Floor, before.Handled, after.Floor, after.Handled)); err != nil {
			return err
		}
		w.unreadable = nil
		if err := errors.Join(w.decideMarked(ctx), w.opened(ctx), w.finish(ctx)); err != nil {
			return err
		}
		return s2Expect(w.noticeCount(due.pub) == 1 && w.delivers(bad), "after the opening the told copy's sender has %d notices, and the readable copy is delivered %t; want one and true", w.noticeCount(due.pub), w.delivers(bad))
	})
}

func rcMarkedOverARestore(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := rcPosts(ctx, w, recProject, 1); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		info, err := w.mailbox.Info(ctx)
		if err != nil {
			return err
		}
		if _, err := rcPosts(ctx, w, recProject, 2); err != nil {
			return err
		}
		old, err := rcCompact(ctx, w)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, rcNewStream)
		w.recoveries = []rolelease.StreamRecovery{{PreviousStreamID: s3MailboxStream, StreamID: rcNewStream, RestoredThrough: info.LastSequence}}
		w.blind = func(in *rolelease.RecoveryInput) { in.Copies[0].Body = []byte("garbage") }
		if err := errors.Join(w.fillStack(rcNewStream), w.recover(ctx, true)); err != nil {
			return err
		}
		if w.lease().Undecided == nil || old.Through <= info.LastSequence {
			return fmt.Errorf("the recovery left the lease %+v, and the descriptor ends at %d over the recovered end %d; want a mark and a descriptor above the end", w.lease(), old.Through, info.LastSequence)
		}
		for range old.Through + 5 {
			if _, err := nlPublish(ctx, w.mailbox, rolelease.Publish{Subject: "envoy.mailbox.elsewhere", MsgID: rolelease.NewNonce(), Body: []byte("{}")}); err != nil {
				return err
			}
		}
		if err := w.dropKey(ctx, fmt.Sprintf("copy.%d.INFRA.r0.9000", w.gen)); err != nil {
			return err
		}
		w.steps = nil
		if err := w.decideMarked(ctx); err != nil {
			return err
		}
		d := w.state(recProject).Retention
		return errors.Join(w.opened(ctx), s2Expect(len(w.actions(rolelease.RecoverRange)) == 1, "the descriptor's lost part got %d markers, want one", len(w.actions(rolelease.RecoverRange))),
			s2Expect(d != nil && d.StreamID == rcNewStream && d.From <= info.LastSequence && d.Through > old.Through, "the descriptor (%d, %d] became %+v, want one that ends at its marker above the other subjects' messages", old.From, old.Through, d))
	})
}

func rcMarkedRows() []recRow[rcImpl] {
	return []recRow[rcImpl]{
		{"marked-lease-becomes-readable", rcMarkedLease},
		{"bare-mark-over-a-canonical-copy", rcMarkedAlone},
		{"bare-mark-over-nothing-that-proves", rcMarkedUnproved},
		{"two-replicas-over-one-mark", rcTwoDeciders},
		{"due-copies-while-the-mark-stands", rcDueWhileMarked},
		{"mark-over-a-restored-mailbox", rcMarkedOverARestore},
		{"unreadable-messages-on-both-streams", rcBothStreamsUnreadable},
		{"due-copy-of-a-role-that-keeps-no-lease", rcDueWithNoLease},
	}
}

func rcMarkedFaults() []recFault[rcImpl] {
	pretend := func(action rolelease.RecoveryAction, turn func(in rolelease.UndecidedInput, step rolelease.RecoveryStep) rolelease.RoleTurn) rcImpl {
		return rcMarkedStep(func(in rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action != action {
				return step, nil
			}
			in.Reads.Fence.Messages = append(slices.Clone(in.Reads.Fence.Messages), rolelease.StoredTurn{RoleTurn: turn(in, step), Sequence: in.Reads.Fence.Last().Sequence, StoredAt: in.Reads.Now})
			return rolelease.DecideUndecided(in)
		})
	}
	return []recFault[rcImpl]{
		{"decide-over-an-unreadable-copy", "marked-lease-becomes-readable", rcMarkedWith(func(in *rolelease.UndecidedInput) { rcSkipBad(&in.Reads) })},
		{"clear-the-mark-before-the-commit-mark", "marked-lease-becomes-readable", pretend(rolelease.RecoverMark, func(rolelease.UndecidedInput, rolelease.RecoveryStep) rolelease.RoleTurn {
			return rolelease.RoleTurn{Kind: rolelease.TurnCommit, Generation: 1}
		})},
		{"move-the-mark-with-no-loss", "marked-lease-becomes-readable", rcMarkedStep(func(_ rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			var err error
			if step.Action == rolelease.RecoverUndecided {
				step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) { l.Undecided.PossibleLoss = false })
			}
			return step, err
		})},
		{"give-the-lease-with-no-mark-on-it", "bare-mark-over-a-canonical-copy", rcMarkedStep(func(_ rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			var err error
			if step.Action == rolelease.RecoverLease {
				step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) { l.Undecided = nil })
			}
			return step, err
		})},
		{"leave-a-rebuilt-record-for-the-moves-end", "bare-mark-over-a-canonical-copy", rcMarkedStep(func(_ rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			var err error
			if step.Action == rolelease.RecoverRebuild {
				step.Write, err = rcRewriteSend(step.Write, func(r *rolelease.SendRecord) { r.AnsweredAt, r.Rebuilt = time.Time{}, true })
			}
			return step, err
		})},
		{"delete-the-mark-before-the-release", "bare-mark-over-nothing-that-proves", pretend(rolelease.RecoverRelease, func(_ rolelease.UndecidedInput, step rolelease.RecoveryStep) rolelease.RoleTurn {
			turn, _ := rolelease.DecodeRoleTurn(step.Publish.Body)
			return turn
		})},
		{"condition-the-release-on-what-it-releases", "bare-mark-over-nothing-that-proves", rcMarkedStep(func(_ rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action == rolelease.RecoverRelease {
				turn, err := rolelease.DecodeRoleTurn(step.Publish.Body)
				p := step.Publish.WithExpectedLastSubjectSequence(turn.Releases)
				step.Publish = &p
				return step, err
			}
			return step, nil
		})},
		{"write-without-the-leases-revision", "two-replicas-over-one-mark", rcMarkedStep(func(in rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action == rolelease.RecoverCopyRecord {
				batch := *step.Write
				batch.Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool { return op.Key == in.Reads.Lease.Key })
				step.Write = &batch
			}
			return step, nil
		})},
		{"expire-a-handled-copy", "due-copies-while-the-mark-stands", rcMarkedWith(func(in *rolelease.UndecidedInput) {
			rcChangeLease(&in.Reads, func(l *rolelease.Lease) {
				if state, ok := l.Active.Projects[recProject]; ok && l.Undecided != nil {
					state.Handled = 0
					l.Active.Projects[recProject] = state
				}
			})
			in.Reads.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Reads.Keys.Entries), func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "adm.") })
		})},
		{"leave-a-due-copy-to-the-ordinary-expiry", "due-copies-while-the-mark-stands", rcMarkedStep(func(_ rolelease.UndecidedInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action == rolelease.RecoverCopyRecord {
				return rcReady(), nil
			}
			return step, nil
		})},
		{"take-the-present-end-for-the-recovered-one", "mark-over-a-restored-mailbox", rcMarkedWith(func(in *rolelease.UndecidedInput) {
			in.History.Recoveries = slices.Clone(in.History.Recoveries)
			in.History.Recoveries[0].RestoredThrough = in.Reads.Mailbox.Sequence
		})},
		{"check-the-marks-own-stream-alone", "unreadable-messages-on-both-streams", rcMarkedWith(func(in *rolelease.UndecidedInput) { in.Reads.Lanes.Unreadable = nil })},
		{"leave-the-due-copy-untold", "due-copy-of-a-role-that-keeps-no-lease", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.CopyExpiry = func(rolelease.CopyExpiryInput) (rolelease.CopyExpiryStep, error) {
				return rolelease.CopyExpiryStep{Told: true}, nil
			}
		})},
		{"take-a-due-copy-as-proof", "due-copy-of-a-role-that-keeps-no-lease", rcInputWith(func(in *rolelease.RecoveryInput) { in.Now = in.Now.Add(-time.Hour) })},
	}
}

func TestAMarkedRoleIsDecidedWhileItsGenerationServes(t *testing.T) {
	recRunRows(t, rcReal(), rcMarkedRows(), rcMarkedFaults())

	recBubble(t, "pending-import-under-a-mark", func(t *testing.T) {
		ctx := t.Context()
		w, err := newRCWorld(rcReal(), rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: quiesced(recActivation, rolelease.MoverFirstUse, recAt(rolelease.ActivationWindow), drainEvidence())})
		if err != nil {
			t.Fatal(err)
		}
		putClosedHead(w.leases, s3Gen, recRole, recActivation)
		manyStages(t, w.leases, w.mailbox, 2)
		stageCommit(t, w.leases, w.mailbox)
		copies := w.roleCopies()
		w.unreadable = rcUnreadable(copies[0])
		if err := errors.Join(w.recover(ctx, true), w.markAt(w.inMailbox(copies[0]), true)); err != nil {
			t.Fatal(err)
		}
		if lease, err := w.read().Record(); err != nil || !lease.Commits(recActivation) {
			t.Fatalf("under the mark the lease is %+v, %v; want the import of %s still pending", lease, err, recActivation)
		}
		w.unreadable = nil
		if err := errors.Join(w.decideMarked(ctx), w.opened(ctx)); err != nil {
			t.Fatal(err)
		}
		log, err := w.fenceLog(ctx)
		if err != nil || w.lease().Active.PendingImport != nil || log.Find(rolelease.TurnCommit, recActivation) == nil {
			t.Errorf("the decided role has the lease %+v and the fence messages %+v, %v; want the import complete behind its own mark", w.lease().Active, log.Messages, err)
		}
		for _, c := range copies {
			if record := w.recordOfCopy(c); record == nil || record.StagedBy != "" {
				t.Errorf("the imported copy at %d has the record %+v, want a completed one", c.Sequence, record)
			}
		}
	})

	recBubble(t, "refusals", func(t *testing.T) {
		if err := rcRun(rcReal(), s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			w.unreadable = rcUnreadable(m.copy)
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			w.deciding, w.pin = true, rolelease.RecoveryPin{}
			reads, err := w.input(ctx)
			if err != nil {
				return err
			}
			in, err := w.markedInput(ctx, reads)
			errs := []error{err}
			for name, c := range map[string]struct {
				change func(in *rolelease.UndecidedInput)
				want   error
			}{
				"an object that moves":          {func(in *rolelease.UndecidedInput) { in.Object.Body.State = rolelease.GenerationMoving }, rolelease.ErrNotServing},
				"an object with another stamp":  {func(in *rolelease.UndecidedInput) { in.Object.Body.Stamp = new("4:serving:other") }, rolelease.ErrNotServing},
				"a recovery's basis":            {func(in *rolelease.UndecidedInput) { in.Reads.Basis = w.basis }, rolelease.ErrInvalidRequest},
				"the history of another stream": {func(in *rolelease.UndecidedInput) { in.History.StreamID = rcThirdStream }, rolelease.ErrIncompleteEvidence},
				"another mailbox stream": {func(in *rolelease.UndecidedInput) {
					in.History.StreamID, in.Reads.Mailbox.StreamID = rcThirdStream, rcThirdStream
				}, rolelease.ErrStreamReplaced},
				"a listing from before the lease": {func(in *rolelease.UndecidedInput) { in.Reads.Lease.Entry.Revision++ }, rolelease.ErrReadBehind},
			} {
				changed := in
				c.change(&changed)
				step, err := rolelease.DecideUndecided(changed)
				errs = append(errs, s2Expect(errors.Is(err, c.want), "on %s the decision answers %q, %v; want %v", name, step.Action, err, c.want))
			}
			return errors.Join(errs...)
		}); err != nil {
			t.Error(err)
		}
	})
}

func rcRenewedRecords(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		var sent []s2Msg
		for range 4 {
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			sent = append(sent, m)
		}
		if err := w.receive(ctx, sent[0]); err != nil {
			return err
		}
		pending, told, gone, last := sent[0], sent[1], sent[2], sent[3]
		if err := errors.Join(w.receive(ctx, told), w.receive(ctx, gone), w.receive(ctx, last), w.putCopyRecord(pending.copy, rolelease.CopyPending), w.putCopyRecord(told.copy, rolelease.CopyTold), w.putCopyRecord(gone.copy, rolelease.CopyPending), w.mailbox.Delete(gone.seq)); err != nil {
			return err
		}
		for _, m := range []s2Msg{pending, told} {
			if err := w.dropKey(ctx, m.key); err != nil {
				return err
			}
		}
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		records, err := w.copyRecords(ctx)
		if err != nil || len(records) != 2 {
			return errors.Join(err, fmt.Errorf("after the restore the copies' records are %+v, want those of %d and %d", records, pending.seq, told.seq))
		}
		var errs []error
		for n, m := range []s2Msg{pending, told} {
			r := records[n]
			errs = append(errs, s2Expect(r.Sequence == m.seq && r.State == rolelease.CopyPending && r.StreamID == w.basis.StreamID && r.Nonce == s3Hex(0xc0),
				"the record of the copy at %d is %+v, want it pending under the stream %s with its own nonce", m.seq, r.CopyRecord, w.basis.StreamID))
		}
		return errors.Join(append(errs, s2Expect(len(w.actions(rolelease.RecoverRebuild)) == 0, "the recovery made %d send records of copies that only their own records decide", len(w.actions(rolelease.RecoverRebuild))))...)
	})
}

func rcRecordRows() []recRow[rcImpl] {
	return []recRow[rcImpl]{{"records-over-a-restored-mailbox", rcRenewedRecords}}
}

func rcRecordFaults() []recFault[rcImpl] {
	return []recFault[rcImpl]{
		{"drop-the-records-of-the-stream-before", "records-over-a-restored-mailbox", rcInputWith(rcHideCopyRecords(func(rolelease.KeyInfo) bool { return true }))},
		{"take-a-told-record-with-its-marker-gone", "records-over-a-restored-mailbox", rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action != rolelease.RecoverCopyRecord {
				return step, nil
			}
			var err error
			step.Write, err = rcRewrite(step.Write, "copy.", func(key string, value []byte) ([]byte, error) {
				record, err := rolelease.DecodeCopyRecord(key, value)
				if err != nil {
					return nil, err
				}
				record.State, record.EndedBy = rolelease.CopyTold, &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: rcOldStream, Sequence: 7}
				return rolelease.EncodeCopyRecord(key, record)
			})
			return step, err
		})},
	}
}

func TestARecoveryKeepsTheRecordsOfSingleCopies(t *testing.T) {
	recRunRows(t, rcReal(), rcRecordRows(), rcRecordFaults())
}

const rcSleeper = "ses_05sleeper"

func (w *rcWorld) suspend(change func(r *rolelease.SuspendRecord)) error {
	role := suspendedRole(rcSleeper, recRole, 9)
	record := rolelease.SuspendRecord{Session: rcSleeper, State: rolelease.SuspendComplete, Form: suspendForm(4, role), MadeAt: time.Now().UTC()}
	change(&record)
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindSuspended, Session: rcSleeper})
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeSuspendRecord(key, record)
	if err == nil {
		w.suspends.Put(key, value)
	}
	return err
}

func (w *rcWorld) suspended() (rolelease.SuspendRecord, error) {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindSuspended, Session: rcSleeper})
	if err != nil {
		return rolelease.SuspendRecord{}, err
	}
	entry, _ := w.suspends.Peek(key)
	return rolelease.DecodeSuspendRecord(key, entry.Value)
}

func rcHeldBy(w *rcWorld, session string) error {
	active := w.lease().Active
	held := active != nil && active.Holder != nil
	if session == "" {
		return s2Expect(active != nil && !held && active.Pair == rolelease.FirstPair(w.gen, false), "the lease is %+v, want a vacant one at the generation's first pair", active)
	}
	return s2Expect(held && active.Holder.Session == session && active.Pair == rolelease.FirstPair(w.gen, true), "the lease is %+v, want it held by %s at the generation's first held pair", active, session)
}

func rcHolderRows() []recRow[rcImpl] {
	keeps := func(*rolelease.SuspendRecord) {}
	paired := func(w *rcWorld, state rolelease.SuspendState, pair rolelease.Pair) error {
		record, err := w.suspended()
		return errors.Join(err, s2Expect(record.State == state && record.Form.Roles[0].Pair == pair, "the suspend record is %s with the pair %+v, want %s with %+v", record.State, record.Form.Roles[0].Pair, state, pair))
	}
	return []recRow[rcImpl]{
		{"record-newer-than-the-restored-lease", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				return errors.Join(w.suspend(keeps), w.recover(ctx, true), rcHeldBy(w, rcSleeper), paired(w, rolelease.SuspendComplete, rolelease.FirstPair(w.gen, true)), w.opened(ctx))
			})
		}},
		{"restored-lease-newer-than-the-record", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				newer := w.lease()
				newer.Active.Pair = leasetest.Pair(s3Gen, 12)
				w.put(newer)
				return errors.Join(w.suspend(keeps), w.recover(ctx, true), rcHeldBy(w, s2Holder), paired(w, rolelease.SuspendComplete, leasetest.Pair(3, 9)))
			})
		}},
		{"role-that-was-leaving", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				return errors.Join(w.suspend(func(r *rolelease.SuspendRecord) { r.Form.Roles[0].Leaving = true }), w.recover(ctx, true), rcHeldBy(w, ""), paired(w, rolelease.SuspendLost, leasetest.Pair(3, 9)))
			})
		}},
		{"role-that-its-record-does-not-name-over-a-crash", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				held := w.lease()
				push, scope := leasetest.Context(rcSleeper, recProject)
				held.Active.Holder = &rolelease.Holder{Session: rcSleeper, ClientInstanceID: "proc-1", LivePushContext: push, Context: &scope, ClaimedAt: rolelease.RecordTime(time.Now())}
				w.put(held)
				if err := w.suspend(func(r *rolelease.SuspendRecord) { r.Form.Roles[0].Role = "INFRA.planner" }); err != nil {
					return err
				}
				w.after = func(step rolelease.RecoveryStep) error {
					if step.Action != rolelease.RecoverHolder && step.Action != rolelease.RecoverSuspendRecord {
						return nil
					}
					w.after = nil
					return errS3Crash
				}
				if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the recovery that stops between the lease and the record answers %v", err)
				}
				return errors.Join(w.recover(ctx, true), rcHeldBy(w, ""), paired(w, rolelease.SuspendLost, leasetest.Pair(3, 9)))
			})
		}},
		{"record-alone", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				w.leases.Recreate()
				return errors.Join(w.suspend(keeps), w.recover(ctx, true), rcHeldBy(w, rcSleeper), w.opened(ctx))
			})
		}},
		{"record-alone-under-a-mark", func(impl rcImpl) error {
			return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				w.leases.Recreate()
				bad, err := w.badCopy(ctx, recProject)
				if err := errors.Join(err, w.suspend(keeps), w.recover(ctx, true), w.markAt(w.inMailbox(bad), true)); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				return errors.Join(w.decideMarked(ctx), rcHeldBy(w, rcSleeper), w.opened(ctx))
			})
		}},
	}
}

func rcHolderFaults() []recFault[rcImpl] {
	unread := rcInputWith(func(in *rolelease.RecoveryInput) {
		in.HolderAfterLoss = func(rolelease.HolderAfterLossInput) (rolelease.HolderAfterLoss, error) {
			return rolelease.HolderAfterLoss{}, nil
		}
	})
	return []recFault[rcImpl]{
		{"compare-the-pair-that-the-move-wrote", "record-newer-than-the-restored-lease", rcInputWith(func(in *rolelease.RecoveryInput) {
			generation := in.Basis.Generation
			in.HolderAfterLoss = func(loss rolelease.HolderAfterLossInput) (rolelease.HolderAfterLoss, error) {
				if loss.Restored != nil {
					moved := *loss.Restored
					moved.Pair = rolelease.FirstPair(generation, true)
					loss.Restored = &moved
				}
				return rcHolderAfterLoss(loss)
			}
		})},
		{"let-the-record-win-over-a-newer-lease", "restored-lease-newer-than-the-record", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.HolderAfterLoss = func(loss rolelease.HolderAfterLossInput) (rolelease.HolderAfterLoss, error) {
				loss.Restored = nil
				return rcHolderAfterLoss(loss)
			}
		})},
		{"keep-the-holder-of-a-leaving-role", "role-that-was-leaving", unread},
		{"lose-the-record-before-the-lease-is-vacant", "role-that-its-record-does-not-name-over-a-crash", rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			records, err := in.Suspended.All()
			if err != nil || step.Action != rolelease.RecoverHolder || records[0].State == rolelease.SuspendLost {
				return step, err
			}
			lost := records[0].SuspendRecord
			lost.State = rolelease.SuspendLost
			value, err := rolelease.EncodeSuspendRecord(records[0].Key, lost)
			batch := rolelease.NewBatch(rolelease.SuccessionBucket, []rolelease.WriteKind{rolelease.WriteSuspendRecord}, rolelease.UpdateOp(records[0].Key, value, records[0].Revision))
			return rolelease.RecoveryStep{Action: rolelease.RecoverSuspendRecord, Write: &batch}, err
		})},
		{"leave-the-role-vacant", "record-alone", unread},
		{"leave-the-role-vacant", "record-alone-under-a-mark", rcMarkedWith(func(in *rolelease.UndecidedInput) {
			in.Reads.HolderAfterLoss = func(rolelease.HolderAfterLossInput) (rolelease.HolderAfterLoss, error) {
				return rolelease.HolderAfterLoss{}, nil
			}
		})},
	}
}

func TestARecoveryTakesTheHolderFromItsSuspendRecord(t *testing.T) {
	recRunRows(t, rcReal(), rcHolderRows(), rcHolderFaults())
}
