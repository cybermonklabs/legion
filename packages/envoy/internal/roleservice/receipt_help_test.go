package roleservice

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func receiptHelpRig(t *testing.T) (*engineRig, rolelease.MailboxCopy, rolelease.MailboxCopy) {
	t.Helper()
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	_, refused := mutationCopy(t, r, "refused-copy", false)
	_, later := mutationCopy(t, r, "later-copy", false)
	mutationPendingRefusal(t, r, refused)
	return r, refused, later
}

func receiptHelpLifecycle(t *testing.T, r *engineRig, refused, later rolelease.MailboxCopy) {
	t.Helper()
	lease := mutationStoredLease(t, r)
	slot := lease.Active.Projects["INFRA"].Pending
	if slot == nil || slot.Refusal == nil || slot.Refusal.Sequence != refused.Sequence {
		t.Fatalf("pending refusal=%+v", slot)
	}
	key, err := slot.AdmissionKey(lease.Generation)
	if err != nil {
		t.Fatal(err)
	}
	leaseKey, err := lease.Key()
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := r.store.Peek(key)
	original, err := admission(entry)
	if err != nil || original.State != rolelease.SendStored || !original.WakePending {
		t.Fatalf("refused SEND before help=%+v,%v", original, err)
	}
	assertPending := func(wakePending bool) {
		t.Helper()
		state := mutationStoredLease(t, r).Active.Projects["INFRA"]
		entry, _ := r.store.Peek(key)
		record, err := admission(entry)
		if state.Handled != refused.Sequence || state.Floor != 0 || !reflect.DeepEqual(state.Pending, slot) ||
			err != nil || record.State != rolelease.SendStored || record.WakePending != wakePending || !reflect.DeepEqual(record.Copy, original.Copy) {
			t.Fatalf("pending refusal state=%+v SEND=%+v,%v", state, record, err)
		}
		if len(r.journal.Of(rolelease.WriteSenderNotice, rolelease.WriteRefusalClear, rolelease.WriteReceipt)) != 0 {
			t.Fatalf("pending refusal was passed: %+v", r.journal.Landed())
		}
	}
	d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(later))
	if err != nil || d.Outcome != rolelease.ReceiptRetry || d.Help != rolelease.HelpDrain || d.Credit || d.Write != nil || d.Position != 0 {
		t.Fatalf("partial receipt help=%+v,%v", d, err)
	}
	answer, ok := d.Answer(later.Sequence)
	if !ok || answer.Outcome != native.ReceiptOutcomeRetry || answer.ReceiptSeq != later.Sequence || answer.RetryAfterMs != 1000 || answer.Position != 0 {
		t.Fatalf("partial help retry answer=%+v,ok=%t", answer, ok)
	}
	assertPending(true)
	deadLetters := r.journal.Of(rolelease.WriteDeadLetter)
	if len(deadLetters) != 1 || len(r.journal.Of(rolelease.WriteRefusalMove)) != 1 {
		t.Fatalf("partial help journal=%+v", r.journal.Landed())
	}
	stored, err := r.notes.Get(t.Context(), deadLetters[0].Sequence)
	if err != nil {
		t.Fatal(err)
	}
	letter, err := native.DecodeDeadLetter(stored.Body)
	wantLetter := native.DeadLetter{
		Form:      native.DeadLetterFormRole,
		Identity:  native.DeadLetterCopyIdentity{MailboxSubject: refused.Subject, MailboxSeq: refused.Sequence},
		Recipient: native.DeadLetterRecipient{Project: "INFRA", Role: "reviewer"},
		DeadLetterHolder: &native.DeadLetterHolder{
			Holder: testSession, HolderGeneration: 1, HolderEpoch: 4,
		},
		MailboxStreamID: testStream,
		Reason:          native.DeadLetterReason{Kind: "unsupported_input"},
		SenderRouting:   native.DeadLetterSenderRouting{SessionID: testSession, Subject: "notifications.envoy.kept.session.INFRA.ses_02sender"},
	}
	if err != nil || stored.Subject != "notifications.envoy.deadletter.r.INFRA.reviewer" || !reflect.DeepEqual(letter, wantLetter) {
		t.Fatalf("stored dead letter=%+v copy=%+v want=%+v err=%v", letter, stored, wantLetter, err)
	}
	landed := r.journal.Landed()
	deadAt := slices.IndexFunc(landed, func(write leasetest.Landed) bool {
		return slices.Contains(write.Kinds, rolelease.WriteDeadLetter) && write.Sequence == stored.Sequence
	})
	moveAt := slices.IndexFunc(landed, func(write leasetest.Landed) bool {
		return slices.Contains(write.Kinds, rolelease.WriteRefusalMove)
	})
	if deadAt < 0 || moveAt <= deadAt {
		t.Fatalf("refusal moved before its dead letter: %+v", landed)
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPending(false)
	before := len(r.journal.Landed())
	d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(later))
	if err != nil || d.Outcome != rolelease.ReceiptRetry || d.Credit || d.Write != nil || len(r.journal.Landed()) != before {
		t.Fatalf("receipt crossed the pass-start barrier: %+v,%v journal=%+v", d, err, r.journal.Landed())
	}
	assertPending(false)
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	state := mutationStoredLease(t, r).Active.Projects["INFRA"]
	entry, _ = r.store.Peek(key)
	settled, err := admission(entry)
	wantSettled := original
	wantSettled.State, wantSettled.WakePending, wantSettled.WakeID = rolelease.SendSettled, false, ""
	wantSettled.Decision = pendingTestDecision(*slot)
	if err != nil || !reflect.DeepEqual(settled, wantSettled) || state.Pending != nil || state.Handled != refused.Sequence || state.Floor != 0 {
		t.Fatalf("later pass state=%+v SEND=%+v want=%+v err=%v", state, settled, wantSettled, err)
	}
	clears := r.journal.Of(rolelease.WriteRefusalClear)
	if len(clears) != 1 || !slices.Contains(clears[0].Keys, leaseKey) || !slices.Contains(clears[0].Keys, key) {
		t.Fatalf("refusal clear and SEND settlement were not atomic: %+v", clears)
	}
	notices := r.journal.Of(rolelease.WriteSenderNotice)
	if len(notices) != 1 || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteRefusalMove)) != 1 || len(r.journal.Of(rolelease.WriteReceipt)) != 0 {
		t.Fatalf("completed refusal journal=%+v", r.journal.Landed())
	}
	notice := pendingTestNotice(t, r)
	noticeID := rolelease.NoticeMsgID(refused.PublicationID, slot.Refusal.Nonce)
	if notice.Subject != "notifications.envoy.kept.session.INFRA.ses_02sender" || notice.MsgID != noticeID ||
		notices[0].Sequence != notice.Sequence || notices[0].Subject != notice.Subject || notices[0].MsgID != notice.MsgID {
		t.Fatalf("stored sender notice=%+v journal=%+v", notice, notices)
	}
	envelope, err := rolenotice.DecodeSenderNotice(notice.Subject, notice.Body)
	wantOriginal := contracts.EnvelopeOriginalCopy{StreamID: testStream, Sequence: int64(refused.Sequence)}
	if err != nil || envelope.EventID != noticeID || envelope.DedupeKey != noticeID || envelope.Source != "envoy" ||
		envelope.SourceEventID != "e-1" || envelope.Topic != "notifications.agent.ses_02sender" || envelope.OriginalCopy != wantOriginal {
		t.Fatalf("sender notice envelope=%+v,%v", envelope, err)
	}
	reason, err := rolenotice.SenderNoticeReason(notice.Subject, notice.Body)
	if err != nil || reason != rolenotice.RecipientRefused {
		t.Fatalf("sender notice reason=%s,%v", reason, err)
	}
	landed = r.journal.Landed()
	noticeAt := slices.IndexFunc(landed, func(write leasetest.Landed) bool {
		return slices.Contains(write.Kinds, rolelease.WriteSenderNotice)
	})
	clearAt := slices.IndexFunc(landed, func(write leasetest.Landed) bool {
		return slices.Contains(write.Kinds, rolelease.WriteRefusalClear)
	})
	if noticeAt <= moveAt || clearAt <= noticeAt {
		t.Fatalf("refusal notice and clear order=%+v", landed)
	}
	d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(later))
	if err != nil || d.Outcome != rolelease.ReceiptCommitted || !d.Credit || d.Position != later.Sequence {
		t.Fatalf("later receipt after refusal completion=%+v,%v", d, err)
	}
	state = mutationStoredLease(t, r).Active.Projects["INFRA"]
	if state.Handled != later.Sequence || state.Pending != nil || len(r.journal.Of(rolelease.WriteReceipt)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 {
		t.Fatalf("committed later receipt state=%+v journal=%+v", state, r.journal.Landed())
	}
	before = len(r.journal.Landed())
	d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(later))
	if err != nil || d.Outcome != rolelease.ReceiptSettled || d.Credit || d.Write != nil || d.Position != later.Sequence || len(r.journal.Landed()) != before {
		t.Fatalf("repeated later receipt=%+v,%v journal=%+v", d, err, r.journal.Landed())
	}
	d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(refused))
	if err != nil || d.Outcome != rolelease.ReceiptSettled || d.Credit || d.Write != nil || d.Position != later.Sequence || len(r.journal.Landed()) != before {
		t.Fatalf("refused receipt after completion=%+v,%v journal=%+v", d, err, r.journal.Landed())
	}
	if len(r.journal.Of(rolelease.WriteReceipt)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 || len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 {
		t.Fatalf("repeated receipts duplicated writes: %+v", r.journal.Landed())
	}
}

