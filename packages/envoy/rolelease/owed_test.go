package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type rcOutcome struct {
	m      s2Msg
	reason rolelease.NoticeReason
	record rolelease.SendRecord
	notice rolelease.MailboxCopy
}

func rcCommit(ctx context.Context, w *rcWorld, m s2Msg, reason rolelease.NoticeReason) error {
	if reason == rolelease.NoticeRefused {
		_, err := rcRefused(ctx, w, m)
		return err
	}
	synctest.Sleep(rolelease.ExpiryWindow)
	_, err := rcExpireOnly(ctx, w, m)
	return err
}

func rcCommitLoss(ctx context.Context, w *rcWorld) (s2Msg, error) {
	w.n++
	send := rcSend(fmt.Sprintf("pub-%d", w.n), recProject)
	hash := rolelease.SendKeyHash(*send.Caller, send.PublicationID)
	w.ids[send.PublicationID] = hash
	m, err := w.admit(ctx, rolelease.AdmissionKey(w.gen, hash), send, "admitted")
	if err != nil {
		return m, err
	}
	synctest.Sleep(rolelease.OldRecordAge)
	record, read, err := w.record(m.key)
	if err != nil {
		return m, err
	}
	batch, err := w.impl.endOld(m.key, read, time.Now())
	if err != nil {
		return m, err
	}
	if err := w.apply(ctx, batch); err != nil {
		return m, err
	}
	d, err := plainOwed(w.read(), m.key, w.entry(m.key), rolelease.PrefixScan{}, s3MailboxStream)
	if err != nil {
		return m, err
	}
	m.copy.Digest, err = rolelease.RecordDigest(record)
	return m, errors.Join(err, w.apply(ctx, d.Write))
}

func rcFinish(ctx context.Context, w *rcWorld, m s2Msg, reason rolelease.NoticeReason) (rcOutcome, error) {
	o := rcOutcome{m: m, reason: reason}
	if n := w.state(recProject).Pending.Notice; n != nil {
		p, err := rolelease.GapMarker(recRole, recProject, *n)
		if err == nil {
			p, err = w.impl.bindGap(p, w.lastOn(ctx, w.mailbox, p.Subject))
		}
		if err == nil {
			_, err = w.mailbox.Publish(ctx, p)
		}
		if err != nil {
			return o, err
		}
	}
	if _, err := rcRotateNonce(ctx, w); err != nil {
		return o, err
	}
	if _, err := w.drain(ctx, recProject); err != nil {
		return o, err
	}
	record, err := w.recordAt(m.pub)
	if err != nil {
		return o, err
	}
	o.record = record
	notice, _, ok := w.noticeOf(m.pub)
	if !ok || w.state(recProject).Pending != nil || record.Decision == nil || record.Decision.Owed || record.Decision.Reason != reason {
		return o, fmt.Errorf("the finished %s decision of %s left the slot %+v, the decision %+v and its notice stored %t", reason, m.pub, w.state(recProject).Pending, record.Decision, ok)
	}
	o.notice = notice
	return o, nil
}

func rcForget(m *leasetest.Mailbox, lost func(c rolelease.MailboxCopy) bool) error {
	for _, c := range m.Stored() {
		if lost(c) {
			if err := m.Lose(c.Sequence); err != nil {
				return err
			}
		}
	}
	return nil
}

func rcIsNotice(c rolelease.MailboxCopy) bool { return s2Header(c, s2ReasonHeader) != "" }

func rcIsLetter(c rolelease.MailboxCopy) bool { return c.Subject == s2DeadLetterSubject(recProject) }

func (w *rcWorld) finish(ctx context.Context) error {
	for range 20 {
		landed := len(w.journal.Landed())
		if err := w.owedPass(ctx); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		if len(w.journal.Landed()) == landed {
			return nil
		}
	}
	return errors.New("the passes still write after 20 rounds")
}

func (w *rcWorld) delivers(m s2Msg) bool {
	d, err := w.impl.deliver(w.lease(), m.copy, w.recordOf(m.copy))
	return err == nil && d.Data
}

func (o rcOutcome) kept(w *rcWorld) error {
	record, err := rcLatestRecord(w, o.m.pub)
	if err != nil {
		return err
	}
	if record.Decision == nil {
		return fmt.Errorf("the record of %s holds no decision", o.m.pub)
	}
	notice, _, _ := w.noticeOf(o.m.pub)
	got, want := *record.Decision, *o.record.Decision
	got.Evidence, want.Evidence = nil, nil
	return errors.Join(
		s2Expect(w.noticeCount(o.m.pub) == 1 && notice.MsgID == o.notice.MsgID && string(notice.Body) == string(o.notice.Body) && s2Header(notice, s2ReasonHeader) == string(o.reason),
			"%d notices of %s are stored, the first %s %s; want the committed %s %s", w.noticeCount(o.m.pub), o.m.pub, notice.MsgID, notice.Body, o.notice.MsgID, o.notice.Body),
		s2Expect(record.State == o.record.State && reflect.DeepEqual(got, want), "the record of %s is %s with the decision %+v, want %s with %+v", o.m.pub, record.State, got, o.record.State, want),
		s2Expect(reflect.DeepEqual(record.Source, o.record.Source) && reflect.DeepEqual(record.OriginalCopy(), o.record.OriginalCopy()), "the record of %s keeps %+v of the copy %+v, want %+v of %+v", o.m.pub, record.Source, record.OriginalCopy(), o.record.Source, o.record.OriginalCopy()),
		s2Expect(w.state(recProject).Pending == nil, "the slot still holds %+v", w.state(recProject).Pending),
	)
}

