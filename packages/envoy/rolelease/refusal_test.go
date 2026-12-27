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
		i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, _ rolelease.DecidedRecord) (*rolelease.Batch, error) {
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
		i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := refusalOn(read, req, e, scan)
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
				expiry, err := w.decideExpiry(w.read(), m.copy, *w.recordOf(m.copy), time.Now())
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
					_, misnamed := w.impl.move(w.read(), recProject, *slot.Refusal, rolelease.RefusalProgress{DeadLetter: &forged, Start: w.startRead(recProject, slot)}, w.decided(slot))
					if err := w.helpUntil(ctx, rolelease.RefusalClear); err != nil {
						return err
					}
					notice := w.findNotice(slot)
					if notice == nil {
						return fmt.Errorf("before the slot's clear no notice of the %s send is stored", kind)
					}
					elsewhere := *notice
					elsewhere.Subject = s2SessionInbox
					_, misdirected := w.impl.clearRefusal(w.read(), recProject, *slot.Refusal, rolelease.RefusalProgress{DeadLetter: &letters[0], Notice: &elsewhere, Start: w.startRead(recProject, slot)}, w.decided(slot))
					if _, err := w.drain(ctx, recProject); err != nil {
						return err
					}
					return errors.Join(
						s2Expect(letter.SenderRouting == native.DeadLetterSenderRouting{Kind: string(kind), Subject: notice.Subject}, "the dead letter of a %s send routes to %+v, and its notice went to %s", kind, letter.SenderRouting, notice.Subject),
						s2Expect(errors.Is(misnamed, rolelease.ErrRecordState), "a dead letter that names another sender moves the position: %v", misnamed),
						s2Expect(errors.Is(misdirected, rolelease.ErrRecordState), "a notice on %s clears a refusal whose dead letter names %s: %v", elsewhere.Subject, letter.SenderRouting.Subject, misdirected),
						s2Expect(w.state(recProject).Handled == m.seq && w.state(recProject).Pending == nil && w.noticeCount(m.pub) == 1, "the refusal ends at %d with the slot %+v and %d notices", w.state(recProject).Handled, w.state(recProject).Pending, w.noticeCount(m.pub)))
				}))
			}
			return errors.Join(errs...)
		}},
		{"another-senders-routing", s2AnotherSendersRouting},
		{"another-callers-record", s2RefusalOnAnotherCallersRecord},
		{"record-alone", s2RefusalOnARecordAlone},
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
				batch, err := impl.move(w.read(), recProject, refusal, rolelease.RefusalProgress{DeadLetter: &stored}, w.decided(*state.Pending))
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
			return plainInputClaim(withoutPending(read, req.Binding.Project), req, stored, record)
		}
		i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return receiptOn(withoutPending(read, req.Project), req, e, scan)
		}
	})
	overwriteSlot := s2Real().with(func(i *s2Impl) {
		i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return refusalOn(withoutPending(read, req.Receipt.Project), req, e, scan)
		}
	})
	expiryDecidesRefusal := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			project, _ := rolelease.CopyProject(c)
			return plainExpiry(withoutPending(read, project), c, record, scan, now)
		}
	})
	kindOnly := s2Real().with(func(i *s2Impl) {
		i.move = func(read rolelease.LeaseRead, project string, refusal rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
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
			return rolelease.MoveRefusedPosition(read, project, refusal, p, decided)
		}
	})
	rows = append(rows, s2SenderRows(s2Senders(), s2EndRefusal, -1)...)
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"refusal-moves-position-before-record", "four-steps-in-order", s2MoveBeforeRecord},
		{"exempt a service sender from its dead letter", "service-sender", s2MoveBeforeRecord},
		{"take any dead letter of the copy for the sender's", "service-sender", s2MoveOnRouting(func(native.DeadLetterSenderRouting, rolelease.SendRecord) bool { return true })},
		{"clear on a notice that went elsewhere than the dead letter names", "service-sender", s2Real().with(func(i *s2Impl) {
			i.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				if letter, err := native.DecodeDeadLetter(p.DeadLetter.Body); err == nil && p.Notice != nil {
					moved := *p.Notice
					moved.Subject, p.Notice = letter.SenderRouting.Subject, &moved
				}
				return rolelease.ClearRefusal(read, project, r, p, decided)
			}
		})},
		{"take a service's source session for its sender", "another-senders-routing", s2MoveOnRouting(func(routing native.DeadLetterSenderRouting, send rolelease.SendRecord) bool {
			return routing.Kind == "" && (send.SenderKind == rolelease.CallerDispatch || send.SenderKind == rolelease.CallerDaemon)
		})},
		{"stop at the first dead letter of the copy", "another-senders-routing", s2Real().with(func(i *s2Impl) {
			i.findDead = func(in rolelease.DeadLetterInput, _ rolelease.NoticeStart, stored []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error) {
				return rolelease.FindDeadLetter(in, rolelease.NoticeStart{}, stored)
			}
		})},
		{"clear on any dead letter of the copy", "another-senders-routing", s2ClearOnAnyDeadLetter()},
		{"take any record of the publication for the refused copy's", "another-callers-record", s2Real().with(func(i *s2Impl) {
			i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				stored, err := s2SentAs(*e.Stored, *e.Record)
				if err != nil {
					return rolelease.ReceiptDecision{}, err
				}
				e.Stored = &stored
				return refusalOn(read, req, e, scan)
			}
		})},
		{"take a record of the send in another project", "another-callers-record", s2Real().with(func(i *s2Impl) {
			i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				record := *e.Record
				record.Project = req.Receipt.Project
				e.Record = &record
				return refusalOn(read, req, e, scan)
			}
		})},
		{"take a record of another caller of the same listener", "another-callers-record", s2Real().with(func(i *s2Impl) {
			i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				if stored, err := s2SentAs(*e.Stored, *e.Record); err == nil && stored.Digest == e.Stored.Digest {
					e.Stored = &stored
				}
				return refusalOn(read, req, e, scan)
			}
		})},
		{"take a record that names another copy", "another-callers-record", s2Real().with(func(i *s2Impl) {
			i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				record, named := *e.Record, *e.Record.Copy
				named.Sequence = req.Receipt.Sequence
				record.Copy = &named
				e.Record = &record
				return refusalOn(read, req, e, scan)
			}
		})},
		{"refuse a copy that the stream does not show", "record-alone", s2Real().with(func(i *s2Impl) {
			i.refusal = func(w *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				if e.Stored == nil {
					e.Stored = w.evidence(context.Background(), req.Receipt.Sequence).Stored
				}
				return refusalOn(read, req, e, scan)
			}
		})},
		{"pass a refusal once its position has moved", "later-receipt-waits-for-the-slot", s2Real().with(func(i *s2Impl) {
			i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return receiptOn(rewriteRead(read, func(l *rolelease.Lease) {
					state := l.Active.Projects[req.Project]
					if p := state.Pending; p != nil && p.Refusal != nil && state.Handled >= p.Refusal.Sequence {
						state.Pending = nil
						l.Active.Projects[req.Project] = state
					}
				}), req, e, scan)
			}
		})},
		{"remove the descriptor at a refusal's position move", "keeps-the-descriptor", s2Real().with(func(i *s2Impl) {
			i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				batch, err := rolelease.MoveRefusedPosition(read, project, r, p, decided)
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

func s2ClearOnAnyDeadLetter() s2Impl {
	return s2Real().with(func(i *s2Impl) {
		var found *rolelease.MailboxCopy
		i.findDead = func(in rolelease.DeadLetterInput, start rolelease.NoticeStart, stored []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error) {
			letter, err := rolelease.FindDeadLetter(in, start, stored)
			found = letter
			return letter, err
		}
		i.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			p.DeadLetter = found
			return rolelease.ClearRefusal(read, project, r, p, decided)
		}
	})
}

func s2MoveOnRouting(takes func(routing native.DeadLetterSenderRouting, send rolelease.SendRecord) bool) s2Impl {
	return s2Real().with(func(i *s2Impl) {
		i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			record, err := rolelease.DecodeAdmissionRecord(decided.Key, decided.Read.Value)
			if err != nil {
				return nil, err
			}
			letter, err := native.DecodeDeadLetter(p.DeadLetter.Body)
			if err != nil {
				return nil, err
			}
			if own, ok := record.Send.SenderRouting(s2Destination(record.Send.SenderKind)); ok && takes(letter.SenderRouting, *record.Send) {
				renamed := *p.DeadLetter
				letter.SenderRouting = own
				if renamed.Body, err = native.EncodeDeadLetter(letter); err != nil {
					return nil, err
				}
				p.DeadLetter = &renamed
			}
			return rolelease.MoveRefusedPosition(read, project, r, p, decided)
		}
	})
}

func s2AnotherSendersRouting(impl s2Impl) error {
	var errs []error
	for _, sender := range s2Senders() {
		if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			m, err := sender.post(ctx, w, "")
			if err != nil {
				return err
			}
			d, err := w.refuse(ctx, w.req(m), false)
			if err := errors.Join(s2Installed(w, d, err, m), w.helpUntil(ctx, rolelease.RefusalMovePosition)); err != nil {
				return err
			}
			letters := w.deadLetters(ctx, recProject)
			if len(letters) != 1 {
				return fmt.Errorf("before the position move %d dead letters are stored, want one", len(letters))
			}
			letter, err := native.DecodeDeadLetter(letters[0].Body)
			if err != nil {
				return err
			}
			var wrong []rolelease.MailboxCopy
			for _, other := range s2Senders() {
				if other.routing() == sender.routing() {
					continue
				}
				named, forged := letter, letters[0]
				named.SenderRouting = other.routing()
				if forged.Body, err = native.EncodeDeadLetter(named); err != nil {
					return err
				}
				wrong = append(wrong, forged)
			}
			pending := *w.state(recProject).Pending
			found, err := w.impl.findDead(w.deadLetterInput(recProject, *pending.Refusal), w.startRead(recProject, pending), append(slices.Clone(wrong), letters[0]))
			if err != nil {
				return err
			}
			refused := func(step string, take func(slot rolelease.PendingSlot, p rolelease.RefusalProgress) error) error {
				slot := *w.state(recProject).Pending
				var errs []error
				for _, forged := range wrong {
					err := take(slot, rolelease.RefusalProgress{DeadLetter: &forged, Notice: w.findNotice(slot), Start: w.startRead(recProject, slot)})
					errs = append(errs, s2Expect(errors.Is(err, rolelease.ErrRecordState), "%s on the dead letter %s answers %v", step, forged.Body, err))
				}
				return errors.Join(errs...)
			}
			moved := refused("the position move", func(slot rolelease.PendingSlot, p rolelease.RefusalProgress) error {
				_, err := w.impl.move(w.read(), recProject, *slot.Refusal, p, w.decided(slot))
				return err
			})
			if err := w.helpUntil(ctx, rolelease.RefusalClear); err != nil {
				return err
			}
			cleared := refused("the slot's clear", func(slot rolelease.PendingSlot, p rolelease.RefusalProgress) error {
				_, err := w.impl.clearRefusal(w.read(), recProject, *slot.Refusal, p, w.decided(slot))
				return err
			})
			_, err = w.drain(ctx, recProject)
			state := w.state(recProject)
			return errors.Join(err, moved, cleared,
				s2Expect(found != nil && string(found.Body) == string(letters[0].Body), "behind letters that name other senders the lookup finds %+v, want the sender's own", found),
				s2Expect(state.Handled == m.seq && state.Pending == nil, "the refusal ends at %d with the slot %+v", state.Handled, state.Pending))
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sender.name(), err))
		}
	}
	return errors.Join(errs...)
}

