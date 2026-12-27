package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func rcExactRows() []recRow[rcImpl] {
	return []recRow[rcImpl]{
		{"completed-copy-keeps-its-identity", rcCompletedKeepsIdentity},
		{"open-record-keeps-its-decision", rcOpenKeepsDecision},
		{"handled-copy-without-a-record", rcHandledOrphan},
		{"refusal-marker-first", rcRefusalMarkerFirst},
		{"compacted-copy-owes-nothing", rcCompactedOwesNothing},
		{"clear-keeps-the-checked-marker", rcClearKeepsChecked},
		{"owed-copy-is-decided", rcOwedIsDecided},
		{"notice-of-the-exact-copy", rcNoticeOfTheCopy},
		{"purged-record-of-an-expired-copy", rcPurgedRecord},
	}
}

func rcPurgedRecord(impl rcImpl) error {
	var errs []error
	for _, collected := range []bool{false, true} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, before, err := toldExpiry(ctx, w)
			if err != nil {
				return err
			}
			synctest.Sleep(rolelease.AnswerWindow)
			if err := errors.Join(w.purgedAlone(ctx), w.looksUp(ctx, "after the purge", m.pub, rolelease.LookupNew)); err != nil {
				return err
			}
			w.mailbox.Restore(before, rcNewStream)
			w.blind = func(in *rolelease.RecoveryInput) {
				if collected {
					in.Keys.Entries = slices.DeleteFunc(in.Keys.Entries, func(e rolelease.Entry) bool { return e.Deleted })
				}
			}
			if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
				return err
			}
			markers := slices.DeleteFunc(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool {
				return s2Header(c, native.HeaderGapKind) != native.GapKindExpired || s2Header(c, native.HeaderGapSeq) != fmt.Sprint(m.seq)
			})
			return errors.Join(s2Expect(len(markers) == 1, "the restored mailbox holds %d expired markers of the copy at %d, want the lost one again", len(markers), m.seq),
				s2Expect(w.noticeCount(m.pub) == 1 && !w.delivers(m), "the expired copy's sender has %d notices and the copy is delivered %t, want the one that stood and no delivery", w.noticeCount(m.pub), w.delivers(m)))
		}); err != nil {
			errs = append(errs, fmt.Errorf("the delete marker is collected %t: %w", collected, err))
		}
	}
	return errors.Join(errs...)
}

func rcAdmitCopied(ctx context.Context, w *rcWorld, pub string) (s2Msg, error) {
	send := rcSend(pub, recProject)
	w.ids[pub] = rolelease.SendKeyHash(*send.Caller, pub)
	return w.admit(ctx, rolelease.AdmissionKey(w.gen, w.ids[pub]), send, "copied")
}

func rcCompletedKeepsIdentity(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := rcAdmitCopied(ctx, w, "pub-a")
		if err != nil {
			return err
		}
		w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
		if err := errors.Join(w.recover(ctx, true), w.completeAccepting(ctx, m.pub)); err != nil {
			return err
		}
		completed, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		return errors.Join(err,
			s2Expect(completed.State == rolelease.SendStored && completed.Copy.StreamID == s3MailboxStream, "the completed record is %s with the copy %+v, want the identity %s that the copy was stored under", completed.State, completed.Copy, s3MailboxStream),
			s2Expect(record.State == rolelease.SendStored && record.Decision == nil && w.delivers(m), "after the next recovery the record is %s with the decision %+v and its copy is delivered %t", record.State, record.Decision, w.delivers(m)),
			w.receive(ctx, m))
	})
}

func rcOpenKeepsDecision(impl rcImpl) error {
	var errs []error
	for _, reason := range []rolelease.NoticeReason{rolelease.NoticeExpired, rolelease.NoticeRefused} {
		for _, evidence := range []bool{true, false} {
			if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				return rcOpenKeepsRun(ctx, w, reason, evidence)
			}); err != nil {
				errs = append(errs, fmt.Errorf("a %s decision of a record restored as accepting, its evidence kept %t: %w", reason, evidence, err))
			}
		}
	}
	return errors.Join(errs...)
}

