package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	return rolelease.SendAdmissionInput{Sender: rolelease.VerifiedSender{Caller: caller}, Project: recProject, SourceSession: recSender, Mode: mode, Authority: authority, Holder: holder}
}

func s3HolderIn(state rolelease.HolderState) *rolelease.HolderSnapshot {
	return &rolelease.HolderSnapshot{Session: recSession, Process: "proc-1", State: state, Pair: leasetest.Pair(s3Gen, 2)}
}

func s3Observed(state rolelease.HolderState) *rolelease.HolderSnapshot {
	h := s3HolderIn(state)
	h.Pair = rolelease.Pair{}
	return h
}

func s3Delivered() rolelease.RoleSendAnswer {
	return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: s3HolderIn(rolelease.HolderLive)}
}

func s3OriginOf(sender rolelease.VerifiedSender) string {
	if sender.Delegated != nil {
		return "envoy.roles.v1.send.listener." + sender.Caller.Identity
	}
	token := sender.Caller.Identity
	if sender.Caller.Kind == rolelease.CallerSession {
		token = sender.Caller.Session
	}
	return "envoy.roles.v1.send." + string(sender.Caller.Kind) + "." + token
}

func s3SendKey(generation uint64, in rolelease.SendAdmissionInput, pub string) string {
	caller, _, ok := rolelease.SendingCallerOf(in.Sender)
	if !ok {
		return ""
	}
	return rolelease.AdmissionKey(generation, rolelease.SendKeyHash(rolelease.SendingCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session}, pub))
}