func s2OneIDOfTwoCallers(ctx context.Context, w *s2World) (m s2Msg, mine, theirs rolelease.SendRecord, err error) {
	if m, err = w.sendDispatch(ctx, recProject); err != nil {
		return m, mine, theirs, err
	}
	send := s2Sender{kind: "operator"}.send(m.pub)
	other, err := w.admit(ctx, s3KeyOf(send), send, "")
	if err != nil {
		return m, mine, theirs, err
	}
	mine, _, mineErr := w.record(m.key)
	theirs, _, theirsErr := w.record(other.key)
	return m, mine, theirs, errors.Join(mineErr, theirsErr)
}

func s2SentAs(c rolelease.MailboxCopy, record rolelease.SendRecord) (rolelease.MailboxCopy, error) {
	envelope, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body)
	if err != nil {
		return c, err
	}
	if c.Digest, err = rolelease.RecordDigest(record); err != nil {
		return c, err
	}
	wrapper.SenderKind, wrapper.Route, wrapper.Caller = record.SenderKind, record.Route, record.Caller
	c.Body, err = rolelease.EncodeStoredRoleCopy(envelope, wrapper)
	return c, err
}

func s2RefusalOnAnotherCallersRecord(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, mine, theirs, err := s2OneIDOfTwoCallers(ctx, w)
		if err != nil {
			return err
		}
		refuse := func(record rolelease.SendRecord) (rolelease.ReceiptDecision, error) {
			return w.impl.refusal(w, w.read(), rolelease.RefusalRequest{Receipt: w.req(m), Reason: w.refusalReason}, copyEvidence{Stored: &m.copy, Record: &record, Copies: w.copyRecords()}, rolelease.PrefixScan{})
		}
		elsewhere, delegated, moved := mine, mine, mine
		elsewhere.Project = s2Bravo
		caller, named := *mine.Caller, *mine.Copy
		caller.Identity += "-other"
		named.Sequence++
		delegated.Caller, moved.Copy = &caller, &named
		problems := []error{}
		for _, foreign := range []struct {
			what   string
			record rolelease.SendRecord
		}{
			{"another caller's record", theirs},
			{"a record of another project", elsewhere},
			{"the record of another caller of the same listener", delegated},
			{"a record that names another copy", moved},
		} {
			d, err := refuse(foreign.record)
			problems = append(problems, s2Expect(errors.Is(err, rolelease.ErrInvalidRequest) && d.Write == nil, "the refusal on %s answers %q, %v", foreign.what, d.Outcome, err))
		}
		own, ownErr := refuse(mine)
		return errors.Join(append(problems, ownErr, s2Outcome("the refusal on the copy's own record", own, rolelease.ReceiptRefusalInstalled))...)
	})
}

