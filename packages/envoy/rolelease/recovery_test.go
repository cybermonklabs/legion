package rolelease_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	rcEnvelope  = `{"event_id":"e-1","source":"agent","source_event_id":"se-1","topic":"roles.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`
	rcNewStream = "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
	rcStranger  = "ses_03other"
	rcFormer    = "ses-b"
	rcFrom      = uint64(2)
)

type rcImpl struct {
	s2        s2Impl
	capture   func(generation uint64, info rolelease.MailboxInfo, lossy bool, start time.Time) (rolelease.RecoveryBasis, error)
	reconcile func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error)
	decide    func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error)
	notices   func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error)
	compare   func(record rolelease.SendRecord, caller rolelease.SendingCaller) rolelease.CallerMatch
	fresh     func(w *rcWorld, ctx context.Context, pub string, caller rolelease.VerifiedCaller) (rolelease.RoleSendAnswer, error)
}

func rcReal() rcImpl {
	return rcImpl{
		s2: s2Real(), capture: rolelease.CaptureRecovery, reconcile: rolelease.ReconcileCopy, decide: rolelease.DecideRecovery,
		notices: rolelease.DecideRecoveryNotices, compare: rcCompare, fresh: rcFresh,
	}
}

func (i rcImpl) with(change func(i *rcImpl)) rcImpl {
	change(&i)
	return i
}

func rcCompare(record rolelease.SendRecord, caller rolelease.SendingCaller) rolelease.CallerMatch {
	if record.Caller != nil && *record.Caller == caller {
		return rolelease.CallerAdmitted
	}
	return rolelease.CallerMismatched
}

func rcSender() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender, Process: "proc-9", Projects: []string{recProject, s2Bravo}}
}

func rcOther() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "agent-3", Session: rcStranger, Process: "proc-3", Projects: []string{recProject, s2Bravo}}
}

func rcDaemon() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerDaemon, Identity: "daemon-1", Projects: []string{recProject, s2Bravo}}
}

type rcWorld struct {
	*s2World
	rc      rcImpl
	gen     uint64
	obj     *leasetest.GenerationObject
	basis   rolelease.RecoveryBasis
	ids     map[string]string
	ledger  map[string]rolelease.RoleSendAnswer
	steps   []rolelease.RecoveryStep
	atReady []rolelease.MailboxCopy
	onReady func() error
	crash   func(step rolelease.RecoveryStep) bool
}

func newRCWorld(impl rcImpl, lease rolelease.Lease) (*rcWorld, error) {
	w := &rcWorld{
		s2World: newS2World(impl.s2), rc: impl, gen: s3Gen, obj: leasetest.NewGenerationObject(),
		ids: map[string]string{}, ledger: map[string]rolelease.RoleSendAnswer{},
	}
	w.leases.Skip(40)
	w.put(lease)
	stamp := rolelease.ServingStamp(s3Gen, "30", leaseNonce)
	stampValue, err := rolelease.EncodeStamp(stamp)
	if err != nil {
		return nil, err
	}
	w.leases.Skip(3)
	w.leases.Put(rolelease.StampKey, stampValue)
	completeKey, err := rolelease.CompleteKey(s3Gen)
	if err != nil {
		return nil, err
	}
	completeValue, err := rolelease.EncodeComplete(rolelease.Complete{Generation: s3Gen, From: rcFrom})
	if err != nil {
		return nil, err
	}
	w.leases.Skip(2)
	w.leases.Put(completeKey, completeValue)
	forwardValue, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(s3Gen), rolelease.ForwardRecord{Generation: s3Gen, Barrier: time.Now().Add(-100 * time.Hour)})
	if err != nil {
		return nil, err
	}
	w.leases.Skip(5)
	w.leases.Put(rolelease.ForwardKey(s3Gen), forwardValue)
	text, from := stamp.String(), rcFrom
	_, err = w.obj.Create(rolelease.GenerationBody{Generation: s3Gen, RecoveryID: rolelease.BootstrapRecoveryID, State: rolelease.GenerationServing, From: &from, Stamp: &text})
	return w, err
}

func rcRun(impl rcImpl, lease rolelease.Lease, run func(ctx context.Context, w *rcWorld) error) error {
	w, err := newRCWorld(impl, lease)
	if err != nil {
		return err
	}
	return run(context.Background(), w)
}

func rcSend(pub, project string) rolelease.CanonicalSend {
	send := s3Send(pub)
	send.Project, send.Envelope = project, []byte(rcEnvelope)
	return send
}

func (w *rcWorld) post(ctx context.Context, project string) (s2Msg, error) {
	w.n++
	pub, hash := fmt.Sprintf("pub-%d", w.n), s3ID(w.n)
	w.ids[pub] = hash
	return w.admit(ctx, rolelease.AdmissionKey(w.gen, hash), rcSend(pub, project), "")
}

func (w *rcWorld) postImported(ctx context.Context, project string) (s2Msg, rolelease.ImportAnchor, error) {
	w.n++
	pub, hash := fmt.Sprintf("pub-%d", w.n), s3ID(w.n)
	w.ids[pub] = hash
	key := rolelease.AdmissionKey(w.gen, hash)
	anchor := rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 5, StoredAt: time.Now().Add(-time.Hour).UTC()}
	record := rolelease.SendRecord{
		State: rolelease.SendAccepting, PublicationID: pub, StatedSender: recSender, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
		Role: recRole, Project: project, Path: rolelease.PathCanonical, Message: rcEnvelope, CreatedAt: time.Now().UTC(), Anchor: &anchor,
	}
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		return s2Msg{}, anchor, err
	}
	batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteNewAdmission}, rolelease.CreateOp(key, value))
	if err := w.apply(ctx, &batch); err != nil {
		return s2Msg{}, anchor, err
	}
	w.byPub[pub] = key
	m, err := w.store(ctx, s2Msg{key: key, pub: pub, project: project}, "")
	return m, anchor, err
}

func (w *rcWorld) roleCopies() []rolelease.MailboxCopy {
	var copies []rolelease.MailboxCopy
	for _, c := range w.mailbox.Stored() {
		if c.Subject == s2Subject(recProject) || c.Subject == s2Subject(s2Bravo) {
			copies = append(copies, c)
		}
	}
	return copies
}

func (w *rcWorld) admissionKey(wrapper rolelease.StoredRoleWrapper) (string, error) {
	hash, ok := w.ids[wrapper.PublicationID]
	if !ok {
		return "", fmt.Errorf("no admission id is known for %s", wrapper.PublicationID)
	}
	return rolelease.AdmissionKey(w.basis.Generation, hash), nil
}

func (w *rcWorld) switchTo(generation uint64) {
	w.gen = generation
	w.key, _ = rolelease.LeaseKey(generation, recRole)
	for pub, hash := range w.ids {
		w.byPub[pub] = rolelease.AdmissionKey(generation, hash)
	}
}

func (w *rcWorld) recover(ctx context.Context, lossy bool) error {
	read, err := w.obj.Read(ctx)
	if err != nil {
		return err
	}
	if read.Body.State == rolelease.GenerationServing {
		advanced(w.obj, read.Body.Generation+1)
		if read, err = w.obj.Read(ctx); err != nil {
			return err
		}
	}
	info, err := w.mailbox.Info(ctx)
	if err != nil {
		return err
	}
	if w.basis, err = w.rc.capture(read.Body.Generation, info, lossy, time.Now()); err != nil {
		return err
	}
	synctest.Sleep(time.Minute)
	steps := realMove.with(func(s *moveSteps) {
		s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			plan, err := rolelease.MoveCopy(copy, movingAck, listing, at)
			if err != nil {
				return plan, err
			}
			return w.rc.reconcile(plan, w.basis, w.roleCopies())
		}
	})
	h := newHelper(w.leases, w.obj, steps)
	for _, step := range []func(context.Context) error{h.begin, h.markMoving, h.copyNow} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	w.switchTo(read.Body.Generation)
	if err := w.drive(ctx, w.rc.decide, rolelease.RecoverReady); err != nil {
		return err
	}
	w.atReady = w.mailbox.Stored()
	if w.onReady != nil {
		if err := w.onReady(); err != nil {
			return err
		}
	}
	if err := h.complete(ctx); err != nil {
		return err
	}
	stamp, err := h.servingStamp(ctx, rolelease.NewNonce())
	if err != nil {
		return err
	}
	if err := h.serve(ctx, stamp); err != nil {
		return err
	}
	return w.drive(ctx, w.rc.notices, rolelease.RecoverDone)
}

func (w *rcWorld) input(ctx context.Context) (rolelease.RecoveryInput, error) {
	keys, err := w.leases.List(ctx)
	return rolelease.RecoveryInput{
		Basis: w.basis, Role: recRole, Lease: w.read(), Keys: keys, Copies: w.roleCopies(), Notices: w.notes.Stored(),
		Origin:       func(rolelease.SendRecord) (string, error) { return s3Origin, nil },
		AdmissionKey: w.admissionKey,
	}, err
}

