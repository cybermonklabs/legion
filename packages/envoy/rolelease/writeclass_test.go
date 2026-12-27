package rolelease_test

import (
	"bytes"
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

type classImpl struct {
	describe func(rolelease.Write) rolelease.Write
}

type classRecorder struct {
	describe func(rolelease.Write) rolelease.Write
	got      []rolelease.Write
}

func (r *classRecorder) batch(b *rolelease.Batch) *rolelease.Batch {
	if b == nil {
		return nil
	}
	described, ok := r.describe(*b).(rolelease.Batch)
	if !ok {
		return b
	}
	r.got = append(r.got, described)
	return &described
}

func (r *classRecorder) value(b rolelease.Batch) rolelease.Batch { return *r.batch(&b) }

func (r *classRecorder) publish(p rolelease.Publish) rolelease.Publish {
	described, ok := r.describe(p).(rolelease.Publish)
	if !ok {
		return p
	}
	r.got = append(r.got, described)
	return described
}

func (r *classRecorder) of(kind rolelease.WriteKind) []rolelease.Write {
	var out []rolelease.Write
	for _, w := range r.got {
		if _, kinds := w.Describe(); slices.Contains(kinds, kind) {
			out = append(out, w)
		}
	}
	return out
}

func classNeed(what string, b *rolelease.Batch, err error) error {
	if err == nil && b == nil {
		err = errors.New("no write")
	}
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func classS2(rec *classRecorder) s2Impl {
	return s2Real().with(func(s *s2Impl) {
		s.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := rolelease.DecideReceipt(read, req, e, scan)
			d.Write = rec.batch(d.Write)
			return d, err
		}
		s.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := rolelease.DecideRefusal(read, req, e, scan)
			d.Write = rec.batch(d.Write)
			return d, err
		}
		s.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := rolelease.DecideExpiry(read, c, record, scan, now)
			d.Write = rec.batch(d.Write)
			return d, err
		}
		s.marker = func(role, project string, n rolelease.PendingNotice) (rolelease.Publish, error) {
			p, err := rolelease.GapMarker(role, project, n)
			if err != nil {
				return p, err
			}
			return rec.publish(p), nil
		}
		s.notice = func(slot rolelease.PendingSlot, subject string, headers native.Headers, body []byte) (rolelease.Publish, error) {
			p, err := rolelease.SenderNotice(slot, subject, headers, body)
			if err != nil {
				return p, err
			}
			return rec.publish(p), nil
		}
		s.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			b, err := rolelease.ClearPendingNotice(read, project, n, p, decided)
			return rec.batch(b), err
		}
		s.settle = func(w *s2World, key string, read rolelease.Entry, lease rolelease.Lease) (rolelease.SendRecord, rolelease.Batch, error) {
			r, b, err := rolelease.SettleSendRecord(key, read, lease, w.settledCopy(key, read))
			if err != nil {
				return r, b, err
			}
			return r, rec.value(b), nil
		}
		s.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
			d, err := rolelease.DecideInputClaim(read, req, stored, record)
			d.Write = rec.batch(d.Write)
			return d, err
		}
		s.ownerClear = func(read rolelease.LeaseRead, owner rolelease.InputOwner, e rolelease.AttemptEvidence) (rolelease.OwnerClearDecision, error) {
			d, err := rolelease.DecideOwnerClear(read, owner, e)
			d.Write = rec.batch(d.Write)
			return d, err
		}
		s.deadLetter = func(_ *s2World, in rolelease.DeadLetterInput, last uint64) (rolelease.Publish, error) {
			p, err := rolelease.RefusalDeadLetter(in, last)
			if err != nil {
				return p, err
			}
			return rec.publish(p), nil
		}
		s.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			b, err := rolelease.MoveRefusedPosition(read, project, r, p, decided)
			return rec.batch(b), err
		}
		s.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			b, err := rolelease.ClearRefusal(read, project, r, p, decided)
			return rec.batch(b), err
		}
		s.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, records rolelease.Listing, now time.Time) (rolelease.RetentionDecision, error) {
			d, err := rolelease.DecideRetention(read, project, copies, records, now)
			d.Write = rec.batch(d.Write)
			return d, err
		}
	})
}

func classClaims(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	w.put(s2Lease(true))
	pair := w.lease().Active.Pair
	cut, err := rolelease.DecideAdapterCut(w.read(), rolelease.CutRequest{Pair: pair, Side: rolelease.SideRoleService, To: rolelease.SideListener, Barrier: rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: 1}})
	if err := classNeed("the adapter cut", cut.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(cut.Write)); err != nil {
		return err
	}
	gate, err := rolelease.DecideLegacyBoundary(w.read(), rolelease.BoundaryRequest{ID: s3Hex(0x51), Step: rolelease.BoundaryCloseGate})
	if err := classNeed("the boundary's gate", gate.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(gate.Write)); err != nil {
		return err
	}
	w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
	handBack, err := rolelease.DecideRelease(ctx, w.read(), rolelease.ReleaseRequest{Session: s2Holder, Pair: &pair, NamesLaneTopic: true}, w.presence, noSuspendRecord(w.read()))
	if err := classNeed("the hand-back mark", handBack.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(handBack.Write)); err != nil {
		return err
	}
	synctest.Sleep(rolelease.LiveWindow)
	reap, err := rolelease.DecideReap(ctx, w.read(), w.presence, leasetest.NoMark(s2Holder), noSuspendRecord(w.read()), time.Now())
	if err := classNeed("the reap", reap.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(reap.Write)); err != nil {
		return err
	}
	w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
	claim, err := rolelease.DecideClaim(ctx, w.read(), lifeClaimRequest(s2Holder, s2Proc, rolelease.ClaimSoft), w.presence, rolelease.MarkEvidence{}, noSuspendRecord(w.read()), rolelease.ProjectUnread, time.Now(), false)
	if err := classNeed("the claim", claim.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(claim.Write)); err != nil {
		return err
	}
	pair = w.lease().Active.Pair
	release, err := rolelease.DecideRelease(ctx, w.read(), rolelease.ReleaseRequest{Session: s2Holder, ClientInstanceID: s2Proc, Pair: &pair, NamesLaneTopic: true}, w.presence, noSuspendRecord(w.read()))
	if err := classNeed("the release", release.Write, err); err != nil {
		return err
	}
	return w.apply(ctx, rec.batch(release.Write))
}

func classSend(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	w.put(s2Lease(true))
	send := s3Send("pub-1")
	send.CreatedAt = time.Now().UTC()
	key := s3Key(1)
	w.byPub[send.PublicationID] = key
	record, admit, err := rolelease.AdmitSend(send, s3NewIn(w.leases, key, send), s3Selected())
	if err != nil {
		return err
	}
	if err := w.apply(ctx, new(rec.value(admit))); err != nil {
		return err
	}
	copied, err := rolelease.SendCopy(record, s3MailboxStream, 0)
	if err != nil {
		return err
	}
	published, err := w.mailbox.Publish(ctx, rec.publish(copied))
	if err != nil {
		return err
	}
	stored, err := w.mailbox.Get(ctx, published.Sequence)
	if err != nil {
		return err
	}
	copy, err := rolelease.VerifyRoleCopy(record, published, stored)
	if err != nil {
		return err
	}
	index, err := rolelease.IndexWrite(key, record, copy)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, new(rec.value(index))); err != nil {
		return err
	}
	_, read, err := w.record(key)
	if err != nil {
		return err
	}
	landed, _ := w.leases.Peek(index.Ops[0].Key)
	_, mark, err := rolelease.MarkStored(key, read, copy, landed, s3Hex(0x7001))
	if err != nil {
		return err
	}
	if err := w.apply(ctx, new(rec.value(mark))); err != nil {
		return err
	}
	_, answerRead, err := w.record(key)
	if err != nil {
		return err
	}
	reply, err := rolelease.AnswerSendRetry(key, answerRead, s3Retry(), time.Now())
	if err != nil || reply.Step != rolelease.RetryPersistAnswer || reply.Write == nil {
		return fmt.Errorf("the stored SEND's first answer has step %s: %v", reply.Step, err)
	}
	if err := w.apply(ctx, rec.batch(reply.Write)); err != nil {
		return err
	}
	_, answerRead, err = w.record(key)
	if err != nil {
		return err
	}
	replied, err := rolelease.AnswerSendRetry(key, answerRead, s3Retry(), time.Now())
	if err != nil || replied.Step != rolelease.RetryAnswer || replied.Answer.Outcome != rolelease.OutcomeStored {
		return fmt.Errorf("the anchored SEND's reply is %+v: %v", replied, err)
	}
	marked, read, err := w.record(key)
	if err != nil {
		return err
	}
	wake, err := rolelease.RoleWake(marked, s3WakeSubject, nil)
	if err != nil {
		return err
	}
	if _, err := w.notes.Publish(ctx, rec.publish(wake)); err != nil {
		return err
	}
	_, cleared, err := rolelease.ClearWake(key, read)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, new(rec.value(cleared))); err != nil {
		return err
	}
	if err := w.receive(ctx, s2Msg{key: key, pub: send.PublicationID, project: recProject, seq: copy.Sequence, copy: stored}); err != nil {
		return err
	}
	synctest.Sleep(rolelease.AnswerWindow)
	_, read, err = w.record(key)
	if err != nil {
		return err
	}
	indexEntry, _ := w.leases.Peek(index.Ops[0].Key)
	purge, err := rolelease.PurgeSendRecord(key, read, &indexEntry, nil, w.read(), time.Now())
	if err != nil {
		return err
	}
	return w.apply(ctx, new(rec.value(purge)))
}

