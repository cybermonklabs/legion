package generation_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func (r *rig) publishSend(t *testing.T, publicationID string, storedAt time.Time) (hash string, stored rolelease.Published) {
	t.Helper()
	caller := sendCaller()
	hash = rolelease.SendKeyHash(*caller, publicationID)
	source := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	lease := rolelease.Lease{Generation: 4, Role: role, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 4, Count: 9}, Side: rolelease.SideRoleService,
		Projects: map[string]rolelease.ProjectState{project: {StreamID: streamID}},
	}}
	leaseKey, err := lease.Key()
	must(t, err)
	leaseValue, err := rolelease.EncodeLease(lease)
	must(t, err)
	source.Put(leaseKey, leaseValue)
	roleRecord, err := rolelease.ReadRoleRecord(context.Background(), source, 4, role)
	must(t, err)
	lookup, err := rolelease.LookUpSend(context.Background(), source, roleRecord, rolelease.SendIdentity{
		Sender: rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{
			Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session, Projects: []string{project},
		}},
		PublicationID: publicationID,
		StatedSender:  session,
		At:            now,
	})
	must(t, err)
	record, _, err := rolelease.AdmitSend(rolelease.CanonicalSend{
		PublicationID: publicationID, OriginSubject: "envoy.roles.v1.send.session." + session, StatedSender: session,
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: caller,
		Role: role, Project: project, Envelope: []byte(envelope), CreatedAt: now.Add(-time.Hour),
	}, lookup, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
	must(t, err)
	publication, err := rolelease.SendCopy(record, streamID, 0)
	must(t, err)
	r.mail.NextStoredAt(storedAt)
	stored, err = r.mail.Publish(context.Background(), publication)
	must(t, err)
	return hash, stored
}

func TestAnEmptyRecreatedLeaseBucketRebuildsItsOrphanCopiesBeforeComplete(t *testing.T) {
	r := newRig()
	r.moving(t, 8)
	hash, stored := r.publishSend(t, "orphan-publication", now.Add(-30*time.Minute))
	var completed bool
	r.s.beforeApply = func(batch rolelease.Batch) {
		for _, kind := range batch.Kinds {
			if kind != rolelease.WriteGenerationComplete {
				continue
			}
			completed = true
			lease, err := rolelease.ReadRoleRecord(context.Background(), r.s, 8, role)
			must(t, err)
			if lease.State != rolelease.RecordActive {
				t.Fatal("complete preceded the lease that fences the orphan from legacy fallback")
			}
			rebuilt := r.record(t, 8, hash).Send
			if rebuilt.State != rolelease.SendStored || rebuilt.Copy.Sequence != stored.Sequence || !rebuilt.ReadUnknown || !rebuilt.CreatedAt.Equal(stored.StoredAt) {
				t.Fatalf("complete preceded rebuilding the orphan under its original caller and publication: %+v", rebuilt)
			}
			if _, ok := r.s.Peek(indexKey(t, 8, stored.Sequence)); !ok {
				t.Fatal("complete preceded the orphan's derived index")
			}
		}
	}
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() || !completed || result.Copy.Body.From == nil || *result.Copy.Body.From != 0 {
		t.Fatalf("empty recreation did not rebuild before serving: %+v", result)
	}
	if copies := r.mail.Stored(); len(copies) != 1 || copies[0].PublicationID != "orphan-publication" {
		t.Fatalf("rebuilding duplicated or changed the orphan copy: %+v", copies)
	}
}

const storedNonce = "feedfacefeedfacefeedfacefeedface"

func senderNotice(t *testing.T, send rolelease.SendRecord, subject string, body any) rolelease.Publish {
	t.Helper()
	digest, err := rolelease.RecordDigest(send)
	must(t, err)
	encoded, err := json.Marshal(body)
	must(t, err)
	notice, err := rolelease.SenderNotice(rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
		PublicationID: send.PublicationID, Digest: digest.String(), Nonce: storedNonce,
	}}, subject, nil, encoded)
	must(t, err)
	return notice
}

