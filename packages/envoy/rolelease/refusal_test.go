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

func (w *s2World) deadLetterCount(project string) int {
	return len(w.deadLetters(context.Background(), project))
}

func s2Refused(w *s2World, m s2Msg) error {
	state := w.state(m.project)
	return errors.Join(
		s2Expect(state.Handled == m.seq && state.Pending == nil, "the refusal left handled %d slot %+v, want %d and no slot", state.Handled, state.Pending, m.seq),
		s2Expect(w.deadLetterCount(m.project) == 1, "%d dead-letter records are stored, want one", w.deadLetterCount(m.project)),
		s2DeadLetterOf(w, m, m.copy.StreamID),
		s2Notice(w, m, ""),
		s2Expect(w.recordState(m) == rolelease.SendSettled, "the refused send's record is %s, not settled", w.recordState(m)),
		s2Expect(w.credits == 0, "the refusal earned %d delivery credits", w.credits),
	)
}

func s2DeadLetterOf(w *s2World, m s2Msg, streamID string) error {
	want := native.DeadLetterReason{Kind: w.refusalReason}
	if want.Kind == native.AgentInputRefused {
		subject, err := native.AgentInputSubject(strings.ToLower(m.project), recSender, native.AgentInputInstruction)
		if err != nil {
			return err
		}
		_, err = native.ReadOrigin(s2Subject(m.project), subject, m.project, recSender)
		var refused *native.AgentInputRefusal
		if !errors.As(err, &refused) {
			return fmt.Errorf("the agent input on the role mailbox returned %v, want an agent-input refusal", err)
		}
		want.Case = native.AgentInputRefusalRoleMailbox
		if refused.Case != want.Case {
			return fmt.Errorf("the role mailbox's agent-input case is %q, want %q", refused.Case, want.Case)
		}
	}
	var named int
	for _, c := range w.deadLetters(context.Background(), m.project) {
		stored, err := native.DecodeDeadLetter(c.Body)
		if err == nil && stored.Identity.MailboxSubject == s2Subject(m.project) && stored.Identity.MailboxSeq == m.seq && stored.MailboxStreamID == streamID {
			if stored.Reason != want {
				return fmt.Errorf("the refused copy's dead-letter reason is %+v, want %+v", stored.Reason, want)
			}
			named++
		}
	}
	return s2Expect(named == 1, "%d dead-letter records name the refused copy by stream %s, subject %s and sequence %d, want one", named, streamID, s2Subject(m.project), m.seq)
}

func s2Installed(w *s2World, d rolelease.ReceiptDecision, err error, m s2Msg) error {
	if err != nil {
		return err
	}
	if d.Outcome != rolelease.ReceiptRefusalInstalled {
		return fmt.Errorf("the refusal of %d answers %q (help %q), want its install", m.seq, d.Outcome, d.Help)
	}
	if p := w.state(m.project).Pending; p == nil || p.Refusal == nil || p.Refusal.Sequence != m.seq || p.Refusal.Subject != m.copy.Subject ||
		p.Refusal.StreamID != m.copy.StreamID || len(p.Refusal.Nonce) != 32 {
		return fmt.Errorf("the install left the slot %+v, want the committed identity %s, %s, %d", p, m.copy.StreamID, m.copy.Subject, m.seq)
	}
	return nil
}

func s2LandedAt(landed []leasetest.Landed, kind rolelease.WriteKind) int {
	return slices.IndexFunc(landed, func(l leasetest.Landed) bool { return slices.Contains(l.Kinds, kind) })
}

