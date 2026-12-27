package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type s2Sender struct {
	kind   string
	source bool
}

func (s s2Sender) name() string { return fmt.Sprintf("%s-source-%t", s.kind, s.source) }
func (s s2Sender) unknown() bool {
	return !s.source && (s.kind == "operator" || s.kind == "imported")
}

func s2Senders() []s2Sender {
	var senders []s2Sender
	for _, kind := range []string{"operator", "imported", "session", "dispatch", "daemon"} {
		for _, source := range []bool{false, true} {
			senders = append(senders, s2Sender{kind, source})
		}
	}
	return senders
}

func s2UntoldSenders() []s2Sender {
	return []s2Sender{{kind: "operator"}, {kind: "imported"}}
}

func (s s2Sender) send(pub string) rolelease.CanonicalSend {
	send := s3Send(pub)
	send.StatedSender, send.Envelope = "", []byte(rcQuietEnvelope)
	if s.source {
		send.StatedSender = recSender
		send.Envelope = []byte(`{"event_id":"e-1","source":"agent","source_event_id":"se-1","source_session":"ses_02sender","topic":"roles.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`)
	}
	send.SenderKind = rolelease.CallerKind(s.kind)
	send.Caller = &rolelease.SendingCaller{Kind: send.SenderKind, Identity: s.kind + "-1"}
	send.OriginSubject = "envoy.roles.v1.send." + s.kind + "." + send.Caller.Identity
	if send.SenderKind == rolelease.CallerSession {
		send.Caller.Session = recSender
		send.OriginSubject = s3Origin
	}
	if send.SenderKind == rolelease.CallerDaemon {
		send.Notice = &rolelease.DaemonNotice{Topic: s2DaemonTopic, Summary: "summary", Payload: "hello", DedupeKey: pub}
	}
	return send
}

func (s s2Sender) post(ctx context.Context, w *s2World, stop string) (s2Msg, error) {
	if s.kind == "imported" {
		send := s.send("")
		return w.importSend(ctx, recProject, send.StatedSender, string(send.Envelope), time.Now().UTC(), stop)
	}
	w.n++
	send := s.send(fmt.Sprintf("pub-%d", w.n))
	return w.admit(ctx, s3KeyOf(send), send, stop)
}

func (s s2Sender) routing() native.DeadLetterSenderRouting {
	if s.unknown() {
		return native.DeadLetterSenderRouting{Kind: native.DeadLetterUnknownKind}
	}
	if s.kind == "dispatch" || s.kind == "daemon" {
		return native.DeadLetterSenderRouting{Kind: s.kind, Subject: s2NoticeTopic}
	}
	return native.DeadLetterSenderRouting{SessionID: recSender, Subject: s2NoticeTopic}
}

type s2End string

const (
	s2EndRefusal s2End = "refusal"
	s2EndExpiry  s2End = "expiry"
	s2EndLoss    s2End = "loss"
)

