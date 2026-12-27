package rolelease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	mkHolder = "ses-a"
	mkOther  = "ses-b"
)

type mkImpl struct {
	state func(rolelease.Holder, rolelease.Presence, rolelease.MarkEvidence) (rolelease.HolderState, error)
	claim func(rolelease.LeaseRead, rolelease.ClaimRequest, rolelease.Presence, rolelease.MarkEvidence) (rolelease.ClaimDecision, error)
	reap  func(rolelease.LeaseRead, rolelease.Presence, rolelease.MarkEvidence) (rolelease.ReapDecision, error)
}

func mkReal() mkImpl {
	return mkImpl{
		state: func(h rolelease.Holder, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.HolderState, error) {
			return rolelease.HolderStateOf(context.Background(), h, p, m, time.Now())
		},
		claim: func(read rolelease.LeaseRead, req rolelease.ClaimRequest, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.ClaimDecision, error) {
			return rolelease.DecideClaim(context.Background(), read, req, p, m, time.Now(), false)
		},
		reap: func(read rolelease.LeaseRead, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.ReapDecision, error) {
			return rolelease.DecideReap(context.Background(), read, p, m, time.Now())
		},
	}
}

func mkReading(change func(rolelease.MarkEvidence) rolelease.MarkEvidence) mkImpl {
	real := mkReal()
	return mkImpl{
		state: func(h rolelease.Holder, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.HolderState, error) {
			return real.state(h, p, change(m))
		},
		claim: func(read rolelease.LeaseRead, req rolelease.ClaimRequest, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.ClaimDecision, error) {
			return real.claim(read, req, p, change(m))
		},
		reap: func(read rolelease.LeaseRead, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.ReapDecision, error) {
			return real.reap(read, p, change(m))
		},
	}
}

func mkEvidence() []rolelease.MarkEvidence {
	var all []rolelease.MarkEvidence
	for _, session := range []string{mkHolder, mkOther, ""} {
		for _, state := range []rolelease.MarkState{rolelease.MarkUnknown, rolelease.MarkStanding, rolelease.MarkEnded, rolelease.MarkAbsentConfirmed, "absent"} {
			for _, basis := range []rolelease.MarkBasis{rolelease.MarkUnqualified, rolelease.MarkFenced, rolelease.MarkDecisionFence, "cached"} {
				all = append(all, rolelease.MarkEvidence{Session: session, State: state, Basis: basis})
			}
		}
	}
	return all
}

func mkProves(m rolelease.MarkEvidence) (standing, clear bool) {
	if m.Session != mkHolder || m.Basis != rolelease.MarkDecisionFence {
		return false, false
	}
	return m.State == rolelease.MarkStanding, m.State == rolelease.MarkEnded || m.State == rolelease.MarkAbsentConfirmed
}

func mkLease(change func(*rolelease.Holder)) (rolelease.Lease, rolelease.LeaseRead, error) {
	h := clHolder(mkHolder, "proc-a", 1, time.Now())
	if change != nil {
		change(&h)
	}
	value, err := rolelease.EncodeLease(clHeld(h, 4))
	if err != nil {
		return rolelease.Lease{}, rolelease.LeaseRead{}, err
	}
	lease, err := rolelease.DecodeLease(leaseKey, value)
	return lease, rolelease.LeaseRead{Key: leaseKey, Found: true, Entry: rolelease.Entry{Key: leaseKey, Value: value, Revision: 9}}, err
}

func mkEachAge(check func(m rolelease.MarkEvidence, presence *leasetest.Presence, age time.Duration) error, ages ...time.Duration) error {
	presence := leasetest.NewPresence()
	started := time.Now()
	presence.Heartbeat(mkHolder, "proc-a", started)
	var errs []error
	for _, age := range ages {
		synctest.Sleep(time.Until(started.Add(age)))
		for _, m := range mkEvidence() {
			if err := check(m, presence, age); err != nil {
				errs = append(errs, fmt.Errorf("at %s of age with %+v: %w", age, m, err))
			}
		}
	}
	return errors.Join(errs...)
}

