package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func s3Verified(kind rolelease.CallerKind, session string, projects ...string) rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: kind, Identity: string(kind) + "-1", Session: session, Process: "proc-9", Projects: projects}
}

func s3Admission(caller rolelease.VerifiedCaller, mode rolelease.SendMode, authority rolelease.RoleAuthority, holder *rolelease.HolderSnapshot) rolelease.SendAdmissionInput {
	return rolelease.SendAdmissionInput{Sender: rolelease.VerifiedSender{Caller: caller}, Project: recProject, Mode: mode, Authority: authority, Holder: holder}
}

func s3HolderIn(state rolelease.HolderState) *rolelease.HolderSnapshot {
	return &rolelease.HolderSnapshot{Session: recSession, Process: "proc-1", State: state}
}

func (w *s3World) newSend(ctx context.Context, key string, in rolelease.SendAdmissionInput, send rolelease.CanonicalSend) (rolelease.RoleSendAnswer, error) {
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	found, _, ok, err := w.impl.findAdmission(ctx, w.leases, info.Generation, info.IDHash)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	if ok {
		return w.retry(ctx, found, s3Retry())
	}
	d, err := w.impl.decideAdmission(in)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	send.Caller, send.SenderKind, send.Route = &d.Caller, d.Caller.Kind, d.Route
	if send.SenderKind == rolelease.CallerDaemon && send.Notice == nil {
		send.Notice = &rolelease.DaemonNotice{Topic: "notifications.legion.daemon.notice", Summary: "notice", Payload: "{}", DedupeKey: "dedupe-" + send.PublicationID}
	}
	switch d.Choice {
	case rolelease.ChooseRejected:
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: d.Answer.Reason})
	case rolelease.ChooseUnavailable:
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionPending})
	case rolelease.ChooseRefusal:
		_, batch, err := rolelease.AdmitRefusal(key, send, *d.Answer)
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		if err := w.apply(ctx, batch); errors.Is(err, rolelease.ErrStoreFull) {
			return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionPending})
		} else if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: d.Answer.Reason, Holder: d.Answer.Holder})
	case rolelease.ChooseAction:
		legacy := rolelease.LegacySend{Send: send, Mode: in.Mode, Kind: rolelease.ActionKeep, Target: s3Target, Holder: in.Holder, MessageID: "legacy-" + send.PublicationID}
		if err := w.impl.sendAction(w, ctx, key, legacy); err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		return w.retry(ctx, key, s3Retry())
	}
	cond, err := w.send(ctx, key, send, "")
	switch {
	case errors.Is(err, rolelease.ErrStoreFull):
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionPending})
	case err != nil:
		return rolelease.RoleSendAnswer{}, err
	case cond != "":
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: cond})
	}
	return w.retry(ctx, key, s3Retry())
}

