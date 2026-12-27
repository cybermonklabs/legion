package roleservice

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type pendingAtomicObservedStore struct {
	rolelease.Bucket
	reads      map[string]int
	afterApply func(rolelease.Batch, error)
}

func (s pendingAtomicObservedStore) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	s.reads[key]++
	return s.Bucket.Get(ctx, key)
}

func (s pendingAtomicObservedStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	applied, err := s.Bucket.Apply(ctx, batch)
	if s.afterApply != nil {
		s.afterApply(batch, err)
	}
	return applied, err
}

func pendingAtomicClearBatch(t *testing.T, batch rolelease.Batch) bool {
	t.Helper()
	key, err := rolelease.LeaseKey(1, testRole)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range batch.Ops {
		if op.Key != key || op.Op != rolelease.OpUpdate {
			continue
		}
		lease, err := rolelease.DecodeLease(key, op.Value)
		if err != nil {
			t.Fatal(err)
		}
		return lease.Active != nil && lease.Active.Projects["INFRA"].Pending == nil
	}
	return false
}

func pendingAtomicState(t *testing.T, r *engineRig, slot rolelease.PendingSlot, original rolelease.SendRecord, cleared bool) {
	t.Helper()
	state := pendingTestLease(t, r).Active.Projects["INFRA"]
	if cleared {
		if state.Pending != nil {
			t.Fatalf("cleared batch retained pending slot: %+v", state.Pending)
		}
		original.State = rolelease.SendSettled
		original.Decision = pendingTestDecision(slot)
	} else if !reflect.DeepEqual(state.Pending, &slot) {
		t.Fatalf("held pending slot=%+v want=%+v", state.Pending, slot)
	}
	_, record := r.record(t)
	if !reflect.DeepEqual(record, original) {
		t.Fatalf("durable SEND=%+v want=%+v; pending=%+v", record, original, state.Pending)
	}
}

func pendingAtomicRereads(t *testing.T, r *engineRig, reads map[string]int) {
	t.Helper()
	leaseKey, err := rolelease.LeaseKey(1, testRole)
	if err != nil {
		t.Fatal(err)
	}
	if reads[r.key(t)] == 0 || reads[leaseKey] == 0 {
		t.Fatalf("drain did not reread SEND and lease: %v", reads)
	}
}

func pendingAtomicCopiesUnchanged(t *testing.T, r *engineRig, mail, notes []rolelease.MailboxCopy) {
	t.Helper()
	if !reflect.DeepEqual(r.mail.Stored(), mail) || !reflect.DeepEqual(r.notes.Stored(), notes) {
		t.Fatalf("retry changed publications: mailbox=%+v want=%+v notifications=%+v want=%+v", r.mail.Stored(), mail, r.notes.Stored(), notes)
	}
}

func TestPendingDrainAtomicCrashBoundary(t *testing.T) {
	for _, reason := range []native.DeadLetterReason{{}, {Kind: "unsupported_input"}} {
		name := "expiry"
		if reason.Kind != "" {
			name = "recipient-refusal"
		}
		for _, boundary := range []string{"before", "after"} {
			t.Run(name+"/"+boundary, func(t *testing.T) {
				r := newPendingReasonTestRig(t, reason.Kind)
				_, original := r.record(t)
				slot := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending
				interrupted := false
				r.store.beforeApply = func(batch rolelease.Batch) error {
					if boundary == "before" && pendingAtomicClearBatch(t, batch) {
						interrupted = true
						return errPendingCrash
					}
					return nil
				}
				r.e.cfg.Store = pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
					if boundary == "after" && pendingAtomicClearBatch(t, batch) {
						interrupted = true
						return errPendingCrash
					}
					return nil
				}}
				if err := pendingTestRun(t, r); !errors.Is(err, errPendingCrash) || !interrupted {
					t.Fatalf("clear interruption=%v reached=%t", err, interrupted)
				}
				pendingAtomicState(t, r, slot, original, boundary == "after")
				pendingTestNotice(t, r)
				mail, notes := r.mail.Stored(), r.notes.Stored()
				r.store.beforeApply = nil
				r.e.cfg.Store = r.store
				if err := pendingTestRun(t, r); err != nil {
					t.Fatal(err)
				}
				pendingTestCompleteReason(t, r, reason, original)
				pendingAtomicCopiesUnchanged(t, r, mail, notes)
			})
		}
	}
}