func mkStates(impl mkImpl) error {
	h := clHolder(mkHolder, "proc-a", 1, time.Now())
	return mkEachAge(func(m rolelease.MarkEvidence, presence *leasetest.Presence, age time.Duration) error {
		_, clear := mkProves(m)
		want := rolelease.HolderUnresponsive
		switch {
		case age <= rolelease.LiveWindow:
			want = rolelease.HolderLive
		case age >= rolelease.PresenceExpiry && clear:
			want = rolelease.HolderGone
		}
		got, err := impl.state(h, presence, m)
		return errors.Join(err, s3Expect(got == want, "the holder reads %s, want %s", got, want))
	}, 299*time.Second, 300*time.Second, 301*time.Second, rolelease.PresenceExpiry-time.Second, rolelease.PresenceExpiry)
}

func mkClaimed(read rolelease.LeaseRead, before rolelease.Lease, d rolelease.ClaimDecision, want rolelease.ClaimOutcome, by string) error {
	if d.Outcome != want {
		return fmt.Errorf("the claim answers %s, want %s", d.Outcome, want)
	}
	if want != rolelease.ClaimGranted {
		return s3Expect(d.Write == nil && d.Lease != nil && *d.Lease.Active.Holder == *before.Active.Holder && d.Lease.Active.Pair == before.Active.Pair, "the claim that answers %s writes %+v and names %+v", want, d.Write, d.Lease)
	}
	if d.Write == nil || d.Write.Ops[0].Revision != read.Entry.Revision {
		return fmt.Errorf("the granted claim writes %+v", d.Write)
	}
	after, err := rolelease.DecodeLease(leaseKey, d.Write.Ops[0].Value)
	if err != nil {
		return err
	}
	return s3Expect(after.Active.Holder.Session == by && after.Active.Pair.Count == before.Active.Pair.Count+1, "the granted claim leaves %s at %+v", after.Active.Holder.Session, after.Active.Pair)
}

func mkClaims(impl mkImpl) error {
	before, read, err := mkLease(nil)
	if err != nil {
		return err
	}
	return mkEachAge(func(m rolelease.MarkEvidence, presence *leasetest.Presence, age time.Duration) error {
		standing, clear := mkProves(m)
		marked := rolelease.ClaimUnavailable
		switch {
		case standing:
			marked = rolelease.ClaimHeld
		case clear:
			marked = rolelease.ClaimGranted
		}
		soft := marked
		if age <= rolelease.LiveWindow {
			soft = rolelease.ClaimHeld
		}
		own := rolelease.ClaimGranted
		if age < rolelease.LiveWindow {
			own = rolelease.ClaimHeld
		}
		successor := softClaim(mkOther, "proc-a", 2)
		successor.Predecessor = mkHolder
		foreign := softClaim(mkOther, "proc-b", 2)
		foreign.Projects = []string{clOther}
		var errs []error
		for _, c := range []struct {
			name string
			req  rolelease.ClaimRequest
			want rolelease.ClaimOutcome
		}{
			{"another session's soft claim", softClaim(mkOther, "proc-b", 2), soft},
			{"a successor's soft claim", successor, marked},
			{"another session's hard claim", hardClaim(mkOther, "proc-b", 2), rolelease.ClaimGranted},
			{"the holder session's new process", softClaim(mkHolder, "proc-c", 2), own},
			{"a claim outside its projects", foreign, rolelease.ClaimForbidden},
		} {
			d, err := impl.claim(read, c.req, presence, m)
			if err == nil {
				err = mkClaimed(read, before, d, c.want, c.req.Session)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
			}
		}
		return errors.Join(errs...)
	}, 0, 299*time.Second, 300*time.Second, 301*time.Second, rolelease.PresenceExpiry)
}

func mkReaped(read rolelease.LeaseRead, before rolelease.Lease, d rolelease.ReapDecision, m rolelease.MarkEvidence, due bool) error {
	standing, clear := mkProves(m)
	want := rolelease.ReapWithheld
	switch {
	case !due || standing:
		want = rolelease.ReapKept
	case clear:
		want = rolelease.ReapReaped
	}
	if d.Outcome != want {
		return fmt.Errorf("the reap answers %s, want %s", d.Outcome, want)
	}
	if want != rolelease.ReapReaped {
		return s3Expect(d.Write == nil && d.Lease != nil && d.Lease.Active.Holder != nil && d.Lease.Active.Pair == before.Active.Pair, "the reap that answers %s writes %+v and leaves %+v", want, d.Write, d.Lease)
	}
	after, err := rolelease.DecodeLease(leaseKey, d.Write.Ops[0].Value)
	if err != nil {
		return err
	}
	return s3Expect(d.Write.Ops[0].Revision == read.Entry.Revision && after.Active.Holder == nil && after.Active.Pair.Count == before.Active.Pair.Count+1, "the reap leaves %+v", after.Active)
}

