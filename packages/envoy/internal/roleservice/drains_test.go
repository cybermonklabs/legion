package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

var errPendingCrash = errors.New("pending drain interrupted")

type pendingTestStore struct {
	rolelease.Bucket
	after func(rolelease.Batch) error
}

func (s pendingTestStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	applied, err := s.Bucket.Apply(ctx, batch)
	if err == nil && s.after != nil {
		err = s.after(batch)
	}
	return applied, err
}

type pendingTestMailbox struct {
	Mailbox
	before func(rolelease.Publish) error
	after  func(rolelease.Publish) error
	getErr error
}

func (m pendingTestMailbox) Publish(ctx context.Context, publish rolelease.Publish) (rolelease.Published, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.Published{}, err
	}
	if m.before != nil {
		if err := m.before(publish); err != nil {
			return rolelease.Published{}, err
		}
	}
	ack, err := m.Mailbox.Publish(ctx, publish)
	if err == nil && m.after != nil {
		err = m.after(publish)
	}
	return ack, err
}

func (m pendingTestMailbox) Get(ctx context.Context, sequence uint64) (rolelease.MailboxCopy, error) {
	if m.getErr != nil {
		return rolelease.MailboxCopy{}, m.getErr
	}
	return m.Mailbox.Get(ctx, sequence)
}

func pendingTestLease(t *testing.T, r *engineRig) rolelease.Lease {
	t.Helper()
	key, err := rolelease.LeaseKey(r.gen.state.Copy.Body.Generation, testRole)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := r.store.Peek(key)
	if !ok {
		t.Fatal("pending lease missing")
	}
	lease, err := rolelease.DecodeLease(key, entry.Value)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func pendingTestPutRecord(t *testing.T, r *engineRig, record rolelease.SendRecord) {
	t.Helper()
	body, err := rolelease.EncodeAdmissionRecord(r.key(t), rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(r.key(t), body)
}

func newPendingTestRig(t *testing.T, refusal bool) *engineRig {
	t.Helper()
	reason := ""
	if refusal {
		reason = "unsupported_input"
	}
	return newPendingReasonTestRig(t, reason)
}

func newPendingReasonTestRig(t *testing.T, reason string) *engineRig {
	t.Helper()
	r := newEngineRig(t)
	putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 1, Count: 4}, Side: rolelease.SideListener,
		Holder:   &rolelease.Holder{Session: "ses_holder", ClientInstanceID: "holder-process", LivePushContext: strings.Repeat("c", 64), ClaimedAt: rolelease.RecordTime(r.clock.now)},
		Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}},
	}})
	r.mail.NextStoredAt(r.clock.now)
	answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
	if err != nil || answer.Outcome == "unavailable" {
		t.Fatalf("send=%+v err=%v", answer, err)
	}
	_, record := r.record(t)
	copy, err := r.mail.Get(t.Context(), record.Copy.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	read, err := r.e.leaseRead(t.Context(), 1, testRole)
	if err != nil {
		t.Fatal(err)
	}
	var batch *rolelease.Batch
	if reason != "" {
		scan, err := rolelease.NewPrefixScan(pendingTestLease(t, r), "INFRA", copy.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		scope, err := (rolelease.ReadCaller{Projects: []string{"INFRA"}}).Scope()
		if err != nil {
			t.Fatal(err)
		}
		d, err := rolelease.DecideRefusal(read, rolelease.RefusalRequest{Receipt: rolelease.ReceiptRequest{
			Session: "ses_holder", ClientInstanceID: "holder-process", Pair: rolelease.Pair{Generation: 1, Count: 4},
			Scope: scope, Project: "INFRA", PublicationID: record.PublicationID, Sequence: copy.Sequence,
		}, Reason: reason}, rolelease.CopyEvidence{Stored: &copy, Record: &record}, scan)
		if err != nil || d.Outcome != rolelease.ReceiptRefusalInstalled || d.Credit {
			t.Fatalf("install=%+v err=%v", d, err)
		}
		batch = d.Write
	} else {
		r.clock.now = r.clock.now.Add(rolelease.ExpiryWindow)
		d := pendingTestExpiry(t, r, read, copy, record)
		if d.Outcome != rolelease.ExpiryDecided {
			t.Fatalf("expiry=%+v", d)
		}
		batch = d.Write
	}
	if batch == nil {
		t.Fatal("pending decision produced no write")
	}
	if _, err := r.store.Apply(t.Context(), *batch); err != nil {
		t.Fatal(err)
	}
	if reason != "" {
		pending := pendingTestLease(t, r).Active.Projects["INFRA"].Pending
		if pending == nil || pending.Refusal == nil || pending.Refusal.Reason != reason {
			t.Fatalf("committed refusal=%+v want reason=%q", pending, reason)
		}
	}
	return r
}

func pendingTestRun(t *testing.T, r *engineRig) error {
	t.Helper()
	start := r.e.pendingStart(t.Context(), r.key(t))
	return r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", start)
}

// pendingTestCopies is the engine's own walk of record's mailbox subject.
func pendingTestCopies(t *testing.T, r *engineRig, record rolelease.SendRecord) rolelease.RoleCopyRead {
	t.Helper()
	subject, err := mailboxSubject(record)
	if err != nil {
		t.Fatal(err)
	}
	found, err := r.e.findCanonicalCopy(t.Context(), record, subject, testStream)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func pendingTestExpiry(t *testing.T, r *engineRig, read rolelease.LeaseRead, copy rolelease.MailboxCopy, record rolelease.SendRecord) rolelease.ExpiryDecision {
	t.Helper()
	var scan rolelease.PrefixScan
	for {
		decision, err := rolelease.DecideExpiry(read, copy, record, scan, r.clock.now)
		if err != nil {
			t.Fatal(err)
		}
		if decision.Outcome != rolelease.ExpiryScan {
			return decision
		}
		lease, err := read.Record()
		if err != nil {
			t.Fatal(err)
		}
		if scan, err = rolelease.ScanPrefix(t.Context(), r.store, lease, r.mail, decision.Scan, scanPage); err != nil {
			t.Fatal(err)
		}
	}
}

// pendingTestEvidence reads the role's dead letters and sender notices whole, as a recovery's Read
// certifies.
func pendingTestEvidence(t *testing.T, r *engineRig) ([]rolelease.MailboxCopy, []rolelease.SentNotice) {
	t.Helper()
	subject, err := native.RoleDeadLetterSubject("INFRA", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	var letters []rolelease.MailboxCopy
	var notices []rolelease.SentNotice
	for _, copy := range r.notes.Stored() {
		if copy.Subject == subject {
			letters = append(letters, copy)
		} else if notice, ok := generation.SentNotice(copy); ok {
			notices = append(notices, notice)
		}
	}
	return letters, notices
}

func pendingTestRecover(t *testing.T, r *engineRig) []rolelease.RecoveryAction {
	t.Helper()
	from, leaseStream := r.gen.state.Copy.Body.Generation, strings.Repeat("e", 32)
	completeKey, err := rolelease.CompleteKey(from)
	if err != nil {
		t.Fatal(err)
	}
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: from, StreamID: leaseStream, MailboxStreamID: testStream})
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(completeKey, value)
	complete, err := r.store.Get(t.Context(), completeKey)
	if err != nil {
		t.Fatal(err)
	}
	info, err := r.mail.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	copy := rolelease.GenerationCopy{Body: rolelease.GenerationBody{
		Generation: from + 1, RecoveryID: "mailbox-recovery", State: rolelease.GenerationMoving, From: &from,
	}, Token: "version-two"}
	basis, err := rolelease.CaptureRecovery(copy, info, rolelease.RecoveryEvidence{
		Complete: rolelease.KeyRead{Entry: complete, Found: true}, LeaseStreamID: leaseStream, MailboxRecord: info.StreamID,
	}, r.clock.now)
	if err != nil || basis.Lossy {
		t.Fatalf("recovery basis=%+v err=%v", basis, err)
	}
	stamp, err := rolelease.EncodeStamp(rolelease.MovingStamp(from+1, copy.Token, rolelease.StreamIdentities{Lease: leaseStream, Mailbox: info.StreamID}))
	if err != nil {
		t.Fatal(err)
	}
	r.store.Put(rolelease.StampKey, stamp)
	keys, err := r.store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := rolelease.MoveCopy(copy, keys.LastSequence, keys, basis)
	if err != nil {
		t.Fatal(err)
	}
	if plan, err = rolelease.ReconcileCopy(plan, basis, r.mail.Stored()); err != nil {
		t.Fatal(err)
	}
	for _, batch := range plan.Batches {
		if _, err := r.store.Apply(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	pinned, err := r.store.Get(t.Context(), rolelease.StampKey)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := rolelease.PinRecovery(basis, rolelease.KeyRead{Entry: pinned, Found: true})
	if err != nil {
		t.Fatal(err)
	}
	var actions []rolelease.RecoveryAction
	for {
		keys, err := r.store.List(t.Context(), rolelease.RecoveryFilters(basis.Generation, testRole)...)
		if err != nil {
			t.Fatal(err)
		}
		lease, err := r.e.leaseRead(t.Context(), basis.Generation, testRole)
		if err != nil {
			t.Fatal(err)
		}
		info, err := r.mail.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		deadLetters, notices := pendingTestEvidence(t, r)
		step, err := rolelease.DecideRecovery(rolelease.RecoveryInput{
			Basis: basis, Role: testRole, Pin: pin, Lease: lease, Keys: keys,
			Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Copies: r.mail.Stored(),
			DeadLetters: deadLetters, Notices: notices, Read: true, Activation: strings.Repeat("a", 32), Now: r.clock.now,
		})
		if err != nil {
			t.Fatalf("recovery after %v: %v", actions, err)
		}
		actions = append(actions, step.Action)
		switch {
		case step.Action == rolelease.RecoverReady:
			copy.Body.State = rolelease.GenerationServing
			r.gen.state.Copy = copy
			return actions
		case step.Publish != nil:
			publish, err := rolelease.BindRoleGapPredecessor(*step.Publish, 0)
			if err != nil {
				t.Fatal(err)
			}
			r.mail.NextStoredAt(r.clock.now)
			if _, err := r.mail.Publish(t.Context(), publish); err != nil {
				t.Fatal(err)
			}
		case step.Write != nil:
			applied, err := r.store.Apply(t.Context(), *step.Write)
			if err != nil {
				t.Fatal(err)
			}
			if pin, err = pin.Advance(*step.Write, applied); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("recovery asks for %s after %v", step.Action, actions)
		}
	}
}

func pendingTestDecision(slot rolelease.PendingSlot) *rolelease.SendDecision {
	if n := slot.Notice; n != nil {
		return &rolelease.SendDecision{Reason: n.Reason, Nonce: n.Nonce, ReadState: n.ReadState}
	}
	f := slot.Refusal
	return &rolelease.SendDecision{Reason: rolelease.NoticeRefused, Nonce: f.Nonce,
		Refusal: &rolelease.RefusalFacts{Reason: f.Reason, Holder: f.Holder, Pair: f.Pair}}
}

func pendingTestNotice(t *testing.T, r *engineRig) rolelease.MailboxCopy {
	t.Helper()
	var notices []rolelease.MailboxCopy
	for _, copy := range r.notes.Stored() {
		if strings.HasPrefix(copy.MsgID, "role-expired:") {
			notices = append(notices, copy)
		}
	}
	if len(notices) != 1 {
		t.Fatalf("sender notices=%+v", notices)
	}
	return notices[0]
}

func pendingTestComplete(t *testing.T, r *engineRig, refusal bool, original rolelease.SendRecord) {
	t.Helper()
	reason := native.DeadLetterReason{}
	if refusal {
		reason.Kind = "unsupported_input"
	}
	pendingTestCompleteReason(t, r, reason, original)
}

func pendingTestCompleteReason(t *testing.T, r *engineRig, reason native.DeadLetterReason, original rolelease.SendRecord) {
	t.Helper()
	state := pendingTestLease(t, r).Active.Projects["INFRA"]
	if state.Pending != nil {
		t.Fatalf("pending slot remains: %+v", state)
	}
	_, record := r.record(t)
	if record.State != rolelease.SendSettled || record.WakePending {
		t.Fatalf("record=%+v", record)
	}
	if !record.CreatedAt.Equal(original.CreatedAt) || !record.AnsweredAt.Equal(original.AnsweredAt) || !reflect.DeepEqual(record.Answer, original.Answer) || !reflect.DeepEqual(record.Copy, original.Copy) {
		t.Fatalf("immutable admission changed: before=%+v after=%+v", original, record)
	}
	if reason.Kind != "" {
		if state.Handled != original.Copy.Sequence || state.Floor != 0 || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteReceipt)) != 0 {
			t.Fatalf("refusal state=%+v journal=%+v", state, r.journal.Landed())
		}
		subject, err := native.RoleDeadLetterSubject("INFRA", "reviewer")
		if err != nil {
			t.Fatal(err)
		}
		want := native.DeadLetter{
			Form:      native.DeadLetterFormRole,
			Identity:  native.DeadLetterCopyIdentity{MailboxSubject: "notifications.envoy.mailbox.role.INFRA.reviewer", MailboxSeq: original.Copy.Sequence},
			Recipient: native.DeadLetterRecipient{Project: "INFRA", Role: "reviewer"},
			DeadLetterHolder: &native.DeadLetterHolder{
				Holder: "ses_holder", HolderGeneration: 1, HolderEpoch: 4,
			},
			MailboxStreamID: original.Copy.StreamID,
			Reason:          reason,
			SenderRouting:   native.DeadLetterSenderRouting{SessionID: testSession, Subject: "notifications.envoy.kept.session.INFRA.ses_02sender"},
		}
		letters := 0
		for _, copy := range r.notes.Stored() {
			if copy.Subject != subject {
				continue
			}
			stored, err := native.DecodeDeadLetter(copy.Body)
			if err != nil || !reflect.DeepEqual(stored, want) {
				t.Fatalf("dead letter=%+v want=%+v err=%v", stored, want, err)
			}
			letters++
		}
		if letters != 1 {
			t.Fatalf("stored dead letters=%d want=1", letters)
		}
	} else if state.Handled != 0 || state.Floor != original.Copy.Sequence || len(r.journal.Markers()) != 1 {
		t.Fatalf("expiry state=%+v journal=%+v", state, r.journal.Landed())
	}
	stored := pendingTestNotice(t, r)
	if stored.Subject != "notifications.envoy.kept.session.INFRA.ses_02sender" {
		t.Fatalf("notice routed to %s", stored.Subject)
	}
	letter, err := rolenotice.DecodeSenderNotice(stored.Subject, stored.Body)
	if err != nil || letter.EventID != stored.MsgID || letter.DedupeKey != stored.MsgID || letter.SourceEventID != "e-1" || letter.Topic != "notifications.agent.ses_02sender" {
		t.Fatalf("letter=%+v err=%v", letter, err)
	}
	wantOriginal := contracts.EnvelopeOriginalCopy{StreamID: original.Copy.StreamID, Sequence: int64(original.Copy.Sequence)}
	if letter.OriginalCopy != wantOriginal {
		t.Fatalf("sender notice names original %+v, want the original DATA copy %+v", letter.OriginalCopy, wantOriginal)
	}
	if len(r.journal.DataStores()) != 1 || r.charges != 1 {
		t.Fatalf("data stores=%d charges=%d", len(r.journal.DataStores()), r.charges)
	}
	before := len(r.journal.Landed())
	if err := pendingTestRun(t, r); err != nil {
		t.Fatal(err)
	}
	if len(r.journal.Landed()) != before {
		t.Fatal("completed pending drain wrote again")
	}
}

func TestPendingDrainResumesAfterEveryDurableStage(t *testing.T) {
	for _, reason := range []native.DeadLetterReason{
		{},
		{Kind: "unsupported_input"},
		{Kind: native.AgentInputRefused, Case: native.AgentInputRefusalRoleMailbox},
	} {
		refusal := reason.Kind != ""
		name := reason.Kind
		if !refusal {
			name = "expiry"
		}
		stages := []rolelease.WriteKind{rolelease.WriteExpiryMarker, rolelease.WriteSenderNotice, rolelease.WritePendingSlot, rolelease.WriteAdmissionTransition}
		if refusal {
			stages = []rolelease.WriteKind{rolelease.WriteDeadLetter, rolelease.WriteRefusalMove, rolelease.WriteSenderNotice, rolelease.WriteRefusalClear, rolelease.WriteAdmissionTransition}
		}
		for _, stage := range stages {
			t.Run(fmt.Sprintf("%s/after-%s", name, stage), func(t *testing.T) {
				r := newPendingReasonTestRig(t, reason.Kind)
				_, original := r.record(t)
				crashed := false
				stop := func(kind rolelease.WriteKind) error {
					if kind == stage && !crashed {
						crashed = true
						return errPendingCrash
					}
					return nil
				}
				r.e.cfg.Store = pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
					for _, kind := range batch.Kinds {
						if err := stop(kind); err != nil {
							return err
						}
					}
					return nil
				}}
				wrap := func(mailbox Mailbox) Mailbox {
					return pendingTestMailbox{Mailbox: mailbox, after: func(p rolelease.Publish) error { return stop(p.Kind) }}
				}
				r.e.cfg.Mailbox, r.e.cfg.Notifications = wrap(r.mail), wrap(r.notes)
				if err := pendingTestRun(t, r); !errors.Is(err, errPendingCrash) || !crashed {
					t.Fatalf("reason=%+v interruption=%v crashed=%t", reason, err, crashed)
				}
				state := pendingTestLease(t, r).Active.Projects["INFRA"]
				if refusal && state.Handled > 0 && len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 {
					t.Fatal("handled position passed an unrecorded refusal")
				}
				lease := pendingTestLease(t, r)
				lease.Active.Pair.Count++
				lease.Active.Holder.Session = "ses_successor"
				putEngineLease(t, r, lease)
				r.e.cfg.Store, r.e.cfg.Mailbox, r.e.cfg.Notifications = r.store, r.mail, r.notes
				if err := pendingTestRun(t, r); err != nil {
					t.Fatal(err)
				}
				pendingTestCompleteReason(t, r, reason, original)
				var order []rolelease.WriteKind
				for _, landed := range r.journal.Landed() {
					for _, kind := range landed.Kinds {
						if slices.Contains(stages[:len(stages)-1], kind) {
							order = append(order, kind)
						}
					}
				}
				if !refusal {
					order = order[1:]
				}
				if !slices.Equal(order, stages[:len(stages)-1]) {
					t.Fatalf("durable order=%v want=%v", order, stages[:len(stages)-1])
				}
			})
		}
	}
}

