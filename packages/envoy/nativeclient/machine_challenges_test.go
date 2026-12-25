package nativeclient_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The machine's rules for a tail check's or a registration's three classes of answer, the host's
// report of a challenge before the registration that acknowledges its binding, the question over a
// missing head, the registration equal to the one in force, and the pair a registration marker
// makes the machine ask catch-up for.

// challengedRig is a context activated at 3 whose heartbeat tail check answered a challenge of
// reason over a head that carries lost; it returns the rig, the binding and the report.
func challengedRig(t *testing.T, reason string) (*rig, native.ContextBinding, nativeclient.ReportGap) {
	t.Helper()
	r := newRig(t, activatedAt(3))
	r.settle()
	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	b := bindingOf(t, r.ctx, reason, lostState, r.now)
	effects := r.challengeTail(r.ctx, tail, b)
	none[nativeclient.SendRegistration](t, effects)
	none[nativeclient.AskContextIsNew](t, effects)
	return r, b, one[nativeclient.ReportGap](t, effects)
}

// go-v-missing-head, case 1, at the machine: an unknown challenge of a first registration over a
// missing head, a key with no value or a creation record alone, asks the host first, with the
// challenge's generation_seen as it came; the tail check's challenge of the same state, read later,
// asks nothing more; on new the machine sends the registration acknowledging the binding under a new
// change id, and shows nothing. Catches: a machine that asks nothing over a missing head, one that
// takes only a key with no value as one, one that drops or rewrites generation_seen, and one that
// registers without acknowledges after new.
func TestAMissingHeadAsksTheHostFirstAndNewRegistersWithNoReport(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]string{"a key with no value": emptyState, "a creation record alone": creationState} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, nil)
			effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
			reg := one[nativeclient.SendRegistration](t, effects).Request
			tail := one[nativeclient.SendTail](t, effects).Request.RequestID
			seen := t0.Add(-3 * time.Hour)
			b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, state, r.now)
			effects = r.challengeRegistration(r.ctx, reg, b, seen)
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.SendRegistration](t, effects)
			q := one[nativeclient.AskContextIsNew](t, effects)
			if q.Context != r.ctx || q.GenerationSeen == nil || !q.GenerationSeen.Equal(seen) {
				t.Fatalf("question %+v, want context %s with generation_seen %s as the challenge carried it", q, r.ctx, seen)
			}
			r.now = r.now.Add(time.Second)
			effects = r.challengeTail(r.ctx, tail, bindingOf(t, r.ctx, native.ContextChallengeUnknown, state, r.now))
			none[nativeclient.AskContextIsNew](t, effects)
			none[nativeclient.ReportGap](t, effects)
			effects = r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: r.ctx, Ticket: q.Ticket, New: true})
			none[nativeclient.ReportGap](t, effects)
			ack := one[nativeclient.SendRegistration](t, effects).Request
			if ack.Acknowledges == nil || !reflect.DeepEqual(*ack.Acknowledges, b) || ack.Change == reg.Change {
				t.Fatalf("registration %+v, want one acknowledging %+v under a change id other than %s", ack, b, reg.Change)
			}
		})
	}
}

// go-v-missing-head, cases 2 and 3, at the machine: over a missing head the host's known reports
// context_unknown and then registers acknowledging the binding; an error, which a question with no
// answer is too, takes neither answer and asks again after Periods.Retry; a challenge with no
// generation_seen asks with none. Over a head that carries lost, a registration that resolves
// unknown, a retirement and a creation record that carries collect the machine asks nothing and
// reports. Catches: a machine that takes known as new, one that takes an error as either answer,
// and one that asks the host over any other state.
func TestAMissingHeadReportsOnKnownAndAsksAgainAfterAnError(t *testing.T) {
	t.Parallel()
	missing := func(t *testing.T) (*rig, native.ContextBinding, listenerwire.CatchupRegisterRequest, []nativeclient.Effect) {
		t.Helper()
		r := newRig(t, nil)
		reg := one[nativeclient.SendRegistration](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request
		b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now)
		return r, b, reg, r.challengeRegistration(r.ctx, reg, b, time.Time{})
	}
	t.Run("known", func(t *testing.T) {
		t.Parallel()
		r, b, _, effects := missing(t)
		if q := one[nativeclient.AskContextIsNew](t, effects); q.GenerationSeen != nil {
			t.Fatalf("question %+v, want none of generation_seen for a challenge that carries none", q)
		}
		effects = r.answerQuestion(effects, false, nil)
		none[nativeclient.SendRegistration](t, effects)
		g := one[nativeclient.ReportGap](t, effects)
		if g.Gap.Kind != nativeclient.GapContextUnknown || g.Gap.RecordKey != recordKeyOf(t, b) || g.Gap.Context != r.ctx {
			t.Fatalf("gap %+v, want context_unknown under the binding's record key", g.Gap)
		}
		ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
		if ack.Acknowledges == nil || !reflect.DeepEqual(*ack.Acknowledges, b) {
			t.Fatalf("registration %+v, want one acknowledging %+v", ack, b)
		}
	})
	t.Run("an error first", func(t *testing.T) {
		t.Parallel()
		r, _, _, effects := missing(t)
		effects = r.answerQuestion(effects, false, errors.New("the host's record is unreadable"))
		none[nativeclient.ReportGap](t, effects)
		none[nativeclient.SendRegistration](t, effects)
		at := r.armedAt(effects, nativeclient.TimerQuestion)
		if !at.Equal(r.now.Add(nativeclient.DefaultRetry)) {
			t.Fatalf("the question goes again at %s, want Periods.Retry from now", at)
		}
		effects = r.fire(nativeclient.TimerQuestion, at)
		effects = r.answerQuestion(effects, true, nil)
		none[nativeclient.ReportGap](t, effects)
		if ack := one[nativeclient.SendRegistration](t, effects).Request; ack.Acknowledges == nil {
			t.Fatalf("registration %+v, want one acknowledging the challenge", ack)
		}
	})
	collect, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ reason, state string }{
		"a head that carries lost":             {native.ContextChallengeUnknown, lostState},
		"a registration that resolves unknown": {native.ContextChallengeUnknown, digestOf([]byte(`{"registration":"unresolved"}`))},
		"a retirement":                         {native.ContextChallengeRetired, digestOf([]byte(`{"status":"retired"}`))},
		"a creation record with collect":       {native.ContextChallengeUnknown, digestOf(collect)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, nil)
			reg := one[nativeclient.SendRegistration](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request
			effects := r.challengeRegistration(r.ctx, reg, bindingOf(t, r.ctx, tc.reason, tc.state, r.now), t0.Add(-100*time.Hour))
			none[nativeclient.AskContextIsNew](t, effects)
			none[nativeclient.SendRegistration](t, effects)
			one[nativeclient.ReportGap](t, effects)
		})
	}
}