func TestMutationReceiptHelpDrainCommitsLaterReceipt(t *testing.T) {
	r, refused, later := receiptHelpRig(t)
	receiptHelpLifecycle(t, r, refused, later)
}

func TestMutationReceiptHelpDrainFailureIsNotProgress(t *testing.T) {
	for _, mode := range []string{"notifications-full", "lease-full", "dead-letter-failed", "move-unknown", "canceled", "attempt-ended", "generation-ended"} {
		t.Run(mode, func(t *testing.T) {
			r, refused, later := receiptHelpRig(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var wantErr error
			wantHandled, wantLetters := uint64(0), 0
			switch mode {
			case "notifications-full":
				r.notes.SetMaxBytes(1)
			case "lease-full":
				wantLetters = 1
				r.store.SetMaxBytes(r.store.StoredBytes())
			case "dead-letter-failed":
				wantErr = errPendingCrash
				r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, before: func(rolelease.Publish) error { return errPendingCrash }}
			case "move-unknown":
				wantErr = errPendingCrash
				wantHandled, wantLetters = refused.Sequence, 1
				r.e.cfg.Store = pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
					if slices.Contains(batch.Kinds, rolelease.WriteRefusalMove) {
						return errPendingCrash
					}
					return nil
				}}
			case "canceled":
				wantErr = context.Canceled
				r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, before: func(rolelease.Publish) error {
					cancel()
					return ctx.Err()
				}}
			case "attempt-ended":
				wantErr = context.Canceled
				r.gen.beforeRight = r.cancel
			case "generation-ended":
				wantErr = ErrUnavailable
				r.gen.beforeRight = func() { r.gen.ended = true }
			}
			d, err := r.e.receipt(ctx, r.caller, testRole, mutationReceipt(later))
			if !errors.Is(err, wantErr) || d.Outcome != rolelease.ReceiptRetry || d.Credit || d.Write != nil {
				t.Fatalf("failed help=%+v,%v", d, err)
			}
			answer, ok := d.Answer(later.Sequence)
			if !ok || answer.ReceiptSeq != later.Sequence || answer.RetryAfterMs != 1000 || answer.Position != 0 {
				t.Fatalf("failed help retry answer=%+v,ok=%t", answer, ok)
			}
			state := mutationStoredLease(t, r).Active.Projects["INFRA"]
			if state.Handled != wantHandled || state.Pending == nil || len(r.journal.Of(rolelease.WriteDeadLetter)) != wantLetters || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || len(r.journal.Of(rolelease.WriteReceipt)) != 0 {
				t.Fatalf("failed help state=%+v journal=%+v", state, r.journal.Landed())
			}
			if mode == "attempt-ended" || mode == "generation-ended" {
				return
			}
			r.notes.SetMaxBytes(0)
			r.store.SetMaxBytes(0)
			r.e.cfg.Store, r.e.cfg.Notifications = r.store, r.notes
			receiptHelpLifecycle(t, r, refused, later)
		})
	}
}

