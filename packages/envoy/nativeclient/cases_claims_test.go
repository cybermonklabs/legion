package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	tenureLast  = "01a2a80a-e8ad-7241-9081-1218b905fe00"
	tenureSlack = 300 * time.Millisecond
)

func tenureMine(l lease) bool {
	return l.session == mySession && l.process == myProcess && !l.free && !l.handedBack
}

func tenureOthers(t *testing.T, r *rig, role nativeclient.Role, epoch uint64) {
	t.Helper()
	if l := r.svc.leaseOf(role); l.session != otherSession || l.epoch != epoch {
		t.Errorf("the lease of %s is %+v, want the other session with the epoch %d", role, l, epoch)
	}
}

func tenureLostTo(t *testing.T, r *rig, role nativeclient.Role, session string) {
	t.Helper()
	words := wordsOf(r, role)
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

func tenureClaim(t testing.TB, r *rig, role nativeclient.Role, byForce bool) {
	t.Helper()
	if err := r.Claim(role, byForce); err != nil {
		t.Fatal(err)
	}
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

func tenureDrawn(t *testing.T, claims []request, lasted time.Duration, want ...time.Duration) {
	t.Helper()
	var shares []time.Duration
	for i, pause := range want {
		if pause > 0 {
			shares = append(shares, (claims[i+1].At.Sub(claims[i].At)-lasted-pause)*1000/pause)
		}
	}
	if least, most := slices.Min(shares), slices.Max(shares); least == most {
		t.Errorf("each of %d waits is longer by the same share, %d thousandths, so no part of it is random", len(shares), least)
	}
}

func tenureClaimsOn(t *testing.T, r *rig, role nativeclient.Role, n int, read request) {
	t.Helper()
	claims := r.svc.sent(native.RoleCallVerbClaim, role)
	if len(claims) != n {
		t.Errorf("%d claims of %s went out, want %d, the last one soft and on the answer to the read of the holder", len(claims), role, n)
		return
	}
	if last := claims[n-1]; last.claim.Mode != native.RoleClaimModeSoft {
		t.Errorf("the claim after the read of the holder is %s, want a soft one", last.claim.Mode)
	}
	pushWithin(t, "the claim after the read of the holder goes after", claims[n-1].At.Sub(read.At), 2*lag, 2*lag+tenureSlack)
}

func tenureLooks(t *testing.T, r *rig, verb string, role nativeclient.Role, from time.Time, lasts time.Duration) {
	t.Helper()
	sent := r.svc.sent(verb, role)
	var missing []time.Duration
	for beat := 90 * time.Second; beat < lasts; beat += 90 * time.Second {
		if !slices.ContainsFunc(sent, func(q request) bool { return q.At.Sub(from.Add(beat)).Abs() < time.Second }) {
			missing = append(missing, beat)
		}
	}
	if len(missing) > 0 {
		t.Errorf("no %s of %s went at the heartbeats %v after %v", verb, role, missing, from)
	}
}

type tenureLink struct{ nativeclient.Connection }

type tenurePending struct{ *pending }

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
					wantHeard(t, r, role, nativeclient.WordHeld)
					wantTexts(t, r, role, "one")
					if !tenureMine(r.svc.leaseOf(role)) {
						t.Errorf("%s is not held", role)
					}
				}
				wantHeard(t, r, tester, nativeclient.WordLost)
				tenureLostTo(t, r, tester, run.holder)
				wantTexts(t, r, tester)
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
		wantHeard(t, r, reviewer, nativeclient.WordPending)

		after(6 * time.Minute)
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		ladder := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute, time.Minute}
		tenurePauses(t, claims, 2*lag, ladder...)
		tenureDrawn(t, claims, 2*lag, ladder...)
		for _, c := range claims {
			if c.claim.Mode != native.RoleClaimModeSoft {
				t.Errorf("a claim of a pending role is %s", c.claim.Mode)
			}
		}
		wantHeard(t, r, reviewer, nativeclient.WordPending, nativeclient.WordHeld)
		l := r.svc.leaseOf(reviewer)
		if !tenureMine(l) {
			t.Fatalf("the role is not held: %+v", l)
		}
		reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(reads) == 0 || reads[0].After != 0 || reads[0].Epoch != l.epoch {
			t.Errorf("the mailbox is not read from the start under the epoch %d: %+v", l.epoch, reads)
		}
		wantTexts(t, r, reviewer, "one")
	})
}

func TestCase_K3(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		held time.Duration
	}{
		{"soon after the claim", 2 * time.Second},
		{"15 minutes after the claim", 15 * time.Minute},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(run.held)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				lost := time.Now()
				r.svc.with(func() { delete(r.svc.leases, reviewer) })
				r.svc.store(reviewer, "one")
				after(5 * time.Minute)

				reads := slices.DeleteFunc(r.svc.sent(native.RoleCallVerbRead, reviewer), func(q request) bool { return q.At.Before(lost) })
				if len(reads) == 0 {
					t.Fatal("no read of the holder went in the 5 minutes after the loss, want one at each heartbeat")
				}
				pushWithin(t, "the first read of the holder after the loss goes after", reads[0].At.Sub(lost), 0, 90*time.Second)
				tenureClaimsOn(t, r, reviewer, 2, reads[0])
				if !tenureMine(r.svc.leaseOf(reviewer)) {
					t.Error("the role is not held")
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				wantTexts(t, r, reviewer, "one")
			})
		})
	}
}

func TestCase_K4(t *testing.T) {
	t.Parallel()
	never, first, always := func(int) bool { return false }, func(n int) bool { return n == 1 }, func(int) bool { return true }
	stays := func(*rig) {}
	breaks := func(r *rig) { r.svc.lose(nil) }
	changes := func(r *rig) { r.SetRights(rights("other")) }
	for _, run := range []struct {
		name   string
		hides  func(n int) bool
		epoch  bool
		wins   bool
		holder string
		goes   func(r *rig)
	}{
		{name: "the read gave an epoch", hides: never, epoch: true, holder: otherSession, goes: stays},
		{name: "the read gave none", hides: first, holder: otherSession, goes: stays},
		{name: "the read gave none, and the next one gives none", hides: always, wins: true, goes: stays},
		{name: "the read gave none, and the connection breaks", hides: first, holder: otherSession, goes: breaks},
		{name: "the read gave none, the connection breaks, and the next one gives none", hides: always, wins: true, goes: breaks},
		{name: "the read gave none, and the rights change", hides: first, holder: otherSession, goes: changes},
		{name: "the read gave none, the rights change, and the next one gives none", hides: always, wins: true, goes: changes},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				before, isLost := r.svc.take(reviewer), false
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.claim.Mode == native.RoleClaimModeHard && !isLost:
						isLost = true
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
				run.goes(r)
				after(5 * time.Minute)

				claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
				reads := r.svc.sent(native.RoleCallVerbRead, reviewer)
				first := claims[slices.IndexFunc(claims, func(q request) bool { return q.claim.Mode == native.RoleClaimModeHard })]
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
					if len(reads) < 2 || claims[0].claim.Mode != native.RoleClaimModeSoft || len(claims) > 2 && (!claims[2].At.After(reads[1].At) || claims[2].claim.Mode != native.RoleClaimModeSoft) {
						t.Errorf("want a read and a soft claim before each claim by force: reads %+v, claims %+v", reads, claims)
					}
				}
				if run.wins {
					if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= taken {
						t.Errorf("the lease is %+v, want this process with an epoch above %d", l, taken)
					}
					wantHeard(t, r, reviewer, nativeclient.WordHeld)
					return
				}
				tenureOthers(t, r, reviewer, taken)
				wantHeard(t, r, reviewer, nativeclient.WordLost)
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
		if ended := r.svc.nth(native.RoleCallVerbRelease, reviewer, 1).At.Add(3*time.Second + 2*lag); claims[1].At.Before(ended) {
			t.Errorf("the claim went at %v, before the release was answered at %v", claims[1].At, ended)
		}
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= old {
			t.Errorf("the lease is %+v, want this process with an epoch above %d", l, old)
		}
		tenureReleased(t, r, reviewer, old)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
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
				hostAnswers(r, handles)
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
				wantHeld(t, r, reviewer, l.epoch)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 0)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
				r.svc.store(reviewer, "three")
				after(time.Second)
				wantTexts(t, r, reviewer, "one", "two", "three")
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
		wantTexts(t, r, reviewer, "one")
		if got := r.svc.sent(native.RoleCallVerbReceipt, reviewer); len(got) != 1 || got[0].Epoch != l.epoch {
			t.Errorf("the receipts are %+v, want one with the epoch %d", got, l.epoch)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
	})
}

func TestCase_K2_AnotherSessionHasHandedTheRoleBack(t *testing.T) {
	t.Parallel()
	const claim = native.RoleCallVerbClaim
	pending, held, lost := nativeclient.WordPending, nativeclient.WordHeld, nativeclient.WordLost
	for _, run := range []struct {
		name    string
		holds   bool
		changes time.Duration
		change  func(l *lease)
		wants   []nativeclient.WordKind
	}{
		{name: "nobody else asks for it", wants: []nativeclient.WordKind{pending, held}},
		{name: "the host has held it before", holds: true, wants: []nativeclient.WordKind{held, lost, pending, held}},
		{
			name: "that session claims it again", changes: 2 * time.Minute, change: func(l *lease) { l.handedBack = false },
			wants: []nativeclient.WordKind{pending, lost},
		},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.start(t)
				if run.holds {
					tenureClaim(t, r, reviewer, false)
					after(10 * time.Second)
				}
				r.svc.take(reviewer)
				var back time.Time
				r.svc.with(func() {
					l := r.svc.leases[reviewer]
					l.handedBack, l.backAt = true, time.Now()
					back = l.backAt
				})
				if !run.holds {
					after(time.Minute)
				}
				before := len(r.svc.sent(claim, reviewer))
				tenureClaim(t, r, reviewer, false)
				if run.change != nil {
					after(run.changes)
					r.svc.with(func() { run.change(r.svc.leases[reviewer]) })
				}
				after(15 * time.Minute)
				wantHeard(t, r, reviewer, run.wants...)
				for _, w := range wordsOf(r, reviewer, pending, lost) {
					if w.Holder == nil || w.Holder.Session != otherSession {
						t.Errorf("the host hears %q with the holder %+v, want the session that has handed the role back", w.Kind, w.Holder)
					}
				}
				wins := run.wants[len(run.wants)-1] == held
				if l := r.svc.leaseOf(reviewer); tenureMine(l) != wins {
					t.Fatalf("the lease is %+v, and this session holds it %t, want %t", l, tenureMine(l), wins)
				}
				if !wins {
					return
				}
				late := slices.DeleteFunc(r.svc.sent(claim, reviewer)[before:], func(q request) bool { return q.At.Add(lag).Before(back.Add(5 * time.Minute)) })
				if len(late) != 1 {
					t.Errorf("%d claims came once the role was free, want the first one to win", len(late))
				}
			})
		})
	}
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
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				after(10 * time.Second)
				for role, count := range map[nativeclient.Role]int{reviewer: 1, tester: 2} {
					wantHeard(t, r, role, nativeclient.WordHeld)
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

func TestCase_K8_TheLastSessionRunsInAnotherProcess(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.PreviousSession = tenureLast
		r.svc.with(func() { r.svc.grant(reviewer, tenureLast, "process-0") })
		r.start(t)
		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); l.session != tenureLast {
			t.Errorf("the lease is %+v, want the last session's, which still runs", l)
		}
		tenureLostTo(t, r, reviewer, tenureLast)
	})
}

func TestCase_K8_TheLastSessionHasHeardOfTwoGaps(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		last := newRig(t, reviewer)
		last.host.answers = nil
		last.start(t)
		after(20 * time.Second)
		var gaps []time.Time
		for range 2 {
			at := time.Now().Truncate(time.Millisecond)
			gaps = append(gaps, at)
			last.svc.with(func() { last.svc.gaps[reviewer] = at })
			last.svc.push(reviewer)
			after(2 * time.Second)
		}
		readingWantsGaps(t, last, reviewer, gaps...)

		r := newRig(t, reviewer)
		r.config.PreviousSession = tenureLast
		r.svc.gaps[reviewer] = gaps[1]
		old := r.svc.grant(reviewer, tenureLast, myProcess).epoch
		asked := 0
		r.host.answers = func(*given) *nativeclient.Answer {
			if asked++; asked < 3 {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		}
		r.start(t)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= old {
			t.Errorf("the lease is %+v, want the new session's with an epoch above %d", l, old)
		}
		last.Close()
		after(5 * time.Minute)
		readingWantsGaps(t, r, reviewer, gaps[1], gaps[1], gaps[1])
	})
}

func TestCase_K8_TheClaimIsRefusedInTheNameOfAnOlderSession(t *testing.T) {
	t.Parallel()
	const between = "01a2a80a-e8ad-7241-9081-1218b905fbbb"
	for _, refuses := range []bool{false, true} {
		t.Run(fmt.Sprintf("the service refuses each claim in that name %t", refuses), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.config.PreviousSession = between
				old := r.svc.grant(reviewer, tenureLast, myProcess).epoch
				r.svc.treat = func(q request, _ int) *treatment {
					if !refuses || q.Verb != native.RoleCallVerbClaim {
						return nil
					}
					return &treatment{answer: claimAnswer(native.RoleClaimAnswer{
						Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: r.svc.leases[reviewer].holder(),
					})}
				}
				r.svc.refuse = errors.New("no connection stands")
				r.start(t)
				after(2 * time.Second)
				r.svc.with(func() { r.svc.refuse = nil })
				r.svc.await(native.RoleCallVerbClaim, reviewer, 1, lag)
				after(4 * lag)
				tenureLostTo(t, r, reviewer, tenureLast)

				r.Close()
				r.config.PreviousSession = tenureLast
				r.start(t)
				after(10 * time.Minute)
				claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
				if len(claims) != 2 || claims[0].claim.PreviousSessionID != between || claims[1].claim.PreviousSessionID != tenureLast {
					t.Errorf("the claims are %+v, want one that names the session between and one that names the older one", claims)
				}
				if refuses {
					wantHeard(t, r, reviewer, nativeclient.WordLost, nativeclient.WordLost)
					tenureLostTo(t, r, reviewer, tenureLast)
					return
				}
				wantHeard(t, r, reviewer, nativeclient.WordLost, nativeclient.WordHeld)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= old {
					t.Errorf("the lease is %+v, want the newest session's with an epoch above %d", l, old)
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
						return &treatment{delay: 10 * time.Minute, loseAnswer: true}
					}
					return nil
				}
				began := time.Now()
				r.start(t)
				after(7 * time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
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
					reads := r.svc.sent(native.RoleCallVerbRead, reviewer)
					if len(reads) == 0 || !reads[len(reads)-1].At.Equal(heartbeat) {
						t.Fatalf("the holder is not read at the heartbeat of %v: %+v", heartbeat, reads)
					}
					tenureClaim(t, r, reviewer, false)
					after(2 * time.Minute)
					tenureReleased(t, r, reviewer, first)
					wantHeld(t, r, reviewer, late.epoch)
					wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
					tenureClaimsOn(t, r, reviewer, 3, reads[len(reads)-1])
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
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				wantTexts(t, r, reviewer)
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
		tenureDrawn(t, claims, 4*lag, ladder...)

		r.svc.with(func() { losing = false })
		after(80 * time.Second)
		if !tenureMine(r.svc.leaseOf(reviewer)) {
			t.Fatal("the role is not held")
		}
		claims = r.svc.sent(native.RoleCallVerbClaim, reviewer)
		quiet := len(claims)
		after(time.Until(claims[quiet-1].At.Add(61 * time.Second)))
		beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
		after(time.Until(beats[len(beats)-1].At.Add(2 * time.Minute)))
		reads := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
		r.svc.with(func() { losing = true })
		r.svc.push(reviewer)
		after(10 * time.Second)
		lost := r.svc.nth(native.RoleCallVerbCatchup, reviewer, reads+1)
		claims = r.svc.sent(native.RoleCallVerbClaim, reviewer)[quiet:]
		if len(claims) == 0 {
			t.Fatal("no claim followed the loss after a quiet minute")
		}
		tenurePauses(t, append([]request{lost}, claims[0]), 2*lag, 0)
		tenurePauses(t, claims, 4*lag, 5*time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
	})
}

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
		wantHeard(t, r, reviewer, nativeclient.WordPending)
		after(3 * time.Minute)
		loses(began)

		r.svc.with(func() { losing = false })
		after(10 * time.Minute)
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
		after(91 * time.Second)
		var ofTheHold []nativeclient.WordKind
		for _, w := range wordsOf(r, reviewer, nativeclient.WordPending, nativeclient.WordHeld, nativeclient.WordLost) {
			ofTheHold = append(ofTheHold, w.Kind)
		}
		if want := []nativeclient.WordKind{nativeclient.WordPending, nativeclient.WordHeld, nativeclient.WordPending}; !slices.Equal(ofTheHold, want) {
			t.Errorf("the host heard %q of who has the role, want %q", ofTheHold, want)
		}
		r.svc.with(func() { losing = true })
		began = time.Now()
		after(4 * time.Minute)
		loses(began)
	})
}

func TestCase_K9_TheFirstClaimIsTenMinutesLate(t *testing.T) {
	t.Parallel()
	releases := func(r *rig) { r.Release(reviewer) }
	for _, run := range []struct {
		name   string
		delay  time.Duration
		breaks bool
		role   nativeclient.Role
		ends   func(*rig)
		heard  []nativeclient.WordKind
	}{
		{"on one connection", 598 * time.Second, false, reviewer, releases, []nativeclient.WordKind{nativeclient.WordHeld}},
		{"on connections that break before the regular heartbeat", 5 * time.Minute, true, reviewer, releases, []nativeclient.WordKind{nativeclient.WordHeld}},
		{"on such connections, and the rights do not reach the role", 5 * time.Minute, true, planner, func(r *rig) { r.SetRights(rights("narrow")) },
			[]nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordNotAllowed}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: run.delay, loseAnswer: true}
					}
					return nil
				}
				r.start(t)
				after(40 * time.Second)
				tenureClaim(t, r, run.role, false)
				after(10 * time.Second)
				first := r.svc.leaseOf(run.role).epoch
				run.ends(r)
				for range 12 {
					after(80 * time.Second)
					if run.breaks {
						r.svc.lose(nil)
					}
				}
				l := r.svc.leaseOf(run.role)
				if l.epoch <= first || !l.free {
					t.Errorf("the lease is %+v, want the late one after %d, and free", l, first)
				}
				tenureReleased(t, r, run.role, first, l.epoch)
				wantHeard(t, r, run.role, run.heard...)
			})
		})
	}
}