// ownRegistration is a new context whose first registration met a challenge over a key with no
// value that the host answered new: it returns the rig, the registration acknowledging that
// challenge, and the tail check that went with the first registration, still unanswered.
func ownRegistration(t *testing.T) (*rig, listenerwire.CatchupRegisterRequest, string) {
	t.Helper()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	reg := one[nativeclient.SendRegistration](t, effects).Request
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	effects = r.challengeRegistration(r.ctx, reg, bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now), time.Time{})
	return r, one[nativeclient.SendRegistration](t, r.answerQuestion(effects, true, nil)).Request, tail
}

// creationOf is the binding of an unknown challenge over the creation record alone that context
// ctx's head holds at revision 4, the one after the key with no value that bindingOf names, read at
// at.
func creationOf(t *testing.T, ctx string, at time.Time) native.ContextBinding {
	t.Helper()
	b := bindingOf(t, ctx, native.ContextChallengeUnknown, creationState, at)
	b.Revision = 4
	return b
}

// go-v-missing-head, case 4, at the machine: the host answered new over a key with no value, and
// the registration acknowledging it meets the challenge of the creation record that catch-up stored
// for it before a refused commit, on that registration's answer or on a tail check. The machine
// asks the host nothing more and reports nothing: it sends the registration acknowledging the new
// binding under a new change id, again when the service answers that one with the same record read
// later, and the context is registered once one commits. Catches: a machine that asks the host
// again over its own creation record, which a host that began the registration at its new answers
// known, so the host shows a gap that did not happen; and one that sends the new binding under the
// refused registration's change id.
func TestTheCreationRecordOfItsOwnRegistrationTakesNoQuestionAndNoReport(t *testing.T) {
	t.Parallel()
	for name, challenge := range map[string]func(r *rig, ack listenerwire.CatchupRegisterRequest, tail string, b native.ContextBinding) []nativeclient.Effect{
		"on the registration's answer": func(r *rig, ack listenerwire.CatchupRegisterRequest, _ string, b native.ContextBinding) []nativeclient.Effect {
			return r.challengeRegistration(r.ctx, ack, b, time.Time{})
		},
		"on a tail check": func(r *rig, _ listenerwire.CatchupRegisterRequest, tail string, b native.ContextBinding) []nativeclient.Effect {
			return r.challengeTail(r.ctx, tail, b)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ack, tail := ownRegistration(t)
			r.now = r.now.Add(time.Second)
			b := creationOf(t, r.ctx, r.now)
			effects := challenge(r, ack, tail, b)
			none[nativeclient.AskContextIsNew](t, effects)
			none[nativeclient.ReportGap](t, effects)
			again := one[nativeclient.SendRegistration](t, effects).Request
			if again.Change == ack.Change || again.Acknowledges == nil || !reflect.DeepEqual(*again.Acknowledges, b) {
				t.Fatalf("registration %+v after %+v, want the creation record's binding %+v acknowledged under a new change id", again, ack, b)
			}
			r.now = r.now.Add(time.Second)
			later := creationOf(t, r.ctx, r.now)
			effects = r.challengeRegistration(r.ctx, again, later, time.Time{})
			none[nativeclient.AskContextIsNew](t, effects)
			none[nativeclient.ReportGap](t, effects)
			last := one[nativeclient.SendRegistration](t, effects).Request
			if last.Change == again.Change || last.Change == ack.Change || last.Acknowledges == nil || !reflect.DeepEqual(*last.Acknowledges, later) {
				t.Fatalf("registration %+v after %+v, want the record read later, %+v, acknowledged under a new change id", last, again, later)
			}
			effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: last.RequestID,
				Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(last, 9, 3, r.now), MailboxStreamID: streamA}})
			none[nativeclient.ReportGap](t, effects)
			one[nativeclient.WritePosition](t, effects)
			if v := r.view(); !v.Registered || v.RegistrationSeq != 9 {
				t.Fatalf("view %+v, want the registration committed at 9 in force", v)
			}
		})
	}
}