func (w *rcWorld) drive(ctx context.Context, decide func(rolelease.RecoveryInput) (rolelease.RecoveryStep, error), last rolelease.RecoveryAction) error {
	for range 400 {
		in, err := w.input(ctx)
		if err != nil {
			return err
		}
		step, err := decide(in)
		if err != nil {
			return err
		}
		w.steps = append(w.steps, step)
		if w.crash != nil && w.crash(step) {
			w.crash = nil
			return errS3Crash
		}
		switch {
		case step.Action == last:
			return nil
		case step.Write != nil:
			if err := w.apply(ctx, step.Write); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
				return err
			}
		case step.Publish != nil:
			if _, err := w.mailbox.Publish(ctx, *step.Publish); err != nil && !errors.Is(err, rolelease.ErrAnswerLost) {
				return err
			}
		case step.Slot != nil:
			p, err := w.noticePublish(*step.Slot)
			if err != nil {
				return err
			}
			if _, err := w.notes.Publish(ctx, p); err != nil && !errors.Is(err, rolelease.ErrAnswerLost) {
				return err
			}
		case step.Action == rolelease.RecoverDrain:
			progressed, err := w.drain(ctx, step.Project)
			if err != nil {
				return err
			}
			if !progressed {
				return fmt.Errorf("the drain of %s made no progress", step.Project)
			}
		default:
			return fmt.Errorf("the recovery step %+v names nothing to do before %s", step, last)
		}
	}
	return fmt.Errorf("the recovery reached no %s in 400 steps", last)
}

func (w *rcWorld) retry(ctx context.Context, pub string, caller rolelease.VerifiedCaller) (rolelease.RoleSendAnswer, error) {
	key, read, found, err := rolelease.FindAdmission(ctx, w.leases, w.gen, w.ids[pub])
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	if !found {
		return w.rc.fresh(w, ctx, pub, caller)
	}
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	if record.Send == nil {
		return rolelease.RoleSendAnswer{}, fmt.Errorf("%s holds a CONTROL record", key)
	}
	match := w.rc.compare(*record.Send, rolelease.SendingCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session})
	d, err := rolelease.AnswerSendRetry(record, rolelease.SendRetry{Caller: match, Projects: caller.Projects})
	if err == nil && d.Step != rolelease.RetryAnswer {
		err = fmt.Errorf("the retry of %s asks to %s", pub, d.Step)
	}
	return d.Answer, err
}

func rcFresh(w *rcWorld, ctx context.Context, pub string, caller rolelease.VerifiedCaller) (rolelease.RoleSendAnswer, error) {
	in := rolelease.SendAdmissionInput{Sender: rolelease.VerifiedSender{Caller: caller}, Project: recProject, Mode: rolelease.ModeOrdinary, Authority: rolelease.AuthorityLease}
	if h := w.lease().Active.Holder; h != nil {
		state, err := rolelease.HolderStateOf(ctx, *h, w.presence, time.Now())
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		in.Holder = &rolelease.HolderSnapshot{Session: h.Session, Process: h.ClientInstanceID, State: state}
	}
	admission, err := rolelease.DecideSendAdmission(in)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	send := rcSend(pub, recProject)
	send.SenderKind, send.Route, send.Caller = caller.Kind, admission.Route, &admission.Caller
	if caller.Kind == rolelease.CallerDaemon {
		send.Notice = &rolelease.DaemonNotice{Topic: s2DaemonTopic, Summary: "a summary", Payload: "hello", DedupeKey: "dk-" + pub}
	}
	key := rolelease.AdmissionKey(w.gen, w.ids[pub])
	var answer rolelease.RoleSendAnswer
	switch admission.Choice {
	case rolelease.ChooseCanonical:
		if _, err := w.admit(ctx, key, send, ""); err != nil {
			return answer, err
		}
		answer, err = rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionStored})
	case rolelease.ChooseRefusal:
		_, batch, err := rolelease.AdmitRefusal(key, send, *admission.Answer)
		if err != nil {
			return answer, err
		}
		if err := w.apply(ctx, &batch); err != nil {
			return answer, err
		}
		answer, err = rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: admission.Answer.Reason, Holder: admission.Answer.Holder})
		if err != nil {
			return answer, err
		}
	default:
		return answer, fmt.Errorf("the fresh decision of %s chose %q", pub, admission.Choice)
	}
	w.ledger[pub] = answer
	return answer, err
}

func (w *rcWorld) actions(action rolelease.RecoveryAction) []rolelease.RecoveryStep {
	var steps []rolelease.RecoveryStep
	for _, s := range w.steps {
		if s.Action == action {
			steps = append(steps, s)
		}
	}
	return steps
}

func (w *rcWorld) recordAt(pub string) (rolelease.SendRecord, error) {
	record, _, err := w.record(rolelease.AdmissionKey(w.gen, w.ids[pub]))
	return record, err
}

func rcFind(copies []rolelease.MailboxCopy, subject, msgID string) *rolelease.MailboxCopy {
	for _, c := range copies {
		if c.Subject == subject && c.MsgID == msgID {
			return &c
		}
	}
	return nil
}

func rcCount(copies []rolelease.MailboxCopy, keep func(c rolelease.MailboxCopy) bool) int {
	n := 0
	for _, c := range copies {
		if keep(c) {
			n++
		}
	}
	return n
}

func rcLostMarker(copies []rolelease.MailboxCopy, m s2Msg) *rolelease.MailboxCopy {
	return rcFind(copies, s2Subject(m.project), rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeLost))
}

func rcDataCopies(w *rcWorld, pub string) int {
	return rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return c.PublicationID == pub && !s2IsMarker(c) })
}

func rcNoticeWith(w *rcWorld, pub, nonce string) bool {
	return rcFind(w.notes.Stored(), s2NoticeTopic, rolelease.NoticeMsgID(pub, nonce)) != nil
}

func rcNoWrite(w *rcWorld, what string, run func() (rolelease.RoleSendAnswer, error)) (rolelease.RoleSendAnswer, error) {
	leases, landed := w.leases.LastSequence(), len(w.journal.Landed())
	answer, err := run()
	if err == nil && (w.leases.LastSequence() != leases || len(w.journal.Landed()) != landed) {
		err = fmt.Errorf("%s wrote: the lease bucket moved from %d to %d and %d writes landed", what, leases, w.leases.LastSequence(), len(w.journal.Landed())-landed)
	}
	return answer, err
}

func rcMismatch() rolelease.RoleSendAnswer {
	return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonSenderMismatch)}
}

func rcLossGap(w *rcWorld, m s2Msg, marker *rolelease.MailboxCopy) error {
	if marker == nil {
		return fmt.Errorf("no lost marker of %s is stored", m.pub)
	}
	digest, err := rolelease.LossGapDigest(recRole, m.project, *marker, w.basis)
	if err != nil {
		return err
	}
	want, err := native.GapDigest(s2Subject(m.project), w.basis.StreamID, marker.Sequence)
	if err != nil {
		return err
	}
	return errors.Join(
		s2Expect(marker.Sequence > w.basis.Tail, "the lost marker of %s is at %d, not above the recovered tail %d", m.pub, marker.Sequence, w.basis.Tail),
		s2Expect(s2Header(*marker, native.HeaderGapKind) == native.GapKindLost && s2Header(*marker, native.HeaderGapSeq) == "", "the lost marker of %s holds headers %v", m.pub, marker.Headers),
		s2Expect(digest == want, "the lost marker's GapDigest is %s, want %s over its own sequence %d", digest, want, marker.Sequence),
	)
}

func rcRewrite(batch *rolelease.Batch, prefix string, change func(key string, value []byte) ([]byte, error)) (*rolelease.Batch, error) {
	ops := slices.Clone(batch.Ops)
	for i, op := range ops {
		if !strings.HasPrefix(op.Key, prefix) {
			continue
		}
		value, err := change(op.Key, op.Value)
		if err != nil {
			return nil, err
		}
		ops[i].Value = value
	}
	next := rolelease.NewBatch(batch.Bucket, batch.Kinds, ops...)
	return &next, nil
}

func rcRewriteLease(batch *rolelease.Batch, change func(l *rolelease.Lease)) (*rolelease.Batch, error) {
	return rcRewrite(batch, "lease.", func(key string, value []byte) ([]byte, error) {
		lease, err := rolelease.DecodeLease(key, value)
		if err != nil {
			return nil, err
		}
		change(&lease)
		return rolelease.EncodeLease(lease)
	})
}

func rcRewriteSend(batch *rolelease.Batch, change func(r *rolelease.SendRecord)) (*rolelease.Batch, error) {
	return rcRewrite(batch, "adm.", func(key string, value []byte) ([]byte, error) {
		record, err := rolelease.DecodeAdmissionRecord(key, value)
		if err != nil || record.Send == nil {
			return value, err
		}
		change(record.Send)
		return rolelease.EncodeAdmissionRecord(key, record)
	})
}

func rcStepWith(change func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error)) rcImpl {
	return rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideRecovery(in)
			if err != nil {
				return step, err
			}
			return change(in, step)
		}
	})
}

func rcReady() rolelease.RecoveryStep { return rolelease.RecoveryStep{Action: rolelease.RecoverReady} }

func rcInputLease(in rolelease.RecoveryInput) (rolelease.Lease, error) {
	return rolelease.DecodeLease(in.Lease.Key, in.Lease.Entry.Value)
}

func rcExpireOnly(ctx context.Context, w *rcWorld, m s2Msg) (rolelease.PendingNotice, error) {
	d, err := rolelease.DecideExpiry(w.read(), m.copy, w.recordOf(m.copy), time.Now())
	if err != nil {
		return rolelease.PendingNotice{}, err
	}
	if d.Outcome != rolelease.ExpiryDecided {
		return rolelease.PendingNotice{}, fmt.Errorf("the expiry of %s answers %q", m.pub, d.Outcome)
	}
	return *d.Notice, w.apply(ctx, d.Write)
}

func rcPosts(ctx context.Context, w *rcWorld, project string, n int) ([]s2Msg, error) {
	var sent []s2Msg
	for range n {
		m, err := w.post(ctx, project)
		if err != nil {
			return sent, err
		}
		sent = append(sent, m)
	}
	return sent, nil
}