func TestPendingDrainFindsLostPublishAnswersWithoutExtraCopies(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		for _, lost := range []rolelease.WriteKind{rolelease.WriteDeadLetter, rolelease.WriteExpiryMarker, rolelease.WriteSenderNotice} {
			if refusal && lost == rolelease.WriteExpiryMarker || !refusal && lost == rolelease.WriteDeadLetter {
				continue
			}
			t.Run(fmt.Sprintf("refusal=%t/lost-%s", refusal, lost), func(t *testing.T) {
				r := newPendingTestRig(t, refusal)
				_, original := r.record(t)
				lostOnce := false
				wrap := func(m Mailbox) Mailbox {
					return pendingTestMailbox{Mailbox: m, after: func(p rolelease.Publish) error {
						if p.Kind == lost && !lostOnce {
							lostOnce = true
							return rolelease.ErrAnswerLost
						}
						return nil
					}}
				}
				r.e.cfg.Mailbox, r.e.cfg.Notifications = wrap(r.mail), wrap(r.notes)
				if err := pendingTestRun(t, r); err != nil {
					t.Fatal(err)
				}
				if !lostOnce {
					t.Fatal("publication interruption not reached")
				}
				pendingTestComplete(t, r, refusal, original)
			})
		}
	}
}

func TestPendingDrainDeadLetterConflictRereadsSubject(t *testing.T) {
	for _, fault := range []string{"other-stream", "other-mailbox", "other-publication-subject"} {
		t.Run(fault, func(t *testing.T) {
			r := newPendingTestRig(t, true)
			_, original := r.record(t)
			before := pendingTestLease(t, r).Active.Projects["INFRA"]
			refusal := *before.Pending.Refusal
			in := rolelease.DeadLetterInput{Role: testRole, Project: "INFRA", Refusal: refusal, Routing: native.DeadLetterSenderRouting{SessionID: testSession, Subject: "notifications.envoy.kept.session.INFRA.ses_02sender"}}
			deadSubject, err := native.RoleDeadLetterSubject("INFRA", "reviewer")
			if err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "other-stream":
				in.Refusal.StreamID = strings.Repeat("f", 32)
			case "other-mailbox":
				in.Role = "INFRA.planner"
				in.Refusal.Subject, err = native.RoleMailboxSubject("INFRA", "planner")
				if err != nil {
					t.Fatal(err)
				}
			}
			competing, err := rolelease.RefusalDeadLetter(in, 0)
			if err != nil {
				t.Fatal(err)
			}
			competing.Subject = deadSubject
			if fault == "other-publication-subject" {
				competing.Subject, err = native.RoleDeadLetterSubject("INFRA", "planner")
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := native.DecodeDeadLetter(competing.Body); err != nil {
				t.Fatalf("competing dead letter is invalid: %v", err)
			}
			conflicted, held := false, false
			var competingSequence uint64
			r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, before: func(p rolelease.Publish) error {
				if p.Kind != rolelease.WriteDeadLetter {
					return nil
				}
				if !conflicted {
					conflicted = true
					ack, err := r.notes.Publish(t.Context(), competing)
					competingSequence = ack.Sequence
					if err != nil {
						return err
					}
					if fault == "other-publication-subject" {
						r.notes.DuplicateOnce(ack.Sequence)
					}
					return nil
				}
				if p.ExpectLastSubjectSequence == nil || *p.ExpectLastSubjectSequence != competingSequence {
					return fmt.Errorf("retry expected last sequence=%v want %d", p.ExpectLastSubjectSequence, competingSequence)
				}
				held = true
				return errPendingCrash
			}}
			wantErr := errPendingCrash
			if fault == "other-publication-subject" {
				wantErr = rolelease.ErrCopyUnverified
			}
			if err := r.e.Pass(t.Context()); !errors.Is(err, wantErr) || !conflicted || fault != "other-publication-subject" && !held {
				t.Fatalf("competing dead letter err=%v want=%v conflicted=%t held=%t", err, wantErr, conflicted, held)
			}
			_, record := r.record(t)
			if state := pendingTestLease(t, r).Active.Projects["INFRA"]; !reflect.DeepEqual(state, before) || !reflect.DeepEqual(record, original) {
				t.Fatalf("foreign dead letter moved or cleared refusal: state=%+v record=%+v", state, record)
			}
			if len(r.journal.Of(rolelease.WriteRefusalMove, rolelease.WriteRefusalClear, rolelease.WriteSenderNotice)) != 0 || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 {
				t.Fatalf("foreign dead letter allowed durable progress: %+v", r.journal.Landed())
			}
			r.e.cfg.Notifications = r.notes
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			var exact []rolelease.MailboxCopy
			for _, copy := range r.notes.Stored() {
				letter, err := native.DecodeDeadLetter(copy.Body)
				if err == nil && copy.Subject == deadSubject && letter.MailboxStreamID == testStream && letter.Identity.MailboxSubject == refusal.Subject && letter.Identity.MailboxSeq == refusal.Sequence && letter.Holder == "ses_holder" && letter.HolderGeneration == 1 && letter.HolderEpoch == 4 && letter.Reason == (native.DeadLetterReason{Kind: "unsupported_input"}) {
					exact = append(exact, copy)
				}
			}
			if len(exact) != 1 || exact[0].Sequence <= competingSequence || len(r.journal.Of(rolelease.WriteDeadLetter)) != 2 || len(r.journal.Of(rolelease.WriteRefusalMove)) != 1 || len(r.journal.Of(rolelease.WriteRefusalClear)) != 1 {
				t.Fatalf("exact dead letter did not progress once: copies=%+v journal=%+v", exact, r.journal.Landed())
			}
			if state := pendingTestLease(t, r).Active.Projects["INFRA"]; state.Handled != refusal.Sequence || state.Pending != nil {
				t.Fatalf("exact dead letter left refusal: %+v", state)
			}
			_, settled := r.record(t)
			want := original
			want.State = rolelease.SendSettled
			want.Decision = pendingTestDecision(rolelease.PendingSlot{Refusal: &refusal})
			if !reflect.DeepEqual(settled, want) {
				t.Fatalf("exact dead letter changed admission: %+v", settled)
			}
			pendingTestNotice(t, r)
			exactAt := slices.IndexFunc(r.journal.Landed(), func(write leasetest.Landed) bool {
				return slices.Contains(write.Kinds, rolelease.WriteDeadLetter) && write.Sequence == exact[0].Sequence
			})
			moveAt := slices.IndexFunc(r.journal.Landed(), func(write leasetest.Landed) bool {
				return slices.Contains(write.Kinds, rolelease.WriteRefusalMove)
			})
			if exactAt < 0 || moveAt <= exactAt {
				t.Fatalf("refusal moved before exact dead letter: %+v", r.journal.Landed())
			}
			writes := len(r.journal.Landed())
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(r.journal.Landed()) != writes {
				t.Fatal("completed refusal wrote again")
			}
		})
	}
}

