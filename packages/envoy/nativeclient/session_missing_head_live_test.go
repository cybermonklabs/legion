//go:build natslive

package nativeclient_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-missing-head on real NATS: the scripted host (session_standin_script_live_test.go) keeps a
// record of each session id it minted, with the time, and of each context whose registration it
// began, and answers the library's question by the four conditions on a missing head, on its own
// clock with a margin of a minute: the session id's minting is in its record, less than 48 hours
// old, and more than an hour and the margin after the challenge's generation_seen, and no
// registration of the context is begun. The catch-up service is the real one where it gives the
// state, a first registration over a key with no value, and the scripted stand-in elsewhere.

// mintedFor sets the host's record to hold the live session's minting at minted, its clock at now.
func (h *scriptedHost) mintedFor(minted, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.minted[liveSession] = minted
	h.now = now
}

// questionsAsked is each question the host was asked.
func (h *scriptedHost) questionsAsked() []hostQuestion {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.questions)
}

// newContextAcknowledged fails t unless the host was asked once, with seen as generation_seen, and
// answered new; recorded no gap; and the registration req acknowledges one of given, the bindings of
// the challenges the session was given, as the challenge carried it.
func newContextAcknowledged(t *testing.T, h *scriptedHost, req listenerwire.CatchupRegisterRequest, given []native.ContextBinding, seen time.Time) {
	t.Helper()
	if qs := h.questionsAsked(); len(qs) != 1 || qs[0].seen == nil || !qs[0].seen.Equal(seen) || !qs[0].isNew {
		t.Fatalf("the host was asked %+v, want one question with generation_seen %s answered new", qs, seen)
	}
	if gaps := h.gaps(); len(gaps) != 0 {
		t.Fatalf("the host recorded %+v, want no gap over a new context", gaps)
	}
	if req.Acknowledges == nil || !slices.ContainsFunc(given, func(b native.ContextBinding) bool { return reflect.DeepEqual(*req.Acknowledges, b) }) {
		t.Fatalf("the registration %+v acknowledges %+v, want one of the challenges' bindings %+v", req, req.Acknowledges, given)
	}
}

// challengesGiven is the binding of each challenge on tap's wire, a registration's or a tail
// check's, in the order the session was given them.
func challengesGiven(tap *wireTap) []native.ContextBinding {
	var out []native.ContextBinding
	for _, m := range messagesOf(tap.carried.all(), false) {
		if c, err := native.DecodeContextChallenge(m.body); err == nil {
			out = append(out, c.Challenge)
		} else if a, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](m.body); err == nil && a.Challenge != nil {
			out = append(out, a.Challenge.Challenge)
		}
	}
	return out
}

