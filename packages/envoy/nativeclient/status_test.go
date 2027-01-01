package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
	"github.com/nats-io/nats.go"
)

const statusSecret = "the-text-of-a-message"

func statusRig(t testing.TB, disturb func(q request, n int) *treatment) *rig {
	r := newRig(t, reviewer)
	r.config.Log = slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.svc.treat = func(q request, n int) *treatment {
		if disturb == nil || q.Verb == native.HeartbeatVerb {
			return nil
		}
		return disturb(q, n)
	}
	return r
}

func statusEach(verb string, how treatment) func(request, int) *treatment {
	return func(q request, _ int) *treatment {
		if q.Verb == verb {
			return &how
		}
		return nil
	}
}

func statusAfterAPause(how treatment) func(request, int) *treatment {
	return func(q request, n int) *treatment {
		switch {
		case q.Verb != native.RoleCallVerbReceipt:
			return nil
		case n == 1:
			return &treatment{answer: unavailable(q.Verb, time.Second)}
		}
		return &how
	}
}

func statusOf(t testing.TB, r *rig, role nativeclient.Role) nativeclient.RoleStatus {
	t.Helper()
	for _, s := range r.Status() {
		if s.Role == role {
			return s
		}
	}
	t.Fatalf("the session says nothing of %s", role)
	return nativeclient.RoleStatus{}
}

func statusAt(t testing.TB, what string, got, want time.Time) {
	t.Helper()
	if d := got.Sub(want); d < -time.Millisecond || d > time.Millisecond {
		t.Errorf("%s is %s, want %s", what, got.Format(time.StampMilli), want.Format(time.StampMilli))
	}
}

func statusNext(t testing.TB, r *rig, s nativeclient.RoleStatus, verb string) {
	t.Helper()
	if !s.NextTry.After(time.Now()) {
		t.Fatalf("the next try is %s, want a time to come", s.NextTry)
	}
	before := len(r.svc.sent(verb, s.Role))
	after(time.Until(s.NextTry) - time.Millisecond)
	if n := len(r.svc.sent(verb, s.Role)); n != before {
		t.Errorf("a %s went out before the next try", verb)
	}
	after(2 * time.Millisecond)
	sent := r.svc.sent(verb, s.Role)
	if len(sent) != before+1 {
		t.Fatalf("%d requests of %s went out at the next try, want one", len(sent)-before, verb)
	}
	statusAt(t, "the next "+verb, sent[before].At, s.NextTry)
}

func statusLast(q []request) request { return q[len(q)-1] }

func statusNewerBody(text string) string {
	return strings.Replace(body(text), "{", `{"format":99,`, 1)
}