func TestCase_K9_TheRoleWasHeldBefore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 2 {
				return &treatment{delay: 5 * time.Minute, loseAnswer: true}
			}
			return nil
		}
		r.start(t)
		after(20 * time.Minute)
		pushReconnect(r)
		after(30 * time.Second)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
		first := r.svc.leaseOf(reviewer).epoch
		r.Release(reviewer)
		after(10 * time.Minute)
		l := r.svc.leaseOf(reviewer)
		if l.epoch <= first || !l.free {
			t.Errorf("the lease is %+v, want the late one after %d, and free", l, first)
		}
		tenureReleased(t, r, reviewer, first, l.epoch)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestCase_K10_TheRightsChangeBeforeTheAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbCatchup:
				delete(r.svc.leases, reviewer)
			case q.Verb == native.RoleCallVerbClaim && n == 5:
				return &treatment{delay: 3 * time.Second}
			}
			return nil
		}
		r.start(t)
		for range 60 {
			if len(r.svc.sent(native.RoleCallVerbClaim, reviewer)) == 5 {
				break
			}
			after(time.Second)
		}
		r.SetRights(rights("other"))
		after(80 * time.Second)
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		if len(claims) < 7 {
			t.Fatalf("%d claims went out, want 7 or more", len(claims))
		}
		if gap := claims[5].At.Sub(claims[4].At); gap > 2*time.Second {
			t.Fatalf("the claim under the new rights went %v after the one before it, want it while that one is open", gap)
		}
		tenurePauses(t, claims[5:7], 4*lag, 40*time.Second)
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
		pushReconnect(r)
		after(80 * time.Second)
		tenurePauses(t, r.svc.sent(native.RoleCallVerbClaim, reviewer)[before-1:], 4*lag, 20*time.Second, 40*time.Second)
	})
}

func TestAClaimForALeaseThatIsDeadHasAPause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, old)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		late := true
		r.svc.with(func() {
			r.svc.leases[reviewer].free = true
			r.svc.treat = func(q request, _ int) *treatment {
				if !late || q.Verb != native.RoleCallVerbClaim {
					return nil
				}
				return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: old})}
			}
		})
		tenureClaim(t, r, reviewer, false)
		after(50 * time.Second)
		tenurePauses(t, r.svc.sent(native.RoleCallVerbClaim, reviewer)[1:], 2*lag, 0, 5*time.Second, 10*time.Second, 20*time.Second)
		r.svc.with(func() { late = false })
		after(time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
	})
}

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
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestCase_K10_EachClaimIsRefusedInTheOwnName(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host has heard held %t", held), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				refuses := !held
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
				want := []nativeclient.WordKind{nativeclient.WordStill, nativeclient.WordHeld, nativeclient.WordMoves}
				if held {
					want = []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves}
					after(10 * time.Second)
					epoch := r.svc.leaseOf(reviewer).epoch
					r.svc.with(func() {
						refuses = true
						delete(r.svc.leases, reviewer)
					})
					pushRaw(r, reviewer.Name, epoch)
				}
				begun := time.Now()
				after(10 * time.Minute)
				still := wordsOf(r, reviewer, nativeclient.WordStill, nativeclient.WordMoves)
				if len(still) != 1 || still[0].Kind != nativeclient.WordStill {
					t.Fatalf("in ten minutes of refusals the host heard %+v, want once that the role stands still", still)
				}
				pushWithin(t, "the role stands still since", still[0].Since.Sub(begun), 0, 4*lag)
				pushWithin(t, "the host hears it", still[0].At.Sub(begun), 2*time.Minute, 2*time.Minute+4*lag)
				lines := slices.DeleteFunc(logOf(t, r, reviewer), func(l logLine) bool { return l.WaitsFor == "" })
				if len(lines) != 1 || lines[0].Level != "WARN" || !strings.Contains(lines[0].WaitsFor, "claim") {
					t.Errorf("the log says %+v, want one warning that names a claim", lines)
				}
				r.svc.with(func() { refuses = false })
				after(2 * time.Minute)
				wantHeard(t, r, reviewer, want...)
			})
		})
	}
}

func TestCase_K14_TheOtherSessionChangesWhileTheClaimWaits(t *testing.T) {
	t.Parallel()
	gone := func(l *lease) { l.state = native.HolderGone }
	for _, run := range []struct {
		name           string
		before, during func(l *lease)
		wins           bool
	}{
		{name: "it goes", during: gone, wins: true},
		{name: "it hands the role back", during: func(l *lease) { l.handedBack, l.backAt = true, time.Now() }, wins: true},
		{name: "it was gone and is live again", before: gone, during: func(l *lease) { l.state = native.HolderLive }},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{answer: unavailable(q.Verb, 6*time.Minute)}
					}
					return nil
				}
				r.svc.take(reviewer)
				if run.before != nil {
					r.svc.with(func() { run.before(r.svc.leases[reviewer]) })
				}
				r.start(t)
				tenureClaim(t, r, reviewer, false)
				after(30 * time.Second)
				r.svc.with(func() { run.during(r.svc.leases[reviewer]) })
				after(15 * time.Minute)
				if l := r.svc.leaseOf(reviewer); tenureMine(l) != run.wins {
					t.Errorf("the lease is %+v, and this session holds it %t, want %t", l, tenureMine(l), run.wins)
				}
				want := nativeclient.WordHeld
				if !run.wins {
					want = nativeclient.WordLost
				}
				if words := wordsOf(r, reviewer, nativeclient.WordHeld, nativeclient.WordLost); len(words) != 1 || words[0].Kind != want {
					t.Errorf("the host heard %+v of who has the role, want once %q", words, want)
				}
			})
		})
	}
}

func TestCase_K10_APendingRoleIsRefusedInTheOwnNameThen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		refuses := false
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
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
		after(10 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordPending)

		answered := func() time.Time {
			asked := slices.Concat(r.svc.sent(native.RoleCallVerbClaim, reviewer), r.svc.sent(native.RoleCallVerbRead, reviewer))
			return slices.MaxFunc(asked, func(a, b request) int { return a.At.Compare(b.At) }).At.Add(2 * lag)
		}
		for !time.Now().After(answered()) {
			after(lag)
		}
		last := answered()
		r.svc.with(func() {
			refuses = true
			delete(r.svc.leases, reviewer)
		})
		after(10 * time.Minute)
		still := wordsOf(r, reviewer, nativeclient.WordStill, nativeclient.WordMoves)
		if len(still) != 1 || still[0].Kind != nativeclient.WordStill {
			t.Fatalf("in ten minutes of refusals the host heard %+v, want once that the role stands still", still)
		}
		pushWithin(t, "the role stands still since", still[0].Since.Sub(last), 0, 0)
		pushWithin(t, "the host hears it", still[0].At.Sub(last), 2*time.Minute, 2*time.Minute)
		r.svc.with(func() { refuses = false })
		after(2 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordPending, nativeclient.WordStill, nativeclient.WordHeld, nativeclient.WordMoves)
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
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				r.svc.with(func() { r.svc.leases[reviewer].free = true })

				after(20 * time.Minute)
				before := len(r.svc.sent(native.RoleCallVerbClaim, tester))
				run.goes(r)
				after(15 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbClaim, tester)); n == before {
					t.Fatal("the role that is held was not claimed again")
				}
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				if s := r.Status()[0]; s.Held || s.Reason != nativeclient.ReasonNotHeld {
					t.Errorf("the session says %+v, want that it does not hold the role", s)
				}

				tenureClaim(t, r, reviewer, false)
				after(time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
				wantTexts(t, r, reviewer, "one")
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
				return &treatment{delay: 10 * time.Minute, loseAnswer: true}
			}
			return nil
		}
		began := time.Now()
		r.start(t)
		after(7 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		taken := r.svc.take(reviewer)
		after(2 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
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
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)

		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
	})
}

func TestCase_K15(t *testing.T) {
	t.Parallel()
	const read, claim = native.RoleCallVerbRead, native.RoleCallVerbClaim
	other := leaseAnswer(native.RoleLeaseRead{
		Result: native.LeaseResultLease, Holder: (&lease{session: otherSession, process: "other"}).holder(), HolderEpoch: 1002,
	})
	for _, run := range []struct {
		name        string
		byForce     bool
		isFree      bool
		read, claim *treatment
	}{
		{"by force, with an epoch, the answer is late", true, false, &treatment{delay: 3 * time.Second}, &treatment{delay: 3 * time.Second}},
		{"by force, with an epoch, the answer is lost", true, false, &treatment{delay: 3 * time.Second}, &treatment{loseAnswer: true}},
		{"by force after no lease, the answer is late", true, true, &treatment{delay: 3 * time.Second}, &treatment{delay: 3 * time.Second}},
		{"by force after no lease, the answer is lost", true, true, &treatment{delay: 3 * time.Second}, &treatment{loseAnswer: true}},
		{"by force, with an epoch, the service names a wait", true, false, &treatment{delay: 3 * time.Second}, &treatment{answer: unavailable(claim, 30*time.Second)}},
		{"by force after no lease, the service names a wait", true, true, &treatment{delay: 3 * time.Second}, &treatment{answer: unavailable(claim, 30*time.Second)}},
		{"by force, before the holder is read", true, false, &treatment{loseRequest: true}, nil},
		{"softly, while nobody says who has the role", false, false, &treatment{loseRequest: true}, nil},
		{"softly, while another one is said to have it", false, false, &treatment{delay: 3 * time.Second, answer: other}, nil},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(time.Second)
				old, taken := r.svc.leaseOf(reviewer).epoch, r.svc.take(reviewer)
				reads, claims := len(r.svc.sent(read, reviewer)), len(r.svc.sent(claim, reviewer))
				r.svc.with(func() {
					r.svc.treat = func(q request, n int) *treatment {
						switch {
						case q.Verb == read && n == reads+1:
							return run.read
						case q.Verb == read && n == reads+2 && run.isFree:
							return &treatment{delay: run.read.delay - 3*lag}
						case q.Verb == claim && n == claims+1:
							return run.claim
						}
						return nil
					}
				})
				pushRaw(r, reviewer.Name, old)
				if run.byForce {
					tenureClaim(t, r, reviewer, true)
				}
				after(time.Second)
				r.svc.with(func() {
					if run.isFree {
						delete(r.svc.leases, reviewer)
					} else if !run.byForce {
						r.svc.leases[reviewer].free = true
					}
				})
				if !run.byForce {
					tenureClaim(t, r, reviewer, false)
				}
				after(2*time.Second + lag)
				isLate := run.isFree && run.claim.delay > 0
				if isLate {
					taken = r.svc.take(reviewer)
				}

				after(time.Minute)
				if isLate {
					tenureOthers(t, r, reviewer, taken)
					wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordLost)
					tenureLostTo(t, r, reviewer, otherSession)
				} else {
					if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= taken {
						t.Errorf("the lease is %+v, want this process with an epoch above %d", l, taken)
					}
					wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
				}
				tenureReleased(t, r, reviewer)
				if run.isFree {
					if sent := r.svc.sent(claim, reviewer)[claims:]; len(sent) == 0 || sent[0].claim.Mode != native.RoleClaimModeSoft {
						t.Errorf("the claims were %+v, want a soft one first", sent)
					}
				}
			})
		})
	}
}

func TestCase_K15_TheReadAfterABlindClaimIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbReceipt && n == 1:
				return &treatment{delay: 4 * time.Second}
			case q.Verb == native.RoleCallVerbClaim && n == 2:
				return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther})}
			case q.Verb == native.RoleCallVerbClaim && n == 3:
				return &treatment{loseAnswer: true}
			case q.Verb == native.RoleCallVerbRead && n == 2:
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		tenureClaim(t, r, reviewer, true)
		after(4 * time.Second)
		mine := r.svc.leaseOf(reviewer)
		if !tenureMine(mine) || mine.epoch <= old {
			t.Fatalf("the claim by force did not make this process the holder: %+v", mine)
		}
		after(5*time.Second + 3*lag)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 2)

		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); l != mine {
			t.Errorf("the lease is %+v, want %+v as before", l, mine)
		}
		tenureReleased(t, r, reviewer)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
		reads := r.svc.sent(native.RoleCallVerbRead, reviewer)
		tenureClaimsOn(t, r, reviewer, 4, reads[len(reads)-1])
	})
}

func TestCase_K15_AReceiptIsSupersededBesideTheClaimByForce(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("the claim names an epoch %t, its answer is lost %t", named, lost), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					r.svc.store(reviewer, "one")
					r.start(t)
					after(15 * time.Second)
					old := r.svc.leaseOf(reviewer).epoch
					claims, reads := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)), len(r.svc.sent(native.RoleCallVerbRead, reviewer))
					const answered = 3 * time.Second
					silent := true
					r.svc.with(func() {
						r.svc.treat = func(q request, n int) *treatment {
							switch {
							case q.Verb == native.RoleCallVerbReceipt && n == 1:
								return &treatment{delay: answered, answer: endAnswer(native.RoleEndResultSuperseded)}
							case q.Verb == native.RoleCallVerbClaim && silent:
								return &treatment{delay: 8 * time.Second, loseAnswer: lost}
							case q.Verb == native.RoleCallVerbRead && n > reads+1 && silent:
								return &treatment{loseRequest: true}
							}
							return nil
						}
					})
					if named {
						r.svc.take(reviewer)
					} else {
						r.svc.with(func() { delete(r.svc.leases, reviewer) })
					}
					r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
					begun := time.Now()
					tenureClaim(t, r, reviewer, true)
					after(15 * time.Second)
					sent := r.svc.sent(native.RoleCallVerbClaim, reviewer)[claims:]
					if len(sent) == 0 || (sent[0].claim.Mode == native.RoleClaimModeHard) != named || sent[0].At.Sub(begun) >= answered {
						t.Fatalf("the claims are %+v, want one before the receipt is answered, by force if the read names an epoch", sent)
					}
					r.svc.with(func() { silent = false })
					after(2 * time.Minute)
					if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= old {
						t.Errorf("the lease is %+v, want a new one of this session", l)
					}
					tenureReleased(t, r, reviewer)
					want := []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordHeld}
					if named {
						want = []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld}
					}
					wantHeard(t, r, reviewer, want...)
				})
			})
		}
	}
}

func TestCase_K3_AnOldLeaseIsBackOnceAReadHasFoundNone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		var old lease
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 2 {
				r.svc.leases[reviewer] = &old
			}
			return nil
		}
		r.start(t)
		after(20 * time.Second)
		old = r.svc.leaseOf(reviewer)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		r.svc.store(reviewer, "one")
		after(85 * time.Second)

		tenureReleased(t, r, reviewer, old.epoch)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		l := r.svc.leaseOf(reviewer)
		if l.epoch <= old.epoch {
			t.Fatalf("the lease is %+v, want one above %d", l, old.epoch)
		}
		wantHeld(t, r, reviewer, l.epoch)
		r.svc.store(reviewer, "two")
		r.svc.push(reviewer)
		after(time.Second)
		wantTexts(t, r, reviewer, "one", "two")
		if n := r.svc.unread(reviewer); n != 0 {
			t.Errorf("%d messages are not confirmed", n)
		}
		released := r.svc.last(native.RoleCallVerbRelease, reviewer).At
		for _, verb := range []string{native.RoleCallVerbCatchup, native.RoleCallVerbReceipt} {
			for _, q := range r.svc.sent(verb, reviewer) {
				if q.At.After(released) && q.Epoch != l.epoch {
					t.Errorf("a %s goes under %d, and the role is held under %d", verb, q.Epoch, l.epoch)
				}
			}
			if last := r.svc.last(verb, reviewer); last.Epoch != l.epoch {
				t.Errorf("the last %s goes under %d, want %d", verb, last.Epoch, l.epoch)
			}
		}
	})
}

func TestCase_K3_AnOldLookEndsNoNewHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(20 * time.Second)
		claims, looks := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)), len(r.svc.sent(native.RoleCallVerbRead, reviewer))
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbClaim && n == claims+1:
					return &treatment{delay: 1500 * time.Millisecond}
				case q.Verb == native.RoleCallVerbRead && n == looks+1:
					return &treatment{delay: 3 * time.Second, answer: r.svc.serve(q)}
				}
				return nil
			}
		})
		r.svc.take(reviewer)
		r.svc.lose(nil)
		after(time.Second)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		after(4 * time.Minute)
		if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n <= looks {
			t.Fatal("no look goes out beside the claim")
		}
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("the lease is %+v, want this session's", l)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestCase_K15_ASoftWishFollowsTheClaimByForce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbReceipt && n == 1:
				return &treatment{delay: 3 * time.Second}
			case q.Verb == native.RoleCallVerbClaim && n == 2:
				return &treatment{loseAnswer: true}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		tenureClaim(t, r, reviewer, true)
		after(time.Second)
		tenureClaim(t, r, reviewer, false)
		after(time.Minute)
		second := r.svc.nth(native.RoleCallVerbClaim, reviewer, 2)
		if second.claim.Mode != native.RoleClaimModeSoft {
			t.Fatalf("the second claim goes %s, want it softly after no_lease", second.claim.Mode)
		}
		for _, q := range r.svc.sent(native.RoleCallVerbRead, reviewer) {
			if since := q.At.Sub(second.At); since > 0 && since < 5*time.Second {
				t.Errorf("a read of the holder goes out %s after the claim, which has no answer yet", since)
			}
		}
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("the lease is %+v, want this process", l)
		}
	})
}

func TestARefusedClaimByForceIsOver(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		first nativeclient.WordKind
		begin func(r *rig)
	}{
		{"the role is pending", nativeclient.WordPending, func(r *rig) {}},
		{"its mail says that it has no lease", nativeclient.WordHeld, func(r *rig) {
			old := r.svc.leaseOf(reviewer).epoch
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			pushRaw(r, reviewer.Name, old)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				if run.first == nativeclient.WordPending {
					r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
				}
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbRead:
						return &treatment{delay: lag}
					case q.Verb == native.RoleCallVerbClaim && n > 1:
						return &treatment{answer: claimAnswer(native.RoleClaimAnswer{
							Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
							Holder: (&lease{session: otherSession, process: "other"}).holder(),
						})}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				wantHeard(t, r, reviewer, run.first)
				run.begin(r)
				tenureClaim(t, r, reviewer, true)
				after(8 * lag)
				wantHeard(t, r, reviewer, run.first, nativeclient.WordLost)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
				after(5 * time.Minute)
				wantHeard(t, r, reviewer, run.first, nativeclient.WordLost)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
			})
		})
	}
}