func s2SenderEnd(impl s2Impl, sender s2Sender, end s2End, crash int) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		stop := ""
		if end == s2EndLoss {
			stop = "admitted"
		}
		m, err := sender.post(ctx, w, stop)
		if err != nil {
			return err
		}
		if end != s2EndRefusal {
			age := rolelease.ExpiryWindow
			if end == s2EndLoss {
				age = rolelease.OldRecordAge
			}
			synctest.Sleep(age)
		}
		later, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		next, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		finish := func() error {
			switch end {
			case s2EndExpiry:
				if _, err := w.expireCopy(ctx, m.copy); err != nil {
					return err
				}
			case s2EndLoss:
				if err := w.passOld(ctx, m); err != nil {
					return err
				}
			}
			_, err := w.drain(ctx, recProject)
			return err
		}
		if end == s2EndRefusal {
			d, err := w.refuse(ctx, w.req(m), false)
			if err := s2Installed(w, d, err, m); err != nil {
				return err
			}
		}
		w.budget = crash
		if !sender.unknown() && end == s2EndRefusal {
			err = w.helpUntil(ctx, rolelease.RefusalPublishNotice)
		} else {
			if !sender.unknown() {
				w.notes.SetMaxBytes(w.notes.StoredBytes())
			}
			err = finish()
		}
		if crash >= 0 {
			if !errors.Is(err, errS3Crash) {
				return fmt.Errorf("%s %s crash after %d writes: %v", sender.name(), end, crash, err)
			}
			w.budget = -1
			if err := finish(); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if !sender.unknown() {
			if w.state(recProject).Pending == nil || w.noticeCount(m.pub) != 0 {
				return fmt.Errorf("%s %s did not wait for its notice: %+v", sender.name(), end, w.state(recProject))
			}
			blocked, err := w.refuse(ctx, w.req(later), false)
			if err != nil || blocked.Outcome != rolelease.ReceiptRetry {
				return fmt.Errorf("a later refusal passed %s %s without its notice: %+v %v", sender.name(), end, blocked, err)
			}
			w.notes.SetMaxBytes(0)
			if err := finish(); err != nil {
				return err
			}
		}
		r, _, err := w.record(m.key)
		if err != nil {
			return err
		}
		wantNotices, wantUnknown := 1, 0
		if sender.unknown() {
			wantNotices, wantUnknown = 0, 1
		}
		if w.state(recProject).Pending != nil || w.noticeCount(m.pub) != wantNotices || w.unknowns != wantUnknown || r.Decision == nil || r.Decision.Owed {
			return fmt.Errorf("%s %s left slot %+v, notices %d, unknowns %d, decision %+v", sender.name(), end, w.state(recProject).Pending, w.noticeCount(m.pub), w.unknowns, r.Decision)
		}
		if got, ok := r.SenderRouting(s2NoticeTopic); !ok || got != sender.routing() {
			return fmt.Errorf("after its %s the record of %s routes %+v (%t), want %+v", end, sender.name(), got, ok, sender.routing())
		}
		if end == s2EndRefusal {
			letters := w.deadLetters(ctx, recProject)
			if len(letters) != 1 {
				return fmt.Errorf("%s refusal stored %d dead letters", sender.name(), len(letters))
			}
			d, err := native.DecodeDeadLetter(letters[0].Body)
			if err != nil || d.SenderRouting != sender.routing() {
				return fmt.Errorf("%s dead letter routes %+v (%v), want %+v", sender.name(), d.SenderRouting, err, sender.routing())
			}
			landed := w.journal.Landed()
			if s2LandedAt(landed, rolelease.WriteDeadLetter) >= s2LandedAt(landed, rolelease.WriteRefusalMove) || s2LandedAt(landed, rolelease.WriteDeadLetter) < 0 {
				return errors.New("the refusal moved before its genuine dead letter")
			}
		} else if w.markerCount(recProject) != 1 {
			return fmt.Errorf("%s %s stored %d gap markers", sender.name(), end, w.markerCount(recProject))
		}
		if end == s2EndLoss {
			answer, err := w.retrySend(ctx, m)
			if err := errors.Join(err, s3Answer(answer, s3Lost())); err != nil {
				return err
			}
		}
		if err := finish(); err != nil {
			return err
		}
		if w.unknowns != wantUnknown {
			return fmt.Errorf("a repeated %s counted the unknown sender again", end)
		}
		d, err := w.refuse(ctx, w.req(later), true)
		if err != nil || d.Outcome != rolelease.ReceiptRefusalInstalled || w.state(recProject).Pending != nil || w.noticeCount(later.pub) != 1 {
			return fmt.Errorf("the next refusal did not finish after %s %s: %+v %v", sender.name(), end, d, err)
		}
		return w.receive(ctx, next)
	})
}

func s2SenderRow(sender s2Sender, end s2End, crash int) string {
	if crash < 0 {
		return fmt.Sprintf("%s-%s", sender.name(), end)
	}
	return fmt.Sprintf("%s-%s-crash-at-write-%d", sender.name(), end, crash)
}

func s2SenderRows(senders []s2Sender, end s2End, crashes ...int) []recRow[s2Impl] {
	var rows []recRow[s2Impl]
	for _, sender := range senders {
		for _, crash := range crashes {
			rows = append(rows, recRow[s2Impl]{s2SenderRow(sender, end, crash), func(impl s2Impl) error {
				return s2SenderEnd(impl, sender, end, crash)
			}})
		}
	}
	return rows
}

