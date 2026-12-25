package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
		s.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record *rolelease.SendRecord, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := rolelease.DecideExpiry(read, c, record, now)
			d.Write = rec.batch(d.Write)
			return d, err
		}
		s.marker = func(role, project string, n rolelease.PendingNotice, digest native.PublicationDigest) (rolelease.Publish, error) {
			p, err := rolelease.GapMarker(role, project, n, digest)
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
		s.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress) (*rolelease.Batch, error) {
			b, err := rolelease.ClearPendingNotice(read, project, n, p)
			return rec.batch(b), err
		}
		s.settle = func(_ *s2World, key string, read rolelease.Entry, lease rolelease.Lease) (rolelease.SendRecord, rolelease.Batch, error) {
			r, b, err := rolelease.SettleSendRecord(key, read, lease)
			if err != nil {
				return r, b, err
			}
			return r, rec.value(b), nil
		}
		s.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy) (rolelease.InputClaimDecision, error) {
			d, err := rolelease.DecideInputClaim(read, req, stored)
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
		s.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, dl *rolelease.MailboxCopy) (*rolelease.Batch, error) {
			b, err := rolelease.MoveRefusedPosition(read, project, r, dl)
			return rec.batch(b), err
		}
		s.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress) (*rolelease.Batch, error) {
			b, err := rolelease.ClearRefusal(read, project, r, p)
			return rec.batch(b), err
		}
		s.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			d, err := rolelease.DecideRetention(read, project, copies, now)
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
	handBack, err := rolelease.DecideRelease(ctx, w.read(), rolelease.ReleaseRequest{Session: s2Holder, Pair: &pair, NamesLaneTopic: true}, w.presence)
	if err := classNeed("the hand-back mark", handBack.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(handBack.Write)); err != nil {
		return err
	}
	synctest.Sleep(rolelease.LiveWindow)
	reap, err := rolelease.DecideReap(ctx, w.read(), w.presence, time.Now())
	if err := classNeed("the reap", reap.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(reap.Write)); err != nil {
		return err
	}
	w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
	claim, err := rolelease.DecideClaim(ctx, w.read(), lifeClaimRequest(s2Holder, s2Proc, rolelease.ClaimSoft), w.presence, time.Now(), false)
	if err := classNeed("the claim", claim.Write, err); err != nil {
		return err
	}
	if err := w.apply(ctx, rec.batch(claim.Write)); err != nil {
		return err
	}
	pair = w.lease().Active.Pair
	release, err := rolelease.DecideRelease(ctx, w.read(), rolelease.ReleaseRequest{Session: s2Holder, ClientInstanceID: s2Proc, Pair: &pair, NamesLaneTopic: true}, w.presence)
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
	record, admit, err := rolelease.AdmitSend(key, send)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, new(rec.value(admit))); err != nil {
		return err
	}
	copied, err := rolelease.SendCopy(record, s3Origin, s3MailboxStream, 0)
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
	copy, err := rolelease.VerifyRoleCopy(record, s3Origin, published, stored)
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
	purge, err := rolelease.PurgeSendRecord(key, read, &indexEntry, w.read(), time.Now())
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
	digest, err := rolelease.RecordDigest(record, s3Origin)
	if err != nil {
		return err
	}
	lost, err := rolelease.GapMarker(recRole, s2Bravo, rolelease.PendingNotice{PublicationID: record.PublicationID, Reason: rolelease.NoticeLost, ReadState: rolelease.ReadUnknown, Nonce: s3Hex(0x61), EvidenceStreamID: s3MailboxStream}, digest)
	if err != nil {
		return err
	}
	rec.publish(lost)
	return nil
}