func s2RefusalOnARecordAlone(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		d, err := w.impl.refusal(w, w.read(), rolelease.RefusalRequest{Receipt: w.req(m), Reason: w.refusalReason}, copyEvidence{Record: w.recordOf(m.copy), Copies: w.copyRecords()}, rolelease.PrefixScan{})
		return errors.Join(err, s2Expect(d.Outcome == rolelease.ReceiptRetry && d.Write == nil, "the refusal of a copy that the stream does not show answers %q and writes %t", d.Outcome, d.Write != nil))
	})
}

func s2OlderReadOfTheSend(impl s2Impl) error {
	var errs []error
	for _, sender := range []s2Sender{{kind: "session"}, {kind: "operator"}, {kind: "dispatch"}} {
		for _, state := range []string{"absent", "accepting"} {
			if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				return s2OlderReadRun(ctx, w, sender, state == "absent")
			}); err != nil {
				errs = append(errs, fmt.Errorf("an older %s read of a %s send: %w", state, sender.name(), err))
			}
		}
	}
	return errors.Join(errs...)
}

func s2OlderReadRun(ctx context.Context, w *s2World, sender s2Sender, absent bool) error {
	m, err := sender.post(ctx, w, "copied")
	if err != nil {
		return err
	}
	older := rolelease.DecidedRecord{Key: m.key, Read: w.entry(m.key)}
	if absent {
		older.Read = rolelease.Entry{Key: m.key, Deleted: true}
	}
	if err := w.completeAccepting(ctx, m.pub); err != nil {
		return err
	}
	d, err := w.refuse(ctx, w.req(m), false)
	if err := s2Installed(w, d, err, m); err != nil {
		return err
	}
	kept := func(what string) error {
		state := w.state(recProject)
		return s2Expect(state.Handled == 0 && state.Pending != nil && w.deadLetterCount(recProject) == 0, "%s left the position at %d, the slot %+v and %d dead letters, want the refusal as it was installed", what, state.Handled, state.Pending, w.deadLetterCount(recProject))
	}
	_, late := w.helpRefusalFrom(ctx, recProject, func(rolelease.PendingSlot) rolelease.DecidedRecord { return older })
	if err := errors.Join(late, kept("a helper on the older read")); err != nil {
		return err
	}
	started := false
	_, late = w.helpRefusalFrom(ctx, recProject, func(slot rolelease.PendingSlot) rolelease.DecidedRecord {
		if !started {
			started = true
			return older
		}
		return w.decided(slot)
	})
	if late != nil && !errors.Is(late, rolelease.ErrRecordState) {
		return late
	}
	if err := errors.Join(kept("a helper that started on the older read"), w.helpUntil(ctx, rolelease.RefusalClear)); err != nil {
		return err
	}
	slot := *w.state(recProject).Pending
	_, unrecorded := w.impl.clearRefusal(w.read(), recProject, *slot.Refusal, rolelease.RefusalProgress{Notice: w.findNotice(slot), Start: w.startRead(recProject, slot)}, w.decided(slot))
	_, err = w.drain(ctx, recProject)
	state := w.state(recProject)
	return errors.Join(err,
		s2Expect(errors.Is(unrecorded, rolelease.ErrRecordState), "the clear of a refusal whose dead letter nobody found answers %v", unrecorded),
		s2Expect(state.Handled == m.seq && state.Pending == nil && w.deadLetterCount(recProject) == 1 && w.recordState(m) == rolelease.SendSettled,
			"the refusal ends at %d with the slot %+v, %d dead letters and the record %s", state.Handled, state.Pending, w.deadLetterCount(recProject), w.recordState(m)))
}

