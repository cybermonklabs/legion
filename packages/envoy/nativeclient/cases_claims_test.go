package nativeclient_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const (
	tenureLast  = "01a2a80a-e8ad-7241-9081-1218b905fe00"
	tenureSlack = 300 * time.Millisecond // a claim can wait for the answer to a read
)

func tenureMine(l lease) bool {
	return l.session == mySession && l.process == myProcess && !l.free && !l.handedBack
}

func tenureKeeps(t *testing.T, r *rig, role nativeclient.Role, epoch uint64) {
	t.Helper()
	if l := r.svc.leaseOf(role); !tenureMine(l) || l.epoch != epoch {
		t.Errorf("the lease of %s is %+v, want this process with the epoch %d", role, l, epoch)
	}
}

func tenureOthers(t *testing.T, r *rig, role nativeclient.Role, epoch uint64) {
	t.Helper()
	if l := r.svc.leaseOf(role); l.session != otherSession || l.epoch != epoch {
		t.Errorf("the lease of %s is %+v, want the other session with the epoch %d", role, l, epoch)
	}
}

func tenureHeard(t *testing.T, r *rig, role nativeclient.Role, want ...nativeclient.WordKind) {
	t.Helper()
	if got := r.host.heard(role); !slices.Equal(got, want) {
		t.Errorf("the host heard %q of %s, want %q", got, role, want)
	}
}

func tenureWords(r *rig, role nativeclient.Role) (all []told) {
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	for _, w := range r.host.words {
		if w.Role == role {
			all = append(all, w)
		}
	}
	return all
}

func tenureLostTo(t *testing.T, r *rig, role nativeclient.Role, session string) {
	t.Helper()
	words := tenureWords(r, role)
	if len(words) == 0 {
		t.Errorf("the host heard nothing of %s", role)
		return
	}
	last, holder := words[len(words)-1], ""
	if last.Holder != nil {
		holder = last.Holder.Session
	}
	if last.Kind != nativeclient.WordLost || holder != session {
		t.Errorf("the last word on %s is %q with the holder %q, want %q with %q", role, last.Kind, holder, nativeclient.WordLost, session)
	}
}

func tenureGot(t *testing.T, r *rig, role nativeclient.Role, want ...string) {
	t.Helper()
	if got := r.host.texts(role); !slices.Equal(got, want) {
		t.Errorf("the host got %q of %s, want %q", got, role, want)
	}
}

func tenureCount(t *testing.T, r *rig, verb string, role nativeclient.Role, want int) {
	t.Helper()
	if got := r.svc.sent(verb, role); len(got) != want {
		t.Errorf("%d calls of %s went out for %s, want %d: %+v", len(got), verb, role, want, got)
	}
}

func tenureReleased(t *testing.T, r *rig, role nativeclient.Role, want ...uint64) {
	t.Helper()
	var got []uint64
	for _, q := range r.svc.sent(native.RoleCallVerbRelease, role) {
		got = append(got, q.Epoch)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the epochs %d of %s were released, want %d", got, role, want)
	}
}

func tenureClaim(t *testing.T, r *rig, role nativeclient.Role, byForce bool) {
	t.Helper()
	if err := r.Claim(role, byForce); err != nil {
		t.Fatal(err)
	}
}

func tenureHostAnswers(r *rig, answers func(*given) *nativeclient.Answer) {
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	r.host.answers = answers
}

func tenurePauses(t *testing.T, claims []request, lasted time.Duration, want ...time.Duration) {
	t.Helper()
	if len(claims) != len(want)+1 {
		t.Fatalf("%d claims went out, want %d", len(claims), len(want)+1)
	}
	for i, pause := range want {
		got := claims[i+1].At.Sub(claims[i].At) - lasted
		if got < pause || got > pause+pause/4+tenureSlack {
			t.Errorf("claim %d went %v after the answer before it, want %v and up to a quarter more", i+2, got, pause)
		}
	}
}

type tenureLink struct{ nativeclient.Connection }

type tenurePending struct{ *pending }

// An answer can be taken from the connection just before the connection or the call ends, and reach the
// role only after that.
func tenureLateDial(s *service) nativeclient.Dial {
	return func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := s.dial(ctx, rights, events)
		return tenureLink{c}, err
	}
}