func sessionLetter(t *testing.T, send rolelease.SendRecord, reason string) any {
	t.Helper()
	return deadLetter(t, send, new(now.Add(-time.Hour)), rolenotice.Drop{Reason: rolenotice.Reason(reason)})
}

func deadLetter(t *testing.T, send rolelease.SendRecord, kept *time.Time, drop rolenotice.Drop) any {
	t.Helper()
	letter, err := rolenotice.ServiceDeadLetter(rolenotice.Notice{
		Role: send.Role, Copy: contracts.Envelope{EventID: "e-1", SourceSession: session}, Key: "dk-1",
		Naming: &contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "a summary"},
		KeptAt: kept, DroppedAt: now, Drop: drop, OriginalCopy: &contracts.EnvelopeOriginalCopy{StreamID: send.Copy.StreamID, Sequence: int64(send.Copy.Sequence)},
	}, rolelease.NoticeMsgID(send.PublicationID, storedNonce))
	must(t, err)
	return letter
}

func TestRecoveryKeepsTheDecisionThatAStoredSenderNoticeNames(t *testing.T) {
	sessionSubject := contracts.KeptSessionSubjectPrefix + project + "." + session
	for kind, row := range map[string]struct {
		subject string
		change  func(*rolelease.SendRecord)
		body    func(t *testing.T, send rolelease.SendRecord, reason string) any
	}{
		"session": {sessionSubject, func(*rolelease.SendRecord) {}, sessionLetter},
		"session with an unknown kept time": {sessionSubject, func(*rolelease.SendRecord) {}, func(t *testing.T, send rolelease.SendRecord, reason string) any {
			if reason != string(rolelease.NoticeLost) {
				return sessionLetter(t, send, reason)
			}
			return deadLetter(t, send, nil, rolenotice.Drop{Reason: rolenotice.Lost, ReadState: new("unknown")})
		}},
		"operator for a stated session": {sessionSubject, func(send *rolelease.SendRecord) {
			send.SenderKind, send.Caller = rolelease.CallerOperator, &rolelease.SendingCaller{Kind: rolelease.CallerOperator, Identity: "operator-1"}
			send.Source.SourceSession = session
		}, sessionLetter},
		"daemon": {bus.KeptDaemonSubject(project, "reviewer"), func(send *rolelease.SendRecord) {
			send.SenderKind, send.Caller = rolelease.CallerDaemon, &rolelease.SendingCaller{Kind: rolelease.CallerDaemon, Identity: "legion-daemon"}
			send.Notice = &rolelease.DaemonNotice{Topic: "notifications.legion.INFRA.notice", Summary: "a summary", Payload: "hello", DedupeKey: "dk-1"}
		}, func(_ *testing.T, _ rolelease.SendRecord, reason string) any {
			return bus.KeptDaemonNotice{Reason: reason}
		}},
		"dispatch": {bus.KeptExpiredSubject(role), func(send *rolelease.SendRecord) {
			send.SenderKind, send.Caller = rolelease.CallerDispatch, &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}
		}, func(_ *testing.T, _ rolelease.SendRecord, reason string) any {
			return bus.KeptCopyExpiry{FinalReason: reason}
		}},
	} {
		for _, reason := range []rolelease.NoticeReason{rolelease.NoticeExpired, rolelease.NoticeLost, rolelease.NoticeRefused, "delivery_mode"} {
			t.Run(kind+"/"+string(reason), func(t *testing.T) {
				r := newRig()
				r.moving(t, 5)
				r.complete(t, 4, 0)
				r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID})
				send := storedSend(t, "told-publication", streamID, 5)
				row.change(&send)
				hash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &send})
				r.notes.NextStoredAt(now.Add(-30 * time.Minute))
				_, err := r.notes.Publish(context.Background(), senderNotice(t, send, row.subject, row.body(t, send, string(reason))))
				must(t, err)
				result, err := r.d.Start(context.Background())
				must(t, err)
				decision := r.record(t, 5, hash).Send.Decision
				if !result.Serving() || decision == nil {
					t.Fatalf("the vanished send has no decision: %+v", result)
				}
				if reason == "delivery_mode" {
					if decision.Reason != rolelease.NoticeLost || decision.Nonce == storedNonce || !decision.Owed {
						t.Fatalf("a notice that states no decision's reason decided %+v, want a loss of its own that is still owed", decision)
					}
					return
				}
				if decision.Reason != reason || decision.Nonce != storedNonce || decision.Owed != (reason != rolelease.NoticeLost) {
					t.Fatalf("the recovery decided %+v, want the %s that the sender was told under %s", decision, reason, storedNonce)
				}
			})
		}
	}
}