func TestCase_K15_TheClaimOfANewConnectionIsOpen(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		asks    bool
		disturb treatment
	}{
		{"nobody asked for it", false, treatment{delay: 5*time.Second + 2*lag}},
		{"the host asks, and the rights change", true, treatment{loseRequest: true}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 2 {
						return &run.disturb
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				one := r.host.nth(reviewer, 1)
				taken := r.svc.take(reviewer)
				r.svc.lose(nil)
				r.host.answer(one, nativeclient.Handled)
				r.svc.await(native.RoleCallVerbClaim, reviewer, 2, lag)
				after(3 * lag)
				r.svc.with(func() { r.svc.leases[reviewer].free = true })
				wantHeard(t, r, reviewer, nativeclient.WordHeld)

				if run.asks {
					tenureClaim(t, r, reviewer, false)
					r.SetRights(rights("other"))
					after(2 * time.Second)
					if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= taken {
						t.Errorf("the lease is %+v, want this process with an epoch above %d", l, taken)
					}
					tenureReleased(t, r, reviewer)
					return
				}
				after(5 * time.Minute)
				l := r.svc.leaseOf(reviewer)
				if l.session != mySession || l.epoch <= taken || !l.free {
					t.Errorf("the lease is %+v, want a free one that this session had after %d", l, taken)
				}
				tenureReleased(t, r, reviewer, l.epoch)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			})
		})
	}
}

func TestCase_K15_TheOwnClaimIsAnsweredAfterTheLoss(t *testing.T) {
	t.Parallel()
	for late := 5060 * time.Millisecond; late <= 5300*time.Millisecond; late += 20 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.host.answers = func(*given) *nativeclient.Answer { return nil }
			r.svc.store(reviewer, "one")
			r.start(t)
			after(15 * time.Second)
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbClaim && n == 2:
					return &treatment{delay: late}
				case q.Verb == native.RoleCallVerbRead && n == 1:
					return &treatment{loseRequest: true}
				}
				return nil
			}
			taken := r.svc.take(reviewer)
			r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
			r.svc.lose(nil)
			r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
			after(3 * lag)
			receiptFree(r, reviewer)
			after(5 * time.Second)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			after(5 * time.Minute)
			l := r.svc.leaseOf(reviewer)
			if !l.free || l.session != mySession || l.epoch <= taken {
				t.Errorf("the claim lands after %s: the lease is %+v, want a free one that this session had after %d", late, l, taken)
			}
			tenureReleased(t, r, reviewer, l.epoch)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			wantTexts(t, r, reviewer, "one")
		})
	}
}

func TestCase_K11_AReadOfTheOldEpochIsOpen(t *testing.T) {
	t.Parallel()
	for _, claims := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host claims again %t", claims), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				r.svc.take(reviewer)
				r.svc.with(func() {
					r.svc.leases[reviewer].free = true
					r.svc.treat = func(q request, _ int) *treatment {
						if q.Verb == native.RoleCallVerbCatchup {
							return &treatment{delay: lag / 4}
						}
						return nil
					}
				})
				r.svc.lose(nil)
				r.svc.await(native.RoleCallVerbClaim, reviewer, 2, lag/10)
				r.Release(reviewer)
				after(4 * lag)
				l := r.svc.leaseOf(reviewer)
				if !tenureMine(l) {
					t.Fatalf("the claim did not make this process the holder: %+v", l)
				}

				if claims {
					tenureClaim(t, r, reviewer, false)
					after(time.Minute)
					if now := r.svc.leaseOf(reviewer); now != l {
						t.Errorf("the lease is %+v, want %+v as before", now, l)
					}
					tenureReleased(t, r, reviewer)
					wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
					tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
				} else {
					after(time.Minute)
					tenureReleased(t, r, reviewer, l.epoch)
					tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
				}
			})
		})
	}
}

func TestCase_K11_TheHostStillHasAMessage(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		answers bool
	}{
		{"it answers", true},
		{"it does not answer", false},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				id := r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 2 {
						return &treatment{delay: 3 * time.Second}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				one, old := r.host.nth(reviewer, 1), r.svc.leaseOf(reviewer).epoch
				r.svc.take(reviewer)
				pushRaw(r, reviewer.Name, old)
				after(time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				r.svc.with(func() { r.svc.leases[reviewer].free = true })

				tenureClaim(t, r, reviewer, false)
				after(time.Second)
				r.Release(reviewer)
				after(2*time.Second + 2*lag)
				late, came := r.svc.leaseOf(reviewer), time.Now()
				if !tenureMine(late) {
					t.Fatalf("the late claim did not make this process the holder: %+v", late)
				}
				after(2 * time.Second)
				tenureReleased(t, r, reviewer)
				if run.answers {
					r.host.answer(one, nativeclient.Handled)
				}
				after(time.Minute)

				tenureReleased(t, r, reviewer, late.epoch)
				released, receipts := r.svc.nth(native.RoleCallVerbRelease, reviewer, 1).At, r.svc.sent(native.RoleCallVerbReceipt, reviewer)
				if !run.answers {
					pushWithin(t, "the release goes after", released.Sub(came), endBound-2*lag, endBound+lag)
				} else if len(receipts) != 1 || receipts[0].Copy != id || receipts[0].Epoch != late.epoch || !receipts[0].At.Before(released) {
					t.Errorf("the receipts are %+v, want one for %s with the epoch %d before the release", receipts, id, late.epoch)
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			})
		})
	}
}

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
				wantHeard(t, r, reviewer, run.heard...)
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
				wantHeard(t, r, reviewer, run.heard...)
				wantTexts(t, r, reviewer)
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
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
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
				if words := r.host.heard(reviewer); len(words) == 0 || words[len(words)-1] != nativeclient.WordHeld {
					t.Errorf("the host heard %q, want %q at last", words, nativeclient.WordHeld)
				}
			})
		})
	}
}

func TestCase_K13_ALateReadNamesTheNextHolder(t *testing.T) {
	t.Parallel()
	const third = "01a2a80a-e8ad-7241-9081-1218b905fdaf"
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbRead && n < 3:
				return &treatment{loseRequest: true}
			case q.Verb == native.RoleCallVerbRead:
				return &treatment{delay: 3 * time.Second}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		slow := r.svc.await(native.RoleCallVerbRead, reviewer, 3, lag)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		tenureClaim(t, r, reviewer, false)
		after(4 * lag)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)

		r.svc.with(func() { r.svc.grant(reviewer, third, "third") })
		after(time.Until(slow.At.Add(3*time.Second + 3*lag)))
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 3)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld, nativeclient.WordLost)
		tenureLostTo(t, r, reviewer, third)
		after(5 * time.Minute)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
	})
}

func TestCase_K13_AnEarlierTryIsRefusedWithoutAName(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		refused time.Duration
		claims  int
	}{
		"the held comes first":    {9 * time.Second, 3},
		"the refusal comes first": {7 * time.Second, 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				nameless := claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther})
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &treatment{delay: run.refused, answer: nameless}
					case q.Verb == native.RoleCallVerbClaim && n == 3:
						return &treatment{delay: 2 * time.Second, answer: r.svc.serve(q)}
					case q.Verb == native.RoleCallVerbClaim && n > 3:
						return &treatment{answer: nameless}
					case q.Verb == native.RoleCallVerbRead:
						return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: r.svc.leases[reviewer].epoch})}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				epoch := r.svc.leaseOf(reviewer).epoch
				tenureClaim(t, r, reviewer, false)
				asked := time.Now()
				r.svc.await(native.RoleCallVerbClaim, reviewer, 3, lag)
				r.svc.take(reviewer)
				refused := run.refused + 2*lag
				after(time.Until(asked.Add(refused)))
				if look := r.svc.nth(native.RoleCallVerbRead, reviewer, 1); !look.At.Equal(time.Now()) {
					t.Errorf("the look goes %s after the claim, want it with the refusal, after %s", look.At.Sub(asked), refused)
				}
				after(20 * time.Second)
				tenureLostTo(t, r, reviewer, "")
				if names := namesLost(r, reviewer); !slices.Equal(names, []string{""}) {
					t.Errorf("the host hears that the role is lost to %q, want once and without a name", names)
				}
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, run.claims)
				for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
					if q.Epoch == epoch && q.At.After(asked.Add(refused)) {
						t.Errorf("the mail is read under the old epoch %s after the claim", q.At.Sub(asked))
					}
				}
			})
		})
	}
}

func TestCase_K13_AnOlderReadSaysNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.take(reviewer)
		begun, isServed := time.Now(), false
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim:
				return &treatment{loseRequest: !isServed}
			case q.Verb == native.RoleCallVerbRead && n == 1:
				return &treatment{delay: 9 * time.Second}
			}
			return nil
		}
		at := func(d time.Duration) { after(time.Until(begun.Add(d))) }
		r.start(t)
		at(80 * time.Second)
		tenureClaim(t, r, reviewer, false)
		at(90 * time.Second)
		older := r.svc.nth(native.RoleCallVerbRead, reviewer, 1)
		r.svc.await(native.RoleCallVerbRead, reviewer, 2, lag)
		after(3 * lag)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		at(older.At.Sub(begun) + 9*time.Second + 3*lag)
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		at(3*time.Minute + 3*lag)
		if last := r.svc.last(native.RoleCallVerbRead, reviewer); !last.At.Equal(begun.Add(3 * time.Minute)) {
			t.Fatalf("the last read of the holder went after %s, want one with the heartbeat after three minutes", last.At.Sub(begun))
		}
		if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n == claims {
			t.Error("no claim goes for a role that nobody has and the host wants")
		}
		r.svc.with(func() { isServed = true })
		at(4 * time.Minute)
		if words := wordsOf(r, reviewer, nativeclient.WordHeld, nativeclient.WordPending, nativeclient.WordLost); len(words) != 1 || words[0].Kind != nativeclient.WordHeld {
			t.Errorf("the host hears %+v of who has the role, want only that it holds it", words)
		}
	})
}

func TestCase_K13_ASlowHeldOnceTheNextHolderHasGone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		const asks, late = 80 * time.Second, 40 * time.Second
		isLate := false
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim && n == 1:
				return &treatment{delay: late - 2*lag, answer: r.svc.serve(q)}
			case q.Verb == native.RoleCallVerbClaim:
				return &treatment{loseRequest: !isLate}
			}
			return nil
		}
		begun := time.Now()
		at := func(d time.Duration) { after(time.Until(begun.Add(d))) }
		r.start(t)
		at(asks)
		tenureClaim(t, r, reviewer, false)
		at(asks + time.Second)
		next := r.svc.take(reviewer)
		r.svc.with(func() { l := r.svc.leases[reviewer]; l.handedBack, l.backAt = true, time.Now() })
		at(90*time.Second + 3*lag)
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
		r.svc.with(func() { r.svc.leases[reviewer].state = native.HolderGone })
		at(asks + late)
		r.svc.with(func() { isLate = true })
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		at(asks + late + 31*time.Second)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, claims+1)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= next {
			t.Errorf("the lease is %+v, want this session's with an epoch above %d", l, next)
		}
		if words := r.host.heard(reviewer); slices.Contains(words, nativeclient.WordLost) || len(words) == 0 || words[len(words)-1] != nativeclient.WordHeld {
			t.Errorf("the host hears %q, want no loss, and the hold at last", words)
		}
	})
}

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
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld, nativeclient.WordHeld)
	})
}

func TestCase_K14_ALateHeldNamesTheDeadEpoch(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		gives bool
		heard []nativeclient.WordKind
	}{
		{"the host still wants the role", false, []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordLost}},
		{"the host has handed it back", true, []nativeclient.WordKind{nativeclient.WordHeld}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				old := r.svc.leaseOf(reviewer).epoch
				r.svc.with(func() {
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.RoleCallVerbClaim && n == 2 {
							return &treatment{delay: 3 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: old})}
						}
						if q.Verb == native.RoleCallVerbRead {
							return &treatment{loseAnswer: true}
						}
						return nil
					}
				})
				open := r.host.open(reviewer)
				r.svc.take(reviewer)
				r.host.answer(open[0], nativeclient.Handled)
				pushReconnect(r)
				after(time.Second)
				if run.gives {
					r.HandBack(reviewer)
				}
				r.svc.with(func() { r.svc.leases[reviewer].free = true })
				after(20 * time.Second)
				wantHeard(t, r, reviewer, run.heard...)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
				tenureReleased(t, r, reviewer)
			})
		})
	}
}

func TestAClaimThatTheHostNoLongerWantsDoesNotGo(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("the rights change %t", changed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{answer: unavailable(q.Verb, time.Minute)}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				taken := r.svc.take(reviewer)
				tenureClaim(t, r, reviewer, true)
				after(10 * time.Second)
				if changed {
					r.SetRights(rights("other"))
					after(5 * time.Second)
				}
				r.Release(reviewer)
				after(5 * time.Minute)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
				tenureOthers(t, r, reviewer, taken)
			})
		})
	}
}

func TestTheSecondClaimByForceGetsTheRole(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		disturb treatment
		moves   bool
		heard   []nativeclient.WordKind
	}{
		{"the first request is lost", treatment{loseRequest: true}, false, []nativeclient.WordKind{nativeclient.WordHeld}},
		{"the first one is refused, since another session has the role by then", treatment{delay: 2 * time.Second}, true, []nativeclient.WordKind{nativeclient.WordHeld}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &run.disturb
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				taken := r.svc.take(reviewer)
				tenureClaim(t, r, reviewer, true)
				after(time.Second)
				if run.moves {
					taken = r.svc.take(reviewer)
				}
				tenureClaim(t, r, reviewer, true)
				after(time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= taken {
					t.Errorf("the lease is %+v, want this process with an epoch above %d", l, taken)
				}
				wantHeard(t, r, reviewer, run.heard...)
			})
		})
	}
}

func TestNoMailComesOnceAnotherHolderIsRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const most = 16
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		for i := range most + 4 {
			r.svc.store(reviewer, fmt.Sprint("message ", i+1))
		}
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 2 {
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.svc.take(reviewer)
		tenureClaim(t, r, reviewer, true)
		after(10 * time.Second)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(time.Second)
		if n := len(r.host.of(reviewer)); n != most {
			t.Errorf("the host got %d messages, want none after the %d that it had when another holder was read", n, most)
		}
	})
}

func TestAReceiptOutlivesAReleaseWithoutALease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		id := r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbReceipt && n == 1:
				delete(r.svc.leases, reviewer)
			case q.Verb == native.RoleCallVerbClaim && n == 2:
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
		r.Release(reviewer)
		after(12 * time.Second)
		tenureClaim(t, r, reviewer, false)
		after(2 * time.Minute)
		wantTexts(t, r, reviewer, "one")
		receipts := r.svc.sent(native.RoleCallVerbReceipt, reviewer)
		if len(receipts) != 2 || receipts[1].Copy != id || r.svc.unread(reviewer) != 0 {
			t.Errorf("the receipts were %+v, want one more under the next hold", receipts)
		}
	})
}

func TestCase_K15_TheHostAsksWhileThereIsNoConnection(t *testing.T) {
	t.Parallel()
	for name, claim := range map[string]treatment{
		"the claim is late":         {delay: 30 * time.Second},
		"the claim is told to wait": {answer: unavailable(native.RoleCallVerbClaim, 30*time.Second)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 2 {
						return &claim
					}
					return nil
				}
				r.start(t)
				after(20 * time.Second)
				taken := r.svc.take(reviewer)
				r.svc.lose(errors.New("the server is not there"))
				after(time.Second)
				tenureClaim(t, r, reviewer, false)
				r.svc.with(func() { r.svc.refuse, r.svc.leases[reviewer].free = nil, true })
				after(2 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= taken {
					t.Errorf("the lease is %+v, want this process with an epoch above %d", l, taken)
				}
				tenureReleased(t, r, reviewer)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
			})
		})
	}
}

func TestTheHostHearsOfALossThatAReadShows(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 2 {
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.svc.take(reviewer)
		tenureClaim(t, r, reviewer, true)
		after(3 * lag)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		after(2 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
	})
}

func TestOneReadAnswersEachReasonForIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRelease {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(20 * time.Second)
		r.SetRights(rights("narrow"))
		after(10 * time.Second)
		reads := len(r.svc.sent(native.RoleCallVerbRead, planner))
		pushReconnect(r)
		after(7 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbRead, planner)) - reads; n != 1 {
			t.Errorf("%d reads went out on the new connection, want one", n)
		}
	})
}

func TestAnOpenReadOutlivesTheConnectionAndIsEnough(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.config.Rights = rights("narrow")
		silent := true
		r.svc.treat = func(q request, _ int) *treatment {
			if silent && q.Verb == native.RoleCallVerbRead {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(20 * time.Second)
		pushReconnect(r)
		after(time.Second)
		r.svc.with(func() { silent = false })
		before := len(r.svc.sent(native.RoleCallVerbRead, planner))
		for range 120 {
			if len(r.svc.sent(native.RoleCallVerbRead, planner)) > before {
				break
			}
			after(time.Second)
		}
		after(3 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbRead, planner)) - before; n != 1 {
			t.Errorf("%d reads went out once they are answered, want one", n)
		}
	})
}

func TestCase_K16(t *testing.T) {
	t.Parallel()
	for _, isFree := range []bool{false, true} {
		t.Run(fmt.Sprintf("nobody has the role %t", isFree), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var other uint64
				if !isFree {
					other = r.svc.take(reviewer)
				}
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, true)
				after(time.Second)
				if isFree {
					other = r.svc.take(reviewer)
				}
				r.Release(reviewer)
				tenureClaim(t, r, reviewer, false)
				after(2 * time.Minute)
				claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
				if len(claims) != 2 || (claims[0].claim.Mode == native.RoleClaimModeSoft) != isFree || claims[1].claim.Mode != native.RoleClaimModeSoft {
					t.Errorf("the claims are %+v, want the first by force only where somebody has the role, and then a soft one", claims)
				}
				tenureOthers(t, r, reviewer, other)
				tenureLostTo(t, r, reviewer, otherSession)
				wantHeard(t, r, reviewer, nativeclient.WordLost)
			})
		})
	}
}

func TestCase_K17(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		hostAnswers(r, func(*given) *nativeclient.Answer { return nil })
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb != native.RoleCallVerbRead || n > 1 {
				return nil
			}
			l := r.svc.leases[reviewer]
			return &treatment{delay: 4 * time.Second, answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: l.holder(), HolderEpoch: l.epoch})}
		}
		r.start(t)
		after(90*time.Second + lag)
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
		r.svc.take(reviewer)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(time.Second)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		after(5 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)

		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
	})
}

func TestCase_K9_AnOutageCoversTheEndOfTheLooks(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name                 string
		unavailable, changes bool
	}{
		{"the look after it is answered", false, false},
		{"it is answered unavailable", true, false},
		{"it is answered unavailable, and the rights change", true, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				back := time.Now().Add(12*time.Minute + 30*time.Second)
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &treatment{delay: 10 * time.Minute}
					case run.unavailable && q.Verb == native.RoleCallVerbRead && q.At.After(back) && q.At.Before(back.Add(2*time.Minute)):
						return &treatment{answer: unavailable(q.Verb, time.Minute)}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				first := r.svc.leaseOf(reviewer).epoch
				r.Release(reviewer)
				after(9*time.Minute + 40*time.Second)
				r.svc.lose(errors.New("the server is not there"))
				after(time.Until(back))
				r.svc.with(func() { r.svc.refuse = nil })
				if after(30 * time.Second); run.changes {
					r.SetRights(rights("other"))
				}
				after(10 * time.Minute)
				l := r.svc.leaseOf(reviewer)
				if l.epoch <= first || !l.free {
					t.Errorf("the lease is %+v, want the late one after %d, and free", l, first)
				}
				tenureReleased(t, r, reviewer, first, l.epoch)
				ended := time.Now()
				after(10 * time.Minute)
				slowLooks(t, r, reviewer, ended)
			})
		})
	}
}