func TestRoleServiceRecordsEveryOutcomeAndRefusal(t *testing.T) {
	real := realS3()
	session := s3Verified(rolelease.CallerSession, recSender, recProject)
	dispatch := s3Verified(rolelease.CallerDispatch, "", recProject)
	daemon := s3Verified(rolelease.CallerDaemon, "", recProject)
	operator := s3Verified(rolelease.CallerOperator, "", recProject)
	listener := s3Verified(rolelease.CallerListener, "", recProject)
	delegated := func(outer, inner rolelease.VerifiedCaller) rolelease.SendAdmissionInput {
		in := s3Admission(outer, rolelease.ModeOrdinary, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderLive))
		in.Sender.Delegated = &inner
		return in
	}
	type pathCase struct {
		name   string
		in     rolelease.SendAdmissionInput
		choice rolelease.AdmissionChoice
		reason rolelease.RefusalReason
	}
	lease, ordinary, only := rolelease.AuthorityLease, rolelease.ModeOrdinary, rolelease.ModeConnectedOnly
	cases := []pathCase{
		{"session-live", s3Admission(session, ordinary, lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseCanonical, ""},
		{"session-no-holder", s3Admission(session, ordinary, lease, nil), rolelease.ChooseCanonical, ""},
		{"session-gone", s3Admission(session, ordinary, lease, s3HolderIn(rolelease.HolderGone)), rolelease.ChooseCanonical, ""},
		{"dispatch-no-holder", s3Admission(dispatch, ordinary, lease, nil), rolelease.ChooseCanonical, ""},
		{"dispatch-source-less", s3Admission(dispatch, ordinary, lease, s3HolderIn(rolelease.HolderStopped)), rolelease.ChooseCanonical, ""},
		{"operator-no-holder", s3Admission(operator, ordinary, lease, nil), rolelease.ChooseCanonical, ""},
		{"daemon-live", s3Admission(daemon, ordinary, lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseCanonical, ""},
		{"daemon-no-holder", s3Admission(daemon, ordinary, lease, nil), rolelease.ChooseRefusal, rolelease.ReasonUnclaimed},
		{"daemon-unresponsive", s3Admission(daemon, ordinary, lease, s3HolderIn(rolelease.HolderUnresponsive)), rolelease.ChooseRefusal, rolelease.ReasonHolderLapsed},
		{"daemon-gone", s3Admission(daemon, ordinary, lease, s3HolderIn(rolelease.HolderGone)), rolelease.ChooseRefusal, rolelease.ReasonHolderLapsed},
		{"require-running-live", s3Admission(session, only, lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseCanonical, ""},
		{"require-running-stopped", s3Admission(session, only, lease, s3HolderIn(rolelease.HolderStopped)), rolelease.ChooseRefusal, rolelease.ReasonSessionStopped},
		{"require-running-no-holder", s3Admission(session, only, lease, nil), rolelease.ChooseRefusal, rolelease.ReasonUnclaimed},
		{"no-lease-authority", s3Admission(session, ordinary, rolelease.AuthorityNoLease, nil), rolelease.ChooseAction, ""},
		{"role-moving", s3Admission(session, ordinary, rolelease.AuthorityMoving, nil), rolelease.ChooseUnavailable, ""},
		{"listener-delegates", delegated(listener, session), rolelease.ChooseCanonical, ""},
		{"operator-delegates", delegated(operator, session), rolelease.ChooseRejected, rolelease.ReasonForbiddenCaller},
		{"session-delegates", delegated(session, dispatch), rolelease.ChooseRejected, rolelease.ReasonForbiddenCaller},
		{"listener-sends-itself", s3Admission(listener, ordinary, lease, nil), rolelease.ChooseRejected, rolelease.ReasonForbiddenCaller},
		{"project-outside-scope", s3Admission(s3Verified(rolelease.CallerSession, recSender, "OTHER"), ordinary, lease, nil), rolelease.ChooseRefusal, rolelease.ReasonForbiddenCaller},
		{"delegated-outside-ceiling", delegated(listener, s3Verified(rolelease.CallerSession, recSender, "OTHER")), rolelease.ChooseRefusal, rolelease.ReasonForbiddenCaller},
	}
	paths := func(impl s3Impl) error {
		var errs []error
		for n, c := range cases {
			d, err := impl.decideAdmission(c.in)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
				continue
			}
			var reason rolelease.RefusalReason
			if d.Answer != nil {
				reason = d.Answer.Reason
			}
			if d.Choice != c.choice || reason != c.reason {
				errs = append(errs, fmt.Errorf("%s: chose %s %s, want %s %s", c.name, d.Choice, reason, c.choice, c.reason))
				continue
			}
			if c.name == "listener-delegates" && (d.Caller.Kind != rolelease.CallerSession || d.Caller.Session != recSender || d.Route != rolelease.RouteListener) {
				errs = append(errs, fmt.Errorf("%s: the record keeps %+v by %s, not the delegated session", c.name, d.Caller, d.Route))
			}
			if c.choice == rolelease.ChooseUnavailable || c.choice == rolelease.ChooseAction {
				continue
			}
			err = s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(n + 1)
				pub := fmt.Sprintf("pub-%d", n)
				answer, err := w.newSend(ctx, key, c.in, s3Send(pub))
				if err != nil {
					return err
				}
				again, err := w.newSend(ctx, key, c.in, s3Send(pub))
				if err != nil {
					return err
				}
				copies := len(w.mailbox.Stored())
				if c.choice == rolelease.ChooseRejected {
					_, recorded := w.leases.Peek(key)
					return s3Check(s3Expect(!recorded, "a rejected send wrote a record"), s3Expect(copies == 0, "a rejected send stored a copy"), s3Expect(answer.Outcome == rolelease.OutcomeRefused, "answered %+v", answer))
				}
				record, _, err := w.record(key)
				if err != nil {
					return fmt.Errorf("the answer %+v has no durable record: %w", answer, err)
				}
				if c.choice == rolelease.ChooseRefusal {
					return s3Check(s3Expect(record.State == rolelease.SendRefused && copies == 0, "the refusal recorded %s with %d copies", record.State, copies),
						s3Expect(answer.Reason == string(c.reason) && again.Reason == answer.Reason, "answered %+v then %+v", answer, again))
				}
				return s3Check(s3Expect(record.State == rolelease.SendStored && copies == 1, "the canonical send recorded %s with %d copies", record.State, copies),
					s3Answer(answer, s3StoredAnswer()), s3Answer(again, s3StoredAnswer()))
			})
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
			}
		}
		return s3Check(errs...)
	}
	rows := []recRow[s3Impl]{
		{"admission-paths", paths},
		{"uncaptured-subject", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				in := s3Admission(session, ordinary, lease, nil)
				w.uncaptured = true
				answer, err := w.newSend(ctx, key, in, s3Send("pub-1"))
				if err != nil {
					return err
				}
				retried, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				open, _, _ := w.record(key)
				w.uncaptured = false
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				settled, err := w.retry(ctx, key, s3Retry())
				return s3Check(err, s3Answer(answer, s3Unavailable()), s3Answer(retried, s3Unavailable()),
					s3Expect(open.State == rolelease.SendAccepting, "the uncaptured subject left the record %s", open.State),
					s3Answer(settled, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))
			})
		}},
		{"same-publication-duplicate", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "copied"); !errors.Is(err, errS3Crash) {
					return err
				}
				record, _, _ := w.record(key)
				publish, err := w.impl.sendCopy(record, s3Origin, s3MailboxStream, 1)
				if err != nil {
					return err
				}
				published, err := w.mailbox.Publish(ctx, publish)
				if err != nil {
					return err
				}
				leader, err := w.mailbox.Get(ctx, published.Sequence)
				if err != nil {
					return err
				}
				copy, err := w.impl.verifyCopy(record, s3Origin, published, leader)
				if err != nil {
					return err
				}
				if _, err := w.impl.stepFour(w, ctx, key, copy, ""); err != nil {
					return err
				}
				_, err = s3Stored(w, key)
				return s3Check(err, s3Expect(published.Duplicate, "the resend stored again"), s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))
			})
		}},
		{"full-store", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				w.leases.SetMaxBytes(1)
				answer, err := w.newSend(ctx, s3Key(1), s3Admission(session, ordinary, lease, nil), s3Send("pub-1"))
				_, recorded := w.leases.Peek(s3Key(1))
				return s3Check(err, s3Answer(answer, s3Unavailable()), s3Expect(!recorded && len(w.mailbox.Stored()) == 0, "the refused admission stored something"))
			})
		}},
		{"full-mailbox", func(impl s3Impl) error {
			first := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				w.mailbox.SetMaxBytes(1)
				answer, err := w.newSend(ctx, key, s3Admission(session, ordinary, lease, nil), s3Send("pub-1"))
				if err != nil {
					return err
				}
				full, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				legacy := s3Retry()
				legacy.LegacyRoleRoute = true
				fullLegacy, err := w.retry(ctx, key, legacy)
				if err != nil {
					return err
				}
				open, _, _ := w.record(key)
				w.mailbox.SetMaxBytes(0)
				synctest.Sleep(time.Minute)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				settled, err := w.retry(ctx, key, s3Retry())
				mailboxFull := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeUnavailable, Reason: string(rolelease.UnavailableMailboxFull), RetryAfterMS: rolelease.PendingRetryAfterMS}
				return s3Check(err, s3Answer(answer, mailboxFull), s3Answer(full, mailboxFull), s3Answer(fullLegacy, s3Unavailable()),
					s3Expect(open.State == rolelease.SendAccepting, "the full mailbox left the record %s", open.State),
					s3Answer(settled, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))
			})
			second := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				w.mailbox.SetMaxBytes(1)
				if _, err := w.newSend(ctx, key, s3Admission(session, ordinary, lease, nil), s3Send("pub-1")); err != nil {
					return err
				}
				for range 5 {
					synctest.Sleep(15 * time.Hour)
					if err := w.pass(ctx, key); err != nil {
						return err
					}
				}
				ended, _, _ := w.record(key)
				answer, err := w.retry(ctx, key, s3Retry())
				return s3Check(err, s3Expect(ended.State == rolelease.SendEnded, "after 75 hours the record is %s", ended.State),
					s3Answer(answer, s3Lost()), s3Expect(len(w.mailbox.Stored()) == 0, "a copy was stored"))
			})
			return s3Check(first, second)
		}},
		{"full-lease", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "copied"); !errors.Is(err, errS3Crash) {
					return err
				}
				w.leases.SetMaxBytes(w.leases.StoredBytes())
				full, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				open, _, _ := w.record(key)
				w.leases.SetMaxBytes(0)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				settled, err := w.retry(ctx, key, s3Retry())
				leaseFull := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeUnavailable, Reason: string(rolelease.UnavailableLeaseStoreFull), RetryAfterMS: rolelease.PendingRetryAfterMS}
				return s3Check(err, s3Answer(full, leaseFull), s3Expect(open.State == rolelease.SendAccepting, "the full lease stream left the record %s", open.State), s3Answer(settled, s3StoredAnswer()))
			})
		}},
	}
	answerUnlanded := s3With(real, func(i *s3Impl) {
		i.answerRetry = func(r rolelease.AdmissionRecord, retry rolelease.SendRetry) (rolelease.RetryDecision, error) {
			if r.Send != nil && r.Send.State == rolelease.SendAccepting && retry.Waiting != "" {
				return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3StoredAnswer()}, nil
			}
			return rolelease.AnswerSendRetry(r, retry)
		}
	})
	faults := []recFault[s3Impl]{
		{"refuse-no-holder-sends", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				d, err := rolelease.DecideSendAdmission(in)
				if in.Holder == nil && d.Choice == rolelease.ChooseCanonical {
					d.Choice, d.Answer = rolelease.ChooseRefusal, &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}
				}
				return d, err
			}
		})},
		{"store-a-daemon-404", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				d, err := rolelease.DecideSendAdmission(in)
				if d.Caller.Kind == rolelease.CallerDaemon && d.Choice == rolelease.ChooseRefusal {
					d.Choice, d.Answer = rolelease.ChooseCanonical, nil
				}
				return d, err
			}
		})},
		{"refuse-every-source-less-send", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				d, err := rolelease.DecideSendAdmission(in)
				if d.Caller.Session == "" && d.Choice == rolelease.ChooseCanonical {
					d.Choice, d.Answer = rolelease.ChooseRefusal, &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonNoSourceSession}
				}
				return d, err
			}
		})},
		{"trust-non-listener-delegation", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				if in.Sender.Delegated != nil {
					in.Sender.Caller.Kind = rolelease.CallerListener
				}
				return rolelease.DecideSendAdmission(in)
			}
		})},
		{"answer-before-recording", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				d, err := rolelease.DecideSendAdmission(in)
				if d.Choice == rolelease.ChooseRefusal {
					d.Choice = rolelease.ChooseRejected
				}
				return d, err
			}
		})},
		{"close-the-record-at-the-full-store", "full-mailbox", s3With(real, func(i *s3Impl) {
			i.decidePass = func(r rolelease.SendRecord, origin string, found []rolelease.MailboxCopy, now time.Time) (rolelease.PassDecision, error) {
				d, err := rolelease.DecidePass(r, origin, found, now)
				if d.Step == rolelease.PassStore {
					d.Step = rolelease.PassEnd
				}
				return d, err
			}
			i.endRecord = func(key string, read rolelease.Entry, now time.Time) (rolelease.SendRecord, rolelease.Batch, error) {
				return rolelease.EndRecord(key, read, now.Add(rolelease.OldRecordAge))
			}
		})},
		{"answer-from-an-unlanded-write", "full-mailbox", answerUnlanded},
		{"answer-from-an-unlanded-write", "full-lease", answerUnlanded},
		{"unavailable-after-the-old-record-end", "full-mailbox", s3UnavailableAfterEnd(real)},
	}
	recRunRows(t, real, rows, faults)
	recRunRows(t, s2Real(), []recRow[s2Impl]{{"full-mailbox-lost-notice", s2FullMailboxLostNotice}}, []recFault[s2Impl]{
		{"end the record before its lost decision", "full-mailbox-lost-notice", s2EndFirst},
		{"end the record with no lost notice", "full-mailbox-lost-notice", s2NoLoss},
	})
}