func TestStatusSaysWhyARoleGetsNoMail(t *testing.T) {
	t.Parallel()
	none := time.Time{}
	for _, run := range []struct {
		reason nativeclient.Reason
		name   string
		check  func(t *testing.T)
	}{
		{nativeclient.ReasonNotHeld, "another session has the role", func(t *testing.T) {
			r := statusRig(t, nil)
			r.svc.take(reviewer)
			r.start(t)
			after(time.Second)
			s, answered := statusOf(t, r, reviewer), r.svc.nth(native.RoleCallVerbClaim, reviewer, 1).At.Add(2*lag)
			statusIs(t, s, nativeclient.ReasonNotHeld, false, native.RoleCallVerbClaim)
			statusAt(t, "since", s.Since, answered)
			statusAt(t, "the last call", s.LastAt, answered)
			statusAt(t, "the next try", s.NextTry, none)
		}},
		{nativeclient.ReasonNotHeld, "the host has released the role", func(t *testing.T) {
			r := statusRig(t, nil)
			r.start(t)
			after(time.Second)
			r.Release(reviewer)
			after(time.Second)
			s, answered := statusOf(t, r, reviewer), r.svc.nth(native.RoleCallVerbRelease, reviewer, 1).At.Add(2*lag)
			statusIs(t, s, nativeclient.ReasonNotHeld, false, native.RoleCallVerbRelease)
			statusAt(t, "since", s.Since, answered)
			statusAt(t, "the last call", s.LastAt, answered)
			statusAt(t, "the next try", s.NextTry, none)
		}},
		{nativeclient.ReasonPending, "another process of the session has the role", func(t *testing.T) {
			r := statusRig(t, nil)
			r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
			r.start(t)
			after(time.Second)
			s, first := statusOf(t, r, reviewer), r.svc.nth(native.RoleCallVerbClaim, reviewer, 1).At.Add(2*lag)
			statusIs(t, s, nativeclient.ReasonPending, false, native.RoleCallVerbClaim)
			statusAt(t, "since", s.Since, first)
			statusAt(t, "the last call", s.LastAt, first)
			statusNext(t, r, s, native.RoleCallVerbClaim)

			after(time.Second)
			s = statusOf(t, r, reviewer)
			statusIs(t, s, nativeclient.ReasonPending, false, native.RoleCallVerbClaim)
			statusAt(t, "since, after the second claim", s.Since, first)
			statusAt(t, "the last call", s.LastAt, r.svc.nth(native.RoleCallVerbClaim, reviewer, 2).At.Add(2*lag))
			statusNext(t, r, s, native.RoleCallVerbClaim)
		}},
		{nativeclient.ReasonNotAllowed, "the rights do not reach the role", func(t *testing.T) {
			r := statusRig(t, nil)
			r.config.Roles, r.config.Rights = []nativeclient.Role{planner}, rights("narrow")
			r.start(t)
			after(time.Second)
			s := statusOf(t, r, planner)
			statusIs(t, s, nativeclient.ReasonNotAllowed, false, native.RoleCallVerbRead)
			statusAt(t, "since", s.Since, r.svc.nth(native.RoleCallVerbClaim, planner, 1).At.Add(2*lag))
			statusAt(t, "the last call", s.LastAt, r.svc.nth(native.RoleCallVerbRead, planner, 1).At.Add(2*lag))
			statusAt(t, "the next try", s.NextTry, none)
		}},
		{nativeclient.ReasonNoAnswer, "no claim is answered", func(t *testing.T) {
			r := statusRig(t, func(request, int) *treatment { return &treatment{loseRequest: true} })
			r.start(t)
			after(time.Minute)
			s, first := statusOf(t, r, reviewer), r.svc.nth(native.RoleCallVerbClaim, reviewer, 1).At
			statusIs(t, s, nativeclient.ReasonNoAnswer, false, native.RoleCallVerbClaim)
			if s.LastAnswer != "none" {
				t.Errorf("the last answer is %q, want none", s.LastAnswer)
			}
			statusAt(t, "since", s.Since, first)
			statusAt(t, "the last call", s.LastAt, statusLast(r.svc.sent(native.RoleCallVerbClaim, reviewer)).At)
			statusNext(t, r, s, native.RoleCallVerbClaim)
		}},
		{nativeclient.ReasonNoAnswer, "a receipt has no answer", func(t *testing.T) {
			r := statusRig(t, statusEach(native.RoleCallVerbReceipt, treatment{loseRequest: true}))
			r.svc.store(reviewer, "one")
			r.start(t)
			after(0)
			first := r.svc.await(native.RoleCallVerbReceipt, reviewer, 1, time.Millisecond).At
			for _, wait := range []time.Duration{0, time.Second, time.Minute, 5 * time.Minute} {
				after(wait)
				s := statusOf(t, r, reviewer)
				if s.Reason != nativeclient.ReasonNoAnswer || s.Unconfirmed != 1 || !s.Held {
					t.Errorf("%s after the receipt the library says %+v, want one unconfirmed message that waits for an answer", time.Since(first), s)
				}
				statusAt(t, "since", s.Since, first)
			}
			statusNext(t, r, statusOf(t, r, reviewer), native.RoleCallVerbReceipt)
		}},
		{nativeclient.ReasonNoAnswer, "no answer can be read after a named pause", func(t *testing.T) {
			r := statusRig(t, statusAfterAPause(treatment{answer: []byte("{}")}))
			r.svc.store(reviewer, "one")
			r.start(t)
			after(time.Minute)
			s := statusOf(t, r, reviewer)
			statusIs(t, s, nativeclient.ReasonNoAnswer, true, native.RoleCallVerbReceipt)
			statusNext(t, r, s, native.RoleCallVerbReceipt)
		}},
		{nativeclient.ReasonNoAnswer, "there is no connection", func(t *testing.T) {
			r := statusRig(t, nil)
			r.start(t)
			after(time.Second)
			broke := time.Now()
			r.svc.lose(errors.New("no server"))
			after(time.Minute)
			s := statusOf(t, r, reviewer)
			statusIs(t, s, nativeclient.ReasonNoAnswer, true, native.RoleCallVerbCatchup)
			statusAt(t, "since", s.Since, broke)
		}},
		{nativeclient.ReasonPause, "the service named a pause", func(t *testing.T) {
			r := statusRig(t, func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbCatchup && n == 2 {
					return &treatment{answer: unavailable(q.Verb, time.Minute)}
				}
				return nil
			})
			r.start(t)
			after(time.Second)
			r.svc.store(reviewer, "one")
			after(time.Second)
			s, asked := statusOf(t, r, reviewer), r.svc.nth(native.RoleCallVerbCatchup, reviewer, 2).At
			statusIs(t, s, nativeclient.ReasonPause, true, native.RoleCallVerbCatchup)
			if s.LastAnswer != native.RoleCatchupResultUnavailable {
				t.Errorf("the last answer is %q, want %q", s.LastAnswer, native.RoleCatchupResultUnavailable)
			}
			pushWithin(t, "since, after the call", s.Since.Sub(asked), 0, 2*lag)
			statusAt(t, "the last call", s.LastAt, asked.Add(2*lag))
			statusNext(t, r, s, native.RoleCallVerbCatchup)
		}},
		{nativeclient.ReasonHost, "the host has a message", func(t *testing.T) {
			r := statusRig(t, nil)
			r.host.answers = nil
			r.svc.store(reviewer, "one")
			r.start(t)
			after(time.Second)
			for _, wait := range []time.Duration{0, 5 * time.Minute} {
				after(wait)
				s := statusOf(t, r, reviewer)
				statusIs(t, s, nativeclient.ReasonHost, true, "")
				if s.WithHost != 1 {
					t.Errorf("%d messages are with the host, want 1", s.WithHost)
				}
				statusAt(t, "since", s.Since, r.host.nth(reviewer, 1).At)
				statusAt(t, "the next try", s.NextTry, none)
			}
		}},
		{nativeclient.ReasonHost, "the host has all that it may have", func(t *testing.T) {
			r := statusRig(t, nil)
			r.host.answers = nil
			for i := range 20 {
				r.svc.store(reviewer, fmt.Sprint(i))
			}
			r.start(t)
			after(time.Second)
			s := statusOf(t, r, reviewer)
			statusIs(t, s, nativeclient.ReasonHost, true, native.RoleCallVerbCatchup)
			if n := len(r.host.open(reviewer)); n != 16 || s.WithHost != n {
				t.Errorf("the library says that %d messages are with the host, and it has %d", s.WithHost, n)
			}
			statusAt(t, "since", s.Since, r.host.nth(reviewer, 1).At)
		}},
		{nativeclient.ReasonNewerFormat, "a message waits for a newer release", func(t *testing.T) {
			r := statusRig(t, nil)
			r.svc.storeCopy(reviewer, statusNewerBody("one"), "envoy.roles.v1.send.session."+otherSession+".c1", false)
			r.start(t)
			after(time.Second)
			s, answered := statusOf(t, r, reviewer), r.svc.nth(native.RoleCallVerbCatchup, reviewer, 1).At.Add(2*lag)
			statusIs(t, s, nativeclient.ReasonNewerFormat, true, native.RoleCallVerbCatchup)
			if s.NewerFormat != 1 || s.WithHost != 0 || s.Unconfirmed != 0 {
				t.Errorf("the library says %+v, want one message for a newer release and nothing else", s)
			}
			statusAt(t, "since", s.Since, answered)
			statusAt(t, "the last call", s.LastAt, answered)
			statusAt(t, "the next try", s.NextTry, none)
		}},
		{nativeclient.ReasonNothing, "there is nothing to do", func(t *testing.T) {
			r := statusRig(t, nil)
			r.svc.store(reviewer, "one")
			r.start(t)
			after(time.Second)
			s, answered := statusOf(t, r, reviewer), r.svc.nth(native.RoleCallVerbReceipt, reviewer, 1).At.Add(2*lag)
			statusIs(t, s, nativeclient.ReasonNothing, true, native.RoleCallVerbReceipt)
			if s.Unconfirmed != 0 || s.WithHost != 0 || s.NewerFormat != 0 {
				t.Errorf("the library says %+v, want nothing open", s)
			}
			statusAt(t, "held since", s.HeldSince, r.svc.nth(native.RoleCallVerbClaim, reviewer, 1).At.Add(2*lag))
			if want := r.svc.leaseOf(reviewer).epoch; s.Epoch != want {
				t.Errorf("the epoch is %d, want %d", s.Epoch, want)
			}
			statusAt(t, "since", s.Since, answered)
			statusAt(t, "the last call", s.LastAt, answered)
			statusAt(t, "the next try", s.NextTry, none)
		}},
	} {
		t.Run(string(run.reason)+": "+run.name, func(t *testing.T) { synctest.Test(t, run.check) })
	}
}