// go-v-missing-head, case 4's controls, at the machine: where the host has not answered new for the
// context in this run, a challenge over a creation record alone is a missing head as any other: the
// host is asked, and known gives one report before the registration acknowledging the binding. That
// holds in a new machine, another run, over a record another run's registration stored, and over
// the creation record of this run's own acknowledged registration that followed a report. Catches:
// a machine that takes every creation record as its own, and one that needs no new in this run,
// each of which skips the question and the report over a record it cannot show it wrote.
func TestACreationRecordWithNoNewInThisRunAsksTheHost(t *testing.T) {
	t.Parallel()
	// known answers the question over binding b known, and returns the registration that
	// acknowledges b after the one report's success.
	known := func(t *testing.T, r *rig, b native.ContextBinding, effects []nativeclient.Effect) listenerwire.CatchupRegisterRequest {
		t.Helper()
		one[nativeclient.AskContextIsNew](t, effects)
		none[nativeclient.ReportGap](t, effects)
		none[nativeclient.SendRegistration](t, effects)
		effects = r.answerQuestion(effects, false, nil)
		none[nativeclient.SendRegistration](t, effects)
		g := one[nativeclient.ReportGap](t, effects)
		if g.Gap.Kind != nativeclient.GapContextUnknown || g.Gap.RecordKey != recordKeyOf(t, b) {
			t.Fatalf("gap %+v, want context_unknown under the binding's record key", g.Gap)
		}
		ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
		if ack.Acknowledges == nil || !reflect.DeepEqual(*ack.Acknowledges, b) {
			t.Fatalf("registration %+v, want one acknowledging %+v", ack, b)
		}
		return ack
	}
	t.Run("another run's record", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		reg := one[nativeclient.SendRegistration](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request
		b := creationOf(t, r.ctx, r.now)
		known(t, r, b, r.challengeRegistration(r.ctx, reg, b, time.Time{}))
	})
	t.Run("its own record after a report", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		reg := one[nativeclient.SendRegistration](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request
		a := bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now)
		ack := known(t, r, a, r.challengeRegistration(r.ctx, reg, a, time.Time{}))
		r.now = r.now.Add(time.Second)
		b := creationOf(t, r.ctx, r.now)
		if again := known(t, r, b, r.challengeRegistration(r.ctx, ack, b, time.Time{})); again.Change == ack.Change {
			t.Fatalf("registration %+v after %+v, want a new change id", again, ack)
		}
	})
}

// go-v-missing-head, case 4's controls, at the machine: after the host's new, a challenge of the
// registration acknowledging a key with no value over any other record keeps the rule of a missing
// head: a creation record that carries collect and a head that carries lost are reported without a
// question, and a key with no value read again asks the host. Catches: a machine that takes any
// challenge of its acknowledged registration after new as its own.
func TestAnotherRecordAfterNewKeepsTheMissingHeadRule(t *testing.T) {
	t.Parallel()
	collect, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		state string
		asks  bool
	}{
		"a creation record with collect": {digestOf(collect), false},
		"a head that carries lost":       {lostState, false},
		"a key with no value read again": {emptyState, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ack, _ := ownRegistration(t)
			r.now = r.now.Add(time.Second)
			b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, tc.state, r.now)
			b.Revision = 5
			effects := r.challengeRegistration(r.ctx, ack, b, time.Time{})
			none[nativeclient.SendRegistration](t, effects)
			if tc.asks {
				one[nativeclient.AskContextIsNew](t, effects)
				none[nativeclient.ReportGap](t, effects)
				return
			}
			none[nativeclient.AskContextIsNew](t, effects)
			if g := one[nativeclient.ReportGap](t, effects); g.Gap.RecordKey != recordKeyOf(t, b) {
				t.Fatalf("gap %+v, want one under the binding's record key", g.Gap)
			}
		})
	}
}