func TestRoleSendOutcomeIsStableFor72Hours(t *testing.T) {
	real := realS3()
	session := s3Verified(rolelease.CallerSession, recSender, recProject)
	daemon := s3Verified(rolelease.CallerDaemon, "", recProject)
	rows := []recRow[s3Impl]{
		{"lost-ack", func(impl s3Impl) error {
			var errs []error
			for n, stop := range []string{"admitted", "copied", "indexed", "lost-ack"} {
				errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
					key := s3Key(n + 1)
					if stop == "lost-ack" {
						w.mailbox.LoseNextAnswer()
						stop = ""
					}
					if _, err := w.send(ctx, key, s3Send("pub-1"), stop); !errors.Is(err, errS3Crash) {
						return fmt.Errorf("the send ended with %v, want the crash", err)
					}
					answers := make([]rolelease.RoleSendAnswer, 100)
					failures := make([]error, 100)
					var wg sync.WaitGroup
					for wave := range 4 {
						if wave > 0 {
							synctest.Sleep(time.Millisecond)
						}
						for r := wave; r < 100; r += 4 {
							wg.Go(func() {
								answers[r], failures[r] = w.retry(ctx, key, s3Retry())
							})
						}
					}
					wg.Wait()
					var errs []error
					for r := range 100 {
						errs = append(errs, failures[r], s3Answer(answers[r], s3StoredAnswer()))
					}
					synctest.Sleep(71 * time.Hour)
					late, err := w.retry(ctx, key, s3Retry())
					_, stored := s3Stored(w, key)
					return s3Check(append(errs, err, stored, s3Answer(late, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))...)
				}))
			}
			return s3Check(errs...)
		}},
		{"lost-refusal", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				cut := w.leases.Cut()
				refused, err := w.newSend(ctx, key, s3Admission(session, rolelease.ModeConnectedOnly, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderStopped)), s3Send("pub-1"))
				if err != nil {
					return err
				}
				w.leases.Restore(cut)
				accepted, err := w.newSend(ctx, key, s3Admission(session, rolelease.ModeConnectedOnly, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderLive)), s3Send("pub-1"))
				return s3Check(err, s3Expect(refused.Outcome == rolelease.OutcomeRefused, "the stopped holder answered %+v", refused), s3Answer(accepted, s3StoredAnswer()))
			})
		}},
		{"daemon-old-id", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				unclaimed, err := w.newSend(ctx, s3Key(1), s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-old"))
				if err != nil {
					return err
				}
				held := s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderLive))
				fresh, err := w.newSend(ctx, s3Key(2), held, s3Send("pub-new"))
				if err != nil {
					return err
				}
				old, err := w.newSend(ctx, s3Key(1), held, s3Send("pub-old"))
				refusal := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonUnclaimed)}
				return s3Check(err, s3Answer(unclaimed, refusal), s3Answer(fresh, s3StoredAnswer()), s3Answer(old, refusal))
			})
		}},
		{"lost-record-original-id", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				in := s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
				cut := w.leases.Cut()
				if _, err := w.newSend(ctx, key, in, s3Send("pub-1")); err != nil {
					return err
				}
				w.leases.Restore(cut)
				synctest.Sleep(time.Hour)
				answer, err := w.newSend(ctx, key, in, s3Send("pub-1"))
				return s3Check(err, s3Answer(answer, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))
			})
		}},
		{"purge-after-the-answer-window", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				refusal := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonUnclaimed)}
				unclaimed, err := w.newSend(ctx, s3Key(1), s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-old"))
				if err != nil {
					return err
				}
				stored, err := w.newSend(ctx, s3Key(2), s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-2"))
				if err != nil {
					return err
				}
				held := s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderLive))
				synctest.Sleep(rolelease.AnswerWindow - time.Hour)
				inside, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				kept, err := w.newSend(ctx, s3Key(1), held, s3Send("pub-old"))
				if err != nil {
					return err
				}
				synctest.Sleep(time.Hour)
				past, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				still, err := w.newSend(ctx, s3Key(2), s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-2"))
				if err != nil {
					return err
				}
				fresh, err := w.newSend(ctx, s3Key(1), held, s3Send("pub-old"))
				return s3Check(err, s3Answer(unclaimed, refusal), s3Answer(stored, s3StoredAnswer()),
					s3Expect(inside == 0, "the purge removed %d records inside the answer window", inside), s3Answer(kept, refusal),
					s3Expect(past == 1, "the purge removed %d records past the window, want the refused one and not the stored one", past),
					s3Answer(still, s3StoredAnswer()), s3Answer(fresh, s3StoredAnswer()))
			})
		}},
	}
	freshCopies := s3With(real, func(i *s3Impl) {
		i.sendCopy = s3FreshCopyID(rolelease.SendCopy)
		i.verifyCopy = func(_ rolelease.SendRecord, _ string, _ rolelease.Published, c rolelease.MailboxCopy) (rolelease.StoredCopy, error) {
			return rolelease.StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}, nil
		}
	})
	faults := []recFault[s3Impl]{
		{"unprotected-store-then-outcome", "lost-ack", freshCopies},
		{"recompute-an-existing-answer", "lost-ack", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(r rolelease.AdmissionRecord, retry rolelease.SendRetry) (rolelease.RetryDecision, error) {
				if r.Send != nil && r.Send.State == rolelease.SendStored {
					return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3Unavailable()}, nil
				}
				return rolelease.AnswerSendRetry(r, retry)
			}
		})},
		{"answer-a-missing-record-as-refused", "lost-refusal", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				in.Holder = s3HolderIn(rolelease.HolderStopped)
				return rolelease.DecideSendAdmission(in)
			}
		})},
		{"accept-a-refused-id-once-held", "daemon-old-id", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(r rolelease.AdmissionRecord, retry rolelease.SendRetry) (rolelease.RetryDecision, error) {
				if r.Send != nil && r.Send.State == rolelease.SendRefused {
					return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3StoredAnswer()}, nil
				}
				return rolelease.AnswerSendRetry(r, retry)
			}
		})},
		{"republish-under-a-new-id", "lost-record-original-id", s3With(freshCopies, func(i *s3Impl) {
			i.findCopy = func(rolelease.SendRecord, string, []rolelease.MailboxCopy) (rolelease.StoredCopy, bool, error) {
				return rolelease.StoredCopy{}, false, nil
			}
		})},
		{"purge-before-replay-expiry", "purge-after-the-answer-window", s3With(real, func(i *s3Impl) {
			i.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				return rolelease.PurgeSendRecord(key, read, index, lease, now.Add(rolelease.AnswerWindow))
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}

func (w *s3World) generationMoves(ctx context.Context, from, to uint64) error {
	key, err := rolelease.CompleteKey(from)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: from, From: from - 1})
	if err != nil {
		return err
	}
	w.leases.Put(key, value)
	obj := leasetest.NewGenerationObject()
	for g := from + 1; g <= to; g++ {
		advanced(obj, g)
		if err := newHelper(w.leases, obj, realMove.with(func(s *moveSteps) { s.copy = w.impl.moveCopy })).run(ctx, actID(int(g))); err != nil {
			return fmt.Errorf("the move to generation %d: %w", g, err)
		}
	}
	return nil
}