func statusIs(t testing.TB, s nativeclient.RoleStatus, reason nativeclient.Reason, held bool, call string) {
	t.Helper()
	if s.Reason != reason || s.Held != held || call != "" && s.LastCall != call {
		t.Errorf("the library says %+v, want the reason %s, held %t and the last call %s", s, reason, held, call)
	}
	if s.LastCall == "" || s.LastAnswer == "" || s.LastAt.IsZero() {
		t.Errorf("the library says %+v, want its last call with its answer", s)
	}
	if held == (s.Epoch == 0) || held == s.HeldSince.IsZero() {
		t.Errorf("the library says held %t, epoch %d since %s", s.Held, s.Epoch, s.HeldSince)
	}
}

// A heartbeat's read of a sound lease changes nothing, so the reason goes on from where it began.
func TestStatusSinceOutlastsAHeartbeat(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		reason nativeclient.Reason
		before func(r *rig)
	}{
		{nativeclient.ReasonNotHeld, func(r *rig) { r.svc.take(reviewer) }},
		{nativeclient.ReasonNotAllowed, func(r *rig) {
			r.svc.with(func() {
				r.svc.treat = func(q request, _ int) *treatment {
					switch q.Verb {
					case native.RoleCallVerbClaim:
						return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})}
					case native.RoleCallVerbRead:
						return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})}
					}
					return nil
				}
			})
		}},
		{nativeclient.ReasonNewerFormat, func(r *rig) {
			r.svc.storeCopy(reviewer, statusNewerBody("one"), "envoy.roles.v1.send.session."+otherSession+".c1", false)
		}},
		{nativeclient.ReasonNothing, func(*rig) {}},
	} {
		t.Run(string(run.reason), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := statusRig(t, nil)
				run.before(r)
				r.start(t)
				after(time.Second)
				first := statusOf(t, r, reviewer)
				after(8 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n < 5 {
					t.Fatalf("%d reads of the holder went out, want one for each heartbeat", n)
				}
				s := statusOf(t, r, reviewer)
				if first.Reason != run.reason || s.Reason != run.reason {
					t.Fatalf("the reason is %s and then %s, want %s", first.Reason, s.Reason, run.reason)
				}
				statusAt(t, "since, eight minutes later", s.Since, first.Since)
			})
		})
	}
}