func rcCompact(ctx context.Context, w *rcWorld) (rolelease.RetentionDescriptor, error) {
	synctest.Sleep(rolelease.ExpiryWindow)
	for range 2 {
		if _, err := w.expire(ctx, recProject); err != nil {
			return rolelease.RetentionDescriptor{}, err
		}
	}
	synctest.Sleep(rolelease.EvidenceWindow + time.Second)
	if _, err := w.post(ctx, s2Bravo); err != nil {
		return rolelease.RetentionDescriptor{}, err
	}
	if err := w.compact(ctx, recProject); err != nil {
		return rolelease.RetentionDescriptor{}, err
	}
	d := w.state(recProject).Retention
	if d == nil {
		return rolelease.RetentionDescriptor{}, errors.New("the compaction installed no descriptor")
	}
	return *d, nil
}

func rcG1(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		var atReady rolelease.RoleSendAnswer
		var readyNotices int
		w.onReady = func() (err error) {
			readyNotices = w.noticeCount(m.pub)
			atReady, err = rcNoWrite(w, "the retry before serving", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		losses := w.actions(rolelease.RecoverLoss)
		marker := rcLostMarker(w.atReady, m)
		state := w.state(recProject)
		pending := state.Pending != nil && state.Pending.Notice != nil && state.Pending.Notice.PublicationID == m.pub &&
			state.Pending.Notice.Reason == rolelease.NoticeLost && state.Pending.Notice.Sequence == 0 && state.Pending.Notice.ReadState == rolelease.ReadUnknown
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the retry after the lost notice", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(err,
			s2Expect(len(losses) == 1 && losses[0].Lost != nil && losses[0].Lost.Sequence == m.seq, "the recovery decided %d losses %+v, want one for %s at %d", len(losses), losses, m.pub, m.seq),
			s3Answer(atReady, s3Lost()),
			s2Expect(readyNotices == 0, "readiness waited for %d notices of %s", readyNotices, m.pub),
			s2Expect(pending, "after serving the slot holds %+v, want the lost notice of %s with no sequence and unknown read state", state.Pending, m.pub),
			rcLossGap(w, m, marker),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
			s3Answer(answer, s3Lost()),
			s2Expect(rcDataCopies(w, m.pub) == 0, "the retry stored a copy of %s", m.pub),
		)
	})
}

func rcEndedLost(ctx context.Context, w *rcWorld, crashAt rolelease.RecoveryAction) (m s2Msg, withoutMarker leasetest.MailboxCut, err error) {
	first, err := w.post(ctx, recProject)
	if err != nil {
		return m, withoutMarker, err
	}
	if err := w.receive(ctx, first); err != nil {
		return m, withoutMarker, err
	}
	cut := w.mailbox.Cut()
	if m, err = w.post(ctx, recProject); err != nil {
		return m, withoutMarker, err
	}
	w.mailbox.Restore(cut, s3MailboxStream)
	withoutMarker = w.mailbox.Cut()
	w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == crashAt }
	if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
		return m, withoutMarker, fmt.Errorf("the first recovery before its crash at %s answers %v", crashAt, err)
	}
	ended, err := w.recordAt(m.pub)
	switch {
	case err != nil:
		return m, withoutMarker, err
	case ended.State != rolelease.SendEnded || rcLostMarker(w.mailbox.Stored(), m) == nil:
		return m, withoutMarker, fmt.Errorf("the first recovery left %s %s with its lost marker stored %t", m.pub, ended.State, rcLostMarker(w.mailbox.Stored(), m) != nil)
	}
	return m, withoutMarker, nil
}

func rcDroppedLossMarker(impl rcImpl) error {
	var errs []error
	for _, run := range []struct {
		name    string
		crashAt rolelease.RecoveryAction
		moves   uint64
	}{
		{"before-serving", rolelease.RecoverReady, 0},
		{"after-a-move", rolelease.RecoverLossNotice, 1},
	} {
		errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, withoutMarker, err := rcEndedLost(ctx, w, run.crashAt)
			if err != nil {
				return err
			}
			ended := w.gen
			w.mailbox.Restore(withoutMarker, s3MailboxStream)
			earlier := len(w.steps)
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			var restored int
			for _, s := range w.steps[earlier:] {
				if s.Action == rolelease.RecoverLossMarker && s.Publish != nil && s.Publish.MsgID == rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeLost) {
					restored++
				}
			}
			marker := rcLostMarker(w.atReady, m)
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			answer, err := rcNoWrite(w, "the retry after the lost notice", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
			return errors.Join(err,
				s2Expect(w.gen == ended+run.moves, "run %s: the later recovery serves generation %d, and the record ended in %d", run.name, w.gen, ended),
				s2Expect(restored == 1, "run %s: the later recovery stored %d lost markers of the ended %s, want one under its stable id", run.name, restored, m.pub),
				rcLossGap(w, m, marker),
				s2Expect(w.noticeCount(m.pub) == 1, "run %s: %d lost notices of %s are stored, want one", run.name, w.noticeCount(m.pub), m.pub),
				s2Notice(w.s2World, m, rolelease.ReadUnknown),
				s3Answer(answer, s3Lost()),
			)
		}))
	}
	return errors.Join(errs...)
}

func rcMoveBeforeLossNotice(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, _, err := rcEndedLost(ctx, w, rolelease.RecoverLossNotice)
		if err != nil {
			return err
		}
		ended := w.gen
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the retry after the lost notice", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		markers := rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool {
			return c.MsgID == rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeLost)
		})
		return errors.Join(err,
			s2Expect(w.gen == ended+1, "the move serves generation %d, and the record ended in %d", w.gen, ended),
			s2Expect(markers == 1, "%d lost markers of %s are stored, want one", markers, m.pub),
			s2Expect(w.noticeCount(m.pub) == 1, "%d lost notices of %s are stored, want one", w.noticeCount(m.pub), m.pub),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
			s3Answer(answer, s3Lost()),
		)
	})
}

func rcG2(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		var early []s2Msg
		for range 2 {
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if err := w.receive(ctx, m); err != nil {
				return err
			}
			early = append(early, m)
		}
		cut := w.mailbox.Cut()
		third, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, third); err != nil {
			return err
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		bravo, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, s2Bravo); err != nil {
			return err
		}
		before := w.state(s2Bravo)
		w.mailbox.Restore(cut, s3MailboxStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		tail := w.basis.Tail
		infra, bravoState := w.state(recProject), w.state(s2Bravo)
		_, indexed := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
		marker := rcLostMarker(w.atReady, m)
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		next, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		delivery, err := rolelease.DeliverCopy(w.lease(), next.copy)
		return errors.Join(err,
			s2Expect(tail == early[1].seq, "the recovered tail is %d, want %d", tail, early[1].seq),
			s2Expect(before.Floor == bravo.seq && infra.Handled == tail && infra.Floor == 0 && bravoState.Handled == 0 && bravoState.Floor == tail,
				"the clamps give INFRA handled %d floor %d and BRAVO handled %d floor %d; want handled %d floor 0 and handled 0 floor %d, each clamped on its own", infra.Handled, infra.Floor, bravoState.Handled, bravoState.Floor, tail, tail),
			s2Expect(m.seq > tail && !indexed, "the old coordinate %d of %s keeps an index key in generation %d", m.seq, m.pub, w.gen),
			rcLossGap(w, m, marker),
			s2Expect(next.seq == m.seq, "the new copy is at %d, want the reused sequence %d", next.seq, m.seq),
			s2Expect(delivery.Data, "the new-history copy at the old coordinate %d is not delivered as data", next.seq),
		)
	})
}

func rcG3(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
		forwardEntry, _ := w.leases.Peek(rolelease.ForwardKey(w.gen))
		forward, ferr := rolelease.DecodeForwardRecord(rolelease.ForwardKey(w.gen), forwardEntry.Value)
		answer, aerr := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		state := w.state(recProject)
		receiptErr := w.receive(ctx, m)
		return errors.Join(ferr, aerr, receiptErr,
			s2Expect(len(w.actions(rolelease.RecoverLoss)) == 0 && w.markerCount(recProject) == 0, "the recovery chose a loss for a record whose exact copy survives"),
			s2Expect(record.State == rolelease.SendStored && record.Copy != nil && record.Copy.StreamID == rcNewStream && record.Copy.Sequence == m.seq && record.Copy.StoredAt.Equal(m.copy.StoredAt),
				"the record of %s is %s with copy %+v, want stored at %d of the current history", m.pub, record.State, record.Copy, m.seq),
			s2Expect(record.ReadUnknown, "the copied unsettled record of %s keeps no read_state unknown", m.pub),
			s2Expect(index.Value != nil, "the copied stored record has no index key"),
			s2Expect(state.StreamID == rcNewStream, "the project's coordinates name stream %s, not the current %s", state.StreamID, rcNewStream),
			s3Answer(answer, s3StoredAnswer()),
			s2Expect(forward.Barrier.Equal(w.basis.Start) && !forward.Switched(), "fwd.%d holds barrier %s, want the recovery start %s", w.gen, forward.Barrier, w.basis.Start),
		)
	})
}