func s2SenderFaults(end s2End) []recFault[s2Impl] {
	var faults []recFault[s2Impl]
	wait := s2Real().with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			if p.Start.Unaddressed && p.Marker != nil {
				return rolelease.NoticeHold
			}
			return rolelease.NextNoticeStep(slot, p)
		}
		i.refusalStep = func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep {
			if p.Start.Unaddressed && p.DeadLetter != nil && state.Pending != nil && state.Pending.Refusal != nil && state.Handled >= state.Pending.Refusal.Sequence {
				return rolelease.RefusalHold
			}
			return rolelease.NextRefusalStep(state, p)
		}
	})
	tell := s2Real().with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			p.Start.Unaddressed = false
			return rolelease.NextNoticeStep(slot, p)
		}
		i.refusalStep = func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep {
			p.Start.Unaddressed = false
			return rolelease.NextRefusalStep(state, p)
		}
	})
	skip := s2ClearAlone(s2Real()).with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			p.Start.Unaddressed = true
			return rolelease.NextNoticeStep(slot, p)
		}
		i.refusalStep = func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep {
			p.Start.Unaddressed = true
			return rolelease.NextRefusalStep(state, p)
		}
	})
	uncounted := s2Real().with(func(i *s2Impl) {
		i.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, d rolelease.DecidedRecord) (*rolelease.Batch, error) {
			b, err := rolelease.ClearPendingNotice(read, project, n, p, d)
			if b != nil {
				b.UnknownSender = false
			}
			return b, err
		}
		i.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, d rolelease.DecidedRecord) (*rolelease.Batch, error) {
			b, err := rolelease.ClearRefusal(read, project, r, p, d)
			if b != nil {
				b.UnknownSender = false
			}
			return b, err
		}
	})
	for _, sender := range s2Senders() {
		row := s2SenderRow(sender, end, -1)
		if sender.unknown() {
			faults = append(faults,
				recFault[s2Impl]{"wait-for-an-impossible-notice", row, wait},
				recFault[s2Impl]{"invent-a-notice-destination", row, tell},
				recFault[s2Impl]{"do-not-count-the-unknown-sender", row, uncounted})
		} else {
			faults = append(faults, recFault[s2Impl]{"skip-the-notice-of-a-routable-sender", row, skip})
		}
	}
	return faults
}

func s2DeadLetterFaults() []recFault[s2Impl] {
	var faults []recFault[s2Impl]
	unknown := s2Real().with(func(i *s2Impl) {
		i.deadLetter = func(_ *s2World, in rolelease.DeadLetterInput, last uint64) (rolelease.Publish, error) {
			in.Routing = native.DeadLetterSenderRouting{Kind: native.DeadLetterUnknownKind}
			return rolelease.RefusalDeadLetter(in, last)
		}
	})
	for _, sender := range s2Senders() {
		row := s2SenderRow(sender, s2EndRefusal, -1)
		faults = append(faults, recFault[s2Impl]{"move-before-dead-letter-acknowledgment", row, s2MoveBeforeRecord})
		if !sender.unknown() {
			faults = append(faults, recFault[s2Impl]{"unknown-routing-for-a-routable-send", row, unknown})
		}
	}
	return faults
}

func TestUnknownSenderExpiryAndLossLetLaterMailProceed(t *testing.T) {
	for _, end := range []s2End{s2EndExpiry, s2EndLoss} {
		rows := s2SenderRows(s2Senders(), end, -1)
		crashes := []int{0, 1, 2}
		if end == s2EndLoss {
			crashes = append(crashes, 3)
		}
		rows = append(rows, s2SenderRows(s2UntoldSenders(), end, crashes...)...)
		recRunRows(t, s2Real(), rows, s2SenderFaults(end))
	}
}