func TestCase_K9_ALookAfterTheTwelveMinutesIsTheLastQuickOne(t *testing.T) {
	t.Parallel()
	for _, notNow := range []int{0, 1} {
		synctest.Test(t, func(t *testing.T) {
			back := time.Now().Add(12*time.Minute + 30*time.Second)
			r := newRig(t, reviewer)
			after0 := 0
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbClaim && n == 1:
					return &treatment{delay: 10 * time.Minute}
				case q.Verb == native.RoleCallVerbRead && q.At.After(back):
					if after0++; after0 <= notNow {
						return &treatment{answer: unavailable(q.Verb, time.Minute)}
					}
				}
				return nil
			}
			r.start(t)
			after(10 * time.Second)
			r.Release(reviewer)
			after(9*time.Minute + 40*time.Second)
			r.svc.lose(errors.New("the server is not there"))
			after(time.Until(back))
			r.svc.with(func() { r.svc.refuse = nil })
			after(20 * time.Minute)
			quick := back.Add(4 * time.Minute)
			looks := slices.DeleteFunc(r.svc.sent(native.RoleCallVerbRead, reviewer), func(q request) bool { return q.At.Before(back) || q.At.After(quick) })
			if len(looks) != 1+notNow {
				t.Errorf("%d looks go out after the outage, want %d", len(looks), 1+notNow)
			}
			slowLooks(t, r, reviewer, quick)
			if l := r.svc.leaseOf(reviewer); !l.free {
				t.Errorf("the lease is %+v, want it given up", l)
			}
		})
	}
}

func TestCase_K11_TheConnectionBreaksBeforeTheClaimGoesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 1 {
				return &treatment{delay: 7 * time.Second, loseAnswer: true}
			}
			return nil
		}
		r.start(t)
		after(2 * time.Second)
		r.Release(reviewer)
		after(time.Second)
		broken := time.Now()
		pushReconnect(r)
		after(time.Second)
		beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
		if look := r.svc.nth(native.RoleCallVerbRead, reviewer, 1); look.At.Before(broken) || look.At.Sub(beats[len(beats)-1].At) > lag {
			t.Errorf("the look goes at %v and the new connection's heartbeat at %v, want them together", look.At, beats[len(beats)-1].At)
		}
		after(3 * time.Minute)
		l := r.svc.leaseOf(reviewer)
		if !l.free {
			t.Errorf("the lease is %+v, want it free", l)
		}
		tenureReleased(t, r, reviewer, l.epoch)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
	})
}

func TestCase_K4_NobodyHoldsTheRole(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		goes func(r *rig)
	}{
		{"the connection stands", func(*rig) {}},
		{"the connection breaks", func(r *rig) { r.svc.lose(nil) }},
		{"the rights change", func(r *rig) { r.SetRights(rights("other")) }},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbRead && n == 1:
						return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNoLease})}
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &treatment{loseRequest: true}
					case q.Verb == native.RoleCallVerbRead && n == 2:
						return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7})}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, planner, true)
				after(time.Second)
				run.goes(r)
				after(time.Minute)
				claims := r.svc.sent(native.RoleCallVerbClaim, planner)
				if len(claims) != 2 || claims[0].claim.Mode != native.RoleClaimModeSoft || claims[1].claim.Mode != native.RoleClaimModeSoft {
					t.Errorf("the claims are %+v, want two soft ones", claims)
				}
				if !tenureMine(r.svc.leaseOf(planner)) {
					t.Errorf("the session does not hold the role: %+v", r.svc.leaseOf(planner))
				}
				wantHeard(t, r, planner, nativeclient.WordHeld)
			})
		})
	}
}

func TestCase_K4_NobodyHoldsTheRoleThatTheSessionReleased(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.start(t)
		after(time.Second)
		first := r.svc.leaseOf(planner).epoch
		r.Release(planner)
		after(time.Second)
		tenureReleased(t, r, planner, first)
		reads, claims := len(r.svc.sent(native.RoleCallVerbRead, planner)), len(r.svc.sent(native.RoleCallVerbClaim, planner))
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbRead && n == reads+1:
					return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNoLease})}
				case q.Verb == native.RoleCallVerbClaim && n == claims+1:
					return &treatment{loseRequest: true}
				}
				return nil
			}
		})
		tenureClaim(t, r, planner, true)
		after(time.Minute)
		all := r.svc.sent(native.RoleCallVerbClaim, planner)[claims:]
		if len(all) != 2 || all[0].claim.Mode != native.RoleClaimModeSoft || all[1].claim.Mode != native.RoleClaimModeSoft {
			t.Errorf("the claims are %+v, want two soft ones", all)
		}
		wantHeld(t, r, planner, first+1)
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordHeld)
	})
}

func TestCase_K16_EachRefusalIsTold(t *testing.T) {
	t.Parallel()
	for _, pause := range []time.Duration{time.Second, time.Minute, 20 * time.Minute} {
		t.Run(pause.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.take(planner)
				r.start(t)
				after(time.Second)
				for n := 1; n <= 3; n++ {
					tenureClaim(t, r, planner, false)
					after(pause)
					if words := r.host.heard(planner); len(words) != n || words[n-1] != nativeclient.WordLost {
						t.Errorf("the host has asked %d times for a role that another session keeps, and heard %v", n, words)
					}
				}
			})
		})
	}
}

func TestTheHolderIsReadAtALossWhateverClaimIsThere(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		claim treatment
		again bool
	}{
		{"it is late", treatment{delay: 3 * time.Second}, false},
		{"it is late, and the host has given the role up and asked again", treatment{delay: 3 * time.Second}, true},
		{"it is lost", treatment{loseRequest: true}, false},
		{"the service named a wait", treatment{answer: unavailable(native.RoleCallVerbClaim, time.Minute)}, false},
	} {
		for _, holder := range []string{mySession, otherSession} {
			t.Run(fmt.Sprintf("%s, %s has the role", run.name, holder), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					r.svc.store(reviewer, "one")
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.RoleCallVerbClaim && n == 2 {
							return &run.claim
						}
						return nil
					}
					r.start(t)
					after(10 * time.Second)
					pushReconnect(r)
					r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
					after(time.Second)
					if run.again {
						r.Release(reviewer)
						tenureClaim(t, r, reviewer, false)
						after(lag)
					}
					heard := len(r.host.heard(reviewer))
					r.svc.with(func() { r.svc.grant(reviewer, holder, "other") })
					r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
					after(4500 * time.Millisecond)
					want := nativeclient.WordLost
					if holder == mySession {
						want = nativeclient.WordPending
					}
					if words := r.host.heard(reviewer)[heard:]; len(words) != 1 || words[0] != want {
						t.Errorf("within five seconds of the loss the host heard %q, want %q", words, want)
					}
					for _, w := range wordsOf(r, reviewer, nativeclient.WordLost) {
						if w.Holder == nil {
							t.Error("the host hears of the loss without the holder")
						}
					}
				})
			})
		}
	}
}

func TestARoleWithoutALeaseIsClaimedBesideAnOldClaim(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 2 {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		pushReconnect(r)
		r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
		after(time.Second)
		r.Release(reviewer)
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(6 * time.Second)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("six seconds after the service said that nobody has the role the lease is %+v, want this process", l)
		}
	})
}

func TestTheHostsClaimWaitsForNoOtherCall(t *testing.T) {
	t.Parallel()
	const read, release = native.RoleCallVerbRead, native.RoleCallVerbRelease
	for _, run := range []struct {
		name, verb string
		how        treatment
		byForce    bool
	}{
		{"each look is told to wait", read, treatment{answer: unavailable(read, time.Minute)}, false},
		{"no look is answered", read, treatment{loseRequest: true}, false},
		{"each release is told to wait", release, treatment{answer: unavailable(release, time.Minute)}, false},
		{"each release is told to wait, and the claim is by force", release, treatment{answer: unavailable(release, time.Minute)}, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == run.verb {
						return &run.how
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				r.Release(reviewer)
				after(80 * time.Second)
				r.svc.await(run.verb, reviewer, 1, 100*time.Millisecond)
				after(time.Second)
				asked, claims := time.Now(), len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
				tenureClaim(t, r, reviewer, run.byForce)
				after(6 * time.Second)
				wantHeld(t, r, reviewer, r.svc.leaseOf(reviewer).epoch)
				if sent := r.svc.sent(native.RoleCallVerbClaim, reviewer); len(sent) != claims+1 && !run.byForce {
					t.Errorf("%d claims went out in the six seconds after the host asked, want 1", len(sent)-claims)
				}
				after(10 * time.Minute)
				for _, q := range r.svc.sent(release, reviewer) {
					if q.At.After(asked) {
						t.Errorf("a release goes out %s after the host asked for the role again", q.At.Sub(asked))
					}
				}
			})
		})
	}
}

func TestTheSilenceOfAClaimOutlastsTheRights(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, verb string
		byForce    bool
	}{
		{"no claim is answered", native.RoleCallVerbClaim, false},
		{"no claim by force is answered", native.RoleCallVerbClaim, true},
		{"no read before a claim by force is answered", native.RoleCallVerbRead, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.take(reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == run.verb {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, run.byForce)
				asked := time.Now()
				for minute := range 5 {
					after(time.Minute)
					r.SetRights(rights([]string{"other", "full"}[minute%2]))
				}
				still := wordsOf(r, reviewer, nativeclient.WordStill)
				if len(still) != 1 {
					t.Fatalf("the host heard %d times in five minutes that the role stands still, want once", len(still))
				}
				pushWithin(t, "the host hears it after", still[0].At.Sub(asked), 2*time.Minute, 2*time.Minute+2*time.Second)
			})
		})
	}
}

func TestALossIsReadBesideAReadThatDoesNotSayIt(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		asks func(t *testing.T, r *rig)
	}{
		{"no look is answered", func(_ *testing.T, r *rig) {
			after(80 * time.Second)
			r.svc.await(native.RoleCallVerbRead, reviewer, 2, 10*time.Millisecond)
			after(6 * time.Second)
		}},
		{"the host asks by force, and then softly", func(t *testing.T, r *rig) {
			tenureClaim(t, r, reviewer, true)
			after(time.Second)
			tenureClaim(t, r, reviewer, false)
			after(lag)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				silent := true
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbRead && silent {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				run.asks(t, r)
				heard := len(r.host.heard(reviewer))
				r.svc.with(func() {
					silent = false
					r.svc.grant(reviewer, mySession, "other")
				})
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				after(4500 * time.Millisecond)
				if words := r.host.heard(reviewer)[heard:]; len(words) != 1 || words[0] != nativeclient.WordPending {
					t.Errorf("within five seconds of the loss the host heard %q, want %q", words, nativeclient.WordPending)
				}
			})
		})
	}
}

func TestAHeartbeatLooksBesideAClaimThatNobodyNeeds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 1 {
				return &treatment{loseAnswer: true}
			}
			return nil
		}
		r.start(t)
		after(88 * time.Second)
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		r.Release(reviewer)
		after(10 * time.Second)
		if l := r.svc.leaseOf(reviewer); !l.free {
			t.Errorf("ten seconds after the heartbeat the lease of a role that the host gave up is %+v, want a free one", l)
		}
	})
}

func TestTheSilenceOfALookOutlastsTheClaims(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "other") })
		silent := true
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead && silent {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		first := r.svc.await(native.RoleCallVerbRead, reviewer, 1, time.Second)
		after(15 * time.Minute)
		words := wordsOf(r, reviewer, nativeclient.WordStill, nativeclient.WordMoves)
		if len(words) != 1 || words[0].Kind != nativeclient.WordStill {
			t.Fatalf("no look is answered for a quarter of an hour, and the host heard %+v, want once that the role stands still", words)
		}
		pushWithin(t, "the host hears it after", words[0].At.Sub(first.At), 2*time.Minute, 5*time.Minute)
		r.svc.with(func() { silent = false })
		after(6 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordPending, nativeclient.WordStill, nativeclient.WordMoves)
	})
}

func TestAnOldSilenceIsForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		silent := false
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead && silent {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(14 * time.Minute)
		r.svc.with(func() { silent = true })
		r.svc.take(reviewer)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(3 * time.Minute)
		r.svc.with(func() { silent = false })
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordStill)
		tenureClaim(t, r, reviewer, true)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordStill, nativeclient.WordMoves, nativeclient.WordHeld)
	})
}

func TestCase_K5_TheReleaseArrivesLate(t *testing.T) {
	t.Parallel()
	const verb = native.RoleCallVerbRelease
	for _, run := range []struct {
		name    string
		late    time.Duration
		second  *treatment
		breaks  bool
		byForce bool
		back    bool
		claims  time.Duration
	}{
		{name: "its answer comes with the second try", late: 8 * time.Second},
		{name: "its answer comes with the second try, and the claim is by force", late: 8 * time.Second, byForce: true},
		{name: "the connection breaks", late: 8 * time.Second, breaks: true},
		{name: "the host handed the role back", late: 8 * time.Second, back: true},
		{name: "the second try is told to wait", late: 9 * time.Second, second: &treatment{answer: unavailable(verb, time.Minute)}},
		{name: "the second try is told to wait before the host claims", late: 20 * time.Second, second: &treatment{answer: unavailable(verb, time.Minute)}, claims: 8 * time.Second},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == verb && n == 1:
						return &treatment{delay: run.late}
					case q.Verb == verb && n == 2:
						return run.second
					}
					return nil
				}
				r.start(t)
				after(5 * time.Second)
				old := r.svc.leaseOf(reviewer).epoch
				if run.back {
					r.HandBack(reviewer)
				} else {
					r.Release(reviewer)
				}
				first := r.svc.await(verb, reviewer, 1, 10*time.Millisecond)
				after(max(run.claims, time.Second))
				if run.breaks {
					r.svc.lose(nil)
				}
				tenureClaim(t, r, reviewer, run.byForce)
				after(5 * time.Minute)
				l := r.svc.leaseOf(reviewer)
				if !tenureMine(l) || l.epoch <= old {
					t.Errorf("the lease is %+v, want this process with an epoch above %d", l, old)
				}
				wantHeld(t, r, reviewer, l.epoch)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
				for _, q := range r.svc.sent(verb, reviewer) {
					if q.release.Mode != first.release.Mode {
						t.Errorf("the release goes again as %q, and it was %q", q.release.Mode, first.release.Mode)
					}
				}
			})
		})
	}
}

func TestASecondReleaseLeavesNoLease(t *testing.T) {
	t.Parallel()
	for _, how := range []treatment{
		{loseRequest: true}, {loseAnswer: true}, {delay: 6 * time.Second}, {answer: unavailable(native.RoleCallVerbRelease, 20*time.Second)},
	} {
		for i, pause := range []time.Duration{0, time.Second, 8 * time.Second, 0, time.Second, 8 * time.Second} {
			claimWaits := i > 2
			t.Run(fmt.Sprintf("%+v, %s apart, the claim is told to wait %t", how, pause, claimWaits), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.svc.treat = func(q request, n int) *treatment {
						switch {
						case q.Verb == native.RoleCallVerbRelease && n == 1:
							return &how
						case q.Verb == native.RoleCallVerbClaim && n > 1 && claimWaits:
							return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
						}
						return nil
					}
					r.start(t)
					after(15 * time.Minute)
					if claimWaits {
						pushReconnect(r)
						after(5 * time.Second)
					}
					r.Release(reviewer)
					after(pause)
					tenureClaim(t, r, reviewer, false)
					after(pause)
					r.Release(reviewer)
					after(time.Minute)
					if l := r.svc.leaseOf(reviewer); !l.free {
						t.Errorf("a minute after the host's last word, which gave the role up, the lease is %+v, want a free one", l)
					}
					if sent := r.svc.sent(native.RoleCallVerbRelease, reviewer); how.answer != nil && (len(sent) != 2 || sent[1].At.Sub(sent[0].At) < 20*time.Second) {
						t.Errorf("the releases went at %+v, want two, and the second after the 20 seconds that the service named", sent)
					}
				})
			})
		}
	}
}

func TestASilentReleaseHidesNoLaterSilence(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		ends func(r *rig)
	}{
		{"the role is lost", func(r *rig) {
			r.svc.take(reviewer)
			r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		}},
		{"the release is answered", func(*rig) {}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				silent := native.RoleCallVerbRelease
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == silent {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				r.Release(reviewer)
				after(140 * time.Second)
				run.ends(r)
				after(lag)
				r.svc.with(func() { silent = "" })
				after(3 * time.Minute)
				tenureClaim(t, r, reviewer, true)
				after(time.Minute)
				wantHeld(t, r, reviewer, r.svc.leaseOf(reviewer).epoch)
				before := len(wordsOf(r, reviewer, nativeclient.WordStill))
				r.svc.with(func() { silent = native.RoleCallVerbCatchup })
				r.svc.lose(nil)
				after(3 * time.Minute)
				if before != 1 || len(wordsOf(r, reviewer, nativeclient.WordStill)) != 2 {
					t.Errorf("the host heard %d times that the silent release stands still, and %d times after three minutes without mail, want 1 and 2", before, len(wordsOf(r, reviewer, nativeclient.WordStill)))
				}
			})
		})
	}
}

func TestAClaimThatIsDueSoonGoesBesideAWaitingLook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
			}
			return nil
		}
		begun := time.Now()
		r.start(t)
		for _, at := range []time.Duration{time.Minute, 88 * time.Second} {
			after(time.Until(begun.Add(at)))
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		}
		after(8 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n != 1 {
			t.Fatalf("%d looks went out, want the one of the heartbeat", n)
		}
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("eight seconds after the service said that nobody has the role the lease is %+v, want this process", l)
		}
	})
}

func TestTheReadAfterALossOutweighsAnOlderLook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbRead && n == 1:
				return &treatment{loseRequest: true}
			case q.Verb == native.RoleCallVerbRead && n == 2:
				return &treatment{delay: 5*time.Second - 60*time.Millisecond, answer: leaseAnswer(native.RoleLeaseRead{
					Result: native.LeaseResultLease, HolderEpoch: 1000, Holder: (&lease{session: otherSession, process: "other"}).holder(),
				})}
			}
			return nil
		}
		r.start(t)
		after(80 * time.Second)
		r.svc.await(native.RoleCallVerbRead, reviewer, 2, 10*time.Millisecond)
		after(2 * time.Second)
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "other") })
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(10 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordPending)
	})
}