// go-v-missing-head, case 1: a new context of a session id the host minted less than 48 hours
// before and more than an hour and the margin after the challenge's generation_seen: over a key with
// no value, the real service's challenge of a first registration, and over a creation record alone,
// the stand-in's. The library asks the host first, passing generation_seen unchanged, gets new,
// sends the registration acknowledging the challenge's binding, and the host shows no gap; the real
// service commits it. Catches: a library that asks the host nothing, which reports a gap here; one
// that takes only a key with no value as a missing head; one that drops generation_seen; and one that
// registers without acknowledges after new.
func TestGoVMissingHeadCase1ANewContextRegistersWithNoGap(t *testing.T) {
	t.Parallel()
	t.Run("a key with no value on the real service", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		// A collection pass creates the bucket generation's key, whose stored time the service's
		// challenge carries as generation_seen; the test writes it as the pass does.
		generation, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(generation, []byte{}, 0)
		events := &recorded[string]{}
		h := newScriptedHost(events)
		h.gate = make(chan struct{})
		tap := newWireTap()
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
			cfg.Host, cfg.Activated = h, false
			tap.on(cfg)
		})
		var challenge native.ContextChallenge
		testwaitUntilChallenge(t, r, tap, &challenge, func(seen time.Time) {
			h.mintedFor(seen.Add(2*time.Hour), seen.Add(3*time.Hour))
			close(h.gate)
		})
		r.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
		regs := registrations(t, tap, r.ctx)
		if len(regs) < 2 || regs[0].Acknowledges != nil {
			t.Fatalf("the session registered %+v, want its first registration and then one acknowledging the challenge", regs)
		}
		if challenge.Challenge.State != emptyState {
			t.Fatalf("the service's challenge binds state %s, want a key with no value", challenge.Challenge.State)
		}
		newContextAcknowledged(t, h, regs[len(regs)-1], challengesGiven(tap), challenge.GenerationSeen)
	})
	t.Run("a creation record alone on the stand-in", func(t *testing.T) {
		t.Parallel()
		x := newReportRig(t, false)
		seen := time.Now().Add(-5 * time.Hour).UTC()
		x.h.mintedFor(seen.Add(2*time.Hour), seen.Add(3*time.Hour))
		s := x.start(t, "s", nil, heldIssue)
		first := x.s.next(t, listenerwire.CatchupVerbRegister)
		b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, creationState, native.ContextRetirementPair{}, time.Now())
		x.s.challenge(t, first, b, seen)
		reg := x.s.next(t, listenerwire.CatchupVerbRegister)
		newContextAcknowledged(t, x.h, reg.register(t), []native.ContextBinding{b}, seen)
		x.s.registered(t, reg, reg.register(t).Change, native.ContextRetirementPair{Seq: 12, Stream: x.writer.RegistrationStream()}, 0, time.Time{})
		x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
	})
}

// testwaitUntilChallenge waits until the session's wire carries the service's challenge of its
// first registration, sets *got to it, and calls seen with its generation_seen before the host is
// asked: the host's record is written from the service's own generation_seen.
func testwaitUntilChallenge(t *testing.T, r *liveRig, tap *wireTap, got *native.ContextChallenge, seen func(time.Time)) {
	t.Helper()
	*got = awaitRecorded(t, "the service's challenge on the session's wire", tap.carried, func(all []carried) (native.ContextChallenge, bool) {
		for _, m := range messagesOf(all, false) {
			if c, err := native.DecodeContextChallenge(m.body); err == nil {
				return c, true
			}
		}
		return native.ContextChallenge{}, false
	})
	if got.GenerationSeen.IsZero() {
		t.Fatalf("the service's challenge %+v carries no generation_seen", *got)
	}
	seen(got.GenerationSeen)
}

