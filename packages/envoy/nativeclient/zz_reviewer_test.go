// Red tests for the review of cybermonklabs/legion#15040 at d24055a4f13d075e18d6379fe9ee9858a478b737.
// Copy this file into packages/envoy/nativeclient as reviewer_test.go. Each test asserts what a rule asks.
// TestHi09 stands in a comment, since it needs a hook: in holder.go add "var StepHook func()", and call it, where it is set, in step right after h.takeAnswers(now).
// The two TestHi01 are no findings that stand alone: 01a passes, and 01b fails in some of its runs, for a message in the same instant as SetRights.
package nativeclient_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func hi(t *testing.T, f func(t *testing.T)) { synctest.Test(t, f) }

func hiKeeps(*given) *nativeclient.Answer { return nil }

func hiUnavailable(verb string, wait time.Duration) *treatment {
	return &treatment{answer: unavailable(verb, wait)}
}

// The rights change while a dial under the old ones is on its way.
func TestHi01aADialUnderOldRights(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Dial = func(ctx context.Context, rs nativeclient.Rights, e nativeclient.Events) (nativeclient.Connection, error) {
			time.Sleep(2 * time.Second)
			return r.svc.dial(ctx, rs, e)
		}
		r.start(t)
		after(time.Second)
		r.SetRights(rights("other"))
		changed := time.Now()
		after(10 * time.Second)
		for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
			if q.Authority == "full" && q.At.After(changed) {
				t.Errorf("a claim states the old rights %s after they changed", q.At.Sub(changed))
			}
		}
	})
}

// The host answers one of 16 open messages at the moment the rights have changed.
func TestHi01bAMessageReadUnderOldRights(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = hiKeeps
		for i := range 20 {
			r.svc.store(reviewer, fmt.Sprint("m", i+1))
		}
		r.start(t)
		after(time.Second)
		open := r.host.open(reviewer)
		r.SetRights(rights("other"))
		r.host.answer(open[0], nativeclient.Handled)
		synctest.Wait()
		if n := len(r.host.of(reviewer)); n != 16 {
			t.Errorf("the host got %d messages, the last one after SetRights had returned", n)
		}
	})
}

// A read for a claim by force says that another session has the role.
func TestHi02TheHolderIsKnownAndMailGoesOn(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = hiKeeps
		for i := range 20 {
			r.svc.store(reviewer, fmt.Sprint("m", i+1))
		}
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 2 {
				return hiUnavailable(q.Verb, time.Minute)
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.svc.take(reviewer)
		tenureClaim(t, r, reviewer, true)
		after(10 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != 2 {
			t.Fatalf("setup: %d claims", n)
		}
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		synctest.Wait()
		if n := len(r.host.of(reviewer)); n != 16 {
			t.Errorf("the host got %d messages, the last one 10 s after the library read that another session has the role", n)
		}
	})
}

// The answer to a claim from before the loss comes late, and names the old epoch.
func TestHi03ALateHeldOfADeadEpoch(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = hiKeeps
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbClaim && n == 2 {
					return &treatment{delay: 3 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: old})}
				}
				return nil
			}
		})
		open := r.host.open(reviewer)
		r.svc.lose(nil)
		r.svc.take(reviewer)
		r.host.answer(open[0], nativeclient.Handled)
		for len(r.svc.sent(native.RoleCallVerbClaim, reviewer)) < 2 {
			after(lag)
		}
		after(time.Second)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		after(20 * time.Second)
		claims, l := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)), r.svc.leaseOf(reviewer)
		t.Logf("claims %d, lease %+v (before %d), receipts %d, reads %d, heard %q", claims, l, old, len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)), len(r.svc.sent(native.RoleCallVerbRead, reviewer)), r.host.heard(reviewer))
		if claims != 2 {
			t.Errorf("the library claimed the role again by itself after superseded")
		}
		if h := r.host.heard(reviewer); len(h) < 2 || h[1] != nativeclient.WordLost {
			t.Errorf("the host heard %q, and never that the role was lost", h)
		}
	})
}