func TestSenderRoutingRetainsOnlyGenuineUnknownProvenance(t *testing.T) {
	for _, sender := range s2Senders() {
		recBubble(t, sender.name(), func(t *testing.T) {
			err := s2Run(s2Real(), true, func(ctx context.Context, w *s2World) error {
				m, err := sender.post(ctx, w, "")
				if err != nil {
					return err
				}
				r, entry, err := w.record(m.key)
				if err != nil {
					return err
				}
				body, err := rolelease.EncodeAdmissionRecord(m.key, rolelease.AdmissionRecord{Send: &r})
				if err != nil {
					return err
				}
				decoded, err := rolelease.DecodeAdmissionRecord(m.key, body)
				if err != nil {
					return err
				}
				for _, kept := range []rolelease.SendRecord{r, *decoded.Send} {
					got, ok := kept.SenderRouting(s2NoticeTopic)
					if !ok || got != sender.routing() || kept.Unaddressed() != sender.unknown() {
						return fmt.Errorf("%s routes %+v (%t), unknown %t; want %+v", sender.name(), got, ok, kept.Unaddressed(), sender.routing())
					}
				}
				return s2Expect(reflect.DeepEqual(entry.Value, body), "the round trip changed retained sender state")
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, record := range []rolelease.SendRecord{
		{SenderKind: rolelease.CallerOperator, Caller: &rolelease.SendingCaller{Kind: rolelease.CallerOperator}},
		{SenderKind: rolelease.CallerSession, Anchor: &rolelease.ImportAnchor{}},
		{SenderKind: rolelease.CallerOperator, Caller: &rolelease.SendingCaller{Kind: rolelease.CallerOperator}, Message: "not JSON"},
	} {
		if record.Unaddressed() {
			t.Fatal("missing or unreadable notice inputs discharged a sender obligation")
		}
	}
}

func nlOpenAs(ctx context.Context, w *s3World, sender s2Sender, kind rolelease.ActionKind) (string, error) {
	if kind == rolelease.ActionForward {
		if err := w.startForward(ctx, s3Gen); err != nil {
			return "", err
		}
	}
	legacy := s3Legacy("pub-1", kind)
	legacy.Send = sender.send("pub-1")
	key := s3KeyOf(legacy.Send)
	_, batch, err := w.impl.admitAction(key, legacy, w.forwardRead(s3Gen))
	if err != nil {
		return "", err
	}
	return key, w.apply(ctx, batch)
}

func nlHolderStates() []rolelease.HolderState {
	return []rolelease.HolderState{"", rolelease.HolderLive, rolelease.HolderUnresponsive, rolelease.HolderGone, rolelease.HolderStopped}
}

func nlActNeedsALiveHolder(impl s3Impl) error {
	refusal := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonNoSourceSession)}
	var errs []error
	for _, kind := range []rolelease.ActionKind{rolelease.ActionKeep, rolelease.ActionForward} {
		for _, state := range nlHolderStates() {
			errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key, err := nlOpenAs(ctx, w, s2Sender{kind: "operator"}, kind)
				if err != nil {
					return err
				}
				record, read, err := w.record(key)
				if err != nil {
					return err
				}
				var holder *rolelease.HolderSnapshot
				if state != "" {
					holder = s3Observed(state)
				}
				act, err := w.impl.decideAct(record, rolelease.ExecutionEvidence{Holder: holder})
				if err != nil {
					return err
				}
				if state == rolelease.HolderLive {
					return s3Expect(act.Step == rolelease.ActPublish && act.Binding == nil, "a %s for a live holder decides %+v, want its publish", kind, act)
				}
				if act.Step != rolelease.ActBind || act.Binding == nil {
					return fmt.Errorf("a %s whose observed holder is %q decides %+v, want a refused binding", kind, state, act)
				}
				batch, err := w.impl.settleBinding(key, read, *act.Binding, rolelease.ActionSettlement{Forward: w.forwardRead(s3Gen)})
				if err != nil {
					return err
				}
				if err := w.applyOptional(ctx, batch); err != nil {
					return err
				}
				first, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				again, err := w.retry(ctx, key, s3Retry())
				settled, _, rerr := w.record(key)
				return s3Check(err, rerr, s3Answer(first, refusal), s3Answer(again, refusal),
					s3Expect(settled.State == rolelease.SendRefused, "the refused %s is recorded %s", kind, settled.State),
					s3Expect(len(w.lane.Stored()) == 0 && len(w.mailbox.Stored()) == 0, "the refused %s stored a message", kind))
			}))
		}
	}
	return s3Check(errs...)
}

func nlActPublishesForATellableSender(impl s3Impl) error {
	var errs []error
	for _, sender := range []s2Sender{{"operator", true}, {"session", false}, {"dispatch", false}} {
		for _, state := range nlHolderStates() {
			errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key, err := nlOpenAs(ctx, w, sender, rolelease.ActionKeep)
				if err != nil {
					return err
				}
				record, _, err := w.record(key)
				if err != nil {
					return err
				}
				var holder *rolelease.HolderSnapshot
				if state != "" {
					holder = s3Observed(state)
				}
				act, err := w.impl.decideAct(record, rolelease.ExecutionEvidence{Holder: holder})
				return s3Check(err, s3Expect(act.Step == rolelease.ActPublish, "%s whose observed holder is %q decides %+v, want its publish", sender.name(), state, act))
			}))
		}
	}
	return s3Check(errs...)
}

func nlMoveNeedsALiveHolder(impl s3Impl) error {
	var errs []error
	for _, state := range nlHolderStates() {
		errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key, err := nlOpenAs(ctx, w, s2Sender{kind: "operator"}, rolelease.ActionKeep)
			if err != nil {
				return err
			}
			record, read, err := w.record(key)
			if err != nil {
				return err
			}
			decision, err := w.impl.decideMoveSend(s3MoveAt(time.Now()), record, rolelease.MoveSendEvidence{})
			if err != nil {
				return err
			}
			var holder *rolelease.HolderSnapshot
			if state != "" {
				holder = s3HolderIn(state)
			}
			batch, err := w.impl.applyMoveSend(key, read, rolelease.MoveApply{Decision: decision, Holder: holder})
			if err != nil {
				return err
			}
			if err := w.applyOptional(ctx, batch); err != nil {
				return err
			}
			moved, _, err := w.record(key)
			if err != nil || moved.Answer == nil {
				return fmt.Errorf("the move left %+v, %v", moved, err)
			}
			if state == rolelease.HolderLive {
				return s3Expect(moved.State == rolelease.SendAccepting && moved.Converted && *moved.Answer == s3Selected(), "a move to a live holder left %s with %+v, want an accepted canonical send", moved.State, *moved.Answer)
			}
			return s3Expect(moved.State == rolelease.SendRefused && *moved.Answer == rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonNoSourceSession},
				"a move to a holder %q left %s with %+v, want no_source_session", state, moved.State, *moved.Answer)
		}))
	}
	return s3Check(errs...)
}