var (
	s2MoveBeforeRecord = s2Real().with(func(i *s2Impl) {
		i.refusalStep = func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep {
			if p.DeadLetter == nil && state.Pending != nil && state.Pending.Refusal != nil && state.Handled < state.Pending.Refusal.Sequence {
				return rolelease.RefusalMovePosition
			}
			return rolelease.NextRefusalStep(state, p)
		}
		i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress) (*rolelease.Batch, error) {
			lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
			if err != nil {
				return nil, err
			}
			state := lease.Active.Projects[project]
			state.Handled = r.Sequence
			lease.Active.Projects[project] = state
			return leaseBatch(read, rolelease.WriteRefusalMove, lease)
		}
	})
	s2RefusalCredit = s2Real().with(func(i *s2Impl) {
		i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := rolelease.DecideRefusal(read, req, e, scan)
			d.Credit = d.Outcome == rolelease.ReceiptRefusalInstalled
			return d, err
		}
	})
)

func withoutPending(read rolelease.LeaseRead, project string) rolelease.LeaseRead {
	return rewriteRead(read, func(l *rolelease.Lease) {
		state := l.Active.Projects[project]
		state.Pending = nil
		l.Active.Projects[project] = state
	})
}

func TestRecipientRefusalRecordsBeforePassing(t *testing.T) {
	complete := func(impl s2Impl, reason string) error {
		return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			w.refusalReason = reason
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			d, err := w.refuse(ctx, w.req(m), true)
			if err := errors.Join(err, s2Outcome("the refusal's install", d, rolelease.ReceiptRefusalInstalled)); err != nil {
				return err
			}
			landed := w.journal.Landed()
			order := []int{
				s2LandedAt(landed, rolelease.WriteRefusalInstall), s2LandedAt(landed, rolelease.WriteDeadLetter),
				s2LandedAt(landed, rolelease.WriteRefusalMove), slices.IndexFunc(landed, func(l leasetest.Landed) bool { return l.Subject == s2NoticeTopic }),
				s2LandedAt(landed, rolelease.WriteRefusalClear),
			}
			if !slices.IsSorted(order) || order[0] < 0 {
				return fmt.Errorf("the install, dead letter, position move, notice and slot clear landed at %v, want that order", order)
			}
			if err := s2Refused(w, m); err != nil {
				return err
			}
			before := w.leases.LastSequence()
			again, err := w.refuse(ctx, w.req(m), true)
			return errors.Join(err, s2Outcome("the refusal's retry after it completed", again, rolelease.ReceiptSettled), s2NoWrite("the completed refusal's retry", w, before))
		})
	}
	rows := []recRow[s2Impl]{
		{"four-steps-in-order", func(impl s2Impl) error { return complete(impl, s2RefusalKind) }},
		{"agent-input-four-steps-in-order", func(impl s2Impl) error { return complete(impl, native.AgentInputRefused) }},
		{"at-or-below-position", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				read, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				expired, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.receipt(ctx, w.req(read), false); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				before := w.leases.LastSequence()
				below, err := w.refuse(ctx, w.req(read), true)
				if err != nil {
					return err
				}
				floor, err := w.refuse(ctx, w.req(expired), true)
				return errors.Join(err,
					s2Outcome("a refusal at the position", below, rolelease.ReceiptSettled),
					s2Outcome("a refusal at the floor", floor, rolelease.ReceiptSettled),
					s2NoWrite("the refusals at or below the bounds", w, before),
				)
			})
		}},
		{"foreign-pair", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				req := w.req(m)
				req.Pair.Count++
				before := w.leases.LastSequence()
				d, err := w.refuse(ctx, req, true)
				return errors.Join(err, s2Outcome("a refusal at a foreign pair", d, rolelease.ReceiptOtherPair), s2NoWrite("the foreign-pair refusal", w, before))
			})
		}},
		{"input-claimed", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				claim, err := w.claimInput(ctx, w.inputReq(m, "attempt-1"))
				if err != nil {
					return err
				}
				before := w.leases.LastSequence()
				d, err := w.refuse(ctx, w.req(m), true)
				if err := errors.Join(err, s2Outcome("a refusal of a copy the input owner binds", d, rolelease.ReceiptInputClaimed), s2NoWrite("the input_claimed refusal", w, before)); err != nil {
					return err
				}
				if _, ok := d.Answer(m.seq); ok {
					return errors.New("the input_claimed refusal maps to a shared receipt answer")
				}
				if _, err := w.clearOwner(ctx, *claim.Owner, rolelease.AttemptsJoined); err != nil {
					return err
				}
				d, err = w.refuse(ctx, w.req(m), true)
				return errors.Join(err, s2Outcome("the refusal once the claim cleared", d, rolelease.ReceiptRefusalInstalled), s2Refused(w, m))
			})
		}},
		{"non-empty-slot", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				second, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.notes.SetMaxBytes(w.notes.StoredBytes())
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				pending := w.state(recProject).Pending
				before := w.leases.LastSequence()
				d, err := w.refuse(ctx, w.req(second), false)
				return errors.Join(err,
					s2Outcome("a refusal while the project's slot holds a notice", d, rolelease.ReceiptRetry),
					s2NoWrite("the refusal at a non-empty slot", w, before),
					s2Expect(samePendingSlot(w.state(recProject).Pending, pending) && pending.Notice.Sequence == first.seq, "the refusal changed the pending notice of %d", first.seq),
				)
			})
		}},
		{"expiry-waits", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.refuse(ctx, w.req(m), false)
				if err := s2Installed(w, d, err, m); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				expiry, err := impl.expire(w, w.read(), m.copy, *w.recordOf(m.copy), time.Now())
				if err != nil {
					return err
				}
				if expiry.Write != nil {
					if err := w.apply(ctx, expiry.Write); err != nil {
						return err
					}
				}
				return errors.Join(
					s2Expect(expiry.Outcome == rolelease.ExpirySlotBusy, "the expiry of the refused copy answers %q, want it to wait", expiry.Outcome),
					s2Expect(w.state(recProject).Floor == 0 && w.state(recProject).Pending.Refusal != nil, "the expiry decided the refused copy: %+v", w.state(recProject)),
				)
			})
		}},
		{"later-receipt-waits", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				refused, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				later, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.refuse(ctx, w.req(refused), false)
				if err := s2Installed(w, d, err, refused); err != nil {
					return err
				}
				before := w.leases.LastSequence()
				waiting, err := w.receipt(ctx, w.req(later), false)
				if err := errors.Join(err, s2Outcome("a later receipt past the pending refusal", waiting, rolelease.ReceiptRetry), s2NoWrite("the waiting receipt", w, before)); err != nil {
					return err
				}
				passed, err := w.receipt(ctx, w.req(later), true)
				return errors.Join(err, s2Outcome("the later receipt once the refusal completed", passed, rolelease.ReceiptCommitted))
			})
		}},
		{"later-receipt-waits-for-the-slot", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				refused, later, err := s2RefusedBefore(ctx, w)
				if err != nil {
					return err
				}
				if err := w.helpUntil(ctx, rolelease.RefusalPublishNotice); err != nil {
					return err
				}
				if state := w.state(recProject); state.Handled != refused.seq || state.Pending == nil {
					return fmt.Errorf("before its notice the refusal left the position at %d with the slot %+v", state.Handled, state.Pending)
				}
				before := w.leases.LastSequence()
				waiting, err := w.receipt(ctx, w.req(later), false)
				if err := errors.Join(err, s2Outcome("a later receipt past the moved position", waiting, rolelease.ReceiptRetry), s2NoWrite("the waiting receipt", w, before)); err != nil {
					return err
				}
				passed, err := w.receipt(ctx, w.req(later), true)
				return errors.Join(err, s2Outcome("the later receipt once the slot is clear", passed, rolelease.ReceiptCommitted))
			})
		}},
		{"service-sender", func(impl s2Impl) error {
			var errs []error
			for _, kind := range []rolelease.CallerKind{rolelease.CallerDispatch, rolelease.CallerDaemon} {
				errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					var m s2Msg
					var err error
					if kind == rolelease.CallerDaemon {
						m, err = w.sendDaemon(ctx, recProject)
					} else {
						m, err = w.sendDispatch(ctx, recProject)
					}
					if err != nil {
						return err
					}
					if d, err := w.refuse(ctx, w.req(m), false); err != nil || d.Outcome != rolelease.ReceiptRefusalInstalled {
						return fmt.Errorf("the refusal of a %s send answers %q and %v", kind, d.Outcome, err)
					}
					if err := w.helpUntil(ctx, rolelease.RefusalMovePosition); err != nil {
						return err
					}
					letters := w.deadLetters(ctx, recProject)
					if len(letters) != 1 || w.state(recProject).Handled != 0 {
						return fmt.Errorf("before the position move %d dead letters are stored at position %d, want one at 0", len(letters), w.state(recProject).Handled)
					}
					letter, err := native.DecodeDeadLetter(letters[0].Body)
					if err != nil {
						return err
					}
					other := letter
					other.SenderRouting.Kind = "dispatch"
					if kind == rolelease.CallerDispatch {
						other.SenderRouting.Kind = "daemon"
					}
					forged := letters[0]
					if forged.Body, err = native.EncodeDeadLetter(other); err != nil {
						return err
					}
					slot := *w.state(recProject).Pending
					_, misnamed := w.impl.move(w.read(), recProject, *slot.Refusal, rolelease.RefusalProgress{DeadLetter: &forged, Start: w.startRead(slot)})
					if _, err := w.drain(ctx, recProject); err != nil {
						return err
					}
					return errors.Join(
						s2Expect(letter.SenderRouting == native.DeadLetterSenderRouting{Kind: string(kind), Subject: s2NoticeTopic}, "the dead letter of a %s send routes to %+v", kind, letter.SenderRouting),
						s2Expect(errors.Is(misnamed, rolelease.ErrRecordState), "a dead letter that names another sender moves the position: %v", misnamed),
						s2Expect(w.state(recProject).Handled == m.seq && w.state(recProject).Pending == nil && w.noticeCount(m.pub) == 1, "the refusal ends at %d with the slot %+v and %d notices", w.state(recProject).Handled, w.state(recProject).Pending, w.noticeCount(m.pub)))
				}))
			}
			return errors.Join(errs...)
		}},
		{"keeps-the-descriptor", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				if _, err := w.send(ctx, recProject, ""); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				synctest.Sleep(rolelease.EvidenceWindow + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				installed := w.state(recProject).Retention
				refused, later, err := s2RefusedBefore(ctx, w)
				if err != nil {
					return err
				}
				if _, err := w.drain(ctx, recProject); err != nil {
					return err
				}
				kept := w.state(recProject)
				passed, err := w.receipt(ctx, w.req(later), true)
				return errors.Join(err, s2Outcome("the later receipt", passed, rolelease.ReceiptCommitted),
					s2Expect(installed != nil && kept.Handled == refused.seq && reflect.DeepEqual(kept.Retention, installed), "the refusal at %d left the descriptor %+v of %+v", kept.Handled, kept.Retention, installed),
					s2Expect(w.state(recProject).Retention == nil, "a handled receipt above the descriptor left %+v", w.state(recProject).Retention))
			})
		}},
		{"no-delivery-credit", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.refuse(ctx, w.req(m), true); err != nil {
					return err
				}
				d, err := w.receipt(ctx, w.req(m), false)
				return errors.Join(err, s2Refused(w, m), s2Outcome("the refused copy's receipt", d, rolelease.ReceiptSettled), s2Expect(!d.Credit, "the refused copy's receipt earned credit"))
			})
		}},
		{"paused-holder-change", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.refuse(ctx, w.req(m), false)
				if err := s2Installed(w, d, err, m); err != nil {
					return err
				}
				w.budget = 1
				if _, err := w.helpRefusal(ctx, recProject); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the helper paused after the dead letter ended with %v", err)
				}
				w.budget = -1
				if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
					return err
				}
				claim, err := w.claimInput(ctx, w.inputReq(m, "attempt-b"))
				if err := s2Input("B's input claim of the refused copy", claim, err, rolelease.InputRefused); err != nil {
					return err
				}
				bReq := w.req(m)
				bReq.Session, bReq.ClientInstanceID = "ses-b", "proc-b"
				waiting, err := w.receipt(ctx, bReq, false)
				if err := errors.Join(err, s2Outcome("B's receipt of the refused copy while it is pending", waiting, rolelease.ReceiptRetry)); err != nil {
					return err
				}
				delivery, err := impl.deliver(w.lease(), m.copy, w.recordOf(m.copy))
				if err != nil || delivery.Data {
					return fmt.Errorf("the catch-up of the pending refused copy delivers it as data: %+v %v", delivery, err)
				}
				if _, err := w.helpRefusal(ctx, recProject); err != nil {
					return err
				}
				before := w.leases.LastSequence()
				settled, err := w.receipt(ctx, bReq, false)
				delivery, derr := impl.deliver(w.lease(), m.copy, w.recordOf(m.copy))
				return errors.Join(err, derr, s2Refused(w, m),
					s2Outcome("B's receipt once the refusal completed", settled, rolelease.ReceiptSettled),
					s2NoWrite("B's receipt of the refused copy", w, before),
					s2Expect(!delivery.Data, "the catch-up after the refusal delivers the copy as data"),
				)
			})
		}},
	}
	for _, test := range []struct {
		name        string
		streamID    string
		role        string
		subject     string
		move        bool
		refusalCase string
	}{
		{name: "dead-letter-other-stream", streamID: recOtherStream},
		{name: "dead-letter-other-mailbox", role: "planner"},
		{name: "dead-letter-other-publication-subject", subject: s2DeadLetterSubject(s2Bravo)},
		{name: "dead-letter-other-agent-input-case", refusalCase: native.AgentInputRefusalOtherSession},
		{name: "dead-letter-exact-identity", move: true},
	} {
		rows = append(rows, recRow[s2Impl]{test.name, func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				if test.refusalCase != "" {
					w.refusalReason = native.AgentInputRefused
				}
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.refuse(ctx, w.req(m), false)
				if err := s2Installed(w, d, err, m); err != nil {
					return err
				}
				state := w.state(recProject)
				refusal := *state.Pending.Refusal
				in := w.deadLetterInput(recProject, refusal)
				if test.streamID != "" {
					in.Refusal.StreamID = test.streamID
				}
				if test.role != "" {
					in.Role = recProject + "." + test.role
					in.Refusal.Subject, err = native.RoleMailboxSubject(recProject, test.role)
					if err != nil {
						return err
					}
				}
				if test.refusalCase != "" {
					in.Refusal.Reason = s2RefusalKind
				}
				p, err := rolelease.RefusalDeadLetter(in, 0)
				if err != nil {
					return err
				}
				if test.refusalCase != "" {
					stored, err := native.DecodeDeadLetter(p.Body)
					if err != nil {
						return err
					}
					stored.Reason = native.DeadLetterReason{Kind: native.AgentInputRefused, Case: test.refusalCase}
					p.Body, err = native.EncodeDeadLetter(stored)
					if err != nil {
						return err
					}
				}
				p.Subject = s2DeadLetterSubject(recProject)
				if test.subject != "" {
					p.Subject = test.subject
				}
				published, err := w.notes.Publish(ctx, p)
				if err != nil {
					return err
				}
				stored, err := w.notes.Get(ctx, published.Sequence)
				if err != nil {
					return err
				}
				before := w.leases.LastSequence()
				writes := len(w.journal.Landed())
				batch, err := impl.move(w.read(), recProject, refusal, rolelease.RefusalProgress{DeadLetter: &stored})
				if !test.move {
					return errors.Join(
						s2Expect(errors.Is(err, rolelease.ErrRecordState), "the move with %s returned %v, want ErrRecordState", test.name, err),
						s2Expect(batch == nil, "the move with %s returned a write batch", test.name),
						s2Expect(reflect.DeepEqual(w.state(recProject), state), "the move with %s changed the handled position or pending state", test.name),
						s2NoWrite(test.name, w, before),
						s2Expect(len(w.journal.Landed()) == writes, "the move with %s wrote to a store", test.name),
					)
				}
				if err != nil || batch == nil {
					return fmt.Errorf("the exact-identity dead letter returned batch %+v and error %v, want a position write", batch, err)
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				passed := w.state(recProject)
				return errors.Join(
					s2Expect(passed.Handled == m.seq, "the exact-identity move left handled %d, want %d", passed.Handled, m.seq),
					s2Expect(samePendingSlot(passed.Pending, state.Pending), "the exact-identity move changed the pending refusal"),
					s2Expect(len(w.journal.Landed()) == writes+1, "the exact-identity move did not write exactly once"),
				)
			})
		}})
	}
	passRefusal := s2Real().with(func(i *s2Impl) {
		i.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
			return rolelease.DecideInputClaim(withoutPending(read, req.Binding.Project), req, stored, record)
		}
		i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return rolelease.DecideReceipt(withoutPending(read, req.Project), req, e, scan)
		}
	})
	overwriteSlot := s2Real().with(func(i *s2Impl) {
		i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return rolelease.DecideRefusal(withoutPending(read, req.Receipt.Project), req, e, scan)
		}
	})
	expiryDecidesRefusal := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, now time.Time) (rolelease.ExpiryDecision, error) {
			project, _ := rolelease.CopyProject(c)
			return rolelease.DecideExpiry(withoutPending(read, project), c, record, now)
		}
	})
	kindOnly := s2Real().with(func(i *s2Impl) {
		i.move = func(read rolelease.LeaseRead, project string, refusal rolelease.PendingRefusal, p rolelease.RefusalProgress) (*rolelease.Batch, error) {
			stored, err := native.DecodeDeadLetter(p.DeadLetter.Body)
			if err != nil {
				return nil, err
			}
			stored.Reason.Case = native.AgentInputRefusalRoleMailbox
			copy := *p.DeadLetter
			copy.Body, err = native.EncodeDeadLetter(stored)
			if err != nil {
				return nil, err
			}
			p.DeadLetter = &copy
			return rolelease.MoveRefusedPosition(read, project, refusal, p)
		}
	})
	rows = append(rows, s2SenderRows(s2Senders(), s2EndRefusal, -1)...)
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"refusal-moves-position-before-record", "four-steps-in-order", s2MoveBeforeRecord},
		{"exempt a service sender from its dead letter", "service-sender", s2MoveBeforeRecord},
		{"take any dead letter of the copy for the sender's", "service-sender", s2Real().with(func(i *s2Impl) {
			i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress) (*rolelease.Batch, error) {
				p.Start = rolelease.NoticeStart{Read: p.Start.Read, WakePending: p.Start.WakePending, Open: p.Start.Open, Settled: p.Start.Settled, Gone: p.Start.Gone}
				return rolelease.MoveRefusedPosition(read, project, r, p)
			}
		})},
		{"pass a refusal once its position has moved", "later-receipt-waits-for-the-slot", s2Real().with(func(i *s2Impl) {
			i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return rolelease.DecideReceipt(rewriteRead(read, func(l *rolelease.Lease) {
					state := l.Active.Projects[req.Project]
					if p := state.Pending; p != nil && p.Refusal != nil && state.Handled >= p.Refusal.Sequence {
						state.Pending = nil
						l.Active.Projects[req.Project] = state
					}
				}), req, e, scan)
			}
		})},
		{"remove the descriptor at a refusal's position move", "keeps-the-descriptor", s2Real().with(func(i *s2Impl) {
			i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress) (*rolelease.Batch, error) {
				batch, err := rolelease.MoveRefusedPosition(read, project, r, p)
				if err != nil || batch == nil {
					return batch, err
				}
				return rcRewriteLease(batch, func(l *rolelease.Lease) {
					state := l.Active.Projects[project]
					state.Retention = nil
					l.Active.Projects[project] = state
				})
			}
		})},
		{"compare only the dead-letter reason kind", "dead-letter-other-agent-input-case", kindOnly},
		{"refusal-overwrites-pending-slot", "non-empty-slot", overwriteSlot},
		{"expiry-decides-pending-refusal", "expiry-waits", expiryDecidesRefusal},
		{"count the refusal as delivery", "no-delivery-credit", s2RefusalCredit},
		{"let an input claim or a handled receipt for the copy pass the pending refusal", "paused-holder-change", passRefusal},
	}, append(s2SenderFaults(s2EndRefusal), s2DeadLetterFaults()...)...))
}