func TestPendingDrainAtomicLostClearAnswer(t *testing.T) {
	for _, reason := range []native.DeadLetterReason{{}, {Kind: "unsupported_input"}} {
		name := "expiry"
		if reason.Kind != "" {
			name = "recipient-refusal"
		}
		t.Run(name, func(t *testing.T) {
			r := newPendingReasonTestRig(t, reason.Kind)
			_, original := r.record(t)
			slot := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending
			reads := map[string]int{}
			lost, observed := false, false
			var mail, notes []rolelease.MailboxCopy
			r.store.beforeApply = func(batch rolelease.Batch) error {
				if !pendingAtomicClearBatch(t, batch) {
					return nil
				}
				if lost {
					t.Fatal("lost clear answer caused another clear attempt")
				}
				lost = true
				mail, notes = r.mail.Stored(), r.notes.Stored()
				r.store.LoseNextAnswer()
				return nil
			}
			r.e.cfg.Store = pendingAtomicObservedStore{Bucket: r.store, reads: reads, afterApply: func(batch rolelease.Batch, err error) {
				if !pendingAtomicClearBatch(t, batch) {
					return
				}
				if !errors.Is(err, rolelease.ErrAnswerLost) {
					t.Fatalf("clear answer=%v want ErrAnswerLost", err)
				}
				observed = true
				pendingAtomicState(t, r, slot, original, true)
				clear(reads)
			}}
			if err := pendingTestRun(t, r); err != nil {
				t.Fatal(err)
			}
			if !lost || !observed {
				t.Fatalf("lost clear answer not reached: armed=%t observed=%t", lost, observed)
			}
			pendingAtomicRereads(t, r, reads)
			r.store.beforeApply = nil
			pendingTestCompleteReason(t, r, reason, original)
			pendingAtomicCopiesUnchanged(t, r, mail, notes)
		})
	}
}

func TestPendingDrainAtomicRevisionConflict(t *testing.T) {
	for _, reason := range []native.DeadLetterReason{{}, {Kind: "unsupported_input"}} {
		name := "expiry"
		if reason.Kind != "" {
			name = "recipient-refusal"
		}
		for _, changed := range []string{"SEND", "lease"} {
			t.Run(name+"/"+changed, func(t *testing.T) {
				r := newPendingReasonTestRig(t, reason.Kind)
				slot := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending
				reads := map[string]int{}
				injected, rejected := false, false
				var concurrentRecord rolelease.SendRecord
				var concurrentLease rolelease.Lease
				var sequence uint64
				r.store.beforeApply = func(batch rolelease.Batch) error {
					if !pendingAtomicClearBatch(t, batch) {
						return nil
					}
					if injected {
						return errPendingCrash
					}
					injected = true
					if changed == "SEND" {
						_, record := r.record(t)
						record.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: &rolelease.HolderSnapshot{
							Session: "ses_selected", Process: "selected-process", State: rolelease.HolderLive,
						}}
						record.ReadUnknown = true
						pendingTestPutRecord(t, r, record)
					} else {
						lease := pendingTestLease(t, r)
						lease.Active.Pair.Count++
						lease.Active.Holder.Session = "ses_successor"
						lease.Active.Holder.ClientInstanceID = "successor-process"
						state := lease.Active.Projects["INFRA"]
						state.ExposedThrough = 1
						lease.Active.Projects["INFRA"] = state
						putEngineLease(t, r, lease)
					}
					_, concurrentRecord = r.record(t)
					concurrentLease = pendingTestLease(t, r)
					sequence = r.store.LastSequence()
					return nil
				}
				r.e.cfg.Store = pendingAtomicObservedStore{Bucket: r.store, reads: reads, afterApply: func(batch rolelease.Batch, err error) {
					if !pendingAtomicClearBatch(t, batch) || rejected {
						return
					}
					if !errors.Is(err, rolelease.ErrConditionFailed) {
						t.Fatalf("stale %s clear answer=%v want ErrConditionFailed", changed, err)
					}
					rejected = true
					pendingAtomicState(t, r, slot, concurrentRecord, false)
					if !reflect.DeepEqual(pendingTestLease(t, r), concurrentLease) || r.store.LastSequence() != sequence {
						t.Fatalf("stale batch changed durable lease or sequence: lease=%+v want=%+v sequence=%d want=%d", pendingTestLease(t, r), concurrentLease, r.store.LastSequence(), sequence)
					}
					clear(reads)
				}}
				if err := pendingTestRun(t, r); !errors.Is(err, errPendingCrash) || !injected || !rejected {
					t.Fatalf("retry interruption=%v injected=%t rejected=%t", err, injected, rejected)
				}
				pendingAtomicRereads(t, r, reads)
				pendingAtomicState(t, r, slot, concurrentRecord, false)
				pendingTestNotice(t, r)
				mail, notes := r.mail.Stored(), r.notes.Stored()
				wantLease := pendingTestLease(t, r)
				state := wantLease.Active.Projects["INFRA"]
				state.Pending = nil
				wantLease.Active.Projects["INFRA"] = state
				committed := false
				r.store.beforeApply = nil
				r.e.cfg.Store = pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
					if pendingAtomicClearBatch(t, batch) {
						committed = true
						pendingAtomicState(t, r, slot, concurrentRecord, true)
					}
					return nil
				}}
				if err := pendingTestRun(t, r); err != nil {
					t.Fatal(err)
				}
				if !committed || !reflect.DeepEqual(pendingTestLease(t, r), wantLease) {
					t.Fatalf("retry lost concurrent lease fields: committed=%t lease=%+v want=%+v", committed, pendingTestLease(t, r), wantLease)
				}
				pendingTestCompleteReason(t, r, reason, concurrentRecord)
				pendingAtomicCopiesUnchanged(t, r, mail, notes)
			})
		}
	}
}