func TestPendingDrainHoldsNoticeAcrossWakeAndFailedStartRead(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("refusal=%t/failed-read=%t", refusal, failed), func(t *testing.T) {
				r := newPendingTestRig(t, refusal)
				_, record := r.record(t)
				record.WakePending, record.WakeID = true, strings.Repeat("d", 32)
				pendingTestPutRecord(t, r, record)
				if failed {
					r.store.Unreadable(r.key(t), true)
				}
				start := r.e.pendingStart(t.Context(), r.key(t))
				r.store.Unreadable(r.key(t), false)
				if err := r.e.wake(t.Context(), r.gen.state, r.key(t)); err != nil {
					t.Fatal(err)
				}
				if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", start); err != nil && !failed {
					t.Fatal(err)
				}
				if len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
					t.Fatal("same-pass wake clear released sender notice")
				}
				if refusal && len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || !refusal && len(r.journal.Markers()) != 1 {
					t.Fatal("wake hold prevented recipient evidence")
				}
				if err := pendingTestRun(t, r); err != nil {
					t.Fatal(err)
				}
				pendingTestNotice(t, r)
			})
		}
	}
}

func TestPendingDrainSettledRecordGetsNoSecondNotice(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(fmt.Sprint(refusal), func(t *testing.T) {
			r := newPendingTestRig(t, refusal)
			_, record := r.record(t)
			record.State = rolelease.SendSettled
			pendingTestPutRecord(t, r, record)
			if err := pendingTestRun(t, r); err != nil {
				t.Fatal(err)
			}
			if len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil {
				t.Fatal("settled record was notified or its slot remains")
			}
		})
	}
}

func TestPendingDrainFullNotificationsPreservesPendingAdmission(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(fmt.Sprint(refusal), func(t *testing.T) {
			r := newPendingTestRig(t, refusal)
			_, original := r.record(t)
			r.notes.SetMaxBytes(r.notes.StoredBytes())
			if err := pendingTestRun(t, r); !errors.Is(err, rolelease.ErrStoreFull) {
				t.Fatalf("full store=%v", err)
			}
			_, held := r.record(t)
			if held.State != rolelease.SendStored || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil || !reflect.DeepEqual(held.Answer, original.Answer) || r.charges != 1 {
				t.Fatalf("full store changed admission: %+v", held)
			}
			r.notes.SetMaxBytes(0)
			if err := pendingTestRun(t, r); err != nil {
				t.Fatal(err)
			}
			pendingTestComplete(t, r, refusal, original)
		})
	}
}

func TestPendingDrainRejectsWrongCopyIndexAndUnreadableCopy(t *testing.T) {
	for _, fault := range []string{"record-publication", "index-owner", "copy-unreadable", "wrong-stream-copy"} {
		t.Run(fault, func(t *testing.T) {
			r := newPendingTestRig(t, true)
			_, record := r.record(t)
			switch fault {
			case "record-publication":
				lease := pendingTestLease(t, r)
				lease.Active.Projects["INFRA"].Pending.Refusal.PublicationID = "another-publication"
				putEngineLease(t, r, lease)
			case "index-owner":
				index, err := rolelease.IndexWrite(r.key(t), record, *record.Copy)
				if err != nil {
					t.Fatal(err)
				}
				other, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: strings.Repeat("e", 64)})
				if err != nil {
					t.Fatal(err)
				}
				value, err := rolelease.EncodeIndexEntry(index.Ops[0].Key, rolelease.IndexEntry{Admission: other})
				if err != nil {
					t.Fatal(err)
				}
				r.store.Put(index.Ops[0].Key, value)
			case "copy-unreadable":
				r.e.cfg.Mailbox = pendingTestMailbox{Mailbox: r.mail, getErr: rolelease.ErrUnreadableSubject}
			case "wrong-stream-copy":
				r.mail.Recreate(strings.Repeat("f", 32))
				_, err := r.mail.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteExpiryMarker, "notifications.agent.ses_other", "another-copy", nil, []byte(`{"other":true}`)))
				if err != nil {
					t.Fatal(err)
				}
			}
			before := len(r.journal.Landed())
			if err := pendingTestRun(t, r); err == nil {
				t.Fatal("unverified pending evidence was accepted")
			}
			if len(r.journal.Landed()) != before || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
				t.Fatal("unverified evidence wrote durable progress")
			}
		})
	}
}

