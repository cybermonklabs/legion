package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const e62Second, e62Third = "01a2a80a-e8ad-7241-9081-1218b905aaa0", "01a2a80a-e8ad-7241-9081-1218b905bbb0"

func e62Holder(session string) *native.RoleLeaseHolder {
	return &native.RoleLeaseHolder{Session: session, ClientInstanceID: "other", HolderState: native.HolderLive}
}

func e62Refusal(epoch uint64) []byte {
	return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, HolderEpoch: epoch, Holder: e62Holder(e62Second)})
}

func e62Judge(t *testing.T, r *rig, from time.Time, mine bool) {
	t.Helper()
	for _, w := range wordsOf(r, reviewer, nativeclient.WordLost) {
		if w.Holder != nil && w.Holder.Session == e62Second && !w.At.Before(from) {
			t.Errorf("OLDNAME the host hears lost with the session of the old refusal %s after the newer answer; words %q; calls %s", w.At.Sub(from), r.host.heard(reviewer), e60Calls(r, from, reviewer))
		}
	}
	l := r.svc.leaseOf(reviewer)
	heard := r.host.heard(reviewer)
	t.Logf("PLAYED %s: the host heard %q", strings.SplitN(t.Name(), "/", 2)[0], heard)
	if mine && (!tenureMine(l) || l.free || len(heard) == 0 || heard[len(heard)-1] != nativeclient.WordHeld) {
		t.Errorf("NOTHELD the lease is %+v and the host heard %q; calls %s", l, heard, e60Calls(r, from, reviewer))
	}
	at := map[time.Time]int{}
	r.svc.with(func() {
		for _, q := range r.svc.requests {
			if at[q.At]++; at[q.At] == 101 {
				t.Errorf("LOOP 100 calls at one moment, %s", q.At.Sub(from))
			}
		}
	})
}

func TestE62ZZ1TheRoleWasHeldAndGivenBack(t *testing.T) {
	for late := 5100 * time.Millisecond; late < 14*time.Second; late += 300 * time.Millisecond {
		for _, gives := range []time.Duration{0, 200 * time.Millisecond, time.Second} {
			for _, wants := range []time.Duration{50 * time.Millisecond, 150 * time.Millisecond, 2 * time.Second} {
				t.Run(fmt.Sprintf("late %s, gives %s, wants %s", late, gives, wants), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, reviewer)
						r.svc.treat = func(q request, n int) *treatment {
							if q.Verb == native.RoleCallVerbClaim && n == 1 {
								return &treatment{delay: late, answer: e62Refusal(2)}
							}
							return nil
						}
						r.start(t)
						for i := 0; i < 1500 && len(r.host.heard(reviewer)) == 0; i++ {
							after(10 * time.Millisecond)
						}
						if r.host.heard(reviewer)[0] != nativeclient.WordHeld {
							t.Skip("the refusal comes before the newer answer")
						}
						held := time.Now()
						after(gives)
						r.HandBack(reviewer)
						after(wants)
						r.Claim(reviewer, false)
						after(4 * time.Minute)
						e62Judge(t, r, held, true)
					})
				})
			}
		}
	}
}