// go-v-missing-head, case 2: the same missing head where the minting is 48 hours old, where the
// record holds no minting of the session id, where the challenge carries no generation_seen, where
// generation_seen is less than an hour and the margin before the minting, and where the record
// already holds a begun registration of the context: the host answers known, and the library gives
// one context_unknown report, which the host answers wait first, and then, with no registration
// acknowledging a binding on its wire before the host answers applied, the registration
// acknowledging the binding under a new change id. In a last run the host's first answer to the
// question is an error and its second new: the library asks again and then registers acknowledging
// the binding, with no report. Catches: a library that takes known as new, which shows no gap; one
// that registers in the step that gives the report; one that rewrites generation_seen to an earlier
// time; and one that takes an error as either answer.
func TestGoVMissingHeadCase2KnownReportsAndAnErrorIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		minted, now time.Duration // from generation_seen; minted < 0 holds no minting
		noSeen      bool
		begun       bool
		failFirst   bool
	}{
		"a minting 48 hours old":             {minted: 2 * time.Hour, now: 50 * time.Hour},
		"no minting":                         {minted: -1, now: 3 * time.Hour},
		"no generation_seen":                 {minted: 2 * time.Hour, now: 3 * time.Hour, noSeen: true},
		"generation_seen within the hour":    {minted: time.Hour, now: 2 * time.Hour},
		"a begun registration":               {minted: 2 * time.Hour, now: 3 * time.Hour, begun: true},
		"an error first, then a new context": {minted: 2 * time.Hour, now: 3 * time.Hour, failFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, false)
			seen := time.Now().Add(-10 * time.Hour).UTC()
			if tc.minted >= 0 {
				x.h.mintedFor(seen.Add(tc.minted), seen.Add(tc.now))
			} else {
				x.h.mintedFor(time.Time{}, seen.Add(tc.now))
				delete(x.h.minted, liveSession)
			}
			if tc.begun {
				x.h.begun[x.ctx] = true
			}
			if tc.failFirst {
				x.h.asked = []error{errors.New("the host's record is unreadable")}
			} else {
				x.h.outcomes = []string{string(nativeclient.HostWait)}
			}
			s := x.start(t, "s", nil, heldIssue)
			first := x.s.next(t, listenerwire.CatchupVerbRegister)
			b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, emptyState, native.ContextRetirementPair{}, time.Now())
			sent := seen
			if tc.noSeen {
				sent = time.Time{}
			}
			x.s.challenge(t, first, b, sent)
			if !tc.failFirst {
				x.unregisteredWhileTheHostWaits(t, s)
			}
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b, first.register(t).Change)
			acknowledgedAnew(t, x.tap, x.ctx)
			qs := x.h.questionsAsked()
			for _, q := range qs {
				if tc.noSeen != (q.seen == nil) || (q.seen != nil && !q.seen.Equal(seen)) {
					t.Fatalf("the host was asked %+v, want generation_seen %v as the challenge carried it", q, sent)
				}
			}
			if tc.failFirst {
				if len(qs) != 2 || !qs[0].silent || !qs[1].isNew || len(x.h.gaps()) != 0 {
					t.Fatalf("questions %+v and reports %+v, want an error, then new, and no report", qs, x.h.gaps())
				}
			} else {
				if len(qs) != 1 || qs[0].isNew {
					t.Fatalf("questions %+v, want one answered known", qs)
				}
				x.reportedOnce(t, b, nativeclient.GapContextUnknown, heldIssueHints, req.Change)
			}
			x.s.registered(t, reg, req.Change, native.ContextRetirementPair{Seq: 12, Stream: x.writer.RegistrationStream()}, 0, time.Time{})
			x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
		})
	}
}

// go-v-missing-head, case 3: a challenge over a head that carries lost, over a registration that
// resolves unknown, over a retirement, and over a creation record that carries collect, for a session
// id whose minting is more than 72 hours old: the library reports without asking the host, the host
// answers the report wait first, and only once it answers applied does the session's wire carry the
// registration acknowledging the binding, under a new change id. Catches: a library that asks the
// host over any of these states, and one that registers in the step that gives the report.
func TestGoVMissingHeadCase3EveryOtherStateIsReportedWithoutAQuestion(t *testing.T) {
	t.Parallel()
	collect, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ reason, state, kind string }{
		"a head that carries lost":             {native.ContextChallengeUnknown, stateOf("a head that carries lost"), nativeclient.GapContextUnknown},
		"a registration that resolves unknown": {native.ContextChallengeUnknown, stateOf("a registration that resolves unknown"), nativeclient.GapContextUnknown},
		"a retirement":                         {native.ContextChallengeRetired, stateOf("a retirement"), nativeclient.GapContextRetired},
		"a creation record with collect":       {native.ContextChallengeUnknown, digestOf(collect), nativeclient.GapContextUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, true)
			x.h.outcomes = []string{string(nativeclient.HostWait)}
			seen := time.Now().Add(-100 * time.Hour).UTC()
			x.h.mintedFor(seen.Add(2*time.Hour), time.Now())
			s := x.start(t, "s", nil, heldIssue)
			b := liveBinding(t, x.liveRig, x.ctx, tc.reason, tc.state, native.ContextRetirementPair{Seq: 31, Stream: x.pair.Stream}, time.Now())
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, seen)
			x.unregisteredWhileTheHostWaits(t, s)
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b)
			acknowledgedAnew(t, x.tap, x.ctx)
			if qs := x.h.questionsAsked(); len(qs) != 0 {
				t.Fatalf("the host was asked %+v, want no question over %s", qs, name)
			}
			x.reportedOnce(t, b, tc.kind, heldIssueHints, req.Change)
			x.s.registered(t, reg, req.Change, x.pair, 0, time.Time{})
			x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
		})
	}
}