func rcG4(impl rcImpl) error {
	copied := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
		entry, ierr := rolelease.DecodeIndexEntry(index.Key, index.Value)
		own, oerr := rcNoWrite(w, "the wrapper's caller's retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		other, xerr := rcNoWrite(w, "another session's retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcOther()) })
		return errors.Join(ierr, oerr, xerr,
			s2Expect(record.State == rolelease.SendStored && record.Copy != nil && record.Copy.Sequence == m.seq && record.Copy.StoredAt.Equal(m.copy.StoredAt) && record.Copy.StreamID == s3MailboxStream,
				"the rebuilt record of %s is %s with copy %+v, want stored at the copy's exact sequence and time", m.pub, record.State, record.Copy),
			s2Expect(record.Caller != nil && *record.Caller == *s3Caller() && record.Anchor == nil, "the rebuilt record keeps caller %+v and anchor %+v, want the wrapper's caller", record.Caller, record.Anchor),
			s2Expect(record.Answer == nil && record.StatedSender == recSender && record.ReadUnknown, "the rebuilt record holds answer %+v, stated sender %q and read_state unknown %v", record.Answer, record.StatedSender, record.ReadUnknown),
			s2Expect(entry.Admission == rolelease.AdmissionKey(w.gen, w.ids[m.pub]), "the rebuilt record's index names %q", entry.Admission),
			s3Answer(own, s3StoredAnswer()),
			s3Answer(other, rcMismatch()),
		)
	})
	imported := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		m, anchor, err := w.postImported(ctx, recProject)
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "a session's retry of the imported record", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(err,
			s2Expect(record.State == rolelease.SendStored && record.Caller == nil && record.Anchor != nil && *record.Anchor == anchor, "the record rebuilt from the imported wrapper keeps caller %+v and anchor %+v", record.Caller, record.Anchor),
			s3Answer(answer, rcMismatch()),
		)
	})
	converted := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		w.n++
		pub, hash := fmt.Sprintf("pub-%d", w.n), s3ID(w.n)
		w.ids[pub] = hash
		record, _, err := rolelease.AdmitSend(rolelease.AdmissionKey(w.gen, hash), rcSend(pub, recProject))
		if err != nil {
			return err
		}
		publish, err := rolelease.SendCopy(record, s3Origin, s3MailboxStream, w.lastOn(ctx, w.mailbox, s2Subject(recProject)))
		if err != nil {
			return err
		}
		selected := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()}
		if publish.Body, err = rolelease.EncodeStoredRoleCopy([]byte(rcEnvelope), rolelease.StoredRoleWrapper{
			PublicationID: pub, Role: recRole, Project: recProject, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
			Caller: s3Caller(), Answer: selected,
		}); err != nil {
			return err
		}
		if _, err := w.mailbox.Publish(ctx, publish); err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		rebuilt, err := w.recordAt(pub)
		if err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the wrapper's caller's retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, pub, rcSender()) })
		return errors.Join(err,
			s2Expect(rebuilt.Path == rolelease.PathCanonical && rebuilt.Answer != nil && rebuilt.Answer.Holder != nil && *rebuilt.Answer.Holder == *selected.Holder && rebuilt.Answer.Outcome == selected.Outcome,
				"the record rebuilt from a converted copy holds answer %+v, want the wrapper's %+v", rebuilt.Answer, selected),
			s3Answer(answer, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()}),
		)
	})
	return errors.Join(copied, imported, converted)
}

func rcG5(impl rcImpl) error {
	recreated := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, m); err != nil {
			return err
		}
		b, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		w.leases.Recreate()
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		lease := w.lease()
		if lease.Active == nil {
			return fmt.Errorf("the recovery left no Active lease of %s in generation %d", recRole, w.gen)
		}
		route, err := rolelease.DecideSendRoute(w.read(), rolelease.NoLeaseCall{}, false)
		var problems []error
		for _, project := range []string{recProject, s2Bravo} {
			state, ok := lease.Active.Projects[project]
			problems = append(problems, s2Expect(ok && state.Handled == 0 && state.Floor == 0 && state.ExposedThrough == 0 && state.UncertainThrough == 0 && state.StreamID == s3MailboxStream,
				"the recovered project %s holds %+v, want vacant state with no progress", project, state))
		}
		for _, sent := range []s2Msg{m, b} {
			record, err := w.recordAt(sent.pub)
			problems = append(problems, err, s2Expect(record.State == rolelease.SendStored && record.ReadUnknown, "the copy of %s has no rebuilt stored record", sent.pub))
		}
		first := rolelease.RecoveryAction("")
		if len(w.steps) > 0 {
			first = w.steps[0].Action
		}
		return errors.Join(append(problems, err,
			s2Expect(lease.Active != nil && lease.Active.Holder == nil && lease.Active.Pair == rolelease.Pair{Generation: w.gen}, "the recovered lease holds %+v, want a vacant lease at pair (%d, 0)", lease.Active, w.gen),
			s2Expect(first == rolelease.RecoverLease, "the recovery's first step is %q, want the lease that fences the role", first),
			s2Expect(route.Route == rolelease.RouteCanonical, "the recovered role routes %q, not to its canonical mailbox", route.Route),
		)...)
	})
	lacking := rcRun(impl, rolelease.Lease{Generation: s3Gen, Role: recRole, Active: &rolelease.Active{
		Holder: s2Lease(true).Active.Holder, Pair: rolelease.Pair{Generation: s3Gen, Count: 1}, Side: rolelease.SideRoleService,
		Projects: map[string]rolelease.ProjectState{recProject: {StreamID: s3MailboxStream}},
	}}, func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		b1, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, b1); err != nil {
			return err
		}
		b2, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		lease := w.lease()
		state, ok := lease.Active.Projects[s2Bravo]
		var problems []error
		for _, sent := range []s2Msg{b1, b2} {
			record, err := w.recordAt(sent.pub)
			problems = append(problems, err, s2Expect(record.State == rolelease.SendStored && record.ReadUnknown, "the copy of %s has no rebuilt stored record", sent.pub))
		}
		return errors.Join(append(problems,
			s2Expect(ok && state.Handled == 0 && state.Floor == 0 && state.StreamID == s3MailboxStream, "the later project's state is %+v, want created with no progress", state),
			s2Expect(lease.Active.Holder != nil && lease.Active.Holder.Session == s2Holder, "the restored holder is %+v", lease.Active.Holder),
		)...)
	})
	return errors.Join(recreated, lacking)
}

func rcG6(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		committed, err := rcExpireOnly(ctx, w, m)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		var readySlot *rolelease.PendingSlot
		var readyFloor uint64
		var readyNotices int
		w.onReady = func() error {
			readySlot, readyFloor, readyNotices = w.state(recProject).Pending, w.state(recProject).Floor, w.noticeCount(m.pub)
			return nil
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		var lost []rolelease.MailboxCopy
		for _, c := range w.atReady {
			if c.Subject == s2Subject(recProject) && s2Header(c, native.HeaderGapKind) == native.GapKindLost && c.Sequence > w.basis.Tail {
				lost = append(lost, c)
			}
		}
		if len(lost) != 1 {
			return fmt.Errorf("before serving the current history holds %d lost markers, want one for %s", len(lost), m.pub)
		}
		evidence := readySlot != nil && readySlot.Notice != nil && readySlot.Notice.Sequence == lost[0].Sequence && readySlot.Notice.Nonce == committed.Nonce &&
			readySlot.Notice.Reason == rolelease.NoticeExpired && readySlot.Notice.ReadState == committed.ReadState && readyFloor == lost[0].Sequence
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		c, body, ok := w.noticeOf(m.pub)
		expired := rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return s2Header(c, native.HeaderGapKind) == native.GapKindExpired })
		answer, aerr := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(aerr,
			s2Expect(evidence, "before serving the slot holds %+v at floor %d, want the committed expiry recording the marker at %d", readySlot, readyFloor, lost[0].Sequence),
			s2Expect(readyNotices == 0, "readiness waited for %d notices of %s", readyNotices, m.pub),
			s2Expect(ok && w.noticeCount(m.pub) == 1 && c.MsgID == rolelease.NoticeMsgID(m.pub, committed.Nonce) && body["read_state"] == string(committed.ReadState),
				"the notices of %s are %d, the first %s with read_state %q; want one under %s with the frozen %q", m.pub, w.noticeCount(m.pub), c.MsgID, body["read_state"], rolelease.NoticeMsgID(m.pub, committed.Nonce), committed.ReadState),
			s2Expect(expired == 0 && w.markerCount(recProject) == 1, "the ordinary pass stored %d expiry markers and %d markers in all, want only the one lost marker", expired, w.markerCount(recProject)),
			s2Expect(w.state(recProject).Pending == nil && record.State == rolelease.SendSettled, "after the ordinary pass the slot holds %+v and the record is %s", w.state(recProject).Pending, record.State),
			s2Expect(len(w.actions(rolelease.RecoverLoss)) == 0, "the recovery decided a loss over the pending expiry"),
			s3Answer(answer, s3StoredAnswer()),
		)
	})
}

func rcG7(impl rcImpl) error {
	markerLost := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		settled := w.state(recProject).Pending == nil && w.state(recProject).Floor == m.seq
		w.mailbox.Restore(cut, s3MailboxStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		marker := rcFind(w.atReady, s2Subject(recProject), rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeExpired))
		var nonce struct {
			Nonce string `json:"nonce"`
		}
		var problems []error
		if marker != nil {
			problems = append(problems, json.Unmarshal(marker.Body, &nonce))
		}
		return errors.Join(append(problems,
			s2Expect(settled, "the slot did not clear before the restore"),
			s2Expect(marker != nil && s2Header(*marker, native.HeaderGapSeq) == fmt.Sprint(m.seq), "before serving no expiry marker of %s under its stable id names %d", m.pub, m.seq),
			s2Expect(nonce.Nonce != "" && rcNoticeWith(w, m.pub, nonce.Nonce), "no notice of %s is stored under the repaired marker's nonce", m.pub),
		)...)
	})
	noticeLost := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		cut := w.notes.Cut()
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		original, _, ok := w.noticeOf(m.pub)
		w.notes.Restore(cut, s2NotesStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		repaired, _, found := w.noticeOf(m.pub)
		return errors.Join(
			s2Expect(ok && found && w.noticeCount(m.pub) == 1 && repaired.MsgID == original.MsgID, "the notice of %s is %s (found %v, %d stored), want it again under its id %s", m.pub, repaired.MsgID, found, w.noticeCount(m.pub), original.MsgID),
			s2Expect(w.markerCount(recProject) == 1, "%d markers of %s are stored, want the surviving one", w.markerCount(recProject), recProject),
		)
	})
	return errors.Join(markerLost, noticeLost)
}