func rcOpenKeepsRun(ctx context.Context, w *rcWorld, reason rolelease.NoticeReason, evidence bool) error {
	m, err := rcAdmitCopied(ctx, w, "pub-a")
	if err != nil {
		return err
	}
	cut := w.leases.Cut()
	if err := errors.Join(w.completeAccepting(ctx, m.pub), rcCommit(ctx, w, m, reason)); err != nil {
		return err
	}
	o, err := rcFinish(ctx, w, m, reason)
	if err != nil {
		return err
	}
	if !evidence {
		err = errors.Join(rcForget(w.notes, rcIsLetter), rcForget(w.mailbox, s2IsMarker))
	}
	if err := errors.Join(err, w.mailbox.Delete(m.seq)); err != nil {
		return err
	}
	w.leases.Restore(cut)
	var problems []error
	for _, when := range []string{"after the recovery", "after the next recovery, which lost the marker"} {
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return fmt.Errorf("%s: %w", when, err)
		}
		record, err := w.recordAt(m.pub)
		if when != "after the recovery" && errors.Is(err, rolelease.ErrNotFound) {
			record, err = rcLatestRecord(w, m.pub)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", when, err)
		}
		facts := rolelease.RefusalFacts{}
		if evidence && reason == rolelease.NoticeRefused {
			facts = *o.record.Decision.Refusal
		}
		notice, _, _ := w.noticeOf(m.pub)
		problems = append(problems,
			s2Expect(record.State == rolelease.SendSettled && record.Decision != nil && record.Decision.Reason == reason && !record.Decision.Owed && record.MarkerOnly && record.OriginalCopy() == nil, "%s the record is %s with the decision %+v, a marker alone %t", when, record.State, record.Decision, record.MarkerOnly),
			s2Expect(w.noticeCount(m.pub) == 1 && notice.MsgID == o.notice.MsgID, "%s %d notices are stored, the first %s; want the committed %s", when, w.noticeCount(m.pub), notice.MsgID, o.notice.MsgID),
			s2Expect(rcDataCopies(w, m.pub) == 0 && w.state(recProject).Pending == nil, "%s %d copies are stored and the slot holds %+v", when, rcDataCopies(w, m.pub), w.state(recProject).Pending))
		if record.Decision != nil && record.Decision.Refusal != nil {
			problems = append(problems, s2Expect(*record.Decision.Refusal == facts, "%s the record keeps the refusal %+v, want %+v", when, *record.Decision.Refusal, facts))
		}
		if err := rcForget(w.mailbox, s2IsMarker); err != nil {
			return err
		}
	}
	return errors.Join(problems...)
}

func rcHandledOrphan(impl rcImpl) error {
	return errors.Join(
		rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := rcHandledWithoutRecord(ctx, w)
			if err != nil {
				return err
			}
			if err := errors.Join(w.recover(ctx, true), w.settle(ctx, m.pub)); err != nil {
				return err
			}
			record, err := w.recordAt(m.pub)
			if err != nil {
				return err
			}
			answer, err := rcFirstReply(w, w.byPub[m.pub], "the received copy's retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
			return errors.Join(err, s3Answer(answer, s3StoredAnswer()),
				s2Expect(record.State == rolelease.SendSettled && record.Decision == nil && !w.delivers(m) && w.noticeCount(m.pub) == 0, "the rebuilt record of a received copy is %s with the decision %+v, delivered %t, with %d notices", record.State, record.Decision, w.delivers(m), w.noticeCount(m.pub)))
		}),
		rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := rcHandledWithoutRecord(ctx, w)
			if err != nil {
				return err
			}
			if w.basis, err = w.rc.capture(rcMovingCopy(w.gen), rolelease.MailboxInfo{StreamID: s3MailboxStream, LastSequence: m.seq}, rolelease.RecoveryEvidence{LeaseStreamID: w.leaseStream}, time.Now()); err != nil {
				return err
			}
			err = w.drive(ctx, func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				for i, c := range in.Copies {
					if c.Sequence == m.seq {
						in.Copies[i].Body = []byte("garbage")
					}
				}
				return w.rc.decide(in)
			}, rolelease.RecoverReady)
			return errors.Join(err, w.markAt(w.inMailbox(m.copy), true))
		}))
}