func TestStatusNamesTheAnswerToTheLastCall(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		call, answer string
		before       func(r *rig)
	}{
		{native.RoleCallVerbClaim, native.RoleClaimResultRefused, func(r *rig) { r.svc.take(reviewer) }},
		{native.RoleCallVerbCatchup, native.RoleCatchupResultPage, func(*rig) {}},
		{native.RoleCallVerbReceipt, native.RoleEndResultDone, func(r *rig) { r.svc.store(reviewer, "one") }},
	} {
		t.Run(run.call+" answered "+run.answer, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := statusRig(t, nil)
				run.before(r)
				r.start(t)
				after(time.Second)
				if s := statusOf(t, r, reviewer); s.LastCall != run.call || !strings.Contains(s.LastAnswer, run.answer) {
					t.Errorf("the last call is %q and its answer %q, want %q and %q", s.LastCall, s.LastAnswer, run.call, run.answer)
				}
			})
		})
	}
}

func TestStatusTellsEachCallWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbCatchup, native.RoleCallVerbReceipt} {
		t.Run(verb, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := statusRig(t, statusEach(verb, treatment{loseRequest: true}))
				r.config.Times.Heartbeat = 24 * time.Hour
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				for i := range 8 {
					over := statusOf(t, r, reviewer).NextTry
					after(time.Until(over) + time.Millisecond)
					if s := statusOf(t, r, reviewer); (s.LastCall == verb || !s.LastAt.After(over)) && (s.LastCall != verb || s.LastAnswer != "none" || !s.LastAt.Equal(over)) {
						t.Errorf("try %d of the %s ended without an answer at %s, and the library says that the last call is %q, answered %q at %s",
							i+1, verb, over.Format(time.StampMilli), s.LastCall, s.LastAnswer, s.LastAt.Format(time.StampMilli))
					}
				}
			})
		})
	}
}

func TestStatusIsOfEachRoleAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := statusRig(t, func(q request, _ int) *treatment {
			if q.Role == planner {
				return &treatment{loseRequest: true}
			}
			return nil
		})
		r.config.Roles = []nativeclient.Role{planner, tester, reviewer}
		r.host.answers = func(g *given) *nativeclient.Answer { return nil }
		r.svc.store(tester, "one")
		r.start(t)
		after(time.Minute)
		var got []string
		for _, s := range r.Status() {
			got = append(got, s.Role.String()+" "+string(s.Reason))
		}
		want := "ACME.reviewer nothing_to_do, ACME.tester host, OPS.planner no_answer"
		if strings.Join(got, ", ") != want {
			t.Errorf("the session says %q, want %q", strings.Join(got, ", "), want)
		}
	})
}

func TestStatusALongWaitIsLoggedOnce(t *testing.T) {
	t.Parallel()
	receipts := func(r *rig) time.Time { return r.svc.nth(native.RoleCallVerbReceipt, reviewer, 1).At }
	items := func(r *rig) time.Time { return r.host.nth(reviewer, 1).At }
	sound := func(r *rig) { r.svc.with(func() { r.svc.treat = nil }) }
	for _, run := range []struct {
		name, level, waitsFor string
		disturb               func(request, int) *treatment
		answers               func(*given) *nativeclient.Answer
		begin                 func(r *rig)
		since                 func(r *rig) time.Time
		end                   func(r *rig)
	}{
		{
			name: "the host has a message", level: "INFO", waitsFor: "host", since: items,
			answers: func(*given) *nativeclient.Answer { return nil },
			end:     func(r *rig) { r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled) },
		},
		{
			name: "the host puts a message off again and again", level: "INFO", waitsFor: "host", since: items,
			answers: func(*given) *nativeclient.Answer { return &nativeclient.NotNow },
			end: func(r *rig) {
				r.host.mu.Lock()
				defer r.host.mu.Unlock()
				r.host.answers = handles
			},
		},
		{
			name: "the service names a pause again and again", level: "WARN", waitsFor: "pause", since: receipts, answers: handles,
			disturb: statusEach(native.RoleCallVerbReceipt, treatment{answer: unavailable(native.RoleCallVerbReceipt, time.Minute)}),
			end:     sound,
		},
		{
			name: "the service names a pause for the read of the holder", level: "WARN", waitsFor: "pause", answers: handles,
			disturb: statusEach(native.RoleCallVerbRead, treatment{answer: unavailable(native.RoleCallVerbRead, time.Minute)}),
			since: func(r *rig) time.Time {
				after(90 * time.Second)
				return r.svc.nth(native.RoleCallVerbRead, reviewer, 1).At
			},
			end: sound,
		},
		{
			name: "the service names a pause and is slow", level: "WARN", waitsFor: "pause", since: receipts, answers: handles,
			disturb: statusEach(native.RoleCallVerbReceipt, treatment{delay: 4 * time.Second, answer: unavailable(native.RoleCallVerbReceipt, time.Second/2)}),
			end:     sound,
		},
		{
			name: "the service names one pause and is silent then", level: "ERROR", waitsFor: "answer", since: receipts, answers: handles,
			disturb: statusAfterAPause(treatment{loseRequest: true}), end: sound,
		},
		{
			name: "the service names one pause and cannot be read then", level: "ERROR", waitsFor: "answer", since: receipts, answers: handles,
			disturb: statusAfterAPause(treatment{answer: []byte("{}")}), end: sound,
		},
		{
			name: "no answer comes", level: "ERROR", waitsFor: "answer", since: receipts, answers: handles,
			disturb: statusEach(native.RoleCallVerbReceipt, treatment{loseRequest: true}),
			end:     sound,
		},
		{
			name: "no connection stands", level: "ERROR", waitsFor: "connection", answers: handles,
			begin: func(r *rig) { r.svc.lose(errors.New("no server")) },
			end:   func(r *rig) { r.svc.with(func() { r.svc.refuse = nil }) },
		},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := statusRig(t, run.disturb)
				r.host.answers = run.answers
				r.svc.store(reviewer, statusSecret)
				r.start(t)
				after(time.Second)
				epoch, since := r.svc.leaseOf(reviewer).epoch, time.Now()
				if run.begin != nil {
					run.begin(r)
				} else {
					since = run.since(r)
				}

				after(time.Until(since.Add(2*time.Minute - time.Millisecond)))
				if all := logOf(t, r, reviewer); len(all) != 0 {
					t.Errorf("these lines came before two minutes had passed: %+v", all)
				}
				after(time.Second)
				all := logOf(t, r, reviewer)
				if len(all) != 1 {
					t.Fatalf("two minutes brought %d lines of the role, want one: %+v", len(all), all)
				}
				if l := all[0]; l.Level != run.level || !strings.Contains(l.WaitsFor, run.waitsFor) || l.Epoch != epoch {
					t.Errorf("the line is %+v, want one at %s that names epoch %d and waits for the %s", l, run.level, epoch, run.waitsFor)
				}
				statusAt(t, "since", all[0].Since, since)

				after(time.Hour)
				if all := logOf(t, r, reviewer); len(all) != 1 {
					t.Errorf("an hour brought %d lines of the role, want one: %+v", len(all), all[:min(len(all), 3)])
				}

				run.end(r)
				after(7 * time.Minute)
				all = logOf(t, r, reviewer)
				if len(all) != 2 {
					t.Fatalf("%d lines of the role came, want one more when it moves again: %+v", len(all), all[:min(len(all), 3)])
				}
				if l := all[1]; l.Level != "INFO" || l.Epoch != epoch || l.WaitsFor != "" {
					t.Errorf("the last line is %+v, want an ordinary one of epoch %d that waits for nothing", l, epoch)
				}
				if strings.Contains(r.logs.String(), statusSecret) {
					t.Errorf("a line holds the text of the message:\n%s", r.logs.String())
				}
			})
		})
	}
}