func TestE62ZZ2AReadHasNamedAnother(t *testing.T) {
	for _, result := range []string{"third", "no_lease"} {
		for before := 5200 * time.Millisecond; before < 9*time.Second; before += 600 * time.Millisecond {
			for late := before + 150*time.Millisecond; late < before+9*time.Second; late += 400 * time.Millisecond {
				t.Run(fmt.Sprintf("%s, the claim goes %s before the heartbeat, late %s", result, before, late), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r, silent := newRig(t), true
						r.svc.with(func() {
							r.svc.treat = func(q request, n int) *treatment {
								if q.Verb != native.RoleCallVerbClaim || q.Role != reviewer {
									return nil
								}
								if n == 1 {
									return &treatment{delay: late, answer: e62Refusal(4)}
								}
								if silent {
									return &treatment{loseRequest: true}
								}
								return nil
							}
						})
						r.start(t)
						after(90*time.Second - before)
						r.Claim(reviewer, false)
						after(time.Second)
						if result == "third" {
							r.svc.with(func() { r.svc.grant(reviewer, e62Third, "third") })
						}
						reads := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
						var from time.Time
						for i := 0; i < 3000; i++ {
							if s := r.svc.sent(native.RoleCallVerbRead, reviewer); len(s) > reads || len(r.host.heard(reviewer)) > 0 {
								r.svc.with(func() { silent = false })
								after(110 * time.Millisecond)
								from = time.Now()
								break
							}
							after(10 * time.Millisecond)
						}
						if from.IsZero() || len(r.svc.sent(native.RoleCallVerbRead, reviewer)) == reads || slices.ContainsFunc(wordsOf(r, reviewer, nativeclient.WordLost), func(w told) bool { return w.Holder != nil && w.Holder.Session == e62Second }) {
							t.Skip("the refusal comes before the newer answer")
						}
						after(4 * time.Minute)
						e62Judge(t, r, from, result == "no_lease")
						e62Words(t, r, result)
					})
				})
			}
		}
	}
}

func TestE62ZZ3AnEndWithoutTime(t *testing.T) {
	for _, bound := range []time.Duration{-time.Second, 0, time.Nanosecond, time.Millisecond} {
		for _, state := range []string{"holds", "not allowed", "lost is due", "claims", "gone"} {
			t.Run(fmt.Sprintf("%s, bound %s", state, bound), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					switch state {
					case "claims":
						r.svc.treat = func(q request, n int) *treatment { return &treatment{loseAnswer: q.Verb == native.RoleCallVerbClaim} }
					}
					r.start(t)
					after(20 * time.Second)
					switch state {
					case "not allowed":
						r.SetRights(rights("narrow"))
						after(100 * time.Millisecond)
					case "lost is due":
						r.svc.with(func() {
							r.svc.treat = func(q request, n int) *treatment { return &treatment{loseAnswer: q.Verb == native.RoleCallVerbRead} }
							r.svc.grant(reviewer, e62Third, "third")
						})
						pushRaw(r, reviewer.Name, 1)
						r.svc.lose(nil)
						after(3 * time.Second)
						r.SetRights(rights("narrow"))
						after(50 * time.Millisecond)
					case "gone":
						r.svc.lose(nil)
					}
					from := time.Now()
					ctx, cancel := context.WithDeadline(context.Background(), from.Add(bound))
					defer cancel()
					r.End(ctx)
					if took := time.Since(from); took > 100*time.Millisecond {
						t.Errorf("SLOW the end takes %s", took)
					}
					n := len(r.svc.requests)
					after(5 * time.Minute)
					if m := len(r.svc.requests); m != n {
						t.Errorf("AFTER %d calls go out after the end", m-n)
					}
					e62Judge(t, r, from, false)
				})
			})
		}
	}
}