func refusalLetter(t *testing.T, send rolelease.SendRecord, facts rolelease.RefusalFacts) rolelease.Publish {
	t.Helper()
	letter, err := rolelease.RefusalDeadLetter(rolelease.DeadLetterInput{
		Role: role, Project: project, Routing: native.DeadLetterSenderRouting{SessionID: session, Subject: contracts.KeptSessionSubjectPrefix + project + "." + session},
		Refusal: rolelease.PendingRefusal{
			PublicationID: send.PublicationID, StreamID: send.Copy.StreamID, Subject: gapSubject(t), Sequence: send.Copy.Sequence,
			Reason: facts.Reason, Holder: facts.Holder, Pair: facts.Pair,
		},
	}, 0)
	must(t, err)
	return letter
}

func TestRecoveryKeepsTheRefusalThatARoleDeadLetterNames(t *testing.T) {
	r := newRig()
	r.moving(t, 5)
	r.complete(t, 4, 0)
	r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID})
	send := storedSend(t, "refused-publication", streamID, 5)
	hash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &send})
	want := rolelease.RefusalFacts{Reason: "not_mine", Holder: "ses_01holder", Pair: rolelease.Pair{Generation: 4, Count: 9}}
	_, err := r.notes.Publish(context.Background(), refusalLetter(t, send, want))
	must(t, err)
	result, err := r.d.Start(context.Background())
	must(t, err)
	decision := r.record(t, 5, hash).Send.Decision
	if !result.Serving() || decision == nil || decision.Reason != rolelease.NoticeRefused || decision.Refusal == nil || *decision.Refusal != want {
		t.Fatalf("the recovery decided %+v, want the refusal %+v of the stored dead letter", decision, want)
	}
}

func TestARebuiltOrphanKeepsTheDecisionThatItsNoticeNames(t *testing.T) {
	r := newRig()
	r.moving(t, 8)
	hash, stored := r.publishSend(t, "orphan-publication", now.Add(-30*time.Minute))
	send := rolelease.SendRecord{
		PublicationID: "orphan-publication", OriginSubject: "envoy.roles.v1.send.session." + session, StatedSender: session, Role: role,
		Copy: &rolelease.StoredCopy{StreamID: stored.StreamID, Sequence: stored.Sequence, StoredAt: stored.StoredAt},
	}
	r.notes.NextStoredAt(now.Add(-10 * time.Minute))
	_, err := r.notes.Publish(context.Background(), senderNotice(t, send, contracts.KeptSessionSubjectPrefix+project+"."+session, sessionLetter(t, send, "expired")))
	must(t, err)
	result, err := r.d.Start(context.Background())
	must(t, err)
	rebuilt := r.record(t, 8, hash).Send
	if !result.Serving() || rebuilt.Copy == nil || rebuilt.Copy.Sequence != stored.Sequence || rebuilt.Decision == nil ||
		rebuilt.Decision.Reason != rolelease.NoticeExpired || rebuilt.Decision.Nonce != storedNonce {
		t.Fatalf("the rebuilt orphan is %+v with the decision %+v, want the expiry that its sender was told", rebuilt, rebuilt.Decision)
	}
}