func TestPendingDrainNoticePreemptionCommitsNewNonce(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(fmt.Sprint(refusal), func(t *testing.T) {
			r := newPendingTestRig(t, refusal)
			slot := pendingTestLease(t, r).Active.Projects["INFRA"].Pending
			nonce := ""
			if refusal {
				nonce = slot.Refusal.Nonce
			} else {
				nonce = slot.Notice.Nonce
			}
			id := rolelease.NoticeMsgID(r.request.PublicationID, nonce)
			_, err := r.notes.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteSenderNotice, "notifications.agent.ses_other", id, nil, []byte(`{"other":true}`)))
			if err != nil {
				t.Fatal(err)
			}
			if err := pendingTestRun(t, r); err != nil {
				t.Fatal(err)
			}
			var own []rolelease.MailboxCopy
			for _, copy := range r.notes.Stored() {
				if copy.Subject == "notifications.envoy.kept.session.INFRA.ses_02sender" {
					own = append(own, copy)
				}
			}
			if len(own) != 1 || own[0].MsgID == id {
				t.Fatalf("preempted notice reused: %+v", own)
			}
			if pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil {
				t.Fatal("replacement notice did not clear slot")
			}
		})
	}
}

func TestPendingDrainRetainsFrozenReadStateAndCommittedAnswer(t *testing.T) {
	r := newPendingTestRig(t, false)
	lease := pendingTestLease(t, r)
	lease.Active.Projects["INFRA"].Pending.Notice.ReadState = rolelease.ReadUnknown
	lease.Active.Pair.Count++
	lease.Active.Holder.Session = "ses_successor"
	putEngineLease(t, r, lease)
	_, original := r.record(t)
	original.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: &rolelease.HolderSnapshot{Session: "ses_original", Process: "original-process", State: rolelease.HolderLive}}
	pendingTestPutRecord(t, r, original)
	if err := pendingTestRun(t, r); err != nil {
		t.Fatal(err)
	}
	stored := pendingTestNotice(t, r)
	var letter contracts.Envelope
	if err := json.Unmarshal(stored.Body, &letter); err != nil {
		t.Fatal(err)
	}
	if letter.ReadState == nil || *letter.ReadState != "unknown" {
		t.Fatalf("frozen read state=%+v", letter.ReadState)
	}
	pendingTestComplete(t, r, false, original)
}

func TestPendingDrainBuildsExistingDispatchAndDaemonNoticeForms(t *testing.T) {
	for _, kind := range []rolelease.CallerKind{rolelease.CallerDispatch, rolelease.CallerDaemon} {
		t.Run(string(kind), func(t *testing.T) {
			r, key, record, copy := pendingTestTrustedSend(t, kind, true)
			read, err := r.e.leaseRead(t.Context(), 1, testRole)
			if err != nil {
				t.Fatal(err)
			}
			r.clock.now = r.clock.now.Add(rolelease.ExpiryWindow)
			decision := pendingTestExpiry(t, r, read, *copy, record)
			if decision.Write == nil {
				t.Fatalf("expiry=%+v", decision)
			}
			if _, err := r.store.Apply(t.Context(), *decision.Write); err != nil {
				t.Fatal(err)
			}
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
				t.Fatal(err)
			}
			stored := pendingTestNotice(t, r)
			if kind == rolelease.CallerDispatch {
				var body struct {
					EventID     string `json:"event_id"`
					DedupeKey   string `json:"dedupe_key"`
					FinalReason string `json:"final_reason"`
				}
				if err := json.Unmarshal(stored.Body, &body); err != nil || stored.Subject != "notifications.envoy.kept.expired.INFRA.reviewer" || body.EventID != "trusted-event" || body.DedupeKey != "original-key" || body.FinalReason != "expired" {
					t.Fatalf("Dispatch notice=%+v subject=%s err=%v", body, stored.Subject, err)
				}
			} else {
				var body listenerwire.RoleLaneException
				if err := json.Unmarshal(stored.Body, &body); err != nil || stored.Subject != "notifications.envoy.kept.daemon.INFRA.reviewer" || body.OriginalTopic != record.Notice.Topic || body.Payload != record.Notice.Payload || body.DedupeKey != "original-key" || body.Reason != "expired" {
					t.Fatalf("daemon notice=%+v subject=%s err=%v", body, stored.Subject, err)
				}
			}
		})
	}
}