func TestMutationReceiptHelpDrainPreservesPassStartWakeBarrier(t *testing.T) {
	r := newEngineRig(t)
	putEngineLease(t, r, mutationLease(r, true))
	key, copy := mutationCopy(t, r, "wake-held-refusal", false)
	mutationPendingRefusal(t, r, copy)
	d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
	if err != nil || d.Outcome != rolelease.ReceiptRetry || d.Credit {
		t.Fatalf("receipt help=%+v,%v", d, err)
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	entry, _ := r.store.Peek(key)
	record, err := admission(entry)
	if err != nil || record.WakePending || record.State != rolelease.SendStored || mutationStoredLease(t, r).Active.Projects["INFRA"].Pending == nil || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
		t.Fatalf("wake pass crossed the notice barrier: %+v,%v journal=%+v", record, err, r.journal.Landed())
	}
	d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
	if err != nil || d.Outcome != rolelease.ReceiptRetry || d.Credit || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
		t.Fatalf("receipt refreshed the pass start: %+v,%v", d, err)
	}
	if err := r.e.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	entry, _ = r.store.Peek(key)
	record, err = admission(entry)
	if err != nil || record.State != rolelease.SendSettled || mutationStoredLease(t, r).Active.Projects["INFRA"].Pending != nil || len(r.journal.Of(rolelease.WriteSenderNotice)) != 1 {
		t.Fatalf("later pass did not finish: %+v,%v journal=%+v", record, err, r.journal.Landed())
	}
	d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(copy))
	if err != nil || d.Outcome != rolelease.ReceiptSettled || d.Position != copy.Sequence || d.Credit || len(r.journal.Of(rolelease.WriteReceipt)) != 0 {
		t.Fatalf("refused receipt after the later pass=%+v,%v", d, err)
	}
}