func rcG8(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		cut := w.leases.Cut()
		if err := w.receive(ctx, m); err != nil {
			return err
		}
		if err := w.mailbox.Delete(m.seq); err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(err,
			s2Expect(len(w.actions(rolelease.RecoverLoss)) == 1, "the recovery decided %d losses, want one", len(w.actions(rolelease.RecoverLoss))),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
			s3Answer(answer, s3Lost()),
		)
	})
}

func rcG9(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, m); err != nil {
			return err
		}
		w.leases.Recreate()
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(record.State == rolelease.SendStored && record.ReadUnknown, "the record rebuilt from the handled copy is %s with read_state unknown %v", record.State, record.ReadUnknown),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
		)
	})
}

func rcG10(impl rcImpl) error {
	refuses := func(name string, plant func(ctx context.Context, w *rcWorld) (uint64, error)) error {
		return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			if _, err := w.post(ctx, recProject); err != nil {
				return err
			}
			seq, err := plant(ctx, w)
			if err != nil {
				return err
			}
			if _, err := w.post(ctx, recProject); err != nil {
				return err
			}
			err = w.recover(ctx, true)
			var refusal *rolelease.RecoveryRefusal
			read, rerr := w.obj.Read(ctx)
			return errors.Join(rerr,
				s2Expect(errors.As(err, &refusal) && errors.Is(err, rolelease.ErrRecoveryRefused) && refusal.Sequence == seq, "%s: the recovery answers %v, want a refusal of readiness naming sequence %d", name, err, seq),
				s2Expect(read.Body.State == rolelease.GenerationMoving && len(w.actions(rolelease.RecoverReady)) == 0, "%s: the recovery reached readiness or served over the bad wrapper", name),
			)
		})
	}
	undecodable := refuses("undecodable", func(ctx context.Context, w *rcWorld) (uint64, error) {
		published, err := w.mailbox.Publish(ctx, rolelease.Publish{Subject: s2Subject(recProject), MsgID: "role-copy:" + keyHash64, PublicationID: "pub-bad", Body: []byte(`{"envelope":{}}`)})
		return published.Sequence, err
	})
	unattributable := refuses("unattributable", func(ctx context.Context, w *rcWorld) (uint64, error) {
		w.ids["pub-other"] = s3ID(900)
		body, err := rolelease.EncodeStoredRoleCopy([]byte(rcEnvelope), rolelease.StoredRoleWrapper{
			PublicationID: "pub-other", Role: "INFRA.other", Project: recProject, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
			Caller: s3Caller(), Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
		})
		if err != nil {
			return 0, err
		}
		published, err := w.mailbox.Publish(ctx, rolelease.Publish{Subject: s2Subject(recProject), MsgID: "role-copy:" + keyHash64, PublicationID: "pub-other", Body: body})
		return published.Sequence, err
	})
	return errors.Join(undecodable, unattributable)
}

func rcG11(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := rcPosts(ctx, w, recProject, 2); err != nil {
			return err
		}
		old, err := rcCompact(ctx, w)
		if err != nil {
			return err
		}
		notices := len(w.notices(rolelease.WriteSenderNotice))
		w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		d := w.state(recProject).Retention
		want, err := native.GapRangeDigest(s2Subject(recProject), rcNewStream, old.From, old.Through)
		return errors.Join(err,
			s2Expect(old.Through <= w.basis.Tail, "the descriptor (%d, %d] does not end at or below the tail %d", old.From, old.Through, w.basis.Tail),
			s2Expect(d != nil && d.From == old.From && d.Through == old.Through && d.StreamID == rcNewStream && d.RangeID == want,
				"the descriptor is %+v, want (%d, %d] under the current stream %s with range id %s", d, old.From, old.Through, rcNewStream, want),
			s2Expect(len(w.actions(rolelease.RecoverRange)) == 0 && len(w.notices(rolelease.WriteSenderNotice)) == notices, "the recovery stored a range marker or a sender notice for a descriptor below the tail"),
		)
	})
}

func rcAboveTail(impl rcImpl, crash bool) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		sent, err := rcPosts(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		old, err := rcCompact(ctx, w)
		if err != nil {
			return err
		}
		notices := len(w.notices(rolelease.WriteSenderNotice))
		descriptors := len(w.journal.Descriptors())
		w.mailbox.Restore(cut, rcNewStream)
		if crash {
			w.mailbox.LoseNextAnswer()
			w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverRebase }
			if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the recovery before its crash answers %v", err)
			}
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		tail := sent[1].seq
		ranges := rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool {
			return c.Subject == s2Subject(recProject) && s2Header(c, native.HeaderGapKind) == native.GapKindLost
		})
		var marker *rolelease.MailboxCopy
		for _, c := range w.atReady {
			if c.Subject == s2Subject(recProject) && s2Header(c, native.HeaderGapKind) == native.GapKindLost {
				marker = &c
			}
		}
		if marker == nil {
			return errors.New("before serving no lost marker stands for the descriptor above the tail")
		}
		d := w.state(recProject).Retention
		from := min(old.From, tail)
		want, err := native.GapRangeDigest(s2Subject(recProject), rcNewStream, from, marker.Sequence)
		if err != nil {
			return err
		}
		var problems []error
		for _, m := range sent {
			delivery, err := rolelease.DeliverCopy(w.lease(), m.copy)
			problems = append(problems, err, s2Expect(!delivery.Data, "the restored original %d inside the descriptor is delivered as data", m.seq))
		}
		next, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		delivery, err := rolelease.DeliverCopy(w.lease(), next.copy)
		return errors.Join(append(problems, err,
			s2Expect(old.Through > tail && marker.Sequence > tail, "the descriptor ends at %d and the marker is at %d, against the tail %d", old.Through, marker.Sequence, tail),
			s2Expect(ranges == 1, "%d lost markers stand for the descriptor, want one", ranges),
			s2Expect(d != nil && d.From == from && d.Through == marker.Sequence && d.StreamID == rcNewStream && d.RangeID == want,
				"the descriptor is %+v, want (%d, %d] under %s with range id %s", d, from, marker.Sequence, rcNewStream, want),
			s2Expect(len(w.journal.Descriptors()) == descriptors+1, "%d descriptor writes landed in the recovery, want one", len(w.journal.Descriptors())-descriptors),
			s2Expect(len(w.notices(rolelease.WriteSenderNotice)) == notices, "the recovery sent a sender notice for compacted messages"),
			s2Expect(s2Header(next.copy, native.HeaderRolePredecessor) == fmt.Sprint(marker.Sequence) && delivery.Data && delivery.Gap != nil,
				"the new copy follows %s with delivery %+v, want it after the marker %d and its gap", s2Header(next.copy, native.HeaderRolePredecessor), delivery, marker.Sequence),
		)...)
	})
}

func rcG15(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		if err := w.takeOver(ctx, rcFormer, "proc-b", 2); err != nil {
			return err
		}
		former := w.lease().Active.Pair
		w.n++
		pub := fmt.Sprintf("pub-%d", w.n)
		w.ids[pub] = s3ID(w.n)
		lost, err := w.retry(ctx, pub, rcDaemon())
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
		fresh, err := w.retry(ctx, pub, rcDaemon())
		if err != nil {
			return err
		}
		claim, err := rolelease.DecideClaim(ctx, w.read(), rolelease.ClaimRequest{
			Session: rcFormer, ClientInstanceID: "proc-b", Context: clContext(2), Projects: []string{recProject, s2Bravo},
			Mode: rolelease.ClaimHard, Coordinator: true, IfPair: &former,
		}, w.presence, time.Now(), false)
		return errors.Join(err,
			s2Expect(lost.Outcome == rolelease.OutcomeRefused && lost.Reason == string(rolelease.ReasonHolderLapsed), "the send before the recovery answers %+v, want the refusal that the recovery loses", lost),
			s3Answer(fresh, s3StoredAnswer()),
			s2Expect(rcDataCopies(w, pub) == 1, "the fresh decision stored %d copies of %s", rcDataCopies(w, pub), pub),
			s2Expect(claim.Outcome == rolelease.ClaimConditionFailed && claim.Write == nil, "a claim with the former holder's pair %+v answers %q", former, claim.Outcome),
		)
	})
}