func TestRecoveryRebuildsNoRecordOfAPurgedDecidedSend(t *testing.T) {
	r := newRig()
	r.moving(t, 5)
	r.complete(t, 4, 0)
	hash, stored := r.publishSend(t, "purged-publication", now.Add(-30*time.Minute))
	r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID, Floor: stored.Sequence})
	key := admissionKey(t, 4, hash)
	revision := r.s.Put(key, []byte("{}"))
	_, err := r.s.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(key, revision)))
	must(t, err)
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() {
		t.Fatalf("the recovery did not serve: %+v", result)
	}
	if entry, ok := r.s.Peek(admissionKey(t, 5, hash)); ok {
		t.Fatalf("the recovery rebuilt the purged send, whose sender would be told again: %s", entry.Value)
	}
}

func TestAVanishedCopyIsReceivedOnlyWhereNoOtherMessageHoldsItsSequence(t *testing.T) {
	for _, occupied := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty", true: "another mailbox's message"}[occupied], func(t *testing.T) {
			r := newRig()
			r.moving(t, 5)
			r.complete(t, 4, 0)
			r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID, Handled: 1, ExposedThrough: 1})
			send := storedSend(t, "vanished-publication", streamID, 1)
			hash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &send})
			_, err := r.mail.Publish(context.Background(), rolelease.Publish{
				Subject: native.SessionMailboxPrefix + "ses_01holder", MsgID: "session-copy", Body: []byte(`{"payload":"for a session"}`),
			})
			must(t, err)
			if !occupied {
				must(t, r.mail.Delete(1))
			}
			result, err := r.d.Start(context.Background())
			must(t, err)
			got := r.record(t, 5, hash).Send
			want := map[bool]rolelease.SendState{false: rolelease.SendStored, true: rolelease.SendEnded}[occupied]
			if !result.Serving() || got.State != want || (got.Decision != nil) != occupied {
				t.Fatalf("the vanished send is %s with the decision %+v, want %s", got.State, got.Decision, want)
			}
		})
	}
}

func TestAnUnattributedRetainedRoleCopyRefusesCompleteAndReadiness(t *testing.T) {
	r := newRig()
	r.moving(t, 8)
	_, err := r.mail.Publish(context.Background(), rolelease.Publish{
		Subject: native.RoleMailboxPrefix + role, MsgID: "unattributed-copy", Body: []byte(`{"payload":"no recovery wrapper"}`),
	})
	must(t, err)
	result, err := r.d.Start(context.Background())
	if !errors.Is(err, rolelease.ErrRecoveryRefused) || result.Serving() {
		t.Fatalf("unattributed copy granted readiness: %+v, %v", result, err)
	}
	key, err := rolelease.CompleteKey(8)
	must(t, err)
	if _, ok := r.s.Peek(key); ok {
		t.Fatal("the move completed with an unattributed retained copy")
	}
}

func TestAProbeFencedRaiseWithALostAnswerRestartsWithoutRepeatingTheRaise(t *testing.T) {
	r := newRig()
	r.serving(t)
	r.s.Recreate()
	r.o.LoseNextAnswer()
	raised, err := r.d.Start(context.Background())
	must(t, err)
	if raised.Answer != rolelease.StartRaise || raised.Serving() {
		t.Fatalf("the recreated bucket did not fence and raise: %+v", raised)
	}
	if _, ok := r.s.Peek(rolelease.ProbeKey); !ok {
		t.Fatal("the serving authority was raised without its probe fence")
	}
	after, err := r.d.Start(context.Background())
	must(t, err)
	if !after.Serving() || after.Copy.Body.Generation != 5 {
		t.Fatalf("the lost-answer raise was repeated or stranded: %+v", after)
	}
}