func classInput(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	w.put(s2Lease(true))
	m, err := w.send(ctx, recProject, "")
	if err != nil {
		return err
	}
	claim, err := w.claimInput(ctx, w.inputReq(m, "attempt-1"))
	if err != nil {
		return err
	}
	if claim.Owner == nil {
		return fmt.Errorf("the input claim answers %q with no owner", claim.Outcome)
	}
	_, err = w.clearOwner(ctx, *claim.Owner, rolelease.AttemptsJoined)
	return err
}

func classRefusal(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	w.put(s2Lease(true))
	m, err := w.send(ctx, recProject, "")
	if err != nil {
		return err
	}
	if _, err := w.refuse(ctx, w.req(m), false); err != nil {
		return err
	}
	_, err = w.drain(ctx, recProject)
	return err
}

func classExpiry(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	lease := s2Lease(true)
	delete(lease.Active.Projects, s2Bravo)
	w.put(lease)
	var sent []s2Msg
	for range 2 {
		m, err := w.send(ctx, s2Bravo, "")
		if err != nil {
			return err
		}
		sent = append(sent, m)
	}
	synctest.Sleep(rolelease.ExpiryWindow)
	for _, m := range sent {
		if _, err := w.expireCopy(ctx, m.copy); err != nil {
			return err
		}
	}
	synctest.Sleep(rolelease.EvidenceWindow + time.Second)
	if _, err := w.send(ctx, recProject, ""); err != nil {
		return err
	}
	if err := w.compact(ctx, s2Bravo); err != nil {
		return err
	}
	record, _, err := w.record(sent[0].key)
	if err != nil {
		return err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return err
	}
	lost, err := rolelease.GapMarker(recRole, s2Bravo, rolelease.PendingNotice{PublicationID: record.PublicationID, Digest: digest.String(), Reason: rolelease.NoticeLost, ReadState: rolelease.ReadUnknown, Nonce: s3Hex(0x61), EvidenceStreamID: s3MailboxStream})
	if err != nil {
		return err
	}
	rec.publish(lost)
	return nil
}

func classControl(ctx context.Context, rec *classRecorder) error {
	w := newCtlWorld(ctlWith(realCtl(), func(c *s3Ctl) {
		c.admit = func(key string, req rolelease.ControlRequest, route rolelease.LegacyRoute) (rolelease.ControlRecord, rolelease.Batch, error) {
			r, b, err := rolelease.AdmitControl(key, req, route)
			if err != nil {
				return r, b, err
			}
			return r, rec.value(b), nil
		}
		c.dispatch = func(key string, read rolelease.Entry, at time.Time) (rolelease.ControlRecord, rolelease.Batch, error) {
			r, b, err := rolelease.ClaimControlDispatch(key, read, at)
			if err != nil {
				return r, b, err
			}
			return r, rec.value(b), nil
		}
		c.start = func(s rolelease.ControlStart) (rolelease.Batch, error) {
			b, err := rolelease.DecideControlStart(s)
			if err != nil {
				return b, err
			}
			return rec.value(b), nil
		}
		c.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
			d, err := rolelease.DecideControlResult(in)
			d.Batch = rec.batch(d.Batch)
			return d, err
		}
		c.end = func(in rolelease.ControlEndInput) (rolelease.ControlEndDecision, error) {
			d, err := rolelease.DecideControlEnd(in)
			d.Batch = rec.batch(d.Batch)
			return d, err
		}
		c.moveApply = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
			b, err := rolelease.ApplyMoveControl(key, read, a)
			return rec.batch(b), err
		}
	}))
	if err := w.running(ctx, 1, "conn-1"); err != nil {
		return err
	}
	if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
		return err
	}
	if err := s3Check(w.admit(ctx, 2), w.dispatchClaim(ctx, 2), w.running(ctx, 3, "conn-3"), ctlRecordUncertain(w, ctx, 3)); err != nil {
		return err
	}
	if err := w.close(ctx, 2, recActivation); err != nil {
		return err
	}
	_, closed, err := w.control(2)
	if err != nil {
		return err
	}
	_, superseding, err := rolelease.AdmitSupersedingControl(ctlKey(2), closed, ctlRequest(2), legacyRoute(w.leases, s3Gen))
	if err != nil {
		return err
	}
	if err := w.apply(ctx, rec.value(superseding)); err != nil {
		return err
	}
	if err := w.end(ctx, ctlOpKey(s3ID(3)), ctlWinner(3, "conn-3")); err != nil {
		return err
	}
	head, revision, err := w.head()
	if err != nil {
		return err
	}
	closing, err := rolelease.PrepareControlHead(head, recActivation)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeControlHead(ctlHeadKey(), closing)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMovePrepare}, rolelease.UpdateOp(ctlHeadKey(), value, revision))); err != nil {
		return err
	}
	head, revision, err = w.head()
	if err != nil {
		return err
	}
	w.ended[ctlOpKey(s3ID(3))] = true
	listing, err := w.leases.List(ctx, ctlHeadKey(), ctlHeadKey()+".*")
	if err != nil {
		return err
	}
	drained, err := ctlReset(rolelease.DecideDrain(s3Gen, recRole, recActivation, revision, ctlAnswer(listing), w.ended, rolelease.DrainState{}))
	if err != nil {
		return err
	}
	drain, err := rolelease.DrainDelete(s3Gen, recRole, recActivation, drained)
	if err != nil {
		return err
	}
	return w.apply(ctx, rec.value(drain))
}

func classActivation(ctx context.Context, rec *classRecorder) error {
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	mailbox := leasetest.NewMailbox("ENVOY_MAILBOXES", recOtherStream, nil)
	candidate := func() rolelease.ImportCandidate { return stageCandidate(storedNow()) }
	stage := func(id string, mover rolelease.Mover) error {
		if err := lifePrepare(ctx, b, id, mover, rec.batch); err != nil {
			return err
		}
		lease, err := lifeQuiesce(ctx, b, id, rec.batch)
		if err != nil {
			return err
		}
		_, _, _, err = stageImportNoting(ctx, b, mailbox, lease, id, candidate(), rec.batch)
		return err
	}
	if err := stage(recActivation, rolelease.MoverOperator); err != nil {
		return err
	}
	if err := lifeAbort(ctx, b, recActivation, rec.batch); err != nil {
		return err
	}
	if err := lifePrepare(ctx, b, actID(2), rolelease.MoverFirstUse, rec.batch); err != nil {
		return err
	}
	lease, err := lifeQuiesce(ctx, b, actID(2), rec.batch)
	if err != nil {
		return err
	}
	for disposed := false; !disposed; {
		if lease, err = rolelease.ReadRoleRecord(ctx, b, s3Gen, recRole); err != nil {
			return err
		}
		stages, err := lifeStages(ctx, b, mailbox.Stored()...)
		if err != nil {
			return err
		}
		d, err := rolelease.DecideDisposal(lease, actID(2), stages)
		if err != nil {
			return err
		}
		for _, c := range d.Copies {
			if err := mailbox.Delete(c.Sequence); err != nil {
				return err
			}
		}
		if err := lifeApply(ctx, b, rec.batch(d.Write)); err != nil {
			return err
		}
		disposed = len(d.Copies) == 0 && d.Write == nil
	}
	if _, _, _, err := stageImportNoting(ctx, b, mailbox, lease, actID(2), candidate(), rec.batch); err != nil {
		return err
	}
	if err := lifeCommit(ctx, b, actID(2), rolelease.MoverFirstUse, actClaimHolder(s3Gen), rec.batch, mailbox.Stored()...); err != nil {
		return err
	}
	for range 10 {
		if lease, err = rolelease.ReadRoleRecord(ctx, b, s3Gen, recRole); err != nil {
			return err
		}
		stages, err := lifeStages(ctx, b, mailbox.Stored()...)
		if err != nil {
			return err
		}
		stages.Fence = stageFence(actID(2))
		done, err := rolelease.DecideImportCompletion(lease, actID(2), stages, time.Now())
		if err != nil || done.Done {
			return err
		}
		if err := lifeApply(ctx, b, rec.batch(done.Write)); err != nil {
			return err
		}
	}
	return errors.New("the import's completion made no end in 10 steps")
}