// go-v-report-before-replacement, case 3, at the machine: the report answered wait and then error
// goes to the host again after Periods.Retry each time, and no registration goes before applied;
// the registration that acknowledges the binding keeps its new change id on its retry after a lost
// answer, and on an unavailable answer asks again after its interval under that id. Catches: a
// machine that takes wait as success, one that keeps the old change id or draws a new one for a
// retry, and one that asks again before the interval.
func TestTheAcknowledgedRegistrationWaitsForSuccessAndKeepsItsChangeID(t *testing.T) {
	t.Parallel()
	r, b, g := challengedRig(t, native.ContextChallengeUnknown)
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostError} {
		effects := r.host(g.Ticket, outcome)
		none[nativeclient.SendRegistration](t, effects)
		effects = r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost))
		none[nativeclient.SendRegistration](t, effects)
		again := one[nativeclient.ReportGap](t, effects)
		if again.Ticket == g.Ticket || again.Gap.RecordKey != g.Gap.RecordKey {
			t.Fatalf("the report went again as %+v after %+v, want the same record key under a new ticket", again, g)
		}
		g = again
	}
	effects := r.host(g.Ticket, nativeclient.HostApplied)
	ack := one[nativeclient.SendRegistration](t, effects).Request
	if ack.Acknowledges == nil || !reflect.DeepEqual(*ack.Acknowledges, b) {
		t.Fatalf("registration %+v, want one acknowledging %+v", ack, b)
	}
	retry := one[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, r.armedAt(effects, nativeclient.TimerRegistration))).Request
	if retry.Change != ack.Change || retry.RequestID == ack.RequestID || !reflect.DeepEqual(retry.Acknowledges, ack.Acknowledges) {
		t.Fatalf("the retry went as %+v after %+v, want the same change and binding under a new request id", retry, ack)
	}
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: retry.RequestID,
		Refusal: &native.ContextRefusal{Change: retry.Change, Refused: native.ContextRefusalUnavailable, RetryAfterMs: 10000}})
	none[nativeclient.SendRegistration](t, effects)
	at := r.armedAt(effects, nativeclient.TimerRegistration)
	if !at.Equal(r.now.Add(10 * time.Second)) {
		t.Fatalf("the unavailable registration goes again at %s, want 10 s from now", at)
	}
	none[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, at.Add(-time.Second)))
	if again := one[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, at)).Request; again.Change != ack.Change {
		t.Fatalf("after unavailable the registration went as %+v, want change %s", again, ack.Change)
	}
}

// The acknowledged registration that meets a challenge with another binding reports again, keyed by
// the new binding, and acknowledges the new binding under another new change id. One refused
// registration_moved, because another instance's registration is in force, is not sent again: the
// tail check goes at once, and its registered answer is taken as the context's registration, with
// no second report and no new registration state written; its challenge with another binding is
// reported and acknowledged as any challenge is. Catches: a machine that acknowledges a binding it
// did not report, one that reports on registered, and one that takes registration_moved as a wait
// and sends the same registration again.
func TestAnAcknowledgedRegistrationReportsAnotherBindingAndTakesRegisteredAsIs(t *testing.T) {
	t.Parallel()
	t.Run("another binding", func(t *testing.T) {
		t.Parallel()
		r, _, g := challengedRig(t, native.ContextChallengeRetired)
		ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
		b2 := bindingOf(t, r.ctx, native.ContextChallengeUnknown, digestOf([]byte(`{"lost":"loss-2"}`)), r.now)
		effects := r.challengeRegistration(r.ctx, ack, b2, time.Time{})
		none[nativeclient.SendRegistration](t, effects)
		g2 := one[nativeclient.ReportGap](t, effects)
		if g2.Gap.RecordKey != recordKeyOf(t, b2) || g2.Gap.Kind != nativeclient.GapContextUnknown {
			t.Fatalf("the second report %+v, want context_unknown under the new binding's key", g2.Gap)
		}
		ack2 := one[nativeclient.SendRegistration](t, r.host(g2.Ticket, nativeclient.HostApplied)).Request
		if ack2.Change == ack.Change || ack2.Acknowledges == nil || !reflect.DeepEqual(*ack2.Acknowledges, b2) {
			t.Fatalf("registration %+v after %+v, want the new binding acknowledged under another change id", ack2, ack)
		}
	})
	t.Run("registered in force", func(t *testing.T) {
		t.Parallel()
		r, _, g := challengedRig(t, native.ContextChallengeUnknown)
		ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
		tail := one[nativeclient.SendTail](t, r.movedRegistration(r.ctx, ack)).Request.RequestID
		effects := r.tailOK(tail, streamA, 3)
		none[nativeclient.ReportGap](t, effects)
		none[nativeclient.WritePosition](t, effects)
		none[nativeclient.SendRegistration](t, effects)
		if v := r.view(); !v.Registered || v.ReadSeq != 3 || v.RegistrationSeq != registrationSeq || v.AccountedSeq != 3 {
			t.Fatalf("view %+v, want the registration in force at the position, read_seq 3 kept", v)
		}
	})
	t.Run("registered in force, then another binding", func(t *testing.T) {
		t.Parallel()
		r, _, g := challengedRig(t, native.ContextChallengeRetired)
		ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
		tail := one[nativeclient.SendTail](t, r.movedRegistration(r.ctx, ack)).Request.RequestID
		b2 := bindingOf(t, r.ctx, native.ContextChallengeUnknown, digestOf([]byte(`{"lost":"loss-2"}`)), r.now)
		effects := r.challengeTail(r.ctx, tail, b2)
		none[nativeclient.SendRegistration](t, effects)
		g2 := one[nativeclient.ReportGap](t, effects)
		if g2.Gap.RecordKey != recordKeyOf(t, b2) || g2.Gap.Kind != nativeclient.GapContextUnknown {
			t.Fatalf("the second report %+v, want context_unknown under the new binding's key", g2.Gap)
		}
		ack2 := one[nativeclient.SendRegistration](t, r.host(g2.Ticket, nativeclient.HostApplied)).Request
		if ack2.Change == ack.Change || ack2.Acknowledges == nil || !reflect.DeepEqual(*ack2.Acknowledges, b2) {
			t.Fatalf("registration %+v after %+v, want the new binding acknowledged under another change id", ack2, ack)
		}
	})
}

