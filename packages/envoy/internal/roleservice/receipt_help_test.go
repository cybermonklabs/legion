package roleservice

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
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

func TestMutationReceiptHelpDrainCommitsLaterReceipt(t *testing.T) {
	r, refused, later := receiptHelpRig(t)
	d, err := r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(later))
	if err != nil || d.Outcome != rolelease.ReceiptCommitted || !d.Credit || d.Position != later.Sequence {
		t.Fatalf("later receipt=%+v,%v", d, err)
	}
	state := mutationStoredLease(t, r).Active.Projects["INFRA"]
	if state.Handled != later.Sequence || state.Pending == nil || state.Pending.Refusal == nil || state.Pending.Refusal.Sequence != refused.Sequence {
		t.Fatalf("committed state=%+v", state)
	}
	if len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || len(r.journal.Of(rolelease.WriteReceipt)) != 1 {
		t.Fatalf("journal=%+v", r.journal.Landed())
	}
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
			d, err = r.e.receipt(t.Context(), r.caller, testRole, mutationReceipt(later))
			if err != nil || d.Outcome != rolelease.ReceiptCommitted || !d.Credit || d.Position != later.Sequence {
				t.Fatalf("retried receipt=%+v,%v", d, err)
			}
			if len(r.journal.Of(rolelease.WriteDeadLetter)) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
				t.Fatalf("retried journal=%+v", r.journal.Landed())
			}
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