func TestCase_K5_TheReleaseIsToldToWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbRelease:
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			case q.Verb == native.RoleCallVerbClaim && n == 2:
				return &treatment{delay: 2 * time.Second}
			}
			return nil
		}
		r.start(t)
		after(5 * time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.Release(reviewer)
		after(time.Second)
		r.svc.store(reviewer, "one")
		tenureClaim(t, r, reviewer, false)
		after(5 * time.Minute)
		tenureCount(t, r, native.RoleCallVerbRelease, reviewer, 1)
		wantHeld(t, r, reviewer, old)
		wantTexts(t, r, reviewer, "one")
		held := wordsOf(r, reviewer, nativeclient.WordHeld)
		if given := r.host.of(reviewer); len(held) != 2 || len(given) != 1 || !held[1].At.Before(given[0].At) {
			t.Errorf("the host heard that it holds the role at %+v and got the message at %+v, want the word first", held, given)
		}
	})
}

func TestCase_K5_TheRightsChangeAsTheHostClaims(t *testing.T) {
	t.Parallel()
	for range 60 {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.svc.treat = func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbRelease && n == 1 {
					return &treatment{delay: 6 * time.Second}
				}
				return nil
			}
			r.start(t)
			after(5 * time.Second)
			old := r.svc.leaseOf(reviewer).epoch
			r.Release(reviewer)
			after(time.Second)
			r.SetRights(rights("other"))
			tenureClaim(t, r, reviewer, false)
			after(2 * time.Minute)
			if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= old {
				t.Errorf("the lease is %+v, want this process with an epoch above %d", l, old)
			}
		})
	}
}

func TestCase_K11_TheReadFindsALeaseAfterTheWordLost(t *testing.T) {
	t.Parallel()
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.start(t)
			after(10 * time.Second)
			lossy, slow := false, false
			r.svc.treat = func(q request, _ int) *treatment {
				switch {
				case lossy && q.Verb == native.RoleCallVerbClaim:
					lossy = false
					return &treatment{loseAnswer: true}
				case slow && q.Verb == native.RoleCallVerbRead:
					slow = false
					return &treatment{delay: 7 * time.Second}
				}
				return nil
			}
			r.svc.take(reviewer)
			r.svc.with(func() { r.svc.leases[reviewer].free, lossy, slow = true, true, true })
			r.svc.lose(nil)
			after(2 * time.Minute)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			tenureCount(t, r, native.RoleCallVerbRelease, reviewer, 1)
			if l := r.svc.leaseOf(reviewer); !l.free {
				t.Errorf("the host has heard that the role is lost, the read has named this session's own lease, and the session keeps it: %+v", l)
			}
		})
	}
}

func TestCase_K5_TheMindChangesWhileTheReleaseWaits(t *testing.T) {
	t.Parallel()
	const release, claim = native.RoleCallVerbRelease, native.RoleCallVerbClaim
	for _, run := range []struct {
		name  string
		claim *treatment
		does  func(t *testing.T, r *rig)
		waits time.Duration
		gone  bool
	}{
		{name: "new rights come before the claim", does: func(t *testing.T, r *rig) {
			r.SetRights(rights("other"))
			after(5 * time.Second)
			tenureClaim(t, r, reviewer, false)
		}},
		{name: "it wants the role, releases it and wants it once more", does: func(t *testing.T, r *rig) {
			tenureClaim(t, r, reviewer, false)
			after(5 * time.Second)
			r.Release(reviewer)
			after(5 * time.Second)
			tenureClaim(t, r, reviewer, false)
		}},
		{name: "the claim is told to wait longer, and it releases again", gone: true, claim: &treatment{answer: unavailable(claim, 90*time.Second)}, does: func(t *testing.T, r *rig) {
			tenureClaim(t, r, reviewer, false)
			after(5 * time.Second)
			r.Release(reviewer)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == release && n == 1:
						return &treatment{answer: unavailable(release, time.Minute)}
					case q.Verb == claim && n == 2:
						return run.claim
					}
					return nil
				}
				r.start(t)
				after(5 * time.Second)
				epoch := r.svc.leaseOf(reviewer).epoch
				r.Release(reviewer)
				first := r.svc.await(release, reviewer, 1, 10*time.Millisecond)
				after(5 * time.Second)
				run.does(t, r)
				asked, claims := time.Now(), r.svc.sent(claim, reviewer)
				after(time.Second)
				if now := r.svc.sent(claim, reviewer); !run.gone && (len(now) == 0 || now[len(now)-1].At.Before(asked)) {
					t.Errorf("no claim went in the second after the host asked, only %+v", claims)
				}
				after(3 * time.Minute)
				if !run.gone {
					wantHeld(t, r, reviewer, epoch)
					tenureCount(t, r, release, reviewer, 1)
					return
				}
				pushWithin(t, "the second release goes after", r.svc.nth(release, reviewer, 2).At.Sub(first.At), time.Minute, 76*time.Second)
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the lease is %+v, want a free one", l)
				}
			})
		})
	}
}

func TestCase_K5_TheReceiptWaitsToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if (q.Verb == native.RoleCallVerbRelease || q.Verb == native.RoleCallVerbReceipt) && n == 1 {
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(5 * time.Second)
		r.Release(reviewer)
		r.svc.await(native.RoleCallVerbRelease, reviewer, 1, 10*time.Millisecond)
		after(5 * time.Second)
		tenureClaim(t, r, reviewer, false)
		after(3 * time.Minute)
		wantTexts(t, r, reviewer, "one")
		if n := r.svc.unread(reviewer); n != 0 {
			t.Errorf("%d messages are still unread, and the host has handled it", n)
		}
	})
}

func TestCase_K9_TheHostHandedTheRoleBack(t *testing.T) {
	t.Parallel()
	back, release := native.RoleReleaseModeHandBack, native.RoleReleaseModeRelease
	for _, run := range []struct {
		name string
		then func(*testing.T, *rig)
		want []string
	}{
		{"and said no more", func(*testing.T, *rig) {}, []string{back, back}},
		{"wanted it again, and released it", func(t *testing.T, r *rig) {
			tenureClaim(t, r, reviewer, false)
			after(10 * time.Second)
			r.Release(reviewer)
		}, []string{back, release, release}},
		{"wanted it again, and handed it back again", func(t *testing.T, r *rig) {
			tenureClaim(t, r, reviewer, false)
			after(10 * time.Second)
			r.HandBack(reviewer)
		}, []string{back, back, back}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: 5 * time.Minute, loseAnswer: true}
					}
					return nil
				}
				began := time.Now()
				r.start(t)
				after(7 * time.Second)
				r.HandBack(reviewer)
				after(30 * time.Second)
				run.then(t, r)
				after(time.Until(began.Add(5*time.Minute + time.Second)))
				late := r.svc.leaseOf(reviewer)
				if !tenureMine(late) || late.handedBack || late.free {
					t.Fatalf("the late claim did not make this process the holder: %+v", late)
				}
				after(10 * time.Minute)
				releases := r.svc.sent(native.RoleCallVerbRelease, reviewer)
				var modes []string
				for _, q := range releases {
					modes = append(modes, q.release.Mode)
				}
				if !slices.Equal(modes, run.want) || releases[len(releases)-1].release.HolderEpoch != late.epoch {
					t.Errorf("the releases are %+v, want them by %q, and the last one of the late epoch %d", releases, run.want, late.epoch)
				}
			})
		})
	}
}

func TestCase_K5_TheClaimComesBetweenTheReceiptsAndTheRelease(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		t.Run(fmt.Sprintf("by force %t", byForce), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				slow := time.Duration(0)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbRelease && n == 1:
						return &treatment{delay: 9 * time.Second}
					case slow != 0 && q.Verb == native.RoleCallVerbReceipt:
						return &treatment{delay: slow, loseAnswer: slow > 5*time.Second}
					}
					return nil
				}
				r.svc.store(reviewer, "one")
				r.start(t)
				after(10 * time.Second)
				old := r.svc.leaseOf(reviewer).epoch
				r.svc.with(func() { slow = 30 * time.Second })
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				r.Release(reviewer)
				r.svc.await(native.RoleCallVerbRelease, reviewer, 1, 10*time.Millisecond)
				after(time.Second)
				r.svc.with(func() { slow = 3 * time.Second })
				r.svc.lose(nil)
				after(time.Second)
				tenureClaim(t, r, reviewer, byForce)
				after(5 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= old {
					t.Errorf("the lease is %+v, want this process with an epoch above %d", l, old)
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
			})
		})
	}
}

func TestTheRightsEndTheSilenceOfALook(t *testing.T) {
	t.Parallel()
	const claim, read = native.RoleCallVerbClaim, native.RoleCallVerbRead
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		silent, slow := false, false
		r.svc.treat = func(q request, _ int) *treatment {
			switch {
			case silent && q.Verb == read:
				silent = false
				return &treatment{loseAnswer: true}
			case slow && q.Verb == claim:
				slow = false
				return &treatment{delay: 4 * time.Second}
			}
			return nil
		}
		begun := time.Now()
		r.start(t)
		after(89 * time.Second)
		r.svc.with(func() { silent = true })
		r.svc.await(read, reviewer, 1, 10*time.Millisecond)
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "another") })
		after(time.Second)
		r.SetRights(rights("other"))
		after(time.Until(begun.Add(178 * time.Second)))
		r.svc.with(func() { slow = true })
		_ = r.Claim(reviewer, false)
		after(10 * time.Minute)
		if words := wordsOf(r, reviewer, nativeclient.WordStill); len(words) != 0 {
			t.Errorf("the host heard that the role stands still since %v, and no call has waited for two minutes", words[0].Since)
		}
	})
}

func TestALossEndsTheSilenceOfAClaim(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		silent := false
		r.svc.treat = func(q request, _ int) *treatment {
			if silent && (q.Verb == native.RoleCallVerbClaim || q.Verb == native.RoleCallVerbRead) {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		r.svc.with(func() { silent = true })
		r.svc.take(reviewer)
		r.svc.lose(nil)
		after(10 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		r.svc.with(func() { silent = false })
		after(3 * time.Minute)
		_ = r.Claim(reviewer, false)
		after(time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordLost)
	})
}

func TestANamedWaitIsToldUnderANewHoldToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbReceipt && n == 1 {
				return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		said := time.Now()
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(time.Minute)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		after(7 * time.Minute)
		if words := wordsOf(r, reviewer, nativeclient.WordStill); len(words) != 1 || !words[0].Since.Equal(said) {
			t.Errorf("the service told the receipt to wait for ten minutes, and the host heard %+v, want once that the role stands still since %s", words, said)
		}
	})
}

func TestTheHolderIsNotAskedAgainAfterARefusedLook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.start(t)
		after(3 * time.Second)
		r.Release(planner)
		after(3 * time.Second)
		r.SetRights(rights("narrow"))
		after(time.Second)
		before := len(r.svc.sent(native.RoleCallVerbRead, planner))
		_ = r.Claim(planner, true)
		after(30 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbRead, planner)) - before; n != 1 {
			t.Errorf("the holder was asked for %d times within 30 seconds after a claim by force, want once, since the rights do not reach the role", n)
		}
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed)
	})
}

func TestCase_K19(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		role nativeclient.Role
		asks func(r *rig)
		gone func(r *rig)
	}{
		{"it is claimed and released", reviewer, func(r *rig) { _ = r.Claim(reviewer, false) }, func(r *rig) { r.Release(reviewer) }},
		{"it is claimed and handed back", reviewer, func(r *rig) { _ = r.Claim(reviewer, false) }, func(r *rig) { r.HandBack(reviewer) }},
		{"it is handed back, claimed and released", reviewer, func(r *rig) {
			r.HandBack(reviewer)
			_ = r.Claim(reviewer, false)
		}, func(r *rig) { r.Release(reviewer) }},
		{"its first claim is answered", planner, func(r *rig) {
			r.svc.with(func() { r.svc.leases[planner].free = true })
			after(10 * time.Second)
		}, func(r *rig) { r.Release(planner) }},
	} {
		for _, pause := range []time.Duration{0, time.Millisecond} {
			t.Run(fmt.Sprintf("%s, %s apart", run.name, pause), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, free := newRig(t, reviewer), make(chan struct{})
					r.svc.storeCopy(reviewer, statusNewerBody("newer"), readingOrigin, true)
					r.svc.with(func() { r.svc.grant(planner, mySession, "process-0") })
					r.host.busy = func(w nativeclient.Word) {
						if w.Kind == nativeclient.WordNewerFormat || w.Kind == nativeclient.WordPending {
							<-free
						}
					}
					r.start(t)
					_ = r.Claim(planner, false)
					after(3 * time.Second)
					run.asks(r)
					if pause > 0 {
						after(pause)
					}
					before := len(r.host.heard(run.role))
					run.gone(r)
					close(free)
					after(10 * time.Minute)
					if late := r.host.heard(run.role)[before:]; len(late) > 0 {
						t.Errorf("the host has given the role up, and hears %q of it", late)
					}
					if l := r.svc.leaseOf(run.role); tenureMine(l) {
						t.Errorf("the session still holds the role: %+v", l)
					}
					_ = r.Claim(run.role, false)
					after(time.Minute)
					if again := r.host.heard(run.role)[before:]; len(again) == 0 || again[0] != nativeclient.WordHeld {
						t.Errorf("the host has asked for the role again, and hears %q, want that it is held", again)
					}
				})
			})
		}
	}
}

func TestCase_K20(t *testing.T) {
	t.Parallel()
	for _, run := range []struct{ taken, knows bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
		t.Run(fmt.Sprintf("another session holds it %t, the host knows of the refusal %t", run.taken, run.knows), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				if run.taken {
					r.svc.take(planner)
				}
				r.SetRights(rights("narrow"))
				after(3 * time.Second)
				heard := []nativeclient.WordKind{nativeclient.WordNotAllowed}
				if run.knows {
					_ = r.Claim(planner, false)
					after(3 * time.Second)
					heard = append(heard, nativeclient.WordNotAllowed)
				}
				_ = r.Claim(planner, true)
				after(time.Hour)
				wantHeard(t, r, planner, heard...)
				r.SetRights(rights("other"))
				after(time.Minute)
				for _, c := range r.svc.sent(native.RoleCallVerbClaim, planner) {
					if c.claim.Mode != native.RoleClaimModeSoft {
						t.Errorf("a claim goes out %s, an hour after the host has heard that it may not have the role", c.claim.Mode)
					}
				}
				want := nativeclient.WordHeld
				if run.taken {
					want = nativeclient.WordLost
				}
				wantHeard(t, r, planner, append(heard, want)...)
				if run.taken {
					tenureLostTo(t, r, planner, otherSession)
				}
				if l := r.svc.leaseOf(planner); tenureMine(l) == run.taken {
					t.Errorf("the lease is %+v", l)
				}
			})
		})
	}
}

func TestCase_K21(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		freed bool
		asks  []bool
		slow  time.Duration
	}{
		{"the role is free again", true, []bool{false}, 3 * time.Second},
		{"the role is free again, and the answer comes after its repeat", true, []bool{false}, 7 * time.Second},
		{"the role is free again, and the host asks twice", true, []bool{false, false}, 3 * time.Second},
		{"the role is free again, and the host asks by force and then softly", true, []bool{true, false}, 3 * time.Second},
		{"the other session holds it", false, []bool{true}, 3 * time.Second},
		{"the other session holds it, and the answer comes after its repeat", false, []bool{true}, 7 * time.Second},
		{"the other session holds it, and the host asks softly and then by force", false, []bool{false, true}, 3 * time.Second},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(3 * time.Second)
				first := r.svc.leaseOf(reviewer).epoch
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 2 {
						return &treatment{delay: run.slow, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: first})}
					}
					return nil
				}
				r.svc.lose(nil)
				own := r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
				after(200 * time.Millisecond)
				r.svc.take(reviewer)
				if run.freed {
					r.svc.with(func() { r.svc.leases[reviewer].free = true })
				}
				asked := time.Now()
				for _, byForce := range run.asks {
					_ = r.Claim(reviewer, byForce)
				}
				after(5 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the host has asked for the role after the claim of %s, and does not get it: %+v; it hears %q", own.At, l, r.host.heard(reviewer))
				}
				if heard := r.host.heard(reviewer); heard[len(heard)-1] != nativeclient.WordHeld {
					t.Errorf("the host hears %q, want held at last", heard)
				}
				if !slices.ContainsFunc(r.svc.sent(native.RoleCallVerbClaim, reviewer), func(q request) bool { return q.At.After(asked) }) {
					t.Error("no claim goes out for what the host has asked for")
				}
			})
		})
	}
}

func TestCase_K21_AWishWaitsForTheSlowAnswer(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.start(t)
			after(3 * time.Second)
			first := r.svc.leaseOf(reviewer).epoch
			r.svc.treat = func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbClaim && n == 2 {
					return &treatment{delay: 3 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: first})}
				}
				return nil
			}
			r.svc.lose(nil)
			own := r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
			after(200 * time.Millisecond)
			r.svc.take(reviewer)
			if !byForce {
				receiptFree(r, reviewer)
			}
			asked := time.Now()
			tenureClaim(t, r, reviewer, byForce)
			after(time.Minute)
			calls := slices.DeleteFunc(append(r.svc.sent(native.RoleCallVerbClaim, reviewer), r.svc.sent(native.RoleCallVerbRead, reviewer)...), func(q request) bool { return q.At.Before(asked) })
			if len(calls) == 0 {
				t.Fatalf("by force %t: no call goes out for what the host has asked for", byForce)
			}
			for _, q := range calls {
				if d := q.At.Sub(own.At); d < 3*time.Second {
					t.Errorf("by force %t: a %s goes out %s after the older claim, whose answer comes after 3 seconds", byForce, q.Verb, d)
				}
			}
			if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
				t.Errorf("by force %t: the lease is %+v, want this process", byForce, l)
			}
		})
	}
}

func TestCase_K21_AnOlderRefusal(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		t.Run(fmt.Sprintf("by force %t", byForce), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				other := r.svc.take(reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: 3 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{
							Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
							Holder: &native.RoleLeaseHolder{Session: otherSession, ClientInstanceID: "other", HolderState: native.HolderLive}, HolderEpoch: other,
						})}
					}
					return nil
				}
				r.start(t)
				r.svc.await(native.RoleCallVerbClaim, reviewer, 1, 10*time.Millisecond)
				after(200 * time.Millisecond)
				r.svc.with(func() { r.svc.leases[reviewer].free = true })
				_ = r.Claim(reviewer, byForce)
				after(5 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the host has asked for a free role after the claim that was refused, and does not get it: %+v; it hears %q", l, r.host.heard(reviewer))
				}
			})
		})
	}
}