func (l tenureLink) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	p, err := l.Connection.Send(subject, header, body, id)
	if err != nil {
		return nil, err
	}
	return tenurePending{p.(*pending)}, nil
}

func (p tenurePending) Answer(context.Context) ([]byte, error) {
	select {
	case raw := <-p.answer:
		return raw, nil
	case <-time.After(time.Minute):
		return nil, nativeclient.ErrNoAnswer
	}
}

func TestCase_K1(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, holder string
		answer       []byte
	}{
		{name: "the answer names the holder", holder: otherSession},
		{name: "the answer names no holder", answer: claimAnswer(native.RoleClaimAnswer{
			Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
		})},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer, tester, planner)
				taken := r.svc.take(tester)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && q.Role == tester && run.answer != nil {
						return &treatment{answer: run.answer}
					}
					return nil
				}
				for _, role := range []nativeclient.Role{reviewer, tester, planner} {
					r.svc.store(role, "one")
				}
				r.start(t)
				after(2 * time.Second)

				for _, role := range []nativeclient.Role{reviewer, planner} {
					tenureHeard(t, r, role, nativeclient.WordHeld)
					tenureGot(t, r, role, "one")
					if !tenureMine(r.svc.leaseOf(role)) {
						t.Errorf("%s is not held", role)
					}
				}
				tenureHeard(t, r, tester, nativeclient.WordLost)
				tenureLostTo(t, r, tester, run.holder)
				tenureGot(t, r, tester)
				tenureOthers(t, r, tester, taken)
				r.svc.with(func() {
					if first := r.svc.requests[0].Verb; first != native.HeartbeatVerb {
						t.Errorf("the first call is a %s, want the heartbeat", first)
					}
				})
			})
		})
	}
}

func TestCase_K2(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const freeAtClaim = 8
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "one")
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == freeAtClaim {
				r.svc.leases[reviewer].free = true
			}
			return nil
		}
		r.start(t)
		after(2 * time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordPending)

		after(6 * time.Minute)
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		tenurePauses(t, claims, 2*lag, 5*time.Second, 10*time.Second, 20*time.Second, 40*time.Second, time.Minute, time.Minute, time.Minute)
		for _, c := range claims {
			if c.claim.Mode != native.RoleClaimModeSoft {
				t.Errorf("a claim of a pending role is %s", c.claim.Mode)
			}
		}
		tenureHeard(t, r, reviewer, nativeclient.WordPending, nativeclient.WordHeld)
		l := r.svc.leaseOf(reviewer)
		if !tenureMine(l) {
			t.Fatalf("the role is not held: %+v", l)
		}
		reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(reads) == 0 || reads[0].After != 0 || reads[0].Epoch != l.epoch {
			t.Errorf("the mailbox is not read from the start under the epoch %d: %+v", l.epoch, reads)
		}
		tenureGot(t, r, reviewer, "one")
	})
}

func TestCase_K3(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(2 * time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		r.svc.store(reviewer, "one")
		after(5 * time.Minute)

		reads := r.svc.sent(native.RoleCallVerbRead, reviewer)
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		if len(reads) == 0 || len(claims) != 2 {
			t.Fatalf("%d reads of the holder and %d claims went out, want a read at each heartbeat and 2 claims", len(reads), len(claims))
		}
		if again := claims[1]; again.claim.Mode != native.RoleClaimModeSoft || again.At.Before(reads[0].At) || again.At.Sub(reads[0].At) > time.Second {
			t.Errorf("the claim after the loss is %+v, want a soft one on the answer to the read at %v", again, reads[0].At)
		}
		if !tenureMine(r.svc.leaseOf(reviewer)) {
			t.Error("the role is not held")
		}
		tenureHeard(t, r, reviewer, nativeclient.WordHeld)
		tenureGot(t, r, reviewer, "one")
	})
}