func mkReaps(impl mkImpl) error {
	before, read, err := mkLease(nil)
	if err != nil {
		return err
	}
	return mkEachAge(func(m rolelease.MarkEvidence, presence *leasetest.Presence, age time.Duration) error {
		d, err := impl.reap(read, presence, m)
		if err != nil {
			return err
		}
		return mkReaped(read, before, d, m, age >= rolelease.PresenceExpiry)
	}, 301*time.Second, rolelease.PresenceExpiry-time.Second, rolelease.PresenceExpiry)
}

func mkHandBacks(impl mkImpl) error {
	marked, read, err := mkLease(func(h *rolelease.Holder) { h.HandBack = &rolelease.HandBack{AgeBase: rolelease.RecordTime(time.Now())} })
	if err != nil {
		return err
	}
	return mkEachAge(func(m rolelease.MarkEvidence, presence *leasetest.Presence, age time.Duration) error {
		presence.Heartbeat(mkHolder, "proc-a", time.Now())
		d, err := impl.reap(read, presence, m)
		if err != nil {
			return err
		}
		return mkReaped(read, marked, d, m, age >= rolelease.LiveWindow)
	}, 299*time.Second, 300*time.Second, 301*time.Second)
}

func TestSuspendMarkEvidenceProtectsRoleDecisions(t *testing.T) {
	real := mkReal()
	skipMark := func(m rolelease.MarkEvidence) rolelease.MarkEvidence { return leasetest.NoMark(mkHolder) }
	successorFirst := real
	successorFirst.claim = func(read rolelease.LeaseRead, req rolelease.ClaimRequest, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.ClaimDecision, error) {
		if req.Predecessor == mkHolder {
			m = skipMark(m)
		}
		return real.claim(read, req, p, m)
	}
	handBackFirst := real
	handBackFirst.reap = func(read rolelease.LeaseRead, p rolelease.Presence, m rolelease.MarkEvidence) (rolelease.ReapDecision, error) {
		return real.reap(read, p, skipMark(m))
	}
	unknownAsAbsent := mkReading(func(m rolelease.MarkEvidence) rolelease.MarkEvidence {
		if m.State == rolelease.MarkUnknown {
			m.State = rolelease.MarkAbsentConfirmed
		}
		return m
	})
	cachedFence := mkReading(func(m rolelease.MarkEvidence) rolelease.MarkEvidence {
		if m.Basis == rolelease.MarkFenced {
			m.Basis = rolelease.MarkDecisionFence
		}
		return m
	})
	anySession := mkReading(func(m rolelease.MarkEvidence) rolelease.MarkEvidence {
		m.Session = mkHolder
		return m
	})
	recRunRows(t, real, []recRow[mkImpl]{
		{"holder-state", mkStates}, {"claim", mkClaims}, {"reap", mkReaps}, {"hand-back", mkHandBacks},
	}, []recFault[mkImpl]{
		{"unknown-reads-as-absent", "holder-state", unknownAsAbsent},
		{"unknown-reads-as-absent", "claim", unknownAsAbsent},
		{"unknown-reads-as-absent", "reap", unknownAsAbsent},
		{"a-replica's-fence-takes-the-role", "claim", cachedFence},
		{"a-replica's-fence-takes-the-role", "reap", cachedFence},
		{"a-replica's-fence-reads-gone", "holder-state", cachedFence},
		{"another-holder's-evidence", "claim", anySession},
		{"another-holder's-evidence", "hand-back", anySession},
		{"a-successor-takes-a-marked-holder", "claim", successorFirst},
		{"reap-a-marked-hand-back", "hand-back", handBackFirst},
	})
}

type mkSend struct {
	decide  func(rolelease.SendAdmissionInput) (rolelease.SendAdmission, error)
	admit   func(*rcWorld, context.Context, string, rolelease.CanonicalSend, rolelease.SelectedAnswer) (s2Msg, error)
	marked  func(rolelease.SendRecord) bool
	recover rcImpl
}