func TestCase_K21_AnOlderRefusalOfAHeldRole(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(3 * time.Second)
		other := r.svc.take(reviewer)
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				if q.Verb != native.RoleCallVerbClaim || n != 2 {
					return nil
				}
				return &treatment{delay: 2 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{
					Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
					Holder: &native.RoleLeaseHolder{Session: otherSession, ClientInstanceID: "other", HolderState: native.HolderLive}, HolderEpoch: other,
				})}
			}
		})
		r.svc.lose(nil)
		r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		after(100 * time.Millisecond)
		_ = r.Claim(reviewer, false)
		after(5 * time.Minute)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("the host has asked for a free role while the library's own claim was open, and does not get it: %+v; it hears %q", l, r.host.heard(reviewer))
		}
	})
}

func TestCase_K20_AClaimByForceGoesAgainUnderOtherRights(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.start(t)
		after(3 * time.Second)
		silent := true
		r.svc.treat = func(q request, _ int) *treatment {
			if silent && (q.Verb == native.RoleCallVerbClaim || q.Verb == native.RoleCallVerbRead) {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		_ = r.Claim(planner, true)
		after(3 * time.Second)
		r.SetRights(rights("narrow"))
		after(time.Minute)
		if heard := r.host.heard(planner); heard[len(heard)-1] != nativeclient.WordNotAllowed {
			t.Fatalf("the host hears %q, want not_allowed at last", heard)
		}
		r.svc.take(planner)
		r.svc.with(func() { silent = false })
		back := time.Now()
		r.SetRights(rights("other"))
		after(5 * time.Minute)
		claims := 0
		for _, c := range r.svc.sent(native.RoleCallVerbClaim, planner) {
			if c.At.Before(back) {
				continue
			}
			claims++
			if c.claim.Mode != native.RoleClaimModeSoft {
				t.Errorf("a claim goes out %s after the host has heard that it may not have the role", c.claim.Mode)
			}
		}
		if claims == 0 {
			t.Error("no claim goes out under the rights that see the role again")
		}
		tenureLostTo(t, r, planner, otherSession)
		if l := r.svc.leaseOf(planner); tenureMine(l) {
			t.Errorf("the role is taken from the session at work: %+v", l)
		}
	})
}

func TestAnOlderHeldBringsNoDeadEpochBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 2 {
				return &treatment{delay: 3 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: old})}
			}
			return nil
		}
		open := r.host.open(reviewer)
		r.svc.take(reviewer)
		r.host.answer(open[0], nativeclient.Handled)
		pushReconnect(r)
		after(time.Second)
		_ = r.Claim(reviewer, false)
		late := time.Now().Add(time.Second)
		after(5 * time.Minute)
		for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
			if q.At.After(late) && q.Epoch == old {
				t.Errorf("the mail is read under the epoch %d %s after a receipt of it was answered superseded", old, q.At.Sub(late))
			}
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordLost)
	})
}

func TestAnOlderHeldGivesTheRoleAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim && n == 1:
				return &treatment{delay: 3 * time.Second}
			case q.Verb == native.RoleCallVerbClaim:
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		r.svc.await(native.RoleCallVerbClaim, reviewer, 1, 10*time.Millisecond)
		after(time.Second)
		_ = r.Claim(reviewer, false)
		after(3 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		wantTexts(t, r, reviewer, "one")
	})
}

func TestCase_K21_AnOlderLookBeforeAClaimByForce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(3 * time.Second)
		first := r.svc.leaseOf(reviewer).epoch
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRead && n == 1 {
				return &treatment{delay: 3 * time.Second, answer: leaseAnswer(native.RoleLeaseRead{
					Result: native.LeaseResultLease, HolderEpoch: first,
					Holder: &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: myProcess, HolderState: native.HolderLive},
				})}
			}
			return nil
		}
		_ = r.Claim(reviewer, true)
		after(time.Second)
		taken := r.svc.take(reviewer)
		_ = r.Claim(reviewer, true)
		again := time.Now()
		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("the host has asked by force for a role that another session took, and does not get it: %+v; it hears %q", l, r.host.heard(reviewer))
		}
		if reads := r.svc.sent(native.RoleCallVerbRead, reviewer); len(reads) != 2 || reads[1].At.Before(again) {
			t.Errorf("the reads of the holder are %+v, want a second one for the second wish", reads)
		}
		if c := r.svc.nth(native.RoleCallVerbClaim, reviewer, 2).claim; c.IfEpoch == nil || *c.IfEpoch != taken {
			t.Errorf("the claim by force is %+v, want it on epoch %d, which the second read named", c, taken)
		}
	})
}

func TestCase_K21_ALossThatNobodyHasNoticed(t *testing.T) {
	t.Parallel()
	for _, looks := range []bool{false, true} {
		t.Run(fmt.Sprintf("a look is open %t", looks), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(3 * time.Second)
				other := r.svc.take(reviewer)
				if looks {
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.RoleCallVerbRead && n == 1 {
							return &treatment{delay: 3 * time.Second, answer: leaseAnswer(native.RoleLeaseRead{
								Result: native.LeaseResultLease, HolderEpoch: other,
								Holder: &native.RoleLeaseHolder{Session: otherSession, ClientInstanceID: "other", HolderState: native.HolderLive},
							})}
						}
						return nil
					}
					r.svc.await(native.RoleCallVerbRead, reviewer, 1, 100*time.Millisecond)
					after(500 * time.Millisecond)
				}
				r.svc.with(func() { r.svc.leases[reviewer].free = true })
				_ = r.Claim(reviewer, false)
				after(10 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the host has asked for a free role, and does not get it: %+v", l)
				}
				if heard := r.host.heard(reviewer); heard[len(heard)-1] != nativeclient.WordHeld {
					t.Errorf("the host hears %q, want held at last", heard)
				}
			})
		})
	}
}

func TestAnOlderLookStopsTheMailOfALostRole(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		for i := range 40 {
			r.svc.store(reviewer, fmt.Sprint("m", i))
		}
		r.start(t)
		after(10 * time.Second)
		r.svc.take(reviewer)
		_ = r.Claim(reviewer, true)
		after(3 * lag / 2)
		_ = r.Claim(reviewer, true)
		after(lag)
		given := len(r.host.texts(reviewer))
		for _, g := range r.host.open(reviewer)[:4] {
			r.host.answer(g, nativeclient.Handled)
		}
		after(lag / 2)
		if more := len(r.host.texts(reviewer)) - given; more > 0 {
			t.Errorf("a look has named another holder, and the host gets %d messages more", more)
		}
		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("the host has asked by force, and does not get the role: %+v", l)
		}
	})
}

func TestASecondLossNamesTheOtherHolder(t *testing.T) {
	t.Parallel()
	const third = "01a2a80a-e8ad-7241-9081-1218b905fdaf"
	refused := func(session string) []byte {
		return claimAnswer(native.RoleClaimAnswer{
			Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
			Holder: &native.RoleLeaseHolder{Session: session, ClientInstanceID: "other", HolderState: native.HolderLive}, HolderEpoch: 1001,
		})
	}
	for _, run := range []struct {
		name          string
		first, second []byte
		want          []string
	}{
		{"another one", refused(otherSession), refused(third), []string{third}},
		{"the same one", refused(otherSession), refused(otherSession), []string{otherSession}},
		{"none", refused(otherSession), claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther}), []string{""}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.take(reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb != native.RoleCallVerbClaim:
						return nil
					case n == 1:
						return &treatment{delay: 2 * time.Second, answer: run.first}
					}
					return &treatment{answer: run.second}
				}
				r.start(t)
				after(time.Second)
				_ = r.Claim(reviewer, false)
				after(time.Minute)
				if got := namesLost(r, reviewer); !slices.Equal(got, run.want) {
					t.Errorf("the host hears that the role is lost to %q, want %q", got, run.want)
				}
			})
		})
	}
}

func TestAnOlderLookGivesNoEpochForAClaimByForce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := r.svc.take(reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRead && n == 1 {
				return &treatment{delay: 3 * time.Second, answer: leaseAnswer(native.RoleLeaseRead{
					Result: native.LeaseResultLease, HolderEpoch: first,
					Holder: &native.RoleLeaseHolder{Session: otherSession, ClientInstanceID: "other", HolderState: native.HolderLive},
				})}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		_ = r.Claim(reviewer, true)
		after(time.Second)
		r.svc.take(reviewer)
		_ = r.Claim(reviewer, true)
		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Errorf("the host has asked by force after the role changed hands, and does not get it: %+v; it hears %q", l, r.host.heard(reviewer))
		}
	})
}

func TestNotAllowedFreesTheLeaseWhateverTheHostAsks(t *testing.T) {
	t.Parallel()
	const release, twice, waits, changes = "it gives the role up", "it claims twice", "it claims once more while the release waits", "it claims once more and gives the role up"
	for _, does := range []string{release, twice, waits, changes} {
		t.Run(does, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(13*time.Minute + 10*time.Second)
				looks, open := len(r.svc.sent(native.RoleCallVerbRead, reviewer)), false
				r.svc.with(func() {
					r.svc.treat = func(q request, n int) *treatment {
						switch q.Verb {
						case native.RoleCallVerbRead:
							if does == release && n == looks+1 {
								return &treatment{loseRequest: true}
							}
							return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})}
						case native.RoleCallVerbCatchup:
							return &treatment{delay: time.Second, answer: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed})}
						case native.RoleCallVerbClaim:
							return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})}
						case native.RoleCallVerbRelease:
							if (does == waits || does == changes) && !open {
								return &treatment{answer: unavailable(q.Verb, 5*time.Second)}
							}
						}
						return nil
					}
				})
				switch does {
				case release:
					r.svc.push(reviewer)
					after(500 * time.Millisecond)
					tenureClaim(t, r, reviewer, true)
					after(1500 * time.Millisecond)
					r.Release(reviewer)
				case twice:
					tenureClaim(t, r, reviewer, true)
					after(50 * time.Millisecond)
					tenureClaim(t, r, reviewer, true)
				case waits, changes:
					tenureClaim(t, r, reviewer, false)
					after(time.Second)
					tenureClaim(t, r, reviewer, false)
					if does == changes {
						after(lag)
						r.Release(reviewer)
					}
					r.svc.with(func() { open = true })
				}
				after(10 * time.Second)
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the session may not have the role, and keeps it: %+v", l)
				}
			})
		})
	}
}

func TestNotAllowedLooksForALeaseThatAnEarlierTryHasWon(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.start(t)
		after(20 * time.Second)
		first, claims := r.svc.leaseOf(planner).epoch, len(r.svc.sent(native.RoleCallVerbClaim, planner))
		r.svc.with(func() {
			delete(r.svc.leases, planner)
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb != native.RoleCallVerbClaim:
					return nil
				case n == claims+1:
					return &treatment{loseAnswer: true}
				}
				return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})}
			}
		})
		pushRaw(r, planner.Name, first)
		after(10 * time.Second)
		if l := r.svc.leaseOf(planner); l.epoch <= first || !l.free {
			t.Errorf("the lease is %+v ten seconds after the loss, want the one that the first try won, given up", l)
		}
	})
}

func TestALooksNotAllowedIsToldToTheHost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.start(t)
		after(20 * time.Second)
		r.Release(planner)
		after(time.Minute)
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbClaim {
					return &treatment{answer: unavailable(q.Verb, time.Minute)}
				}
				return nil
			}
		})
		r.SetRights(rights("narrow"))
		after(20 * time.Millisecond)
		tenureClaim(t, r, planner, false)
		after(3 * time.Minute)
		if heard := r.host.heard(planner); !slices.Contains(heard, nativeclient.WordNotAllowed) {
			t.Errorf("the host hears %q, want not_allowed from the look", heard)
		}
	})
}

func TestCase_K3_TheAnswerToItsOwnClaimIsLost(t *testing.T) {
	t.Parallel()
	lostClaim, lostAnswer := treatment{loseRequest: true}, treatment{loseAnswer: true}
	for name, claims := range map[string][]treatment{
		"once":                             {lostAnswer},
		"then the next claim":              {lostAnswer, lostClaim},
		"then the next answer":             {lostAnswer, lostAnswer},
		"then the next two claims":         {lostAnswer, lostClaim, lostClaim},
		"then the answers to the next two": {lostAnswer, lostAnswer, lostAnswer},
	} {
		for _, page := range []time.Duration{time.Millisecond, time.Second, 3 * time.Second} {
			for _, look := range []time.Duration{time.Millisecond, 4 * time.Second} {
				for _, mail := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s, superseded after %s, the read takes %s, mail waits %t", name, page, look, mail), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r := newRig(t, reviewer)
							r.host.answers = func(*given) *nativeclient.Answer { return nil }
							if mail {
								r.svc.store(reviewer, "one")
							}
							r.start(t)
							after(3 * time.Second)
							first := r.svc.leaseOf(reviewer).epoch
							r.svc.with(func() {
								delete(r.svc.leases, reviewer)
								r.svc.treat = func(q request, n int) *treatment {
									switch {
									case q.Verb == native.RoleCallVerbClaim && n >= 2 && n-2 < len(claims):
										return &claims[n-2]
									case q.Verb == native.RoleCallVerbCatchup && q.Epoch == first:
										return &treatment{delay: page}
									case q.Verb == native.RoleCallVerbRead:
										return &treatment{delay: look}
									}
									return nil
								}
							})
							r.svc.lose(nil)
							after(10 * time.Minute)
							if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= first {
								t.Errorf("the session has lost the role by its own claim: %+v", l)
							}
							wantHeard(t, r, reviewer, nativeclient.WordHeld)
						})
					})
				}
			}
		}
	}
}

func TestTheSameLossIsToldAgainOnlyForAWish(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		again bool
		freed bool
		heard []nativeclient.WordKind
	}{
		{"the host asks again, and gets the role", true, true, []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld}},
		{"the host asks again, and the other session keeps it", true, false, []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordLost}},
		{"the host does not ask again", false, false, []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordLost}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(10 * time.Second)
				r.svc.take(reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 2 {
						return &treatment{delay: 3 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{
							Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: r.svc.leases[reviewer].holder(),
						})}
					}
					return nil
				}
				_ = r.Claim(reviewer, false)
				after(100 * time.Millisecond)
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				after(300 * time.Millisecond)
				if run.again {
					_ = r.Claim(reviewer, false)
				}
				after(500 * time.Millisecond)
				r.svc.with(func() { r.svc.leases[reviewer].free = run.freed })
				after(5 * time.Minute)
				wantHeard(t, r, reviewer, run.heard...)
			})
		})
	}
}

func TestAHostThatAsksForAHeldRoleHearsHeldOnceMore(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		t.Run(fmt.Sprintf("by force %t", byForce), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				held := r.Status()[0].HeldSince
				_ = r.Claim(reviewer, byForce)
				after(time.Second)
				pushReconnect(r)
				after(time.Minute)
				wantTexts(t, r, reviewer, "one")
				if s := r.Status()[0]; !s.HeldSince.Equal(held) {
					t.Errorf("the role is held since %s, want %s as before the second claim", s.HeldSince, held)
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
			})
		})
	}
}

func TestNoLossIsToldBeforeAReadNamesTheHolder(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		for _, arrived := range []bool{false, true} {
			t.Run(fmt.Sprintf("by force %t, the claim arrives %t", byForce, arrived), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					const reads = 4 * time.Second
					r := newRig(t)
					r.svc.take(reviewer)
					r.start(t)
					after(time.Second)
					lost := true
					r.svc.with(func() {
						r.svc.treat = func(q request, _ int) *treatment {
							switch {
							case q.Verb == native.RoleCallVerbClaim && lost:
								return &treatment{loseRequest: !arrived, loseAnswer: arrived}
							case q.Verb == native.RoleCallVerbRead:
								return &treatment{delay: reads}
							}
							return nil
						}
					})
					_ = r.Claim(reviewer, byForce)
					r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
					after(2 * time.Second)
					r.Release(reviewer)
					r.svc.with(func() { lost = false })
					after(reads - 100*time.Millisecond)
					if words := r.host.heard(reviewer); len(words) != 0 {
						t.Errorf("the host hears %q, and nothing has said who holds the role", words)
					}
				})
			})
		}
	}
}

func TestALossOfARoleThatNobodyHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(3 * time.Second)
		old := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbRead {
					return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNoLease})}
				}
				return nil
			}
		})
		pushRaw(r, reviewer.Name, old)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		tenureLostTo(t, r, reviewer, "")
		after(10 * time.Minute)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
	})
}

func TestCase_K21_AnAnswerForAnEpochThatIsOver(t *testing.T) {
	t.Parallel()
	const taken, leasesLost, heardLater = "another session takes the role", "the leases are lost", "the leases are lost, which a read hears after the release"
	for _, how := range []string{taken, leasesLost, heardLater} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the host gives it up and claims it again %t", how, again), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					r.svc.store(reviewer, "one")
					r.start(t)
					after(3 * time.Second)
					first := r.svc.leaseOf(reviewer).epoch
					r.svc.with(func() {
						r.svc.treat = func(q request, n int) *treatment {
							switch {
							case q.Verb == native.RoleCallVerbClaim && n == 2:
								return &treatment{delay: 2 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: first})}
							case q.Verb == native.RoleCallVerbRead:
								return &treatment{delay: 500 * time.Millisecond}
							case q.Verb == native.RoleCallVerbReceipt && how == taken:
								return &treatment{delay: 200 * time.Millisecond}
							case q.Verb == native.RoleCallVerbCatchup && how == taken:
								return &treatment{delay: 3 * time.Second}
							case q.Verb == native.RoleCallVerbCatchup && how == heardLater:
								return &treatment{delay: 300 * time.Millisecond}
							}
							return nil
						}
					})
					r.svc.lose(nil)
					r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
					if how == taken {
						r.svc.take(reviewer)
					} else {
						r.svc.with(func() { delete(r.svc.leases, reviewer) })
					}
					after(150 * time.Millisecond)
					r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
					after(100 * time.Millisecond)
					if again {
						r.Release(reviewer)
					}
					after(250 * time.Millisecond)
					if again {
						_ = r.Claim(reviewer, false)
					}
					over := time.Now()
					if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); (n > 0) != (how != leasesLost) {
						t.Fatalf("%d receipts have gone out under the epoch that is over", n)
					}
					heard := len(r.host.heard(reviewer))
					after(5 * time.Minute)
					for _, verb := range []string{native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRelease} {
						for _, q := range r.svc.sent(verb, reviewer) {
							if q.At.After(over) && q.Epoch == first {
								t.Errorf("a %s goes out under the epoch that is over, %s later", verb, q.At.Sub(over))
							}
						}
					}
					held, l := slices.Contains(r.host.heard(reviewer)[heard:], nativeclient.WordHeld), r.svc.leaseOf(reviewer)
					if mine := tenureMine(l) && l.epoch != first; mine != (how != taken) || held != (mine && again) {
						t.Errorf("the lease is %+v, and the host hears %q", l, r.host.heard(reviewer))
					}
					if how == taken && again {
						wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
						tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
					}
				})
			})
		}
	}
}