func nlDischarges(impl s3Impl, sender s2Sender) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key, err := nlOpenAs(ctx, w, sender, rolelease.ActionKeep)
		if err != nil {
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
		start := rolelease.NoticeStartOf(slot, record, nil)
		unmarked := rolelease.NextNoticeStep(&slot, rolelease.NoticeProgress{Start: start})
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
		marked := rolelease.NextNoticeStep(&slot, rolelease.NoticeProgress{Marker: &marker, Start: start})
		batch, err := w.impl.discharge(key, read, nlLeaseRead(w), marker, rolelease.MailboxCopy{})
		want := rolelease.NoticeClear
		if !sender.unknown() {
			want = rolelease.NoticePublish
			if !errors.Is(err, rolelease.ErrRecordState) {
				return fmt.Errorf("the loss of %s is discharged with no notice: %+v, %v", sender.name(), batch, err)
			}
			p, err := rolelease.SenderNotice(slot, s2NoticeTopic, nil, []byte(`{}`))
			if err != nil {
				return err
			}
			stored, err := nlPublish(ctx, w.notes, p)
			if err != nil {
				return err
			}
			if batch, err = w.impl.discharge(key, read, nlLeaseRead(w), marker, stored); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if batch == nil || batch.UnknownSender != sender.unknown() {
			return fmt.Errorf("the discharge of %s is %+v, want one that states an unknown sender %t", sender.name(), batch, sender.unknown())
		}
		if err := w.apply(ctx, *batch); err != nil {
			return err
		}
		done, landed, err := w.record(key)
		if err != nil {
			return err
		}
		again, err := w.impl.discharge(key, landed, nlLeaseRead(w), marker, rolelease.MailboxCopy{})
		if err != nil {
			return err
		}
		answer, err := w.retry(ctx, key, s3Retry())
		return s3Check(err, s3Answer(answer, s3Lost()),
			s3Expect(unmarked == rolelease.NoticeStoreMarker && marked == want, "the loss of %s goes %s and then %s, want its marker and then %s", sender.name(), unmarked, marked, want),
			s3Expect(!done.Decision.Owed && done.Decision.Evidence != nil && done.Decision.Evidence.Sequence == marker.Sequence, "the discharge of %s leaves %+v", sender.name(), done.Decision),
			s3Expect(again == nil, "a second discharge of %s writes %+v", sender.name(), again),
			s3Expect((len(w.notes.Stored()) == 0) == sender.unknown(), "the loss of %s stored %d notices", sender.name(), len(w.notes.Stored())))
	})
}

func nlDischargeWithNoNotice(key string, read rolelease.Entry, _ rolelease.LeaseRead, _, _ rolelease.MailboxCopy) (*rolelease.Batch, error) {
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return nil, err
	}
	decision := *record.Send.Decision
	decision.Owed = false
	record.Send.Decision = &decision
	value, err := rolelease.EncodeAdmissionRecord(key, record)
	if err != nil {
		return nil, err
	}
	batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, read.Revision))
	return &batch, nil
}

func TestAnOperatorActionOfARoleWithNoLeaseFollowsTheSourceSessionRule(t *testing.T) {
	real := realS3()
	rows := []recRow[s3Impl]{
		{"act", nlActNeedsALiveHolder},
		{"act-of-a-sender-that-can-be-told", nlActPublishesForATellableSender},
		{"move", nlMoveNeedsALiveHolder},
	}
	awaited := s3With(real, func(i *s3Impl) {
		i.discharge = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, marker, notice rolelease.MailboxCopy) (*rolelease.Batch, error) {
			if notice.MsgID == "" {
				return nil, rolelease.ErrRecordState
			}
			return rolelease.DischargeNotice(key, read, lease, marker, notice)
		}
	})
	skipped := s3With(real, func(i *s3Impl) { i.discharge = nlDischargeWithNoNotice })
	faults := []recFault[s3Impl]{
		{"publish-with-no-live-holder", "act", s3With(real, func(i *s3Impl) {
			i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
				ev.Holder = s3Observed(rolelease.HolderLive)
				return rolelease.DecideAct(r, ev)
			}
		})},
		{"refuse-whatever-the-holder-is", "act", s3With(real, func(i *s3Impl) {
			i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
				ev.Holder = nil
				return rolelease.DecideAct(r, ev)
			}
		})},
		{"ask-every-sender-for-a-live-holder", "act-of-a-sender-that-can-be-told", s3With(real, func(i *s3Impl) {
			i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
				action := *r.Action
				action.Mode = rolelease.ModeConnectedOnly
				r.Action = &action
				return rolelease.DecideAct(r, ev)
			}
		})},
		{"convert-with-no-live-holder", "move", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				a.Holder = s3HolderIn(rolelease.HolderLive)
				return rolelease.ApplyMoveSend(key, read, a)
			}
		})},
	}
	for _, sender := range []s2Sender{{kind: "operator"}, {kind: "dispatch"}, {kind: "daemon"}} {
		row := sender.name() + "-discharge"
		rows = append(rows, recRow[s3Impl]{row, func(impl s3Impl) error { return nlDischarges(impl, sender) }})
		if sender.unknown() {
			faults = append(faults, recFault[s3Impl]{"wait-for-an-impossible-notice", row, awaited})
		} else {
			faults = append(faults, recFault[s3Impl]{"skip-the-notice-of-a-routable-sender", row, skipped})
		}
	}
	recRunRows(t, real, rows, faults)
}