func mkSendReal() mkSend {
	return mkSend{
		decide: rolelease.DecideSendAdmission,
		admit: func(w *rcWorld, ctx context.Context, key string, send rolelease.CanonicalSend, answer rolelease.SelectedAnswer) (s2Msg, error) {
			return w.admitSelected(ctx, key, send, answer, "")
		},
		marked:  rolelease.SendRecord.StoredForMark,
		recover: rcReal(),
	}
}

func (i mkSend) with(change func(*mkSend)) mkSend {
	change(&i)
	return i
}

func mkMark(state rolelease.MarkState, basis rolelease.MarkBasis) rolelease.MarkEvidence {
	return rolelease.MarkEvidence{Session: recSession, State: state, Basis: basis}
}

func mkCovers(state rolelease.ApplicabilityState) rolelease.MarkApplicability {
	return rolelease.MarkApplicability{Session: recSession, Project: recProject, State: state}
}

func mkDaemonSend(m rolelease.MarkEvidence, a rolelease.MarkApplicability) rolelease.SendAdmissionInput {
	in := s3Admission(s3Verified(rolelease.CallerDaemon, "", recProject), rolelease.ModeOrdinary, rolelease.AuthorityLease, s3HolderIn(rolelease.HolderUnresponsive))
	in.ReadsMarked, in.Mark, in.MarkApplies = true, m, a
	return in
}