func TestCase_K4(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		hides  func(n int) bool
		epoch  bool
		holder string
	}{
		{name: "the read gave an epoch", hides: func(int) bool { return false }, epoch: true, holder: otherSession},
		{name: "the read gave none", hides: func(n int) bool { return n == 1 }, holder: otherSession},
		{name: "the read gave none, and the next one gives none", hides: func(int) bool { return true }},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				before := r.svc.take(reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &treatment{loseAnswer: true}
					case r.svc.leases[reviewer].session == mySession || !run.hides(n):
					case q.Verb == native.RoleCallVerbRead:
						return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNoLease})}
					case q.Verb == native.RoleCallVerbClaim && q.claim.Mode == native.RoleClaimModeSoft:
						return &treatment{answer: claimAnswer(native.RoleClaimAnswer{
							Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
						})}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, true)
				after(time.Second)
				if !tenureMine(r.svc.leaseOf(reviewer)) {
					t.Fatal("the claim by force did not get the role")
				}
				taken := r.svc.take(reviewer)
				after(5 * time.Minute)

				claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
				reads := r.svc.sent(native.RoleCallVerbRead, reviewer)
				first := claims[0]
				if first.claim.Mode != native.RoleClaimModeHard {
					t.Errorf("the claim is %s", first.claim.Mode)
				}
				if run.epoch {
					if first.claim.IfEpoch == nil || *first.claim.IfEpoch != before {
						t.Errorf("the claim is %s, want one that names the epoch %d", first.Body, before)
					}
					if len(claims) != 2 || claims[1].Body != first.Body {
						t.Errorf("%d claims went out, want the same request twice: %+v", len(claims), claims)
					}
				} else {
					if first.claim.IfEpoch != nil {
						t.Errorf("the claim names the epoch %d, which no read gave", *first.claim.IfEpoch)
					}
					if len(reads) < 2 || len(claims) > 1 && !claims[1].At.After(reads[1].At) {
						t.Errorf("the holder is not read again before the next claim: reads %+v, claims %+v", reads, claims)
					}
				}
				tenureOthers(t, r, reviewer, taken)
				tenureHeard(t, r, reviewer, nativeclient.WordLost)
				tenureLostTo(t, r, reviewer, run.holder)
			})
		})
	}
}

func TestCase_K5(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRelease {
				return &treatment{delay: 3 * time.Second}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.Release(reviewer)
		after(time.Second)
		tenureReleased(t, r, reviewer, old)
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)

		after(5 * time.Second)
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		if len(claims) != 2 {
			t.Fatalf("%d claims went out, want one at the start and one after the release", len(claims))
		}
		if ended := r.svc.sent(native.RoleCallVerbRelease, reviewer)[0].At.Add(3*time.Second + 2*lag); claims[1].At.Before(ended) {
			t.Errorf("the claim went at %v, before the release was answered at %v", claims[1].At, ended)
		}
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= old {
			t.Errorf("the lease is %+v, want this process with an epoch above %d", l, old)
		}
		tenureReleased(t, r, reviewer, old)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
	})
}

func TestCase_K6(t *testing.T) {
	t.Parallel()
	for _, late := range []string{native.RoleCallVerbReceipt, native.RoleCallVerbCatchup} {
		t.Run("the answer to a "+late, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.config.Dial = tenureLateDial(r.svc)
				r.host.answers = nil
				var slow bool
				r.svc.treat = func(q request, _ int) *treatment {
					if slow && q.Verb == late {
						slow = false
						return &treatment{delay: 3 * time.Second}
					}
					return nil
				}
				r.svc.store(reviewer, "one")
				r.svc.store(reviewer, "two")
				r.start(t)
				after(time.Second)
				old := r.svc.leaseOf(reviewer).epoch
				open := r.host.open(reviewer)
				if len(open) != 2 {
					t.Fatalf("the host has %d messages, want 2", len(open))
				}

				r.svc.with(func() { slow = true })
				if late == native.RoleCallVerbCatchup {
					r.svc.push(reviewer)
					after(2 * lag)
				}
				r.svc.with(func() { delete(r.svc.leases, reviewer) })
				r.host.answer(open[0], nativeclient.Handled)
				synctest.Wait()
				r.host.answer(open[1], nativeclient.Handled)
				tenureHostAnswers(r, handles)
				after(2 * time.Second)
				var held bool
				r.svc.with(func() { held = !slow })
				if !held {
					t.Fatalf("no %s was held up", late)
				}
				l := r.svc.leaseOf(reviewer)
				if !tenureMine(l) || l.epoch <= old {
					t.Fatalf("the lease is %+v, want this process with an epoch above %d", l, old)
				}

				after(10 * time.Second)
				tenureKeeps(t, r, reviewer, l.epoch)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 0)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
				r.svc.store(reviewer, "three")
				after(time.Second)
				tenureGot(t, r, reviewer, "one", "two", "three")
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are still unread", n)
				}
			})
		})
	}
}