func (w *s3World) newSend(ctx context.Context, generation uint64, in rolelease.SendAdmissionInput, send rolelease.CanonicalSend) (rolelease.RoleSendAnswer, error) {
	origin := s3OriginOf(in.Sender)
	w.mu.Lock()
	w.requestOrigin = origin
	w.mu.Unlock()
	in = w.impl.keyCaller(in, send)
	caller, _, ok := rolelease.SendingCallerOf(in.Sender)
	retry := s3Retry()
	retry.Projects = caller.Projects
	var found rolelease.SendLookup
	if ok {
		lease := rolelease.RoleRecord{Key: s3LeaseKey(generation, send.Role), State: rolelease.RecordAbsent}
		if in.Authority == rolelease.AuthorityLease {
			lease = s3LeasedIn(w.leases, generation, send.Role)
		}
		var err error
		found, err = w.impl.lookUp(ctx, w.leases, lease, rolelease.SendIdentity{Sender: in.Sender, PublicationID: send.PublicationID, StatedSender: send.StatedSender, At: time.Now()})
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		switch found.Step {
		case rolelease.LookupOwn, rolelease.LookupImported:
			return w.retry(ctx, found.Key, retry)
		case rolelease.LookupRefused:
			return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: rolelease.ReasonForbiddenCaller})
		}
	}
	key := found.Key
	d, err := w.impl.decideAdmission(in)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	send.Caller, send.SenderKind, send.Route, send.OriginSubject = &d.Caller, d.Caller.Kind, d.Route, origin
	if send.SenderKind == rolelease.CallerDaemon && send.Notice == nil {
		send.Notice = &rolelease.DaemonNotice{Topic: "notifications.legion.daemon.notice", Summary: "notice", Payload: "{}", DedupeKey: "dedupe-" + send.PublicationID}
	}
	switch d.Choice {
	case rolelease.ChooseRejected:
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: d.Answer.Reason})
	case rolelease.ChooseUnavailable:
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionPending})
	case rolelease.ChooseRefusal:
		route := legacyRoute(w.leases, generation)
		_, batch, err := w.impl.admitRefusal(send, found, &route, *d.Answer)
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		if err := w.apply(ctx, batch); errors.Is(err, rolelease.ErrStoreFull) {
			return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionPending})
		} else if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		return w.retry(ctx, key, retry)
	case rolelease.ChooseAction:
		legacy := rolelease.LegacySend{Send: send, Mode: in.Mode, Kind: rolelease.ActionKeep, Target: s3Target, Holder: in.Holder, MessageID: "legacy-" + send.PublicationID}
		if err := w.impl.sendAction(w, ctx, key, legacy); err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		return w.retry(ctx, key, retry)
	}
	cond, err := w.sendSelected(ctx, found, send, *d.Answer, "")
	switch {
	case errors.Is(err, rolelease.ErrStoreFull):
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionPending})
	case err != nil:
		return rolelease.RoleSendAnswer{}, err
	case cond != "":
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: cond})
	}
	return w.retry(ctx, key, retry)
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
	sourceless := func(in rolelease.SendAdmissionInput) rolelease.SendAdmissionInput {
		in.SourceSession = ""
		return in
	}
	tooLarge := func(in rolelease.SendAdmissionInput) rolelease.SendAdmissionInput {
		in.TooLarge = true
		return in
	}
	noProject := func(in rolelease.SendAdmissionInput) rolelease.SendAdmissionInput {
		in.Project = "_"
		return in
	}
	type pathCase struct {
		name   string
		in     rolelease.SendAdmissionInput
		choice rolelease.AdmissionChoice
		reason rolelease.RefusalReason
	}
	delivered := map[string]bool{"daemon-live": true, "require-running-live": true, "daemon-require-running-live": true, "operator-with-no-source-session-require-running-live": true}
	lease, ordinary, only := rolelease.AuthorityLease, rolelease.ModeOrdinary, rolelease.ModeConnectedOnly
	cases := []pathCase{
		{"session-live", s3Admission(session, ordinary, lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseCanonical, ""},
		{"session-no-holder", s3Admission(session, ordinary, lease, nil), rolelease.ChooseCanonical, ""},
		{"session-gone", s3Admission(session, ordinary, lease, s3HolderIn(rolelease.HolderGone)), rolelease.ChooseCanonical, ""},
		{"dispatch-no-holder", s3Admission(dispatch, ordinary, lease, nil), rolelease.ChooseCanonical, ""},
		{"dispatch-source-less", s3Admission(dispatch, ordinary, lease, s3HolderIn(rolelease.HolderStopped)), rolelease.ChooseCanonical, ""},
		{"operator-no-holder", s3Admission(operator, ordinary, lease, nil), rolelease.ChooseCanonical, ""},
		{"operator-with-no-source-session", sourceless(s3Admission(operator, ordinary, lease, nil)), rolelease.ChooseRefusal, rolelease.ReasonNoSourceSession},
		{"operator-with-no-source-session-live", sourceless(s3Admission(operator, ordinary, lease, s3HolderIn(rolelease.HolderLive))), rolelease.ChooseCanonical, ""},
		{"operator-with-no-source-session-unresponsive", sourceless(s3Admission(operator, ordinary, lease, s3HolderIn(rolelease.HolderUnresponsive))), rolelease.ChooseRefusal, rolelease.ReasonNoSourceSession},
		{"operator-with-no-source-session-gone", sourceless(s3Admission(operator, ordinary, lease, s3HolderIn(rolelease.HolderGone))), rolelease.ChooseRefusal, rolelease.ReasonNoSourceSession},
		{"operator-with-no-source-session-stopped", sourceless(s3Admission(operator, ordinary, lease, s3HolderIn(rolelease.HolderStopped))), rolelease.ChooseRefusal, rolelease.ReasonNoSourceSession},
		{"operator-with-no-source-session-moving", sourceless(s3Admission(operator, ordinary, rolelease.AuthorityMoving, nil)), rolelease.ChooseUnavailable, ""},
		{"operator-with-no-source-session-no-lease", sourceless(s3Admission(operator, ordinary, rolelease.AuthorityNoLease, nil)), rolelease.ChooseAction, ""},
		{"operator-with-no-source-session-require-running-live", sourceless(s3Admission(operator, only, lease, s3HolderIn(rolelease.HolderLive))), rolelease.ChooseCanonical, ""},
		{"operator-with-no-source-session-require-running-vacant", sourceless(s3Admission(operator, only, lease, nil)), rolelease.ChooseRefusal, rolelease.ReasonNoSourceSession},
		{"dispatch-with-no-source-session", sourceless(s3Admission(dispatch, ordinary, lease, nil)), rolelease.ChooseCanonical, ""},
		{"daemon-live", s3Admission(daemon, ordinary, lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseCanonical, ""},
		{"daemon-no-holder", s3Admission(daemon, ordinary, lease, nil), rolelease.ChooseRefusal, rolelease.ReasonUnclaimed},
		{"daemon-unresponsive", s3Admission(daemon, ordinary, lease, s3HolderIn(rolelease.HolderUnresponsive)), rolelease.ChooseRefusal, rolelease.ReasonHolderLapsed},
		{"daemon-gone", s3Admission(daemon, ordinary, lease, s3HolderIn(rolelease.HolderGone)), rolelease.ChooseRefusal, rolelease.ReasonHolderLapsed},
		{"require-running-live", s3Admission(session, only, lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseCanonical, ""},
		{"require-running-stopped", s3Admission(session, only, lease, s3HolderIn(rolelease.HolderStopped)), rolelease.ChooseRefusal, rolelease.ReasonSessionStopped},
		{"require-running-no-holder", s3Admission(session, only, lease, nil), rolelease.ChooseRefusal, rolelease.ReasonSessionStopped},
		{"daemon-require-running-live", s3Admission(daemon, only, lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseCanonical, ""},
		{"daemon-require-running-gone", s3Admission(daemon, only, lease, s3HolderIn(rolelease.HolderGone)), rolelease.ChooseRefusal, rolelease.ReasonSessionStopped},
		{"daemon-require-running-no-holder", s3Admission(daemon, only, lease, nil), rolelease.ChooseRefusal, rolelease.ReasonSessionStopped},
		{"dispatch-too-large", tooLarge(s3Admission(dispatch, ordinary, lease, nil)), rolelease.ChooseRefusal, rolelease.ReasonTooLarge},
		{"daemon-lapsed-too-large", tooLarge(s3Admission(daemon, ordinary, lease, s3HolderIn(rolelease.HolderGone))), rolelease.ChooseRefusal, rolelease.ReasonHolderLapsed},
		{"no-lease-authority", s3Admission(session, ordinary, rolelease.AuthorityNoLease, nil), rolelease.ChooseAction, ""},
		{"no-project-empty-scope", noProject(s3Admission(s3Verified(rolelease.CallerSession, recSender), ordinary, lease, nil)), rolelease.ChooseCanonical, ""},
		{"named-project-empty-scope", s3Admission(s3Verified(rolelease.CallerSession, recSender), ordinary, lease, nil), rolelease.ChooseRefusal, rolelease.ReasonForbiddenCaller},
		{"no-project-moving", noProject(s3Admission(s3Verified(rolelease.CallerSession, recSender), ordinary, rolelease.AuthorityMoving, nil)), rolelease.ChooseUnavailable, ""},
		{"no-project-unknown-mode", noProject(s3Admission(s3Verified(rolelease.CallerSession, recSender), "sometime", lease, nil)), rolelease.ChooseRefusal, rolelease.ReasonForbiddenMode},
		{"no-project-operator-live", sourceless(noProject(s3Admission(s3Verified(rolelease.CallerOperator, ""), ordinary, lease, s3HolderIn(rolelease.HolderLive)))), rolelease.ChooseCanonical, ""},
		{"no-project-operator-vacant", sourceless(noProject(s3Admission(s3Verified(rolelease.CallerOperator, ""), ordinary, lease, nil))), rolelease.ChooseRefusal, rolelease.ReasonNoSourceSession},
		{"role-moving", s3Admission(session, ordinary, rolelease.AuthorityMoving, nil), rolelease.ChooseUnavailable, ""},
		{"role-moving-outside-scope", s3Admission(s3Verified(rolelease.CallerSession, recSender, "OTHER"), ordinary, rolelease.AuthorityMoving, nil), rolelease.ChooseUnavailable, ""},
		{"role-moving-unknown-mode", s3Admission(session, "sometime", rolelease.AuthorityMoving, nil), rolelease.ChooseUnavailable, ""},
		{"unknown-mode", s3Admission(session, "sometime", lease, nil), rolelease.ChooseRefusal, rolelease.ReasonForbiddenMode},
		{"no-mode", s3Admission(daemon, "", lease, s3HolderIn(rolelease.HolderLive)), rolelease.ChooseRefusal, rolelease.ReasonForbiddenMode},
		{"unknown-mode-with-no-lease", s3Admission(session, "sometime", rolelease.AuthorityNoLease, nil), rolelease.ChooseRefusal, rolelease.ReasonForbiddenMode},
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
				pub := fmt.Sprintf("pub-%d", n)
				key := s3SendKey(s3Gen, c.in, pub)
				send := s3Send(pub)
				send.Project = c.in.Project
				answer, err := w.newSend(ctx, s3Gen, c.in, send)
				if err != nil {
					return err
				}
				again, err := w.newSend(ctx, s3Gen, c.in, send)
				if err != nil {
					return err
				}
				copies := len(w.mailbox.Stored())
				if c.choice == rolelease.ChooseRejected {
					recorded := s3Admissions(ctx, w)
					return s3Check(s3Expect(recorded == 0, "a rejected send wrote %d records", recorded), s3Expect(copies == 0, "a rejected send stored a copy"), s3Expect(answer.Outcome == rolelease.OutcomeRefused, "answered %+v", answer))
				}
				record, _, err := w.record(key)
				if err != nil {
					return fmt.Errorf("the answer %+v has no durable record: %w", answer, err)
				}
				if c.choice == rolelease.ChooseRefusal {
					want := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(c.reason)}
					if c.reason == rolelease.ReasonSessionStopped || c.reason == rolelease.ReasonHolderLapsed {
						want.Holder = c.in.Holder
					}
					caller, route, _ := rolelease.SendingCallerOf(c.in.Sender)
					return s3Check(s3Expect(record.State == rolelease.SendRefused && copies == 0, "the refusal recorded %s with %d copies", record.State, copies),
						s3Expect(record.Caller != nil && *record.Caller == (rolelease.SendingCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session}) && record.Route == route, "the refusal changed its caller or route: %+v %q", record.Caller, record.Route),
						s3Answer(answer, want), s3Answer(again, want))
				}
				want := s3StoredAnswer()
				if delivered[c.name] {
					want = rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: c.in.Holder}
				}
				return s3Check(s3Expect(record.State == rolelease.SendStored && copies == 1, "the canonical send recorded %s with %d copies", record.State, copies),
					s3Answer(answer, want), s3Answer(again, want))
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
				in := s3Admission(session, ordinary, lease, nil)
				key := s3SendKey(s3Gen, in, "pub-1")
				w.uncaptured = true
				answer, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
				if err != nil {
					return err
				}
				retried, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
				if err != nil {
					return err
				}
				open, _, _ := w.record(key)
				w.uncaptured = false
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				settled, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
				return s3Check(err, s3Answer(answer, s3Unavailable()), s3Answer(retried, s3Unavailable()),
					s3Expect(open.State == rolelease.SendAccepting, "the uncaptured subject left the record %s", open.State),
					s3Answer(settled, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))
			})
		}},
		{"recorded-refusal", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				in := s3Admission(session, only, lease, s3HolderIn(rolelease.HolderStopped))
				key := s3SendKey(s3Gen, in, "pub-1")
				refused, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
				if err != nil {
					return err
				}
				var states []rolelease.SendState
				for _, value := range w.values[key] {
					record, err := rolelease.DecodeAdmissionRecord(key, []byte(value))
					if err != nil {
						return err
					}
					states = append(states, record.Send.State)
				}
				landed := s3Landed(w)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				synctest.Sleep(time.Minute)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				retried, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
				stopped := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonSessionStopped), Holder: s3HolderIn(rolelease.HolderStopped)}
				return s3Check(err, s3Answer(refused, stopped), s3Answer(retried, stopped),
					s3Expect(len(states) == 2 && states[0] == rolelease.SendRefused && states[1] == rolelease.SendRefused, "the lease stream recorded states %v, want refusal creation then its first-answer anchor", states),
					s3Expect(s3Landed(w) == landed, "the anchored refusal's pass or retry wrote another batch"),
					s3Expect(len(w.mailbox.Stored()) == 0, "the refused send stored %d copies", len(w.mailbox.Stored())))
			})
		}},
		{"recorded-forbidden-caller", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				in := s3Admission(s3Verified(rolelease.CallerSession, recSender, "OTHER"), ordinary, lease, nil)
				key := s3SendKey(s3Gen, in, "pub-1")
				first, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
				if err != nil {
					return err
				}
				record, _, err := w.record(key)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				purged, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				return s3Check(err, s3Answer(first, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonForbiddenCaller)}),
					s3Expect(!record.AnsweredAt.IsZero(), "the recorded forbidden_caller answer has no first-answer time"),
					s3Expect(purged == 1, "72 hours after its answer the purge removes %d records, want the refusal", purged))
			})
		}},
		{"recorded-no-source-session", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				gone := sourceless(s3Admission(operator, ordinary, lease, s3HolderIn(rolelease.HolderGone)))
				live := sourceless(s3Admission(operator, ordinary, lease, s3HolderIn(rolelease.HolderLive)))
				key := s3SendKey(s3Gen, gone, "pub-1")
				first, err := w.newSend(ctx, s3Gen, gone, s3Send("pub-1"))
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow - time.Second)
				early, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				retried, err := w.newSend(ctx, s3Gen, live, s3Send("pub-1"))
				if err != nil {
					return err
				}
				record, _, err := w.record(key)
				if err != nil {
					return err
				}
				copies := len(w.mailbox.Stored())
				synctest.Sleep(time.Second)
				purged, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				accepted, err := w.newSend(ctx, s3Gen, live, s3Send("pub-1"))
				refusal := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonNoSourceSession)}
				return s3Check(err, s3Answer(first, refusal), s3Answer(retried, refusal),
					s3Expect(record.State == rolelease.SendRefused && record.Caller != nil && record.Caller.Kind == rolelease.CallerOperator && record.Route == rolelease.RouteDirect, "the refusal is recorded %s from %+v by %q, want the operator's own", record.State, record.Caller, record.Route),
					s3Expect(copies == 0, "the refused send stored %d copies", copies),
					s3Expect(early == 0 && purged == 1, "the purge removes %d records before 72 hours and %d at them, want none and then the refusal", early, purged),
					s3Answer(accepted, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "the accepted send stored %d copies", len(w.mailbox.Stored())))
			})
		}},
		{"full-mailbox", func(impl s3Impl) error {
			first := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				in := s3Admission(session, ordinary, lease, nil)
				key := s3SendKey(s3Gen, in, "pub-1")
				w.mailbox.SetMaxBytes(1)
				answer, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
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
				in := s3Admission(session, ordinary, lease, nil)
				key := s3SendKey(s3Gen, in, "pub-1")
				w.mailbox.SetMaxBytes(1)
				if _, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1")); err != nil {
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
			first := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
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
			ctx := context.Background()
			w := newCtlWorld(realCtl())
			if err := s3Check(w.admit(ctx, 1), w.dispatchClaim(ctx, 1), w.startControl(ctx, 1, "conn-1")); err != nil {
				return err
			}
			deliver := func() error {
				in, err := w.resultInput(s3Gen, 1, ctlOpKey(s3ID(1)), ctlWinner(1, "conn-1"), "released")
				if err != nil {
					return err
				}
				d, err := rolelease.DecideControlResult(in)
				if err != nil || d.Batch == nil {
					return err
				}
				impl.netOut(w.leases, *d.Batch)
				_, err = w.leases.Apply(ctx, *d.Batch)
				return err
			}
			w.leases.SetMaxBytes(w.leases.StoredBytes())
			waits := deliver()
			kept := w.liveOp(ctlOpKey(s3ID(1))) != nil
			w.leases.SetMaxBytes(0)
			landed := deliver()
			record, _, err := w.control(1)
			second := s3Check(err, landed,
				s3Expect(errors.Is(waits, rolelease.ErrStoreFull) && kept, "at a stream full to its limit the result's key delete answered %v and kept the key %t, want it to wait", waits, kept),
				s3Expect(w.liveOp(ctlOpKey(s3ID(1))) == nil && record.State == rolelease.ControlDone, "once room freed the key is %+v and the record %s", w.liveOp(ctlOpKey(s3ID(1))), record.State))
			return s3Check(first, second)
		}},
	}
	answerUnlanded := s3With(real, func(i *s3Impl) {
		i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
			r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err != nil {
				return rolelease.RetryDecision{}, err
			}
			if r.Send != nil && r.Send.State == rolelease.SendAccepting && retry.Waiting != "" {
				return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3StoredAnswer()}, nil
			}
			return rolelease.AnswerSendRetry(key, read, retry, now)
		}
	})
	faults := []recFault[s3Impl]{
		{"treat-no-project-as-private", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				d, err := rolelease.DecideSendAdmission(in)
				if in.Project == "_" && in.Authority != rolelease.AuthorityMoving && d.Choice == rolelease.ChooseCanonical {
					d.Choice, d.Answer = rolelease.ChooseRefusal, &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonForbiddenCaller}
				}
				return d, err
			}
		})},
		{"store-an-operator-send-that-names-no-session", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				in.SourceSession = recSender
				return rolelease.DecideSendAdmission(in)
			}
		})},
		{"answer-before-recording", "recorded-no-source-session", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				d, err := rolelease.DecideSendAdmission(in)
				if d.Choice == rolelease.ChooseRefusal {
					d.Choice = rolelease.ChooseRejected
				}
				return d, err
			}
		})},
		{"refuse-a-live-operator-send-that-names-no-session", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				d, err := rolelease.DecideSendAdmission(in)
				if d.Caller.Kind == rolelease.CallerOperator && in.SourceSession == "" && d.Choice == rolelease.ChooseCanonical {
					d.Choice, d.Answer = rolelease.ChooseRefusal, &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonNoSourceSession}
				}
				return d, err
			}
		})},
		{"refuse-before-the-role-has-moved", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				if caller, _, ok := rolelease.SendingCallerOf(in.Sender); ok && in.Authority == rolelease.AuthorityMoving && !slices.Contains(caller.Projects, in.Project) {
					in.Authority = rolelease.AuthorityLease
				}
				return rolelease.DecideSendAdmission(in)
			}
		})},
		{"store-an-unknown-mode", "admission-paths", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				if in.Mode != only {
					in.Mode = ordinary
				}
				return rolelease.DecideSendAdmission(in)
			}
		})},
		{"answer-a-recorded-forbidden-caller-with-no-anchor", "recorded-forbidden-caller", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				if !slices.Contains(retry.Projects, recProject) {
					a, err := rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: rolelease.ReasonForbiddenCaller})
					return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: a}, err
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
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
			i.decidePass = func(r rolelease.SendRecord, found rolelease.RoleCopyRead, now time.Time) (rolelease.PassDecision, error) {
				d, err := rolelease.DecidePass(r, found, now)
				if d.Step == rolelease.PassStore {
					d.Step = rolelease.PassEnd
				}
				return d, err
			}
			i.endRecord = func(key string, read rolelease.Entry, found rolelease.RoleCopyRead, now time.Time) (rolelease.SendRecord, rolelease.Batch, error) {
				return rolelease.EndRecord(key, read, wholeReadAt(found.Copies, now.Add(rolelease.OldRecordAge)), now.Add(rolelease.OldRecordAge))
			}
		})},
		{"answer-from-an-unlanded-write", "full-mailbox", answerUnlanded},
		{"answer-from-an-unlanded-write", "full-lease", answerUnlanded},
		{"unavailable-after-the-old-record-end", "full-mailbox", s3UnavailableAfterEnd(real)},
		{"settle-the-record-refused-on-the-uncaptured-subject", "uncaptured-subject", s3With(real, func(i *s3Impl) {
			i.uncapturedStore = func(w *s3World, ctx context.Context, key string) (rolelease.SendCondition, error) {
				_, read, err := w.record(key)
				if err != nil {
					return "", err
				}
				_, batch, err := rolelease.EndRecord(key, read, wholeReadAt(w.copies(ctx), time.Now().Add(rolelease.OldRecordAge)), time.Now().Add(rolelease.OldRecordAge))
				if err != nil {
					return "", err
				}
				return rolelease.ConditionPending, w.apply(ctx, batch)
			}
		})},
		{"create-the-record-accepting-then-refuse-it", "recorded-refusal", s3With(real, func(i *s3Impl) {
			i.admitRefusal = func(send rolelease.CanonicalSend, found rolelease.SendLookup, _ *rolelease.LegacyRoute, _ rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
				_, batch, err := rolelease.AdmitSend(send, s3NewAt(found.Key, send), s3Selected())
				batch.Ops = batch.Ops[:min(1, len(batch.Ops))]
				return rolelease.SendRecord{}, batch, err
			}
		})},
		{"net-out-a-replaced-or-deleted-key-version", "full-lease", s3With(real, func(i *s3Impl) {
			i.netOut = func(b *leasetest.Bucket, batch rolelease.Batch) {
				var freed int64
				for _, op := range batch.Ops {
					if e, ok := b.Peek(op.Key); ok && !e.Deleted {
						freed += leasetest.MessageBytes(op.Key, e.Value)
					}
				}
				b.SetMaxBytes(b.StoredBytes() + freed)
			}
		})},
	}
	recRunRows(t, real, rows, faults)
	recRunRows(t, s2Real(), []recRow[s2Impl]{{"full-mailbox-lost-notice", s2FullMailboxLostNotice}}, []recFault[s2Impl]{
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
			for _, stop := range []string{"admitted", "copied", "indexed", "lost-ack"} {
				errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
					key := s3Key(1)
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
			errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				first, second := s3Through("listener-1", session), s3Through("listener-2", session)
				key := s3SendKey(s3Gen, first, "pub-1")
				w.mailbox.LoseNextAnswer()
				if _, err := w.newSend(ctx, s3Gen, first, s3Send("pub-1")); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the forwarded send ended with %v, want the crash", err)
				}
				recorded, _, err := w.record(key)
				if err != nil {
					return err
				}
				answer, err := w.newSend(ctx, s3Gen, second, s3Send("pub-1"))
				return s3Check(err, s3Answer(answer, s3StoredAnswer()),
					s3Expect(recorded.OriginSubject == "envoy.roles.v1.send.listener.listener-1", "the forwarded record keeps origin %q, not L1's subject", recorded.OriginSubject),
					s3Expect(len(w.mailbox.Stored()) == 1, "the retry through L2 left %d copies", len(w.mailbox.Stored())))
			}))
			return s3Check(errs...)
		}},
		{"lost-refusal", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				cut := w.leases.Cut()
				refused, err := w.newSend(ctx, s3Gen, s3Admission(session, rolelease.ModeConnectedOnly, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderStopped)), s3Send("pub-1"))
				if err != nil {
					return err
				}
				w.leases.Restore(cut)
				accepted, err := w.newSend(ctx, s3Gen, s3Admission(session, rolelease.ModeConnectedOnly, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderLive)), s3Send("pub-1"))
				return s3Check(err, s3Expect(refused.Outcome == rolelease.OutcomeRefused, "the stopped holder answered %+v", refused), s3Answer(accepted, s3Delivered()))
			})
		}},
		{"daemon-old-id", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				unclaimed, err := w.newSend(ctx, s3Gen, s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-old"))
				if err != nil {
					return err
				}
				held := s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderLive))
				fresh, err := w.newSend(ctx, s3Gen, held, s3Send("pub-new"))
				if err != nil {
					return err
				}
				old, err := w.newSend(ctx, s3Gen, held, s3Send("pub-old"))
				refusal := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonUnclaimed)}
				return s3Check(err, s3Answer(unclaimed, refusal), s3Answer(fresh, s3Delivered()), s3Answer(old, refusal))
			})
		}},
		{"lost-record-original-id", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				in := s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
				cut := w.leases.Cut()
				if _, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1")); err != nil {
					return err
				}
				w.leases.Restore(cut)
				synctest.Sleep(time.Hour)
				answer, err := w.newSend(ctx, s3Gen, in, s3Send("pub-1"))
				return s3Check(err, s3Answer(answer, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 1, "%d copies", len(w.mailbox.Stored())))
			})
		}},
		{"other-caller", s3OtherCaller},
		{"wrapper-rebuild", func(impl s3Impl) error {
			return rcRebuiltRun(impl.recovery, "direct", s3Origin, rolelease.RouteDirect)
		}},
		{"delayed-lost-answer", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), "admitted"); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the send ended with %v, want the crash", err)
				}
				synctest.Sleep(73 * time.Hour)
				if err := w.pass(ctx, key); err != nil {
					return err
				}
				answer, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				purged, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				return s3Check(err, s3Answer(answer, s3Lost()),
					s3Expect(purged == 0, "the purge removed %d records immediately after the delayed lost answer", purged))
			})
		}},
		{"delayed-stored-answer", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				created := time.Now()
				for n := 1; n <= 2; n++ {
					if _, err := w.send(ctx, s3Key(n), s3Send(fmt.Sprintf("pub-%d", n)), "copied"); !errors.Is(err, errS3Crash) {
						return fmt.Errorf("send %d ended with %v, want the crash after copying", n, err)
					}
				}
				synctest.Sleep(73 * time.Hour)
				for n := 1; n <= 2; n++ {
					if err := w.pass(ctx, s3Key(n)); err != nil {
						return err
					}
					if err := w.wake(ctx, s3Key(n), true); err != nil {
						return err
					}
					record, read, err := w.record(s3Key(n))
					if err != nil {
						return err
					}
					if record.Copy == nil {
						return fmt.Errorf("the background pass left send %d without a copy", n)
					}
					lease := s2Lease(true)
					state := lease.Active.Projects[recProject]
					state.Handled, state.Floor = record.Copy.Sequence, record.Copy.Sequence
					lease.Active.Projects[recProject] = state
					settled, batch, err := plainSettle(s3Key(n), read, lease, nil)
					if err != nil {
						return err
					}
					if err := w.apply(ctx, batch); err != nil {
						return err
					}
					if !settled.CreatedAt.Equal(created) || !settled.AnsweredAt.IsZero() {
						return fmt.Errorf("settlement at creation+73h changed send %d's creation or selected an answer time: %+v", n, settled)
					}
				}
				unanswered, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
				if err != nil {
					return err
				}
				synctest.Sleep(time.Until(created.Add(140 * time.Hour)))
				first, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				landed := s3Landed(w)
				synctest.Sleep(5 * time.Hour)
				inside, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
				if err != nil {
					return err
				}
				again, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				kept, _, err := w.record(key)
				if err != nil {
					return err
				}
				synctest.Sleep(time.Until(created.Add(212*time.Hour)) - time.Nanosecond)
				before, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
				if err != nil {
					return err
				}
				synctest.Sleep(time.Nanosecond)
				boundary, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
				neverAnswered, _, readErr := w.record(s3Key(2))
				return s3Check(err, readErr, s3Answer(first, s3StoredAnswer()), s3Answer(again, s3StoredAnswer()),
					s3Expect(kept.CreatedAt.Equal(created) && kept.AnsweredAt.Equal(created.Add(140*time.Hour)), "the record changed its creation or first-answer time: %+v", kept),
					s3Expect(unanswered == 0 && inside == 0 && before == 0 && boundary == 1, "purges removed %d unanswered at 73h, %d at 145h, %d at 212h-1ns and %d at 212h", unanswered, inside, before, boundary),
					s3Expect(neverAnswered.State == rolelease.SendSettled && neverAnswered.AnsweredAt.IsZero(), "the never-answered background-completed record was purged or anchored: %+v", neverAnswered),
					s3Expect(landed+1 == s3Landed(w), "a same-id retry wrote before the one boundary purge"))
			})
		}},
		{"missing-answer-evidence", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				_, batch, err := impl.admitRefusal(s3Send("pub-1"), s3NewIn(w.leases, key, s3Send("pub-1")), nil, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed})
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				synctest.Sleep(100 * time.Hour)
				purged, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
				if err != nil {
					return err
				}
				landed := s3Landed(w)
				projected, err := w.retry(ctx, key, rolelease.SendRetry{Projects: []string{s2Bravo}})
				if err != nil {
					return err
				}
				hidden, _, err := w.record(key)
				if err != nil {
					return err
				}
				unchanged := landed == s3Landed(w) && hidden.AnsweredAt.IsZero()
				answer, err := w.retry(ctx, key, s3Retry())
				anchored, _, readErr := w.record(key)
				return s3Check(err, readErr,
					s3Expect(purged == 0, "the purge removed %d records with no answer evidence", purged),
					s3Answer(projected, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonForbiddenCaller)}),
					s3Expect(unchanged, "the forbidden projection wrote or selected the original outcome"),
					s3Answer(answer, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonUnclaimed)}),
					s3Expect(anchored.AnsweredAt.Equal(time.Now()), "the old record fabricated answer time %s instead of %s", anchored.AnsweredAt, time.Now()))
			})
		}},
		{"answer-anchor-full-and-lost", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if _, err := w.send(ctx, key, s3Send("pub-1"), ""); err != nil {
					return err
				}
				synctest.Sleep(time.Hour)
				w.leases.SetMaxBytes(w.leases.StoredBytes())
				waiting, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				unanswered, _, err := w.record(key)
				if err != nil {
					return err
				}
				w.leases.SetMaxBytes(0)
				w.leases.LoseNextAnswer()
				first, err := w.retry(ctx, key, s3Retry())
				if err != nil {
					return err
				}
				anchored, _, err := w.record(key)
				if err != nil {
					return err
				}
				landed := s3Landed(w)
				synctest.Sleep(time.Hour)
				again, err := w.retry(ctx, key, s3Retry())
				kept, _, readErr := w.record(key)
				return s3Check(err, readErr, s3Answer(waiting, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeUnavailable, Reason: string(rolelease.UnavailableLeaseStoreFull), RetryAfterMS: rolelease.PendingRetryAfterMS}), s3Answer(first, s3StoredAnswer()), s3Answer(again, s3StoredAnswer()),
					s3Expect(unanswered.AnsweredAt.IsZero(), "a refused anchor write selected %s", unanswered.AnsweredAt),
					s3Expect(!anchored.AnsweredAt.IsZero() && kept.AnsweredAt.Equal(anchored.AnsweredAt), "the lost CAS answer or later retry moved the anchor"),
					s3Expect(s3Landed(w) == landed, "the anchored retry wrote %d more batches", s3Landed(w)-landed))
			})
		}},
		{"concurrent-first-answer-and-post-commit-pause", func(impl s3Impl) error {
			var errs []error
			for winner := range 2 {
				errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
					key := s3Key(1)
					if _, err := w.send(ctx, key, s3Send("pub-1"), ""); err != nil {
						return err
					}
					_, original, err := w.record(key)
					if err != nil {
						return err
					}
					landed := s3Landed(w)
					var proposed [2]time.Time
					var decisions [2]rolelease.RetryDecision
					for n := range decisions {
						synctest.Sleep(time.Hour)
						proposed[n] = time.Now()
						decisions[n], err = impl.answerRetry(key, original, s3Retry(), proposed[n])
						if err != nil {
							return err
						}
						if d := decisions[n]; d.Step != rolelease.RetryPersistAnswer || d.Write == nil || d.Answer.Outcome != "" {
							return fmt.Errorf("first-answer proposal %d exposed an outcome without an anchor commit: %+v", n, d)
						}
					}
					uncommitted, _, err := w.record(key)
					if err != nil {
						return err
					}
					if !uncommitted.AnsweredAt.IsZero() || s3Landed(w) != landed {
						return errors.New("an uncommitted first-answer proposal changed storage")
					}
					if err := w.apply(ctx, *decisions[winner].Write); err != nil {
						return err
					}
					landed = s3Landed(w)
					synctest.Sleep(10 * time.Hour)
					if err := w.apply(ctx, *decisions[1-winner].Write); !errors.Is(err, rolelease.ErrConditionFailed) {
						return fmt.Errorf("the losing first-answer proposal applied after the winner: %v", err)
					}
					committed, read, err := w.record(key)
					if err != nil {
						return err
					}
					if !committed.AnsweredAt.Equal(proposed[winner]) || read.Revision == original.Revision {
						return fmt.Errorf("the first-answer CAS kept %s, want winner %d's %s at a new revision", committed.AnsweredAt, winner, proposed[winner])
					}
					resumed, err := impl.answerRetry(key, read, s3Retry(), time.Now())
					if err != nil {
						return err
					}
					if resumed.Step != rolelease.RetryAnswer || resumed.Write != nil {
						return fmt.Errorf("the first physical reply after the pause did not reuse the committed anchor: %+v", resumed)
					}
					synctest.Sleep(time.Hour)
					again, err := w.retry(ctx, key, s3Retry())
					if err != nil {
						return err
					}
					kept, read, err := w.record(key)
					if err != nil {
						return err
					}
					unchanged := kept.AnsweredAt.Equal(proposed[winner]) && s3Landed(w) == landed
					if kept.Copy == nil || !kept.WakePending {
						return fmt.Errorf("the unanswered stored record lost its copy or pending wake: %+v", kept)
					}
					synctest.Sleep(time.Until(proposed[winner].Add(72 * time.Hour)))
					withWake, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
					if err != nil {
						return err
					}
					lease := s2Lease(true)
					state := lease.Active.Projects[recProject]
					state.Handled, state.Floor = kept.Copy.Sequence, kept.Copy.Sequence
					lease.Active.Projects[recProject] = state
					if _, _, err := plainSettle(key, read, lease, nil); !errors.Is(err, rolelease.ErrRecordState) {
						return fmt.Errorf("settlement with a pending wake answered %v, want ErrRecordState", err)
					}
					if err := w.wake(ctx, key, true); err != nil {
						return err
					}
					unsettled, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
					if err != nil {
						return err
					}
					_, read, err = w.record(key)
					if err != nil {
						return err
					}
					_, batch, err := plainSettle(key, read, lease, nil)
					if err != nil {
						return err
					}
					pendingWake, err := rolelease.DecodeAdmissionRecord(key, batch.Ops[0].Value)
					if err != nil {
						return err
					}
					pendingWake.Send.WakePending, pendingWake.Send.WakeID = true, kept.WakeID
					wakeRead := read
					wakeRead.Value, err = rolelease.EncodeAdmissionRecord(key, pendingWake)
					if err != nil {
						return err
					}
					leaseKey, err := rolelease.LeaseKey(s3Gen, recRole)
					if err != nil {
						return err
					}
					if _, err := impl.purge(key, wakeRead, nil, nil, rolelease.LeaseRead{Key: leaseKey, Absent: true}, time.Now()); !errors.Is(err, rolelease.ErrRecordState) {
						return fmt.Errorf("the settled record with a pending wake allowed purge: %v", err)
					}
					if err := w.apply(ctx, batch); err != nil {
						return err
					}
					boundary, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, impl.purge)
					return s3Check(err, s3Answer(resumed.Answer, s3StoredAnswer()), s3Answer(again, s3StoredAnswer()),
						s3Expect(unchanged, "the pause or retry moved winner %d's anchor or wrote another batch", winner),
						s3Expect(withWake == 0 && unsettled == 0 && boundary == 1, "purges at winner %d's answer+72h removed %d with a pending wake, %d before settlement and %d after settlement", winner, withWake, unsettled, boundary))
				}))
			}
			return s3Check(errs...)
		}},
		{"purge-after-the-answer-window", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				refusal := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonUnclaimed)}
				unclaimed, err := w.newSend(ctx, s3Gen, s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-old"))
				if err != nil {
					return err
				}
				stored, err := w.newSend(ctx, s3Gen, s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-2"))
				if err != nil {
					return err
				}
				held := s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderLive))
				synctest.Sleep(rolelease.AnswerWindow - time.Hour)
				inside, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				kept, err := w.newSend(ctx, s3Gen, held, s3Send("pub-old"))
				if err != nil {
					return err
				}
				synctest.Sleep(time.Hour)
				past, err := purgeAdmissions(ctx, w.leases, s3Gen, recRole, w.impl.purge)
				if err != nil {
					return err
				}
				still, err := w.newSend(ctx, s3Gen, s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3Send("pub-2"))
				if err != nil {
					return err
				}
				fresh, err := w.newSend(ctx, s3Gen, held, s3Send("pub-old"))
				return s3Check(err, s3Answer(unclaimed, refusal), s3Answer(stored, s3StoredAnswer()),
					s3Expect(inside == 0, "the purge removed %d records inside the answer window", inside), s3Answer(kept, refusal),
					s3Expect(past == 1, "the purge removed %d records past the window, want the refused one and not the stored one", past),
					s3Answer(still, s3StoredAnswer()), s3Answer(fresh, s3Delivered()))
			})
		}},
	}
	freshCopies := s3With(real, func(i *s3Impl) {
		i.sendCopy = s3FreshCopyID(rolelease.SendCopy)
		i.verifyCopy = func(_ rolelease.SendRecord, _ rolelease.Published, c rolelease.MailboxCopy) (rolelease.StoredCopy, error) {
			return rolelease.StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}, nil
		}
	})
	faults := []recFault[s3Impl]{
		{"unprotected-store-then-outcome", "lost-ack", freshCopies},
		{"recompute-an-existing-answer", "lost-ack", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.RetryDecision{}, err
				}
				if r.Send != nil && r.Send.State == rolelease.SendStored {
					return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3Unavailable()}, nil
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"answer-a-missing-record-as-refused", "lost-refusal", s3With(real, func(i *s3Impl) {
			i.decideAdmission = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				in.Holder = s3HolderIn(rolelease.HolderStopped)
				return rolelease.DecideSendAdmission(in)
			}
		})},
		{"accept-a-refused-id-once-held", "daemon-old-id", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.RetryDecision{}, err
				}
				if r.Send != nil && r.Send.State == rolelease.SendRefused {
					return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3StoredAnswer()}, nil
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"republish-under-a-new-id", "lost-record-original-id", s3With(freshCopies, func(i *s3Impl) {
			i.findCopy = func(rolelease.SendRecord, []rolelease.MailboxCopy) (rolelease.StoredCopy, bool, error) {
				return rolelease.StoredCopy{}, false, nil
			}
		})},
		{"purge-before-replay-expiry", "purge-after-the-answer-window", s3With(real, func(i *s3Impl) {
			i.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				return plainPurge(key, read, index, group, lease, now.Add(rolelease.AnswerWindow))
			}
		})},
		{"purge-from-creation-not-answer", "delayed-stored-answer", s3With(real, func(i *s3Impl) {
			i.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.Batch{}, err
				}
				if record.Send != nil && !record.Send.AnsweredAt.IsZero() {
					record.Send.AnsweredAt = record.Send.CreatedAt
					read.Value, err = rolelease.EncodeAdmissionRecord(key, record)
					if err != nil {
						return rolelease.Batch{}, err
					}
				}
				return plainPurge(key, read, index, group, lease, now)
			}
		})},
		{"purge-a-never-answered-terminal-record", "delayed-stored-answer", s3With(real, func(i *s3Impl) {
			i.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.Batch{}, err
				}
				if record.Send != nil && record.Send.AnsweredAt.IsZero() {
					record.Send.AnsweredAt = record.Send.CreatedAt
					read.Value, err = rolelease.EncodeAdmissionRecord(key, record)
					if err != nil {
						return rolelease.Batch{}, err
					}
				}
				return plainPurge(key, read, index, group, lease, now)
			}
		})},
		{"commit-an-unfenced-first-answer", "concurrent-first-answer-and-post-commit-pause", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				d, err := rolelease.AnswerSendRetry(key, read, retry, now)
				if err == nil && d.Write != nil {
					for n := range d.Write.Ops {
						d.Write.Ops[n].Op = rolelease.OpPut
					}
				}
				return d, err
			}
		})},
		{"reanchor-after-the-committed-reply-pause", "concurrent-first-answer-and-post-commit-pause", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.RetryDecision{}, err
				}
				if record.Send != nil && !record.Send.AnsweredAt.IsZero() {
					record.Send.AnsweredAt = time.Time{}
					read.Value, err = rolelease.EncodeAdmissionRecord(key, record)
					if err != nil {
						return rolelease.RetryDecision{}, err
					}
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"expose-the-answer-before-its-anchor-commits", "concurrent-first-answer-and-post-commit-pause", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				d, err := rolelease.AnswerSendRetry(key, read, retry, now)
				if err != nil || d.Step != rolelease.RetryPersistAnswer {
					return d, err
				}
				read.Value = d.Write.Ops[0].Value
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"purge-a-settled-record-with-a-pending-wake", "concurrent-first-answer-and-post-commit-pause", s3With(real, func(i *s3Impl) {
			i.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.Batch{}, err
				}
				if record.Send != nil && record.Send.WakePending {
					record.Send.WakePending, record.Send.WakeID = false, ""
					read.Value, err = rolelease.EncodeAdmissionRecord(key, record)
					if err != nil {
						return rolelease.Batch{}, err
					}
				}
				return plainPurge(key, read, index, group, lease, now)
			}
		})},
		{"recompute-the-copy-digest-over-the-retrys-origin", "lost-ack", s3With(real, func(i *s3Impl) {
			i.copyOrigin = func(w *s3World, r rolelease.SendRecord) rolelease.SendRecord {
				if w.requestOrigin != "" {
					r.OriginSubject = w.requestOrigin
				}
				return r
			}
		})},
	}
	faults = append(faults, s3OtherCallerFaults(real)...)
	faults = append(faults,
		recFault[s3Impl]{"rebuild-the-record-without-the-wrappers-verified-sending-caller", "wrapper-rebuild", s3With(real, func(i *s3Impl) {
			i.recovery = rcReal().with(func(r *rcImpl) {
				r.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
					in.Copies = rcStripCallers(in.Copies)
					return rolelease.DecideRecovery(in)
				}
			})
		})},
		recFault[s3Impl]{"rebuild-the-record-under-the-key-of-its-publication-id-alone", "wrapper-rebuild", s3With(real, func(i *s3Impl) {
			i.recovery = rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
				if step.Action != rolelease.RecoverRebuild {
					return step, nil
				}
				return rcRekeyRebuild(in, step)
			})
		})},
	)
	recRunRows(t, real, rows, faults)
}