func s2NewSendUnderTheRefusedID(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		d, err := w.refuse(ctx, w.req(m), false)
		if err := s2Installed(w, d, err, m); err != nil {
			return err
		}
		_, fresh, err := rolelease.AdmitSend(s3Send(m.pub), s3NewAt(m.key, s3Send(m.pub)), s3Selected())
		if err != nil {
			return err
		}
		w.leases.Put(m.key, fresh.Ops[0].Value)
		_, err = w.drain(ctx, recProject)
		state := w.state(recProject)
		return errors.Join(err,
			s2Expect(state.Handled == m.seq && state.Pending == nil && w.deadLetterCount(recProject) == 0, "beside a new send under its id the gone send's refusal ends at %d with the slot %+v and %d dead letters", state.Handled, state.Pending, w.deadLetterCount(recProject)),
			s2Expect(string(w.entry(m.key).Value) == string(fresh.Ops[0].Value), "the refusal of the gone send changed the new send's record to %s", w.entry(m.key).Value))
	})
}

func s2LaterSenderUnderTheRefusedID(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		sender := s2Sender{kind: "operator", source: true}
		m, err := sender.post(ctx, w, "")
		if err != nil {
			return err
		}
		d, err := w.refuse(ctx, w.req(m), false)
		if err := s2Installed(w, d, err, m); err != nil {
			return err
		}
		if err := errors.Join(w.helpUntil(ctx, rolelease.RefusalPublishNotice), s2Purge(ctx, w, m)); err != nil {
			return err
		}
		later := sender.send(m.pub)
		later.StatedSender, later.Envelope = rcStranger, []byte(strings.ReplaceAll(string(later.Envelope), recSender, rcStranger))
		if _, err := w.admit(ctx, m.key, later, "admitted"); err != nil {
			return err
		}
		open := w.entry(m.key)
		_, err = w.drain(ctx, recProject)
		return errors.Join(err,
			s2Expect(w.state(recProject).Pending == nil && w.noticeCount(m.pub) == 1, "beside a later send that states another sender the gone send's refusal leaves the slot %+v and %d notices, want its one notice", w.state(recProject).Pending, w.noticeCount(m.pub)),
			s2Expect(string(w.entry(m.key).Value) == string(open.Value), "the refusal of the gone send changed the later send's record to %s", w.entry(m.key).Value))
	})
}