func TestCase_K7(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.HandBack(reviewer)
		after(time.Second)
		if l := r.svc.leaseOf(reviewer); !l.handedBack || l.epoch != old {
			t.Fatalf("the role is not handed back: %+v", l)
		}
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		l := r.svc.leaseOf(reviewer)
		if !tenureMine(l) || l.epoch <= old {
			t.Fatalf("the lease is %+v, want this process with an epoch above %d", l, old)
		}
		if s := r.Status(); len(s) != 1 || !s[0].Held || s[0].Epoch != l.epoch {
			t.Errorf("the session says %+v, want that it holds the epoch %d", s, l.epoch)
		}
		r.svc.store(reviewer, "one")
		after(time.Second)
		tenureGot(t, r, reviewer, "one")
		if got := r.svc.sent(native.RoleCallVerbReceipt, reviewer); len(got) != 1 || got[0].Epoch != l.epoch {
			t.Errorf("the receipts are %+v, want one with the epoch %d", got, l.epoch)
		}
		tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
	})
}

func TestCase_K8(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		later bool
	}{
		{name: "a role of the start"},
		{name: "a role that the host asks for later", later: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				if !run.later {
					r.config.Roles = []nativeclient.Role{reviewer, tester}
				}
				r.config.PreviousSession = tenureLast
				old := map[nativeclient.Role]uint64{}
				r.svc.with(func() {
					for _, role := range []nativeclient.Role{reviewer, tester} {
						old[role] = r.svc.grant(role, tenureLast, myProcess).epoch
					}
				})
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && q.Role == tester && n == 1 {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				if run.later {
					after(time.Second)
					tenureClaim(t, r, reviewer, false)
					tenureClaim(t, r, tester, false)
				}
				after(time.Second)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld)
				after(10 * time.Second)
				for role, count := range map[nativeclient.Role]int{reviewer: 1, tester: 2} {
					tenureHeard(t, r, role, nativeclient.WordHeld)
					if l := r.svc.leaseOf(role); !tenureMine(l) || l.epoch <= old[role] {
						t.Errorf("the lease of %s is %+v, want this session with an epoch above %d", role, l, old[role])
					}
					claims := r.svc.sent(native.RoleCallVerbClaim, role)
					if len(claims) != count {
						t.Errorf("%d claims of %s went out, want %d", len(claims), role, count)
					}
					for _, c := range claims {
						if c.claim.PreviousSessionID != tenureLast || c.claim.ClientInstanceID != myProcess {
							t.Errorf("a claim of %s is %s, want one that names the last session and this process", role, c.Body)
						}
					}
				}

				before := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
				r.svc.with(func() { delete(r.svc.leases, reviewer) })
				after(2 * time.Minute)
				claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)[before:]
				if len(claims) != 1 || claims[0].claim.PreviousSessionID != "" || claims[0].claim.ClientInstanceID != myProcess {
					t.Errorf("the claims after the hold are %+v, want one that names no session", claims)
				}
			})
		})
	}
}