func (w *s3World) generationMoves(ctx context.Context, from, to uint64) error {
	key, err := rolelease.CompleteKey(from)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: from, From: from - 1, StreamID: leaseStream, MailboxStreamID: s3MailboxStream})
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
			refusal := s3Admission(daemon, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
			canonical := s3Admission(session, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
			refused := func(g uint64) string { return s3SendKey(g, refusal, "pub-7") }
			stored := func(g uint64) string { return s3SendKey(g, canonical, "pub-8") }
			first, err := w.newSend(ctx, 1, refusal, s3Send("pub-7"))
			if err != nil {
				return err
			}
			if _, err := w.newSend(ctx, 1, canonical, s3Send("pub-8")); err != nil {
				return err
			}
			original, _ := w.leases.Peek(stored(1))
			if err := w.generationMoves(ctx, 1, s3Gen); err != nil {
				return err
			}
			if notFound {
				for _, key := range []string{refused(1), refused(s3Gen), stored(s3Gen)} {
					w.leases.NotFoundOnce(key)
				}
			}
			landed := s3Landed(w)
			again, err := w.newSend(ctx, s3Gen, refusal, s3Send("pub-7"))
			if err != nil {
				return err
			}
			storedAgain, err := w.newSend(ctx, s3Gen, canonical, s3Send("pub-8"))
			_, fresh := w.leases.Peek(refused(s3Gen))
			carried, _ := w.leases.Peek(stored(s3Gen))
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
		i.lookUp = func(ctx context.Context, b rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
			caller, _, _ := rolelease.SendingCallerOf(send.Sender)
			hash := rolelease.SendKeyHash(rolelease.SendingCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session}, send.PublicationID)
			g := lease.Lease.Generation
			for _, gen := range []uint64{g, g - 1} {
				key := rolelease.AdmissionKey(gen, hash)
				if e, err := b.Get(ctx, key); err == nil && !e.Deleted {
					record, err := rolelease.DecodeAdmissionRecord(key, e.Value)
					return rolelease.SendLookup{Step: rolelease.LookupOwn, Key: key, Read: e, Record: record}, err
				}
			}
			return rolelease.SendLookup{Step: rolelease.LookupNew, Key: rolelease.AdmissionKey(g, hash), Lease: lease}, nil
		}
	})
	faults := []recFault[s3Impl]{
		{"search-only-the-previous-generation", "two-moves", onlyPrevious},
		{"search-only-the-previous-generation", "not-found-once", onlyPrevious},
	}
	recRunRows(t, real, rows, faults)
}