func TestALostServingCASAnswerDoesNotBecomeReadyUntilAReadBackAttempt(t *testing.T) {
	r := newRig()
	r.moving(t, 1)
	r.s.beforeApply = func(batch rolelease.Batch) {
		for _, kind := range batch.Kinds {
			if kind == rolelease.WriteGenerationComplete {
				r.o.LoseNextAnswer()
			}
		}
	}
	lost, err := r.d.Start(context.Background())
	if !errors.Is(err, rolelease.ErrAnswerLost) || lost.Serving() {
		t.Fatalf("an unacknowledged serving CAS became ready: %+v, %v", lost, err)
	}
	if _, ready := r.d.State(); ready {
		t.Fatal("a lost serving answer left readiness true")
	}
	landed, err := r.o.Read(context.Background())
	must(t, err)
	if landed.Body.State != rolelease.GenerationServing {
		t.Fatal("the planted lost answer did not follow a committed serving CAS")
	}
	served, err := r.d.Start(context.Background())
	must(t, err)
	if !served.Serving() || served.Copy.Token != landed.Token || served.Copy.Body.Generation != 1 {
		t.Fatalf("the read-back attempt did not serve the committed exact version: %+v", served)
	}
}

func TestAConflictingServingCASCannotPublishReadiness(t *testing.T) {
	r := newRig()
	r.moving(t, 1)
	r.s.beforeApply = func(batch rolelease.Batch) {
		for _, kind := range batch.Kinds {
			if kind == rolelease.WriteGenerationComplete {
				r.o.Rollback(rolelease.GenerationBody{Generation: 2, RecoveryID: "newer-recovery", State: rolelease.GenerationMoving})
			}
		}
	}
	result, err := r.d.Start(context.Background())
	if !errors.Is(err, rolelease.ErrObjectConflict) || result.Serving() {
		t.Fatalf("a losing serving CAS published readiness: %+v, %v", result, err)
	}
	current, err := r.o.Read(context.Background())
	must(t, err)
	if current.Body.Generation != 2 || current.Body.State != rolelease.GenerationMoving {
		t.Fatalf("the losing attempt changed the winning authority: %+v", current)
	}
}

func TestInvalidationDuringAnchorIOCannotRestoreReadiness(t *testing.T) {
	r := newRig()
	r.serving(t)
	wrapped := invalidateAnchor{Object: r.o}
	driver := r.driver(&wrapped, r.s, r.mailbox, r.notifications)
	wrapped.invalidate = driver.Invalidate
	result, err := driver.Start(context.Background())
	if !errors.Is(err, generation.ErrAttemptEnded) || result.Serving() {
		t.Fatalf("an invalidated attempt restored readiness: %+v, %v", result, err)
	}
}

type invalidateAnchor struct {
	generation.Object
	invalidate func()
}

func (o *invalidateAnchor) Anchor(ctx context.Context, copy rolelease.GenerationCopy) (time.Time, error) {
	created, err := o.Object.Anchor(ctx, copy)
	o.invalidate()
	return created, err
}

func (r *rig) restoredMailbox(t *testing.T, generation uint64) {
	t.Helper()
	r.moving(t, generation)
	r.completeOver(t, generation-1, 0, rolelease.StreamIdentities{Lease: streams.Lease, Mailbox: gapOldStream})
	r.mailbox.recovered = streams.Mailbox
}

type cutNotifications struct {
	generation.Notifications
	subject string
}

func (n *cutNotifications) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	if subject == n.subject && after > 0 {
		return nil, errors.New("notification scan cut off before end")
	}
	return n.Notifications.Copies(ctx, subject, after, limit)
}