// A tail check that a frame of another identity started while the acknowledged registration was
// out went before catch-up refused that registration registration_moved, so it may have read the
// head before the registration now in force: its challenge of the state the context reported, and
// its registered answer, each send the check again, and that check's registered answer is taken as
// the context's registration, with no second report and no registration sent. Catches: a machine
// that takes the earlier check's challenge as the one it reported and then waits for nothing, and
// one that takes a registered answer read before the refusal.
func TestATailCheckSentBeforeRegistrationMovedGoesAgain(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"the reported challenge", "registered"} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			r, b, g := challengedRig(t, native.ContextChallengeUnknown)
			ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
			early := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
			none[nativeclient.SendTail](t, r.movedRegistration(r.ctx, ack))
			var effects []nativeclient.Effect
			if answer == "registered" {
				effects = r.tailOK(early, streamA, 3)
			} else {
				effects = r.challengeTail(r.ctx, early, b)
			}
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.SendRegistration](t, effects)
			if v := r.view(); v.Registered {
				t.Fatalf("view %+v after the answer of the check sent before registration_moved, want no registration taken from it", v)
			}
			again := one[nativeclient.SendTail](t, effects).Request.RequestID
			effects = r.tailOK(again, streamA, 3)
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.SendRegistration](t, effects)
			if v := r.view(); !v.Registered || v.RegistrationSeq != registrationSeq || v.ReadSeq != 3 {
				t.Fatalf("view %+v, want the registration in force the later check named, read_seq 3 kept", v)
			}
		})
	}
}

// Catch-up refuses the acknowledged registration registration_moved, and the connection comes back
// before the tail check the refusal sent answers. Rule 2: the library sends that registration no
// more, so the reconnect sends none. Catches: a reconnect that sends the refused registration again
// because its registration state forgets the refusal.
func TestAReconnectBeforeTheRecheckAnswersSendsTheMovedRegistrationNoMore(t *testing.T) {
	t.Parallel()
	r, _, g := challengedRig(t, native.ContextChallengeUnknown)
	ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
	one[nativeclient.SendTail](t, r.movedRegistration(r.ctx, ack))
	if regs := all[nativeclient.SendRegistration](r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})); len(regs) != 0 {
		t.Fatalf("a reconnect after registration_moved sent %d registrations acknowledging %+v, want none", len(regs), regs[0].Request.Acknowledges)
	}
}

// waitingBehindAHandle is a context activated at 3 whose copy 4 is with the host when its heartbeat
// tail check meets a missing head, which the host answers new; it returns the rig, copy 4's
// delivery and the registration that acknowledges the head.
func waitingBehindAHandle(t *testing.T) (*rig, nativeclient.Deliver, nativeclient.SendRegistration) {
	t.Helper()
	r := newRig(t, activatedAt(3))
	r.settle()
	copy4 := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	ask := one[nativeclient.AskContextIsNew](t, r.challengeTail(r.ctx, tail, bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now)))
	return r, copy4, one[nativeclient.SendRegistration](t, r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: r.ctx, Ticket: ask.Ticket, New: true}))
}

// Copy 4's Handle runs while catch-up refuses the acknowledged registration registration_moved, so
// the registration in force that the recheck answers waits behind the Handle. The connection comes
// back in that window and sends no registration (rule 2), and the waiting registration is admitted
// once the Handle returns. Catches: a reconnect that takes a context whose registration waits to be
// admitted for one with none, and registers again under a new change id with the same acknowledged
// binding.
func TestAReconnectWhileTheMovedRegistrationsAnswerWaitsSendsNoRegistration(t *testing.T) {
	t.Parallel()
	r, copy4, ack := waitingBehindAHandle(t)
	recheck := one[nativeclient.SendTail](t, r.movedRegistration(r.ctx, ack.Request)).Request.RequestID
	none[nativeclient.SendRegistration](t, r.tailOK(recheck, streamA, 4))
	if r.view().Registered {
		t.Fatal("precondition: the registration in force was admitted while copy 4's Handle ran")
	}
	if regs := all[nativeclient.SendRegistration](r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})); len(regs) != 0 {
		t.Fatalf("a reconnect while the moved registration's answer waits sent %d registrations, change %s after the refused %s, acknowledging %+v; want none", len(regs), regs[0].Request.Change, ack.Request.Change, regs[0].Request.Acknowledges)
	}
	r.written(one[nativeclient.WritePosition](t, r.host(copy4.Ticket, nativeclient.HostApplied)).Write)
	if v := r.view(); !v.Registered || v.RegistrationSeq != registrationSeq {
		t.Fatalf("view %+v once copy 4's Handle returned, want the registration in force at %d admitted", v, registrationSeq)
	}
}