func classGuard(ctx context.Context, rec *classRecorder) error {
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	key, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeStamp(rolelease.MovingStamp(s3Gen, "30", testStreams))
	if err != nil {
		return err
	}
	b.Put(rolelease.StampKey, value)
	entry, _ := b.Peek(rolelease.StampKey)
	basis := rolelease.RecoveryBasis{Generation: s3Gen, RecoveryID: rolelease.BootstrapRecoveryID, LeaseStreamID: leaseStream, StreamID: s3MailboxStream, Lossy: true, Start: storedNow()}
	pin, err := rolelease.PinRecovery(basis, rolelease.KeyRead{Entry: entry, Found: true})
	if err != nil {
		return err
	}
	keys, err := b.List(ctx)
	if err != nil {
		return err
	}
	step, err := rolelease.DecideRecovery(rolelease.RecoveryInput{
		Basis: basis,
		Role:  recRole, Pin: pin, Lease: rolelease.LeaseRead{Key: key, Absent: true}, Keys: keys, Mailbox: rolelease.StreamPosition{StreamID: s3MailboxStream}, Read: true, Activation: actID(3), Now: storedNow(),
		Fence: rolelease.FenceLog{Read: true, Role: recRole, Subject: classFenceSubject, StreamID: recStream},
	})
	if err := classNeed("the guard of a role with no lease", step.Write, err); err != nil {
		return err
	}
	return lifeApply(ctx, b, rec.batch(step.Write))
}

func classForward(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	start, err := rolelease.StartForward(s3Gen, time.Now().UTC(), nil)
	if err := classNeed("the forward start", start, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(start)); err != nil {
		return err
	}
	entry, _ := w.leases.Peek(rolelease.ForwardKey(s3Gen))
	forward, err := rolelease.ReadForward(rolelease.ForwardKey(s3Gen), entry)
	if err != nil {
		return err
	}
	_, creation, err := rolelease.AdmitLegacyAction(s3Key(91), s3Legacy("pub-91", rolelease.ActionForward), legacyRoute(w.leases, s3Gen), &forward)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, new(rec.value(creation))); err != nil {
		return err
	}
	action, _ := w.leases.Peek(s3Key(91))
	entry, _ = w.leases.Peek(rolelease.ForwardKey(s3Gen))
	if forward, err = rolelease.ReadForward(rolelease.ForwardKey(s3Gen), entry); err != nil {
		return err
	}
	settled, err := s3SettleOwn(s3Key(91), action, rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 50, StoredAt: time.Now().UTC()}, rolelease.ActionSettlement{Forward: &forward})
	if err := classNeed("the forward action's terminal batch", settled, err); err != nil {
		return err
	}
	return w.apply(ctx, rec.batch(settled))
}

func classGeneration(ctx context.Context, rec *classRecorder) error {
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	value, err := rolelease.EncodeLease(s2Lease(true))
	if err != nil {
		return err
	}
	b.Put(lifeLeaseKey(), value)
	completeKey, err := rolelease.CompleteKey(s3Gen)
	if err != nil {
		return err
	}
	completeValue, err := rolelease.EncodeComplete(rolelease.Complete{Generation: s3Gen, From: s3Gen - 1, StreamID: leaseStream, MailboxStreamID: s3MailboxStream})
	if err != nil {
		return err
	}
	b.Put(completeKey, completeValue)
	obj := leasetest.NewGenerationObject()
	advanced(obj, s3Gen+1)
	read, err := obj.Read(ctx)
	if err != nil {
		return err
	}
	stamp, err := stampRead(ctx, b)
	if err != nil {
		return err
	}
	put, err := rolelease.MoveStampPut(read, testStreams, stamp)
	if err != nil {
		return err
	}
	ack, err := applyMoveBatch(ctx, b, rec.value(put))
	if err != nil {
		return err
	}
	listing, err := b.List(ctx)
	if err != nil {
		return err
	}
	copy, err := rolelease.MoveRaise(ctx, obj, read, ack, listing)
	if err != nil {
		return err
	}
	entry, _ := b.Peek(rolelease.StampKey)
	moving, err := rolelease.MoveStampMoving(copy, testStreams, put, rolelease.KeyRead{Entry: entry, Found: true})
	if err != nil {
		return err
	}
	movingAck, err := applyMoveBatch(ctx, b, rec.value(moving))
	if err != nil {
		return err
	}
	if listing, err = b.List(ctx); err != nil {
		return err
	}
	plan, err := rcMoveCopy(copy, movingAck, listing, time.Now())
	if err != nil {
		return err
	}
	for _, batch := range plan.Batches {
		if _, err := applyMoveBatch(ctx, b, rec.value(batch)); err != nil {
			return err
		}
	}
	entry, _ = b.Peek(rolelease.StampKey)
	pin, err := rolelease.PinRecovery(rolelease.RecoveryBasis{Generation: copy.Body.Generation, LeaseStreamID: leaseStream, StreamID: s3MailboxStream}, rolelease.KeyRead{Entry: entry, Found: true})
	if err != nil {
		return err
	}
	if listing, err = b.List(ctx, rolelease.MoveFilters(copy.Body.Generation)...); err != nil {
		return err
	}
	complete, err := rolelease.MoveComplete(copy, pin, listing)
	if err := classNeed("the move's complete", complete, err); err != nil {
		return err
	}
	applied, err := b.Apply(ctx, *rec.batch(complete))
	if err != nil {
		return err
	}
	if pin, err = pin.Advance(*complete, applied); err != nil {
		return err
	}
	if listing, err = b.List(ctx, rolelease.MoveFilters(copy.Body.Generation)...); err != nil {
		return err
	}
	serving, stamp2, err := rolelease.MoveServingStamp(copy, pin, listing, actID(40))
	if err != nil {
		return err
	}
	if _, err := applyMoveBatch(ctx, b, rec.value(serving)); err != nil {
		return err
	}
	_, err = rolelease.MoveServe(ctx, obj, copy, stamp2)
	return err
}

func classStartWorld(bucketStamp *rolelease.Stamp) (*leasetest.Bucket, *leasetest.GenerationObject, error) {
	journal := leasetest.NewJournal()
	b := leasetest.NewBucket(rolelease.LeaseBucket, journal)
	if bucketStamp != nil {
		value, err := rolelease.EncodeStamp(*bucketStamp)
		if err != nil {
			return nil, nil, err
		}
		b.Put(rolelease.StampKey, value)
	}
	obj := leasetest.NewGenerationObject()
	stamp, from := rolelease.ServingStamp(s3Gen, "40", leaseNonce, testStreams).String(), uint64(s3Gen-1)
	_, err := obj.Create(rolelease.GenerationBody{Generation: s3Gen, RecoveryID: "lease-bucket:none:0", State: rolelease.GenerationServing, From: &from, Stamp: &stamp})
	return b, obj, err
}

func classStart(ctx context.Context, rec *classRecorder) error {
	b, obj, err := classStartWorld(&rolelease.Stamp{State: rolelease.GenerationServing, Generation: s3Gen - 1, Token: "33", Nonce: actID(4), Streams: testStreams})
	if err != nil {
		return err
	}
	r := newReplica(b, obj, realMove.with(func(s *moveSteps) {
		s.start = func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error) {
			d, err := rolelease.DecideStart(reads, anchor)
			if d.Probe != nil {
				d.Probe = new(rec.value(*d.Probe))
			}
			return d, err
		}
	}))
	d, err := r.start(ctx)
	if err == nil && d.Answer != rolelease.StartMove {
		err = fmt.Errorf("the start over a bucket of another stamp answers %+v, want the move after its raise", d)
	}
	return err
}