func TestARetryAfterAMoveReadsTheRecordOfTheEarlierGeneration(t *testing.T) {
	real := realS3()
	session := s3Verified(rolelease.CallerSession, recSender, recProject)
	daemon := s3Verified(rolelease.CallerDaemon, "", recProject)
	unclaimed := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonUnclaimed)}
	moved := func(impl s3Impl, notFound bool) error {
		return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			refused, stored := s3ID(7), s3ID(8)
			refusal := s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
			canonical := s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
			first, err := w.newSend(ctx, rolelease.AdmissionKey(1, refused), refusal, s3Send("pub-7"))
			if err != nil {
				return err
			}
			if _, err := w.newSend(ctx, rolelease.AdmissionKey(1, stored), canonical, s3Send("pub-8")); err != nil {
				return err
			}
			original, _ := w.leases.Peek(rolelease.AdmissionKey(1, stored))
			if err := w.generationMoves(ctx, 1, s3Gen); err != nil {
				return err
			}
			if notFound {
				for _, key := range []string{rolelease.AdmissionKey(1, refused), rolelease.AdmissionKey(s3Gen, refused), rolelease.AdmissionKey(s3Gen, stored)} {
					w.leases.NotFoundOnce(key)
				}
			}
			landed := s3Landed(w)
			again, err := w.newSend(ctx, rolelease.AdmissionKey(s3Gen, refused), refusal, s3Send("pub-7"))
			if err != nil {
				return err
			}
			storedAgain, err := w.newSend(ctx, rolelease.AdmissionKey(s3Gen, stored), canonical, s3Send("pub-8"))
			_, fresh := w.leases.Peek(rolelease.AdmissionKey(s3Gen, refused))
			carried, _ := w.leases.Peek(rolelease.AdmissionKey(s3Gen, stored))
			return s3Check(err, s3Answer(first, unclaimed), s3Answer(again, unclaimed), s3Answer(storedAgain, s3StoredAnswer()),
				s3Expect(!fresh && s3Landed(w) == landed, "a retry in generation %d was decided fresh or wrote %d writes", s3Gen, s3Landed(w)-landed),
				s3Expect(string(carried.Value) == string(original.Value), "the moves carried the stored record as %q, not its original bytes %q", carried.Value, original.Value),
				s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))
		})
	}
	rows := []recRow[s3Impl]{
		{"two-moves", func(impl s3Impl) error { return moved(impl, false) }},
		{"not-found-once", func(impl s3Impl) error { return moved(impl, true) }},
	}
	onlyPrevious := s3With(real, func(i *s3Impl) {
		i.findAdmission = func(ctx context.Context, b rolelease.Bucket, g uint64, id string) (string, rolelease.Entry, bool, error) {
			for _, gen := range []uint64{g, g - 1} {
				key := rolelease.AdmissionKey(gen, id)
				if e, err := b.Get(ctx, key); err == nil && !e.Deleted {
					return key, e, true, nil
				}
			}
			return "", rolelease.Entry{}, false, nil
		}
	})
	faults := []recFault[s3Impl]{
		{"search-only-the-previous-generation", "two-moves", onlyPrevious},
		{"search-only-the-previous-generation", "not-found-once", onlyPrevious},
	}
	recRunRows(t, real, rows, faults)
}