// Copy 4's Handle runs, so the committed result of the registration that acknowledges the missing
// head waits behind it. The connection comes back in that window. The registration is answered, so
// none goes again (rule 5), and the result is admitted once the Handle's write is durable. Catches:
// a reconnect that sends a second registration acknowledging the same challenge under a new change
// id while the first one's result waits.
func TestAReconnectWhileACommittedRegistrationsResultWaitsSendsNoSecondRegistration(t *testing.T) {
	t.Parallel()
	r, copy4, reg := waitingBehindAHandle(t)
	none[nativeclient.SendRegistration](t, r.registered(r.ctx, reg, 9))
	if r.view().Registered {
		t.Fatal("precondition: the committed registration was admitted while copy 4's Handle ran")
	}
	if regs := all[nativeclient.SendRegistration](r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})); len(regs) != 0 {
		t.Fatalf("a reconnect while the committed registration's result waits sent %d registrations, change %s after the committed %s, acknowledging %+v; want none", len(regs), regs[0].Request.Change, reg.Request.Change, regs[0].Request.Acknowledges)
	}
	effects := r.written(one[nativeclient.WritePosition](t, r.host(copy4.Ticket, nativeclient.HostApplied)).Write)
	if w := one[nativeclient.WritePosition](t, effects); w.Position.Outcome != native.OutcomeRegistered || w.Position.RegistrationSeq != 9 {
		t.Fatalf("write %+v, want the registration at 9 admitted once the Handle returned", w.Position)
	}
}

// The Machine checker follows the machine through registration_moved. A tail check sent before the
// refusal and answered with another challenge, which the machine sends again, gives the checker no
// recovery. The registered answer of the check sent after the refusal ends the reported challenge
// in the checker as in the machine, so a later challenge of that same state is taken again, with
// its recovery. Catches: a checker that takes the challenge of a check sent before the refusal,
// and one that keeps the reported challenge after the registration in force, so it holds no
// recovery for the machine's next report of that state.
func TestTheInvariantCheckerTakesTheChallengesTheMachineTakesAroundRegistrationMoved(t *testing.T) {
	t.Parallel()
	r, b, g := challengedRig(t, native.ContextChallengeUnknown)
	ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
	early := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
	none[nativeclient.SendTail](t, r.movedRegistration(r.ctx, ack))
	again := one[nativeclient.SendTail](t, r.challengeTail(r.ctx, early, r.laterChallenge())).Request.RequestID
	if key, ok := r.inv.recoveries[r.ctx]; ok {
		t.Fatalf("the checker holds the recovery of %q from the challenge of the check sent before registration_moved, which the machine sent again", key)
	}
	read := one[nativeclient.SendCatchup](t, r.tailOK(again, streamA, 3)).Request.RequestID
	r.readDone(read, 3, 3)

	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	b.At = r.now
	report := one[nativeclient.ReportGap](t, r.challengeTail(r.ctx, tail, b))
	if key := r.inv.recoveries[r.ctx]; key != report.Gap.RecordKey {
		t.Fatalf("the checker holds the recovery of %q, want the one the machine reports again over the reported state, %q", key, report.Gap.RecordKey)
	}
}

// A tail check sent before registration_moved and answered registered after it names a registration
// that the refusal may have replaced, so the machine sends the check again, and the reported
// challenge stands in the checker as in the machine until the later check's registered answer.
// Catches: a checker that ends the reported challenge on the earlier check's answer.
func TestTheInvariantCheckerKeepsTheReportedChallengeThroughAnEarlierChecksAnswer(t *testing.T) {
	t.Parallel()
	r, b, g := challengedRig(t, native.ContextChallengeUnknown)
	ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request
	early := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
	none[nativeclient.SendTail](t, r.movedRegistration(r.ctx, ack))
	again := one[nativeclient.SendTail](t, r.tailOK(early, streamA, 3)).Request.RequestID
	if held, ok := r.inv.challenges[r.ctx]; !ok || !sameBindingState(held, b) || r.view().Registered {
		t.Fatalf("after the answer of the check sent before registration_moved the checker holds the challenge %+v (%t) and the machine is registered %t, want the reported challenge held in both", held, ok, r.view().Registered)
	}
	r.tailOK(again, streamA, 3)
	if held, ok := r.inv.challenges[r.ctx]; ok || !r.view().Registered {
		t.Fatalf("after the later check's answer the checker holds the challenge %+v and the machine is registered %t, want it ended in both", held, r.view().Registered)
	}
}