func pendingTestTrustedSend(t *testing.T, kind rolelease.CallerKind, store bool) (*engineRig, string, rolelease.SendRecord, *rolelease.MailboxCopy) {
	t.Helper()
	r := newEngineRig(t)
	putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 1, Count: 4}, Side: rolelease.SideListener,
		Holder:   &rolelease.Holder{Session: "ses_holder", ClientInstanceID: "holder-process", LivePushContext: strings.Repeat("c", 64), ClaimedAt: rolelease.RecordTime(r.clock.now)},
		Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}},
	}})
	caller := rolelease.SendingCaller{Kind: kind, Identity: string(kind) + "-one"}
	if kind == rolelease.CallerSession {
		caller.Identity, caller.Session = testSession, testSession
	}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.SendKeyHash(caller, "trusted-publication")})
	if err != nil {
		t.Fatal(err)
	}
	contextID := ""
	if kind == rolelease.CallerSession {
		contextID = strings.Repeat("a", 64)
	}
	origin, err := native.RoleSendSubject(string(kind), caller.Identity, contextID)
	if err != nil {
		t.Fatal(err)
	}
	item := contracts.Envelope{EventID: "trusted-event", Source: "agent", SourceEventID: "trusted-source-event", Topic: "notifications.role.INFRA.reviewer",
		DedupeKey: "original-key", IssuedAt: r.clock.now.UnixMilli(), PayloadSummary: "original summary", Payload: `{"strict":"original"}`, TraceID: "trusted-trace"}
	if kind == rolelease.CallerSession {
		item.SourceSession = testSession
	}
	if kind == rolelease.CallerDispatch {
		item.Source = "dispatch"
	}
	envelope, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	send := rolelease.CanonicalSend{PublicationID: "trusted-publication", OriginSubject: origin, StatedSender: native.StatedSender(envelope),
		SenderKind: kind, Route: rolelease.RouteDirect, Caller: &caller, Role: testRole, Project: "INFRA", Envelope: envelope, CreatedAt: r.clock.now}
	if kind == rolelease.CallerDaemon {
		send.Notice = &rolelease.DaemonNotice{Topic: item.Topic, Summary: item.PayloadSummary, Payload: item.Payload, DedupeKey: item.DedupeKey}
	}
	_, record, batch := admitEngineSend(t, r.store, send, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
	if _, err := r.store.Apply(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	if !store {
		return r, key, record, nil
	}
	publish, err := rolelease.SendCopy(record, testStream, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.mail.NextStoredAt(r.clock.now)
	ack, err := r.mail.Publish(t.Context(), publish)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := r.mail.Get(t.Context(), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := rolelease.VerifyRoleCopy(record, ack, copy)
	if err != nil {
		t.Fatal(err)
	}
	index, err := rolelease.IndexWrite(key, record, stored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Apply(t.Context(), index); err != nil {
		t.Fatal(err)
	}
	entry, _ := r.store.Peek(key)
	indexed, _ := r.store.Peek(index.Ops[0].Key)
	record, batch, err = rolelease.MarkStored(key, entry, stored, indexed, strings.Repeat("b", 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Apply(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	if err := r.e.wake(t.Context(), r.gen.state, key); err != nil {
		t.Fatal(err)
	}
	entry, _ = r.store.Peek(key)
	record, err = admission(entry)
	if err != nil {
		t.Fatal(err)
	}
	return r, key, record, &copy
}

func TestPendingDrainLostRecordKeepsMissingOriginalPending(t *testing.T) {
	for _, kind := range []rolelease.CallerKind{rolelease.CallerSession, rolelease.CallerDispatch, rolelease.CallerDaemon} {
		t.Run(string(kind), func(t *testing.T) {
			r, key, record, _ := pendingTestTrustedSend(t, kind, false)
			entry, _ := r.store.Peek(key)
			r.clock.now = record.CreatedAt.Add(rolelease.OldRecordAge)
			_, ended, err := rolelease.EndRecord(key, entry, pendingTestCopies(t, r, record), r.clock.now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.store.Apply(t.Context(), ended); err != nil {
				t.Fatal(err)
			}
			entry, _ = r.store.Peek(key)
			read, err := r.e.leaseRead(t.Context(), 1, testRole)
			if err != nil {
				t.Fatal(err)
			}
			owed, err := rolelease.DecideOwed(read, key, entry, rolelease.PrefixScan{}, testStream)
			if err != nil || owed.Step != rolelease.OwedInstall || owed.Write == nil {
				t.Fatalf("owed=%+v err=%v", owed, err)
			}
			if _, err := r.store.Apply(t.Context(), *owed.Write); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key))
				if kind == rolelease.CallerDaemon {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "original storage time") {
					t.Fatalf("missing original storage time=%v", err)
				}
			}
			wantNotices, wantPending := 0, true
			if kind == rolelease.CallerDaemon {
				wantNotices, wantPending = 1, false
			}
			if len(r.journal.Markers()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != wantNotices || (pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil) != wantPending || len(r.journal.DataStores()) != 0 {
				t.Fatalf("missing original changed evidence: %+v", r.journal.Landed())
			}
			entry, _ = r.store.Peek(key)
			after, err := admission(entry)
			if err != nil || after.State != rolelease.SendEnded || after.Answer == nil || after.Answer.Reason != rolelease.ReasonLost {
				t.Fatalf("lost record=%+v err=%v", after, err)
			}
		})
	}
}

func TestPendingDrainOpenLostRecordStoresMarkerButHoldsNotice(t *testing.T) {
	r, key, record, _ := pendingTestTrustedSend(t, rolelease.CallerSession, false)
	openValue, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := r.store.Peek(key)
	r.clock.now = record.CreatedAt.Add(rolelease.OldRecordAge)
	_, ended, err := rolelease.EndRecord(key, entry, pendingTestCopies(t, r, record), r.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Apply(t.Context(), ended); err != nil {
		t.Fatal(err)
	}
	entry, _ = r.store.Peek(key)
	read, err := r.e.leaseRead(t.Context(), 1, testRole)
	if err != nil {
		t.Fatal(err)
	}
	owed, err := rolelease.DecideOwed(read, key, entry, rolelease.PrefixScan{}, testStream)
	if err != nil || owed.Step != rolelease.OwedInstall || owed.Write == nil {
		t.Fatalf("owed=%+v err=%v", owed, err)
	}
	if _, err := r.store.Apply(t.Context(), *owed.Write); err != nil {
		t.Fatal(err)
	}
	r.store.Put(key, openValue)
	if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
		t.Fatal(err)
	}
	if len(r.journal.Markers()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
		t.Fatal("open loss published a sender notice or skipped its marker")
	}
}

func TestPendingDrainStoresItsOwnLostMarkerBesideAnEarlierSends(t *testing.T) {
	r, key, record, _ := pendingTestTrustedSend(t, rolelease.CallerDaemon, false)
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := rolelease.GapMarker(testRole, "INFRA", rolelease.PendingNotice{
		PublicationID: record.PublicationID, Digest: digest.String(), Reason: rolelease.NoticeLost,
		Nonce: strings.Repeat("a", 32), EvidenceStreamID: testStream,
	})
	if err != nil {
		t.Fatal(err)
	}
	earlier, err = rolelease.BindRoleGapPredecessor(earlier, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.mail.NextStoredAt(record.CreatedAt.Add(-time.Hour))
	if _, err := r.mail.Publish(t.Context(), earlier); err != nil {
		t.Fatal(err)
	}
	r.clock.now = record.CreatedAt.Add(rolelease.OldRecordAge)
	entry, _ := r.store.Peek(key)
	_, ended, err := rolelease.EndRecord(key, entry, pendingTestCopies(t, r, record), r.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Apply(t.Context(), ended); err != nil {
		t.Fatal(err)
	}
	r.mail.NextStoredAt(r.clock.now)
	if _, err := r.e.finishOwed(t.Context(), r.gen.state, key, unreadPendingStart); err != nil {
		t.Fatal(err)
	}
	markers := r.mail.Stored()
	if len(markers) != 2 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
		t.Fatalf("help with no start read took an earlier send's marker: %+v", markers)
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	entry, _ = r.store.Peek(key)
	after, err := admission(entry)
	if err != nil || after.Decision == nil || after.Decision.Owed || after.Decision.Evidence == nil || after.Decision.Evidence.Sequence != markers[1].Sequence {
		t.Fatalf("loss evidence=%+v err=%v", after.Decision, err)
	}
	if pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil || len(r.mail.Stored()) != 2 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 {
		t.Fatalf("own lost marker did not finish the loss once: %+v", r.journal.Landed())
	}
}

func TestPendingDrainRefusalRoutesDispatchAndUnaddressedSenders(t *testing.T) {
	t.Run("dispatch", func(t *testing.T) {
		r, key, record, copy := pendingTestTrustedSend(t, rolelease.CallerDispatch, true)
		read, err := r.e.leaseRead(t.Context(), 1, testRole)
		if err != nil {
			t.Fatal(err)
		}
		scope, err := (rolelease.ReadCaller{Projects: []string{"INFRA"}}).Scope()
		if err != nil {
			t.Fatal(err)
		}
		scan, err := rolelease.NewPrefixScan(pendingTestLease(t, r), "INFRA", copy.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		decision, err := rolelease.DecideRefusal(read, rolelease.RefusalRequest{Receipt: rolelease.ReceiptRequest{
			Session: "ses_holder", ClientInstanceID: "holder-process", Pair: rolelease.Pair{Generation: 1, Count: 4}, Scope: scope,
			Project: "INFRA", PublicationID: record.PublicationID, Sequence: copy.Sequence,
		}, Reason: "unsupported_input"}, rolelease.CopyEvidence{Stored: copy, Record: &record}, scan)
		if err != nil || decision.Write == nil {
			t.Fatalf("refusal=%+v err=%v", decision, err)
		}
		if _, err := r.store.Apply(t.Context(), *decision.Write); err != nil {
			t.Fatal(err)
		}
		if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
			t.Fatalf("dispatch refusal=%v", err)
		}
		state := pendingTestLease(t, r).Active.Projects["INFRA"]
		if state.Pending != nil || state.Handled != copy.Sequence || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 {
			t.Fatalf("dispatch refusal state=%+v journal=%+v", state, r.journal.Landed())
		}
		deadSubject, err := native.RoleDeadLetterSubject("INFRA", "reviewer")
		if err != nil {
			t.Fatal(err)
		}
		foundLetter := false
		for _, stored := range r.notes.Stored() {
			if stored.Subject != deadSubject {
				continue
			}
			letter, err := native.DecodeDeadLetter(stored.Body)
			if err != nil {
				t.Fatal(err)
			}
			wantRouting := native.DeadLetterSenderRouting{Kind: "dispatch", Subject: "notifications.envoy.kept.expired.INFRA.reviewer"}
			if letter.SenderRouting != wantRouting {
				t.Fatalf("dispatch dead letter routing=%+v want=%+v", letter.SenderRouting, wantRouting)
			}
			foundLetter = true
		}
		if !foundLetter {
			t.Fatal("dispatch refusal stored no dead letter")
		}
		storedNotice := pendingTestNotice(t, r)
		var expiry struct {
			FinalReason string `json:"final_reason"`
		}
		if err := json.Unmarshal(storedNotice.Body, &expiry); err != nil || storedNotice.Subject != "notifications.envoy.kept.expired.INFRA.reviewer" || expiry.FinalReason != "recipient_refused" {
			t.Fatalf("dispatch refusal notice=%+v body=%+v err=%v", storedNotice, expiry, err)
		}
	})
	t.Run("unaddressed-operator", func(t *testing.T) {
		r, key, record, copy := pendingTestTrustedSend(t, rolelease.CallerOperator, true)
		read, err := r.e.leaseRead(t.Context(), 1, testRole)
		if err != nil {
			t.Fatal(err)
		}
		scope, err := (rolelease.ReadCaller{Projects: []string{"INFRA"}}).Scope()
		if err != nil {
			t.Fatal(err)
		}
		scan, err := rolelease.NewPrefixScan(pendingTestLease(t, r), "INFRA", copy.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		decision, err := rolelease.DecideRefusal(read, rolelease.RefusalRequest{Receipt: rolelease.ReceiptRequest{
			Session: "ses_holder", ClientInstanceID: "holder-process", Pair: rolelease.Pair{Generation: 1, Count: 4}, Scope: scope,
			Project: "INFRA", PublicationID: record.PublicationID, Sequence: copy.Sequence,
		}, Reason: "unsupported_input"}, rolelease.CopyEvidence{Stored: copy, Record: &record}, scan)
		if err != nil || decision.Write == nil {
			t.Fatalf("refusal=%+v err=%v", decision, err)
		}
		if _, err := r.store.Apply(t.Context(), *decision.Write); err != nil {
			t.Fatal(err)
		}
		if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
			t.Fatalf("unaddressed refusal=%v", err)
		}
		state := pendingTestLease(t, r).Active.Projects["INFRA"]
		if state.Pending != nil || state.Handled != copy.Sequence || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
			t.Fatalf("unaddressed refusal state=%+v journal=%+v", state, r.journal.Landed())
		}
		deadSubject, err := native.RoleDeadLetterSubject("INFRA", "reviewer")
		if err != nil {
			t.Fatal(err)
		}
		foundLetter := false
		for _, stored := range r.notes.Stored() {
			if stored.Subject != deadSubject {
				continue
			}
			letter, err := native.DecodeDeadLetter(stored.Body)
			if err != nil {
				t.Fatal(err)
			}
			wantRouting := native.DeadLetterSenderRouting{Kind: native.DeadLetterUnknownKind}
			if letter.SenderRouting != wantRouting {
				t.Fatalf("unaddressed dead letter routing=%+v want=%+v", letter.SenderRouting, wantRouting)
			}
			foundLetter = true
		}
		if !foundLetter {
			t.Fatal("unaddressed refusal stored no dead letter")
		}
	})
}

func TestPendingDrainLostConvertedActionResumesEveryStage(t *testing.T) {
	for _, stage := range []rolelease.WriteKind{rolelease.WriteLossMarker, rolelease.WriteSenderNotice, rolelease.WritePendingSlot} {
		t.Run(string(stage), func(t *testing.T) {
			r, key, record, _ := pendingTestTrustedSend(t, rolelease.CallerSession, false)
			record.Path = rolelease.PathAction
			record.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: "notifications.envoy.kept.role.INFRA.reviewer",
				Envelope: record.Message, MessageID: "original-keep", Mode: rolelease.ModeOrdinary}
			record.Message = ""
			record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
			record.Converted = true
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
			if err != nil {
				t.Fatal(err)
			}
			r.store.Put(key, value)
			entry, _ := r.store.Peek(key)
			r.clock.now = record.CreatedAt.Add(rolelease.OldRecordAge)
			_, ended, err := rolelease.EndRecord(key, entry, pendingTestCopies(t, r, record), r.clock.now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.store.Apply(t.Context(), ended); err != nil {
				t.Fatal(err)
			}
			entry, _ = r.store.Peek(key)
			read, err := r.e.leaseRead(t.Context(), 1, testRole)
			if err != nil {
				t.Fatal(err)
			}
			owed, err := rolelease.DecideOwed(read, key, entry, rolelease.PrefixScan{}, testStream)
			if err != nil || owed.Step != rolelease.OwedInstall || owed.Write == nil {
				t.Fatalf("owed=%+v err=%v", owed, err)
			}
			if _, err := r.store.Apply(t.Context(), *owed.Write); err != nil {
				t.Fatal(err)
			}
			crashed := false
			stop := func(kind rolelease.WriteKind) error {
				if kind == stage && !crashed {
					crashed = true
					return errPendingCrash
				}
				return nil
			}
			r.e.cfg.Store = pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
				for _, kind := range batch.Kinds {
					if err := stop(kind); err != nil {
						return err
					}
				}
				return nil
			}}
			wrap := func(mailbox Mailbox) Mailbox {
				return pendingTestMailbox{Mailbox: mailbox, after: func(p rolelease.Publish) error { return stop(p.Kind) }}
			}
			r.e.cfg.Mailbox, r.e.cfg.Notifications = wrap(r.mail), wrap(r.notes)
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); !errors.Is(err, errPendingCrash) {
				t.Fatalf("interruption=%v", err)
			}
			r.e.cfg.Store, r.e.cfg.Mailbox, r.e.cfg.Notifications = r.store, r.mail, r.notes
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
				t.Fatal(err)
			}
			stored := pendingTestNotice(t, r)
			letter, err := rolenotice.DecodeSenderNotice(stored.Subject, stored.Body)
			if err != nil || letter.SourceEventID != "trusted-event" || letter.ReadState == nil || *letter.ReadState != "unknown" || !strings.Contains(letter.PayloadSummary, "lost") {
				t.Fatalf("lost notice=%+v err=%v", letter, err)
			}
			if len(r.journal.Markers()) != 1 || len(r.journal.DataStores()) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil {
				t.Fatalf("lost evidence=%+v", r.journal.Landed())
			}
			entry, _ = r.store.Peek(key)
			after, err := admission(entry)
			if err != nil || after.State != rolelease.SendEnded || after.Answer == nil || after.Answer.Reason != rolelease.ReasonLost || !after.CreatedAt.Equal(record.CreatedAt) {
				t.Fatalf("lost answer=%+v err=%v", after, err)
			}
		})
	}
}

func TestPendingDrainAttemptEndPreventsNextDurableStage(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(fmt.Sprint(refusal), func(t *testing.T) {
			r := newPendingTestRig(t, refusal)
			r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, after: func(p rolelease.Publish) error {
				if p.Kind == rolelease.WriteDeadLetter || p.Kind == rolelease.WriteSenderNotice {
					r.cancel()
				}
				return nil
			}}
			if err := pendingTestRun(t, r); !errors.Is(err, context.Canceled) {
				t.Fatalf("ended attempt=%v", err)
			}
			if pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
				t.Fatal("ended attempt cleared pending slot")
			}
			_, record := r.record(t)
			if record.State != rolelease.SendStored {
				t.Fatal("ended attempt settled admission")
			}
		})
	}
}