func TestCase_K9(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name        string
		mail, again bool
	}{
		{name: "with a message in the mailbox", mail: true},
		{name: "with none"},
		{name: "the host wants the role again", again: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: 10 * time.Minute}
					}
					return nil
				}
				began := time.Now()
				r.start(t)
				after(7 * time.Second)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld)
				first := r.svc.leaseOf(reviewer).epoch
				r.Release(reviewer)
				after(time.Second)
				if !r.svc.leaseOf(reviewer).free {
					t.Fatal("the role is not released")
				}
				if run.mail {
					r.svc.store(reviewer, "one")
					r.svc.pushEachMinute(t.Context(), reviewer)
				}
				after(time.Until(began.Add(10*time.Minute + time.Second)))
				late := r.svc.leaseOf(reviewer)
				if !tenureMine(late) || late.epoch <= first {
					t.Fatalf("the late claim did not make this process the holder: %+v", late)
				}

				if run.again {
					heartbeat := began.Add(7 * 90 * time.Second)
					after(time.Until(heartbeat))
					if reads := r.svc.sent(native.RoleCallVerbRead, reviewer); len(reads) == 0 || !reads[len(reads)-1].At.Equal(heartbeat) {
						t.Fatalf("the holder is not read at the heartbeat of %v: %+v", heartbeat, reads)
					}
					tenureClaim(t, r, reviewer, false)
					after(2 * time.Minute)
					tenureReleased(t, r, reviewer, first)
					tenureKeeps(t, r, reviewer, late.epoch)
					tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
					return
				}
				after(2 * time.Minute)
				tenureReleased(t, r, reviewer, first, late.epoch)
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("another session cannot get the role: %+v", l)
				}
				taken := r.svc.take(reviewer)
				after(5 * time.Minute)
				tenureOthers(t, r, reviewer, taken)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld)
				tenureGot(t, r, reviewer)
			})
		})
	}
}

func TestCase_K10(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		losing := true
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if losing && q.Verb == native.RoleCallVerbCatchup {
				delete(r.svc.leases, reviewer)
			}
			return nil
		}
		r.start(t)
		after(260 * time.Second)
		ladder := []time.Duration{0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute}
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		for len(claims) > len(ladder)+1 {
			ladder = append(ladder, time.Minute)
		}
		tenurePauses(t, claims, 4*lag, ladder...)

		r.svc.with(func() { losing = false })
		after(80 * time.Second)
		if !tenureMine(r.svc.leaseOf(reviewer)) {
			t.Fatal("the role is not held")
		}
		claims = r.svc.sent(native.RoleCallVerbClaim, reviewer)
		quiet := len(claims)
		after(time.Until(claims[quiet-1].At.Add(61 * time.Second)))
		reads := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
		r.svc.with(func() { losing = true })
		r.svc.push(reviewer)
		after(10 * time.Second)
		lost := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[reads]
		claims = r.svc.sent(native.RoleCallVerbClaim, reviewer)[quiet:]
		if len(claims) == 0 {
			t.Fatal("no claim followed the loss after a quiet minute")
		}
		tenurePauses(t, append([]request{lost}, claims[0]), 2*lag, 0)
		tenurePauses(t, claims, 4*lag, 5*time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

// A claim of its own accord that goes after a no_lease is the first of the row, whatever made it due.
func TestCase_K10_APendingRoleLosesItsLeases(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		losing := true
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
		r.svc.treat = func(q request, _ int) *treatment {
			if losing && (q.Verb == native.RoleCallVerbCatchup || q.Verb == native.RoleCallVerbRead) {
				delete(r.svc.leases, reviewer)
			}
			return nil
		}
		loses := func(from time.Time) {
			t.Helper()
			later := func(verb string, from time.Time) []request {
				return slices.DeleteFunc(r.svc.sent(verb, reviewer), func(q request) bool { return q.At.Before(from) })
			}
			reads := later(native.RoleCallVerbRead, from)
			if len(reads) == 0 {
				t.Fatal("no heartbeat asked for the holder")
			}
			claims := later(native.RoleCallVerbClaim, reads[0].At)
			if len(claims) < 3 {
				t.Fatalf("%d claims followed the loss, want 3 or more", len(claims))
			}
			tenurePauses(t, claims[:3], 4*lag, 5*time.Second, 10*time.Second)
		}
		r.start(t)
		began := time.Now()
		after(89 * time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordPending)
		after(3 * time.Minute)
		loses(began)

		r.svc.with(func() { losing = false })
		after(10 * time.Minute)
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
		after(91 * time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordPending, nativeclient.WordHeld, nativeclient.WordPending)
		r.svc.with(func() { losing = true })
		began = time.Now()
		after(4 * time.Minute)
		loses(began)
	})
}

