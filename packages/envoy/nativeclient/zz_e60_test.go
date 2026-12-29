package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func e60Calls(r *rig, from time.Time, role nativeclient.Role) (s string) {
	r.svc.with(func() {
		for _, q := range r.svc.requests {
			if q.Role == role && !q.At.Before(from) && len(s) < 420 {
				s += fmt.Sprintf("%s", q.Verb)
				if q.Epoch != 0 {
					s += fmt.Sprintf("/%d", q.Epoch)
				}
				s += fmt.Sprintf("@%s ", q.At.Sub(from).Round(10*time.Millisecond))
			}
		}
	})
	return s
}

func TestE60ZZ1AnUnavailableClaimSettlesNothing(t *testing.T) {
	for _, ends := range []time.Duration{0, 500 * time.Millisecond, 5 * time.Second} {
		for _, owed := range []bool{true, false} {
			for _, back := range []bool{false, true} {
				for _, wait := range []time.Duration{20 * time.Second, time.Minute} {
					t.Run(fmt.Sprintf("end %s, owed %t, hands back %t, wait %s", ends, owed, back, wait), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r := newRig(t, reviewer)
							r.host.answers = nil
							r.svc.store(reviewer, "one")
							r.start(t)
							after(15 * time.Second)
							r.svc.with(func() {
								r.svc.treat = func(q request, n int) *treatment {
									if q.Verb == native.RoleCallVerbClaim && n == 2 {
										r.svc.grant(reviewer, mySession, myProcess).authority = q.Authority
										return &treatment{answer: unavailable(q.Verb, wait)}
									}
									return nil
								}
							})
							epoch := r.svc.leaseOf(reviewer).epoch
							r.svc.with(func() { delete(r.svc.leases, reviewer) })
							pushRaw(r, reviewer.Name, epoch)
							r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
							after(200 * time.Millisecond)
							gave := time.Now()
							if owed {
								r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
							}
							if back {
								r.HandBack(reviewer)
							} else {
								r.Release(reviewer)
							}
							if ends > 0 {
								after(ends)
								ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
								r.End(ctx)
								cancel()
							} else {
								after(8 * time.Minute)
							}
							l := r.svc.leaseOf(reviewer)
							looked := false
							for _, q := range r.svc.sent(native.RoleCallVerbRead, reviewer) {
								looked = looked || !q.At.Before(gave) && q.At.Sub(gave) <= 3*time.Second
							}
							if !looked {
								t.Errorf("LATE no read within 3s; calls %s", e60Calls(r, gave, reviewer))
							}
							if tenureMine(l) && !l.free && !l.handedBack {
								t.Errorf("KEPT the lease is %+v; calls %s", l, e60Calls(r, gave, reviewer))
							}
							if owed && r.svc.unread(reviewer) != 0 {
								t.Errorf("LEFT the handled message waits for the next one; calls %s", e60Calls(r, gave, reviewer))
							}
						})
					})
				}
			}
		}
	}
}

func TestE60ZZ2AClaimThatNobodyHeardWins(t *testing.T) {
	for _, ends := range []time.Duration{0, time.Second, 20 * time.Second} {
		for _, blind := range []int{0, 1, 2} {
			for _, lostReceipt := range []bool{false, true} {
				t.Run(fmt.Sprintf("end %s, %d reads lost, the receipt is lost %t", ends, blind, lostReceipt), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, reviewer)
						r.host.answers = nil
						r.svc.store(reviewer, "one")
						r.start(t)
						after(15 * time.Second)
						reads := 0
						r.svc.with(func() {
							r.svc.treat = func(q request, n int) *treatment {
								switch {
								case q.Verb == native.RoleCallVerbClaim && n >= 2:
									return &treatment{loseAnswer: true}
								case q.Verb == native.RoleCallVerbRead:
									if reads++; reads <= blind {
										return &treatment{loseAnswer: true}
									}
								case q.Verb == native.RoleCallVerbReceipt && n == 1 && lostReceipt:
									return &treatment{loseAnswer: true}
								}
								return nil
							}
							delete(r.svc.leases, reviewer)
						})
						r.svc.lose(nil)
						r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
						after(time.Second)
						gave := time.Now()
						r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
						r.Release(reviewer)
						if ends > 0 {
							after(ends)
							ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
							r.End(ctx)
							cancel()
						} else {
							after(8 * time.Minute)
						}
						l := r.svc.leaseOf(reviewer)
						if tenureMine(l) && !l.free {
							t.Errorf("KEPT the lease is %+v; calls %s", l, e60Calls(r, gave, reviewer))
						}
						if r.svc.unread(reviewer) != 0 {
							t.Errorf("LEFT the handled message waits; calls %s", e60Calls(r, gave, reviewer))
						}
					})
				})
			}
		}
	}
}