func s2RefusedBefore(ctx context.Context, w *s2World) (refused, later s2Msg, err error) {
	if refused, err = w.send(ctx, recProject, ""); err != nil {
		return refused, later, err
	}
	if later, err = w.send(ctx, recProject, ""); err != nil {
		return refused, later, err
	}
	d, err := w.refuse(ctx, w.req(refused), false)
	return refused, later, s2Installed(w, d, err, refused)
}

func (w *s2World) helpUntil(ctx context.Context, stop rolelease.RefusalStep) error {
	next := w.impl.refusalStep
	defer func() { w.impl.refusalStep = next }()
	w.impl.refusalStep = func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep {
		if step := next(state, p); step != stop {
			return step
		}
		return rolelease.RefusalHold
	}
	_, err := w.drain(ctx, recProject)
	return err
}

func (w *s2World) sendDispatch(ctx context.Context, project string) (s2Msg, error) {
	w.n++
	send := s3Send(fmt.Sprintf("pub-%d", w.n))
	send.Project, send.SenderKind, send.StatedSender, send.Envelope = project, rolelease.CallerDispatch, "", []byte(rcQuietEnvelope)
	send.Caller = &rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch-1"}
	return w.admit(ctx, s3KeyOf(send), send, "")
}

func samePendingSlot(a, b *rolelease.PendingSlot) bool {
	return reflect.DeepEqual(a, b)
}