// A context restarted at its position holds role architect, whose role copy 15 is stored above the
// handled position 10. Its connect tail check meets a lost head, the host applies its report, and
// catch-up refuses the registration that acknowledges the head registration_moved. The tail check
// the refusal sends answers registered: the first answer since the subscription that names the
// identity, so the role mailbox reads what the connection missed, and copy 15 reaches the host
// with no later frame. A heartbeat's tail check after that read starts no other role read.
// Catches: a machine that starts the connection's role read only on a connect tail check's
// answer, one that drops it at the challenge, and one that reads every role mailbox again on each
// registered tail answer.
func TestARoleCopyStoredBeforeAChallengedConnectReachesTheHostAfterRegistrationMoved(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.items = []stored{roleCopy(15, 10)}
	head := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
	report := oneAt[nativeclient.ReportGap](t, "the report of the lost head", r.challengeTail(r.ctx, r.subscribe(), head))
	reg := oneAt[nativeclient.SendRegistration](t, "the registration that acknowledges the lost head", r.host(report.Ticket, nativeclient.HostApplied)).Request
	recheck := oneAt[nativeclient.SendTail](t, "the tail check registration_moved sends", r.movedRegistration(r.ctx, reg)).Request.RequestID
	r.tailed(recheck, streamA)
	if v := r.view(); !v.Registered || v.Held != streamA {
		t.Fatalf("precondition: view %+v after the tail check named the registration in force; want it registered holding %s", v, streamA)
	}
	r.wantShown("copy 15")

	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	beat := oneAt[nativeclient.SendTail](t, "the heartbeat's tail check", r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	if reads := all[nativeclient.SendRoleCatchup](r.tailed(beat, streamA)); len(reads) != 0 {
		t.Fatalf("the heartbeat's tail check answered registered after the role mailbox read what the connection missed, and the context sent role reads %+v; want none", reads)
	}
}

// A context that holds a role meets a lost head at its connect tail check. It subscribes again
// while the acknowledged registration is out, so its new connect check goes before catch-up refuses
// that registration registration_moved, and answers registered after the refusal; the check goes
// again, and once that one is answered the role copy stored before the subscription reaches the
// host once. Catches: a machine that starts no role read while it recovers the registration that
// catch-up refused, though a tail answer named the identity.
func TestARoleCopyReachesTheHostWhenACheckSentBeforeRegistrationMovedAnswers(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.items = []stored{roleCopy(15, 10)}
	head := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
	report := one[nativeclient.ReportGap](t, r.challengeTail(r.ctx, r.subscribe(), head))
	one[nativeclient.SendRegistration](t, r.host(report.Ticket, nativeclient.HostApplied))
	back := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	early := one[nativeclient.SendTail](t, back).Request.RequestID
	reg := one[nativeclient.SendRegistration](t, back).Request
	none[nativeclient.SendTail](t, r.movedRegistration(r.ctx, reg))
	again := one[nativeclient.SendTail](t, r.tailed(early, streamA)).Request.RequestID
	r.tailed(again, streamA)
	if v := r.view(); !v.Registered {
		t.Fatalf("view %+v, want the registration in force the later check named", v)
	}
	r.wantShown("copy 15")
}

// go-v-report-before-replacement, at the session's end: a challenge taken at the end asks nothing,
// reports nothing and registers nothing, and a report's success at the end sends no registration.
// Catches: a machine that keeps recovering during the end, which registers a context the end retires.
func TestAChallengeAtTheSessionsEndRegistersNothing(t *testing.T) {
	t.Parallel()
	r, _, g := challengedRig(t, native.ContextChallengeUnknown)
	effects := r.step(nativeclient.EndSession{Now: r.now})
	effects = append(effects, r.host(g.Ticket, nativeclient.HostApplied)...)
	none[nativeclient.SendRegistration](t, effects)
	none[nativeclient.ReportGap](t, effects)
	none[nativeclient.AskContextIsNew](t, effects)
}

// pairMarker is the frame of the registration marker at seq of the context's own mailbox, after
// last, of the registration whose record is at registration under the ENVOY_NOTIFICATIONS identity
// source: a live republish when id is "", else catch-up request id's frame.
func (r *rig) pairMarker(id string, seq, last, registration uint64, source string) message {
	r.t.Helper()
	h := registrationMarkerHeader(streamA, registration)
	h[native.HeaderSourceStreamID] = []string{source}
	if id == "" {
		return republished(r.t, h, r.mailbox, seq, last, nil)
	}
	return serviceFrame(r.t, h, r.mailbox, seq, streamA, id, last, nil)
}

// go-v-pair-change, cases 1 to 3, at the machine: a registration marker that names another pair than
// the position starts a tail check and moves nothing until its answer. registered with another pair
// writes that pair, the first watermark the answer's registration carries and read_seq 0, keeps
// mailbox_seq and the source pair, and reads the merged view again from 0, where an earlier
// registration's marker passes after its own tail check, a sibling's copy reaches the host, and the
// marker of the new pair, stored above the kept mailbox_seq, activates the context. When the pair
// comes back to the old one, the old marker at or below the kept mailbox_seq activates nothing, and
// the new marker of that pair does. Catches: a machine that takes a marker's pair without asking
// catch-up, one that keeps its old pair or read_seq, one that computes a watermark of its own, and
// one that activates at the first marker of a pair it held before.
func TestAMarkerOfAnotherPairTakesTheRegistrationInForcesPairFromCatchup(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(35))
	r.settle()
	old := native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}
	moved := native.ContextRetirementPair{Seq: 9, Stream: restoredStream}
	accountedAt := r.now.Add(-time.Minute)

	effects := r.inForce(r.live(r.pairMarker("", 40, 35, moved.Seq, "src-restored")), moved, 38, accountedAt)
	w := one[nativeclient.WritePosition](t, effects)
	want := *positionAt(r.ctx, 35, 35)
	want.RegistrationSeq, want.RegistrationStream, want.ReadSeq = moved.Seq, moved.Stream, 0
	want.AccountedSeq, want.AccountedAt, want.Outcome = 38, accountedAt, native.OutcomeRegistered
	if w.Position != want {
		t.Fatalf("the pair change wrote %+v, want %+v", w.Position, want)
	}
	read := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 {
		t.Fatalf("the read after the pair change is %+v, want the merged view from read_seq 0", read)
	}
	r.accounted(r.inForce(r.live(r.pairMarker(read.RequestID, 30, 0, old.Seq, sourceStream)), moved, 38, accountedAt))
	if v := r.view(); v.Activated || v.RegistrationSeq != moved.Seq {
		t.Fatalf("view %+v, want the earlier registration's marker passed with no change", v)
	}
	r.handled(r.live(r.catchCopy(read.RequestID, r.siblingMailbox, 37, 30)))
	r.accounted(r.live(r.pairMarker(read.RequestID, 40, 37, moved.Seq, "src-restored")))
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 40 {
		t.Fatalf("activation (%d, %t), want the moved pair's marker 40", point, known)
	}
	r.accounted(r.readDone(read.RequestID, 41, 40))

	effects = r.inForce(r.live(r.pairMarker("", 45, 40, old.Seq, sourceStream)), old, 0, time.Time{})
	w = one[nativeclient.WritePosition](t, effects)
	if p := w.Position; p.RegistrationSeq != old.Seq || p.RegistrationStream != old.Stream || p.ReadSeq != 0 || p.MailboxSeq != 40 || !p.AccountedAt.IsZero() {
		t.Fatalf("the pair's return wrote %+v, want the old pair at read_seq 0 with mailbox_seq 40 kept and no watermark", p)
	}
	read = one[nativeclient.SendCatchup](t, r.written(w.Write)).Request
	r.accounted(r.live(r.pairMarker(read.RequestID, 30, 0, old.Seq, sourceStream)))
	if _, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatal("the old marker 30, at or below the kept mailbox_seq, activated the context")
	}
	r.handled(r.live(r.catchCopy(read.RequestID, r.siblingMailbox, 37, 30)))
	r.accounted(r.inForce(r.live(r.pairMarker(read.RequestID, 40, 37, moved.Seq, "src-restored")), old, 0, time.Time{}))
	r.accounted(r.live(r.pairMarker(read.RequestID, 45, 40, old.Seq, sourceStream)))
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 45 {
		t.Fatalf("activation (%d, %t), want the returned pair's new marker 45", point, known)
	}
}