func TestSentNoticeDecodesOriginalCopyWhenPresent(t *testing.T) {
	sessionSubject := contracts.KeptSessionSubjectPrefix + project + "." + session
	msgID := rolelease.NoticeMsgID("pub-original", storedNonce)
	makeSessionCopy := func(original *contracts.EnvelopeOriginalCopy) rolelease.MailboxCopy {
		letter, err := rolenotice.ServiceDeadLetter(rolenotice.Notice{
			Role: role, Copy: contracts.Envelope{EventID: "e-1", SourceSession: session}, Key: "dk-1",
			Naming:       &contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "a summary"},
			KeptAt:       new(now.Add(-time.Hour)),
			DroppedAt:    now,
			Drop:         rolenotice.Drop{Reason: rolenotice.Expired},
			OriginalCopy: original,
		}, msgID)
		must(t, err)
		body, err := json.Marshal(letter)
		must(t, err)
		return rolelease.MailboxCopy{StreamID: streamID, Sequence: 7, StoredAt: now, Subject: sessionSubject, MsgID: msgID, Body: body}
	}

	withOriginal, ok := generation.SentNotice(makeSessionCopy(&contracts.EnvelopeOriginalCopy{StreamID: streamID, Sequence: 42}))
	if !ok || withOriginal.Reason != rolelease.NoticeExpired || withOriginal.Original == nil ||
		withOriginal.Original.StreamID != streamID || withOriginal.Original.Sequence != 42 {
		t.Fatalf("session notice with original_copy = %+v, ok=%t", withOriginal, ok)
	}

	withoutOriginal, ok := generation.SentNotice(makeSessionCopy(nil))
	if !ok || withoutOriginal.Reason != rolelease.NoticeExpired || withoutOriginal.Original != nil {
		t.Fatalf("session notice without original_copy = %+v, ok=%t", withoutOriginal, ok)
	}

	daemonBody, err := json.Marshal(bus.KeptDaemonNotice{Reason: string(rolelease.NoticeLost)})
	must(t, err)
	daemonNotice, ok := generation.SentNotice(rolelease.MailboxCopy{
		StreamID: streamID, Sequence: 8, StoredAt: now, Subject: bus.KeptDaemonSubject(project, "reviewer"), MsgID: msgID, Body: daemonBody,
	})
	if !ok || daemonNotice.Reason != rolelease.NoticeLost || daemonNotice.Original != nil {
		t.Fatalf("daemon notice = %+v, ok=%t", daemonNotice, ok)
	}

	dispatchBody, err := json.Marshal(bus.KeptCopyExpiry{FinalReason: string(rolelease.NoticeRefused), Sequence: 42})
	must(t, err)
	dispatchNotice, ok := generation.SentNotice(rolelease.MailboxCopy{
		StreamID: streamID, Sequence: 9, StoredAt: now, Subject: bus.KeptExpiredSubject(role), MsgID: msgID, Body: dispatchBody,
	})
	if !ok || dispatchNotice.Reason != rolelease.NoticeRefused || dispatchNotice.Original != nil {
		t.Fatalf("dispatch notice = %+v, ok=%t", dispatchNotice, ok)
	}

	if got, ok := generation.SentNotice(rolelease.MailboxCopy{
		StreamID: streamID, Sequence: 10, StoredAt: now, Subject: sessionSubject, MsgID: "not-a-notice", Body: makeSessionCopy(nil).Body,
	}); ok {
		t.Fatalf("non-notice message decoded as %+v", got)
	}
}

func TestNonLossyRecoveryEndsLostRecordAndVerifiesMarkerStart(t *testing.T) {
	r := newRig()
	r.restoredMailbox(t, 5)
	r.putLease(t, 4, rolelease.ProjectState{Handled: 88, Floor: 80, StreamID: streamID, ExposedThrough: 88})
	lost := storedSend(t, "pub-lost", streamID, 99)
	hash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &lost})
	r.mail.NextStoredAt(now)
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() {
		t.Fatalf("non-lossy recovery did not serve: %+v", result)
	}
	recovered := r.record(t, 5, hash).Send
	if recovered.State != rolelease.SendEnded || recovered.Copy != nil || recovered.Decision == nil ||
		recovered.Decision.Reason != rolelease.NoticeLost || recovered.Decision.Evidence == nil || recovered.Decision.Evidence.Sequence != 1 {
		t.Fatalf("lost record after non-lossy recovery = %+v, decision %+v", recovered, recovered.Decision)
	}
}