func TestCase_K10_TheConnectionBreaksBetweenTheClaims(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup {
				delete(r.svc.leases, reviewer)
			}
			return nil
		}
		r.start(t)
		after(20 * time.Second)
		before := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		if before != 4 {
			t.Fatalf("%d claims went out in 20 seconds, want 4", before)
		}
		r.svc.lose(nil)
		after(time.Minute)
		tenurePauses(t, r.svc.sent(native.RoleCallVerbClaim, reviewer)[before:], 4*lag, 40*time.Second)
	})
}

// A claim that is refused in this very process's name goes again in its turn too.
func TestAClaimRefusedInItsOwnNameHasAPause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		refuses := true
		r.svc.treat = func(q request, _ int) *treatment {
			if !refuses || q.Verb != native.RoleCallVerbClaim {
				return nil
			}
			return &treatment{answer: claimAnswer(native.RoleClaimAnswer{
				Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
				Holder: &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: myProcess, HolderState: native.HolderLive},
			})}
		}
		r.start(t)
		after(50 * time.Second)
		tenurePauses(t, r.svc.sent(native.RoleCallVerbClaim, reviewer), 2*lag, 0, 5*time.Second, 10*time.Second, 20*time.Second)
		r.svc.with(func() { refuses = false })
		after(time.Minute)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestCase_K14(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		goes func(r *rig)
	}{
		{"on a new connection", func(r *rig) { r.svc.lose(nil) }},
		{"under new rights", func(r *rig) { r.SetRights(rights("other")) }},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer, tester)
				r.start(t)
				after(time.Second)
				r.svc.take(reviewer)
				r.svc.store(reviewer, "one")
				after(2 * time.Minute)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				r.svc.with(func() { r.svc.leases[reviewer].free = true })

				before := len(r.svc.sent(native.RoleCallVerbClaim, tester))
				run.goes(r)
				after(20 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbClaim, tester)); n == before {
					t.Fatal("the role that is held was not claimed again")
				}
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				if s := r.Status()[0]; s.Held || s.Reason != nativeclient.ReasonNotHeld {
					t.Errorf("the session says %+v, want that it does not hold the role", s)
				}

				tenureClaim(t, r, reviewer, false)
				after(time.Second)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
				tenureGot(t, r, reviewer, "one")
			})
		})
	}
}

func TestCase_K14_AClaimFromBeforeTheLossIsLate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 1 {
				return &treatment{delay: 10 * time.Minute}
			}
			return nil
		}
		began := time.Now()
		r.start(t)
		after(7 * time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld)
		taken := r.svc.take(reviewer)
		after(2 * time.Minute)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		after(time.Until(began.Add(10*time.Minute + time.Second)))
		late := r.svc.leaseOf(reviewer)
		if !tenureMine(late) || late.epoch <= taken {
			t.Fatalf("the late claim did not make this process the holder: %+v", late)
		}

		after(2 * time.Minute)
		tenureReleased(t, r, reviewer, late.epoch)
		if l := r.svc.leaseOf(reviewer); !l.free {
			t.Errorf("another session cannot get the role: %+v", l)
		}
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)

		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
	})
}

// The word that the role is lost comes after a claim that is still open. It ends that claim too, whose late
// success would else leave the lease with a session that does not want it.
func TestCase_K14_AClaimIsOpenWhenTheRoleIsLost(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name     string
		byForce  bool
		disturb  func(request) *treatment
		released bool // the claim made this process the holder
	}{
		{"by force, before the holder is read", true, func(q request) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				return &treatment{loseRequest: true}
			}
			return nil
		}, false},
		{"by force, while it waits for a time that the service named", true, func(q request) *treatment {
			if q.Verb == native.RoleCallVerbClaim {
				return &treatment{answer: unavailable(native.RoleCallVerbClaim, 30*time.Second)}
			}
			return nil
		}, false},
		{"by force, while it has no answer", true, func(q request) *treatment {
			if q.Verb == native.RoleCallVerbClaim {
				return &treatment{loseAnswer: true}
			}
			return nil
		}, true},
		{"softly, while the holder is read", false, func(q request) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				return &treatment{loseRequest: true}
			}
			return nil
		}, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(time.Second)
				old := r.svc.leaseOf(reviewer).epoch
				r.svc.take(reviewer)
				r.svc.with(func() {
					r.svc.treat = func(q request, _ int) *treatment { return run.disturb(q) }
				})
				if run.byForce {
					tenureClaim(t, r, reviewer, true)
					after(3 * lag)
				}
				pushRaw(r, reviewer.Name, old)
				after(3 * lag)
				if !run.byForce {
					tenureClaim(t, r, reviewer, false)
				}
				after(4500 * time.Millisecond)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld)
				after(time.Second)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)

				claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
				late := r.svc.leaseOf(reviewer)
				if tenureMine(late) != run.released {
					t.Fatalf("the lease is %+v, want that it is this process's: %t", late, run.released)
				}
				r.svc.with(func() { r.svc.treat = nil })
				after(5 * time.Minute)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, claims)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				if run.released {
					tenureReleased(t, r, reviewer, late.epoch)
				} else {
					tenureReleased(t, r, reviewer)
				}

				tenureClaim(t, r, reviewer, true)
				after(time.Second)
				tenureHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
			})
		})
	}
}