func TestStatusNoLineHoldsAMessagesText(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := statusRig(t, nil)
		r.host.answers = func(g *given) *nativeclient.Answer {
			if g.Item.Unreadable != nil {
				return &nativeclient.Handled
			}
			return &nativeclient.Never
		}
		origin := "envoy.roles.v1.send.session." + otherSession + ".c1"
		r.svc.storeCopy(reviewer, statusNewerBody(statusSecret), origin, false)
		r.svc.storeCopy(reviewer, `{"event_id":7,"payload_summary":"`+statusSecret+`"}`, origin, false)
		r.svc.store(reviewer, statusSecret)
		r.start(t)
		after(5 * time.Minute)
		if n := len(r.svc.sent(native.RoleCallVerbRefuse, reviewer)); n != 2 || statusOf(t, r, reviewer).NewerFormat != 1 {
			t.Fatalf("%d messages were refused, want the broken one and the unwanted one beside one of a newer format", n)
		}
		if strings.Contains(r.logs.String(), statusSecret) {
			t.Errorf("a line holds the text of a message:\n%s", r.logs.String())
		}
	})
}

func TestStatusNamesAPauseThatOutlastsTheRights(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && n == 1 {
				return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		before := r.Status()[0]
		r.SetRights(rights("other"))
		after(time.Minute)
		s := r.Status()[0]
		if s.Reason != nativeclient.ReasonPause || !s.Since.Equal(before.Since) || !s.NextTry.Equal(before.NextTry) {
			t.Errorf("after the change the status is %+v, want the pause of before: %+v", s, before)
		}
		after(time.Minute)
		if heard := r.host.heard(reviewer); !slices.Contains(heard, nativeclient.WordStill) || len(r.logs.lines("WARN")) != 1 {
			t.Errorf("after two minutes the host heard %q and the log has %q, want one word and one warning", heard, r.logs.lines("WARN"))
		}
	})
}

func TestStatusCountsARefusalWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := statusRig(t, statusEach(native.RoleCallVerbRefuse, treatment{loseRequest: true}))
		r.host.answers = func(*given) *nativeclient.Answer {
			return &nativeclient.Never
		}
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		first := r.svc.sent(native.RoleCallVerbRefuse, reviewer)[0].At
		for _, wait := range []time.Duration{0, time.Minute} {
			after(wait)
			s := statusOf(t, r, reviewer)
			if s.Reason != nativeclient.ReasonNoAnswer || s.Unconfirmed != 1 || !s.Since.Equal(first) {
				t.Errorf("%s after the refusal the library says %+v, want one unconfirmed answer that waits since then", time.Since(first), s)
			}
		}
	})
}

func TestARoleThatNobodyAnswersIsNotSaidToMove(t *testing.T) {
	t.Parallel()
	for name, act := range map[string]func(*rig){
		"the program ends":       func(r *rig) { r.End(context.Background()) },
		"the host releases it":   func(r *rig) { r.Release(reviewer) },
		"the rights are gone":    func(r *rig) { r.SetRights(nativeclient.Rights{}) },
		"the connection is lost": func(r *rig) { r.svc.lose(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.HeartbeatVerb {
						return nil
					}
					return &treatment{loseRequest: true}
				}
				r.start(t)
				after(3 * time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordStill)
				act(r)
				after(30 * time.Second)
				if heard := r.host.heard(reviewer); slices.Contains(heard, nativeclient.WordMoves) {
					t.Errorf("the host heard %q, and no call of the role was ever answered", heard)
				}
				for _, line := range r.logs.lines("INFO") {
					if strings.Contains(line, "answered again") {
						t.Errorf("the log says that the role is answered again: %s", line)
					}
				}
			})
		})
	}
}

type statusAsker struct {
	slog.Handler
	ask func()
}

func (h statusAsker) Handle(ctx context.Context, line slog.Record) error {
	h.ask()
	return h.Handler.Handle(ctx, line)
}

func (h statusAsker) WithAttrs(all []slog.Attr) slog.Handler {
	return statusAsker{h.Handler.WithAttrs(all), h.ask}
}

type statusConnection struct {
	nativeclient.Connection
	ask func()
}

func (c statusConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.ask()
	return c.Connection.Send(subject, header, body, id)
}

func TestTheLogAndTheConnectionMayAskForTheStatus(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		var session atomic.Pointer[nativeclient.Session]
		started := make(chan struct{})
		ask := func() {
			<-started
			session.Load().Status()
		}
		r.config.Log = slog.New(statusAsker{slog.NewJSONHandler(r.logs, nil), ask})
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			c, err := r.svc.dial(ctx, rights, events)
			return statusConnection{c, ask}, err
		}
		presence := r.config.Presence
		r.config.Presence = func() native.Presence {
			p := presence()
			p.Title = "a title\x00 that is repaired"
			return p
		}
		s, err := nativeclient.Start(r.config)
		if err != nil {
			t.Fatal(err)
		}
		session.Store(s)
		close(started)
		after(time.Second)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("the lease is %+v, want it held", l)
		}
		if lines := r.logs.lines("WARN"); len(lines) != 1 {
			t.Errorf("the warnings are %q, want one for the title", lines)
		}
		s.Close()
	})
}

func TestStatusSinceIsTheTimeOfTheCallThatWaits(t *testing.T) {
	t.Parallel()
	for _, pages := range []int{1, 2, 30} {
		t.Run(fmt.Sprintf("read %d has no answer", pages), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.pageLooksAt = 1
				r.host.answers = nil
				for n := range pages {
					r.svc.storeCopy(reviewer, body(fmt.Sprint(n)), "envoy.roles.v1.send.session."+otherSession+".c1", false)
					r.svc.mail[reviewer][n].hidden = true
				}
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbCatchup && n >= pages {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.config.Rights = rights("narrow")
				r.start(t)
				after(4 * time.Second)
				read := r.svc.nth(native.RoleCallVerbCatchup, reviewer, pages)
				s := statusOf(t, r, reviewer)
				if s.Reason != nativeclient.ReasonNoAnswer || !s.Since.Equal(read.At) {
					t.Errorf("read %d went out at %s and has no answer, and the status says %s since %s", pages, read.At.Format("05.000"), s.Reason, s.Since.Format("05.000"))
				}
			})
		})
	}
}