func TestRecipientRefusalCompletesAfterCrash(t *testing.T) {
	crash := func(impl s2Impl, reason string, persisted bool) error {
		for budget := range 4 {
			if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				if !persisted {
					w.refusalReason = reason
				}
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.refuse(ctx, w.req(m), false)
				if err := s2Installed(w, d, err, m); err != nil {
					return err
				}
				if persisted {
					read := w.read()
					value := strings.Replace(string(read.Entry.Value), `"reason":"unsupported_input"`, `"reason":"agent_input_refused"`, 1)
					if value == string(read.Entry.Value) {
						return errors.New("the stored pending refusal has no generic reason to replace")
					}
					w.leases.Put(read.Key, []byte(value))
					w.refusalReason = reason
				}
				committed := *w.state(recProject).Pending.Refusal
				if committed.Reason != reason {
					return fmt.Errorf("the stored refusal reason is %q, want %q", committed.Reason, reason)
				}
				refuser := *w.lease().Active
				w.budget = budget
				if _, err := w.helpRefusal(ctx, recProject); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the helper with %d writes ended with %v", budget, err)
				}
				w.budget = -1
				if state := w.state(recProject); state.Handled >= m.seq && w.deadLetterCount(recProject) == 0 {
					return fmt.Errorf("after a crash at write %d the position moved past %d with no dead-letter record", budget, m.seq)
				}
				if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
					return err
				}
				if pending := w.state(recProject).Pending; pending == nil || pending.Refusal == nil || *pending.Refusal != committed {
					return fmt.Errorf("the holder change changed the stored refusal: %+v, want %+v", pending, committed)
				}
				if _, err := w.helpRefusal(ctx, recProject); err != nil {
					return err
				}
				if err := s2Refused(w, m); err != nil {
					return err
				}
				return s2DeadLetterNames(w, recProject, refuser.Holder.Session, refuser.Pair)
			}); err != nil {
				return err
			}
		}
		return nil
	}
	rows := []recRow[s2Impl]{
		{"crash-after-each-step", func(impl s2Impl) error { return crash(impl, s2RefusalKind, false) }},
		{"agent-input-crash-after-each-step", func(impl s2Impl) error { return crash(impl, native.AgentInputRefused, false) }},
		{"agent-input-persisted-slot", func(impl s2Impl) error { return crash(impl, native.AgentInputRefused, true) }},
		{"two-helpers", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.refuse(ctx, w.req(m), false)
				if err := s2Installed(w, d, err, m); err != nil {
					return err
				}
				refusal := *w.state(recProject).Pending.Refusal
				last := w.lastOn(ctx, w.notes, s2DeadLetterSubject(recProject))
				var helpers []rolelease.Publish
				for range 2 {
					p, err := impl.deadLetter(w, w.deadLetterInput(recProject, refusal), last)
					if err != nil {
						return err
					}
					helpers = append(helpers, p)
				}
				for _, p := range helpers {
					if _, err := w.notes.Publish(ctx, p); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
						return err
					}
				}
				if _, err := w.helpRefusal(ctx, recProject); err != nil {
					return err
				}
				return s2Refused(w, m)
			})
		}},
		{"in-flight-dead-letter", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.refuse(ctx, w.req(m), false)
				if err := s2Installed(w, d, err, m); err != nil {
					return err
				}
				w.notes.LoseNextAnswer()
				w.budget = 1
				if _, err := w.helpRefusal(ctx, recProject); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the helper whose publication was in flight ended with %v", err)
				}
				w.budget = -1
				if _, err := w.helpRefusal(ctx, recProject); err != nil {
					return err
				}
				return s2Refused(w, m)
			})
		}},
	}
	rows = append(rows, s2SenderRows(s2UntoldSenders(), s2EndRefusal, 0, 1, 2)...)
	noCondition := s2Real().with(func(i *s2Impl) {
		i.deadLetter = func(_ *s2World, in rolelease.DeadLetterInput, last uint64) (rolelease.Publish, error) {
			p, err := rolelease.RefusalDeadLetter(in, last)
			p.ExpectLastSubjectSequence = nil
			return p, err
		}
	})
	currentHolder := s2Real().with(func(i *s2Impl) {
		i.deadLetter = func(w *s2World, in rolelease.DeadLetterInput, last uint64) (rolelease.Publish, error) {
			a := w.lease().Active
			in.Refusal.Holder, in.Refusal.Pair = a.Holder.Session, a.Pair
			return rolelease.RefusalDeadLetter(in, last)
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"publish the dead-letter record without the subject-sequence condition", "two-helpers", noCondition},
		{"refusal-moves-position-before-record", "crash-after-each-step", s2MoveBeforeRecord},
		{"name the holder at the dead letter's store, not the refusing holder", "crash-after-each-step", currentHolder},
		{"refusal-moves-position-before-record", "agent-input-crash-after-each-step", s2MoveBeforeRecord},
		{"count the refusal as delivery", "agent-input-crash-after-each-step", s2RefusalCredit},
		{"name the holder at the dead letter's store, not the refusing holder", "agent-input-persisted-slot", currentHolder},
	})
}

func s2DeadLetterNames(w *s2World, project, holder string, pair rolelease.Pair) error {
	for _, c := range w.deadLetters(context.Background(), project) {
		d, err := native.DecodeDeadLetter(c.Body)
		if err != nil {
			return err
		}
		want := native.DeadLetterHolder{Holder: holder, HolderGeneration: pair.Generation, HolderEpoch: pair.Count}
		if d.DeadLetterHolder == nil || *d.DeadLetterHolder != want {
			return fmt.Errorf("the dead-letter record names %+v, want the refusing holder %+v", d.DeadLetterHolder, want)
		}
	}
	return nil
}