func TestE60ZZ3AGapWaitsForTheConnection(t *testing.T) {
	for _, down := range []time.Duration{20 * time.Second, 5 * time.Minute} {
		for _, narrows := range []bool{false, true} {
			t.Run(fmt.Sprintf("down %s, another session takes it %t", down, narrows), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
					r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Add(-time.Hour) })
					r.svc.store(reviewer, "one")
					r.start(t)
					after(time.Second)
					cut := time.Now()
					r.svc.lose(errors.New("the server is not there"))
					if narrows {
						r.svc.take(reviewer)
					}
					after(down)
					n := 0
					for _, g := range r.host.of(reviewer) {
						if g.At.After(cut) {
							n++
						}
					}
					if n != 0 {
						t.Errorf("GIVES %d items are given while the session is cut off", n)
					}
				})
			})
		}
	}
}

func TestE60ZZ4AnOpenCallHoldsNothingBack(t *testing.T) {
	for _, how := range []string{"read never answered", "read answered late"} {
		t.Run("rule 12, "+how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(15 * time.Second)
				r.SetRights(rights("other"))
				after(time.Second)
				changed := time.Now()
				r.svc.with(func() {
					r.svc.treat = func(q request, _ int) *treatment {
						if q.Verb == native.RoleCallVerbRead {
							if how == "read never answered" {
								return &treatment{loseRequest: true}
							}
							return &treatment{delay: 4 * time.Second}
						}
						return nil
					}
				})
				tenureClaim(t, r, reviewer, true)
				after(12 * time.Minute)
				soft := 0
				for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
					if q.At.After(changed) && q.claim.Mode == native.RoleClaimModeSoft {
						soft++
					}
				}
				if soft < 7 {
					t.Errorf("RULE12 %d soft claims go in the 12 minutes after new rights, want one at each of 8 heartbeats; calls %s", soft, e60Calls(r, changed, reviewer))
				}
			})
		})
	}
	for _, how := range []string{"no answer", "a named wait of 10 minutes"} {
		t.Run("the look after not_allowed, release: "+how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.start(t)
				after(15 * time.Second)
				r.svc.with(func() {
					r.svc.treat = func(q request, _ int) *treatment {
						switch {
						case q.Verb == native.RoleCallVerbRelease && how == "no answer":
							return &treatment{loseRequest: true}
						case q.Verb == native.RoleCallVerbRelease:
							return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
						}
						return nil
					}
				})
				at := time.Now()
				r.SetRights(rights("narrow"))
				after(3 * time.Second)
				if len(r.svc.sent(native.RoleCallVerbRead, planner)) == 0 {
					after(6 * time.Minute)
					t.Errorf("LOOK no read within 3s of not_allowed; calls %s", e60Calls(r, at, planner))
				}
			})
		})
	}
}

func TestE60ZZ5AnOpenCallAfterTheLossIsNotSilent(t *testing.T) {
	for _, lossAt := range []time.Duration{time.Second, 130 * time.Second} {
		for _, how := range []string{"lost", "not allowed", "released"} {
			t.Run(fmt.Sprintf("%s at %s", how, lossAt), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, planner)
					r.host.answers = nil
					r.svc.store(planner, "one")
					r.start(t)
					after(200 * time.Millisecond)
					began := r.host.nth(planner, 1).At
					after(time.Until(began.Add(lossAt)))
					switch how {
					case "lost":
						r.svc.take(planner)
						pushRaw(r, planner.Name, r.svc.leaseOf(planner).epoch-1)
					case "not allowed":
						r.SetRights(rights("narrow"))
					case "released":
						r.Release(planner)
					}
					after(time.Until(began.Add(10 * time.Minute)))
					still, moves := 0, 0
					for _, l := range logOf(t, r, planner) {
						if strings.Contains(l.Msg, "stands still") && strings.Contains(l.WaitsFor, "host") {
							still++
						}
						if strings.Contains(l.Msg, "moves again") {
							moves++
						}
					}
					if still != 1 || moves != 0 {
						t.Errorf("LINE %d lines name the host, and %d say that the role moves again, while its call is open for 10 minutes", still, moves)
					}
				})
			})
		}
	}
}

func TestE60ZZ6ARefusedHeartbeatIsNotSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb != native.HeartbeatVerb {
				return nil
			}
			raw, err := native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}})
			if err != nil {
				t.Fatal(err)
			}
			return &treatment{answer: raw}
		}
		r.start(t)
		after(10 * time.Minute)
		heard := r.host.heard(nativeclient.Role{})
		if len(heard) != 1 || heard[0] != nativeclient.WordHeartbeatRefused {
			t.Errorf("REFUSED the host hears %q, want once that the heartbeat is refused", heard)
		}
		if n := len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})); n < 6 {
			t.Errorf("REFUSED %d heartbeats go in ten minutes", n)
		}
	})
}