func TestAReleaseWithoutAConnectionIsNotSilent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(20 * time.Second)
		lost := time.Now()
		r.svc.lose(errors.New("the server is not there"))
		after(time.Second)
		r.Release(reviewer)
		after(3 * time.Minute)
		if s := statusOf(t, r, reviewer); s.Reason != nativeclient.ReasonNoAnswer || !s.Since.Equal(lost) {
			t.Errorf("the role that waits for its release has the status %+v, want %s since %s", s, nativeclient.ReasonNoAnswer, lost)
		}
		if n := len(r.logs.lines("ERROR")); n != 1 {
			t.Errorf("%d errors were logged, want one: %q", n, r.logs.lines("ERROR"))
		}
	})
}

func TestAReleaseThatIsOwedWithoutRightsSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(10 * time.Second)
		r.SetRights(nativeclient.Rights{})
		after(time.Second)
		r.Release(reviewer)
		after(3 * time.Minute)
		if s := statusOf(t, r, reviewer); s.Reason != nativeclient.ReasonNoRights {
			t.Errorf("the role that waits for its release has the status %+v, want %s", s, nativeclient.ReasonNoRights)
		}
	})
}

func TestAWaitThatIsOverDoesNotCountForALaterHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbReceipt && n == 1 {
				return &treatment{answer: unavailable(q.Verb, 3*time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(time.Second)
		silent := true
		treat := func(q request, _ int) *treatment {
			switch {
			case silent && q.Verb == native.RoleCallVerbClaim:
				return &treatment{loseRequest: true}
			case q.Verb == native.RoleCallVerbReceipt:
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.svc.with(func() {
			delete(r.svc.leases, reviewer)
			r.svc.treat = treat
		})
		after(30 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)
		r.svc.with(func() { silent = false })
		for begun := time.Now(); !tenureMine(r.svc.leaseOf(reviewer)) && time.Since(begun) < time.Hour; {
			after(time.Second)
		}
		after(10 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
	})
}

func TestARoleThatMovesDoesNotStandStillForAPauseOfBefore(t *testing.T) {
	t.Parallel()
	for name, isAnswered := range map[string]bool{"the next look is answered": true, "the next look has no answer": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				begun := time.Now()
				r.svc.treat = func(q request, _ int) *treatment {
					switch at := time.Since(begun); {
					case at < 2*time.Second:
					case q.Verb == native.RoleCallVerbClaim && at < 240*time.Second, q.Verb == native.RoleCallVerbRead && at < 250*time.Second:
						return &treatment{answer: unavailable(q.Verb, 5*time.Second)}
					case q.Verb == native.RoleCallVerbRead && !isAnswered:
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				after(3 * time.Second)
				tenureClaim(t, r, reviewer, false)
				want := []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordHeld, nativeclient.WordMoves}
				after(255 * time.Second)
				wantHeard(t, r, reviewer, want...)
				r.svc.store(reviewer, "one")
				after(time.Minute)
				wantTexts(t, r, reviewer, "one")
				wantHeard(t, r, reviewer, want...)
				after(80 * time.Second)
				if isAnswered {
					wantHeard(t, r, reviewer, want...)
					return
				}
				wantHeard(t, r, reviewer, append(want, nativeclient.WordStill)...)
				statusAt(t, "the time since when nothing moves", wordsOf(r, reviewer)[4].Since, begun.Add(270*time.Second))
			})
		})
	}
}

func TestStatusOfARoleThatTheHostGivesUpBesideALook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		tenureClaim(t, r, reviewer, true)
		after(lag)
		r.Release(reviewer)
		after(time.Second)
		if s := statusOf(t, r, reviewer); s.Held || s.Reason != nativeclient.ReasonNotHeld {
			t.Errorf("a second after the host gave the role up its status is %+v, want one that is not held", s)
		}
	})
}