func TestGoVMissingHeadTheOwnCreationRecordIsAcknowledgedWithoutAnotherHostCall(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, false)
	seen := time.Now().Add(-5 * time.Hour).UTC()
	x.h.mintedFor(seen.Add(2*time.Hour), seen.Add(3*time.Hour))
	s := x.start(t, "own-creation", nil, heldIssue)
	first := x.s.next(t, listenerwire.CatchupVerbRegister)
	empty := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, emptyState, native.ContextRetirementPair{}, time.Now())
	x.s.challenge(t, first, empty, seen)
	ack := x.s.next(t, listenerwire.CatchupVerbRegister)
	newContextAcknowledged(t, x.h, ack.register(t), []native.ContextBinding{empty}, seen)
	created := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, creationState, native.ContextRetirementPair{}, time.Now())
	x.s.challenge(t, ack, created, seen)
	retry := x.s.next(t, listenerwire.CatchupVerbRegister)
	acknowledgesLive(t, retry.register(t), created, first.register(t).Change, ack.register(t).Change)
	x.s.registered(t, retry, retry.register(t).Change, native.ContextRetirementPair{Seq: 12, Stream: x.writer.RegistrationStream()}, 0, time.Time{})
	x.awaitView(s, "the own creation record replaced", func(v nativeclient.ContextView) bool { return v.Registered })
	if questions, gaps := x.h.questionsAsked(), x.h.gaps(); len(questions) != 1 || len(gaps) != 0 {
		t.Fatalf("own creation record got questions %+v and reports %+v, want the first question alone", questions, gaps)
	}
}

func TestGoVMissingHeadAnotherRunsCreationRecordAsksAndReports(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, false)
	x.h.begun[x.ctx] = true
	s := x.start(t, "another-run-creation", nil, heldIssue)
	first := x.s.next(t, listenerwire.CatchupVerbRegister)
	created := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, creationState, native.ContextRetirementPair{}, time.Now())
	x.s.challenge(t, first, created, time.Time{})
	ack := x.s.next(t, listenerwire.CatchupVerbRegister)
	acknowledgesLive(t, ack.register(t), created, first.register(t).Change)
	x.reportedOnce(t, created, nativeclient.GapContextUnknown, heldIssueHints, ack.register(t).Change)
	if questions := x.h.questionsAsked(); len(questions) != 1 || questions[0].isNew {
		t.Fatalf("another run's creation record got questions %+v, want one answered known", questions)
	}
	x.s.registered(t, ack, ack.register(t).Change, native.ContextRetirementPair{Seq: 12, Stream: x.writer.RegistrationStream()}, 0, time.Time{})
	x.awaitView(s, "the earlier creation record replaced", func(v nativeclient.ContextView) bool { return v.Registered })
}

func TestGoVReportAReturnToASelfRetiredContextGetsItsChallengeAndOneReport(t *testing.T) {
	t.Parallel()
	for _, collected := range []bool{false, true} {
		t.Run(map[bool]string{false: "retirement held", true: "head collected"}[collected], func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			first := r.start(r.cluster.URLs(), "nativeclient-before-"+t.Name())
			r.awaitView(first, "the initial read ended", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
			endedWell(t, testwait.Receive(t, "the first session's retirement", endOf(t, first)))
			r.connectionsClosed()
			if collected {
				r.forgetHead(r.ctx)
			}
			second := r.start(r.cluster.URLs(), "nativeclient-return-"+t.Name())
			r.awaitView(second, "the returned context registered again", func(v nativeclient.ContextView) bool { return v.Registered && v.Held != "" && !v.Reading })
			kind := nativeclient.GapContextRetired
			if collected {
				kind = nativeclient.GapContextUnknown
			}
			if gaps := r.contextGaps(); len(gaps) != 1 || gaps[0].Kind != kind || gaps[0].Context != r.ctx || gaps[0].RecordKey == "" {
				t.Fatalf("the returned context got gaps %+v, want one keyed %s report", gaps, kind)
			}
		})
	}
}