func classMarkers(ctx context.Context, rec *classRecorder) error {
	created := time.Now().UTC().Add(-time.Hour)
	for _, bucket := range []string{rolelease.LeaseBucket, rolelease.SuccessionBucket} {
		b := leasetest.NewBucket(bucket, nil)
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindMarkerCheckpoint, Bucket: bucket, Generation: s3Gen})
		if bucket == rolelease.SuccessionBucket {
			key, err = rolelease.SuccessionMarkersKey, nil
		}
		if err != nil {
			return err
		}
		stream := rolelease.MarkerCheckpointStream{StreamID: s3MailboxStream, StreamCreated: created, FirstSequence: 1, LastSequence: 10}
		for range 2 {
			entry, found := b.Peek(key)
			_, batch, err := rolelease.BeginMarkerCheckpoint(key, rolelease.KeyRead{Entry: entry, Found: found}, s3Gen, stream)
			if err != nil {
				return fmt.Errorf("begin markers checkpoint: %w", err)
			}
			if _, err := b.Apply(ctx, rec.value(batch)); err != nil {
				return err
			}
		}
		b = leasetest.NewBucket(bucket, nil)
		for _, frontier := range []uint64{1, 7} {
			entry, found := b.Peek(key)
			batch, err := rolelease.AdvanceMarkerCheckpoint(key, rolelease.KeyRead{Entry: entry, Found: found}, rolelease.MarkerCollectionCheckpoint{Bucket: bucket, Generation: s3Gen, StreamID: s3MailboxStream, StreamCreated: created, Frontier: frontier})
			if err := classNeed("the markers checkpoint", batch, err); err != nil {
				return err
			}
			if _, err := b.Apply(ctx, rec.value(*batch)); err != nil {
				return err
			}
		}
	}
	return nil
}

func classSweep(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	w.put(s2Lease(true))
	for _, sequence := range []uint64{5, 9} {
		batch, err := rolelease.RaiseSweepWatermark(w.read(), rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: sequence})
		if err := classNeed("the sweep watermark's raise", batch, err); err != nil {
			return err
		}
		if err := w.apply(ctx, rec.batch(batch)); err != nil {
			return err
		}
	}
	return nil
}

const classFenceSubject = "notifications.envoy.kept.fence.INFRA.reviewer"

func classFenceRead(ctx context.Context, m *leasetest.Mailbox) (rolelease.FenceRead, error) {
	copies, err := m.Copies(ctx, classFenceSubject, 0, 1000)
	if err != nil || len(copies) == 0 {
		return rolelease.FenceRead{Subject: classFenceSubject}, err
	}
	last := copies[len(copies)-1]
	turn, err := rolelease.DecodeRoleTurn(last.Body)
	if err != nil {
		return rolelease.FenceRead{}, err
	}
	return rolelease.FenceRead{Subject: classFenceSubject, Sequence: last.Sequence, Message: &turn, StoredAt: last.StoredAt}, nil
}

func classMove(activationID string) *rolelease.Lease {
	return &rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: &rolelease.Activating{ActivationID: activationID, Phase: rolelease.PhasePrepared}}
}

func classUnleased() rolelease.LeaseRead {
	key, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		panic(err)
	}
	return rolelease.LeaseRead{Key: key, Absent: true}
}

var errTurnNotAdmitted = errors.New("the turn decision admits no write at the sequence read")

func classTurnWrite(ctx context.Context, m *leasetest.Mailbox, rec *classRecorder, turn rolelease.RoleTurn) (rolelease.Published, error) {
	read, err := classFenceRead(ctx, m)
	if err != nil {
		return rolelease.Published{}, err
	}
	expect := read.Sequence
	if turn.Kind != rolelease.TurnRelease {
		d := rolelease.DecideTurn(read, classUnleased(), time.Now())
		if turn.Kind == rolelease.TurnFence {
			d = rolelease.DecideFence(read, classMove(turn.ActivationID), turn.ActivationID, rolelease.FenceMove)
		}
		if !d.Admit {
			return rolelease.Published{}, errTurnNotAdmitted
		}
		expect = d.ExpectLastSequence
	}
	p, err := rolelease.RoleTurnWrite(classFenceSubject, turn, expect)
	if err != nil {
		return rolelease.Published{}, err
	}
	return m.Publish(ctx, rec.publish(p))
}

func classTurns(ctx context.Context, rec *classRecorder) error {
	m := leasetest.NewMailbox("ENVOY_NOTIFICATIONS", s2NotesStream, nil)
	taken, err := classTurnWrite(ctx, m, rec, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 2 * time.Second})
	if err != nil {
		return err
	}
	if _, err := classTurnWrite(ctx, m, rec, rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a", Releases: taken.Sequence}); err != nil {
		return err
	}
	if _, err := classTurnWrite(ctx, m, rec, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: recActivation}); err != nil {
		return err
	}
	mark, err := classMark(m, recActivation)
	if err != nil {
		return err
	}
	_, err = m.Publish(ctx, rec.publish(*mark.Write))
	return err
}

func classMark(m *leasetest.Mailbox, activationID string) (rolelease.MarkDecision, error) {
	log := rolelease.FenceLog{Read: true, Role: recRole, Subject: classFenceSubject, StreamID: s2NotesStream}
	for _, c := range m.Stored() {
		if c.Subject != classFenceSubject {
			continue
		}
		turn, err := rolelease.DecodeRoleTurn(c.Body)
		if err != nil {
			return rolelease.MarkDecision{}, err
		}
		log.Messages = append(log.Messages, rolelease.StoredTurn{RoleTurn: turn, Sequence: c.Sequence, StoredAt: c.StoredAt})
	}
	lease := vacantActive(s3Gen)
	lease.PendingImport = &rolelease.ImportDescriptor{ActivationID: activationID}
	key, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		return rolelease.MarkDecision{}, err
	}
	return rolelease.DecideCommitMark(log, rolelease.RoleRecord{Key: key, State: rolelease.RecordActive, Lease: rolelease.Lease{Generation: s3Gen, Role: recRole, Active: lease}}, activationID)
}

func classRefusedMark(ctx context.Context) error {
	keep := &classRecorder{describe: func(w rolelease.Write) rolelease.Write { return w }}
	m := leasetest.NewMailbox("ENVOY_NOTIFICATIONS", s2NotesStream, nil)
	fence := rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: recActivation}
	if _, err := classTurnWrite(ctx, m, keep, fence); err != nil {
		return err
	}
	waiting, err := classMark(m, recActivation)
	if err != nil {
		return err
	}
	m.SetMaxBytes(m.StoredBytes() + 1)
	if _, err := m.Publish(ctx, *waiting.Write); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("a mark at a full store answers %v", err)
	}
	m.SetMaxBytes(0)
	if _, err := m.Publish(ctx, *waiting.Write); err != nil {
		return fmt.Errorf("the mark written again at its own fence: %w", err)
	}
	if found, err := classMark(m, recActivation); err != nil || found.Stored == nil || found.Write != nil {
		return fmt.Errorf("the decision after the mark landed is %+v, %v; want the stored mark", found, err)
	}

	m = leasetest.NewMailbox("ENVOY_NOTIFICATIONS", s2NotesStream, nil)
	if _, err := classTurnWrite(ctx, m, keep, fence); err != nil {
		return err
	}
	if waiting, err = classMark(m, recActivation); err != nil {
		return err
	}
	if _, err := classTurnWrite(ctx, m, keep, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 2 * time.Second}); err != nil {
		return err
	}
	if _, err := m.Publish(ctx, *waiting.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
		return fmt.Errorf("a mark that waited past a later turn answers %v, want it refused", err)
	}
	if late, err := classMark(m, recActivation); !errors.Is(err, rolelease.ErrLeaseLost) {
		return fmt.Errorf("the decision of that mark is %+v, %v; want ErrLeaseLost and no write at the newer sequence", late, err)
	}
	return nil
}

func classFull(b *leasetest.Bucket) { b.SetMaxBytes(b.StoredBytes() + 1) }

func classRefusedStart(ctx context.Context) error {
	b, obj, err := classStartWorld(&rolelease.Stamp{State: rolelease.GenerationServing, Generation: s3Gen - 1, Token: "33", Nonce: actID(4), Streams: testStreams})
	if err != nil {
		return err
	}
	r := newReplica(b, obj, realMove)
	classFull(b)
	if _, err := r.attempt(ctx); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("an attempt whose probe put meets a full store answers %v, want the attempt ended by the refusal", err)
	}
	b.SetMaxBytes(0)
	raise, err := r.attempt(ctx)
	if err != nil || raise.Answer != rolelease.StartRaise {
		return fmt.Errorf("the next attempt answers %+v, %v; want it to read again, put probe and raise", raise, err)
	}
	superseded := obj.Rollback(raise.Copy.Body)
	if err := rolelease.RaiseStart(ctx, obj, raise); !errors.Is(err, rolelease.ErrObjectConflict) {
		return fmt.Errorf("a raise from a superseded copy answers %v, want its precondition failed", err)
	}
	again, err := r.attempt(ctx)
	if err != nil || again.Answer != rolelease.StartRaise || again.Copy.Token != superseded.Token {
		return fmt.Errorf("the attempt after the refused raise answers %+v, %v; want a raise from the copy read again, token %q", again, err, superseded.Token)
	}
	return nil
}