func TestMutationReceiptHelpDrainRereadsHolderAndPair(t *testing.T) {
	for _, changed := range []string{"holder", "pair"} {
		t.Run(changed, func(t *testing.T) {
			r, refused, later := receiptHelpRig(t)
			want := rolelease.ReceiptOtherHolder
			if changed == "pair" {
				want = rolelease.ReceiptOtherPair
			}
			r.e.cfg.Store = pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
				if slices.Contains(batch.Kinds, rolelease.WriteRefusalMove) {
					lease := mutationStoredLease(t, r)
					if changed == "holder" {
						lease.Active.Holder.Session = "ses_successor"
					} else {
						lease.Active.Pair.Count++
					}
					putEngineLease(t, r, lease)
				}
				return nil
			}}
			d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(later))
			if err != nil || d.Outcome != want || d.Credit || d.Write != nil {
				t.Fatalf("receipt after %s change=%+v,%v", changed, d, err)
			}
			state := mutationStoredLease(t, r).Active.Projects["INFRA"]
			if state.Handled != refused.Sequence || state.Pending == nil || len(r.journal.Of(rolelease.WriteReceipt)) != 0 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
				t.Fatalf("old authority crossed the refusal: state=%+v journal=%+v", state, r.journal.Landed())
			}
		})
	}
}

func TestMutationReceiptHelpDrainChecksAuthorityAndCopyFirst(t *testing.T) {
	for _, mode := range []string{"other-holder", "other-pair", "hidden-project", "wrong-publication", "read-only"} {
		t.Run(mode, func(t *testing.T) {
			r, _, later := receiptHelpRig(t)
			req := mutationReceipt(later)
			want := rolelease.ReceiptNotOwed
			switch mode {
			case "other-holder":
				r.caller.Effective.Session = "ses_other"
				want = rolelease.ReceiptOtherHolder
			case "other-pair":
				req.Pair.Count++
				want = rolelease.ReceiptOtherPair
			case "hidden-project":
				r.caller.Effective.Scope.Projects = []string{"OTHER"}
			case "wrong-publication":
				req.PublicationID = "another-copy"
			case "read-only":
				r.caller.Effective.Scope.ReadOnly = true
				want = rolelease.ReceiptRetry
			}
			before := len(r.journal.Landed())
			d, err := r.e.receipt(t.Context(), r.caller, testRole, req)
			if d.Outcome != want || d.Credit || len(r.journal.Landed()) != before {
				t.Fatalf("%s receipt=%+v,%v journal=%+v", mode, d, err, r.journal.Landed())
			}
			if mode == "read-only" {
				var denied *RequestError
				if !errors.As(err, &denied) || denied.Status != 403 {
					t.Fatalf("read-only error=%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