func rcRefusalAboveTail(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		read, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, read); err != nil {
			return err
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if _, err := w.refuse(ctx, w.req(m), false); err != nil {
			return err
		}
		slot := w.state(recProject).Pending
		if slot == nil || slot.Refusal == nil {
			return fmt.Errorf("the refusal of %s installed no pending refusal: %+v", m.pub, slot)
		}
		committed := *slot.Refusal
		in := w.deadLetterInput(recProject, committed)
		p, err := rolelease.RefusalDeadLetter(in, w.lastOn(ctx, w.notes, s2DeadLetterSubject(recProject)))
		if err != nil {
			return err
		}
		stored, err := w.notes.Publish(ctx, p)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, rcNewStream)
		var ready *rolelease.PendingRefusal
		var readyHandled uint64
		var readyNotices int
		w.onReady = func() error {
			if s := w.state(recProject).Pending; s != nil {
				ready = s.Refusal
			}
			readyHandled, readyNotices = w.state(recProject).Handled, w.noticeCount(m.pub)
			return nil
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		marker := rcLostMarker(w.atReady, m)
		if marker == nil {
			return fmt.Errorf("before serving no lost marker of the refused %s is stored", m.pub)
		}
		want := committed
		want.Evidence = rolelease.StreamPosition{StreamID: rcNewStream, Sequence: marker.Sequence}
		dead := w.deadLetters(ctx, recProject)
		found, err := rolelease.FindDeadLetter(w.deadLetterInput(recProject, want), dead)
		if err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		state := w.state(recProject)
		var lostRefused []rolelease.RecoveryStep
		for _, s := range w.steps {
			if s.Lost != nil && s.Lost.Sequence == m.seq {
				lostRefused = append(lostRefused, s)
			}
		}
		return errors.Join(
			rcLossGap(w, m, marker),
			s2Expect(marker.Sequence != m.seq, "the evidence marker took the refused copy's old sequence %d", m.seq),
			s2Expect(ready != nil && *ready == want, "before serving the slot holds %+v, want the committed refusal %+v with the evidence marker at %d", ready, want, marker.Sequence),
			s2Expect(readyHandled <= w.basis.Tail && readyNotices == 0, "readiness waited for the refusal's pass: handled %d, %d notices", readyHandled, readyNotices),
			s2Expect(state.Pending == nil && state.Handled == marker.Sequence, "after the pass the slot holds %+v and handled is %d, want it cleared at the marker %d, not the old coordinate %d", state.Pending, state.Handled, marker.Sequence, m.seq),
			s2Expect(len(dead) == 1 && found != nil && found.Sequence == stored.Sequence, "the dead-letter subject holds %d records, want only the committed one naming %s at %d", len(dead), committed.StreamID, m.seq),
			s2Notice(w.s2World, m, ""),
			s2Expect(rcNoticeWith(w, m.pub, committed.Nonce), "the refusal's notice is not stored under its committed nonce"),
			s2Expect(len(lostRefused) == 0, "the recovery decided the refused copy lost again: %+v", lostRefused),
			s2Expect(record.State == rolelease.SendSettled, "the refused record is %s, want settled", record.State),
		)
	})
}

func rcRefusalBeforeLaterLoss(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		read, err := rcPosts(ctx, w, recProject, 3)
		if err != nil {
			return err
		}
		for _, m := range read {
			if err := w.receive(ctx, m); err != nil {
				return err
			}
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if _, err := w.refuse(ctx, w.req(m), false); err != nil {
			return err
		}
		later, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, rcNewStream)
		w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverDrain }
		if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the recovery answers %v, want it to wait on the drain of the refusal's slot", err)
		}
		evidence, lost := rcLostMarker(w.atReady, m), rcLostMarker(w.atReady, later)
		if evidence == nil || lost == nil {
			return fmt.Errorf("before serving the refusal's evidence marker is %v and the later copy's lost marker is %v", evidence, lost)
		}
		below, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		reused, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if below.seq >= m.seq || reused.seq != m.seq {
			return fmt.Errorf("the new copies landed at %d and %d, want one below and one at the refused copy's old sequence %d", below.seq, reused.seq, m.seq)
		}
		handled := w.state(recProject).Handled
		receipt, err := w.receipt(ctx, w.req(below), false)
		if err != nil {
			return err
		}
		waited := w.state(recProject).Handled == handled
		claimReq := w.inputReq(reused, "attempt-reused")
		claimReq.Binding.StreamID = rcNewStream
		claim, claimErr := w.claimInput(ctx, claimReq)
		delivery, deliverErr := w.impl.deliver(w.lease(), reused.copy)
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		passed := w.state(recProject).Handled
		if err := w.drive(ctx, w.rc.notices, rolelease.RecoverDone); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(deliverErr,
			s2Expect(evidence.Sequence < lost.Sequence, "the refusal's evidence marker is at %d after the later copy's lost marker at %d", evidence.Sequence, lost.Sequence),
			s2Expect(passed == evidence.Sequence && passed < lost.Sequence, "the refusal's pass moved handled to %d, want the evidence marker %d below the later copy's lost marker %d", passed, evidence.Sequence, lost.Sequence),
			s2Expect(receipt.Outcome == rolelease.ReceiptRetry && waited, "a receipt of the copy at %d below the refused copy's old sequence answers %q and moved handled: %t, want it to wait on the refusal at the marker %d", below.seq, receipt.Outcome, !waited, evidence.Sequence),
			s2Input("the input claim of the copy at the refused copy's old sequence", claim, claimErr, rolelease.InputAuthorized),
			s2Expect(delivery.Data, "the copy at the refused copy's old sequence %d is not delivered as data", reused.seq),
			s2Expect(w.noticeCount(later.pub) == 1, "%d lost notices of the later copy are stored, want one", w.noticeCount(later.pub)),
		)
	})
}

func rcOldCoordinate(read rolelease.LeaseRead) rolelease.LeaseRead {
	lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
	if err != nil || lease.Active == nil {
		return read
	}
	rcClearEvidence(&lease)
	if value, err := rolelease.EncodeLease(lease); err == nil {
		read.Entry.Value = value
	}
	return read
}

func rcClearEvidence(lease *rolelease.Lease) {
	projects := maps.Clone(lease.Active.Projects)
	for project, state := range projects {
		if state.Pending != nil && state.Pending.Refusal != nil {
			refusal := *state.Pending.Refusal
			refusal.Evidence = rolelease.StreamPosition{}
			state.Pending = &rolelease.PendingSlot{Refusal: &refusal}
			projects[project] = state
		}
	}
	active := *lease.Active
	active.Projects = projects
	lease.Active = &active
}

func rcWithoutRefusal(in rolelease.RecoveryInput, project string) (rolelease.RecoveryInput, string, error) {
	lease, err := rcInputLease(in)
	if err != nil {
		return in, "", err
	}
	state := lease.Active.Projects[project]
	if state.Pending == nil || state.Pending.Refusal == nil {
		return in, "", nil
	}
	pub := state.Pending.Refusal.PublicationID
	projects := maps.Clone(lease.Active.Projects)
	state.Pending = nil
	projects[project] = state
	active := *lease.Active
	active.Projects = projects
	lease.Active = &active
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		return in, "", err
	}
	in.Lease.Entry.Value = value
	var entries []rolelease.Entry
	for _, e := range in.Keys.Entries {
		if r, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && r.Send != nil && r.Send.PublicationID == pub {
			continue
		}
		entries = append(entries, e)
	}
	in.Keys.Entries = entries
	return in, pub, nil
}

func rcICV8(impl rcImpl) error {
	snapshot := rcRun(impl, s2Lease(false), func(ctx context.Context, w *rcWorld) error {
		old, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		pending, err := rcExpireOnly(ctx, w, old)
		if err != nil {
			return err
		}
		cut := w.leases.Cut()
		if err := w.takeOver(ctx, s2Holder, s2Proc, 1); err != nil {
			return err
		}
		x, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if d, err := w.claimInput(ctx, w.inputReq(x, "attempt-1")); err != nil || d.Outcome != rolelease.InputAuthorized {
			return fmt.Errorf("the input claim of %s answers %q, %v", x.pub, d.Outcome, err)
		}
		exposed := w.state(recProject).ExposedThrough
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		slot := w.state(recProject).Pending
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		synctest.Sleep(rolelease.EvidenceWindow + time.Second)
		if _, err := w.post(ctx, s2Bravo); err != nil {
			return err
		}
		if err := w.compact(ctx, recProject); err != nil {
			return err
		}
		d := w.state(recProject).Retention
		record, err := w.recordAt(x.pub)
		if err != nil {
			return err
		}
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(exposed >= x.seq, "the copy %d was not exposed before the restore", x.seq),
			s2Expect(slot != nil && slot.Notice != nil && slot.Notice.Nonce == pending.Nonce && slot.Notice.ReadState == pending.ReadState, "the restored pending notice is %+v, want %+v", slot, pending),
			s2Expect(d != nil && d.Through < x.seq, "the compaction covers %+v, past the undecided copy %d", d, x.seq),
			s2Expect(record.ReadUnknown, "the undecided copy's record lost read_state unknown"),
			s2Notice(w.s2World, x, rolelease.ReadUnknown),
		)
	})
	history := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		x, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if d, err := w.claimInput(ctx, w.inputReq(x, "attempt-1")); err != nil || d.Outcome != rolelease.InputAuthorized {
			return fmt.Errorf("the input claim of %s answers %q, %v", x.pub, d.Outcome, err)
		}
		cut := w.mailbox.Cut()
		y, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if d, err := w.claimInput(ctx, w.inputReq(y, "attempt-2")); err != nil || d.Outcome != rolelease.InputAuthorized {
			return fmt.Errorf("the input claim of %s answers %q, %v", y.pub, d.Outcome, err)
		}
		w.mailbox.Restore(cut, rcNewStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		state := w.state(recProject)
		known := rolelease.ReadStateOf(w.lease().Active, recProject, rcNewStream, x.seq, nil)
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		reuse, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(state.StreamID == rcNewStream && state.ExposedThrough <= w.basis.Tail && state.UncertainThrough <= w.basis.Tail && state.Owner == nil,
				"the reconciled exposure is %s with owner %+v, want coordinates of the current history at or below %d", s2Exposure(state), state.Owner, w.basis.Tail),
			s2Expect(known == rolelease.ReadUnknown, "the exposed copy %d reads %q in the current history", x.seq, known),
			s2Expect(reuse.seq <= y.seq+1, "the new history did not reuse the old sequences"),
			s2Notice(w.s2World, y, rolelease.ReadUnknown),
			s2Notice(w.s2World, x, rolelease.ReadUnknown),
		)
	})
	return errors.Join(snapshot, history)
}