func (o rcOutcome) evidence(w *rcWorld) error {
	if o.reason == rolelease.NoticeRefused {
		return errors.Join(s2DeadLetterOf(w.s2World, o.m, s3MailboxStream), s2Expect(w.markerCount(recProject) == 0, "the refusal stored %d markers", w.markerCount(recProject)))
	}
	marker := rcFind(w.mailbox.Stored(), s2Subject(recProject), rolelease.MarkerMsgID(o.m.copy.Digest, o.reason))
	covers := ""
	if o.reason == rolelease.NoticeExpired {
		covers = fmt.Sprint(o.m.seq)
	}
	return s2Expect(marker != nil && w.markerCount(recProject) == 1 && s2Header(*marker, native.HeaderGapSeq) == covers, "%d markers are stored and that of %s is %v, want one that covers %q", w.markerCount(recProject), o.m.pub, marker, covers)
}

func rcG7(impl rcImpl) error {
	var errs []error
	lose := map[string]func(w *rcWorld, o rcOutcome) error{
		"nothing":    func(*rcWorld, rcOutcome) error { return nil },
		"the notice": func(w *rcWorld, _ rcOutcome) error { return rcForget(w.notes, rcIsNotice) },
		"the evidence": func(w *rcWorld, _ rcOutcome) error {
			return errors.Join(rcForget(w.notes, rcIsLetter), rcForget(w.mailbox, s2IsMarker))
		},
		"every write of it and the original": func(w *rcWorld, o rcOutcome) error {
			return errors.Join(rcForget(w.notes, func(rolelease.MailboxCopy) bool { return true }),
				rcForget(w.mailbox, func(c rolelease.MailboxCopy) bool { return s2IsMarker(c) || c.PublicationID == o.m.pub }))
		},
	}
	for _, reason := range []rolelease.NoticeReason{rolelease.NoticeExpired, rolelease.NoticeRefused, rolelease.NoticeLost} {
		for name, forget := range lose {
			if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				read, err := w.post(ctx, recProject)
				if err != nil {
					return err
				}
				if err := w.receive(ctx, read); err != nil {
					return err
				}
				var m s2Msg
				if reason == rolelease.NoticeLost {
					m, err = rcCommitLoss(ctx, w)
				} else if m, err = w.post(ctx, recProject); err == nil {
					err = rcCommit(ctx, w, m, reason)
				}
				if err != nil {
					return err
				}
				o, err := rcFinish(ctx, w, m, reason)
				if err != nil {
					return err
				}
				unread, err := w.post(ctx, recProject)
				if err != nil {
					return err
				}
				if err := errors.Join(forget(w, o), w.mailbox.Delete(read.seq)); err != nil {
					return err
				}
				before := w.state(recProject)
				w.onReady = func() error {
					after := w.state(recProject)
					return errors.Join(
						s2Expect(after.Floor == before.Floor && after.Handled == before.Handled && w.delivers(unread), "before serving the floor is %d and handled %d, and the unread copy is delivered %t; want %d, %d and delivered", after.Floor, after.Handled, w.delivers(unread), before.Floor, before.Handled),
						s2Expect(reason != rolelease.NoticeLost || w.markerCount(recProject) == 1, "before serving %d markers of the loss are stored", w.markerCount(recProject)),
					)
				}
				if err := w.recover(ctx, true); err != nil {
					return err
				}
				repaired := len(w.actions(rolelease.RecoverDecision))
				if err := w.finish(ctx); err != nil {
					return err
				}
				return errors.Join(o.kept(w), o.evidence(w), w.receive(ctx, unread),
					s2Expect(name != "nothing" || repaired == 0, "the recovery wrote %d decisions while every write of the decision stood", repaired),
					s2Expect(w.noticeCount(read.pub) == 0, "%d notices of the received message are stored", w.noticeCount(read.pub)))
			}); err != nil {
				errs = append(errs, fmt.Errorf("a settled %s decision that lost %s: %w", reason, name, err))
			}
		}
	}
	return errors.Join(errs...)
}