func s2LaterWriteOfTheRefusedSend(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		d, err := w.refuse(ctx, w.req(m), false)
		if err := errors.Join(s2Installed(w, d, err, m), w.helpUntil(ctx, rolelease.RefusalMovePosition)); err != nil {
			return err
		}
		slot, letters := *w.state(recProject).Pending, w.deadLetters(ctx, recProject)
		if len(letters) != 1 {
			return fmt.Errorf("before the position move %d dead letters are stored, want one", len(letters))
		}
		move, err := w.impl.move(w.read(), recProject, *slot.Refusal, rolelease.RefusalProgress{DeadLetter: &letters[0], Start: w.startRead(recProject, slot)}, w.decided(slot))
		if err != nil {
			return err
		}
		if _, err := w.retrySend(ctx, m); err != nil {
			return err
		}
		lateErr := w.apply(ctx, move)
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(s2Refused(w, m),
			s2Expect(errors.Is(lateErr, rolelease.ErrConditionFailed), "a position move decided before a later write of the send's record answers %v, want %v", lateErr, rolelease.ErrConditionFailed))
	})
}

func s2HoldsOnAnUnreadDeadLetter(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		d, err := w.refuse(ctx, w.req(m), false)
		if err := s2Installed(w, d, err, m); err != nil {
			return err
		}
		if err := errors.Join(w.helpUntil(ctx, rolelease.RefusalPublishNotice), s2Purge(ctx, w, m)); err != nil {
			return err
		}
		state := w.state(recProject)
		slot := *state.Pending
		unread := rolelease.RefusalProgress{Start: w.startRead(recProject, slot)}
		step := w.impl.refusalStep(state, unread)
		batch, clearErr := w.impl.clearRefusal(w.read(), recProject, *slot.Refusal, unread, w.decided(slot))
		_, err = w.drain(ctx, recProject)
		return errors.Join(err,
			s2Expect(step == rolelease.RefusalHold, "with its dead letter unread the next step of a gone send's refusal is %s, want %s", step, rolelease.RefusalHold),
			s2Expect(batch == nil && errors.Is(clearErr, rolelease.ErrRecordState), "the clear with the dead letter unread writes %t and answers %v", batch != nil, clearErr),
			s2Expect(w.state(recProject).Pending == nil && w.noticeCount(m.pub) == 1, "once the dead letter is read the slot is %+v with %d notices", w.state(recProject).Pending, w.noticeCount(m.pub)))
	})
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
		{"older-read-of-the-send", s2OlderReadOfTheSend},
		{"new-send-under-the-refused-id", s2NewSendUnderTheRefusedID},
		{"later-sender-under-the-refused-id", s2LaterSenderUnderTheRefusedID},
		{"later-write-of-the-refused-send", s2LaterWriteOfTheRefusedSend},
		{"unread-dead-letter", s2HoldsOnAnUnreadDeadLetter},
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
	unread := s2Real().with(func(i *s2Impl) {
		i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			batch, err := rolelease.MoveRefusedPosition(read, project, r, p, decided)
			if err != nil || batch == nil {
				return batch, err
			}
			alone := rolelease.NewBatch(batch.Bucket, batch.Kinds[:1], batch.Ops[0])
			return &alone, nil
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"publish the dead-letter record without the subject-sequence condition", "two-helpers", noCondition},
		{"refusal-moves-position-before-record", "crash-after-each-step", s2MoveBeforeRecord},
		{"name the holder at the dead letter's store, not the refusing holder", "crash-after-each-step", currentHolder},
		{"refusal-moves-position-before-record", "agent-input-crash-after-each-step", s2MoveBeforeRecord},
		{"count the refusal as delivery", "agent-input-crash-after-each-step", s2RefusalCredit},
		{"name the holder at the dead letter's store, not the refusing holder", "agent-input-persisted-slot", currentHolder},
		{"decide that a send is gone from the pass's start read", "older-read-of-the-send", s2Real().with(func(i *s2Impl) {
			i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				if p.DeadLetter == nil && p.Start.Gone {
					decided.Read = rolelease.Entry{Key: decided.Key, Deleted: true, Revision: decided.Read.Revision}
				}
				return rolelease.MoveRefusedPosition(read, project, r, p, decided)
			}
		})},
		{"take a new send's open record for the refused send", "new-send-under-the-refused-id", s2Real().with(func(i *s2Impl) {
			i.start = func(role, project string, slot rolelease.PendingSlot, record rolelease.SendRecord, err error) rolelease.NoticeStart {
				start := rolelease.NoticeStartOf(role, project, slot, record, err)
				if err == nil && record.State == rolelease.SendAccepting {
					start.Gone, start.Open = false, true
				}
				return start
			}
		})},
		{"move past a gone send with no condition on its read", "older-read-of-the-send", unread},
		{"move past a present send with no condition on its read", "later-write-of-the-refused-send", unread},
		{"look for the dead letter by the sender of whatever record has the key", "later-sender-under-the-refused-id", s2Real().with(func(i *s2Impl) {
			i.findDead = func(in rolelease.DeadLetterInput, _ rolelease.NoticeStart, stored []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error) {
				return rolelease.FindDeadLetter(in, rolelease.NoticeStart{}, slices.DeleteFunc(slices.Clone(stored), func(c rolelease.MailboxCopy) bool {
					letter, err := native.DecodeDeadLetter(c.Body)
					return err != nil || letter.SenderRouting != in.Routing
				}))
			}
		})},
		{"clear a refusal whose dead letter nobody found", "older-read-of-the-send", s2ClearOnAnyDeadLetter()},
		{"take a failed read of the dead letters for none", "unread-dead-letter", s2Real().with(func(i *s2Impl) {
			i.refusalStep = func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep {
				p.DeadLetterRead = true
				return rolelease.NextRefusalStep(state, p)
			}
			i.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				p.DeadLetterRead = true
				return rolelease.ClearRefusal(read, project, r, p, decided)
			}
		})},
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

