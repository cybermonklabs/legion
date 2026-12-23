//go:build natslive && unix

package nativeclient_test

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// creationChallenges is the binding of each challenge on tap's wire over a creation record alone.
func creationChallenges(tap *wireTap) []native.ContextBinding {
	return slices.DeleteFunc(challengesGiven(tap), func(b native.ContextBinding) bool {
		return b.Reason != native.ContextChallengeUnknown || b.State != creationState
	})
}

// registrationChallenges is each challenge tap's session was given as a registration's answer.
func registrationChallenges(tap *wireTap) []native.ContextChallenge {
	var out []native.ContextChallenge
	for _, m := range messagesOf(tap.carried.all(), false) {
		if c, err := native.DecodeContextChallenge(m.body); err == nil {
			out = append(out, c)
		}
	}
	return out
}

// answered says whether tap's session was given a message that names change, as every answer to a
// registration under change does.
func answered(tap *wireTap, change string) bool {
	return slices.ContainsFunc(messagesOf(tap.carried.all(), false), func(m wireMessage) bool { return bytes.Contains(m.body, []byte(change)) })
}

// acknowledgesOneOf says req acknowledges one of bindings, as its challenge carried it.
func acknowledgesOneOf(req listenerwire.CatchupRegisterRequest, bindings []native.ContextBinding) bool {
	return req.Acknowledges != nil && slices.ContainsFunc(bindings, func(b native.ContextBinding) bool { return reflect.DeepEqual(*req.Acknowledges, b) })
}