func TestPendingDrainAtomicFoundNoticeWaitsForWake(t *testing.T) {
	for _, reason := range []native.DeadLetterReason{{}, {Kind: "unsupported_input"}} {
		name := "expiry"
		if reason.Kind != "" {
			name = "recipient-refusal"
		}
		t.Run(name, func(t *testing.T) {
			r := newPendingReasonTestRig(t, reason.Kind)
			_, original := r.record(t)
			slot := *pendingTestLease(t, r).Active.Projects["INFRA"].Pending
			wakes := r.journal.Of(rolelease.WriteRoleWake)
			if len(wakes) != 1 || wakes[0].MsgID == "" {
				t.Fatalf("original wake=%+v", wakes)
			}
			wake, err := r.notes.Get(t.Context(), wakes[0].Sequence)
			if err != nil || wake.MsgID != wakes[0].MsgID || wake.Subject != bus.LegionWakeTopic || string(wake.Body) != `{"wake":true}` {
				t.Fatalf("original wake copy=%+v err=%v", wake, err)
			}
			interrupted := false
			r.store.beforeApply = func(batch rolelease.Batch) error {
				if pendingAtomicClearBatch(t, batch) {
					interrupted = true
					return errPendingCrash
				}
				return nil
			}
			if err := pendingTestRun(t, r); !errors.Is(err, errPendingCrash) || !interrupted {
				t.Fatalf("notice-before-clear interruption=%v reached=%t", err, interrupted)
			}
			r.store.beforeApply = nil
			pendingAtomicState(t, r, slot, original, false)
			pendingTestNotice(t, r)
			mail, notes := r.mail.Stored(), r.notes.Stored()
			clearStart := r.e.pendingStart(t.Context(), r.key(t))
			pending := original
			pending.WakePending, pending.WakeID = true, wake.MsgID
			pendingTestPutRecord(t, r, pending)
			heldStart := r.e.pendingStart(t.Context(), r.key(t))
			failWake, wakeAttempts := true, 0
			r.e.cfg.Notifications = pendingTestMailbox{Mailbox: r.notes, before: func(p rolelease.Publish) error {
				if p.Kind != rolelease.WriteRoleWake {
					return nil
				}
				wakeAttempts++
				if p.MsgID != wake.MsgID || p.Subject != wake.Subject || !reflect.DeepEqual(p.Body, wake.Body) {
					t.Fatalf("wake retry changed recorded publication: %+v want=%+v", p, wake)
				}
				if failWake {
					return errPendingCrash
				}
				return nil
			}}
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", clearStart); err != nil && !errors.Is(err, rolelease.ErrRecordState) {
				t.Fatal(err)
			}
			pendingAtomicState(t, r, slot, pending, false)
			if err := r.e.wake(t.Context(), r.gen.state, r.key(t)); !errors.Is(err, errPendingCrash) || wakeAttempts != 1 {
				t.Fatalf("failed wake=%v attempts=%d", err, wakeAttempts)
			}
			if err := pendingTestRun(t, r); err != nil {
				t.Fatal(err)
			}
			pendingAtomicState(t, r, slot, pending, false)
			pendingAtomicCopiesUnchanged(t, r, mail, notes)
			failWake = false
			if err := r.e.wake(t.Context(), r.gen.state, r.key(t)); err != nil {
				t.Fatal(err)
			}
			if wakeAttempts != 2 || len(r.journal.Of(rolelease.WriteRoleWake)) != 1 {
				t.Fatalf("recorded wake attempts=%d stored=%+v", wakeAttempts, r.journal.Of(rolelease.WriteRoleWake))
			}
			pendingAtomicState(t, r, slot, original, false)
			if err := r.e.drainPending(t.Context(), r.gen.state, testRole, "INFRA", heldStart); err != nil {
				t.Fatal(err)
			}
			pendingAtomicState(t, r, slot, original, false)
			pendingAtomicCopiesUnchanged(t, r, mail, notes)
			reads := map[string]int{}
			committed := false
			r.e.cfg.Store = pendingAtomicObservedStore{Bucket: pendingTestStore{Bucket: r.store, after: func(batch rolelease.Batch) error {
				if pendingAtomicClearBatch(t, batch) {
					committed = true
					pendingAtomicState(t, r, slot, original, true)
				}
				return nil
			}}, reads: reads}
			if err := pendingTestRun(t, r); err != nil {
				t.Fatal(err)
			}
			if !committed {
				t.Fatal("fresh wake-clear reads did not commit the atomic clear")
			}
			pendingAtomicRereads(t, r, reads)
			pendingTestCompleteReason(t, r, reason, original)
			pendingAtomicCopiesUnchanged(t, r, mail, notes)
		})
	}
}