func TestARefusalPassesACopyWithItsOwnRecord(t *testing.T) {
	type impl func(read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error)
	refuse := func(i impl, w *copyWorld, ctx context.Context, m s2Msg) (rolelease.ReceiptDecision, error) {
		w.s2World.impl.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return i(read, req, e, scan)
		}
		return w.refuse(ctx, w.req(m), false)
	}
	rows := []recRow[impl]{
		{"not-owed-in-every-state", func(i impl) error {
			var errs []error
			for _, state := range copyStates {
				for _, below := range []bool{false, true} {
					errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
						sent, err := s2Sends(ctx, w.s2World, recProject, 2)
						if err != nil {
							return err
						}
						low, own := sent[0], sent[1]
						w.recorded(own.copy, state)
						what := fmt.Sprintf("the refusal of a copy that says %s, above the bound", state)
						if below {
							setBound(w, 0, own.seq)
							what = fmt.Sprintf("the refusal of a copy that says %s, below the bound", state)
						}
						before, last := w.state(recProject), w.leases.LastSequence()
						d, err := refuse(i, w, ctx, own)
						if err != nil {
							return err
						}
						if d.Outcome == rolelease.ReceiptSettled && d.Position >= low.seq && !below {
							return fmt.Errorf("%s answers success at %d: its holder reads the unhandled copy at %d as handled", what, d.Position, low.seq)
						}
						return errors.Join(s2Outcome(what, d, rolelease.ReceiptNotOwed), s2NoWrite(what, w.s2World, last),
							s2Expect(w.state(recProject) == before && w.state(recProject).Pending == nil, "%s moves the project to %+v", what, w.state(recProject)))
					}))
				}
			}
			return errors.Join(errs...)
		}},
		{"an-undecided-role-asks-again", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.closeAs("marked")
				last := w.leases.LastSequence()
				d, err := refuse(i, w, ctx, m)
				return errors.Join(err, s2Outcome("the refusal under an undecided mark", d, rolelease.ReceiptRetry), s2NoWrite("the refusal under an undecided mark", w.s2World, last))
			})
		}},
	}
	recRunRows(t, impl(refusalOn), rows, []recFault[impl]{
		{"answer-success-at-the-copys-sequence", "not-owed-in-every-state", func(read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			if held, err := e.Copies.Of(*e.Stored); err != nil || held != nil {
				return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptSettled, Position: req.Receipt.Sequence}, err
			}
			return refusalOn(read, req, e, scan)
		}},
		{"install-the-refusal-of-a-recorded-copy", "not-owed-in-every-state", func(read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			e.Copies = noCopiesOf(read)
			return refusalOn(read, req, e, scan)
		}},
		{"install-under-an-undecided-mark", "an-undecided-role-asks-again", func(read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return refusalOn(unmarkedRead(read), req, e, scan)
		}},
	})
}