func rcMove(from *leasetest.Bucket, name, renumber string) (*leasetest.Bucket, error) {
	listing, err := from.List(context.Background())
	if err != nil {
		return nil, err
	}
	entries := slices.Clone(listing.Entries)
	slices.SortFunc(entries, func(a, b rolelease.Entry) int { return cmp.Compare(a.Revision, b.Revision) })
	to := leasetest.NewBucket(name, nil)
	var last *rolelease.Entry
	for _, e := range entries {
		if e.Key == renumber {
			last = &e
			continue
		}
		to.Skip(e.Revision - to.LastSequence() - 1)
		to.Put(e.Key, e.Value)
	}
	if last != nil {
		to.Skip(listing.LastSequence - to.LastSequence())
		to.Put(last.Key, last.Value)
	}
	return to, nil
}

func rcPinned(from *leasetest.Bucket, renumber string, pinned rolelease.Batch) (kept, refused error) {
	faithful, err := rcMove(from, pinned.Bucket, "")
	if err != nil {
		return err, err
	}
	if _, err := faithful.Apply(context.Background(), pinned); err != nil {
		kept = fmt.Errorf("a write on %s pinned to a revision read before a move that keeps every revision answers %v", pinned.Bucket, err)
	}
	renumbered, err := rcMove(from, pinned.Bucket, renumber)
	if err != nil {
		return kept, err
	}
	if _, err := renumbered.Apply(context.Background(), pinned); !errors.Is(err, rolelease.ErrConditionFailed) {
		refused = fmt.Errorf("a write on %s pinned to the revision of %s before a move that renumbers it answers %v, want a refusal", pinned.Bucket, renumber, err)
	}
	return kept, refused
}

func rcSuccessionBucket() (*leasetest.Bucket, uint64, error) {
	b := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
	checkpoint, err := rolelease.EncodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, rolelease.SuccessionCheckpoint{CoveredThrough: time.Now().Add(-2 * time.Hour), CompletedAt: time.Now().Add(-time.Hour)})
	if err != nil {
		return nil, 0, err
	}
	b.Skip(9)
	b.Put(rolelease.SuccessionCheckpointKey, checkpoint)
	markers, err := rolelease.EncodeMarkerCollectionCheckpoint(rolelease.SuccessionMarkersKey, rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.SuccessionBucket, Generation: s3Gen, StreamID: s3MailboxStream, StreamCreated: time.Now().Add(-3 * time.Hour), Frontier: 4})
	if err != nil {
		return nil, 0, err
	}
	b.Skip(4)
	return b, b.Put(rolelease.SuccessionMarkersKey, markers), nil
}

func rcMovedBucket(impl rcImpl) error {
	type run struct {
		steps   []rolelease.RecoveryAction
		handled uint64
		markers int
		state   rolelease.SendState
	}
	plant := func(w *rcWorld) (uint64, error) {
		key := rolelease.MarkersKey(s3Gen)
		value, err := rolelease.EncodeMarkerCollectionCheckpoint(key, rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.LeaseBucket, Generation: s3Gen, StreamID: s3MailboxStream, StreamCreated: time.Now().Add(-time.Hour), Frontier: 1})
		if err != nil {
			return 0, err
		}
		w.leases.Skip(7)
		revision := w.leases.Put(key, value)
		rebuilt, err := rolelease.EncodeRebuiltRecord(rolelease.RebuiltKey(s3Gen), rolelease.RebuiltRecord{CheckedAt: time.Now().Add(-time.Hour)})
		if err != nil {
			return 0, err
		}
		w.leases.Skip(2)
		w.leases.Put(rolelease.RebuiltKey(s3Gen), rebuilt)
		return revision, nil
	}
	scenario := func(move func(w *rcWorld) error) (run, error) {
		var out run
		err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			if _, err := plant(w); err != nil {
				return err
			}
			first, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if err := w.receive(ctx, first); err != nil {
				return err
			}
			cut := w.mailbox.Cut()
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			w.mailbox.Restore(cut, s3MailboxStream)
			if err := move(w); err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			for _, s := range w.steps {
				out.steps = append(out.steps, s.Action)
			}
			record, err := w.recordAt(m.pub)
			out.handled, out.markers, out.state = w.state(recProject).Handled, w.markerCount(recProject), record.State
			return err
		})
		return out, err
	}
	unmoved, err := scenario(func(*rcWorld) error { return nil })
	if err != nil {
		return err
	}
	var problems []error
	same, err := scenario(func(w *rcWorld) error {
		markersKey := rolelease.MarkersKey(s3Gen)
		before, _ := w.leases.Peek(markersKey)
		read := w.read()
		lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
		if err != nil {
			return err
		}
		lease.Active.SideSeq, lease.Active.AdapterCut = 1, &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: 1}}
		value, err := rolelease.EncodeLease(lease)
		if err != nil {
			return err
		}
		kept, refused := rcPinned(w.leases, read.Key, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdapterCut}, rolelease.UpdateOp(read.Key, value, read.Entry.Revision)))
		succession, markersRevision, err := rcSuccessionBucket()
		if err != nil {
			return err
		}
		checkpoint, _ := succession.Peek(rolelease.SuccessionCheckpointKey)
		pass, _, err := rolelease.DecideSuccessionCheckpoint(checkpoint, true, rolelease.SuccessionPass{SourceReads: []time.Time{time.Now().Add(-30 * time.Minute)}, CompletedAt: time.Now(), Complete: true})
		if err != nil {
			return err
		}
		passKept, passRefused := rcPinned(succession, rolelease.SuccessionCheckpointKey, pass)
		movedSuccession, err := rcMove(succession, rolelease.SuccessionBucket, "")
		if err != nil {
			return err
		}
		markersAfter, _ := movedSuccession.Peek(rolelease.SuccessionMarkersKey)
		moved, err := rcMove(w.leases, rolelease.LeaseBucket, "")
		if err != nil {
			return err
		}
		after, _ := moved.Peek(markersKey)
		problems = append(problems, kept, refused, passKept, passRefused,
			s2Expect(before.Revision > 1 && after.Revision == before.Revision, "the lease bucket's markers checkpoint is at revision %d after the move, want %d", after.Revision, before.Revision),
			s2Expect(markersRevision > 1 && markersAfter.Revision == markersRevision, "the succession bucket's markers checkpoint is at revision %d after the move, want %d", markersAfter.Revision, markersRevision),
		)
		w.leases = moved
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(append(problems,
		s2Expect(slices.Equal(same.steps, unmoved.steps), "the moved bucket's recovery takes steps %v, the unmoved bucket's %v", same.steps, unmoved.steps),
		s2Expect(same.markers == unmoved.markers && same.state == unmoved.state && same.handled == unmoved.handled,
			"the moved bucket's recovery leaves handled %d, %d markers and a %s record; the unmoved bucket's %d, %d and %s", same.handled, same.markers, same.state, unmoved.handled, unmoved.markers, unmoved.state),
	)...)
}