func rcPostAs(ctx context.Context, w *rcWorld, sender s2Sender) (s2Msg, error) {
	if sender.kind == "imported" {
		stated := ""
		if sender.source {
			stated = recSender
		}
		m, _, err := w.postImported(ctx, recProject, s3Origin, stated)
		return m, err
	}
	w.n++
	return w.postSend(ctx, sender.send(fmt.Sprintf("pub-%d", w.n)))
}

func rcSenderEnds(sender s2Sender) (notices, unknowns int) {
	if sender.unknown() {
		return 0, 1
	}
	return 1, 0
}

func rcNextArrives(ctx context.Context, w *rcWorld) error {
	next, err := w.post(ctx, recProject)
	if err != nil {
		return err
	}
	return w.receive(ctx, next)
}

func rcRebuiltKeepsItsSender(impl rcImpl, sender s2Sender) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		m, err := rcPostAs(ctx, w, sender)
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		if got, ok := record.SenderRouting(s2NoticeTopic); !ok || got != sender.routing() || record.Unaddressed() != sender.unknown() {
			return fmt.Errorf("the record rebuilt for %s routes %+v (%t), want %+v", sender.name(), got, ok, sender.routing())
		}
		d, err := w.refuse(ctx, w.req(m), true)
		if err := errors.Join(err, s2Outcome("the refusal of the rebuilt copy", d, rolelease.ReceiptRefusalInstalled)); err != nil {
			return err
		}
		letters := w.deadLetters(ctx, recProject)
		if len(letters) != 1 {
			return fmt.Errorf("the refusal stored %d dead letters, want one", len(letters))
		}
		letter, err := native.DecodeDeadLetter(letters[0].Body)
		if err != nil {
			return err
		}
		notices, unknowns := rcSenderEnds(sender)
		return errors.Join(
			s2Expect(letter.SenderRouting == sender.routing(), "the dead letter of %s routes to %+v, want %+v", sender.name(), letter.SenderRouting, sender.routing()),
			s2Expect(w.state(recProject).Pending == nil && w.noticeCount(m.pub) == notices && w.unknowns == unknowns, "the refusal of %s left the slot %+v, %d notices and %d unknown senders", sender.name(), w.state(recProject).Pending, w.noticeCount(m.pub), w.unknowns),
			rcNextArrives(ctx, w))
	})
}

func rcLostCopyTellsItsSender(impl rcImpl, sender s2Sender) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if err := rcNextArrives(ctx, w); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		m, err := rcPostAs(ctx, w, sender)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		var atReady rolelease.RoleSendAnswer
		w.onReady = func() (err error) {
			atReady, err = w.answerRecord(ctx, rolelease.AdmissionKey(w.gen, w.ids[m.pub]), []string{recProject})
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		w.onReady = nil
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		record, err := rcLatestRecord(w, m.pub)
		if err != nil {
			return err
		}
		want := s3Unavailable()
		if sender.unknown() {
			want = s3Lost()
		}
		notices, unknowns := rcSenderEnds(sender)
		return errors.Join(s3Answer(atReady, want),
			s2Expect(record.State == rolelease.SendEnded && record.Decision != nil && !record.Decision.Owed, "the lost send of %s is %s with %+v", sender.name(), record.State, record.Decision),
			s2Expect(rcLostMarker(w.mailbox.Stored(), m) != nil, "the loss of %s stored no marker", sender.name()),
			s2Expect(w.state(recProject).Pending == nil && w.noticeCount(m.pub) == notices && w.unknowns == unknowns, "two recoveries of the loss of %s left the slot %+v, %d notices and %d unknown senders", sender.name(), w.state(recProject).Pending, w.noticeCount(m.pub), w.unknowns),
			rcNextArrives(ctx, w))
	})
}