func s3Through(listener string, inner rolelease.VerifiedCaller) rolelease.SendAdmissionInput {
	outer := rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: listener, Process: "proc-" + listener, Projects: []string{recProject}}
	in := s3Admission(outer, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
	in.Sender.Delegated = &inner
	return in
}

func s3StatedBy(pub, stated string) rolelease.CanonicalSend {
	send := s3Send(pub)
	send.StatedSender = stated
	return send
}

func s3Admissions(ctx context.Context, w *s3World) int {
	listing, err := w.leases.List(ctx, "adm.>")
	if err != nil {
		return -1
	}
	n := 0
	for _, e := range listing.Entries {
		if !e.Deleted {
			n++
		}
	}
	return n
}

func s3CopyIDs(w *s3World) []string {
	var ids []string
	for _, c := range w.mailbox.Stored() {
		ids = append(ids, c.MsgID)
	}
	return ids
}

func s3OtherCaller(impl s3Impl) error {
	first := s3Verified(rolelease.CallerSession, recSender, recProject)
	restarted, moved, other := first, first, first
	restarted.Process = "proc-10"
	moved.Projects = []string{"OTHER"}
	other.Session = "ses_03other"
	via := func(caller rolelease.VerifiedCaller, listener string) rolelease.SendAdmissionInput {
		if listener == "" {
			return s3Admission(caller, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
		}
		return s3Through(listener, caller)
	}
	var errs []error
	for _, stated := range []string{recSender, ""} {
		errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			listener, otherStated := "listener-1", other.Session
			if stated == "" {
				listener, otherStated = "", ""
			}
			key := s3SendKey(s3Gen, via(first, listener), "pub-1")
			recorded, err := w.newSend(ctx, s3Gen, via(first, listener), s3StatedBy("pub-1", stated))
			if err != nil {
				return err
			}
			before, _ := w.leases.Peek(key)
			var errs []error
			for name, retry := range map[string]rolelease.SendAdmissionInput{"after a restart": via(restarted, listener), "through a second listener": s3Through("listener-2", first), "as first sent": via(first, listener)} {
				answer, err := w.newSend(ctx, s3Gen, retry, s3StatedBy("pub-1", stated))
				errs = append(errs, err, s3Expect(answer == recorded && answer.Outcome == rolelease.OutcomeStored, "the retry %s answered %+v, want the recorded %+v", name, answer, recorded))
			}
			errs = append(errs, s3Expect(s3Admissions(ctx, w) == 1 && len(w.mailbox.Stored()) == 1, "the first session's retries left %d records and %d copies", s3Admissions(ctx, w), len(w.mailbox.Stored())))
			own, err := w.newSend(ctx, s3Gen, via(other, listener), s3StatedBy("pub-1", otherStated))
			after, _ := w.leases.Peek(key)
			ids := s3CopyIDs(w)
			errs = append(errs, err, s3Answer(own, s3StoredAnswer()),
				s3Expect(s3Admissions(ctx, w) == 2, "the second session's send left %d records, want a record of its own", s3Admissions(ctx, w)),
				s3Expect(after.Revision == before.Revision && string(after.Value) == string(before.Value), "the second session's send changed the first record"),
				s3Expect(len(ids) == 2 && ids[0] != ids[1], "the two sessions' sends stored the copies %v, want two copies of distinct ids", ids))
			landed := s3Landed(w)
			refused, err := w.newSend(ctx, s3Gen, via(moved, listener), s3StatedBy("pub-1", stated))
			return s3Check(append(errs, err, s3Answer(refused, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonForbiddenCaller)}),
				s3Expect(s3Landed(w) == landed, "the forbidden-caller refusal wrote %d writes", s3Landed(w)-landed))...)
		}))
	}
	dispatch := s3Verified(rolelease.CallerDispatch, "", recProject)
	withSession := dispatch
	withSession.Session = "ses_04dispatch"
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		recorded, err := w.newSend(ctx, s3Gen, via(dispatch, ""), s3StatedBy("pub-1", ""))
		if err != nil {
			return err
		}
		again, err := w.newSend(ctx, s3Gen, via(withSession, ""), s3StatedBy("pub-1", ""))
		return s3Check(err, s3Answer(recorded, s3StoredAnswer()), s3Answer(again, recorded),
			s3Expect(s3Admissions(ctx, w) == 1, "the dispatch-kind retry with another session value left %d records", s3Admissions(ctx, w)))
	}))
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		fromSession, err := w.newSend(ctx, s3Gen, via(first, ""), s3StatedBy("pub-1", ""))
		if err != nil {
			return err
		}
		fromDispatch, err := w.newSend(ctx, s3Gen, via(dispatch, ""), s3StatedBy("pub-1", ""))
		ids := s3CopyIDs(w)
		return s3Check(err, s3Answer(fromSession, s3StoredAnswer()), s3Answer(fromDispatch, s3StoredAnswer()),
			s3Expect(s3Admissions(ctx, w) == 2, "the session's and Dispatch's sends left %d records", s3Admissions(ctx, w)),
			s3Expect(len(ids) == 2 && ids[0] != ids[1], "the session's and Dispatch's sends stored the copies %v, want two copies of distinct ids", ids))
	}))
	return s3Check(errs...)
}