func TestPendingDrainRetriesLeaseConflictAndLostAnswer(t *testing.T) {
	for _, lostAnswer := range []bool{false, true} {
		t.Run(fmt.Sprint(lostAnswer), func(t *testing.T) {
			r := newPendingTestRig(t, true)
			_, original := r.record(t)
			conflicted := false
			r.store.beforeApply = func(batch rolelease.Batch) error {
				if slices.Contains(batch.Kinds, rolelease.WriteRefusalMove) && !conflicted {
					conflicted = true
					if lostAnswer {
						r.store.LoseNextAnswer()
					} else {
						lease := pendingTestLease(t, r)
						lease.Active.Pair.Count++
						lease.Active.Holder.Session = "ses_successor"
						putEngineLease(t, r, lease)
					}
				}
				return nil
			}
			if err := pendingTestRun(t, r); err != nil {
				t.Fatal(err)
			}
			if !conflicted {
				t.Fatal("CAS interruption not reached")
			}
			pendingTestComplete(t, r, true, original)
		})
	}
}

func TestPendingDrainHelpResolvesInstalledSlotWithoutSendingHeldNotice(t *testing.T) {
	r := newPendingTestRig(t, true)
	progressed, err := r.e.drainPendingSlot(t.Context(), r.gen.state, testRole, "INFRA", unreadPendingStart)
	if err != nil || !progressed {
		t.Fatalf("receipt help progressed=%t err=%v", progressed, err)
	}
	state := pendingTestLease(t, r).Active.Projects["INFRA"]
	if state.Handled != 1 || state.Pending == nil || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
		t.Fatalf("receipt help state=%+v journal=%+v", state, r.journal.Landed())
	}
	progressed, err = r.e.drainPendingSlot(t.Context(), r.gen.state, testRole, "INFRA", unreadPendingStart)
	if err != nil || progressed {
		t.Fatalf("held receipt help progressed=%t err=%v", progressed, err)
	}
	if err := pendingTestRun(t, r); err != nil {
		t.Fatal(err)
	}
	pendingTestNotice(t, r)
}

func TestPendingDrainDuplicateNoticeAnswerUsesLeaderCopy(t *testing.T) {
	r := newPendingTestRig(t, true)
	_, original := r.record(t)
	nonce := pendingTestLease(t, r).Active.Projects["INFRA"].Pending.Refusal.Nonce
	concurrent := false
	r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, before: func(p rolelease.Publish) error {
		if p.Kind == rolelease.WriteSenderNotice && !concurrent {
			concurrent = true
			_, err := r.notes.Publish(t.Context(), p)
			return err
		}
		return nil
	}}
	if err := pendingTestRun(t, r); err != nil {
		t.Fatal(err)
	}
	stored := pendingTestNotice(t, r)
	if !concurrent || stored.MsgID != rolelease.NoticeMsgID(original.PublicationID, nonce) {
		t.Fatalf("duplicate notice=%+v concurrent=%t", stored, concurrent)
	}
	pendingTestComplete(t, r, true, original)
}

func TestPendingDrainRestoredCopyKeepsOriginalDeadLetterIdentity(t *testing.T) {
	cases := []struct {
		name              string
		recovered         bool
		recorded          bool
		evidenceForeignDL bool
	}{
		{name: "restored/unrecorded"},
		{name: "restored/recorded", recorded: true},
		{name: "recovery-evidence/unrecorded", recovered: true},
		{name: "recovery-evidence/recorded", recovered: true, recorded: true},
		{name: "recovery-evidence/evidence-coordinates-foreign", recovered: true, evidenceForeignDL: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newPendingTestRig(t, true)
			_, original := r.record(t)
			refusal := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending.Refusal
			deadSubject, err := native.RoleDeadLetterSubject("INFRA", "reviewer")
			if err != nil {
				t.Fatal(err)
			}
			in := rolelease.DeadLetterInput{Role: testRole, Project: "INFRA", Refusal: refusal, Routing: native.DeadLetterSenderRouting{SessionID: testSession, Subject: "notifications.envoy.kept.session.INFRA.ses_02sender"}}
			if tc.recorded {
				publish, err := rolelease.RefusalDeadLetter(in, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.notes.Publish(t.Context(), publish); err != nil {
					t.Fatal(err)
				}
			}
			newStream := strings.Repeat("f", 32)
			if !tc.recovered {
				r.mail.Restore(r.mail.Cut(), newStream)
			}
			wantHandled := refusal.Sequence
			if tc.recovered {
				original.Path = rolelease.PathAction
				original.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: "notifications.envoy.kept.role.INFRA.reviewer",
					Envelope: string(r.request.Envelope), MessageID: "original-keep", Mode: rolelease.ModeOrdinary}
				original.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
				original.Converted, original.Source = true, nil
				pendingTestPutRecord(t, r, original)
				r.mail.Recreate(newStream)
				r.mail.NextStoredAt(r.clock.now)
				if _, err := r.mail.Publish(t.Context(), rolelease.NewPublish(rolelease.WriteExpiryMarker, "notifications.agent.ses_other", "another-copy", nil, []byte(`{"other":true}`))); err != nil {
					t.Fatal(err)
				}
				actions := pendingTestRecover(t, r)
				if want := []rolelease.RecoveryAction{rolelease.RecoverEvidence, rolelease.RecoverEvidenceSlot, rolelease.RecoverReady}; !slices.Equal(actions, want) {
					t.Fatalf("recovery actions=%v want=%v", actions, want)
				}
				evidence := pendingTestLease(t, r).Active.Projects["INFRA"].Pending.Refusal
				want := refusal
				want.Evidence = rolelease.StreamPosition{StreamID: newStream, Sequence: 2}
				if *evidence != want {
					t.Fatalf("recovery refusal=%+v want=%+v", evidence, want)
				}
				wantHandled = 2
				_, original = r.record(t)
			}
			if tc.evidenceForeignDL {
				beforeState := pendingTestLease(t, r).Active.Projects["INFRA"]
				wrongIn := in
				wrongIn.Refusal.StreamID = newStream
				wrongIn.Refusal.Sequence = wantHandled
				wrong, err := rolelease.RefusalDeadLetter(wrongIn, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := native.DecodeDeadLetter(wrong.Body); err != nil {
					t.Fatalf("evidence-coordinates dead letter is invalid: %v", err)
				}
				ack, err := r.notes.Publish(t.Context(), wrong)
				if err != nil {
					t.Fatal(err)
				}
				held := false
				r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, before: func(p rolelease.Publish) error {
					if p.Kind != rolelease.WriteDeadLetter {
						return nil
					}
					if p.ExpectLastSubjectSequence == nil || *p.ExpectLastSubjectSequence != ack.Sequence {
						return fmt.Errorf("expected last sequence=%v want %d", p.ExpectLastSubjectSequence, ack.Sequence)
					}
					held = true
					return errPendingCrash
				}}
				if err := r.e.Pass(t.Context()); !errors.Is(err, errPendingCrash) || !held {
					t.Fatalf("evidence-coordinates dead letter err=%v held=%t", err, held)
				}
				_, afterHold := r.record(t)
				if state := pendingTestLease(t, r).Active.Projects["INFRA"]; !reflect.DeepEqual(state, beforeState) || !reflect.DeepEqual(afterHold, original) {
					t.Fatalf("evidence-coordinates dead letter moved or cleared refusal: state=%+v record=%+v", state, afterHold)
				}
				if len(r.journal.Of(rolelease.WriteRefusalMove, rolelease.WriteRefusalClear, rolelease.WriteSenderNotice)) != 0 || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 {
					t.Fatalf("evidence-coordinates dead letter allowed durable progress: %+v", r.journal.Landed())
				}
				r.e.cfg.Notifications = r.notes
			}
			before := len(r.journal.Of(rolelease.WriteDeadLetter))
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			var exact []rolelease.MailboxCopy
			for _, copy := range r.notes.Stored() {
				letter, err := native.DecodeDeadLetter(copy.Body)
				if err == nil && copy.Subject == deadSubject && letter.MailboxStreamID == testStream && letter.Identity.MailboxSubject == refusal.Subject && letter.Identity.MailboxSeq == refusal.Sequence && letter.Holder == "ses_holder" && letter.HolderGeneration == 1 && letter.HolderEpoch == 4 && letter.Reason == (native.DeadLetterReason{Kind: "unsupported_input"}) {
					exact = append(exact, copy)
				}
			}
			wantNew := 1
			if tc.recorded {
				wantNew = 0
			}
			if len(exact) != 1 || len(r.journal.Of(rolelease.WriteDeadLetter))-before != wantNew || len(r.journal.Of(rolelease.WriteRefusalMove)) != 1 || len(r.journal.Of(rolelease.WriteRefusalClear)) != 1 {
				t.Fatalf("restored refusal exact=%+v journal=%+v", exact, r.journal.Landed())
			}
			state := pendingTestLease(t, r).Active.Projects["INFRA"]
			_, record := r.record(t)
			settled := original
			settled.State = rolelease.SendSettled
			settled.Decision = pendingTestDecision(rolelease.PendingSlot{Refusal: &refusal})
			if state.Handled != wantHandled || state.Floor != 0 || state.Pending != nil || !reflect.DeepEqual(record, settled) || len(r.journal.Of(rolelease.WriteReceipt)) != 0 || len(r.journal.DataStores()) != 1 || r.charges != 1 {
				t.Fatalf("restored refusal state=%+v record=%+v", state, record)
			}
			pendingTestNotice(t, r)
			writes := len(r.journal.Landed())
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(r.journal.Landed()) != writes {
				t.Fatal("restored refusal progressed twice")
			}
		})
	}
}