// The read that a broken connection left open serves the claim by force that the host asked for since.
func TestAClaimByForceReadsTheHolderOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRead && n == 1 {
				return &treatment{loseAnswer: true}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		taken := r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, old)
		after(4 * lag)
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)

		r.svc.lose(errors.New("the server is not there"))
		after(time.Second)
		tenureClaim(t, r, reviewer, true)
		r.svc.with(func() { r.svc.refuse = nil })
		after(time.Minute)
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 2)
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		last := claims[len(claims)-1].claim
		if len(claims) != 2 || last.Mode != native.RoleClaimModeHard || last.IfEpoch == nil || *last.IfEpoch != taken {
			t.Errorf("the claims are %+v, want one more, by force from the epoch %d", claims, taken)
		}
		if !tenureMine(r.svc.leaseOf(reviewer)) {
			t.Error("the role is not held")
		}
	})
}

func TestCase_K11(t *testing.T) {
	t.Parallel()
	const old = "process-0"
	for _, run := range []struct {
		name     string
		holder   string
		treat    func(claim int) *treatment
		releases time.Duration
		heard    []nativeclient.WordKind
		claims   int
		granted  bool
	}{
		{
			name: "the claim has no answer yet", releases: time.Second, claims: 1, granted: true,
			treat: func(int) *treatment { return &treatment{delay: 3 * time.Second} },
		},
		{
			name: "the claim gets no answer", releases: time.Second, claims: 1, granted: true,
			treat: func(int) *treatment { return &treatment{loseAnswer: true} },
		},
		{
			name: "the claim waits", releases: 10 * time.Second, claims: 1,
			treat: func(int) *treatment { return &treatment{answer: unavailable(native.RoleCallVerbClaim, 30*time.Second)} },
		},
		{
			name: "the role is pending", holder: old, releases: 2 * time.Second, claims: 1,
			heard: []nativeclient.WordKind{nativeclient.WordPending},
		},
		{
			name: "the role is pending, and its next claim has no answer yet", holder: old, releases: 7 * time.Second, claims: 2, granted: true,
			heard: []nativeclient.WordKind{nativeclient.WordPending},
			treat: func(claim int) *treatment {
				if claim == 1 {
					return nil
				}
				return &treatment{delay: 3 * time.Second}
			},
		},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.store(reviewer, "one")
				if run.holder != "" {
					r.svc.with(func() { r.svc.grant(reviewer, mySession, run.holder) })
				}
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && run.treat != nil {
						return run.treat(n)
					}
					return nil
				}
				r.start(t)
				after(run.releases)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, run.claims)
				tenureHeard(t, r, reviewer, run.heard...)
				if run.holder != "" {
					r.svc.with(func() { r.svc.leases[reviewer].free = true })
				}
				r.Release(reviewer)
				after(5 * time.Minute)

				l := r.svc.leaseOf(reviewer)
				if tenureMine(l) {
					t.Errorf("the session holds a role that nobody wants: %+v", l)
				}
				if run.granted {
					tenureReleased(t, r, reviewer, l.epoch)
				} else {
					tenureReleased(t, r, reviewer)
				}
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, run.claims)
				tenureHeard(t, r, reviewer, run.heard...)
				tenureGot(t, r, reviewer)
			})
		})
	}
}