func rcElsewhere(impl rcImpl) error {
	var errs []error
	for _, reason := range []rolelease.NoticeReason{rolelease.NoticeExpired, rolelease.NoticeRefused} {
		for _, keeps := range []struct {
			name             string
			evidence, notice bool
		}{{"its evidence and its notice", true, true}, {"its evidence", true, false}, {"its notice", false, true}} {
			for _, original := range []bool{true, false} {
				if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
					return rcElsewhereRun(ctx, w, reason, keeps.evidence, keeps.notice, original)
				}); err != nil {
					errs = append(errs, fmt.Errorf("a %s decision that the bucket lost while %s stands, original kept %t: %w", reason, keeps.name, original, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func rcElsewhereRun(ctx context.Context, w *rcWorld, reason rolelease.NoticeReason, evidence, notice, original bool) error {
	sent, err := rcPosts(ctx, w, recProject, 2)
	if err != nil {
		return err
	}
	m, unread := sent[0], sent[1]
	cut := w.leases.Cut()
	if err := rcCommit(ctx, w, m, reason); err != nil {
		return err
	}
	o, err := rcFinish(ctx, w, m, reason)
	if err != nil {
		return err
	}
	if !evidence {
		err = errors.Join(rcForget(w.notes, rcIsLetter), rcForget(w.mailbox, s2IsMarker))
	}
	if !notice {
		err = errors.Join(err, rcForget(w.notes, rcIsNotice))
	}
	if !original {
		err = errors.Join(err, w.mailbox.Delete(m.seq))
	}
	if err != nil {
		return err
	}
	w.leases.Restore(cut)
	w.onReady = func() error {
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		receipt, err := w.receipt(ctx, w.req(m), false)
		if err != nil {
			return err
		}
		claim, claimErr := w.claimInput(ctx, w.inputReq(m, "attempt-decided"))
		want := map[rolelease.NoticeReason]rolelease.InputOutcome{rolelease.NoticeExpired: rolelease.InputExpired, rolelease.NoticeRefused: rolelease.InputRefused}[reason]
		problems := []error{
			s2Expect(record.Decision != nil && record.Decision.Owed && record.Decision.Reason == reason, "before serving the record holds the decision %+v, want an owed %s", record.Decision, reason),
			s2Expect(!w.delivers(m) && w.delivers(unread), "before serving the decided copy is delivered %t and the unread copy %t", w.delivers(m), w.delivers(unread)),
			s2Expect(rcLostMarker(w.mailbox.Stored(), m) == nil, "the recovery stored a lost marker of the decision"),
		}
		if original {
			expiry, err := w.decideExpiry(w.read(), m.copy, record, time.Now())
			problems = append(problems, err, s2Input("the input claim of the decided copy", claim, claimErr, want),
				s2Outcome("the receipt of the decided copy", receipt, rolelease.ReceiptRetry),
				s2Expect(expiry.Outcome == rolelease.ExpiryOwed && expiry.Write == nil, "a second expiry answers %q", expiry.Outcome))
		}
		return errors.Join(problems...)
	}
	if err := w.recover(ctx, true); err != nil {
		return err
	}
	if err := w.finish(ctx); err != nil {
		return err
	}
	record, err := w.recordAt(m.pub)
	if err != nil {
		return err
	}
	stored, body, _ := w.noticeOf(m.pub)
	problems := []error{w.receive(ctx, unread),
		s2Expect(record.State == rolelease.SendSettled && record.Decision.Reason == reason && !record.Decision.Owed, "the record is %s with the decision %+v", record.State, record.Decision),
		s2Expect(w.noticeCount(m.pub) == 1 && s2Header(stored, s2ReasonHeader) == string(reason), "%d notices of %s are stored, the first a %s one", w.noticeCount(m.pub), m.pub, s2Header(stored, s2ReasonHeader)),
		s2Expect(!notice || stored.MsgID == o.notice.MsgID, "the notice is %s, want the stored %s kept", stored.MsgID, o.notice.MsgID),
		s2Expect(reflect.DeepEqual(record.Source, o.record.Source) && reflect.DeepEqual(record.OriginalCopy(), o.record.OriginalCopy()), "the record keeps %+v of %+v, want %+v of %+v", record.Source, record.OriginalCopy(), o.record.Source, o.record.OriginalCopy()),
	}
	if reason == rolelease.NoticeExpired {
		return errors.Join(append(problems, o.evidence(w), s2Expect(notice || body["read_state"] == string(rolelease.ReadUnknown), "the repeated notice says read_state %q", body["read_state"]))...)
	}
	letters := map[bool]int{true: 1, false: 0}[evidence]
	facts := rolelease.RefusalFacts{}
	if evidence {
		facts = *o.record.Decision.Refusal
	}
	return errors.Join(append(problems,
		s2Expect(*record.Decision.Refusal == facts, "the record keeps the refusal %+v, want %+v", *record.Decision.Refusal, facts),
		s2Expect(len(w.deadLetters(ctx, recProject)) == letters, "%d dead letters are stored, want %d", len(w.deadLetters(ctx, recProject)), letters),
		s2Expect(w.markerCount(recProject) == 0, "the refusal stored %d markers", w.markerCount(recProject)))...)
}

func rcDurable(impl rcImpl) error {
	return errors.Join(rcTwoDecisions(impl), rcDecisionBehindUnread(impl), rcSettledThroughRestart(impl))
}

func rcTwoDecisions(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		sent, err := rcPosts(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		cut := w.leases.Cut()
		for i, reason := range []rolelease.NoticeReason{rolelease.NoticeRefused, rolelease.NoticeExpired} {
			if err := rcCommit(ctx, w, sent[i], reason); err != nil {
				return err
			}
			if _, err := rcFinish(ctx, w, sent[i], reason); err != nil {
				return err
			}
		}
		if err := rcForget(w.notes, rcIsNotice); err != nil {
			return err
		}
		w.leases.Restore(cut)
		w.notes.SetMaxBytes(w.notes.StoredBytes())
		withheld := func(when string) error {
			return s2Expect(!w.delivers(sent[0]) && !w.delivers(sent[1]) && w.noticeCount(sent[0].pub)+w.noticeCount(sent[1].pub) == 0,
				"%s the decided copies are delivered %t and %t with %d and %d notices", when, w.delivers(sent[0]), w.delivers(sent[1]), w.noticeCount(sent[0].pub), w.noticeCount(sent[1].pub))
		}
		w.onReady = func() error {
			problems := []error{withheld("before serving")}
			for i, reason := range []rolelease.NoticeReason{rolelease.NoticeRefused, rolelease.NoticeExpired} {
				record, err := w.recordAt(sent[i].pub)
				problems = append(problems, err, s2Expect(record.Decision != nil && record.Decision.Owed && record.Decision.Reason == reason, "before serving the record of %s holds %+v, want an owed %s", sent[i].pub, record.Decision, reason))
			}
			return errors.Join(problems...)
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		if err := errors.Join(w.finish(ctx), withheld("at the full store"), w.finish(ctx), withheld("after a restart at the full store")); err != nil {
			return err
		}
		w.notes.SetMaxBytes(0)
		if err := w.finish(ctx); err != nil {
			return err
		}
		next, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		state := w.state(recProject)
		problems := []error{s2Expect(!w.delivers(sent[0]) && !w.delivers(sent[1]) && w.delivers(next), "after both drains the decided copies are delivered %t and %t, and a new one %t", w.delivers(sent[0]), w.delivers(sent[1]), w.delivers(next)),
			s2Expect(state.Pending == nil && state.Handled == sent[0].seq && state.Floor == sent[1].seq, "the drains left %+v, want handled %d and floor %d", state, sent[0].seq, sent[1].seq)}
		for i, reason := range []rolelease.NoticeReason{rolelease.NoticeRefused, rolelease.NoticeExpired} {
			notice, _, _ := w.noticeOf(sent[i].pub)
			problems = append(problems, s2Expect(w.noticeCount(sent[i].pub) == 1 && s2Header(notice, s2ReasonHeader) == string(reason), "%d notices of %s are stored, the first a %s one, want one %s", w.noticeCount(sent[i].pub), sent[i].pub, s2Header(notice, s2ReasonHeader), reason))
		}
		return errors.Join(problems...)
	})
}

func rcDecisionBehindUnread(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		sent, err := rcPosts(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		earlier, m := sent[0], sent[1]
		cut := w.leases.Cut()
		if err := w.receive(ctx, earlier); err != nil {
			return err
		}
		if err := rcCommit(ctx, w, m, rolelease.NoticeExpired); err != nil {
			return err
		}
		if _, err := rcFinish(ctx, w, m, rolelease.NoticeExpired); err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		if err := w.finish(ctx); err != nil {
			return err
		}
		waiting, state := w.recordOf(m.copy), w.state(recProject)
		waits := errors.Join(
			s2Expect(waiting.Decision != nil && waiting.Decision.Owed && state.Pending == nil && state.Floor == 0 && state.Handled == 0, "behind the unread copy the record holds %+v and the lease %+v, want the decision owed and no slot or position taken", waiting.Decision, state),
			s2Expect(w.delivers(earlier) && !w.delivers(m), "the earlier copy is delivered %t and the decided one %t", w.delivers(earlier), w.delivers(m)),
		)
		if err := errors.Join(waits, w.receive(ctx, earlier), w.finish(ctx)); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		return errors.Join(err, s2Expect(record.State == rolelease.SendSettled && w.noticeCount(m.pub) == 1 && w.noticeCount(earlier.pub) == 0, "the decided record ends %s with %d notices, and the received one has %d", record.State, w.noticeCount(m.pub), w.noticeCount(earlier.pub)))
	})
}

func rcSettledThroughRestart(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := rcCommit(ctx, w, m, rolelease.NoticeExpired); err != nil {
			return err
		}
		o, err := rcFinish(ctx, w, m, rolelease.NoticeExpired)
		if err != nil {
			return err
		}
		if err := rcForget(w.notes, rcIsNotice); err != nil {
			return err
		}
		w.notes.SetMaxBytes(w.notes.StoredBytes())
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx), w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		full := w.noticeCount(m.pub)
		w.notes.SetMaxBytes(0)
		if err := w.finish(ctx); err != nil {
			return err
		}
		return errors.Join(o.kept(w), s2Expect(full == 0, "the full store took %d notices", full))
	})
}

func rcSlotAlone(impl rcImpl) error {
	var errs []error
	for _, c := range []struct {
		name             string
		reason           rolelease.NoticeReason
		letter, original bool
		raced            bool
	}{
		{name: "an expiry", reason: rolelease.NoticeExpired},
		{name: "an expiry raced by a same-id send", reason: rolelease.NoticeExpired, raced: true},
		{name: "a loss", reason: rolelease.NoticeLost},
		{name: "a refusal", reason: rolelease.NoticeRefused},
		{name: "a refusal whose dead letter names its sender", reason: rolelease.NoticeRefused, letter: true},
		{name: "an expiry whose original is kept", reason: rolelease.NoticeExpired, original: true},
		{name: "a refusal whose original is kept", reason: rolelease.NoticeRefused, original: true},
	} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			return rcSlotAloneRun(ctx, w, c.reason, c.letter, c.original, c.raced)
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s with no record: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func rcSlotAloneRun(ctx context.Context, w *rcWorld, reason rolelease.NoticeReason, letter, original, raced bool) error {
	var m s2Msg
	var err error
	if reason == rolelease.NoticeLost {
		m, err = rcCommitLoss(ctx, w)
	} else if m, err = w.post(ctx, recProject); err == nil {
		err = rcCommit(ctx, w, m, reason)
	}
	if err != nil {
		return err
	}
	if letter {
		if err := rcDeadLetter(ctx, w, *w.state(recProject).Pending.Refusal); err != nil {
			return err
		}
	}
	nonce, digest := rcSlotNonce(w.state(recProject).Pending), m.copy.Digest
	unread, err := w.post(ctx, recProject)
	if err != nil {
		return err
	}
	_, read, err := w.record(m.key)
	if err != nil {
		return err
	}
	gone := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(m.key, read.Revision))
	if err := w.apply(ctx, &gone); err != nil {
		return err
	}
	if m.seq > 0 && !original {
		if err := w.mailbox.Delete(m.seq); err != nil {
			return err
		}
	}
	if err := w.recover(ctx, true); err != nil {
		return err
	}
	key := w.byPub[m.pub]
	send := rcSend(m.pub, recProject)
	_, fresh, err := rolelease.AdmitSend(send, s3NewAt(key, send), s3Selected())
	if err != nil {
		return err
	}
	if raced {
		w.applyHook = func(b *rolelease.Batch) *rolelease.Batch {
			if len(b.Ops) == 2 && b.Ops[1].Key == key {
				w.applyHook = nil
				w.leases.Put(key, fresh.Ops[0].Value)
			}
			return b
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		if w.state(recProject).Pending == nil {
			return errors.New("the slot cleared over a record that another write stored after its read")
		}
	}
	if _, err := w.drain(ctx, recProject); err != nil {
		return err
	}
	entry, held := w.leases.Peek(key)
	state := w.state(recProject)
	notice, _, _ := w.noticeOf(m.pub)
	marker := rcFind(w.mailbox.Stored(), s2Subject(recProject), rolelease.MarkerMsgID(digest, reason))
	notices := map[bool]int{true: 1, false: 0}[letter || original]
	problems := []error{
		s2Expect(state.Pending == nil, "the slot still holds %+v", state.Pending),
		s2Expect(w.noticeCount(m.pub) == notices && (notices == 0 || notice.MsgID == rolelease.NoticeMsgID(m.pub, nonce)), "%d notices of %s are stored, the first %s; want %d under the committed nonce", w.noticeCount(m.pub), m.pub, notice.MsgID, notices),
		s2Expect(!w.delivers(m) && w.delivers(unread), "the decided copy is delivered %t and the unread one %t", w.delivers(m), w.delivers(unread)),
		s2Expect(reason != rolelease.NoticeRefused || marker == nil && state.Handled == m.seq, "the refusal left the marker %v and handled %d, want none and %d", marker, state.Handled, m.seq),
		s2Expect(reason == rolelease.NoticeRefused || marker != nil && (reason == rolelease.NoticeLost || s2Header(*marker, native.HeaderGapSeq) == fmt.Sprint(m.seq)), "the %s marker is %v", reason, marker),
		s2Expect(len(w.deadLetters(ctx, recProject)) == map[bool]int{true: 1, false: 0}[letter || original && reason == rolelease.NoticeRefused], "%d dead letters are stored", len(w.deadLetters(ctx, recProject))),
	}
	switch {
	case original:
		record, err := w.recordAt(m.pub)
		problems = append(problems, err, s2Expect(record.State == rolelease.SendSettled && record.Decision != nil && record.Decision.Reason == reason, "the rebuilt record is %s with the decision %+v", record.State, record.Decision))
	case raced:
		problems = append(problems, s2Expect(held && string(entry.Value) == string(fresh.Ops[0].Value), "the clear changed the record that a same-id send stored: %s", entry.Value))
	default:
		problems = append(problems, s2Expect(!held || entry.Deleted, "the recovery made up the admission %s", entry.Value))
	}
	synctest.Sleep(rolelease.ExpiryWindow)
	_, err = w.expire(ctx, recProject)
	return errors.Join(append(problems, err, s2Expect(w.noticeCount(unread.pub) == 1 && w.state(recProject).Floor == unread.seq, "the later unread copy's expiry left %d notices and floor %d, want one and %d", w.noticeCount(unread.pub), w.state(recProject).Floor, unread.seq))...)
}

func rcHolderless(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		sent, err := rcPosts(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		m, unread := sent[0], sent[1]
		cut := w.leases.Cut()
		if err := rcCommit(ctx, w, m, rolelease.NoticeRefused); err != nil {
			return err
		}
		o, err := rcFinish(ctx, w, m, rolelease.NoticeRefused)
		if err != nil {
			return err
		}
		if err := rcForget(w.notes, rcIsLetter); err != nil {
			return err
		}
		w.leases.Restore(cut)
		w.stop = func(rolelease.OwedStep) bool { return true }
		if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the recovery answers %v, want the crash before its first owed step", err)
		}
		if err := rcForget(w.notes, rcIsNotice); err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		notice, _, _ := w.noticeOf(m.pub)
		problems := []error{
			s2Expect(record.State == rolelease.SendSettled && record.Decision != nil && *record.Decision.Refusal == rolelease.RefusalFacts{}, "the record is %s with the decision %+v, want a settled refusal with no made-up holder", record.State, record.Decision),
			s2Expect(w.noticeCount(m.pub) == 1 && notice.MsgID == o.notice.MsgID && s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeRefused), "%d notices are stored, the first %s; want the refusal's %s", w.noticeCount(m.pub), notice.MsgID, o.notice.MsgID),
			s2Expect(len(w.deadLetters(ctx, recProject)) == 0, "%d dead letters were made up", len(w.deadLetters(ctx, recProject))),
			s2Expect(w.state(recProject).Handled == m.seq && w.state(recProject).Pending == nil && !w.delivers(m) && w.delivers(unread), "handled is %d and the slot %+v; the refused copy is delivered %t and the unread one %t", w.state(recProject).Handled, w.state(recProject).Pending, w.delivers(m), w.delivers(unread)),
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		_, err = w.expire(ctx, recProject)
		return errors.Join(append(problems, err, s2Expect(w.noticeCount(unread.pub) == 1, "the later unread copy has %d expiry notices, want one", w.noticeCount(unread.pub)))...)
	})
}