func s3OtherCallerFaults(real s3Impl) []recFault[s3Impl] {
	keyedBy := func(change func(in rolelease.SendAdmissionInput, send rolelease.CanonicalSend, caller *rolelease.VerifiedCaller)) s3Impl {
		return s3With(real, func(i *s3Impl) {
			i.keyCaller = func(in rolelease.SendAdmissionInput, send rolelease.CanonicalSend) rolelease.SendAdmissionInput {
				target := &in.Sender.Caller
				if in.Sender.Delegated != nil {
					inner := *in.Sender.Delegated
					in.Sender.Delegated, target = &inner, &inner
				}
				change(in, send, target)
				return in
			}
		})
	}
	return []recFault[s3Impl]{
		{"key-the-record-by-the-publication-id-alone", "other-caller", keyedBy(func(_ rolelease.SendAdmissionInput, _ rolelease.CanonicalSend, c *rolelease.VerifiedCaller) {
			c.Kind, c.Identity, c.Session = rolelease.CallerSession, "anyone", "ses_00anyone"
		})},
		{"key-a-session-caller-by-kind-and-identity-only", "other-caller", keyedBy(func(_ rolelease.SendAdmissionInput, _ rolelease.CanonicalSend, c *rolelease.VerifiedCaller) {
			if c.Kind == rolelease.CallerSession {
				c.Session = "ses_00shared"
			}
		})},
		{"hold-the-process-or-the-listener-in-the-key", "other-caller", keyedBy(func(in rolelease.SendAdmissionInput, _ rolelease.CanonicalSend, c *rolelease.VerifiedCaller) {
			c.Identity += "/" + c.Process
			if in.Sender.Delegated != nil {
				c.Identity += "/" + in.Sender.Caller.Identity
			}
		})},
		{"hold-the-stated-sender-in-the-key", "other-caller", keyedBy(func(_ rolelease.SendAdmissionInput, send rolelease.CanonicalSend, c *rolelease.VerifiedCaller) {
			c.Kind, c.Identity, c.Session = rolelease.CallerSession, "stated:"+send.StatedSender, "ses_00stated"
		})},
		{"hold-the-session-in-the-key-of-a-dispatch-caller", "other-caller", keyedBy(func(_ rolelease.SendAdmissionInput, _ rolelease.CanonicalSend, c *rolelease.VerifiedCaller) {
			if c.Kind == rolelease.CallerDispatch {
				c.Identity += "/" + c.Session
			}
		})},
		{"compute-the-copy-digest-over-the-destination", "other-caller", s3With(real, func(i *s3Impl) {
			i.copyOrigin = func(_ *s3World, r rolelease.SendRecord) rolelease.SendRecord {
				r.OriginSubject = s3Mailbox
				return r
			}
		})},
	}
}