func TestPendingDrainRecoveredExpiryReusesMarker(t *testing.T) {
	for _, tc := range []struct {
		name            string
		originalMissing bool
	}{
		{name: "lost-original", originalMissing: true},
		{name: "retained-marker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, key, record, copy := pendingTestTrustedSend(t, rolelease.CallerDaemon, true)
			if tc.originalMissing {
				envelope, _, err := rolelease.DecodeStoredRoleCopy(copy.Body)
				if err != nil {
					t.Fatal(err)
				}
				record.Path = rolelease.PathAction
				record.Action = &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: "notifications.envoy.kept.role.INFRA.reviewer",
					Envelope: string(envelope), MessageID: "original-keep", Mode: rolelease.ModeOrdinary}
				record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
				record.Converted, record.Source = true, nil
				value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
				if err != nil {
					t.Fatal(err)
				}
				r.store.Put(key, value)
			}
			read, err := r.e.leaseRead(t.Context(), 1, testRole)
			if err != nil {
				t.Fatal(err)
			}
			r.clock.now = r.clock.now.Add(rolelease.ExpiryWindow)
			expiry := pendingTestExpiry(t, r, read, *copy, record)
			if expiry.Write == nil || expiry.Notice == nil || expiry.Outcome != rolelease.ExpiryDecided {
				t.Fatalf("expiry=%+v", expiry)
			}
			committed := *expiry.Notice
			if committed.Reason != rolelease.NoticeExpired || committed.ReadState != rolelease.ReadUnread {
				t.Fatalf("committed expiry=%+v", committed)
			}
			if _, err := r.store.Apply(t.Context(), *expiry.Write); err != nil {
				t.Fatal(err)
			}
			if tc.originalMissing {
				if err := r.mail.Delete(copy.Sequence); err != nil {
					t.Fatal(err)
				}
			} else {
				r.e.cfg.Mailbox = pendingTestMailbox{Mailbox: r.mail, after: func(p rolelease.Publish) error {
					if p.Kind == rolelease.WriteExpiryMarker {
						return errPendingCrash
					}
					return nil
				}}
				if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); !errors.Is(err, errPendingCrash) {
					t.Fatalf("marker interruption=%v", err)
				}
				r.e.cfg.Mailbox = r.mail
			}
			newStream := strings.Repeat("f", 32)
			r.mail.Restore(r.mail.Cut(), newStream)
			want := []rolelease.RecoveryAction{rolelease.RecoverReady}
			if tc.originalMissing {
				want = []rolelease.RecoveryAction{rolelease.RecoverEvidence, rolelease.RecoverEvidenceSlot, rolelease.RecoverReady}
			}
			if actions := pendingTestRecover(t, r); !slices.Equal(actions, want) {
				t.Fatalf("recovery actions=%v want=%v", actions, want)
			}
			keyInfo, err := rolelease.ParseKey(key)
			if err != nil {
				t.Fatal(err)
			}
			keyInfo.Generation = 2
			key, err = rolelease.FormatKey(keyInfo)
			if err != nil {
				t.Fatal(err)
			}
			read, err = r.e.leaseRead(t.Context(), 2, testRole)
			if err != nil {
				t.Fatal(err)
			}
			recovered, err := read.Record()
			if err != nil {
				t.Fatal(err)
			}
			marker, err := r.mail.Last(t.Context(), copy.Subject)
			if err != nil {
				t.Fatal(err)
			}
			wantNotice := committed
			wantNotice.EvidenceStreamID = newStream
			wantMarkerStream, wantKind, wantCovered := testStream, native.GapKindExpired, "1"
			if tc.originalMissing {
				wantNotice.Sequence = marker.Sequence
				wantMarkerStream, wantKind, wantCovered = newStream, native.GapKindLost, ""
			}
			state := recovered.Lease.Active.Projects["INFRA"]
			if state.Pending == nil || state.Pending.Notice == nil || *state.Pending.Notice != wantNotice || state.Floor != wantNotice.Sequence {
				t.Fatalf("recovered expiry state=%+v want notice=%+v", state, wantNotice)
			}
			var markerNonce struct {
				Nonce string `json:"nonce"`
			}
			if err := json.Unmarshal(marker.Body, &markerNonce); err != nil {
				t.Fatal(err)
			}
			if marker.Sequence != 2 || marker.StreamID != newStream || marker.MsgID != "role-gap:"+copy.Digest.String()+":expired" ||
				pendingHeader(marker.Headers, native.HeaderMailboxStreamID) != wantMarkerStream ||
				pendingHeader(marker.Headers, native.HeaderGapKind) != wantKind ||
				pendingHeader(marker.Headers, native.HeaderGapSeq) != wantCovered || markerNonce.Nonce != committed.Nonce {
				t.Fatalf("recovered marker=%+v nonce=%s", marker, markerNonce.Nonce)
			}
			entry, err := r.store.Get(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			before, err := admission(entry)
			if err != nil {
				t.Fatal(err)
			}
			wantCopy := record.Copy
			if tc.originalMissing {
				wantCopy = &rolelease.StoredCopy{StreamID: newStream, Sequence: marker.Sequence, StoredAt: marker.StoredAt}
			}
			if before.State != rolelease.SendStored || before.ReadUnknown || !reflect.DeepEqual(before.Copy, wantCopy) {
				t.Fatalf("recovered admission=%+v want copy=%+v", before, wantCopy)
			}
			mailBefore := r.mail.Stored()
			if len(r.journal.Markers()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
				t.Fatalf("before drain journal=%+v", r.journal.Landed())
			}
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
				t.Fatalf("drain recovered expiry: %v", err)
			}
			stored := pendingTestNotice(t, r)
			var letter listenerwire.RoleLaneException
			if err := json.Unmarshal(stored.Body, &letter); err != nil {
				t.Fatal(err)
			}
			wantLetter := listenerwire.RoleLaneException{
				OriginalTopic: "notifications.role.INFRA.reviewer", EventID: "trusted-event", Reason: "expired",
				PayloadSummary: "original summary", Payload: `{"strict":"original"}`, DedupeKey: "original-key", Source: "agent",
			}
			if stored.Subject != "notifications.envoy.kept.daemon.INFRA.reviewer" ||
				stored.MsgID != "role-expired:trusted-publication:"+committed.Nonce ||
				pendingHeader(stored.Headers, native.HeaderPublicationDigest) != copy.Digest.String() || !reflect.DeepEqual(letter, wantLetter) {
				t.Fatalf("sender notice=%+v letter=%+v want=%+v", stored, letter, wantLetter)
			}
			read, err = r.e.leaseRead(t.Context(), 2, testRole)
			if err != nil {
				t.Fatal(err)
			}
			settledLease, err := read.Record()
			if err != nil {
				t.Fatal(err)
			}
			state = settledLease.Lease.Active.Projects["INFRA"]
			entry, err = r.store.Get(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			settled, err := admission(entry)
			if err != nil {
				t.Fatal(err)
			}
			wantSettled := before
			wantSettled.State = rolelease.SendSettled
			wantSettled.Decision = pendingTestDecision(rolelease.PendingSlot{Notice: &wantNotice})
			if state.Pending != nil || state.Handled != 0 || state.Floor != wantNotice.Sequence || !reflect.DeepEqual(settled, wantSettled) {
				t.Fatalf("after drain state=%+v admission=%+v want=%+v", state, settled, wantSettled)
			}
			if !reflect.DeepEqual(r.mail.Stored(), mailBefore) || len(r.journal.Markers()) != 1 ||
				len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 || len(r.journal.DataStores()) != 1 {
				t.Fatalf("drain replaced marker or duplicated delivery: %+v", r.journal.Landed())
			}
			writes := len(r.journal.Landed())
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
				t.Fatal(err)
			}
			if len(r.journal.Landed()) != writes {
				t.Fatal("completed recovered expiry wrote again")
			}
		})
	}
}