// A claim by force waits for the service's pause, the rights change, and the host lets the role go.
func TestHi04AForceClaimGoesOutAfterTheRelease(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint("rights change ", change), func(t *testing.T) {
			hi(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return hiUnavailable(q.Verb, time.Minute)
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				theirs := r.svc.take(reviewer)
				tenureClaim(t, r, reviewer, true)
				after(10 * time.Second)
				if change {
					r.SetRights(rights("other"))
					after(5 * time.Second)
				}
				r.Release(reviewer)
				after(5 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != 1 {
					t.Errorf("%d claims went out, the last one after the host let the role go", n)
				}
				if l := r.svc.leaseOf(reviewer); l.session != otherSession || l.epoch != theirs {
					t.Errorf("the other session lost the role: %+v, it had epoch %d", l, theirs)
				}
			})
		})
	}
}

// A claim arrives 598 seconds after it was sent.
func TestHi05AClaimArrivesAfterTheLastLook(t *testing.T) {
	for _, late := range []time.Duration{500 * time.Second, 598 * time.Second} {
		t.Run(late.String(), func(t *testing.T) {
			hi(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: late, loseAnswer: true}
					}
					return nil
				}
				r.start(t)
				after(40 * time.Second)
				tenureClaim(t, r, reviewer, false)
				after(10 * time.Second)
				r.Release(reviewer)
				after(time.Hour)
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("an hour later the session still holds a role that nobody wants: %+v", l)
				}
			})
		})
	}
}

// A long scan of hidden copies, with a push each minute.
func TestHi06PushesRestartALongScan(t *testing.T) {
	for _, pages := range []int{20, 100} {
		t.Run(fmt.Sprint(pages, " pages"), func(t *testing.T) {
			hi(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.config.Rights = rights("narrow")
				r.svc.pageLooksAt = 10
				for range pages * 10 {
					r.svc.store(reviewer, "hidden")
				}
				r.svc.with(func() {
					for _, m := range r.svc.mail[reviewer] {
						m.hidden = true
					}
				})
				r.svc.store(reviewer, "seen")
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbCatchup {
						return &treatment{delay: 1900 * time.Millisecond}
					}
					return nil
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go r.svc.pushEachMinute(ctx, reviewer)
				r.start(t)
				after(30 * time.Minute)
				from0 := 0
				for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
					if q.After == 0 {
						from0++
					}
				}
				if got := r.host.texts(reviewer); len(got) != 1 {
					t.Errorf("after 30 minutes the host has %q; %d reads, %d of them from the start; heard %q; status %+v", got, len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)), from0, r.host.heard(reviewer), r.Status()[0])
				}
				cancel()
			})
		})
	}
}

// The host answers the first giving of a message a second time, once the message has come again.
func TestHi07TheAnswerToAnEarlierGiving(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = hiKeeps
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		first := r.host.of(reviewer)[0]
		first.answer(nativeclient.NotNow)
		after(6 * time.Second)
		if n := len(r.host.of(reviewer)); n != 2 {
			t.Fatalf("setup: given %d times", n)
		}
		first.answer(nativeclient.Handled)
		after(time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); n != 0 {
			t.Errorf("a second answer to the first giving ended the second one: %d receipts", n)
		}
	})
}

func TestHi08AClaimAfterTheEndBegan(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		r.host.answers = hiKeeps
		r.svc.store(tester, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && q.Role == reviewer && n == 2 {
				return hiUnavailable(q.Verb, 4*time.Second)
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.svc.lose(nil)
		for len(r.svc.sent(native.RoleCallVerbClaim, reviewer)) < 2 {
			after(lag)
		}
		after(time.Second)
		began := time.Now()
		go r.End(context.Background())
		after(20 * time.Second)
		for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
			if q.At.After(began) {
				t.Errorf("a claim went out %s after the end began", q.At.Sub(began))
			}
		}
	})
}

/* Needs the hook that the top of this file names.
// The host answers after the loop took the answers and before it looks whether anything is open.
func TestHi09TheLastAnswerMeetsTheRelease(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = hiKeeps
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		open := r.host.open(reviewer)[0]
		done := false
		nativeclient.StepHook = func() {
			if !done {
				done = true
				r.host.answer(open, nativeclient.Handled)
			}
		}
		defer func() { nativeclient.StepHook = nil }()
		r.Release(reviewer)
		after(30 * time.Second)
		receipts, releases := r.svc.sent(native.RoleCallVerbReceipt, reviewer), r.svc.sent(native.RoleCallVerbRelease, reviewer)
		if len(receipts) == 0 || len(releases) != 1 || !receipts[0].At.Before(releases[0].At) {
			t.Errorf("%d receipts and %d releases: the handled message has no receipt before the release; unread %d", len(receipts), len(releases), r.svc.unread(reviewer))
		}
	})
}
*/