func TestTheReceiptGoesBeforeTheReleaseUnderTheNextEpoch(t *testing.T) {
	t.Parallel()
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.host.answers = func(*given) *nativeclient.Answer { return nil }
			r.svc.store(reviewer, "one")
			r.start(t)
			after(3 * time.Second)
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			after(3 * time.Second)
			r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
			after(60 * time.Millisecond)
			r.Release(reviewer)
			after(700 * time.Millisecond)
			tenureClaim(t, r, reviewer, false)
			after(60 * time.Millisecond)
			r.Release(reviewer)
			after(time.Minute)
			if n := r.svc.unread(reviewer); n != 0 {
				t.Errorf("the next holder gets %d messages that the host has handled", n)
			}
			if l := r.svc.leaseOf(reviewer); !l.free {
				t.Errorf("the host has given the role up, and the session keeps it: %+v", l)
			}
		})
	}
}

func TestCase_K22(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		t.Run(fmt.Sprintf("the claim is by force %t", byForce), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						r.svc.grant(reviewer, mySession, myProcess)
						return &treatment{answer: unavailable(q.Verb, 30*time.Minute)}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, byForce)
				after(100 * time.Second)
				wantTexts(t, r, reviewer, "one")
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				readingUnread(t, r, reviewer, 0)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
				after(40 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n < 2 {
					t.Error("no claim follows once the wait is over, so the service does not know where to push")
				}
			})
		})
	}
	t.Run("the host claims beside a look without an answer", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.svc.treat = func(q request, _ int) *treatment {
				return &treatment{loseRequest: q.Verb == native.RoleCallVerbRead}
			}
			r.start(t)
			after(10 * time.Second)
			r.Release(reviewer)
			look := r.svc.await(native.RoleCallVerbRead, reviewer, 1, time.Second)
			after(time.Second)
			claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
			tenureClaim(t, r, reviewer, false)
			after(10 * time.Second)
			sent := r.svc.sent(native.RoleCallVerbClaim, reviewer)
			if len(sent) != claims+1 {
				t.Fatalf("%d claims go out, want one", len(sent)-claims)
			}
			pushWithin(t, "the claim goes after the look", sent[claims].At.Sub(look.At), time.Second, 5*time.Second+lag)
		})
	})
}

func TestCase_K22_TheHostLetsTheRoleGo(t *testing.T) {
	t.Parallel()
	for _, back := range []bool{false, true} {
		t.Run(fmt.Sprintf("it hands the role back %t", back), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbClaim {
						r.svc.grant(reviewer, mySession, myProcess)
						return &treatment{answer: unavailable(q.Verb, 30*time.Minute)}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, false)
				after(time.Second)
				if back {
					r.HandBack(reviewer)
				} else {
					r.Release(reviewer)
				}
				after(time.Second)
				if l := r.svc.leaseOf(reviewer); l.free == back || l.handedBack != back {
					t.Errorf("a second after the host let the role go the lease is %+v, want it given up as the host said", l)
				}
			})
		})
	}
}

func heldBy(session string) []byte {
	return claimAnswer(native.RoleClaimAnswer{
		Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, HolderEpoch: 4,
		Holder: &native.RoleLeaseHolder{Session: session, ClientInstanceID: "other", HolderState: native.HolderLive},
	})
}

func namesLost(r *rig, role nativeclient.Role) (names []string) {
	for _, w := range wordsOf(r, role, nativeclient.WordLost) {
		if w.Holder == nil {
			names = append(names, "")
		} else {
			names = append(names, w.Holder.Session)
		}
	}
	return names
}

func TestARefusalOlderThanALookSaysNothingOfTheHolder(t *testing.T) {
	t.Parallel()
	const third = "01a2a80a-e8ad-7241-9081-1218b905bbb0"
	for name, run := range map[string]struct {
		taken, looksInVain bool
		want               []string
	}{
		"the look names another session":               {taken: true, want: []string{third}},
		"the look finds no lease":                      {taken: true, looksInVain: true, want: []string{"", otherSession}},
		"a page finds no lease, and nobody has looked": {want: []string{otherSession}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(15 * time.Second)
				claims, epoch := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)), r.svc.leaseOf(reviewer).epoch
				r.svc.with(func() {
					r.svc.treat = func(q request, n int) *treatment {
						switch {
						case q.Verb == native.RoleCallVerbClaim && n == claims+1:
							return &treatment{delay: 3 * time.Second, answer: heldBy(otherSession)}
						case q.Verb == native.RoleCallVerbRead && run.looksInVain:
							delete(r.svc.leases, reviewer)
						}
						return nil
					}
				})
				tenureClaim(t, r, reviewer, false)
				after(10 * time.Millisecond)
				r.svc.with(func() {
					delete(r.svc.leases, reviewer)
					if run.taken {
						r.svc.grant(reviewer, third, "third")
					}
				})
				pushRaw(r, reviewer.Name, epoch)
				after(20 * time.Second)
				if names := namesLost(r, reviewer); !slices.Equal(names, run.want) {
					t.Errorf("the host hears lost with %q, want %q", names, run.want)
				}
				after(3 * time.Minute)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, claims+1)
				if l := r.svc.leaseOf(reviewer); tenureMine(l) {
					t.Errorf("the lease is %+v, want none of this session", l)
				}
			})
		})
	}
}

func TestARefusalOlderThanANewerClaimTakesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		r.SetRights(rights("other"))
		after(75100 * time.Millisecond)
		r.svc.take(reviewer)
		claims, silent, isForced := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)), true, false
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbRead && silent:
					return &treatment{loseRequest: true}
				case q.Verb != native.RoleCallVerbClaim || isForced:
				case q.claim.Mode == native.RoleClaimModeHard:
					isForced = true
				case n == claims+1:
					return &treatment{delay: 5500 * time.Millisecond, answer: heldBy(otherSession)}
				default:
					return &treatment{loseRequest: true}
				}
				return nil
			}
		})
		tenureClaim(t, r, reviewer, true)
		r.svc.await(native.RoleCallVerbClaim, reviewer, claims+1, 10*time.Millisecond)
		r.svc.with(func() { silent = false })
		after(3 * time.Minute)
		sent := r.svc.sent(native.RoleCallVerbClaim, reviewer)[claims:]
		forced := slices.IndexFunc(sent, func(q request) bool { return q.claim.Mode == native.RoleClaimModeHard })
		if forced < 1 || sent[forced].At.Sub(sent[0].At) > 5500*time.Millisecond {
			t.Fatalf("the claims are %+v, want the renewal and then one by force before it is refused", sent)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
		if lost := wordsOf(r, reviewer, nativeclient.WordLost); len(lost) == 1 && lost[0].At.After(sent[forced].At) {
			t.Error("the refusal of the renewal takes the role from the newer claim")
		}
	})
}

func TestTheServicesWaitForTheLastClaimHolds(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct{ firstWins, gaveUp bool }{
		"the first claim has no answer":            {false, false},
		"the first claim is answered in between":   {true, false},
		"the host has given the role up meanwhile": {false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1 && run.firstWins:
						l := r.svc.grant(reviewer, mySession, myProcess)
						return &treatment{delay: 8 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: l.epoch})}
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &treatment{loseRequest: true}
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &treatment{delay: 4 * time.Second, answer: unavailable(q.Verb, time.Minute)}
					}
					return nil
				}
				r.start(t)
				begun := time.Now()
				tenureClaim(t, r, reviewer, false)
				after(7 * time.Second)
				if run.gaveUp {
					r.Release(reviewer)
				}
				after(8 * time.Second)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
				tenureClaim(t, r, reviewer, false)
				after(3 * time.Minute)
				pushWithin(t, "the claim after the service's wait goes", r.svc.nth(native.RoleCallVerbClaim, reviewer, 3).At.Sub(begun), 69*time.Second, 86*time.Second)
			})
		})
	}
}

func TestALateLookThatNamesTheNextHolderEndsTheHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		begun, looks := time.Now(), 0
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				if looks++; looks == 1 {
					return &treatment{delay: 14 * time.Second}
				}
			}
			return nil
		}
		r.start(t)
		after(78 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		after(6 * time.Second)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		tenureClaim(t, r, reviewer, false)
		after(time.Until(begun.Add(91 * time.Second)))
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
		if looks < 2 {
			t.Fatalf("%d looks have gone, want the heartbeat's to overtake the first", looks)
		}
		r.svc.take(reviewer)
		after(3 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld, nativeclient.WordLost)
	})
}

func TestTheAnswerToAClaimCountsAfterItsRepeatHasGone(t *testing.T) {
	t.Parallel()
	for _, slow := range []time.Duration{8 * time.Second, 10 * time.Minute} {
		for _, releases := range []bool{false, true} {
			t.Run(fmt.Sprintf("the answer takes %s, the host has released the role %t", slow, releases), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.svc.store(reviewer, "one")
					r.svc.treat = func(q request, n int) *treatment {
						switch {
						case q.Verb == native.RoleCallVerbClaim && n == 1:
							l := r.svc.grant(reviewer, mySession, myProcess)
							return &treatment{delay: slow, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: l.epoch})}
						case q.Verb == native.RoleCallVerbClaim, q.Verb == native.RoleCallVerbRead:
							return &treatment{loseRequest: true}
						}
						return nil
					}
					r.start(t)
					tenureClaim(t, r, reviewer, false)
					after(7 * time.Second)
					tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
					after(slow - 8*time.Second)
					epoch := r.svc.leaseOf(reviewer).epoch
					if releases {
						r.Release(reviewer)
					}
					after(2 * time.Second)
					if releases {
						after(5 * time.Second)
						tenureReleased(t, r, reviewer, epoch)
						answered := r.svc.nth(native.RoleCallVerbClaim, reviewer, 1).At.Add(slow + 2*lag)
						pushWithin(t, "the release goes after the late answer", r.svc.nth(native.RoleCallVerbRelease, reviewer, 1).At.Sub(answered), 0, 5*time.Second)
						if l := r.svc.leaseOf(reviewer); !l.free {
							t.Errorf("the late answer left the released role held: %+v", l)
						}
						return
					}
					want := []nativeclient.WordKind{nativeclient.WordHeld}
					if slow > 2*time.Minute {
						want = []nativeclient.WordKind{nativeclient.WordStill, nativeclient.WordHeld, nativeclient.WordMoves}
					}
					wantHeard(t, r, reviewer, want...)
					wantTexts(t, r, reviewer, "one")
				})
			})
		}
	}
}

func TestTheReleaseOfALateEpochGoesUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	for _, arrives := range []bool{false, true} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("the first release arrives %t, the host claims again %t", arrives, again), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.svc.store(reviewer, "one")
					slow := []time.Duration{8 * time.Second, 5 * time.Second}
					r.svc.treat = func(q request, n int) *treatment {
						switch {
						case q.Verb == native.RoleCallVerbClaim && n <= len(slow):
							return &treatment{delay: slow[n-1], answer: r.svc.serve(q)}
						case q.Verb == native.RoleCallVerbRelease && n == 1:
							return &treatment{loseRequest: !arrives, loseAnswer: true}
						case q.Verb == native.RoleCallVerbRead:
							return &treatment{loseRequest: true}
						}
						return nil
					}
					r.start(t)
					tenureClaim(t, r, reviewer, false)
					after(7 * time.Second)
					late := r.svc.leaseOf(reviewer).epoch
					r.Release(reviewer)
					after(5*time.Second + lag)
					tenureReleased(t, r, reviewer, late)
					if again {
						tenureClaim(t, r, reviewer, false)
					}
					after(3 * time.Second)
					wantHeard(t, r, reviewer)
					tenureReleased(t, r, reviewer, late)
					tenureCount(t, r, native.RoleCallVerbClaim, reviewer, len(slow))

					after(time.Minute)
					tenureReleased(t, r, reviewer, late, late)
					first, second := r.svc.nth(native.RoleCallVerbRelease, reviewer, 1), r.svc.nth(native.RoleCallVerbRelease, reviewer, 2)
					pushWithin(t, "the release goes again", second.At.Sub(first.At), 5*time.Second, 6250*time.Millisecond+4*lag)
					l := r.svc.leaseOf(reviewer)
					if !again {
						if !l.free {
							t.Errorf("the late epoch stays with the session: %+v", l)
						}
						wantHeard(t, r, reviewer)
						wantTexts(t, r, reviewer)
						return
					}
					if !tenureMine(l) || l.epoch <= late {
						t.Errorf("the lease is %+v, want this process with an epoch above %d", l, late)
					}
					claim := r.svc.nth(native.RoleCallVerbClaim, reviewer, len(slow)+1)
					pushWithin(t, "the claim goes after the answer to the release", claim.At.Sub(second.At), 2*lag, 5*time.Second+2*lag)
					wantHeard(t, r, reviewer, nativeclient.WordHeld)
					wantTexts(t, r, reviewer, "one")
				})
			})
		}
	}
}

func TestARenewalDoesNotBringBackAnEpochThatIsBeingReleased(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		r.SetRights(rights("other"))
		after(85 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbRead, q.Verb == native.RoleCallVerbRelease && n == 1:
					return &treatment{loseRequest: true}
				case q.Verb == native.RoleCallVerbClaim && n == 3:
					return &treatment{delay: time.Second, answer: r.svc.serve(q)}
				}
				return nil
			}
		})
		tenureClaim(t, r, reviewer, true)
		r.svc.await(native.RoleCallVerbClaim, reviewer, 3, time.Millisecond)
		r.Release(reviewer)
		r.svc.await(native.RoleCallVerbRelease, reviewer, 1, time.Millisecond)
		before := len(r.host.heard(reviewer))
		tenureClaim(t, r, reviewer, false)
		after(2 * time.Second)
		if words := r.host.heard(reviewer)[before:]; len(words) != 0 {
			t.Errorf("the host hears %q while the epoch %d is being released", words, epoch)
		}
		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.epoch <= epoch {
			t.Errorf("the lease is %+v, want this process with an epoch above %d", l, epoch)
		}
		if words := r.host.heard(reviewer)[before:]; !slices.Equal(words, []nativeclient.WordKind{nativeclient.WordHeld}) {
			t.Errorf("the host hears %q of the new hold, want one held", words)
		}
	})
}

func TestALookDoesNotBringBackAnEpochThatIsBeingReleased(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.config.Times.Heartbeat = 20 * time.Second
		silent := true
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: silent && q.Verb == native.RoleCallVerbRelease}
		}
		r.start(t)
		after(10 * time.Second)
		epoch := r.svc.leaseOf(planner).epoch
		r.SetRights(rights("narrow"))
		after(2 * time.Second)
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed)
		looks := len(r.svc.sent(native.RoleCallVerbRead, planner))
		r.SetRights(rights("full"))
		after(25 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbRead, planner)); n == looks {
			t.Fatal("no look goes beside the release")
		}
		wantHeld(t, r, planner, epoch)
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed)
		r.svc.with(func() { silent = false })
		after(time.Minute)
		if l := r.svc.leaseOf(planner); !tenureMine(l) || l.epoch <= epoch {
			t.Errorf("the lease is %+v, want this process with an epoch above %d", l, epoch)
		}
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed, nativeclient.WordHeld)
	})
}

func TestAClaimForAWordOfTheHostMakesNoLaterOneWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(3 * time.Second)
		loses := func() {
			epoch := r.svc.leaseOf(reviewer).epoch
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			pushRaw(r, reviewer.Name, epoch)
		}
		loses()
		after(10 * time.Second)
		loses()
		after(time.Second)
		tenureClaim(t, r, reviewer, false)
		after(53 * time.Second)
		n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		lost := time.Now()
		loses()
		claim := r.svc.await(native.RoleCallVerbClaim, reviewer, n+1, 10*time.Millisecond)
		pushWithin(t, "the last claim of the library's own is a minute old, and the next one waits", claim.At.Sub(lost), 0, time.Second)
	})
}

func TestTheHostHearsNoLossOfARoleThatItHasLetGo(t *testing.T) {
	t.Parallel()
	for _, handsBack := range []bool{false, true} {
		t.Run(fmt.Sprintf("hands back %t", handsBack), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &treatment{delay: time.Second}
					case q.Verb == native.RoleCallVerbRelease && n == 1:
						return &treatment{loseAnswer: true}
					case q.Verb == native.RoleCallVerbRelease:
						return &treatment{delay: 200 * time.Millisecond}
					}
					return nil
				}
				r.start(t)
				after(500 * time.Millisecond)
				if handsBack {
					r.HandBack(reviewer)
				} else {
					r.Release(reviewer)
				}
				after(2 * time.Second)
				tenureClaim(t, r, reviewer, false)
				after(time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the host has claimed the role again, and the lease is %+v", l)
				}
			})
		})
	}
}

func TestCase_K22_TheHostAsksWhoHasTheRole(t *testing.T) {
	t.Parallel()
	for _, later := range []time.Duration{time.Second, 20 * time.Second} {
		t.Run(fmt.Sprintf("%s after the claim", later), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbClaim {
						r.svc.grant(reviewer, mySession, myProcess)
						return &treatment{answer: unavailable(q.Verb, 30*time.Minute)}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, false)
				after(later)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 0)
				tenureClaim(t, r, reviewer, true)
				synctest.Wait()
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
				after(time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				wantTexts(t, r, reviewer, "one")
				readingUnread(t, r, reviewer, 0)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
			})
		})
	}
}

func TestCase_K22_TheHostAsksWhileAMessageIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "one")
		r.start(t)
		after(10 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.Release(reviewer)
		after(time.Second)
		tenureCount(t, r, native.RoleCallVerbRelease, reviewer, 0)
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 0)
		tenureClaim(t, r, reviewer, true)
		synctest.Wait()
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
		after(time.Minute)
		tenureCount(t, r, native.RoleCallVerbRelease, reviewer, 0)
		wantHeld(t, r, reviewer, epoch)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(time.Second)
		wantTexts(t, r, reviewer, "one")
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_K22_TheHostClaimsWhileTheLookWaitsForItsNextTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbRead}
		}
		r.start(t)
		after(10 * time.Second)
		r.Release(reviewer)
		r.svc.await(native.RoleCallVerbRead, reviewer, 2, time.Second)
		after(6 * time.Second)
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		asked := time.Now()
		tenureClaim(t, r, reviewer, false)
		after(time.Millisecond)
		claim := r.svc.nth(native.RoleCallVerbClaim, reviewer, claims+1)
		pushWithin(t, "the claim goes while the look waits", claim.At.Sub(asked), 0, time.Millisecond)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
	})
}

func TestALossIsToldAgainOnlyWhenTheWishEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbClaim && n == 2 {
					return &treatment{delay: 3 * time.Second}
				}
				if q.Verb == native.RoleCallVerbClaim {
					return &treatment{delay: time.Second}
				}
				return nil
			}
		})
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		tenureClaim(t, r, reviewer, false)
		after(2200 * time.Millisecond)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		after(2 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordLost)
	})
}