// go-v-pair-change, case 4, at the machine, and rule 16: the tail check of a marker of another pair
// that answers an unknown challenge reports, and registers only after the host's success; a pair
// change whose captured watermark is under another mailbox_stream_id writes a void watermark.
// Catches: a machine that registers before the report, and one that keeps a watermark of an
// identity it does not know.
func TestAPairCheckChallengeReportsAndAnUnknownWatermarkIsVoid(t *testing.T) {
	t.Parallel()
	t.Run("challenge", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(35))
		r.settle()
		effects := r.live(r.pairMarker("", 40, 35, 9, "src-restored"))
		tail := one[nativeclient.SendTail](t, effects).Request.RequestID
		effects = r.gone(r.ctx, tail, listenerwire.CatchupRefusalUnknown)
		none[nativeclient.SendRegistration](t, effects)
		none[nativeclient.WritePosition](t, effects)
		g := one[nativeclient.ReportGap](t, effects)
		if ack := one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)).Request; ack.Acknowledges == nil {
			t.Fatalf("registration %+v, want one acknowledging the challenge", ack)
		}
	})
	t.Run("an unknown watermark identity", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(35))
		r.settle()
		tail := one[nativeclient.SendTail](t, r.live(r.pairMarker("", 40, 35, 9, "src-restored"))).Request.RequestID
		reg := tailRegistrationOf(native.ContextRetirementPair{Seq: 9, Stream: restoredStream}, streamB, r.now)
		reg.AccountedSeq, reg.AccountedAt = 38, r.now
		effects := r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
			RequestID: tail, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 40, TailAt: r.now, Registration: reg},
		}})
		if p := one[nativeclient.WritePosition](t, effects).Position; p.AccountedSeq != 0 || !p.AccountedAt.IsZero() || p.RegistrationSeq != 9 {
			t.Fatalf("the pair change wrote %+v, want registration 9 with a void watermark", p)
		}
	})
}