func mkAdmissions(impl mkSend) error {
	lapsed := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonHolderLapsed}
	stored := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
	stopped := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped}
	unclaimed := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed}
	delivered := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered}
	standing, included := mkMark(rolelease.MarkStanding, rolelease.MarkFenced), mkCovers(rolelease.ApplicabilityIncluded)
	type sendCase struct {
		name     string
		in       rolelease.SendAdmissionInput
		choice   rolelease.AdmissionChoice
		answer   rolelease.SelectedAnswer
		withheld rolelease.Withheld
	}
	var cases []sendCase
	add := func(name string, in rolelease.SendAdmissionInput, answer rolelease.SelectedAnswer, withheld rolelease.Withheld) {
		choice := rolelease.ChooseCanonical
		switch {
		case withheld != "":
			choice = rolelease.ChooseUnavailable
		case answer.Outcome == rolelease.OutcomeRefused:
			choice = rolelease.ChooseRefusal
		}
		cases = append(cases, sendCase{name, in, choice, answer, withheld})
	}
	for _, basis := range []rolelease.MarkBasis{rolelease.MarkFenced, rolelease.MarkDecisionFence} {
		on := func(state rolelease.MarkState) rolelease.MarkEvidence { return mkMark(state, basis) }
		add("standing and included "+string(basis), mkDaemonSend(on(rolelease.MarkStanding), included), stored, "")
		add("standing and excluded "+string(basis), mkDaemonSend(on(rolelease.MarkStanding), mkCovers(rolelease.ApplicabilityExcluded)), lapsed, "")
		add("standing and unknown projects "+string(basis), mkDaemonSend(on(rolelease.MarkStanding), rolelease.MarkApplicability{}), rolelease.SelectedAnswer{}, rolelease.WithheldApplicability)
		for _, state := range []rolelease.MarkState{rolelease.MarkEnded, rolelease.MarkAbsentConfirmed} {
			add(string(state)+" and unknown projects "+string(basis), mkDaemonSend(on(state), rolelease.MarkApplicability{}), lapsed, "")
			add(string(state)+" and included "+string(basis), mkDaemonSend(on(state), included), lapsed, "")
		}
	}
	for _, covers := range []rolelease.ApplicabilityState{rolelease.ApplicabilityUnknown, rolelease.ApplicabilityIncluded, rolelease.ApplicabilityExcluded} {
		add("unread mark, projects "+string(covers), mkDaemonSend(rolelease.MarkEvidence{}, mkCovers(covers)), rolelease.SelectedAnswer{}, rolelease.WithheldMark)
		for _, state := range []rolelease.MarkState{rolelease.MarkStanding, rolelease.MarkEnded, rolelease.MarkAbsentConfirmed} {
			add("unqualified "+string(state)+", projects "+string(covers), mkDaemonSend(mkMark(state, rolelease.MarkUnqualified), mkCovers(covers)), rolelease.SelectedAnswer{}, rolelease.WithheldMark)
			foreign := mkMark(state, rolelease.MarkFenced)
			foreign.Session = mkOther
			add("another session's "+string(state)+", projects "+string(covers), mkDaemonSend(foreign, mkCovers(covers)), rolelease.SelectedAnswer{}, rolelease.WithheldMark)
		}
	}
	for name, applies := range map[string]rolelease.MarkApplicability{
		"wrong session, included": {Session: mkOther, Project: recProject, State: rolelease.ApplicabilityIncluded},
		"wrong project, included": {Session: recSession, Project: s2Bravo, State: rolelease.ApplicabilityIncluded},
		"wrong session, excluded": {Session: mkOther, Project: recProject, State: rolelease.ApplicabilityExcluded},
		"wrong project, excluded": {Session: recSession, Project: s2Bravo, State: rolelease.ApplicabilityExcluded},
		"an unknown word":         mkCovers("covered"),
	} {
		add("standing, "+name, mkDaemonSend(standing, applies), rolelease.SelectedAnswer{}, rolelease.WithheldApplicability)
	}
	incapable := mkDaemonSend(standing, included)
	incapable.ReadsMarked = false
	add("a daemon that reads no mark", incapable, lapsed, "")
	for _, kind := range []rolelease.CallerKind{rolelease.CallerSession, rolelease.CallerDispatch, rolelease.CallerOperator, rolelease.CallerDaemon} {
		session := ""
		if kind == rolelease.CallerSession {
			session = recSender
		}
		send := func(mode rolelease.SendMode, holder *rolelease.HolderSnapshot, mark rolelease.MarkEvidence) rolelease.SendAdmissionInput {
			in := s3Admission(s3Verified(kind, session, recProject), mode, rolelease.AuthorityLease, holder)
			in.ReadsMarked, in.Mark, in.MarkApplies = true, mark, included
			return in
		}
		ordinary, vacant := stored, stored
		if kind == rolelease.CallerDaemon {
			ordinary, vacant = delivered, unclaimed
		} else {
			add(string(kind)+" with an unread mark", send(rolelease.ModeOrdinary, s3HolderIn(rolelease.HolderGone), rolelease.MarkEvidence{}), stored, "")
		}
		add(string(kind)+" to a live holder", send(rolelease.ModeOrdinary, s3HolderIn(rolelease.HolderLive), rolelease.MarkEvidence{}), ordinary, "")
		add(string(kind)+" to a vacant role", send(rolelease.ModeOrdinary, nil, standing), vacant, "")
		add(string(kind)+" requiring a live holder", send(rolelease.ModeConnectedOnly, s3HolderIn(rolelease.HolderLive), rolelease.MarkEvidence{}), delivered, "")
		add(string(kind)+" requiring a lapsed holder", send(rolelease.ModeConnectedOnly, s3HolderIn(rolelease.HolderUnresponsive), standing), stopped, "")
		add(string(kind)+" requiring a holder of a vacant role", send(rolelease.ModeConnectedOnly, nil, standing), stopped, "")
		for authority, choice := range map[rolelease.RoleAuthority]rolelease.AdmissionChoice{rolelease.AuthorityMoving: rolelease.ChooseUnavailable, rolelease.AuthorityNoLease: rolelease.ChooseAction} {
			in := send(rolelease.ModeOrdinary, s3HolderIn(rolelease.HolderUnresponsive), standing)
			in.Authority = authority
			cases = append(cases, sendCase{string(kind) + " under " + string(authority), in, choice, rolelease.SelectedAnswer{}, ""})
		}
	}
	var errs []error
	for _, c := range cases {
		d, err := impl.decide(c.in)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
			continue
		}
		want := c.answer
		if want.Outcome == rolelease.OutcomeDelivered || want.Reason == rolelease.ReasonHolderLapsed || want.Reason == rolelease.ReasonSessionStopped {
			want.Holder = c.in.Holder
		}
		var got rolelease.SelectedAnswer
		if d.Answer != nil {
			got = *d.Answer
		}
		same := got.Outcome == want.Outcome && got.Reason == want.Reason && (got.Holder == nil) == (want.Holder == nil) && (got.Holder == nil || *got.Holder == *want.Holder)
		errs = append(errs, s3Expect(d.Choice == c.choice && same && d.Withheld == c.withheld, "%s: decides %s %+v withheld %q, want %s %+v withheld %q", c.name, d.Choice, got, d.Withheld, c.choice, want, c.withheld))
	}
	return errors.Join(errs...)
}