func rcEvidenceBeforeReceipt(impl rcImpl) error {
	var errs []error
	for _, c := range []struct {
		name      string
		reason    rolelease.NoticeReason
		keep      func(w *rcWorld, c rolelease.MailboxCopy) bool
		want      rolelease.NoticeReason
		misrouted bool
	}{
		{"an expiry's marker", rolelease.NoticeExpired, func(_ *rcWorld, c rolelease.MailboxCopy) bool { return s2IsMarker(c) }, rolelease.NoticeExpired, false},
		{"a refusal's dead letter", rolelease.NoticeRefused, func(_ *rcWorld, c rolelease.MailboxCopy) bool { return rcIsLetter(c) }, rolelease.NoticeRefused, false},
		{"a refusal's dead letter behind one that names another sender", rolelease.NoticeRefused, func(_ *rcWorld, c rolelease.MailboxCopy) bool { return rcIsLetter(c) }, rolelease.NoticeRefused, true},
		{"an expiry's notice", rolelease.NoticeExpired, func(_ *rcWorld, c rolelease.MailboxCopy) bool { return rcIsNotice(c) }, rolelease.NoticeExpired, false},
		{"no evidence", rolelease.NoticeExpired, func(*rcWorld, rolelease.MailboxCopy) bool { return false }, "", false},
	} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			sent, err := rcPosts(ctx, w, recProject, 2)
			if err != nil {
				return err
			}
			m, later := sent[0], sent[1]
			_, undecided, err := w.record(m.key)
			if err != nil {
				return err
			}
			if err := rcCommit(ctx, w, m, c.reason); err != nil {
				return err
			}
			if c.misrouted {
				in := w.deadLetterInput(recProject, *w.state(recProject).Pending.Refusal)
				in.Routing = native.DeadLetterSenderRouting{Kind: string(rolelease.CallerDispatch), Subject: s2NoticeTopic}
				letter, err := rolelease.RefusalDeadLetter(in, w.lastOn(ctx, w.notes, s2DeadLetterSubject(recProject)))
				if err != nil {
					return err
				}
				if _, err := w.notes.Publish(ctx, letter); err != nil {
					return err
				}
			}
			if _, err := rcFinish(ctx, w, m, c.reason); err != nil {
				return err
			}
			if err := w.receive(ctx, later); err != nil {
				return err
			}
			w.leases.Put(m.key, undecided.Value)
			lost := func(copy rolelease.MailboxCopy) bool { return !c.keep(w, copy) }
			if err := errors.Join(rcForget(w.notes, lost), rcForget(w.mailbox, lost), w.recover(ctx, true)); err != nil {
				return err
			}
			losses := len(w.actions(rolelease.RecoverLoss))
			if err := errors.Join(w.finish(ctx), w.settle(ctx, m.pub)); err != nil {
				return err
			}
			record, err := w.recordAt(m.pub)
			if err != nil {
				return err
			}
			got, notices := rolelease.NoticeReason(""), 0
			if record.Decision != nil {
				got = record.Decision.Reason
			}
			if c.want != "" {
				notices = 1
			}
			in, err := w.input(ctx)
			if err != nil {
				return err
			}
			foreign := later.copy
			foreign.Sequence, foreign.StreamID, foreign.Subject = m.seq, w.basis.StreamID, "notifications.envoy.mailbox.role.other.reviewer"
			in.Copies = append(in.Copies, foreign)
			in.Sequences = []rolelease.SequenceRead{{StreamID: w.basis.StreamID, Sequence: m.seq}}
			for i, e := range in.Keys.Entries {
				if e.Key == w.byPub[m.pub] {
					in.Keys.Entries[i].Value = undecided.Value
				}
			}
			occupied, err := w.rc.decide(in)
			in.Sequences = nil
			unread, unreadErr := w.rc.decide(in)
			return errors.Join(err, unreadErr,
				s2Expect(c.want != "" || unread.Action == rolelease.RecoverSequence && unread.Sequence == m.seq, "with no read of the sequence the recovery's step is %q of %d, want the read of %d", unread.Action, unread.Sequence, m.seq),
				s2Expect(record.State == rolelease.SendSettled && got == c.want && losses == 0 && w.noticeCount(m.pub) == notices, "the record is %s with the decision %q, %d losses and %d notices; want %q and %d", record.State, got, losses, w.noticeCount(m.pub), c.want, notices),
				s2Expect(c.want != "" || occupied.Action == rolelease.RecoverLossMarker, "with another message at the sequence the recovery's step is %q, want the copy lost", occupied.Action))
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s below the handled position: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func rcResendAfterPurge(impl rcImpl) error {
	var errs []error
	for _, reason := range []rolelease.NoticeReason{rolelease.NoticeExpired, rolelease.NoticeRefused, rolelease.NoticeLost} {
		for _, kept := range []bool{true, false} {
			for _, after := range []time.Duration{rolelease.AnswerWindow + time.Minute, time.Hour} {
				if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
					return rcResendRun(ctx, w, reason, kept, after)
				}); err != nil {
					errs = append(errs, fmt.Errorf("a resend %s after the purge of its earlier send, which ended %s, its copy kept %t: %w", after, reason, kept, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func rcResendRun(ctx context.Context, w *rcWorld, reason rolelease.NoticeReason, kept bool, after time.Duration) error {
	var first s2Msg
	var err error
	if reason == rolelease.NoticeLost {
		first, err = rcCommitLoss(ctx, w)
	} else if first, err = w.post(ctx, recProject); err == nil {
		err = rcCommit(ctx, w, first, reason)
	}
	if err != nil {
		return err
	}
	if _, err := w.retrySend(ctx, first); err != nil {
		return err
	}
	synctest.Sleep(rolelease.AnswerWindow)
	o, err := rcFinish(ctx, w, first, reason)
	if err != nil {
		return err
	}
	_, read, err := w.record(first.key)
	if err != nil {
		return err
	}
	var index *rolelease.Entry
	if first.seq > 0 {
		entry := w.entry(rolelease.IndexKey(w.gen, recRole, recProject, first.seq))
		index = &entry
	}
	purge, err := plainPurge(first.key, read, index, nil, w.read(), time.Now())
	if err != nil {
		return err
	}
	if err := w.apply(ctx, &purge); err != nil {
		return err
	}
	if first.seq > 0 {
		if err := w.mailbox.Delete(first.seq); err != nil {
			return err
		}
	}
	synctest.Sleep(after)
	again, err := w.postSend(ctx, rcSend(first.pub, recProject))
	if err != nil {
		return err
	}
	if !kept {
		if err := w.mailbox.Delete(again.seq); err != nil {
			return err
		}
	}
	if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
		return err
	}
	record, err := w.recordAt(first.pub)
	if err != nil {
		return err
	}
	if kept {
		return errors.Join(
			s2Expect(record.State == rolelease.SendStored && record.Decision == nil && w.delivers(again) && w.noticeCount(first.pub) == 1, "the resend is %s with the decision %+v, delivered %t with %d notices; want it undecided beside the earlier send's one notice", record.State, record.Decision, w.delivers(again), w.noticeCount(first.pub)),
			w.receive(ctx, again))
	}
	markers := map[bool]int{true: 1, false: 2}[reason == rolelease.NoticeRefused || reason == rolelease.NoticeLost && after < rolelease.AnswerWindow]
	return s2Expect(record.State == rolelease.SendEnded && record.Decision != nil && record.Decision.Reason == rolelease.NoticeLost && record.Decision.Nonce != o.record.Decision.Nonce && w.noticeCount(first.pub) == 2 && record.Decision.Evidence != nil && w.markerCount(recProject) == markers,
		"the vanished resend is %s with the decision %+v, %d notices and %d markers; want one loss of its own beside the earlier send's one notice, and %d markers", record.State, record.Decision, w.noticeCount(first.pub), w.markerCount(recProject), markers)
}

func rcOwedFaults() []recFault[rcImpl] {
	s2 := func(change func(s *s2Impl)) rcImpl {
		return rcReal().with(func(i *rcImpl) { i.s2 = i.s2.with(change) })
	}
	rewriteSend := func(action rolelease.RecoveryAction, change func(r *rolelease.SendRecord)) rcImpl {
		return rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			var err error
			if step.Action == action {
				step.Write, err = rcRewriteSend(step.Write, change)
			}
			return step, err
		})
	}
	skip := func(actions ...rolelease.RecoveryAction) rcImpl {
		return rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			for _, action := range actions {
				if step.Action == action {
					return rcReady(), nil
				}
			}
			return step, nil
		})
	}
	forgetDecision := s2(func(s *s2Impl) {
		forget := func(b *rolelease.Batch, err error) (*rolelease.Batch, error) {
			if err != nil || b == nil {
				return b, err
			}
			return rcRewriteSend(b, func(r *rolelease.SendRecord) { r.Decision = nil })
		}
		s.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return forget(rolelease.ClearPendingNotice(read, project, n, p, decided))
		}
		s.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return forget(rolelease.ClearRefusal(read, project, r, p, decided))
		}
	})
	expiryUnderLossID := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Publish == nil || step.Publish.Kind != rolelease.WriteLossMarker {
			return step, nil
		}
		p := *step.Publish
		p.MsgID = strings.TrimSuffix(p.MsgID, ":expired") + map[bool]string{true: ":lost", false: ""}[strings.HasSuffix(p.MsgID, ":expired")]
		p.Headers = slices.Clone(p.Headers)
		for i, h := range p.Headers {
			if h.Name == native.HeaderNatsMsgID {
				p.Headers[i].Value = p.MsgID
			}
		}
		step.Publish = &p
		return step, nil
	})
	behindNothing := rcReal().with(func(i *rcImpl) {
		i.owed = func(read rolelease.LeaseRead, key string, entry rolelease.Entry, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error) {
			d, err := plainOwed(read, key, entry, scan, streamID)
			if err != nil || d.Step != rolelease.OwedScan {
				return d, err
			}
			d.Scan.Next = d.Scan.Target
			return plainOwed(read, key, entry, d.Scan, streamID)
		}
	})
	otherDigest := rcReal().with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			plan, err := rolelease.ReconcileCopy(plan, basis, copies)
			for n := range plan.Batches {
				if err != nil {
					break
				}
				var write *rolelease.Batch
				write, err = rcRewriteLease(&plan.Batches[n], func(l *rolelease.Lease) {
					if p := l.Active.Projects[recProject].Pending; p != nil && p.Notice != nil {
						p.Notice.Digest = strings.Repeat("0", 64)
					}
				})
				if write != nil {
					plan.Batches[n] = *write
				}
			}
			return plan, err
		}
	})
	unconditioned := s2(func(s *s2Impl) {
		s.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			b, err := rolelease.ClearPendingNotice(read, project, n, p, decided)
			if err == nil && b != nil && decided.Read.Deleted {
				b.Ops[1] = rolelease.PutOp(b.Ops[1].Key, nil)
			}
			return b, err
		}
	})
	byPosition := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), s2IsMarker)
			in.DeadLetters, in.Notices = nil, nil
			return rolelease.DecideRecovery(in)
		}
	})
	anySendsEvidence := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Copies, in.Notices = slices.Clone(in.Copies), slices.Clone(in.Notices)
			for n, c := range in.Copies {
				if s2IsMarker(c) {
					in.Copies[n].StoredAt = time.Now()
				}
			}
			for n := range in.Notices {
				in.Notices[n].StoredAt = time.Now()
			}
			return rolelease.DecideRecovery(in)
		}
	})
	return []recFault[rcImpl]{
		{"take-the-evidence-of-an-earlier-send-under-the-id", "resend-after-the-purge", anySendsEvidence},
		{"discard-the-decision-at-the-clear", "G7", forgetDecision},
		{"take-the-notice-inputs-from-a-retry", "G7", rewriteSend(rolelease.RecoverDecision, func(r *rolelease.SendRecord) { r.Source.EventID = "e-retry" })},
		{"draw-a-new-nonce-for-a-retained-decision", "G7", rewriteSend(rolelease.RecoverDecision, func(r *rolelease.SendRecord) { r.Decision.Nonce = rolelease.NewNonce() })},
		{"store-an-expirys-replacement-marker-under-the-loss-id", "rotated-notice-evidence", expiryUnderLossID},
		{"deliver-a-copy-whose-decision-is-owed", "decision-in-another-store", s2(func(s *s2Impl) {
			s.deliver = func(lease rolelease.Lease, c rolelease.MailboxCopy, _ *rolelease.SendRecord) (rolelease.CopyDelivery, error) {
				return plainDelivery(lease, c, nil)
			}
		})},
		{"claim-the-input-of-a-copy-whose-decision-is-owed", "decision-in-another-store", s2(func(s *s2Impl) {
			s.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, _ *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
				return plainInputClaim(read, req, stored, nil)
			}
		})},
		{"decide-the-expiry-of-a-copy-whose-decision-is-owed", "decision-in-another-store", s2(func(s *s2Impl) {
			s.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
				record.Decision = nil
				return plainExpiry(read, c, record, scan, now)
			}
		})},
		{"decide-again-what-another-store-shows-decided", "decision-in-another-store", byPosition},
		{"keep-the-obligation-in-memory", "durable-decisions", skip(rolelease.RecoverDecision)},
		{"install-a-decision-behind-an-unread-copy", "durable-decisions", behindNothing},
		{"drop-the-slots-digest-in-the-generation-copy", "slot-without-its-record", otherDigest},
		{"wait-for-a-send-that-is-gone", "slot-without-its-record", s2(func(s *s2Impl) {
			s.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
				if step := rolelease.NextNoticeStep(slot, p); step != rolelease.NoticeClear || !p.Start.Gone {
					return step
				}
				return rolelease.NoticeHold
			}
		})},
		{"clear-the-slot-of-a-gone-send-before-its-evidence", "slot-without-its-record", rcClearGoneFirst(skip(rolelease.RecoverEvidence))},
		{"clear-the-slot-alone-without-the-absence-condition", "slot-without-its-record", unconditioned},
		{"wait-for-a-dead-letter-with-no-known-holder", "refusal-with-no-known-holder", s2(func(s *s2Impl) {
			s.refusalStep = func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep {
				if state.Pending != nil && state.Pending.Refusal != nil && p.DeadLetter == nil {
					return rolelease.RefusalHold
				}
				return rolelease.NextRefusalStep(state, p)
			}
		})},
		{"take-the-handled-position-for-a-receipt", "decision-evidence-precedes-receipt", byPosition},
		{"stop-at-the-first-dead-letter-of-the-copy", "decision-evidence-precedes-receipt", rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				in.DeadLetters = in.DeadLetters[:min(1, len(in.DeadLetters))]
				return rolelease.DecideRecovery(in)
			}
		})},
	}
}