func TestPendingDrainRefusesMarkerOfAnotherCoordinateOrHistory(t *testing.T) {
	otherStream := strings.Repeat("f", 32)
	for _, tc := range []struct {
		name    string
		lost    bool
		covered uint64
		header  string
		restore bool
		fault   string
	}{
		{name: "lost-at-another-sequence", lost: true, covered: 1, header: testStream},
		{name: "expired-for-another-sequence", covered: 9, header: testStream},
		{name: "malformed-stored-history", covered: 1, header: "invalid/stream"},
		{name: "unreconciled-history", covered: 1, header: testStream, restore: true},
		{name: "another-publication-digest", covered: 1, header: testStream, fault: "digest"},
		{name: "another-marker-kind", covered: 1, header: testStream, fault: "kind"},
		{name: "malformed-marker-body", covered: 1, header: testStream, fault: "body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPendingTestRig(t, false)
			_, record := r.record(t)
			notice := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending.Notice
			digest, err := rolelease.RecordDigest(record)
			if err != nil {
				t.Fatal(err)
			}
			notice.Sequence, notice.EvidenceStreamID = tc.covered, tc.header
			if tc.lost {
				notice.Reason = rolelease.NoticeLost
			}
			marker, err := rolelease.GapMarker(testRole, "INFRA", notice)
			if err != nil {
				t.Fatal(err)
			}
			marker.MsgID = "role-gap:" + digest.String() + ":expired"
			for i, field := range marker.Headers {
				if field.Name == native.HeaderNatsMsgID {
					marker.Headers[i].Value = marker.MsgID
				}
			}
			marker, err = rolelease.BindRoleGapPredecessor(marker, record.Copy.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.fault {
			case "digest":
				for i, field := range marker.Headers {
					if field.Name == native.HeaderPublicationDigest {
						marker.Headers[i].Value = strings.Repeat("a", 64)
					}
				}
			case "kind":
				for i, field := range marker.Headers {
					if field.Name == native.HeaderGapKind {
						marker.Headers[i].Value = native.GapKindRetention
					}
				}
			case "body":
				marker.Body = []byte(`{"nonce":"invalid"}`)
			}
			if _, err := r.mail.Publish(t.Context(), marker); err != nil {
				t.Fatal(err)
			}
			if tc.restore {
				r.mail.Restore(r.mail.Cut(), otherStream)
			}
			before := len(r.journal.Landed())
			if err := pendingTestRun(t, r); !errors.Is(err, rolelease.ErrCopyUnverified) {
				t.Fatalf("marker of another decision=%v", err)
			}
			if len(r.journal.Landed()) != before || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
				t.Fatalf("marker of another decision made durable progress: %+v", r.journal.Landed())
			}
		})
	}
}

func TestPendingDrainFullMailboxKeepsMarkerAheadOfNotice(t *testing.T) {
	r := newPendingTestRig(t, false)
	_, original := r.record(t)
	r.mail.SetMaxBytes(r.mail.StoredBytes())
	if err := pendingTestRun(t, r); !errors.Is(err, rolelease.ErrStoreFull) {
		t.Fatalf("full mailbox=%v", err)
	}
	if len(r.journal.Markers()) != 0 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
		t.Fatal("full mailbox allowed notice or cleared pending slot")
	}
	r.mail.SetMaxBytes(0)
	if err := pendingTestRun(t, r); err != nil {
		t.Fatal(err)
	}
	pendingTestComplete(t, r, false, original)
}

func pendingTestImport(t *testing.T, r *engineRig, key string, record rolelease.SendRecord) rolelease.SendRecord {
	t.Helper()
	decision := rolelease.ImportDecision{
		OriginSubject: record.OriginSubject,
		Anchor:        rolelease.ImportAnchor{StreamID: testStream, Sequence: 9, StoredAt: r.clock.now.Add(-time.Hour)},
	}
	publish, err := decision.Copy(record, strings.Repeat("a", 32), testStream, 0)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.mail.Publish(t.Context(), publish)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := r.mail.Get(t.Context(), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	accepted := record
	accepted.Anchor = &decision.Anchor
	if decision.Group.Target, err = rolelease.VerifyRoleCopy(accepted, ack, copy); err != nil {
		t.Fatal(err)
	}
	imported, err := decision.ImportedRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	index, err := rolelease.IndexWrite(key, imported, decision.Group.Target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Apply(t.Context(), index); err != nil {
		t.Fatal(err)
	}
	return imported
}

func TestPendingDrainRoutesRetainedSourceWithoutWholeEnvelope(t *testing.T) {
	for _, imported := range []bool{false, true} {
		t.Run(fmt.Sprintf("imported=%t", imported), func(t *testing.T) {
			r := newEngineRig(t)
			putEngineLease(t, r, mutationLease(r, false))
			caller := rolelease.SendingCaller{Kind: rolelease.CallerOperator, Identity: "operator-one"}
			key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.SendKeyHash(caller, r.request.PublicationID)})
			if err != nil {
				t.Fatal(err)
			}
			_, record, _ := admitEngineSend(t, r.store, rolelease.CanonicalSend{
				PublicationID: r.request.PublicationID, OriginSubject: "notifications.role.INFRA.reviewer", StatedSender: testSession,
				SenderKind: rolelease.CallerOperator, Route: rolelease.RouteDirect, Caller: &caller, Role: testRole, Project: "INFRA",
				Envelope: r.request.Envelope, CreatedAt: r.clock.now,
			}, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
			r.mail.NextStoredAt(r.clock.now)
			if imported {
				key, err = rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.ImportedKeyHash(record.PublicationID)})
				if err != nil {
					t.Fatal(err)
				}
				record = pendingTestImport(t, r, key, record)
			}
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
			if err != nil {
				t.Fatal(err)
			}
			r.store.Put(key, value)
			entry, _ := r.store.Peek(key)
			if !imported {
				if condition := r.e.completeCanonical(t.Context(), r.gen.state, key, entry, record); condition != "" {
					t.Fatalf("complete retained-source record=%s", condition)
				}
			}
			entry, _ = r.store.Peek(key)
			record, err = admission(entry)
			if err != nil || record.Message != "" || record.Source == nil || record.Source.SourceSession != testSession || imported && (record.Caller != nil || record.Anchor == nil) {
				t.Fatalf("retained source setup=%+v err=%v", record, err)
			}
			copy, err := r.mail.Get(t.Context(), record.Copy.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			read, err := r.e.leaseRead(t.Context(), 1, testRole)
			if err != nil {
				t.Fatal(err)
			}
			r.clock.now = r.clock.now.Add(rolelease.ExpiryWindow)
			expiry := pendingTestExpiry(t, r, read, copy, record)
			if expiry.Write == nil {
				t.Fatalf("expiry=%+v", expiry)
			}
			if _, err := r.store.Apply(t.Context(), *expiry.Write); err != nil {
				t.Fatal(err)
			}
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", r.e.pendingStart(t.Context(), key)); err != nil {
				t.Fatal(err)
			}
			notice := pendingTestNotice(t, r)
			letter, err := rolenotice.DecodeSenderNotice(notice.Subject, notice.Body)
			if err != nil || notice.Subject != "notifications.envoy.kept.session.INFRA.ses_02sender" ||
				letter.SourceEventID != "e-1" || letter.Topic != "notifications.agent.ses_02sender" || !strings.Contains(letter.Payload, "a summary") {
				t.Fatalf("retained-source notice=%+v stored=%+v err=%v", letter, notice, err)
			}
			entry, _ = r.store.Peek(key)
			settled, err := admission(entry)
			if err != nil || settled.State != rolelease.SendSettled || settled.Decision == nil || settled.Decision.Owed || pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil {
				t.Fatalf("retained-source settlement=%+v err=%v", settled, err)
			}
		})
	}
}

func TestPendingDrainInstallsOwedDecisionOnPassAndReceiptHelp(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		for _, receiptHelp := range []bool{false, true} {
			t.Run(fmt.Sprintf("refusal=%t/receipt=%t", refusal, receiptHelp), func(t *testing.T) {
				r := newPendingTestRig(t, refusal)
				lease := pendingTestLease(t, r)
				state := lease.Active.Projects["INFRA"]
				slot := *state.Pending
				state.Pending, state.Floor = nil, 0
				lease.Active.Projects["INFRA"] = state
				putEngineLease(t, r, lease)
				_, record := r.record(t)
				record.Decision = pendingTestDecision(slot)
				record.Decision.Owed = true
				pendingTestPutRecord(t, r, record)
				if receiptHelp {
					caller := r.caller
					caller.Effective.Identity, caller.Effective.Session, caller.Effective.Process = "ses_holder", "ses_holder", "holder-process"
					copy, err := r.mail.Get(t.Context(), record.Copy.Sequence)
					if err != nil {
						t.Fatal(err)
					}
					request := mutationReceipt(copy)
					request.ClientInstanceID = "holder-process"
					answer, err := r.e.receipt(t.Context(), caller, testRole, request)
					if err != nil || answer.Credit || answer.Outcome == rolelease.ReceiptCommitted {
						t.Fatalf("owed receipt=%+v err=%v", answer, err)
					}
					if len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
						t.Fatal("receipt help bypassed the pass-start notice barrier")
					}
				}
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				_, settled := r.record(t)
				want := record
				want.State = rolelease.SendSettled
				want.Decision = pendingTestDecision(slot)
				if !reflect.DeepEqual(settled, want) || pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil || len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 {
					t.Fatalf("owed decision not discharged: record=%+v want=%+v", settled, want)
				}
			})
		}
	}
}

func TestPendingDrainClearsGoneSendWithoutInventingNotice(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		for _, replaced := range []bool{false, true} {
			t.Run(fmt.Sprintf("refusal=%t/replaced=%t", refusal, replaced), func(t *testing.T) {
				r := newPendingTestRig(t, refusal)
				entry, record := r.record(t)
				if replaced {
					record.State, record.Copy, record.Source = rolelease.SendRefused, nil, nil
					record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}
					record.AnsweredAt = r.clock.now
					pendingTestPutRecord(t, r, record)
				} else if _, err := r.store.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(entry.Key, entry.Revision))); err != nil {
					t.Fatal(err)
				}
				if err := r.e.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if pendingTestLease(t, r).Active.Projects["INFRA"].Pending != nil || len(r.journal.Of(rolelease.WriteSenderNotice, rolelease.WriteDeadLetter)) != 0 {
					t.Fatalf("gone send created sender evidence: %+v", r.journal.Landed())
				}
				if replaced {
					_, after := r.record(t)
					if !reflect.DeepEqual(after, record) {
						t.Fatalf("gone send overwrote replacement: %+v want=%+v", after, record)
					}
				}
			})
		}
	}
}