func mkWithheldThenDecided(impl mkSend) error {
	return s3Bubble(s3With(realS3(), func(i *s3Impl) { i.decideAdmission = impl.decide }), func(ctx context.Context, w *s3World) error {
		send := s3Send("pub-1")
		unread, err := w.newSend(ctx, s3Gen, mkDaemonSend(rolelease.MarkEvidence{}, rolelease.MarkApplicability{}), send)
		if err != nil {
			return err
		}
		unproven, err := w.newSend(ctx, s3Gen, mkDaemonSend(mkMark(rolelease.MarkStanding, rolelease.MarkFenced), rolelease.MarkApplicability{}), send)
		if err != nil {
			return err
		}
		records := s3Admissions(ctx, w)
		answer, err := w.newSend(ctx, s3Gen, mkDaemonSend(mkMark(rolelease.MarkStanding, rolelease.MarkFenced), mkCovers(rolelease.ApplicabilityIncluded)), send)
		if err != nil {
			return err
		}
		again, err := w.newSend(ctx, s3Gen, mkDaemonSend(mkMark(rolelease.MarkEnded, rolelease.MarkFenced), rolelease.MarkApplicability{}), send)
		return s3Check(err, s3Answer(unread, s3Unavailable()), s3Answer(unproven, s3Unavailable()), s3Answer(answer, s3StoredAnswer()), s3Answer(again, s3StoredAnswer()),
			s3Expect(records == 0, "an unavailable send left %d records", records),
			s3Expect(len(w.mailbox.Stored()) == 1, "the mailbox holds %d copies, want 1", len(w.mailbox.Stored())))
	})
}

func mkOutlivesItsRecord(impl mkSend) error {
	var errs []error
	imported := s2Lease(true)
	imported.Active.Pair.Count = 0
	for _, r := range []struct {
		name   string
		lease  rolelease.Lease
		marked bool
	}{
		{"to a live holder", s2Lease(true), false},
		{"to a live holder that a first commit imported", imported, false},
		{"to a marked holder", s2Lease(true), true},
	} {
		marked := r.marked
		err := rcRun(impl.recover, r.lease, func(ctx context.Context, w *rcWorld) error {
			state := rolelease.HolderLive
			if marked {
				state = rolelease.HolderUnresponsive
			}
			holder := rolelease.SnapshotHolder(*w.lease().Active, state)
			in := s3Admission(rcDaemon(), rolelease.ModeOrdinary, rolelease.AuthorityLease, holder)
			in.ReadsMarked, in.Mark = true, rolelease.MarkEvidence{Session: holder.Session, State: rolelease.MarkStanding, Basis: rolelease.MarkFenced}
			in.MarkApplies = rolelease.MarkApplicability{Session: holder.Session, Project: recProject, State: rolelease.ApplicabilityIncluded}
			d, err := impl.decide(in)
			if err != nil {
				return err
			}
			want := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: holder}
			if marked {
				want = s3StoredAnswer()
			}
			lease, _ := w.leases.Peek(w.key)
			cut := w.leases.Cut()
			send := rcSend("pub-1", recProject)
			send.SenderKind, send.Caller, send.Route, send.OriginSubject = rolelease.CallerDaemon, &d.Caller, d.Route, rcOriginOf(rcDaemon())
			send.Notice = &rolelease.DaemonNotice{Topic: s2DaemonTopic, Summary: "a summary", Payload: "hello", DedupeKey: "dk-pub-1"}
			hash := rolelease.SendKeyHash(d.Caller, "pub-1")
			w.ids["pub-1"] = hash
			m, err := impl.admit(w, ctx, rolelease.AdmissionKey(w.gen, hash), send, *d.Answer)
			if err != nil {
				return err
			}
			first, _, err := w.record(m.key)
			if err != nil {
				return err
			}
			unchanged, _ := w.leases.Peek(w.key)
			w.leases.Restore(cut)
			if err := w.takeOver(ctx, rcFormer, "proc-b", 2); err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			rebuilt, err := w.recordAt("pub-1")
			if err != nil {
				return err
			}
			answer, err := w.retry(ctx, "pub-1", rcDaemon())
			return errors.Join(err, s3Answer(answer, want),
				s2Expect(bytes.Equal(lease.Value, unchanged.Value), "the admission changed the lease from %s to %s", lease.Value, unchanged.Value),
				s2Expect(rebuilt.Copy != nil && rebuilt.Copy.StoredAt.Equal(first.Copy.StoredAt), "the rebuilt record's deadline runs from %+v, want %+v", rebuilt.Copy, first.Copy),
				s2Expect(impl.marked(first) == marked && impl.marked(rebuilt) == marked, "the record is classified as marked storage %t, then %t once rebuilt, want %t", impl.marked(first), impl.marked(rebuilt), marked))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("a daemon's send %s: %w", r.name, err))
		}
	}
	return errors.Join(errs...)
}