func rcLostNoticeIsOwedOnlyWhereItCanBeTold(impl rcImpl, sender s2Sender) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := rcPostAs(ctx, w, sender)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		if err := rcForget(w.notes, rcIsNotice); err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		record, err := rcLatestRecord(w, m.pub)
		if err != nil {
			return err
		}
		notices, unknowns := rcSenderEnds(sender)
		return errors.Join(
			s2Expect(record.State == rolelease.SendSettled && record.Decision != nil && record.Decision.Reason == rolelease.NoticeExpired && !record.Decision.Owed, "the expired send of %s is %s with %+v", sender.name(), record.State, record.Decision),
			s2Expect(w.state(recProject).Pending == nil && w.noticeCount(m.pub) == notices && w.unknowns == unknowns, "a recovery that lost the notices of %s left the slot %+v, %d notices and %d unknown senders", sender.name(), w.state(recProject).Pending, w.noticeCount(m.pub), w.unknowns),
			rcNextArrives(ctx, w))
	})
}

func TestARecoveryKeepsWhetherASenderCanBeTold(t *testing.T) {
	invented := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverRebuild {
			return step, nil
		}
		batch, err := rcRewriteSend(step.Write, func(r *rolelease.SendRecord) {
			source := *r.Source
			source.SourceSession = recSender
			r.Source = &source
		})
		step.Write = batch
		return step, err
	})
	awaited := rcReal().with(func(i *rcImpl) {
		i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
			record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err == nil && record.Send != nil && record.Send.State == rolelease.SendEnded {
				return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3Unavailable()}, nil
			}
			return rolelease.AnswerSendRetry(key, read, retry, now)
		}
	})
	uncounted := rcReal().with(func(i *rcImpl) {
		i.s2.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, d rolelease.DecidedRecord) (*rolelease.Batch, error) {
			batch, err := rolelease.ClearPendingNotice(read, project, n, p, d)
			if batch != nil {
				batch.UnknownSender = false
			}
			return batch, err
		}
	})
	var rows []recRow[rcImpl]
	var faults []recFault[rcImpl]
	for _, sender := range []s2Sender{{kind: "operator"}, {kind: "imported"}, {"imported", true}, {kind: "dispatch"}, {kind: "daemon"}} {
		rebuilt, lost, told := sender.name()+"-rebuilt", sender.name()+"-lost-copy", sender.name()+"-lost-notice"
		rows = append(rows,
			recRow[rcImpl]{rebuilt, func(impl rcImpl) error { return rcRebuiltKeepsItsSender(impl, sender) }},
			recRow[rcImpl]{lost, func(impl rcImpl) error { return rcLostCopyTellsItsSender(impl, sender) }},
			recRow[rcImpl]{told, func(impl rcImpl) error { return rcLostNoticeIsOwedOnlyWhereItCanBeTold(impl, sender) }})
		if sender.unknown() {
			faults = append(faults,
				recFault[rcImpl]{"invent-a-source-session-on-rebuild", rebuilt, invented},
				recFault[rcImpl]{"wait-for-an-impossible-notice", lost, awaited},
				recFault[rcImpl]{"do-not-count-the-unknown-sender", told, uncounted})
		}
	}
	recRunRows(t, rcReal(), rows, faults)
}