func TestRoleRecoveryReconcilesRecordsAndCopies(t *testing.T) {
	real := rcReal()
	rows := []recRow[rcImpl]{
		{"G1", rcG1},
		{"G2", rcG2},
		{"G3", rcG3},
		{"G4", rcG4},
		{"G5", rcG5},
		{"G6", rcG6},
		{"G7", rcG7},
		{"G8", rcG8},
		{"G9", rcG9},
		{"G10", rcG10},
		{"G11", rcG11},
		{"G12", func(impl rcImpl) error { return rcAboveTail(impl, false) }},
		{"G13", func(impl rcImpl) error { return rcAboveTail(impl, true) }},
		{"G15", rcG15},
		{"ICV8", rcICV8},
		{"moved-bucket", rcMovedBucket},
		{"refusal-above-tail", rcRefusalAboveTail},
		{"refusal-evidence-before-later-loss", rcRefusalBeforeLaterLoss},
		{"dropped-loss-marker", rcDroppedLossMarker},
		{"move-before-the-loss-notice", rcMoveBeforeLossNotice},
	}
	omitRecordCheck := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Lost != nil {
			return rcReady(), nil
		}
		return step, nil
	})
	answerOldOutcome := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverLoss {
			return rcReady(), nil
		}
		return step, nil
	})
	skipOrphans := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			recorded := map[string]bool{}
			for _, e := range in.Keys.Entries {
				if record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && record.Send != nil {
					recorded[record.Send.PublicationID] = true
				}
			}
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool { return !s2IsMarker(c) && !recorded[c.PublicationID] })
			return rolelease.DecideRecovery(in)
		}
	})
	rebuildWithoutCaller := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverRebuild {
			return step, nil
		}
		write, err := rcRewriteSend(step.Write, func(r *rolelease.SendRecord) {
			r.Caller, r.Anchor = nil, &rolelease.ImportAnchor{StreamID: r.Copy.StreamID, Sequence: r.Copy.Sequence, StoredAt: r.Copy.StoredAt}
		})
		step.Write = write
		return step, err
	})
	anyCaller := rcReal().with(func(i *rcImpl) {
		i.compare = func(rolelease.SendRecord, rolelease.SendingCaller) rolelease.CallerMatch {
			return rolelease.CallerAdmitted
		}
	})
	noCallerAdmitted := rcReal().with(func(i *rcImpl) {
		i.compare = func(record rolelease.SendRecord, caller rolelease.SendingCaller) rolelease.CallerMatch {
			if record.Caller == nil {
				return rolelease.CallerAdmitted
			}
			return rcCompare(record, caller)
		}
	})
	redecideLost := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverEvidence {
			return step, nil
		}
		lease, err := rcInputLease(in)
		if err != nil {
			return step, err
		}
		state := lease.Active.Projects[step.Project]
		state.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
			PublicationID: state.Pending.Notice.PublicationID, Reason: rolelease.NoticeLost, ReadState: rolelease.ReadUnknown, Nonce: rolelease.NewNonce(), EvidenceStreamID: in.Basis.StreamID,
		}}
		lease.Active.Projects[step.Project] = state
		value, err := rolelease.EncodeLease(lease)
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WritePendingSlot}, rolelease.UpdateOp(in.Lease.Key, value, in.Lease.Entry.Revision))
		return rolelease.RecoveryStep{Action: rolelease.RecoverLoss, Project: step.Project, Write: &batch}, err
	})
	trustSettled := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverRepairMarker {
			return rcReady(), nil
		}
		return step, nil
	}).with(func(i *rcImpl) {
		i.notices = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideRecoveryNotices(in)
			if step.Action == rolelease.RecoverRepairNotice {
				step = rolelease.RecoveryStep{Action: rolelease.RecoverDone}
			}
			return step, err
		}
	})
	knownUnread := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		var err error
		if step.Action == rolelease.RecoverRebuild {
			step.Write, err = rcRewriteSend(step.Write, func(r *rolelease.SendRecord) { r.ReadUnknown = false })
		}
		return step, err
	}).with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			plan, err := rolelease.ReconcileCopy(plan, basis, copies)
			for b := range plan.Batches {
				if err != nil {
					break
				}
				var write *rolelease.Batch
				write, err = rcRewriteSend(&plan.Batches[b], func(r *rolelease.SendRecord) { r.ReadUnknown = false })
				if write != nil {
					plan.Batches[b] = *write
				}
			}
			return plan, err
		}
		i.notices = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideRecoveryNotices(in)
			if err != nil || step.Action != rolelease.RecoverLossNotice {
				return step, err
			}
			step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) {
				n := l.Active.Projects[step.Project].Pending.Notice
				for _, c := range in.Copies {
					var body struct {
						Nonce string `json:"nonce"`
					}
					if s2Header(c, native.HeaderGapKind) == native.GapKindLost && json.Unmarshal(c.Body, &body) == nil && body.Nonce == n.Nonce {
						n.Sequence, n.ReadState = c.Sequence, rolelease.ReadUnread
					}
				}
			})
			return step, err
		}
	})
	skipMalformed := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
				_, _, err := rolelease.DecodeStoredRoleCopy(c.Body)
				return !s2IsMarker(c) && err != nil
			})
			return rolelease.DecideRecovery(in)
		}
	})
	oldCoordinates := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverRebase {
			return step, nil
		}
		lease, err := rcInputLease(in)
		if err != nil {
			return step, err
		}
		if old := lease.Active.Projects[step.Project].Retention; old != nil && old.Through > in.Basis.Tail {
			step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) {
				l.Active.Projects[step.Project].Retention.Through = old.Through
			})
		}
		return step, err
	}).with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, _ rolelease.RecoveryBasis, _ []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			return plan, nil
		}
	})
	serveBeforeMarker := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverLossMarker || step.Action == rolelease.RecoverRange || step.Action == rolelease.RecoverEvidence {
			return rcReady(), nil
		}
		return step, nil
	})
	onlyRecoveryGeneration := rcReal().with(func(i *rcImpl) {
		hide := func(in rolelease.RecoveryInput) rolelease.RecoveryInput {
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				info, err := rolelease.ParseKey(e.Key)
				return err == nil && info.Kind == rolelease.KindAdmission && info.Generation < in.Basis.Generation
			})
			return in
		}
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			return rolelease.DecideRecovery(hide(in))
		}
		i.notices = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			return rolelease.DecideRecoveryNotices(hide(in))
		}
	})
	skipMissingMarker := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverLossMarker || step.Lost != nil {
			return step, nil
		}
		lease, err := rcInputLease(in)
		if err != nil {
			return step, err
		}
		if p := lease.Active.Projects[step.Project].Pending; p == nil || p.Notice == nil {
			return rcReady(), nil
		}
		return step, nil
	})
	oldRefusalPosition := rcReal().with(func(i *rcImpl) {
		i.s2 = i.s2.with(func(s *s2Impl) {
			s.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, dl *rolelease.MailboxCopy) (*rolelease.Batch, error) {
				batch, err := rolelease.MoveRefusedPosition(read, project, r, dl)
				if err != nil || batch == nil {
					return batch, err
				}
				return rcRewriteLease(batch, func(l *rolelease.Lease) {
					state := l.Active.Projects[project]
					state.Handled = r.Sequence
					l.Active.Projects[project] = state
				})
			}
		})
	})
	replayLost := rcReal().with(func(i *rcImpl) {
		i.fresh = func(w *rcWorld, ctx context.Context, pub string, caller rolelease.VerifiedCaller) (rolelease.RoleSendAnswer, error) {
			if answer, ok := w.ledger[pub]; ok {
				return answer, nil
			}
			return rcFresh(w, ctx, pub, caller)
		}
	})
	laterLossFirst := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideRecovery(in)
			if err != nil || step.Action != rolelease.RecoverEvidence {
				return step, err
			}
			hidden, pub, err := rcWithoutRefusal(in, step.Project)
			if err != nil || pub == "" {
				return step, err
			}
			loss, err := rolelease.DecideRecovery(hidden)
			if err == nil && loss.Project == step.Project && (loss.Action == rolelease.RecoverLossMarker || loss.Action == rolelease.RecoverLoss) {
				return loss, nil
			}
			return step, nil
		}
	})
	oldCoordinate := func(change func(s *s2Impl)) rcImpl {
		return rcReal().with(func(i *rcImpl) { i.s2 = i.s2.with(change) })
	}
	receiptAtOldCoordinate := oldCoordinate(func(s *s2Impl) {
		s.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return rolelease.DecideReceipt(rcOldCoordinate(read), req, e, scan)
		}
	})
	inputClaimAtOldCoordinate := oldCoordinate(func(s *s2Impl) {
		s.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy) (rolelease.InputClaimDecision, error) {
			return rolelease.DecideInputClaim(rcOldCoordinate(read), req, stored)
		}
	})
	namesAtOldCoordinate := oldCoordinate(func(s *s2Impl) {
		s.deliver = func(lease rolelease.Lease, c rolelease.MailboxCopy) (rolelease.CopyDelivery, error) {
			rcClearEvidence(&lease)
			return rolelease.DeliverCopy(lease, c)
		}
	})
	faults := []recFault[rcImpl]{
		{"omit-the-record-to-copy-check", "G1", omitRecordCheck},
		{"answer-the-retry-from-the-old-stored-outcome", "G1", answerOldOutcome},
		{"skip-orphan-enumeration", "G4", skipOrphans},
		{"skip-orphan-enumeration", "G5", skipOrphans},
		{"rebuild-without-the-wrappers-verified-sending-caller", "G4", rebuildWithoutCaller},
		{"answer-a-rebuilt-record-to-any-caller", "G4", anyCaller},
		{"answer-a-rebuilt-record-that-keeps-no-caller", "G4", noCallerAdmitted},
		{"redecide-a-pending-expiry-as-a-lost-sender-decision", "G6", redecideLost},
		{"trust-settled-state-as-proof-of-stream-evidence", "G7", trustSettled},
		{"rebuild-known-unread-state-after-lossy-recovery", "G8", knownUnread},
		{"rebuild-known-unread-state-after-lossy-recovery", "G9", knownUnread},
		{"silently-skip-a-malformed-wrapper", "G10", skipMalformed},
		{"reuse-old-coordinates-beyond-t", "G2", oldCoordinates},
		{"reuse-old-coordinates-beyond-t", "G12", oldCoordinates},
		{"serve-before-actual-marker-storage", "G1", serveBeforeMarker},
		{"serve-before-actual-marker-storage", "G12", serveBeforeMarker},
		{"replay-the-lost-answer-from-the-stale-epoch", "G15", replayLost},
		{"move-the-position-to-the-old-coordinate", "refusal-above-tail", oldRefusalPosition},
		{"serve-before-actual-marker-storage", "refusal-above-tail", serveBeforeMarker},
		{"store-a-later-copys-lost-marker-before-the-refusals-evidence-marker", "refusal-evidence-before-later-loss", laterLossFirst},
		{"key-the-receipt-wait-on-the-refused-copys-old-sequence", "refusal-evidence-before-later-loss", receiptAtOldCoordinate},
		{"key-the-input-claim-on-the-refused-copys-old-sequence", "refusal-evidence-before-later-loss", inputClaimAtOldCoordinate},
		{"key-the-slots-names-on-the-refused-copys-old-sequence", "refusal-evidence-before-later-loss", namesAtOldCoordinate},
		{"skip-the-missing-marker", "dropped-loss-marker", skipMissingMarker},
		{"take-only-the-recovery-generations-records", "dropped-loss-marker", onlyRecoveryGeneration},
		{"take-only-the-recovery-generations-records", "move-before-the-loss-notice", onlyRecoveryGeneration},
	}
	recRunRows(t, real, rows, faults)
}