func rcLossOfAnUnknownCopyNeedsItsNonce(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, _, err := rcEndedLost(ctx, w, true)
		if err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		record.Original, record.AnsweredAt = nil, time.Time{}
		key := rolelease.AdmissionKey(w.gen, w.ids[m.pub])
		value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
		if err != nil {
			return err
		}
		read := rolelease.Entry{Key: key, Value: value, Revision: w.entry(key).Revision}
		own := rcExactNotice(key, read)
		own.StoredAt = record.CreatedAt.Add(time.Second)
		other := *own
		other.MsgID, other.Original = rolelease.NoticeMsgID(m.pub, s3Hex(0x99)), &rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 99}
		retry := func(notice *rolelease.SentNotice) (rolelease.RetryDecision, error) {
			return impl.answer(key, read, rolelease.SendRetry{Projects: []string{recProject}, Owner: rolelease.OwnerRead{Notice: notice}}, time.Now())
		}
		untold, untoldErr := retry(&other)
		told, toldErr := retry(own)
		return errors.Join(untoldErr, toldErr, s3Answer(untold.Answer, s3Unavailable()),
			s2Expect(untold.Step == rolelease.RetryAnswer, "on a notice of another nonce, for a loss whose copy no record names, the retry takes the step %s", untold.Step),
			s2Expect(told.Step == rolelease.RetryPersistAnswer, "on the loss's own notice the retry takes the step %s, want %s", told.Step, rolelease.RetryPersistAnswer))
	})
}