func TestNonLossyRecoveryRejectsEarlierSendsMarkerDuplicateAck(t *testing.T) {
	r := newRig()
	r.restoredMailbox(t, 5)
	r.putLease(t, 4, rolelease.ProjectState{Handled: 88, Floor: 80, StreamID: streamID, ExposedThrough: 88})
	lost := storedSend(t, "pub-lost", streamID, 99)
	r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &lost})
	gapSeed(t, r, gapSubject(t), "target-seed")
	mailbox := &gapMailbox{Mailbox: r.mailbox}
	mailbox.publish = func(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
		r.mail.NextStoredAt(now.Add(-2 * rolelease.CopyWindow))
		ack, err := r.mail.Publish(ctx, p)
		ack.Duplicate = true
		return ack, err
	}
	r.d = r.driver(r.o, r.s, mailbox, r.notifications)
	result, err := r.d.Start(context.Background())
	if !errors.Is(err, rolelease.ErrRecoveryRefused) {
		t.Fatalf("stale duplicate marker answered %+v, %v; want ErrRecoveryRefused", result, err)
	}
	assertGapNotReady(t, r, result)
}

func TestNonLossyRecoverySequenceReadDistinguishesEmptyAndOccupied(t *testing.T) {
	for _, occupied := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty", true: "another mailbox's message"}[occupied], func(t *testing.T) {
			r := newRig()
			r.restoredMailbox(t, 5)
			r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID, Handled: 1, ExposedThrough: 1})
			send := storedSend(t, "vanished-publication", streamID, 1)
			hash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &send})
			r.mail.NextStoredAt(now.Add(-30 * time.Minute))
			_, err := r.mail.Publish(context.Background(), rolelease.Publish{
				Subject: native.SessionMailboxPrefix + "ses_01holder", MsgID: "session-copy", Body: []byte(`{"payload":"for a session"}`),
			})
			must(t, err)
			if !occupied {
				must(t, r.mail.Delete(1))
			}
			r.mail.NextStoredAt(now)
			result, err := r.d.Start(context.Background())
			must(t, err)
			got := r.record(t, 5, hash).Send
			want := map[bool]rolelease.SendState{false: rolelease.SendStored, true: rolelease.SendEnded}[occupied]
			if !result.Serving() || got.State != want || (got.Decision != nil) != occupied {
				t.Fatalf("vanished send is %s with decision %+v, want %s", got.State, got.Decision, want)
			}
		})
	}
}

func TestNonLossyRecoveryUsesSessionNoticeOriginalAssociation(t *testing.T) {
	sessionSubject := contracts.KeptSessionSubjectPrefix + project + "." + session
	for _, withOriginal := range []bool{true, false} {
		t.Run(map[bool]string{true: "matching-original", false: "missing-original"}[withOriginal], func(t *testing.T) {
			r := newRig()
			r.restoredMailbox(t, 5)
			r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID})
			send := storedSend(t, "told-publication", streamID, 5)
			hash := r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &send})
			var orig *contracts.EnvelopeOriginalCopy
			if withOriginal {
				orig = &contracts.EnvelopeOriginalCopy{StreamID: streamID, Sequence: 5}
			}
			letter, err := rolenotice.ServiceDeadLetter(rolenotice.Notice{
				Role: send.Role, Copy: contracts.Envelope{EventID: "e-1", SourceSession: session}, Key: "dk-1",
				Naming:       &contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "a summary"},
				KeptAt:       new(now.Add(-time.Hour)),
				DroppedAt:    now,
				Drop:         rolenotice.Drop{Reason: rolenotice.Expired},
				OriginalCopy: orig,
			}, rolelease.NoticeMsgID(send.PublicationID, storedNonce))
			must(t, err)
			r.notes.NextStoredAt(now.Add(-200 * time.Hour))
			_, err = r.notes.Publish(context.Background(), senderNotice(t, send, sessionSubject, letter))
			must(t, err)
			r.mail.NextStoredAt(now)
			result, err := r.d.Start(context.Background())
			must(t, err)
			decision := r.record(t, 5, hash).Send.Decision
			if !result.Serving() || decision == nil {
				t.Fatalf("vanished send has no decision: %+v", result)
			}
			if withOriginal {
				if decision.Reason != rolelease.NoticeExpired || decision.Nonce != storedNonce || !decision.Owed {
					t.Fatalf("original-associated notice decided %+v, want expired under %s", decision, storedNonce)
				}
				return
			}
			if decision.Reason != rolelease.NoticeLost || decision.Nonce == storedNonce || !decision.Owed {
				t.Fatalf("unassociated notice decided %+v, want a loss of its own", decision)
			}
		})
	}
}