func TestCase_K12(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		open := r.host.open(reviewer)
		if len(open) != 1 {
			t.Fatalf("the host has %d messages, want 1", len(open))
		}
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		r.Release(reviewer)
		after(time.Second)
		r.host.answer(open[0], nativeclient.Handled)
		after(5 * time.Minute)

		if len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)) == 0 {
			t.Fatal("no receipt was answered claim_again")
		}
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
		if l := r.svc.leaseOf(reviewer); l != (lease{}) {
			t.Errorf("the role has a lease again: %+v", l)
		}
		tenureHeard(t, r, reviewer, nativeclient.WordHeld)
		if n := r.svc.unread(reviewer); n != 1 {
			t.Errorf("%d messages are unread, want the one that nobody confirmed", n)
		}
	})
}

func TestCase_K13(t *testing.T) {
	t.Parallel()
	const slow = 3 * time.Second
	for _, run := range []struct {
		name string
		asks func(t *testing.T, r *rig)
	}{
		{name: "a heartbeat asks for a role that is not held", asks: func(t *testing.T, r *rig) {
			r.svc.take(reviewer)
			r.start(t)
			after(90 * time.Second)
		}},
		{name: "a heartbeat asks for a role that is held", asks: func(t *testing.T, r *rig) {
			r.start(t)
			after(time.Minute)
			r.svc.take(reviewer)
			after(30 * time.Second)
		}},
		{name: "a call was answered superseded", asks: func(t *testing.T, r *rig) {
			r.host.answers = nil
			r.svc.store(reviewer, "one")
			r.start(t)
			after(time.Second)
			r.svc.take(reviewer)
			for _, g := range r.host.open(reviewer) {
				r.host.answer(g, nativeclient.Handled)
			}
			after(2 * lag)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb != native.RoleCallVerbRead || n != 1 {
						return nil
					}
					l := r.svc.leases[reviewer]
					return &treatment{delay: slow, answer: leaseAnswer(native.RoleLeaseRead{
						Result: native.LeaseResultLease, Holder: l.holder(), HolderEpoch: l.epoch,
					})}
				}
				run.asks(t, r)
				reads := r.svc.sent(native.RoleCallVerbRead, reviewer)
				if len(reads) != 1 {
					t.Fatalf("%d reads of the holder went out, want 1", len(reads))
				}
				taken := r.svc.leaseOf(reviewer).epoch
				before := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
				after(time.Second)
				tenureClaim(t, r, reviewer, true)
				after(5 * time.Minute)

				claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)[before:]
				if len(claims) != 1 || claims[0].claim.Mode != native.RoleClaimModeHard {
					t.Fatalf("the claims after the host's word are %+v, want one by force", claims)
				}
				if answered := reads[0].At.Add(slow + 2*lag); claims[0].At.Before(answered) {
					t.Errorf("the claim went at %v, before the read was answered at %v", claims[0].At, answered)
				}
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= taken {
					t.Errorf("the lease is %+v, want this process with an epoch above %d", l, taken)
				}
				if words := r.host.heard(reviewer); words[len(words)-1] != nativeclient.WordHeld {
					t.Errorf("the host heard %q, want %q at last", words, nativeclient.WordHeld)
				}
			})
		})
	}
}

// A call on who holds the role that was answered just before a heartbeat says all that the heartbeat's
// own read would.
func TestAHeartbeatDoesNotAskWhatWasJustAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		begun := time.Now()
		r.start(t)
		beat := begun.Add(nativeclient.DefaultTimes().Heartbeat)
		after(time.Until(beat.Add(-time.Second)))
		if err := r.Claim(reviewer, true); err != nil {
			t.Fatal(err)
		}
		after(time.Until(beat.Add(-lag)))
		before := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
		if before != 1 {
			t.Fatalf("%d reads went out for the host's word, want one", before)
		}
		after(time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n != before {
			t.Errorf("the heartbeat asked %d times more who holds the role", n-before)
		}
		after(nativeclient.DefaultTimes().Heartbeat)
		if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n != before+1 {
			t.Errorf("the next heartbeat asked %d times who holds the role, want once", n-before)
		}
		if err := r.Claim(reviewer, false); err != nil {
			t.Fatal(err)
		}
		after(time.Second)
		tenureHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}