func classControl(ctx context.Context, rec *classRecorder) error {
	w := newCtlWorld(ctlWith(realCtl(), func(c *s3Ctl) {
		c.admit = func(key string, req rolelease.ControlRequest) (rolelease.ControlRecord, rolelease.Batch, error) {
			r, b, err := rolelease.AdmitControl(key, req)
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
		c.result = func(in rolelease.ControlResultInput) (*rolelease.Batch, error) {
			b, err := rolelease.DecideControlResult(in)
			return rec.batch(b), err
		}
		c.moveApply = func(key string, read rolelease.Entry, d rolelease.MoveDecision) (*rolelease.Batch, error) {
			b, err := rolelease.ApplyMoveControl(key, read, d)
			return rec.batch(b), err
		}
	}))
	if err := w.running(ctx, 1, "conn-1"); err != nil {
		return err
	}
	if err := w.resultOf(ctx, 1, ctlOpKey(s3ID(1)), "conn-1", "released"); err != nil {
		return err
	}
	if err := w.admit(ctx, 2); err != nil {
		return err
	}
	if err := w.dispatchClaim(ctx, 2); err != nil {
		return err
	}
	if err := w.close(ctx, 2, recActivation); err != nil {
		return err
	}
	_, closed, err := w.control(2)
	if err != nil {
		return err
	}
	_, superseding, err := rolelease.AdmitSupersedingControl(s3Key(2), closed, ctlRequest(2))
	if err != nil {
		return err
	}
	if err := w.apply(ctx, rec.value(superseding)); err != nil {
		return err
	}
	if err := w.running(ctx, 3, "conn-3"); err != nil {
		return err
	}
	if err := ctlRecordUncertain(w, ctx, 3); err != nil {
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
	drained, err := rolelease.DecideDrain(s3Gen, recRole, recActivation, revision, rolelease.DrainAnswer{Replies: 1, Listing: listing}, w.ended)
	if err != nil {
		return err
	}
	drain, err := rolelease.DrainDelete(s3Gen, recRole, *head, revision, drained.Remaining)
	if err != nil {
		return err
	}
	return w.apply(ctx, rec.value(drain))
}

func classActivation(ctx context.Context, rec *classRecorder) error {
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	if err := lifePrepare(ctx, b, recActivation, rolelease.MoverOperator, rec.batch); err != nil {
		return err
	}
	if err := lifeAbort(ctx, b, recActivation, rec.batch); err != nil {
		return err
	}
	if err := lifePrepare(ctx, b, actID(2), rolelease.MoverFirstUse, rec.batch); err != nil {
		return err
	}
	if err := lifeCommit(ctx, b, actID(2), rolelease.MoverFirstUse, actHolder(), rec.batch); err != nil {
		return err
	}
	t0 := storedNow()
	imported, err := rolelease.DecideImport(s3Gen, importEvidence(t0), importTarget(t0))
	if err != nil {
		return err
	}
	batch, err := imported.Batch(rolelease.AdmissionKey(s3Gen, recIDHash), importBase())
	if err != nil {
		return err
	}
	return lifeApply(ctx, b, rec.batch(&batch))
}

func classForward(ctx context.Context, rec *classRecorder) error {
	w := newS2World(classS2(rec))
	w.put(s2Lease(true))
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
	_, creation, err := rolelease.AdmitLegacyAction(s3Key(91), s3Legacy("pub-91", rolelease.ActionForward), &forward)
	if err != nil {
		return err
	}
	return w.apply(ctx, new(rec.value(creation)))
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
	completeValue, err := rolelease.EncodeComplete(rolelease.Complete{Generation: s3Gen, From: s3Gen - 1})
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
	put, err := rolelease.MoveStampPut(read, stamp)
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
	moving, err := rolelease.MoveStampMoving(copy, entry.Revision)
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
	plan, err := rolelease.MoveCopy(copy, movingAck, listing, time.Now())
	if err != nil {
		return err
	}
	for _, batch := range plan.Batches {
		if _, err := applyMoveBatch(ctx, b, rec.value(batch)); err != nil {
			return err
		}
	}
	complete, err := rolelease.MoveComplete(copy, rolelease.KeyRead{})
	if err := classNeed("the move's complete", complete, err); err != nil {
		return err
	}
	return lifeApply(ctx, b, rec.batch(complete))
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
	kind  rolelease.WriteKind
	want  rolelease.Class
	flows []func(context.Context, *classRecorder) error
}

func classRows() []classRow {
	o, s := rolelease.Ordinary, rolelease.Settling
	claims, send, input, refusal := classClaims, classSend, classInput, classRefusal
	expiry, control, activation := classExpiry, classControl, classActivation
	forward, generation, succession := classForward, classGeneration, classSuccession
	type flow = func(context.Context, *classRecorder) error
	one := func(kind rolelease.WriteKind, want rolelease.Class, flows ...flow) classRow {
		return classRow{kind: kind, want: want, flows: flows}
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
		one(rolelease.WriteSuccessionDelete, s, succession),
		one(rolelease.WriteSuccessionCheckpoint, s, succession),
		one(rolelease.WriteLegacyBoundary, o, claims),
		one(rolelease.WriteAdmissionPurge, s, send),
		one(rolelease.WriteMoveQuiesce, o, activation),
		one(rolelease.WriteGenerationStamp, o, generation),
		one(rolelease.WriteGenerationCopy, o, generation),
		one(rolelease.WriteGenerationComplete, o, generation),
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
			errs = append(errs, fmt.Errorf("a %s write of kinds %v states %s, want %s", row.kind, kinds, class, row.want))
		}
	}
	return errors.Join(errs...)
}

func classStopAt(impl classImpl) error {
	rec := &classRecorder{describe: impl.describe}
	send := s3Send("pub-1")
	send.CreatedAt = time.Date(2026, 12, 24, 17, 33, 1, 762298000, time.UTC)
	record, _, err := rolelease.AdmitSend(s3Key(1), send)
	if err != nil {
		return err
	}
	copied, err := rolelease.SendCopy(record, s3Origin, s3MailboxStream, 0)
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
	plant("describe-the-abort-a-result-key-delete-or-the-drain-delete-as-ordinary", classAs(o, rolelease.WriteMoveAbort, rolelease.WriteControlResult, rolelease.WriteDrainDelete),
		rolelease.WriteMoveAbort, rolelease.WriteControlResult, rolelease.WriteDrainDelete)
	plant("describe-a-control-close-a-control-transition-or-a-refusal-step-as-ordinary", classAs(o, rolelease.WriteControlClose, rolelease.WriteAdmissionTransition, rolelease.WriteRefusalMove, rolelease.WriteRefusalClear),
		rolelease.WriteControlClose, rolelease.WriteAdmissionTransition, rolelease.WriteRefusalMove, rolelease.WriteRefusalClear)
	plant("describe-an-answered-write-as-settling", classAs(s, rolelease.WriteInputClaim, rolelease.WriteOwnerClear, rolelease.WriteHandBackMark, rolelease.WriteReap, rolelease.WriteAdapterCut, rolelease.WriteRefusalInstall),
		rolelease.WriteInputClaim, rolelease.WriteOwnerClear, rolelease.WriteHandBackMark, rolelease.WriteReap, rolelease.WriteAdapterCut, rolelease.WriteRefusalInstall)
	plant("describe-the-superseding-admission-as-settling", classAs(s, rolelease.WriteSupersedingAdmission), rolelease.WriteSupersedingAdmission)
	plant("state-settling-for-a-mixed-batch", classAs(s, rolelease.WriteForwardCreation, rolelease.WriteControlStart), rolelease.WriteForwardCreation, rolelease.WriteControlStart)
	faults = append(faults,
		recFault[classImpl]{"leave-stop-at-off-a-send-copy", "send-copy-stop-time", classStop(func(time.Time) time.Time { return time.Time{} })},
		recFault[classImpl]{"stop-a-send-copy-at-another-time", "send-copy-stop-time", classStop(func(at time.Time) time.Time { return at.Add(time.Hour) })},
	)
	recRunRows(t, classImpl{describe: func(w rolelease.Write) rolelease.Write { return w }}, rows, faults)
}