func classRefusedMove(ctx context.Context) error {
	b, obj, err := classStartWorld(nil)
	if err != nil {
		return err
	}
	advanced(obj, s3Gen+1)
	first := newHelper(b, obj, realMove)
	if err := first.begin(ctx); err != nil {
		return err
	}
	before, _ := b.Peek(rolelease.StampKey)
	classFull(b)
	if err := first.markMoving(ctx); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("the moving stamp at a full store answers %v", err)
	}
	if after, _ := b.Peek(rolelease.StampKey); after.Revision != before.Revision {
		return errors.New("the refused moving stamp changed stamp")
	}
	b.SetMaxBytes(0)
	second := newHelper(b, obj, realMove)
	for _, step := range []func(context.Context) error{second.begin, second.markMoving, second.copyNow, second.complete} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	classFull(b)
	if _, err := second.servingStamp(ctx, actID(41)); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("the serving stamp at a full store answers %v", err)
	}
	b.SetMaxBytes(0)
	third := newHelper(b, obj, realMove)
	if err := third.run(ctx, actID(42)); err != nil {
		return err
	}
	served, err := obj.Read(ctx)
	if err != nil || served.Body.Stamp == nil || !strings.Contains(*served.Body.Stamp, ":"+actID(42)+":") {
		return fmt.Errorf("after a refused serving stamp the move's next attempt leaves the object %+v, %v; want it serving with that attempt's own nonce %s", served.Body, err, actID(42))
	}
	return nil
}

func classRefusedForward(ctx context.Context) error {
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	refused, err := rolelease.StartForward(s3Gen, time.Now().UTC(), nil)
	if err := classNeed("the forward start", refused, err); err != nil {
		return err
	}
	classFull(b)
	if _, err := b.Apply(ctx, *refused); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("the forward start at a full store answers %v", err)
	}
	b.SetMaxBytes(0)
	if _, ok := b.Peek(rolelease.ForwardKey(s3Gen)); ok {
		return errors.New("the refused forward start stored its record")
	}
	next, err := rolelease.StartForward(s3Gen, time.Now().UTC(), nil)
	if err := classNeed("the next serving attempt's forward start", next, err); err != nil {
		return err
	}
	_, err = b.Apply(ctx, *next)
	return err
}

func classRefusedProgress(ctx context.Context) error {
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	key := rolelease.MarkersKey(s3Gen)
	checkpoint := rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.LeaseBucket, Generation: s3Gen, StreamID: s3MailboxStream, StreamCreated: time.Now().UTC()}
	advance := func(frontier uint64) error {
		entry, found := b.Peek(key)
		checkpoint.Frontier = frontier
		batch, err := rolelease.AdvanceMarkerCheckpoint(key, rolelease.KeyRead{Entry: entry, Found: found}, checkpoint)
		if err := classNeed("the markers checkpoint", batch, err); err != nil {
			return err
		}
		_, err = b.Apply(ctx, *batch)
		return err
	}
	if err := advance(3); err != nil {
		return err
	}
	classFull(b)
	before, found := b.Peek(key)
	stream := rolelease.MarkerCheckpointStream{StreamID: checkpoint.StreamID, StreamCreated: checkpoint.StreamCreated, FirstSequence: 1, LastSequence: b.LastSequence()}
	_, begin, err := rolelease.BeginMarkerCheckpoint(key, rolelease.KeyRead{Entry: before, Found: found}, s3Gen, stream)
	if err != nil {
		return err
	}
	if applied, err := b.Apply(ctx, begin); !errors.Is(err, rolelease.ErrStoreFull) || len(applied.Revisions) != 0 {
		return fmt.Errorf("a checkpoint begin at a full store answers %+v, %v", applied, err)
	}
	if after, found := b.Peek(key); !found || after.Revision != before.Revision || !bytes.Equal(after.Value, before.Value) {
		return fmt.Errorf("the refused begin changed the checkpoint to %+v", after)
	}
	if err := advance(9); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("a checkpoint advance at a full store answers %v", err)
	}
	b.SetMaxBytes(0)
	if entry, _ := b.Peek(key); !bytes.Contains(entry.Value, []byte(`"frontier":3`)) {
		return fmt.Errorf("the refused advance left %s, want the earlier frontier 3", entry.Value)
	}
	if err := advance(9); err != nil {
		return fmt.Errorf("the next pass's advance: %w", err)
	}
	entry, _ := b.Peek(key)
	read := rolelease.KeyRead{Entry: entry, Found: true}
	checkpoint.Frontier = 9
	if batch, err := rolelease.AdvanceMarkerCheckpoint(key, read, checkpoint); batch != nil || err != nil {
		return fmt.Errorf("a pass that reads its own frontier writes %v, %v; want nothing", batch, err)
	}
	checkpoint.Frontier = 4
	if batch, err := rolelease.AdvanceMarkerCheckpoint(key, read, checkpoint); err == nil {
		return fmt.Errorf("a pass lowers the frontier from 9 to 4 by %+v", batch)
	}
	restarted := checkpoint
	restarted.StreamID, restarted.Frontier = s3LaneStream, 1
	if batch, err := rolelease.AdvanceMarkerCheckpoint(key, read, restarted); err != nil || batch == nil || batch.Ops[0].Op != rolelease.OpUpdate || batch.Ops[0].Revision != entry.Revision {
		return fmt.Errorf("a pass over a new stream history writes %+v, %v; want its frontier 1 at the revision read", batch, err)
	}
	unreadable := rolelease.KeyRead{Entry: rolelease.Entry{Key: key, Value: []byte(`{"frontier":0}`), Revision: entry.Revision}, Found: true}
	if batch, err := rolelease.AdvanceMarkerCheckpoint(key, unreadable, restarted); !errors.Is(err, rolelease.ErrMalformed) {
		return fmt.Errorf("a pass over a malformed checkpoint writes %+v, %v; want a refusal", batch, err)
	}

	w := newS2World(s2Real())
	w.put(s2Lease(true))
	raise := func(sequence uint64) error {
		batch, err := rolelease.RaiseSweepWatermark(w.read(), rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: sequence})
		if err := classNeed("the sweep watermark's raise", batch, err); err != nil {
			return err
		}
		return w.apply(ctx, batch)
	}
	if err := raise(5); err != nil {
		return err
	}
	classFull(w.leases)
	if err := raise(9); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("a watermark raise at a full store answers %v", err)
	}
	w.leases.SetMaxBytes(0)
	if got := w.lease().Active.SweepWatermarkFor(s3MailboxStream); got != 5 {
		return fmt.Errorf("the refused raise left the watermark at %d, want the earlier 5", got)
	}
	if err := raise(9); err != nil {
		return fmt.Errorf("the next pass's raise: %w", err)
	}
	for _, sequence := range []uint64{9, 4} {
		if batch, err := rolelease.RaiseSweepWatermark(w.read(), rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: sequence}); batch != nil || err != nil {
			return fmt.Errorf("a raise to %d over the watermark 9 writes %v, %v; want nothing", sequence, batch, err)
		}
	}
	restart, err := rolelease.RaiseSweepWatermark(w.read(), rolelease.StreamPosition{StreamID: s3LaneStream, Sequence: 2})
	if err := classNeed("the raise under a new stream identity", restart, err); err != nil {
		return err
	}
	if err := w.apply(ctx, restart); err != nil {
		return err
	}
	if a := w.lease().Active; a.SweepWatermarkFor(s3LaneStream) != 2 || a.SweepWatermarkFor(s3MailboxStream) != 0 {
		return fmt.Errorf("the raise under a new stream identity leaves %+v, want 2 of that identity", a.SweepWatermark)
	}
	vacant := newS2World(s2Real())
	if batch, err := rolelease.RaiseSweepWatermark(vacant.read(), rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: 1}); err == nil {
		return fmt.Errorf("a raise over no lease writes %+v", batch)
	}

	s := newSuccWorld()
	s.principal(succPrincipal, "ses_c", "ses_b")
	if err := s.link("ses_c", "ses_b", s.t0); err != nil {
		return err
	}
	pass := func(hour float64) (rolelease.SuccessionSweep, error) {
		read, err := s.read(succReal, s.at(hour))
		if err != nil {
			return rolelease.SuccessionSweep{}, err
		}
		return rolelease.SweepSuccession(read)
	}
	sweep, err := pass(200)
	if err != nil || len(sweep.Deletes) != 1 {
		return fmt.Errorf("the pass at hour 200 deletes %d links, %v; want the ended link deleted", len(sweep.Deletes), err)
	}
	classFull(s.links)
	if _, err := s.links.Apply(ctx, sweep.Deletes[0]); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("a link delete at a full store answers %v", err)
	}
	advanceCheckpoint, ok, err := rolelease.DecideSuccessionCheckpoint(rolelease.Entry{}, false, rolelease.SuccessionPass{SourceReads: []time.Time{s.at(200)}, CompletedAt: s.at(200), Complete: true})
	if err != nil || !ok {
		return fmt.Errorf("the checkpoint decision writes %t, %v", ok, err)
	}
	if _, err := s.links.Apply(ctx, advanceCheckpoint); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("a checkpoint advance at a full store answers %v", err)
	}
	s.links.SetMaxBytes(0)
	if entry, ok := s.links.Peek(rolelease.SuccessionLinkKey("ses_c", "ses_b")); !ok || entry.Deleted {
		return errors.New("the refused delete removed the link")
	}
	if _, found, _ := s.checkpointEntry(); found {
		return errors.New("the refused checkpoint advance stored a checkpoint")
	}
	if sweep, err = pass(201); err != nil || len(sweep.Deletes) != 1 {
		return fmt.Errorf("the next pass deletes %d links, %v; want the link deleted again", len(sweep.Deletes), err)
	}
	_, err = s.links.Apply(ctx, sweep.Deletes[0])
	return err
}