func TestALateClaimCountsOnlyForTheHoldThatIsStillWantedAndAllowed(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"the host asks again", "the host releases and asks again", "not allowed", "the session ends"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						l := r.svc.grant(reviewer, mySession, myProcess)
						return &treatment{delay: 8 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: l.epoch})}
					case q.Verb == native.RoleCallVerbClaim && n == 2 && how == "not allowed":
						return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})}
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &treatment{loseRequest: true}
					case q.Verb == native.RoleCallVerbRead:
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				tenureClaim(t, r, reviewer, false)
				after(7 * time.Second)
				epoch := r.svc.leaseOf(reviewer).epoch
				switch how {
				case "the host asks again":
					tenureClaim(t, r, reviewer, false)
				case "the host releases and asks again":
					r.Release(reviewer)
					tenureClaim(t, r, reviewer, false)
				case "the session ends":
					r.Close()
				}
				after(6 * time.Second)
				switch how {
				case "not allowed":
					wantHeard(t, r, reviewer, nativeclient.WordNotAllowed)
					wantTexts(t, r, reviewer)
					tenureReleased(t, r, reviewer, epoch)
				case "the session ends":
					wantHeard(t, r, reviewer)
					wantTexts(t, r, reviewer)
					tenureReleased(t, r, reviewer)
				default:
					wantHeard(t, r, reviewer, nativeclient.WordHeld)
					wantTexts(t, r, reviewer, "one")
					tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
				}
			})
		})
	}
}

func TestALateClaimDoesNotReviveAnEpochBelowTheOneALookNamed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.config.Times.Heartbeat = time.Second
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim && n == 1:
				l := r.svc.grant(reviewer, mySession, myProcess)
				return &treatment{delay: 8 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: l.epoch})}
			case q.Verb == native.RoleCallVerbClaim:
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		r.svc.take(reviewer)
		r.Release(reviewer)
		after(6 * time.Second)
		tenureClaim(t, r, reviewer, false)
		after(3 * time.Second)
		wantHeard(t, r, reviewer)
		tenureReleased(t, r, reviewer)
	})
}

func TestTheHostHearsOfALossAfterItHadLetTheRoleGoAndTakenItBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		r.Release(reviewer)
		after(5 * time.Second)
		tenureClaim(t, r, reviewer, false)
		after(10 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				switch q.Verb {
				case native.RoleCallVerbClaim:
					return &treatment{delay: 2 * time.Second}
				case native.RoleCallVerbRead:
					return &treatment{loseRequest: true}
				}
				return nil
			}
		})
		r.svc.take(reviewer)
		r.SetRights(rights("other"))
		after(time.Second)
		tenureClaim(t, r, reviewer, false)
		after(1500 * time.Millisecond)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld, nativeclient.WordLost)
	})
}

func TestALateLookNamesTheNextHolderAfterARefusedClaim(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		begun, looks := time.Now(), 0
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				if looks++; looks == 1 {
					return &treatment{delay: 14 * time.Second}
				}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		after(6 * time.Second)
		tenureClaim(t, r, reviewer, false)
		after(2 * time.Second)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		tenureClaim(t, r, reviewer, false)
		after(2 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordLost, nativeclient.WordHeld)
		r.svc.take(reviewer)
		after(time.Until(begun.Add(26 * time.Second)))
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordLost, nativeclient.WordHeld, nativeclient.WordLost)
	})
}

func TestALaterLookNamesNoHolderOfALowerEpoch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const third = "01a2a80a-e8ad-7241-9081-1218b905bbb0"
		r := newRig(t, reviewer)
		begun, looks := time.Now(), 0
		at := func(s int) { after(time.Until(begun.Add(time.Duration(s) * time.Second))) }
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb != native.RoleCallVerbRead {
				return nil
			}
			switch looks++; looks {
			case 1:
				return &treatment{delay: 14 * time.Second}
			case 2:
				return &treatment{delay: 4500 * time.Millisecond, answer: r.svc.serve(q)}
			}
			return nil
		}
		r.start(t)
		at(78)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		at(84)
		tenureClaim(t, r, reviewer, false)
		at(91)
		if looks != 2 {
			t.Fatalf("%d looks have gone, want the heartbeat's beside the one after the loss", looks)
		}
		r.svc.with(func() { r.svc.grant(reviewer, third, "third") })
		at(100)
		if names, want := namesLost(r, reviewer), []string{"", otherSession, third}; !slices.Equal(names, want) {
			t.Errorf("the host hears lost with %q, want %q: the later look names the holder of the epoch before", names, want)
		}
	})
}

func TestTheLastTryOfAClaimIsAnsweredAfterAnEarlierOneWasHeld(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("the last try is answered %t", answered), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &treatment{delay: 8 * time.Second, answer: r.svc.serve(q)}
					case q.Verb == native.RoleCallVerbClaim && n == 3:
						return &treatment{delay: 4 * time.Second, loseAnswer: !answered}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				tenureClaim(t, r, reviewer, false)
				after(3 * time.Second)
				r.svc.take(reviewer)
				after(12 * time.Second)
				want := []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordHeld}
				if answered {
					want = append(want, nativeclient.WordLost)
				}
				wantHeard(t, r, reviewer, want...)
				after(time.Minute - 25*time.Second)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
			})
		})
	}
}

func TestTheLastTrysNamedWaitIsToldWhenTheRoleStandsStill(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("the first try is answered %t", answered), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &treatment{delay: 8 * time.Second, loseAnswer: !answered, answer: r.svc.serve(q)}
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &treatment{delay: 4 * time.Second, answer: unavailable(q.Verb, 30*time.Minute)}
					}
					return nil
				}
				r.start(t)
				begun := time.Now()
				tenureClaim(t, r, reviewer, false)
				after(15 * time.Second)
				r.Release(reviewer)
				after(3 * time.Second)
				tenureClaim(t, r, reviewer, false)
				after(time.Until(begun.Add(150 * time.Second)))
				if n := len(wordsOf(r, reviewer, nativeclient.WordStill)); n != 1 {
					t.Errorf("the claim waits for 30 minutes, and in 150 seconds the host heard %d times that the role stands still, want once", n)
				}
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
			})
		})
	}
}

func TestARefusalFromBeforeAHoldSaysNothingOfIt(t *testing.T) {
	t.Parallel()
	refused := treatment{delay: 4 * time.Second, answer: heldBy(otherSession)}
	for name, run := range map[string]struct {
		first, last treatment
		again       bool
	}{
		"the last try is refused":                        {first: treatment{delay: 8 * time.Second}, last: refused},
		"the first try is refused":                       {first: treatment{delay: 12 * time.Second, answer: heldBy(otherSession)}, last: treatment{delay: 3 * time.Second}},
		"the host claims again, and that one is refused": {first: treatment{delay: 8 * time.Second}, last: refused, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.take(reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &run.first
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &run.last
					}
					return nil
				}
				r.start(t)
				tenureClaim(t, r, reviewer, false)
				after(time.Second)
				if run.again {
					tenureClaim(t, r, reviewer, false)
				}
				after(6 * time.Second)
				r.svc.with(func() { r.svc.leases[reviewer].free = true })
				after(time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the lease is %+v, want the hold that the host heard of", l)
				}
				got, want := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)), 2
				if run.again {
					got, want = got+len(r.svc.sent(native.RoleCallVerbRead, reviewer)), 3
				}
				if got != want {
					t.Errorf("%d calls ask for the role, want %d: two claims, and one more claim or look behind a refusal that comes after the hold", got, want)
				}
				tenureReleased(t, r, reviewer)
			})
		})
	}
}

func TestAnEarlierTrysHoldServesWhatTheHostWantsByThen(t *testing.T) {
	t.Parallel()
	for _, asksAgain := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host claims again after the loss %t", asksAgain), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 1:
						return &treatment{delay: 12 * time.Second, answer: r.svc.serve(q)}
					case q.Verb == native.RoleCallVerbClaim && n == 3:
						return &treatment{delay: 20 * time.Second}
					}
					return nil
				}
				r.start(t)
				tenureClaim(t, r, reviewer, false)
				after(3 * time.Second)
				first := r.svc.leaseOf(reviewer).epoch
				r.svc.take(reviewer)
				after(5 * time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordLost)
				if asksAgain {
					tenureClaim(t, r, reviewer, false)
				}
				after(7 * time.Second)
				if asksAgain {
					wantHeard(t, r, reviewer, nativeclient.WordLost, nativeclient.WordHeld, nativeclient.WordLost)
					return
				}
				wantHeard(t, r, reviewer, nativeclient.WordLost)
				tenureReleased(t, r, reviewer, first)
			})
		})
	}
}

func TestAHoldThatALaterRefusalDoubtsIsLookedAtOnce(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		claim treatment
		hears time.Duration
	}{
		"the host's new claim is told to wait":   {treatment{answer: unavailable(native.RoleCallVerbClaim, 30*time.Minute)}, 4200*time.Millisecond + 2*lag},
		"the host's new claim has no answer yet": {treatment{delay: 20 * time.Second}, 5*time.Second + 2*lag},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.host.answers = nil
				for i := range 17 {
					r.svc.store(reviewer, fmt.Sprint(i))
				}
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						r.svc.grant(reviewer, mySession, myProcess)
						return &treatment{delay: 12 * time.Second, answer: r.svc.serve(q)}
					case q.Verb == native.RoleCallVerbClaim && n == 4:
						return &run.claim
					case q.Verb == native.RoleCallVerbCatchup && n > 1:
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				tenureClaim(t, r, reviewer, false)
				after(10 * time.Second)
				if n := len(r.host.open(reviewer)); n != 16 {
					t.Fatalf("%d calls of the role are open, want the host's row full", n)
				}
				tenureClaim(t, r, reviewer, false)
				after(3 * time.Second)
				r.svc.take(reviewer)
				after(5 * time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				tenureClaim(t, r, reviewer, false)
				after(run.hears + time.Millisecond)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld, nativeclient.WordLost)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
			})
		})
	}
}

func TestARefusedEarlierTryEndsTheEpochThatItsClaimWasMadeUnder(t *testing.T) {
	t.Parallel()
	held := func(r *rig, q request) treatment { return treatment{delay: 9 * time.Second, answer: r.svc.serve(q)} }
	for name, last := range map[string]func(*rig, request) treatment{
		"the last try is held, and its answer comes later":  held,
		"the last try is held, and its answer comes before": func(*rig, request) treatment { return treatment{} },
		"the last try is told to wait": func(_ *rig, q request) treatment {
			return treatment{answer: unavailable(q.Verb, 30*time.Minute)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &treatment{delay: 12 * time.Second}
					case q.Verb == native.RoleCallVerbClaim && n == 3:
						how := last(r, q)
						return &how
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				tenureClaim(t, r, reviewer, false)
				after(8 * time.Second)
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
				r.svc.take(reviewer)
				heard := []nativeclient.WordKind{nativeclient.WordHeld}
				if name == "the last try is held, and its answer comes before" {
					heard = append(heard, nativeclient.WordHeld)
				}
				after(4*time.Second + lag)
				wantHeard(t, r, reviewer, heard...)
				heard = append(heard, nativeclient.WordLost)
				after(3 * lag)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
				wantHeard(t, r, reviewer, heard...)
				after(20 * time.Second)
				wantHeard(t, r, reviewer, heard...)
				if name == "the last try is told to wait" {
					after(28 * time.Minute)
				}
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
			})
		})
	}
}

func TestANotAllowedForAnEarlierTryEndsTheClaim(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim && n == 1:
				return &treatment{delay: 8 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})}
			case q.Verb == native.RoleCallVerbClaim && n == 2:
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		tenureClaim(t, r, reviewer, false)
		after(9 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordNotAllowed)
		after(3 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordNotAllowed)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
	})
}

func TestARefusedEarlierTryLeavesTheRepeatsHoldAlone(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("the refusal is lost %t", lost), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 2:
						return &treatment{delay: 8 * time.Second, loseAnswer: lost, answer: r.svc.serve(q)}
					case q.Verb == native.RoleCallVerbClaim && n == 3:
						return &treatment{delay: 5 * time.Second, answer: r.svc.serve(q)}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				epoch := r.svc.leaseOf(reviewer).epoch
				r.svc.take(reviewer)
				pushRaw(r, reviewer.Name, epoch)
				after(10 * time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
				tenureClaim(t, r, reviewer, false)
				after(3 * time.Second)
				r.svc.with(func() { r.svc.leases[reviewer].free = true })
				after(12 * time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the lease is %+v, want the repeat's hold", l)
				}
				tenureReleased(t, r, reviewer)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
			})
		})
	}
}

func TestALookFromBeforeARefusalNamesOnlyAHolderOfAHigherEpoch(t *testing.T) {
	t.Parallel()
	const third, fourth = "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0"
	for name, run := range map[string]struct {
		slow, lost bool
		want       []string
	}{
		"the look names the holder that was known": {want: []string{"", third}},
		"the look has no answer":                   {lost: true, want: []string{"", third}},
		"the look names a holder after that":       {slow: true, want: []string{"", third, fourth}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				begun := time.Now()
				at := func(s int) { after(time.Until(begun.Add(time.Duration(s) * time.Second))) }
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb != native.RoleCallVerbRead || n > 1 {
						return nil
					}
					how := treatment{delay: 20 * time.Second, loseAnswer: run.lost}
					if !run.slow {
						how.answer = r.svc.serve(q)
					}
					return &how
				}
				r.start(t)
				at(78)
				epoch := r.svc.leaseOf(reviewer).epoch
				r.svc.take(reviewer)
				pushRaw(r, reviewer.Name, epoch)
				at(91)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 3)
				r.svc.with(func() { r.svc.grant(reviewer, third, "third") })
				at(92)
				tenureClaim(t, r, reviewer, false)
				at(95)
				r.svc.with(func() { r.svc.grant(reviewer, fourth, "fourth") })
				at(100)
				if names := namesLost(r, reviewer); !slices.Equal(names, run.want) {
					t.Errorf("the host hears lost with %q, want %q", names, run.want)
				}
			})
		})
	}
}

func TestARefusalBesideAHoldThatALookFoundLeavesNoClaimForLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.config.Times.Heartbeat = 10 * time.Second
		r.svc.take(reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim && n == 1:
				return &treatment{delay: 8 * time.Second, loseAnswer: true}
			case q.Verb == native.RoleCallVerbClaim && n == 2:
				return &treatment{delay: 9 * time.Second, answer: r.svc.serve(q)}
			}
			return nil
		}
		r.start(t)
		tenureClaim(t, r, reviewer, false)
		after(7 * time.Second)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		after(9 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		r.svc.lose(nil)
		after(time.Minute)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
	})
}

func TestALookBeforeAClaimByForceBringsBackNoEpochThatIsOver(t *testing.T) {
	t.Parallel()
	const refused, wins, pages = "an older claim is refused", "an older claim wins a new epoch", "a page finds no lease"
	for _, how := range []string{refused, wins, pages} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				begun := time.Now()
				at := func(ms int) { after(time.Until(begun.Add(time.Duration(ms) * time.Millisecond))) }
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbClaim && n == 2 && how != pages:
						return &treatment{delay: 6 * time.Second}
					case q.Verb == native.RoleCallVerbRead && n == 1:
						return &treatment{delay: 3 * time.Second, answer: r.svc.serve(q)}
					}
					return nil
				}
				r.host.busy = func(w nativeclient.Word) {
					if l := r.svc.leaseOf(reviewer); w.Kind == nativeclient.WordHeld && !tenureMine(l) {
						t.Errorf("after %s the host hears that the role is held, and the lease is %+v", time.Since(begun), l)
					}
				}
				r.start(t)
				at(10000)
				epoch := r.svc.leaseOf(reviewer).epoch
				if how != pages {
					tenureClaim(t, r, reviewer, false)
				}
				at(14000)
				tenureClaim(t, r, reviewer, true)
				at(15500)
				tenureCount(t, r, native.RoleCallVerbRead, reviewer, 1)
				if how != refused {
					r.svc.with(func() { delete(r.svc.leases, reviewer) })
				}
				if how == pages {
					pushRaw(r, reviewer.Name, epoch)
				}
				if how != refused {
					at(16500)
				}
				theirs := r.svc.take(reviewer)
				at(25000)
				last := r.svc.last(native.RoleCallVerbClaim, reviewer)
				if last.claim.Mode != native.RoleClaimModeHard || last.claim.IfEpoch == nil || *last.claim.IfEpoch != theirs {
					t.Errorf("the last claim is %s, want one by force that names the epoch %d", last.Body, theirs)
				}
				wantHeld(t, r, reviewer, theirs+1)
			})
		})
	}
}

func TestAWishThatNoCallServesEndsWithTheKnownHolder(t *testing.T) {
	t.Parallel()
	const third = "01a2a80a-e8ad-7241-9081-1218b905bbb0"
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		begun := time.Now()
		at := func(ms int) { after(time.Until(begun.Add(10*time.Second + time.Duration(ms)*time.Millisecond))) }
		early, hasAsked := 0, false
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				if n > 1 && !hasAsked {
					early++
					return &treatment{loseRequest: true}
				}
				n -= early
			}
			switch {
			case q.Verb == native.RoleCallVerbRead && n == 1:
				return &treatment{delay: 12400 * time.Millisecond}
			case q.Verb == native.RoleCallVerbClaim && n == 2:
				return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther})}
			case q.Verb == native.RoleCallVerbClaim && n == 3:
				return &treatment{loseRequest: true}
			case q.Verb == native.RoleCallVerbRead && n == 3:
				return &treatment{delay: 3 * time.Second, answer: r.svc.serve(q)}
			}
			return nil
		}
		r.start(t)
		at(0)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		at(5500)
		r.svc.with(func() { delete(r.svc.leases, reviewer); hasAsked = true })
		tenureClaim(t, r, reviewer, true)
		at(8000)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
		r.svc.take(reviewer)
		at(12100)
		tenureCount(t, r, native.RoleCallVerbRead, reviewer, 3+early)
		r.svc.with(func() { r.svc.grant(reviewer, third, "third") })
		at(17000)
		if names, want := namesLost(r, reviewer), []string{"", third}; !slices.Equal(names, want) {
			t.Errorf("the host hears lost with %q, want %q", names, want)
		}
		r.svc.lose(nil)
		after(time.Minute)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 3)
	})
}

func TestCase_K10_TheLooksBeforeAClaimByForceKeepNamingTheEndedEpoch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		own := leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch, Holder: &native.RoleLeaseHolder{
			Session: mySession, ClientInstanceID: myProcess, HolderState: native.HolderLive,
		}})
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbRead {
					return &treatment{answer: own}
				}
				return nil
			}
		})
		theirs := r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		after(time.Second)
		looks := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
		tenureClaim(t, r, reviewer, true)
		after(30 * time.Second)
		tenurePauses(t, r.svc.sent(native.RoleCallVerbRead, reviewer)[looks:], 0, 5*time.Second, 10*time.Second)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
		r.svc.with(func() { r.svc.treat = nil })
		after(30 * time.Second)
		wantHeld(t, r, reviewer, theirs+1)
	})
}