func mkClassifies(impl mkSend) error {
	own := canonicalSend()
	own.SenderKind, own.Caller = rolelease.CallerDaemon, &rolelease.SendingCaller{Kind: rolelease.CallerDaemon, Identity: "daemon-1"}
	own.Notice = &rolelease.DaemonNotice{Topic: s2DaemonTopic, Summary: "a summary", Payload: "hello", DedupeKey: "dk-1"}
	unselected := own
	own.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}
	imported := own
	imported.Caller, imported.Anchor = nil, &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 12, StoredAt: recNow}
	action := legacyForward()
	action.State, action.Copy = rolelease.SendStored, &rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 50, StoredAt: recNow}
	action.Answer = own.Answer
	converted := action
	converted.Converted = true
	live := own
	live.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recLeaseHolder()}
	session := canonicalSend()
	session.Answer = own.Answer
	var errs []error
	for _, c := range []struct {
		name   string
		record rolelease.SendRecord
		want   bool
	}{
		{"a daemon's stored send", own, true}, {"one with no selected answer", unselected, false}, {"an imported one", imported, false},
		{"a legacy action", action, false}, {"a converted action", converted, false}, {"a daemon's delivered send", live, false}, {"a session's stored send", session, false},
	} {
		key := recKey(3, c.record)
		value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &c.record})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
			continue
		}
		read, err := rolelease.DecodeAdmissionRecord(key, value)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
			continue
		}
		errs = append(errs, s3Expect(impl.marked(*read.Send) == c.want, "%s is classified as marked storage %t, want %t", c.name, !c.want, c.want))
	}
	return errors.Join(errs...)
}

func mkHolderlessForms(mkSend) error {
	stopped := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped}
	held := stopped
	held.Holder = s3HolderIn(rolelease.HolderStopped)
	forms := map[string]func(rolelease.SelectedAnswer) (*rolelease.SelectedAnswer, error){
		"an admitted refusal": func(a rolelease.SelectedAnswer) (*rolelease.SelectedAnswer, error) {
			record := canonicalSend()
			record.State, record.Message, record.Answer = rolelease.SendRefused, "", &a
			if a.Outcome != rolelease.OutcomeRefused {
				record = canonicalSend()
				record.Answer = &a
			}
			key := recKey(3, record)
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
			if err != nil {
				return nil, err
			}
			read, err := rolelease.DecodeAdmissionRecord(key, value)
			if err != nil {
				return nil, err
			}
			return read.Send.Answer, nil
		},
		"a refused binding": func(a rolelease.SelectedAnswer) (*rolelease.SelectedAnswer, error) {
			if a.Holder != nil && *a.Holder == *held.Holder {
				a.Holder = s3Observed(a.Holder.State)
			}
			value, err := rolelease.EncodeFenceBinding(rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &a})
			if err != nil {
				return nil, err
			}
			read, err := rolelease.DecodeFenceBinding(value)
			return read.Answer, err
		},
		"a move's decision": func(a rolelease.SelectedAnswer) (*rolelease.SelectedAnswer, error) {
			key := s3StageKey(s3Key(1))
			value, err := rolelease.EncodeMoveDecision(key, rolelease.MoveDecision{ActivationID: recActivation, Digest: recDigest, Refused: &a})
			if err != nil {
				return nil, err
			}
			read, err := rolelease.DecodeMoveDecision(key, value)
			return read.Refused, err
		},
		"a send's answer": func(a rolelease.SelectedAnswer) (*rolelease.SelectedAnswer, error) {
			read, err := rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.SendCondition(a.Outcome), Reason: a.Reason, Holder: a.Holder})
			return &rolelease.SelectedAnswer{Outcome: read.Outcome, Reason: rolelease.RefusalReason(read.Reason), Holder: read.Holder}, err
		},
	}
	bad := map[string]rolelease.SelectedAnswer{
		"holder_lapsed with no holder": {Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonHolderLapsed},
		"unclaimed with a holder":      {Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonUnclaimed, Holder: held.Holder},
		"delivered with no holder":     {Outcome: rolelease.OutcomeDelivered},
		"stored with a holder":         {Outcome: rolelease.OutcomeStored, Holder: held.Holder},
		"half an epoch pair":           {Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped, Holder: &rolelease.HolderSnapshot{Session: recSession, State: rolelease.HolderStopped, Pair: rolelease.Pair{Count: 2}}},
	}
	var errs []error
	for name, form := range forms {
		for _, want := range []rolelease.SelectedAnswer{stopped, held} {
			got, err := form(want)
			errs = append(errs, err, s3Expect(err != nil || got.Reason == want.Reason && (got.Holder == nil) == (want.Holder == nil) && (got.Holder == nil || got.Holder.Session == want.Holder.Session && got.Holder.State == want.Holder.State), "%s of %+v reads %+v", name, want, got))
		}
		for what, answer := range bad {
			_, err := form(answer)
			errs = append(errs, s3Expect(err != nil, "%s takes %s", name, what))
		}
	}
	return errors.Join(errs...)
}