func classRefusedTurns(ctx context.Context) error {
	keep := &classRecorder{describe: func(w rolelease.Write) rolelease.Write { return w }}
	m := leasetest.NewMailbox("ENVOY_NOTIFICATIONS", s2NotesStream, nil)
	turnA := rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 2 * time.Second}
	turnB := rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-b", Duration: 2 * time.Second}
	read, err := classFenceRead(ctx, m)
	if err != nil {
		return err
	}
	lateA, err := rolelease.RoleTurnWrite(classFenceSubject, turnA, rolelease.DecideTurn(read, classUnleased(), time.Now()).ExpectLastSequence)
	if err != nil {
		return err
	}
	if _, err := classTurnWrite(ctx, m, keep, turnB); err != nil {
		return err
	}
	if _, err := m.Publish(ctx, lateA); !errors.Is(err, rolelease.ErrConditionFailed) {
		return fmt.Errorf("a turn written at a sequence that another turn passed answers %v, want it refused", err)
	}
	if _, err := classTurnWrite(ctx, m, keep, turnA); !errors.Is(err, errTurnNotAdmitted) {
		return fmt.Errorf("a new read of F(R) during B's live turn admits A's turn: %v", err)
	}
	synctest.Sleep(turnB.Duration)
	takenA, err := classTurnWrite(ctx, m, keep, turnA)
	if err != nil {
		return fmt.Errorf("A's turn after B's ended: %w", err)
	}

	m.SetMaxBytes(m.StoredBytes() + 1)
	if _, err := classTurnWrite(ctx, m, keep, rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a", Releases: takenA.Sequence}); !errors.Is(err, rolelease.ErrStoreFull) {
		return fmt.Errorf("a release at a full store answers %v", err)
	}
	m.SetMaxBytes(0)
	if _, err := classTurnWrite(ctx, m, keep, turnB); !errors.Is(err, errTurnNotAdmitted) {
		return fmt.Errorf("B's turn after A's refused release, before A's turn ends: %v", err)
	}
	synctest.Sleep(turnA.Duration)
	if _, err := classTurnWrite(ctx, m, keep, turnB); err != nil {
		return fmt.Errorf("B's turn once A's turn ended at its stated end: %w", err)
	}

	read, err = classFenceRead(ctx, m)
	if err != nil {
		return err
	}
	fence := rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: recActivation}
	lateFence, err := rolelease.RoleTurnWrite(classFenceSubject, fence, rolelease.DecideFence(read, classMove(recActivation), recActivation, rolelease.FenceMove).ExpectLastSequence)
	if err != nil {
		return err
	}
	synctest.Sleep(turnB.Duration)
	if _, err := classTurnWrite(ctx, m, keep, turnA); err != nil {
		return err
	}
	if _, err := m.Publish(ctx, lateFence); !errors.Is(err, rolelease.ErrConditionFailed) {
		return fmt.Errorf("a fence written at a sequence that a turn passed answers %v, want it refused", err)
	}
	if _, err := classTurnWrite(ctx, m, keep, fence); err != nil {
		return fmt.Errorf("the move's fence read again over A's live turn: %w", err)
	}
	return nil
}

func classSuccession(_ context.Context, rec *classRecorder) error {
	w := newSuccWorld()
	w.principal(succPrincipal, "ses_c", "ses_b")
	link, err := rolelease.DecideSuccessionLink("ses_c", "ses_b", w.principalOf, w.t0)
	if err != nil {
		return err
	}
	if _, err := w.links.Apply(context.Background(), rec.value(link)); err != nil {
		return err
	}
	if _, err := w.mail("ses_b", recProject, w.at(10)); err != nil {
		return err
	}
	for _, hour := range []float64{20, 200} {
		read, err := w.read(succReal, w.at(hour))
		if err != nil {
			return err
		}
		sweep, err := rolelease.SweepSuccession(read)
		if err != nil {
			return err
		}
		for _, batch := range slices.Concat(sweep.WriteBacks, sweep.Deletes) {
			if _, err := w.links.Apply(context.Background(), rec.value(batch)); err != nil {
				return err
			}
		}
	}
	entry, found, err := w.checkpointEntry()
	if err != nil {
		return err
	}
	checkpoint, ok, err := rolelease.DecideSuccessionCheckpoint(entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(200)}, CompletedAt: w.at(200), Complete: true})
	if err == nil && !ok {
		err = errors.New("the checkpoint decision writes nothing")
	}
	if err != nil {
		return err
	}
	_, err = w.links.Apply(context.Background(), rec.value(checkpoint))
	return err
}

type classRow struct {
	kind    rolelease.WriteKind
	want    rolelease.Class
	flows   []func(context.Context, *classRecorder) error
	refused func(context.Context) error
}

func classKept(ctx context.Context, rec *classRecorder) error {
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	apply := func(b *leasetest.Bucket, batch rolelease.Batch) error {
		_, err := b.Apply(ctx, rec.value(batch))
		return err
	}
	for _, state := range []rolelease.CopyState{rolelease.CopyUnread, rolelease.CopyPending, rolelease.CopyTold} {
		listing, err := b.List(ctx, rolelease.RoleFilters(3, recRole)...)
		if err != nil {
			return err
		}
		records, err := rolelease.ReadCopyRecords(3, recRole, listing)
		if err != nil {
			return err
		}
		op, kind, err := rolelease.CopyRecordWrite(records, copyRecord(state))
		if err != nil {
			return err
		}
		if err := apply(b, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{kind}, op)); err != nil {
			return err
		}
	}
	if err := apply(b, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteCopyRecordDelete}, rolelease.DeleteOp(copyRecordKey, b.LastSequence()))); err != nil {
		return err
	}
	for _, step := range []struct {
		kind  rolelease.WriteKind
		lease rolelease.Lease
	}{
		{rolelease.WriteUndecided, undecidedAt(everyMemberLease(), 88, false)},
		{rolelease.WriteOwedLinkClear, func() rolelease.Lease {
			lease := everyMemberLease()
			lease.Active.OwedLinks = nil
			return lease
		}()},
	} {
		value, err := rolelease.EncodeLease(step.lease)
		if err != nil {
			return err
		}
		if err := apply(b, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{step.kind}, rolelease.PutOp(leaseKey, value))); err != nil {
			return err
		}
	}
	s := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
	leaving := suspendedRole(recSession, recRole, 3)
	leaving.Leaving = true
	for _, step := range []struct {
		kind rolelease.WriteKind
		role rolelease.SuspendedRole
	}{{rolelease.WriteSuspendRecord, suspendedRole(recSession, recRole, 3)}, {rolelease.WriteSuspendLeaving, leaving}} {
		value, err := rolelease.EncodeSuspendRecord(suspendKey, suspendRecord(rolelease.SuspendComplete, suspendForm(5, step.role), nil))
		if err != nil {
			return err
		}
		if err := apply(s, rolelease.NewBatch(rolelease.SuccessionBucket, []rolelease.WriteKind{step.kind}, rolelease.PutOp(suspendKey, value))); err != nil {
			return err
		}
	}
	return apply(s, rolelease.NewBatch(rolelease.SuccessionBucket, []rolelease.WriteKind{rolelease.WriteSuspendDelete}, rolelease.DeleteOp(suspendKey, s.LastSequence())))
}