func nlStageDischarge(impl s3Impl, source, imported, debt bool) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		record := storedSend()
		record.WakePending, record.WakeID = false, ""
		record.Original, record.Copy = record.Copy, nil
		record.State = rolelease.SendEnded
		record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
		record.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeLost, Origin: rolelease.LossRecovery, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
		record.Source = &rolelease.NoticeSource{EventID: "stage-1", Source: "agent", Naming: storedSend().Source.Naming}
		if source {
			record.Source.SourceSession = recSender
		}
		if imported {
			record.Caller, record.StatedSender = nil, ""
			record.Anchor = &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 5, StoredAt: recNow}
		}
		record.StageDebt = debt
		key := recKey(s3Gen, record)
		value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
		if err != nil {
			return err
		}
		_, err = w.leases.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteNewAdmission}, rolelease.CreateOp(key, value)))
		if err != nil {
			return err
		}
		read := w.entry(key)
		slot, err := rolelease.NoticeSlot(record, s3MailboxStream)
		if err != nil {
			return err
		}
		gap, err := rolelease.GapMarker(recRole, recProject, *slot.Notice)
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
		var notice rolelease.MailboxCopy
		if !record.Unaddressed() {
			p, err := rolelease.SenderNotice(slot, s2NoticeTopic, nil, []byte(`{}`))
			if err != nil {
				return err
			}
			if notice, err = nlPublish(ctx, w.notes, p); err != nil {
				return err
			}
		}
		batch, err := w.impl.discharge(key, read, nlLeaseRead(w), marker, notice)
		if !debt {
			return s3Expect(errors.Is(err, rolelease.ErrRecordState) && batch == nil, "a canonical loss with imported provenance %t but no debt discharged: %+v, %v", imported, batch, err)
		}
		if err != nil || batch == nil {
			return fmt.Errorf("an imported stage debt with a source session %t did not discharge: %+v, %v", source, batch, err)
		}
		if batch.UnknownSender != !source {
			return fmt.Errorf("the stage discharge counts unknown sender %t, want %t", batch.UnknownSender, !source)
		}
		wrong := marker
		wrong.MsgID = "another-marker"
		if b, err := w.impl.discharge(key, read, nlLeaseRead(w), wrong, notice); !errors.Is(err, rolelease.ErrRecordState) || b != nil {
			return fmt.Errorf("a stage debt discharged on another marker: %+v, %v", b, err)
		}
		if err := w.apply(ctx, *batch); err != nil {
			return err
		}
		if err := w.apply(ctx, *batch); !errors.Is(err, rolelease.ErrConditionFailed) {
			return fmt.Errorf("the stale stage discharge answered %v, want a failed revision", err)
		}
		done, landed, err := w.record(key)
		if err != nil {
			return err
		}
		again, err := w.impl.discharge(key, landed, nlLeaseRead(w), marker, notice)
		return s3Check(err,
			s3Expect(done.StageDebt && done.Anchor != nil && !done.Decision.Owed && done.Decision.Evidence != nil, "the stage discharge lost its retained provenance: %+v", done),
			s3Expect(again == nil, "a discharged stage debt wrote again: %+v", again))
	})
}

func TestOnlyAnImportedRecoveryDebtDischargesWithoutALease(t *testing.T) {
	real := realS3()
	reject := s3With(real, func(i *s3Impl) {
		i.discharge = func(key string, read rolelease.Entry, lease rolelease.LeaseRead, marker, notice rolelease.MailboxCopy) (*rolelease.Batch, error) {
			record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err == nil && record.Send != nil && record.Send.Path == rolelease.PathCanonical {
				return nil, rolelease.ErrRecordState
			}
			return rolelease.DischargeNotice(key, read, lease, marker, notice)
		}
	})
	anyCanonical := s3With(real, func(i *s3Impl) { i.discharge = nlDischargeWithNoNotice })
	rows := []recRow[s3Impl]{
		{"unknown-debt", func(i s3Impl) error { return nlStageDischarge(i, false, true, true) }},
		{"routable-debt", func(i s3Impl) error { return nlStageDischarge(i, true, true, true) }},
		{"imported-but-no-debt", func(i s3Impl) error { return nlStageDischarge(i, true, true, false) }},
		{"ordinary-canonical", func(i s3Impl) error { return nlStageDischarge(i, true, false, false) }},
	}
	recRunRows(t, real, rows, []recFault[s3Impl]{
		{"reject-every-canonical-loss", "unknown-debt", reject},
		{"reject-every-canonical-loss", "routable-debt", reject},
		{"discharge-every-canonical-loss", "imported-but-no-debt", anyCanonical},
		{"discharge-every-canonical-loss", "ordinary-canonical", anyCanonical},
	})
}

func TestNoticeOriginalNeverSubstitutesAMarker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := s2Run(s2Real(), true, func(ctx context.Context, w *s2World) error {
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			record, _, err := w.record(m.key)
			if err != nil {
				return err
			}
			synctest.Sleep(rolelease.ExpiryWindow)
			d, err := w.impl.expire(w, w.read(), m.copy, record, time.Now())
			if err != nil || d.Notice == nil {
				return fmt.Errorf("decide the copy's expiry: %+v, %v", d, err)
			}
			original := record.Copy
			record.Copy = &rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 103, StoredAt: time.Now()}
			relocated := *d.Notice
			relocated.Sequence = record.Copy.Sequence
			slot := rolelease.PendingSlot{Notice: &relocated}
			record.MarkerOnly = true
			if record.OriginalCopy() != nil || rolelease.NoticeOriginal(slot, &record) != nil {
				return errors.New("a marker-only record acquired original DATA coordinates")
			}
			record.MarkerOnly, record.Original = false, original
			got := rolelease.NoticeOriginal(slot, &record)
			if got == nil || got.StreamID != original.StreamID || got.Sequence != original.Sequence {
				return fmt.Errorf("a relocated record states original %+v, want %+v", got, original)
			}
			record.PublicationID = "another-send"
			if rolelease.NoticeOriginal(slot, &record) != nil || rolelease.NoticeOriginal(slot, nil) != nil {
				return errors.New("a missing or foreign send supplied original DATA coordinates")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