func TestSuspendMarkSendAdmissionPreservesCallerRules(t *testing.T) {
	real := mkSendReal()
	deciding := func(change func(*rolelease.SendAdmissionInput)) mkSend {
		return real.with(func(i *mkSend) {
			i.decide = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
				change(&in)
				return rolelease.DecideSendAdmission(in)
			}
		})
	}
	markAnyway := deciding(func(in *rolelease.SendAdmissionInput) {
		if in.Mark == (rolelease.MarkEvidence{}) {
			in.Mark, in.MarkApplies = mkMark(rolelease.MarkEnded, rolelease.MarkFenced), rolelease.MarkApplicability{}
		}
	})
	recRunRows(t, real, []recRow[mkSend]{
		{"admissions", mkAdmissions}, {"withheld-then-decided", mkWithheldThenDecided}, {"outlives-its-record", mkOutlivesItsRecord},
		{"classification", mkClassifies}, {"holderless-refusal", mkHolderlessForms},
	}, []recFault[mkSend]{
		{"record-an-unavailable-attempt", "withheld-then-decided", markAnyway},
		{"take-another-session's-applicability", "admissions", deciding(func(in *rolelease.SendAdmissionInput) { in.MarkApplies.Session = recSession })},
		{"take-another-project's-applicability", "admissions", deciding(func(in *rolelease.SendAdmissionInput) { in.MarkApplies.Project = in.Project })},
		{"unknown-applicability-excludes", "admissions", deciding(func(in *rolelease.SendAdmissionInput) {
			if in.MarkApplies.State == rolelease.ApplicabilityUnknown {
				in.MarkApplies = mkCovers(rolelease.ApplicabilityExcluded)
			}
		})},
		{"mark-before-require-running", "admissions", deciding(func(in *rolelease.SendAdmissionInput) {
			if in.Mark.State == rolelease.MarkStanding {
				in.Mode = rolelease.ModeOrdinary
			}
		})},
		{"select-after-the-copy-stores", "outlives-its-record", real.with(func(i *mkSend) {
			i.admit = func(w *rcWorld, ctx context.Context, key string, send rolelease.CanonicalSend, _ rolelease.SelectedAnswer) (s2Msg, error) {
				return w.admitSelected(ctx, key, send, s3Selected(), "")
			}
		})},
		{"answer-from-the-current-holder", "outlives-its-record", real.with(func(i *mkSend) {
			i.recover = i.recover.with(func(r *rcImpl) {
				lookup := r.answer
				r.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
					d, err := lookup(key, read, retry, now)
					if d.Answer.Holder != nil {
						d.Answer.Holder = &rolelease.HolderSnapshot{Session: rcFormer, Process: "proc-b", State: rolelease.HolderLive}
					}
					return d, err
				}
			})
		})},
		{"classify-every-stored-daemon-send", "classification", real.with(func(i *mkSend) {
			i.marked = func(r rolelease.SendRecord) bool {
				return r.SenderKind == rolelease.CallerDaemon && (r.Answer == nil || r.Answer.Outcome == rolelease.OutcomeStored)
			}
		})},
	})
}