func TestHi11APauseThatOutlivesTheRights(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && n == 1 {
				return hiUnavailable(q.Verb, 10*time.Minute)
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		before := r.Status()[0]
		r.SetRights(rights("other"))
		after(time.Minute)
		s := r.Status()[0]
		if s.Reason != nativeclient.ReasonPause {
			t.Errorf("the read waits for the service's pause, and the status says %q with the next try %v (before the change %q)", s.Reason, s.NextTry, before.Reason)
		}
		after(5 * time.Minute)
		if h := r.host.heard(reviewer); len(h) < 2 || len(r.logs.lines("WARN")) == 0 {
			t.Errorf("after six minutes the host heard %q, and the log has %d warnings", h, len(r.logs.lines("WARN")))
		}
	})
}

func TestHi12AGapThatWasNotSaved(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		never := nativeclient.Never("no room")
		r.host.answers = func(g *given) *nativeclient.Answer {
			if g.Item.Copy == nil {
				return &never
			}
			return &nativeclient.Handled
		}
		r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Add(-time.Hour) })
		r.start(t)
		after(time.Minute)
		r.svc.lose(nil)
		after(10 * time.Minute)
		if n := len(r.host.of(reviewer)); n < 2 {
			t.Errorf("the gap came %d time, and the host never answered Handled", n)
		}
	})
}

func TestHi13ARefusedGoodbye(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.HeartbeatVerb && q.beat.End != "" {
				return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}}))}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.End(context.Background())
		if !strings.Contains(r.logs.String(), "refuse") && len(r.logs.lines("ERROR"))+len(r.logs.lines("WARN")) == 0 {
			t.Errorf("the service refused the goodbye, and nothing says so: %s", r.logs)
		}
	})
}

// The host claims by force twice, and the first claim's request is lost.
func TestHi16TwoClaimsByForce(t *testing.T) {
	for _, twice := range []bool{false, true} {
		t.Run(map[bool]string{false: "once", true: "twice"}[twice], func(t *testing.T) {
			hi(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				r.svc.take(reviewer)
				tenureClaim(t, r, reviewer, true)
				after(time.Second)
				if twice {
					tenureClaim(t, r, reviewer, true)
				}
				after(time.Minute)
				if l, h := r.svc.leaseOf(reviewer), r.host.heard(reviewer); !tenureMine(l) || len(h) == 0 || h[len(h)-1] != nativeclient.WordHeld {
					t.Errorf("the host asked by force, and a minute later the lease is %+v; the host heard %q; %d claims", l, h, len(r.svc.sent(native.RoleCallVerbClaim, reviewer)))
				}
			})
		})
	}
}

// Rule 11 with its 12 minutes. The connection breaks again and again before the regular heartbeat is due,
// and a claim of a role that the host has released arrives late.
func TestHi17TheLookAtAnUnwantedRoleOnNewConnections(t *testing.T) {
	for _, every := range []time.Duration{0, 80 * time.Second} {
		t.Run(fmt.Sprint("a break every ", every), func(t *testing.T) {
			hi(t, func(t *testing.T) {
				r := newRig(t)
				r.config.Times.ClaimLate = 12 * time.Minute
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: 5 * time.Minute, loseAnswer: true}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, false)
				after(10 * time.Second)
				r.Release(reviewer)
				for range 60 {
					if every == 0 {
						after(80 * time.Second)
						continue
					}
					after(every)
					r.svc.lose(nil)
				}
				after(time.Second)
				beats, reads := len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})), len(r.svc.sent(native.RoleCallVerbRead, reviewer))
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("80 minutes later the session still holds the role that nobody wants: %+v; %d heartbeats, %d looks", l, beats, reads)
				} else {
					t.Logf("free; %d heartbeats, %d looks", beats, reads)
				}
			})
		})
	}
}