func rcHandledWithoutRecord(ctx context.Context, w *rcWorld) (s2Msg, error) {
	cut := w.leases.Cut()
	m, err := w.post(ctx, recProject)
	if err != nil {
		return m, err
	}
	if err := w.receive(ctx, m); err != nil {
		return m, err
	}
	handled := w.entry(w.key).Value
	w.leases.Restore(cut)
	w.leases.Put(w.key, handled)
	return m, nil
}

func rcRefusalMarkerFirst(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		refused, other := "pub-a", "pub-b"
		if rolelease.SendKeyHash(*s3Caller(), refused) < rolelease.SendKeyHash(*s3Caller(), other) {
			refused, other = other, refused
		}
		cut := w.mailbox.Cut()
		m, err := w.postSend(ctx, rcSend(refused, recProject))
		if err != nil {
			return err
		}
		if err := rcCommit(ctx, w, m, rolelease.NoticeRefused); err != nil {
			return err
		}
		if _, err := rcFinish(ctx, w, m, rolelease.NoticeRefused); err != nil {
			return err
		}
		n, err := w.postSend(ctx, rcSend(other, recProject))
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, rcNewStream)
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		first, second := rcLostMarker(w.atReady, m), rcLostMarker(w.atReady, n)
		if first == nil || second == nil {
			return fmt.Errorf("at readiness the refusal's marker is %v and the lost copy's %v", first, second)
		}
		return s2Expect(first.Sequence < second.Sequence && w.state(recProject).Handled < second.Sequence, "the refusal's marker lies at %d, the lost copy's at %d and handled is %d; want the refusal's first and no position past the other", first.Sequence, second.Sequence, w.state(recProject).Handled)
	})
}

func rcCompactedOwesNothing(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		sent, err := rcPosts(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		if _, err := rcCompact(ctx, w); err != nil {
			return err
		}
		if err := rcForget(w.notes, rcIsNotice); err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		return s2Expect(w.noticeCount(sent[0].pub) == 0 && w.noticeCount(sent[1].pub) == 0, "the compacted copies' senders are told %d and %d times more", w.noticeCount(sent[0].pub), w.noticeCount(sent[1].pub))
	})
}

func rcClearKeepsChecked(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, _, err := rcEndedLost(ctx, w, true)
		if err != nil {
			return err
		}
		before, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		if before.Decision.Evidence == nil {
			return errors.New("the recovery's loss names no marker")
		}
		if err := w.owedPass(ctx); err != nil {
			return err
		}
		if err := errors.Join(w.mailbox.Lose(before.Decision.Evidence.Sequence)); err != nil {
			return err
		}
		synctest.Sleep(time.Hour * 25)
		if err := w.finish(ctx); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		marker := rcLostMarker(w.mailbox.Stored(), m)
		if marker == nil {
			return errors.New("the clear left no lost marker")
		}
		return s2Expect(!record.Decision.Owed && record.Decision.Evidence != nil && record.Decision.Evidence.Sequence == marker.Sequence, "the cleared loss names the marker %+v, want the stored one at %d; its first lay at %d", record.Decision.Evidence, marker.Sequence, before.Decision.Evidence.Sequence)
	})
}

func rcOwedIsDecided(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		sent, err := rcPosts(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		cut := w.leases.Cut()
		for _, m := range sent {
			if err := rcCommit(ctx, w, m, rolelease.NoticeExpired); err != nil {
				return err
			}
			if _, err := rcFinish(ctx, w, m, rolelease.NoticeExpired); err != nil {
				return err
			}
		}
		vanished := sent[1]
		if err := errors.Join(rcForget(w.mailbox, s2IsMarker), w.mailbox.Delete(vanished.seq)); err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(vanished.pub)
		if err != nil {
			return err
		}
		if record.Original == nil || record.Original.Sequence != vanished.seq {
			return fmt.Errorf("the vanished copy's record holds the copy %+v and the original %+v; want its marker's place, since its one earlier copy is decided", record.Copy, record.Original)
		}
		if err := w.finish(ctx); err != nil {
			return err
		}
		return s2Expect(w.noticeCount(sent[0].pub) == 1 && w.noticeCount(vanished.pub) == 1 && !w.delivers(sent[0]), "the two expired copies have %d and %d notices, and the retained one is delivered %t", w.noticeCount(sent[0].pub), w.noticeCount(vanished.pub), w.delivers(sent[0]))
	})
}