func rcTakeNoticeByItsTime() rcImpl {
	return rcReal().with(func(i *rcImpl) {
		i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
			record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if notice := retry.Owner.Notice; err == nil && notice != nil && record.Send.OriginalCopy() == nil && !notice.StoredAt.Before(record.Send.CreatedAt) {
				retry.Owner.Notice = rcExactNotice(key, read)
			}
			return rolelease.AnswerSendRetry(key, read, retry, now)
		}
	})
}

func TestAnUndecidedRoleAnswersEachSendUnavailable(t *testing.T) {
	type impl struct {
		send    func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error)
		refusal func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, route *rolelease.LegacyRoute, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error)
		retry   func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error)
		owner   func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, key string, read rolelease.Entry) (rolelease.OwnerRead, error)
	}
	real := impl{send: rolelease.AdmitSend, refusal: rolelease.AdmitRefusal, retry: rolelease.AnswerSendRetry, owner: rolelease.ReadOwner}
	with := func(change func(i *impl)) impl {
		i := real
		change(&i)
		return i
	}
	refused := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped}
	forms := func(run func(ctx context.Context, w *copyWorld, m s2Msg, lease rolelease.RoleRecord, form string) error) error {
		var errs []error
		for _, form := range []string{"marked", "bare"} {
			errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.closeAs(form)
				lease, err := w.read().Record()
				if err != nil {
					return err
				}
				return run(ctx, w, m, lease, form)
			}))
		}
		return errors.Join(errs...)
	}
	rows := []recRow[impl]{
		{"a-new-send", func(i impl) error {
			return forms(func(_ context.Context, _ *copyWorld, _ s2Msg, lease rolelease.RoleRecord, form string) error {
				lookup := rolelease.SendLookup{Step: rolelease.LookupNew, Key: s3Key(9), Lease: lease}
				_, batch, err := i.send(s3Send("pub-9"), lookup, s3Selected())
				return s2Expect(errors.Is(err, rolelease.ErrUndecided) && len(batch.Ops) == 0, "%s: a new send writes %d keys, %v", form, len(batch.Ops), err)
			})
		}},
		{"a-new-refusal", func(i impl) error {
			return forms(func(_ context.Context, w *copyWorld, _ s2Msg, lease rolelease.RoleRecord, form string) error {
				lookup := rolelease.SendLookup{Step: rolelease.LookupNew, Key: s3Key(9), Lease: lease}
				route := rolelease.LegacyRoute{Lease: w.read()}
				_, batch, err := i.refusal(s3Send("pub-9"), lookup, nil, refused)
				_, routed, routedErr := i.refusal(s3Send("pub-9"), lookup, &route, refused)
				return errors.Join(s2Expect(errors.Is(err, rolelease.ErrUndecided) && len(batch.Ops) == 0, "%s: a new refusal writes %d keys, %v", form, len(batch.Ops), err),
					s2Expect(errors.Is(routedErr, rolelease.ErrUndecided) && len(routed.Ops) == 0, "%s: a new refusal by the old route writes %d keys, %v", form, len(routed.Ops), routedErr))
			})
		}},
		{"a-retry-of-an-answered-send", func(i impl) error {
			return forms(func(_ context.Context, w *copyWorld, m s2Msg, lease rolelease.RoleRecord, form string) error {
				unasked, err := i.retry(m.key, w.entry(m.key), rolelease.SendRetry{Projects: []string{recProject}, Lease: lease}, time.Now())
				if err != nil {
					return err
				}
				if err := w.changeSend(m, func(s *rolelease.SendRecord) { s.AnsweredAt = time.Now().UTC() }); err != nil {
					return err
				}
				hidden, hiddenErr := i.retry(m.key, w.entry(m.key), rolelease.SendRetry{Lease: lease}, time.Now())
				answered, err := i.retry(m.key, w.entry(m.key), rolelease.SendRetry{Projects: []string{recProject}, Lease: lease}, time.Now())
				errs := []error{err, hiddenErr}
				for what, d := range map[string]rolelease.RetryDecision{"a send with no first answer": unasked, "an answered send": answered, "a send of a project that its caller lost": hidden} {
					errs = append(errs, s2Expect(d.Step == rolelease.RetryAnswer && d.Write == nil && d.Copy == nil && d.Answer.Outcome == rolelease.OutcomeUnavailable && d.Answer.RetryAfterMS == rolelease.PendingRetryAfterMS,
						"%s: the retry of %s takes the step %q with the answer %+v and writes %t", form, what, d.Step, d.Answer, d.Write != nil))
				}
				return errors.Join(errs...)
			})
		}},
		{"the-owner-of-an-answer", func(i impl) error {
			return forms(func(ctx context.Context, w *copyWorld, m s2Msg, lease rolelease.RoleRecord, form string) error {
				owner, err := i.owner(ctx, w.leases, lease, m.key, w.entry(m.key))
				group, groupErr := rolelease.ReadGroupOwner(ctx, w.leases, lease, rolelease.ImportGroup{Outcome: rolelease.ImportOutcome{Final: rolelease.ImportLost}})
				return errors.Join(s2Expect(errors.Is(err, rolelease.ErrUndecided) && owner.Send == nil, "%s: the read gives the owner %+v, %v", form, owner.Send, err),
					s2Expect(errors.Is(groupErr, rolelease.ErrUndecided) && group.Group == nil, "%s: the read gives the group %+v, %v", form, group.Group, groupErr))
			})
		}},
	}
	unmarked := func(lease rolelease.RoleRecord) rolelease.RoleRecord {
		lease.Lease.Undecided = nil
		return lease
	}
	recRunRows(t, real, rows, []recFault[impl]{
		{"admit-on-the-active-state-alone", "a-new-send", with(func(i *impl) {
			i.send = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
				lookup.Lease = unmarked(lookup.Lease)
				return rolelease.AdmitSend(send, lookup, answer)
			}
		})},
		{"record-a-refusal-on-the-active-state-alone", "a-new-refusal", with(func(i *impl) {
			i.refusal = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, route *rolelease.LegacyRoute, answer rolelease.SelectedAnswer) (rolelease.SendRecord, rolelease.Batch, error) {
				lookup.Lease = unmarked(lookup.Lease)
				return rolelease.AdmitRefusal(send, lookup, route, answer)
			}
		})},
		{"answer-a-retry-from-its-record", "a-retry-of-an-answered-send", with(func(i *impl) {
			i.retry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				retry.Lease = unmarked(retry.Lease)
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"read-the-owner-on-the-active-state-alone", "the-owner-of-an-answer", with(func(i *impl) {
			i.owner = func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, key string, read rolelease.Entry) (rolelease.OwnerRead, error) {
				return rolelease.ReadOwner(ctx, bucket, unmarked(lease), key, read)
			}
		})},
	})
}