func TestE62ZZ4ALookAfterALossHasNamedAnother(t *testing.T) {
	for _, result := range []string{"third", "no_lease"} {
		for _, slow := range []time.Duration{0, time.Second, 4 * time.Second} {
			for late := 300 * time.Millisecond; late < 13*time.Second; late += 350 * time.Millisecond {
				t.Run(fmt.Sprintf("%s, the look takes %s, late %s", result, slow, late), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, reviewer)
						r.start(t)
						after(15 * time.Second)
						epoch := r.svc.leaseOf(reviewer).epoch
						silent, claims := true, len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
						r.svc.with(func() {
							r.svc.treat = func(q request, n int) *treatment {
								switch {
								case q.Verb == native.RoleCallVerbClaim && n == claims+1:
									return &treatment{delay: late, answer: e62Refusal(epoch + 1)}
								case q.Verb == native.RoleCallVerbClaim && silent:
									return &treatment{loseRequest: true}
								case q.Verb == native.RoleCallVerbCatchup && q.Epoch == epoch:
									return &treatment{answer: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleEndResultSuperseded})}
								case q.Verb == native.RoleCallVerbRead && slow > 0:
									return &treatment{delay: slow}
								}
								return nil
							}
						})
						r.Claim(reviewer, false)
						after(10 * time.Millisecond)
						if result == "third" {
							r.svc.with(func() {
								r.svc.grant(reviewer, e62Second, "other")
								if l := r.svc.grant(reviewer, e62Third, "third"); l.epoch != epoch+2 {
									t.Errorf("the third has the epoch %d", l.epoch)
								}
							})
						} else {
							r.svc.with(func() { delete(r.svc.leases, reviewer) })
						}
						pushRaw(r, reviewer.Name, epoch)
						r.svc.await(native.RoleCallVerbRead, reviewer, 1, time.Millisecond)
						after(slow + 110*time.Millisecond)
						r.svc.with(func() { silent = false })
						from := time.Now()
						after(4 * time.Minute)
						early := slices.ContainsFunc(wordsOf(r, reviewer, nativeclient.WordLost), func(w told) bool {
							return w.Holder != nil && w.Holder.Session == e62Second && w.At.Before(from)
						})
						e62Judge(t, r, from, result == "no_lease" && !early)
						e62Words(t, r, result)
					})
				})
			}
		}
	}
}

func e62Words(t *testing.T, r *rig, result string) {
	names := ""
	for _, w := range wordsOf(r, reviewer, nativeclient.WordLost) {
		switch {
		case w.Holder == nil:
			names += " nobody"
		case w.Holder.Session == e62Second:
			names += " s2"
		default:
			names += " s3"
		}
	}
	l := r.svc.leaseOf(reviewer)
	t.Logf("WORDS %s: lost names%s; heard %q; the lease is mine %t", result, names, r.host.heard(reviewer), tenureMine(l))
}

func TestE62ZZ5AnotherHasTheRoleAllTheTime(t *testing.T) {
	for _, held := range []bool{false, true} {
		for _, takes := range []time.Duration{4900 * time.Millisecond, 5200 * time.Millisecond, 6 * time.Second, 7 * time.Second, 9 * time.Second, 12 * time.Second} {
			for _, before := range []time.Duration{100 * time.Millisecond, 3 * time.Second, 5100 * time.Millisecond, 5500 * time.Millisecond, 7 * time.Second, 11 * time.Second, 30 * time.Second} {
				t.Run(fmt.Sprintf("held before %t, each claim takes %s, %s before the heartbeat", held, takes, before), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t)
						if held {
							r = newRig(t, reviewer)
						}
						r.start(t)
						after(90*time.Second - before)
						epoch := uint64(0)
						if held {
							epoch = r.svc.leaseOf(reviewer).epoch
						}
						claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
						r.svc.with(func() {
							r.svc.treat = func(q request, n int) *treatment {
								if q.Verb == native.RoleCallVerbClaim {
									return &treatment{delay: takes}
								}
								return nil
							}
							r.svc.grant(reviewer, e62Second, "other")
						})
						from := time.Now()
						r.Claim(reviewer, false)
						if held {
							after(time.Second)
							pushRaw(r, reviewer.Name, epoch)
						}
						after(10 * time.Minute)
						sent := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)) - claims
						lost := wordsOf(r, reviewer, nativeclient.WordLost)
						if len(lost) == 0 || lost[len(lost)-1].Holder == nil || lost[len(lost)-1].Holder.Session != e62Second {
							t.Errorf("NOTTOLD the host hears %q and not who has the role; %d claims; calls %s", r.host.heard(reviewer), sent, e60Calls(r, from, reviewer))
						}
						if sent > 3 {
							t.Errorf("LOOP %d claims go out for one word of the host; calls %s", sent, e60Calls(r, from, reviewer))
						}
						t.Logf("WORDS another all the time: %d claims, the host heard %q", sent, r.host.heard(reviewer))
					})
				})
			}
		}
	}
}