func TestNonLossyRecoveryRefusesReadinessOnIncompleteEvidenceScan(t *testing.T) {
	sessionSubject := contracts.KeptSessionSubjectPrefix + project + "." + session
	r := newRig()
	r.restoredMailbox(t, 5)
	r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID})
	send := storedSend(t, "partial-evidence", streamID, 5)
	r.putRecord(t, 4, rolelease.AdmissionRecord{Send: &send})
	r.notes.NextStoredAt(now)
	_, err := r.notes.Publish(context.Background(), senderNotice(t, send, sessionSubject, sessionLetter(t, send, "expired")))
	must(t, err)
	notes := &cutNotifications{Notifications: r.notifications, subject: sessionSubject}
	r.d = r.driver(r.o, r.s, r.mailbox, notes)
	result, err := r.d.Start(context.Background())
	if err == nil {
		t.Fatal("partial notification scan completed recovery")
	}
	assertGapNotReady(t, r, result)
}

func TestNonLossyRecoveryExpiresOverdueImportedCopy(t *testing.T) {
	r := newRig()
	r.restoredMailbox(t, 5)
	r.putLease(t, 4, rolelease.ProjectState{StreamID: streamID})
	accepting := rolelease.SendRecord{
		State: rolelease.SendAccepting, PublicationID: "overdue-import", OriginSubject: "notifications.envoy.kept.role.INFRA.reviewer",
		StatedSender: session, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Role: role, Project: project,
		Path: rolelease.PathCanonical, Message: envelope, CreatedAt: now.Add(-time.Hour),
		Anchor: &rolelease.ImportAnchor{StreamID: gapOldStream, Sequence: 7, StoredAt: now.Add(-rolelease.CopyWindow)},
		Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
	}
	publication, err := rolelease.SendCopy(accepting, streamID, 0)
	must(t, err)
	publication.StopAt = time.Time{}
	r.mail.NextStoredAt(now.Add(-time.Hour))
	ack, err := r.mail.Publish(context.Background(), publication)
	must(t, err)
	imported := accepting
	imported.State, imported.Message, imported.Source = rolelease.SendStored, "", noticeSource(t)
	imported.Copy = &rolelease.StoredCopy{StreamID: streamID, Sequence: ack.Sequence, StoredAt: ack.StoredAt}
	hash := rolelease.ImportedKeyHash(imported.PublicationID)
	key := admissionKey(t, 4, hash)
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &imported})
	must(t, err)
	r.s.Put(key, value)
	result, err := r.d.Start(context.Background())
	must(t, err)
	if !result.Serving() {
		t.Fatalf("non-lossy recovery did not serve: %+v", result)
	}
	got := r.record(t, 5, hash).Send
	if got.State != rolelease.SendStored || got.Decision == nil || got.Decision.Reason != rolelease.NoticeExpired || !got.Decision.Owed {
		t.Fatalf("overdue imported copy = %+v, decision %+v; want owed expiry", got, got.Decision)
	}
}