// go-v-missing-head, case 4, on real NATS with the real catch-up service: one session registers two
// new contexts at once, each through a library of its own with the scripted host
// (session_standin_script_live_test.go), which answers new for each. The service holds the first
// context's acknowledged registration at its commit (catchuptest.HoldRegistrationCommit) while the
// second's commits and moves the session's slot record, and the test releases the hold before the
// request's own bound ends. The held commit is then refused, and the retry answers the held
// registration with the challenge over the creation record that the first context's own
// registration wrote. The hold takes the session's first head commit of whatever kind, so nothing of
// the session goes before the two registrations. In the first run the library that sent the held
// registration takes that challenge; in the second it stops before the release and starts again,
// so the record is another run's, and the host holds its answer to the started library's report
// until the test moves the session's clock by HostAnswer. A held registration answered before its
// release, or no challenge over that creation record, fails the run as not exercised. Pass: in the
// first run both contexts commit, the refused one under a new change id acknowledging that
// challenge's binding, with no second question to the host and no report; in the second the library
// asks the host, gets known and reports context_unknown, sends no registration while the host holds
// the report, and once the host answers applied sends the registration acknowledging that binding
// under a new change id. Catches: a library that reports over its own creation record, which fails
// the first run, and one that skips the question over a creation record another run wrote, or
// registers before its host's success, which fails the second.
func TestGoVMissingHeadCase4TwoRegistrationsOfOneSessionRefuseEachOtherAtItsSlotRecord(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"its own record", "another run's record"} {
		t.Run(run, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			var hold *catchuptest.CommitHold
			catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { hold = catchuptest.HoldRegistrationCommit(cfg, liveSession) })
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
			s := r.startWith(r.cluster.URLs(), "nativeclient-first-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				cfg.Host, cfg.Activated = h, false
				tap.on(cfg)
			})
			var challenge native.ContextChallenge
			testwaitUntilChallenge(t, r, tap, &challenge, func(seen time.Time) {
				h.mintedFor(seen.Add(2*time.Hour), seen.Add(3*time.Hour))
				close(h.gate)
			})
			if err := hold.Reached(testwait.Context(t)); err != nil {
				t.Fatalf("not exercised: no commit of the session was held: %v", err)
			}
			held := registrations(t, tap, r.ctx)
			if len(held) != 2 || held[1].Acknowledges == nil || held[1].Acknowledges.State != emptyState {
				t.Fatalf("the first context registered %+v by the held commit, want its first registration and one acknowledging the key with no value", held)
			}
			ack := held[1]
			// The host records the first context's registration as begun at its new.
			h.mu.Lock()
			h.begun[r.ctx] = true
			h.mu.Unlock()
			second := contextOf(t, "DOCS")
			name := "nativeclient-second-" + t.Name()
			other := r.startWith(r.cluster.URLs(), name, func(cfg *nativeclient.SessionConfig) {
				cfg.Token, cfg.Host, cfg.Activated = tokenOf("DOCS"), h, false
				cfg.NATS = append(r.cluster.Session(t, liveSession, second).Options(t), nats.Name(name))
			})
			r.awaitView(other, "the second context's registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
			if answered(tap, ack.Change) {
				t.Fatalf("not exercised: the held registration %s was answered before its release, so its hold ended at the request's bound", ack.Change)
			}
			if run == "another run's record" {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				hold.Release()
				h.mu.Lock()
				h.outcomes = []string{scriptSilent}
				h.mu.Unlock()
				again := newWireTap()
				s = r.startWith(r.cluster.URLs(), "nativeclient-again-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
					cfg.Host, cfg.Activated, cfg.HostAnswer = h, false, reportHostAnswer
					again.on(cfg)
				})
				var key string
				r.until("the started library's report with the host, or its registration in force", func() bool {
					for _, e := range events.all() {
						if k, ok := strings.CutPrefix(e, "report "); ok {
							if k, ok = strings.CutSuffix(k, " "+scriptSilent); ok {
								key = k
								return true
							}
						}
					}
					v, err := s.View(testwait.Context(t))
					return err == nil && v.Registered
				})
				records := creationChallenges(again)
				if len(records) == 0 {
					t.Fatalf("not exercised: the started library was given no challenge over the creation record, only %+v, so the held commit was not refused", challengesGiven(again))
				}
				if regs := registrations(t, again, r.ctx); key == "" || len(regs) != 1 || regs[0].Acknowledges != nil {
					t.Fatalf("the started context registered %+v before its host answered the report (held: %t), want only its first registration", regs, key != "")
				}
				r.clock.Advance(reportHostAnswer)
				r.awaitView(s, "the started context's registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
				regs := registrations(t, again, r.ctx)
				if len(regs) != 2 || !acknowledgesOneOf(regs[1], records) {
					t.Fatalf("the started context registered %+v, want its first registration and then one under a new change id acknowledging one of the creation record's challenges %+v", regs, records)
				}
				before(t, events, "report "+key+" "+scriptSilent, "report "+key+" applied")
				if qs := h.questionsAsked(); len(qs) != 3 || qs[2].context != r.ctx || qs[2].isNew {
					t.Fatalf("the host was asked %+v, want new for each context and then known over the record another run wrote", qs)
				}
				if gaps := h.gaps(); len(gaps) != 1 || gaps[0].Kind != nativeclient.GapContextUnknown || gaps[0].Context != r.ctx || gaps[0].RecordKey != key || key != recordKeyOf(t, *regs[1].Acknowledges) {
					t.Fatalf("the host recorded %+v, want one context_unknown report of %s under the acknowledged binding's record key", gaps, r.ctx)
				}
				return
			}
			hold.Release()
			r.awaitView(s, "the first context's registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
			given := registrationChallenges(tap)
			i := slices.IndexFunc(given, func(c native.ContextChallenge) bool {
				return c.Change == ack.Change && c.Challenge.Reason == native.ContextChallengeUnknown && c.Challenge.State == creationState
			})
			if i < 0 {
				t.Fatalf("not exercised: after its release the held registration %s met no challenge over its own creation record, only %+v", ack.Change, given)
			}
			own := given[i].Challenge
			regs := registrations(t, tap, r.ctx)
			if len(regs) != 3 || !acknowledgesOneOf(regs[2], []native.ContextBinding{own}) {
				t.Fatalf("the first context registered %+v, want its first registration, the one acknowledging the key with no value, and one under a new change id acknowledging %+v", regs, own)
			}
			if qs := h.questionsAsked(); len(qs) != 2 || !qs[0].isNew || !qs[1].isNew || qs[0].context == qs[1].context {
				t.Fatalf("the host was asked %+v, want one question for each context, each answered new", qs)
			}
			if gaps := h.gaps(); len(gaps) != 0 {
				t.Fatalf("the host recorded %+v, want no gap over a context whose first commit was refused", gaps)
			}
		})
	}
}