func TestAPurgeKeepsTheSendOfACopyThatStillOwes(t *testing.T) {
	type purge func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, copies rolelease.CopyRecords, now time.Time) (rolelease.Batch, error)
	rows := []recRow[purge]{{"by-the-copys-record", func(purge purge) error {
		var errs []error
		for state, purges := range map[rolelease.CopyState]bool{"": true, rolelease.CopyUnread: false, rolelease.CopyPending: false, rolelease.CopyTold: true} {
			errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if err := w.changeSend(m, func(s *rolelease.SendRecord) {
					s.State, s.AnsweredAt = rolelease.SendSettled, time.Now().UTC()
				}); err != nil {
					return err
				}
				if state != "" {
					w.recorded(m.copy, state)
				}
				synctest.Sleep(rolelease.AnswerWindow)
				batch, err := purge(m.key, w.entry(m.key), nil, nil, w.read(), w.copyRecords(), time.Now())
				if purges {
					return errors.Join(err, s2Expect(len(batch.Ops) > 0, "the send of a copy that says %q stays", state))
				}
				return s2Expect(errors.Is(err, rolelease.ErrRecordState) && len(batch.Ops) == 0, "the send of a copy that says %q is purged with %d keys, %v", state, len(batch.Ops), err)
			}))
		}
		return errors.Join(errs...)
	}}}
	recRunRows(t, purge(rolelease.PurgeSendRecord), rows, []recFault[purge]{
		{"purge-without-the-copy-records", "by-the-copys-record", func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, _ rolelease.CopyRecords, now time.Time) (rolelease.Batch, error) {
			return plainPurge(key, read, index, group, lease, now)
		}},
	})
}