func classRefusedKept(ctx context.Context) error {
	for bucket, key := range map[string]string{rolelease.LeaseBucket: copyRecordKey, rolelease.SuccessionBucket: suspendKey} {
		b := leasetest.NewBucket(bucket, nil)
		revision := b.Put(key, []byte("held"))
		classFull(b)
		remove := rolelease.NewBatch(bucket, []rolelease.WriteKind{rolelease.WriteCopyRecordDelete}, rolelease.DeleteOp(key, revision))
		if _, err := b.Apply(ctx, remove); !errors.Is(err, rolelease.ErrStoreFull) {
			return fmt.Errorf("the delete of %s at a full store answers %v", key, err)
		}
		b.SetMaxBytes(0)
		if entry, ok := b.Peek(key); !ok || entry.Deleted || entry.Revision != revision {
			return fmt.Errorf("the refused delete left %+v", entry)
		}
		if _, err := b.Apply(ctx, remove); err != nil {
			return fmt.Errorf("the next pass's delete of %s: %w", key, err)
		}
	}
	return nil
}

func classOpening(ctx context.Context, rec *classRecorder) error {
	object, stamp, closing := classOpeningReads()
	purge, _, err := rolelease.DecideOpening(object, stamp, closing)
	if err == nil && purge == nil {
		err = errors.New("the start purges nothing")
	}
	if err != nil {
		return err
	}
	described, ok := rec.describe(*purge).(rolelease.Purge)
	if !ok {
		return errors.New("the purge is described as another write")
	}
	rec.got = append(rec.got, described)
	return nil
}

func classOpeningReads() (rolelease.GenerationCopy, rolelease.KeyRead, rolelease.LeaseRead) {
	serving := servingAt(5)
	text := serving.String()
	stamp, _ := rolelease.EncodeStamp(serving)
	closing, _ := rolelease.EncodeRebuiltClosed(rolelease.RebuiltClosed{Generation: 5})
	return rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: 5, RecoveryID: "advance-5", State: rolelease.GenerationServing, Stamp: &text}, Token: "token-2"},
		rolelease.KeyRead{Found: true, Entry: rolelease.Entry{Key: rolelease.StampKey, Value: stamp, Revision: 30}},
		rolelease.LeaseRead{Key: rolelease.RebuiltClosedKey, Found: true, Entry: rolelease.Entry{Key: rolelease.RebuiltClosedKey, Value: closing, Revision: 1}}
}

func classRefusedOpening(ctx context.Context) error {
	object, stamp, closing := classOpeningReads()
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	b.Put(closing.Key, closing.Entry.Value)
	for range 2 {
		purge, ready, err := rolelease.DecideOpening(object, stamp, closing)
		if err != nil || ready || purge == nil {
			return fmt.Errorf("while the key stands the start answers %+v, ready %t, %v", purge, ready, err)
		}
		if err := b.Purge(ctx, *purge); err != nil {
			return err
		}
	}
	return nil
}

func classUnknownMark(ctx context.Context, rec *classRecorder) error {
	write, err := rolelease.RoleTurnWrite(classFenceSubject, rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: 5}, 0)
	if err != nil {
		return err
	}
	rec.publish(write)
	return nil
}

func classRefusedUnknownMark(ctx context.Context) error {
	m := leasetest.NewMailbox("ENVOY_NOTIFICATIONS", recStream, nil)
	mark := rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: 5}
	early, err := rolelease.RoleTurnWrite(classFenceSubject, mark, 0)
	if err != nil {
		return err
	}
	turn, err := rolelease.RoleTurnWrite(classFenceSubject, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: time.Second}, 0)
	if err != nil {
		return err
	}
	stored, err := m.Publish(ctx, turn)
	if err != nil {
		return err
	}
	if _, err := m.Publish(ctx, early); !errors.Is(err, rolelease.ErrConditionFailed) {
		return fmt.Errorf("an unknown mark over a turn that it did not read answers %v", err)
	}
	again, err := rolelease.RoleTurnWrite(classFenceSubject, mark, stored.Sequence)
	if err != nil {
		return err
	}
	if _, err := m.Publish(ctx, again); err != nil {
		return fmt.Errorf("the mark from a new read: %w", err)
	}
	if repeat, err := m.Publish(ctx, again); err != nil || !repeat.Duplicate {
		return fmt.Errorf("a repeated mark answers %+v, %v; want a duplicate", repeat, err)
	}
	return nil
}

var classOutsideKinds = []rolelease.WriteKind{
	rolelease.WriteProbe, rolelease.WriteGenerationStamp, rolelease.WriteGenerationCopy, rolelease.WriteGenerationComplete,
	rolelease.WriteForwardStart, rolelease.WriteMarkerCheckpoint, rolelease.WriteSweepWatermark,
	rolelease.WriteSuccessionCheckpoint, rolelease.WriteSuccessionDelete,
	rolelease.WriteRoleTurn, rolelease.WriteTurnRelease, rolelease.WriteMoveFence, rolelease.WriteCommitMark,
	rolelease.WriteUnknownMark, rolelease.WriteCopyRecordDelete, rolelease.WriteSuspendDelete, rolelease.WriteOldPathOpening,
}

func classRows() []classRow {
	o, s := rolelease.Ordinary, rolelease.Settling
	claims, send, input, refusal := classClaims, classSend, classInput, classRefusal
	expiry, control, activation := classExpiry, classControl, classActivation
	forward, generation, succession := classForward, classGeneration, classSuccession
	start, markers, sweep, turns := classStart, classMarkers, classSweep, classTurns
	type flow = func(context.Context, *classRecorder) error
	one := func(kind rolelease.WriteKind, want rolelease.Class, flows ...flow) classRow {
		return classRow{kind: kind, want: want, flows: flows}
	}
	outside := func(kind rolelease.WriteKind, refused func(context.Context) error, flows ...flow) classRow {
		return classRow{kind: kind, flows: flows, refused: refused}
	}
	return []classRow{
		one(rolelease.WriteClaim, o, claims),
		one(rolelease.WriteRelease, o, claims),
		one(rolelease.WriteReceipt, o, send),
		one(rolelease.WriteInputClaim, o, input),
		one(rolelease.WriteOwnerClear, o, input),
		one(rolelease.WriteHandBackMark, o, claims),
		one(rolelease.WriteReap, o, claims),
		one(rolelease.WriteAdapterCut, o, claims),
		one(rolelease.WriteRefusalInstall, o, refusal),
		one(rolelease.WriteNewAdmission, o, send, control, forward),
		one(rolelease.WriteSupersedingAdmission, o, control),
		one(rolelease.WriteForwardCreation, o, forward),
		one(rolelease.WriteControlStart, o, control),
		one(rolelease.WriteMovePrepare, o, activation),
		one(rolelease.WriteMoveImport, o, activation),
		one(rolelease.WriteMoveCommit, o, activation),
		one(rolelease.WriteSendCopy, s, send),
		one(rolelease.WriteIndexKey, s, send),
		one(rolelease.WriteAdmissionTransition, s, send, control),
		one(rolelease.WriteControlClose, s, control),
		one(rolelease.WriteControlResult, s, control),
		one(rolelease.WriteControlEnd, s, control),
		one(rolelease.WriteMoveAbort, s, activation),
		one(rolelease.WriteDrainDelete, s, control),
		one(rolelease.WriteRefusalMove, s, refusal),
		one(rolelease.WriteRefusalClear, s, refusal),
		one(rolelease.WriteLeaseGrowth, s, expiry),
		one(rolelease.WriteFloor, s, expiry),
		one(rolelease.WritePendingSlot, s, expiry),
		one(rolelease.WriteDescriptor, s, expiry),
		one(rolelease.WriteForwardTransition, s, forward),
		one(rolelease.WriteExpiryMarker, s, expiry),
		one(rolelease.WriteLossMarker, s, expiry),
		one(rolelease.WriteSenderNotice, s, expiry, refusal),
		one(rolelease.WriteRoleWake, s, send),
		one(rolelease.WriteDeadLetter, s, refusal),
		one(rolelease.WriteSuccessionLink, o, succession),
		one(rolelease.WriteSuccessionEnd, s, succession),
		one(rolelease.WriteLegacyBoundary, o, claims),
		one(rolelease.WriteAdmissionPurge, s, send),
		one(rolelease.WriteMoveQuiesce, o, activation),
		one(rolelease.WriteRecoveryGuard, s, classGuard),
		one(rolelease.WriteStageDisposal, s, activation),
		one(rolelease.WriteImportCompletion, s, activation),
		one(rolelease.WriteUndecided, s, classKept),
		one(rolelease.WriteUnreadCopy, o, classKept),
		one(rolelease.WriteCopyRecord, s, classKept),
		one(rolelease.WriteSuspendRecord, o, classKept),
		one(rolelease.WriteSuspendLeaving, o, classKept),
		one(rolelease.WriteOwedLinkClear, s, classKept),
		outside(rolelease.WriteCopyRecordDelete, classRefusedKept, classKept),
		outside(rolelease.WriteSuspendDelete, classRefusedKept, classKept),
		outside(rolelease.WriteOldPathOpening, classRefusedOpening, classOpening),
		outside(rolelease.WriteUnknownMark, classRefusedUnknownMark, classUnknownMark),
		outside(rolelease.WriteProbe, classRefusedStart, start),
		outside(rolelease.WriteGenerationStamp, classRefusedMove, generation),
		outside(rolelease.WriteGenerationCopy, classRefusedMove, generation),
		outside(rolelease.WriteGenerationComplete, classRefusedMove, generation),
		outside(rolelease.WriteForwardStart, classRefusedForward, forward),
		outside(rolelease.WriteMarkerCheckpoint, classRefusedProgress, markers),
		outside(rolelease.WriteSweepWatermark, classRefusedProgress, sweep),
		outside(rolelease.WriteSuccessionCheckpoint, classRefusedProgress, succession),
		outside(rolelease.WriteSuccessionDelete, classRefusedProgress, succession),
		outside(rolelease.WriteRoleTurn, classRefusedTurns, turns),
		outside(rolelease.WriteTurnRelease, classRefusedTurns, turns),
		outside(rolelease.WriteMoveFence, classRefusedTurns, turns),
		outside(rolelease.WriteCommitMark, classRefusedMark, turns),
	}
}