func rcClearGoneFirst(serve rcImpl) rcImpl {
	return serve.with(func(i *rcImpl) {
		i.s2 = i.s2.with(func(s *s2Impl) {
			s.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
				if p.Start.Gone {
					return rolelease.NoticeClear
				}
				return rolelease.NextNoticeStep(slot, p)
			}
			s.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				if p.Marker == nil {
					return s2ClearSlot(read, project)
				}
				return rolelease.ClearPendingNotice(read, project, n, p, decided)
			}
		})
	})
}

func TestAnOwedDecisionOfARecordedCopyStaysOutOfTheSlot(t *testing.T) {
	type impl func(read rolelease.LeaseRead, key string, entry rolelease.Entry, copies rolelease.CopyRecords, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error)
	owing := func(run func(ctx context.Context, w *copyWorld, m s2Msg) error) error {
		return copyRun(func(ctx context.Context, w *copyWorld) error {
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			if err := w.changeSend(m, func(s *rolelease.SendRecord) {
				s.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
			}); err != nil {
				return err
			}
			return run(ctx, w, m)
		})
	}
	rows := []recRow[impl]{
		{"in-every-state", func(i impl) error {
			var errs []error
			for _, state := range append([]rolelease.CopyState{""}, copyStates...) {
				errs = append(errs, owing(func(ctx context.Context, w *copyWorld, m s2Msg) error {
					want := []rolelease.OwedStep{rolelease.OwedScan, rolelease.OwedInstall}
					if state != "" {
						w.recorded(m.copy, state)
						want = []rolelease.OwedStep{rolelease.OwedRecord}
					}
					d, err := i(w.read(), m.key, w.entry(m.key), w.copyRecords(), rolelease.PrefixScan{}, s3MailboxStream)
					return errors.Join(err, s2Expect(slices.Contains(want, d.Step) && (state == "" || d.Write == nil), "the decision owed for a copy that says %q takes the step %q and writes %t, want %q", state, d.Step, d.Write != nil, want))
				}))
			}
			return errors.Join(errs...)
		}},
		{"an-undecided-role", func(i impl) error {
			return owing(func(ctx context.Context, w *copyWorld, m s2Msg) error {
				w.closeAs("marked")
				d, err := i(w.read(), m.key, w.entry(m.key), w.copyRecords(), rolelease.PrefixScan{}, s3MailboxStream)
				return s2Expect(errors.Is(err, rolelease.ErrUndecided) && d.Write == nil, "under an undecided mark the owed decision takes the step %q, %v", d.Step, err)
			})
		}},
		{"a-kept-scan-starts-again", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				bad, err := w.storeUnreadable(ctx, recProject)
				if err != nil {
					return err
				}
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if err := w.changeSend(m, func(s *rolelease.SendRecord) {
					s.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
				}); err != nil {
					return err
				}
				decide := func(scan rolelease.PrefixScan) (rolelease.OwedDecision, error) {
					return i(w.read(), m.key, w.entry(m.key), w.copyRecords(), scan, s3MailboxStream)
				}
				first, err := decide(rolelease.PrefixScan{})
				if err != nil {
					return err
				}
				scan, err := w.scanPage(ctx, first.Scan)
				if err != nil {
					return err
				}
				if waits, err := decide(scan); err != nil || waits.Step != rolelease.OwedWait {
					return fmt.Errorf("behind an unreadable copy the decision takes the step %q, %v", waits.Step, err)
				}
				w.recorded(bad, rolelease.CopyUnread)
				again, err := decide(scan)
				return errors.Join(err, s2Expect(again.Step == rolelease.OwedScan && again.Scan.Blocker == nil, "once the blocker has its record the decision takes the step %q", again.Step))
			})
		}},
	}
	plain := func(read rolelease.LeaseRead, key string, entry rolelease.Entry, _ rolelease.CopyRecords, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error) {
		return plainOwed(read, key, entry, scan, streamID)
	}
	recRunRows(t, impl(rolelease.DecideOwed), rows, []recFault[impl]{
		{"give-a-recorded-copy-the-slot", "in-every-state", plain},
		{"install-under-an-undecided-mark", "an-undecided-role", func(read rolelease.LeaseRead, key string, entry rolelease.Entry, copies rolelease.CopyRecords, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error) {
			return rolelease.DecideOwed(unmarkedRead(read), key, entry, copies, scan, streamID)
		}},
		{"keep-a-scan-at-its-old-blocker", "a-kept-scan-starts-again", plain},
	})
}