func TestACommittedDecisionEndsUnderAnUndecidedMark(t *testing.T) {
	finish := func(impl s2Impl, commit func(ctx context.Context, w *copyWorld, m s2Msg) error, drain func(ctx context.Context, w *copyWorld) error, want rolelease.NoticeReason) error {
		return copyRun(func(ctx context.Context, w *copyWorld) error {
			w.s2World.impl = impl
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			if err := commit(ctx, w, m); err != nil {
				return err
			}
			if w.state(recProject).Pending == nil {
				return errors.New("no decision is pending")
			}
			w.closeAs("marked")
			if err := drain(ctx, w); err != nil {
				return err
			}
			send, _, err := w.record(m.key)
			return errors.Join(err, s2Expect(w.state(recProject).Pending == nil, "the slot still holds %+v", w.state(recProject).Pending),
				s2Expect(w.lease().Undecided != nil, "the writes that finish the decision dropped the mark"),
				s2Expect(w.noticeCount(m.pub) == 1 && send.State == rolelease.SendSettled && send.Decision != nil && send.Decision.Reason == want, "the send is %s with %+v and %d notices", send.State, send.Decision, w.noticeCount(m.pub)))
		})
	}
	expire := func(ctx context.Context, w *copyWorld, m s2Msg) error {
		synctest.Sleep(rolelease.ExpiryWindow)
		d, err := w.decideExpiry(w.read(), m.copy, *w.recordOf(m.copy), time.Now())
		if err != nil || d.Write == nil {
			return fmt.Errorf("the expiry answers %q, %v", d.Outcome, err)
		}
		return w.apply(ctx, d.Write)
	}
	drain := func(ctx context.Context, w *copyWorld) error { _, err := w.drain(ctx, recProject); return err }
	rows := []recRow[s2Impl]{
		{"an-expiry", func(impl s2Impl) error { return finish(impl, expire, drain, rolelease.NoticeExpired) }},
		{"an-expiry-whose-notice-id-is-taken", func(impl s2Impl) error {
			return finish(impl, expire, func(ctx context.Context, w *copyWorld) error {
				slot := w.state(recProject).Pending
				batch, next, err := w.s2World.impl.nonce(w.read(), recProject, slot.Notice.Nonce, w.decided(*slot))
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil || next.Notice.Nonce == slot.Notice.Nonce {
					return fmt.Errorf("the slot keeps the nonce %s: %v", slot.Notice.Nonce, err)
				}
				return drain(ctx, w)
			}, rolelease.NoticeExpired)
		}},
		{"a-refusal", func(impl s2Impl) error {
			return finish(impl, func(ctx context.Context, w *copyWorld, m s2Msg) error {
				_, err := w.refuse(ctx, w.req(m), false)
				return err
			}, func(ctx context.Context, w *copyWorld) error { _, err := w.helpRefusal(ctx, recProject); return err }, rolelease.NoticeRefused)
		}},
	}
	marked := func(read rolelease.LeaseRead) error {
		if r, err := read.Record(); err != nil || r.Lease.Undecided != nil {
			return errors.Join(err, rolelease.ErrUndecided)
		}
		return nil
	}
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"hold-the-clear-for-the-mark", "an-expiry", s2Real().with(func(i *s2Impl) {
			i.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				if err := marked(read); err != nil {
					return nil, err
				}
				return rolelease.ClearPendingNotice(read, project, n, p, decided)
			}
		})},
		{"hold-the-nonce-for-the-mark", "an-expiry-whose-notice-id-is-taken", s2Real().with(func(i *s2Impl) {
			i.nonce = func(read rolelease.LeaseRead, project, nonce string, decided rolelease.DecidedRecord) (*rolelease.Batch, *rolelease.PendingSlot, error) {
				if err := marked(read); err != nil {
					return nil, nil, err
				}
				return rolelease.ReplacePendingNonce(read, project, nonce, decided)
			}
		})},
		{"hold-the-refusals-move-for-the-mark", "a-refusal", s2Real().with(func(i *s2Impl) {
			i.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				if err := marked(read); err != nil {
					return nil, err
				}
				return rolelease.MoveRefusedPosition(read, project, r, p, decided)
			}
		})},
		{"hold-the-refusals-clear-for-the-mark", "a-refusal", s2Real().with(func(i *s2Impl) {
			i.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				if err := marked(read); err != nil {
					return nil, err
				}
				return rolelease.ClearRefusal(read, project, r, p, decided)
			}
		})},
	})
}