func classRun(impl classImpl, flows []func(context.Context, *classRecorder) error) (*classRecorder, error) {
	rec := &classRecorder{describe: impl.describe}
	for _, flow := range flows {
		if err := flow(context.Background(), rec); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

func classCheck(impl classImpl, row classRow) error {
	rec, err := classRun(impl, row.flows)
	if err != nil {
		return err
	}
	writes := rec.of(row.kind)
	if len(writes) == 0 {
		return fmt.Errorf("no decision returned a %s write", row.kind)
	}
	var errs []error
	for _, w := range writes {
		if class, kinds := w.Describe(); class != row.want {
			errs = append(errs, fmt.Errorf("a %s write of kinds %v states %q, want %q", row.kind, kinds, class, row.want))
		}
	}
	if row.want == "" {
		if slices.Contains(rolelease.WriteKinds(), row.kind) {
			errs = append(errs, fmt.Errorf("the registry of write kinds holds %s, a write outside it", row.kind))
		}
		if err := row.refused(context.Background()); err != nil {
			errs = append(errs, fmt.Errorf("a refused %s write: %w", row.kind, err))
		}
	}
	return errors.Join(errs...)
}

func classStopAt(impl classImpl) error {
	rec := &classRecorder{describe: impl.describe}
	send := s3Send("pub-1")
	send.CreatedAt = time.Date(2026, 12, 24, 17, 33, 1, 762298000, time.UTC)
	record, _, err := rolelease.AdmitSend(send, s3NewAt(s3Key(1), send), s3Selected())
	if err != nil {
		return err
	}
	copied, err := rolelease.SendCopy(record, s3MailboxStream, 0)
	if err != nil {
		return err
	}
	p := rec.publish(copied)
	if want := time.Date(2026, 12, 27, 17, 33, 1, 762298000, time.UTC); !p.StopAt.Equal(want) {
		return fmt.Errorf("the copy of a record created at %s is described with stop time %s, want %s", send.CreatedAt, p.StopAt, want)
	}
	return nil
}

func classAs(class rolelease.Class, kinds ...rolelease.WriteKind) classImpl {
	return classImpl{describe: func(w rolelease.Write) rolelease.Write {
		_, held := w.Describe()
		if !slices.ContainsFunc(held, func(k rolelease.WriteKind) bool { return slices.Contains(kinds, k) }) {
			return w
		}
		switch v := w.(type) {
		case rolelease.Batch:
			v.Class = class
			return v
		case rolelease.Publish:
			v.Class = class
			return v
		case rolelease.Purge:
			v.Class = class
			return v
		}
		return w
	}}
}

func classStop(change func(time.Time) time.Time) classImpl {
	return classImpl{describe: func(w rolelease.Write) rolelease.Write {
		if p, ok := w.(rolelease.Publish); ok && p.Kind == rolelease.WriteSendCopy {
			p.StopAt = change(p.StopAt)
			return p
		}
		return w
	}}
}

func TestEachBatchDescriptionCarriesItsWriteClass(t *testing.T) {
	table := classRows()
	for _, kind := range rolelease.WriteKinds() {
		if !slices.ContainsFunc(table, func(r classRow) bool { return r.kind == kind }) {
			t.Errorf("write kind %q of the registry has no row", kind)
		}
	}
	var rows []recRow[classImpl]
	for _, row := range table {
		rows = append(rows, recRow[classImpl]{string(row.kind), func(impl classImpl) error { return classCheck(impl, row) }})
	}
	rows = append(rows, recRow[classImpl]{"send-copy-stop-time", classStopAt})
	o, s := rolelease.Ordinary, rolelease.Settling
	var faults []recFault[classImpl]
	plant := func(name string, variant classImpl, kinds ...rolelease.WriteKind) {
		for _, kind := range kinds {
			faults = append(faults, recFault[classImpl]{name, string(kind), variant})
		}
	}
	plant("mark-a-settling-write-ordinary", classAs(o, rolelease.WriteLossMarker, rolelease.WriteDeadLetter), rolelease.WriteLossMarker, rolelease.WriteDeadLetter)
	plant("describe-the-abort-a-result-key-delete-an-end-report-or-the-drain-delete-as-ordinary", classAs(o, rolelease.WriteMoveAbort, rolelease.WriteControlResult, rolelease.WriteControlEnd, rolelease.WriteDrainDelete),
		rolelease.WriteMoveAbort, rolelease.WriteControlResult, rolelease.WriteControlEnd, rolelease.WriteDrainDelete)
	plant("describe-a-control-close-a-control-transition-or-a-refusal-step-as-ordinary", classAs(o, rolelease.WriteControlClose, rolelease.WriteAdmissionTransition, rolelease.WriteRefusalMove, rolelease.WriteRefusalClear),
		rolelease.WriteControlClose, rolelease.WriteAdmissionTransition, rolelease.WriteRefusalMove, rolelease.WriteRefusalClear)
	plant("describe-an-answered-write-as-settling", classAs(s, rolelease.WriteInputClaim, rolelease.WriteOwnerClear, rolelease.WriteHandBackMark, rolelease.WriteReap, rolelease.WriteAdapterCut, rolelease.WriteRefusalInstall),
		rolelease.WriteInputClaim, rolelease.WriteOwnerClear, rolelease.WriteHandBackMark, rolelease.WriteReap, rolelease.WriteAdapterCut, rolelease.WriteRefusalInstall)
	plant("describe-the-superseding-admission-as-settling", classAs(s, rolelease.WriteSupersedingAdmission), rolelease.WriteSupersedingAdmission)
	plant("state-settling-for-a-mixed-batch", classAs(s, rolelease.WriteForwardCreation, rolelease.WriteControlStart), rolelease.WriteForwardCreation, rolelease.WriteControlStart)
	plant("refuse-the-end-of-a-debt-at-a-full-store", classAs(o, rolelease.WriteCopyRecord, rolelease.WriteOwedLinkClear), rolelease.WriteCopyRecord, rolelease.WriteOwedLinkClear)
	plant("refuse-an-undecided-mark-at-a-full-store", classAs(o, rolelease.WriteUndecided), rolelease.WriteUndecided)
	plant("hold-a-record-until-the-store-has-room", classAs(s, rolelease.WriteUnreadCopy, rolelease.WriteSuspendRecord, rolelease.WriteSuspendLeaving),
		rolelease.WriteUnreadCopy, rolelease.WriteSuspendRecord, rolelease.WriteSuspendLeaving)
	plant("give-a-write-outside-the-registry-a-class", classAs(s, classOutsideKinds...), classOutsideKinds...)
	faults = append(faults,
		recFault[classImpl]{"leave-stop-at-off-a-send-copy", "send-copy-stop-time", classStop(func(time.Time) time.Time { return time.Time{} })},
		recFault[classImpl]{"stop-a-send-copy-at-another-time", "send-copy-stop-time", classStop(func(at time.Time) time.Time { return at.Add(time.Hour) })},
	)
	recRunRows(t, classImpl{describe: func(w rolelease.Write) rolelease.Write { return w }}, rows, faults)
}