func rcNoticeOfTheCopy(impl rcImpl) error {
	var errs []error
	for _, c := range []struct {
		name    string
		change  func(n *rolelease.SentNotice)
		notices int
	}{
		{"a notice that states the copy, stored by a slower clock", func(n *rolelease.SentNotice) { n.StoredAt = n.StoredAt.Add(-200 * time.Hour) }, 1},
		{"a notice of the publication that states no copy", func(n *rolelease.SentNotice) { n.Original = nil }, 2},
		{"a notice of the publication that states another copy", func(n *rolelease.SentNotice) { n.Original.Sequence += 100 }, 2},
	} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			cut := w.leases.Cut()
			if err := rcCommit(ctx, w, m, rolelease.NoticeExpired); err != nil {
				return err
			}
			if _, err := rcFinish(ctx, w, m, rolelease.NoticeExpired); err != nil {
				return err
			}
			w.leases.Restore(cut)
			w.told = c.change
			if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
				return err
			}
			record, err := w.recordAt(m.pub)
			return errors.Join(err, s2Expect(record.State == rolelease.SendSettled && record.Decision != nil && record.Decision.Reason == rolelease.NoticeExpired && !record.Decision.Owed && w.noticeCount(m.pub) == c.notices, "the record is %s with the decision %+v and %d notices, want one expiry and %d", record.State, record.Decision, w.noticeCount(m.pub), c.notices))
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func rcExactFaults() []recFault[rcImpl] {
	seen := func(change func(in *rolelease.RecoveryInput)) rcImpl {
		return rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				change(&in)
				return rolelease.DecideRecovery(in)
			}
		})
	}
	notices := func(change func(n *rolelease.SentNotice, in rolelease.RecoveryInput)) rcImpl {
		return seen(func(in *rolelease.RecoveryInput) {
			in.Notices = slices.Clone(in.Notices)
			for i := range in.Notices {
				change(&in.Notices[i], *in)
			}
		})
	}
	streamIdentity := rcReal().with(func(i *rcImpl) {
		i.s2 = i.s2.with(func(s *s2Impl) {
			s.find = func(record rolelease.SendRecord, found []rolelease.MailboxCopy) (rolelease.StoredCopy, bool, error) {
				copy, ok, err := rolelease.FindRoleCopy(record, found)
				if ok {
					copy.StreamID = found[0].StreamID
				}
				return copy, ok, err
			}
		})
	})
	keepOldEvidence := rcReal().with(func(i *rcImpl) {
		i.s2 = i.s2.with(func(s *s2Impl) {
			s.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				batch, err := rolelease.ClearPendingNotice(read, project, n, p, decided)
				if err != nil || batch == nil {
					return batch, err
				}
				held, err := rolelease.DecodeAdmissionRecord(decided.Key, decided.Read.Value)
				if err != nil || held.Send.Decision == nil {
					return batch, err
				}
				return rcRewriteSend(batch, func(r *rolelease.SendRecord) { r.Decision.Evidence = held.Send.Decision.Evidence })
			}
		})
	})
	inHashOrder := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideRecovery(in)
			if err != nil || step.Action != rolelease.RecoverRepairMarker {
				return step, err
			}
			other := in
			other.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
				return err == nil && record.Send != nil && record.Send.PublicationID == step.Publish.PublicationID
			})
			if next, err := rolelease.DecideRecovery(other); err == nil && next.Action == rolelease.RecoverLossMarker {
				return next, nil
			}
			return step, nil
		}
	})
	asUndecided := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverRepairMarker {
			return step, nil
		}
		for _, e := range in.Keys.Entries {
			record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
			if err != nil || record.Send == nil || record.Send.PublicationID != step.Publish.PublicationID || record.Send.Copy == nil {
				continue
			}
			digest, err := rolelease.RecordDigest(*record.Send)
			if err != nil {
				return step, err
			}
			p, err := rolelease.GapMarker(in.Role, step.Project, rolelease.PendingNotice{PublicationID: record.Send.PublicationID, Digest: digest.String(), Sequence: record.Send.Copy.Sequence, Reason: rolelease.NoticeExpired, Nonce: rolelease.NewNonce(), EvidenceStreamID: in.Basis.StreamID})
			step.Publish = &p
			return step, err
		}
		return step, nil
	})
	return []recFault[rcImpl]{
		{"name-a-copy-by-the-streams-current-identity", "completed-copy-keeps-its-identity", streamIdentity},
		{"call-every-notice-a-loss", "open-record-keeps-its-decision", notices(func(n *rolelease.SentNotice, _ rolelease.RecoveryInput) { n.Reason = rolelease.NoticeLost })},
		{"pass-over-a-notice-that-only-names-the-copy", "open-record-keeps-its-decision", notices(func(n *rolelease.SentNotice, _ rolelease.RecoveryInput) { n.Original = nil })},
		{"skip-a-handled-copy", "handled-copy-without-a-record", seen(func(in *rolelease.RecoveryInput) {
			lease, err := rcInputLease(*in)
			if err != nil || lease.Active == nil {
				return
			}
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
				return c.Sequence <= lease.Active.Projects[recProject].Handled
			})
		})},
		{"take-the-records-in-hash-order", "refusal-marker-first", inHashOrder},
		{"tell-a-compacted-copys-sender-again", "compacted-copy-owes-nothing", seen(func(in *rolelease.RecoveryInput) {
			lease, err := rcInputLease(*in)
			if err != nil || lease.Active == nil {
				return
			}
			state := lease.Active.Projects[recProject]
			state.Retention = nil
			lease.Active.Projects[recProject] = state
			if value, err := rolelease.EncodeLease(lease); err == nil {
				in.Lease.Entry.Value = value
			}
		})},
		{"keep-the-vanished-markers-place", "clear-keeps-the-checked-marker", keepOldEvidence},
		{"count-an-owed-copy-as-undecided", "owed-copy-is-decided", asUndecided},
		{"take-the-role-copies-for-the-whole-stream", "decision-evidence-precedes-receipt", seen(func(in *rolelease.RecoveryInput) {
			in.Sequences = slices.Clone(in.Sequences)
			for i := range in.Sequences {
				in.Sequences[i].Empty = !slices.ContainsFunc(in.Copies, func(c rolelease.MailboxCopy) bool {
					return c.Sequence == in.Sequences[i].Sequence && strings.HasPrefix(c.Subject, s2Subject(recProject))
				})
			}
		})},
		{"match-a-notice-by-its-digest-alone", "notice-of-the-exact-copy", notices(func(n *rolelease.SentNotice, in rolelease.RecoveryInput) {
			for _, c := range in.Copies {
				if s2Header(c, native.HeaderPublicationDigest) == s2Header(n.MailboxCopy, native.HeaderPublicationDigest) && !s2IsMarker(c) {
					n.Original = &rolelease.StreamPosition{StreamID: s2Header(c, native.HeaderMailboxStreamID), Sequence: c.Sequence}
				}
			}
		})},
		{"compare-two-streams-times", "notice-of-the-exact-copy", notices(func(n *rolelease.SentNotice, in rolelease.RecoveryInput) {
			for _, c := range in.Copies {
				if c.PublicationID == n.PublicationID && n.StoredAt.Before(c.StoredAt) {
					n.Original = nil
				}
			}
		})},
		{"take-a-purged-records-delete-marker-for-a-record", "purged-record-of-an-expired-copy", seen(func(in *rolelease.RecoveryInput) {
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
				return slices.ContainsFunc(in.Keys.Entries, func(e rolelease.Entry) bool {
					return e.Deleted && strings.HasPrefix(e.Key, "adm.") && strings.HasSuffix(e.Key, rolelease.SendKeyHash(rcSending(rcSender()), c.PublicationID))
				})
			})
		})},
	}
}
