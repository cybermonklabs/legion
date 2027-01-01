package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const rightsLate, rightsBeat = 12 * time.Minute, 90 * time.Second

func rightsLooks(t *testing.T, r *rig, role nativeclient.Role, claimed time.Time) {
	t.Helper()
	tenureLooks(t, r, native.RoleCallVerbRead, role, claimed, rightsLate)
	slowLooks(t, r, role, claimed.Add(rightsLate))
}

func slowLooks(t *testing.T, r *rig, role nativeclient.Role, from time.Time) {
	t.Helper()
	const least, most = 5 * time.Minute, 5*time.Minute + rightsBeat
	looks := r.svc.sent(native.RoleCallVerbRead, role)
	for i, q := range looks {
		if i == 0 || !q.At.After(from) {
			continue
		}
		if since := q.At.Sub(looks[i-1].At); since < least || since > most {
			t.Errorf("%v after %v a look goes %v after the one before, want %v to %v", q.At.Sub(from), from, since, least, most)
		}
	}
}

func tenureUnder(all []request, authority string) (under []request) {
	for _, q := range all {
		if q.Authority == authority {
			under = append(under, q)
		}
	}
	return under
}

func TestCase_A1(t *testing.T) {
	t.Parallel()
	notAllowed := map[string][]byte{
		native.RoleCallVerbCatchup: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}),
		native.RoleCallVerbRead:    leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}),
	}
	for _, run := range []struct {
		name, verb string
		rights     string
		held       bool
		loses      func(r *rig)
	}{
		{name: "a read", verb: native.RoleCallVerbCatchup, rights: "full", held: true, loses: func(r *rig) {
			r.svc.store(planner, "three")
			after(2 * time.Second)
		}},
		{name: "a claim", verb: native.RoleCallVerbClaim, rights: "narrow"},
		{name: "a claim for a role that is held", verb: native.RoleCallVerbClaim, rights: "full", held: true, loses: func(r *rig) {
			r.SetRights(rights("narrow"))
			after(2 * time.Second)
		}},
		{name: "the heartbeat's read", verb: native.RoleCallVerbRead, rights: "full", held: true, loses: func(r *rig) {
			r.svc.take(planner)
			after(90 * time.Second)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.config.Rights = rights(run.rights)
				r.host.answers = nil
				var refusing bool
				r.svc.treat = func(q request, _ int) *treatment {
					switch {
					case refusing && q.Verb == run.verb && notAllowed[q.Verb] != nil:
						return &treatment{answer: notAllowed[q.Verb]}
					case q.Verb == native.RoleCallVerbReceipt, q.Verb == native.RoleCallVerbCatchup && q.Authority == "narrow":
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.svc.store(planner, "one")
				r.svc.store(planner, "two")
				r.svc.pushEachMinute(t.Context(), planner)
				r.start(t)
				after(2 * time.Second)
				epoch := r.svc.leaseOf(planner).epoch
				if run.held {
					wantHeard(t, r, planner, nativeclient.WordHeld)
					wantTexts(t, r, planner, "one", "two")
					r.host.answer(r.host.nth(planner, 1), nativeclient.Handled)
					synctest.Wait()
					tenureCount(t, r, native.RoleCallVerbReceipt, planner, 1)
					r.svc.with(func() { refusing = true })
					run.loses(r)
				}

				heard := []nativeclient.WordKind{nativeclient.WordNotAllowed}
				if run.held {
					heard = []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordNotAllowed}
				}
				wantHeard(t, r, planner, heard...)
				const why = "the session's rights do not reach the role's project"
				if words := wordsOf(r, planner); len(words) == 0 || words[len(words)-1].Reason != why {
					t.Errorf("the host is told %+v, want %q as the reason at last", words, why)
				}
				answered := r.svc.last(run.verb, planner).At.Add(2 * lag)
				if run.held {
					tenureReleased(t, r, planner, epoch)
					for _, g := range r.host.open(planner) {
						r.host.answer(g, nativeclient.Handled)
					}
				}

				claims := r.svc.sent(native.RoleCallVerbClaim, planner)
				claimed := r.svc.last(native.RoleCallVerbClaim, planner).At
				catchups := len(r.svc.sent(native.RoleCallVerbCatchup, planner))
				after(20 * time.Minute)
				tenureCount(t, r, native.RoleCallVerbClaim, planner, len(claims))
				tenureCount(t, r, native.RoleCallVerbCatchup, planner, catchups)
				for _, q := range r.svc.sent(native.RoleCallVerbReceipt, planner) {
					if !q.At.Before(answered) {
						t.Errorf("a receipt went %v after the %s was answered not_allowed, want none", q.At.Sub(answered), run.verb)
					}
				}
				wantHeard(t, r, planner, heard...)
				if run.held {
					tenureReleased(t, r, planner, epoch)
					for _, q := range r.svc.sent(native.RoleCallVerbRelease, planner) {
						pushWithin(t, "the release goes after the "+run.verb+" was answered not_allowed", q.At.Sub(answered), 0, 0)
						if q.release.Mode != native.RoleReleaseModeRelease {
							t.Errorf("the role goes by %q, want it free at once", q.release.Mode)
						}
					}
				} else {
					tenureReleased(t, r, planner)
				}
				rightsLooks(t, r, planner, claimed)
			})
		})
	}
}

func TestCase_A1_TheReleaseDoesNotWaitForTheHost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.host.fails = func(*given) error {
			time.Sleep(10 * time.Minute)
			return nil
		}
		r.svc.store(planner, "one")
		r.start(t)
		after(time.Minute)
		began := time.Now()
		r.SetRights(rights("narrow"))
		after(time.Minute)
		releases := r.svc.sent(native.RoleCallVerbRelease, planner)
		if len(releases) != 1 {
			t.Fatalf("%d releases go out while the host is inside a call, want one", len(releases))
		}
		pushWithin(t, "the release goes after the rights have changed", releases[0].At.Sub(began), 0, 4*lag)
		if !r.svc.leaseOf(planner).free {
			t.Error("the role is not free for another session")
		}
		after(10 * time.Minute)
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed)
	})
}

func TestCase_A1_AHandBackGaveWayToTheClaim(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const verb = native.RoleCallVerbRelease
		r := newRig(t, planner)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == verb && n == 1 {
				return &treatment{answer: unavailable(verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		r.HandBack(planner)
		after(2 * time.Second)
		r.SetRights(rights("narrow"))
		after(2 * time.Second)
		tenureClaim(t, r, planner, false)
		after(2 * time.Minute)
		sent := r.svc.sent(verb, planner)
		if len(sent) != 2 || sent[0].release.Mode != native.RoleReleaseModeHandBack || sent[1].release.Mode != native.RoleReleaseModeRelease {
			t.Errorf("the releases are %+v, want the hand-back that was told to wait and then a release", sent)
		}
		if l := r.svc.leaseOf(planner); !l.free {
			t.Errorf("the lease is %+v, want it free", l)
		}
		if heard := r.host.heard(planner); len(heard) == 0 || heard[len(heard)-1] != nativeclient.WordNotAllowed {
			t.Errorf("the host heard %q, want at last that the role is not allowed", heard)
		}
	})
}

func TestCase_A2(t *testing.T) {
	t.Parallel()
	const long = 3 * time.Hour
	for _, verb := range []string{
		native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRefuse,
	} {
		t.Run(verb, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				if verb == native.RoleCallVerbRefuse {
					r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.Never }
				}
				var from time.Time
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == verb && !from.IsZero() && q.At.Before(from.Add(long)) {
						return &treatment{answer: unavailable(verb, time.Minute)}
					}
					return nil
				}
				r.svc.pushEachMinute(t.Context(), reviewer)
				r.start(t)
				after(time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				before := len(r.svc.sent(verb, reviewer))
				r.svc.with(func() {
					from = time.Now()
					if verb == native.RoleCallVerbClaim {
						delete(r.svc.leases, reviewer)
					}
				})
				r.svc.store(reviewer, "one")
				after(long)

				tries := r.svc.sent(verb, reviewer)[before:]
				if len(tries) < 100 {
					t.Fatalf("%d calls of %s went out in three hours", len(tries), verb)
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)
				after(5 * time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
				for _, w := range wordsOf(r, reviewer) {
					if w.Kind == nativeclient.WordStill && !w.Since.Equal(tries[0].At) {
						t.Errorf("the host is told that nothing moves since %v, want %v", w.Since, tries[0].At)
					}
				}
				if s := r.Status(); len(s) != 1 || !s[0].Held {
					t.Errorf("the session says %+v, want that it holds the role", s)
				}
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the role is not held: %+v", l)
				}
				tenureReleased(t, r, reviewer)
				r.svc.store(reviewer, "two")
				after(time.Second)
				wantTexts(t, r, reviewer, "one", "two")
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are still unread", n)
				}
			})
		})
	}
}

func TestCase_A2_TheHostReleasesTheRole(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const long, named = 3 * time.Hour, time.Minute
		r := newRig(t, reviewer)
		var over time.Time
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRelease && q.At.Before(over) {
				return &treatment{answer: unavailable(q.Verb, named)}
			}
			return nil
		}
		r.start(t)
		after(time.Minute)
		held := r.Status()[0].HeldSince
		r.svc.with(func() { over = time.Now().Add(long) })
		r.Release(reviewer)
		after(long)

		tries := r.svc.sent(native.RoleCallVerbRelease, reviewer)
		if len(tries) == 0 {
			t.Fatal("no release went out")
		}
		pushWithin(t, fmt.Sprintf("the time since the last of %d releases, when the three hours are over", len(tries)), time.Since(tries[len(tries)-1].At), 0, named+named/4+2*lag)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)
		for _, w := range wordsOf(r, reviewer, nativeclient.WordStill) {
			if !w.Since.Equal(tries[0].At) {
				t.Errorf("the host is told that nothing moves since %v, want %v", w.Since, tries[0].At)
			}
		}
		if s := r.Status()[0]; !s.Held || !s.HeldSince.Equal(held) {
			t.Errorf("the session says %+v, want that it holds the role since %v until the release is answered", s, held)
		}

		after(5 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
		if l := r.svc.leaseOf(reviewer); !l.free {
			t.Errorf("the lease is %+v, want a free one", l)
		}
		if s := r.Status(); len(s) != 1 || s[0].Held {
			t.Errorf("the session says %+v, want that it does not hold the role", s)
		}
		released := len(r.svc.sent(native.RoleCallVerbRelease, reviewer))
		after(15 * time.Minute)
		tenureCount(t, r, native.RoleCallVerbRelease, reviewer, released)
	})
}

func TestCase_A3(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		before int
	}{
		{"none of the 16 is answered before", 0},
		{"some are answered before, and their receipts are lost", 4},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				r.svc.treat = func(q request, _ int) *treatment {
					return &treatment{loseRequest: q.Verb == native.RoleCallVerbReceipt && q.Authority == "full"}
				}
				var want []string
				for i := range run.before + 18 {
					text := fmt.Sprintf("m%02d", i+1)
					r.svc.store(reviewer, text)
					want = append(want, text)
				}
				r.start(t)
				after(time.Second)
				open := r.host.open(reviewer)
				if len(open) != 16 {
					t.Fatalf("the host has %d messages, want 16", len(open))
				}
				for _, g := range open[:run.before] {
					r.host.answer(g, nativeclient.Handled)
				}
				after(time.Second)
				started := run.before + 16
				wantTexts(t, r, reviewer, want[:started]...)
				open = r.host.open(reviewer)
				if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); len(open) != 16 || n != run.before {
					t.Fatalf("the host has %d messages and %d receipts went out, want 16 and %d", len(open), n, run.before)
				}
				epoch := r.svc.leaseOf(reviewer).epoch

				r.svc.with(func() { r.svc.mail[reviewer][started].hidden = true })
				r.SetRights(rights("narrow"))
				synctest.Wait()
				hostAnswers(r, handles)
				for _, g := range open {
					r.host.answer(g, nativeclient.Handled)
				}
				after(30 * time.Second)

				wantTexts(t, r, reviewer, append(want[:started:started], want[started+1])...)
				claims := tenureUnder(r.svc.sent(native.RoleCallVerbClaim, reviewer), "narrow")
				if len(claims) != 1 || claims[0].claim.Mode != native.RoleClaimModeSoft {
					t.Errorf("the claims under the new rights are %+v, want one soft one", claims)
				}
				wantHeld(t, r, reviewer, epoch)
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				reads := tenureUnder(r.svc.sent(native.RoleCallVerbCatchup, reviewer), "narrow")
				if len(reads) == 0 || reads[0].After != 0 {
					t.Fatalf("the reads under the new rights are %+v, want one from the start", reads)
				}
				all := r.host.of(reviewer)
				if last := all[len(all)-1]; last.At.Before(reads[0].At.Add(2 * lag)) {
					t.Errorf("the host got %s at %v, before the read of %v was answered", last.Text, last.At, reads[0].At)
				}
				receipts := map[string]int{}
				for _, q := range r.svc.sent(native.RoleCallVerbReceipt, reviewer)[run.before:] {
					receipts[q.Copy]++
					if q.Authority != "narrow" || q.Epoch != epoch {
						t.Errorf("a receipt went with the rights %q and the epoch %d, want %q and %d", q.Authority, q.Epoch, "narrow", epoch)
					}
				}
				for _, g := range all[:started] {
					if n := receipts[g.Item.Copy.ID]; n != 1 {
						t.Errorf("%d receipts went for %s under the new rights, want 1", n, g.Text)
					}
				}
				if n := r.svc.unread(reviewer); n != 1 {
					t.Errorf("%d messages are unread, want the hidden one alone", n)
				}
			})
		})
	}
}

type slowClose struct {
	nativeclient.Connection
	takes time.Duration
}

func (c slowClose) Close() {
	time.Sleep(c.takes)
	c.Connection.Close()
}

func TestCase_A3_APageComesWhileTheOldConnectionCloses(t *testing.T) {
	t.Parallel()
	for _, overtaken := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host's answer has overtaken the page %t", overtaken), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(g *given) *nativeclient.Answer {
					if g.Text == "one" {
						return nil
					}
					return &nativeclient.Handled
				}
				dial, dials := r.config.Dial, 0
				r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
					c, err := dial(ctx, rights, events)
					if dials++; err != nil || dials != 2 {
						return c, err
					}
					return slowClose{c, 3 * time.Second}, nil
				}
				r.svc.store(reviewer, "one")
				r.start(t)
				after(20 * time.Second)
				r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond) })
				reads := 0
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb != native.RoleCallVerbCatchup {
						return nil
					}
					if reads++; reads == 1 {
						return &treatment{delay: time.Second}
					}
					delete(r.svc.gaps, reviewer)
					return nil
				}
				r.svc.store(reviewer, "two")
				r.svc.lose(nil)
				after(200 * time.Millisecond)
				if overtaken {
					r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
				}
				before := len(r.host.of(reviewer))
				r.SetRights(rights("other"))
				after(2 * time.Second)
				var asked int
				r.svc.with(func() { asked = reads })
				if got := r.host.of(reviewer)[before:]; asked != 1 || len(got) != 0 {
					t.Fatalf("after %d reads the host gets %+v while the old connection closes, want nothing by the page of the older rights", asked, got)
				}
				after(time.Minute)
				readingWantsGaps(t, r, reviewer)
				if got := r.host.of(reviewer)[before:]; !slices.ContainsFunc(got, func(g *given) bool { return g.Text == "two" }) {
					t.Errorf("under the new rights the host gets %+v, want the message that the older page named", got)
				}
			})
		})
	}
}

func TestCase_A3_NothingThatWaitsGoesOutWhileTheOldConnectionCloses(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(*rig){
		"new rights, and the host answers in the same moment": func(r *rig) { r.SetRights(rights("other")) },
		"new rights": func(r *rig) {
			r.SetRights(rights("other"))
			after(time.Second)
		},
		"a lost connection": func(r *rig) {
			r.svc.lose(nil)
			after(time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				dial := r.config.Dial
				r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
					c, err := dial(ctx, rights, events)
					if err != nil {
						return nil, err
					}
					return slowClose{c, 3 * time.Second}, nil
				}
				for i := range 18 {
					r.svc.store(reviewer, fmt.Sprint(i))
				}
				r.start(t)
				after(20 * time.Second)
				open := r.host.open(reviewer)
				if len(open) != 16 {
					t.Fatalf("the host has %d messages, want 16", len(open))
				}
				broke := time.Now()
				breaks(r)
				for _, g := range open[:2] {
					r.host.answer(g, nativeclient.Handled)
				}
				after(time.Minute)
				got := r.host.of(reviewer)[16:]
				if len(got) != 2 {
					t.Fatalf("the host gets %+v after its two answers, want the two messages that waited, once each", got)
				}
				for _, g := range got {
					if since := g.At.Sub(broke); since < 3*time.Second {
						t.Errorf("the host gets %s %s after the break, while the old connection closes, want it by the next read", g.Text, since)
					}
				}
			})
		})
	}
}

func TestCase_A3_TheStatusNamesALostConnectionWhileItCloses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		dial := r.config.Dial
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			c, err := dial(ctx, rights, events)
			if err != nil {
				return nil, err
			}
			return slowClose{c, 3 * time.Second}, nil
		}
		r.start(t)
		after(20 * time.Second)
		broke := time.Now()
		r.svc.lose(nil)
		after(time.Second)
		if s := r.Status()[0]; s.Reason != nativeclient.ReasonNoAnswer || !s.Since.Equal(broke) {
			t.Errorf("a second after the connection is lost, while it still closes, the status is %+v, want no answer since %s", s, broke)
		}
	})
}

func TestCase_A3_SixteenStayTheLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		for _, text := range readingTexts(1, 30) {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(15 * time.Second)
		for _, change := range []func(){func() { r.SetRights(rights("other")) }, func() { pushReconnect(r) }} {
			change()
			after(time.Minute)
			wantTexts(t, r, reviewer, readingTexts(1, 16)...)
		}
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 17)...)
	})
}

type tenureJudge struct {
	testing.TB
	failures int
}

func (j *tenureJudge) Errorf(string, ...any) { j.failures++ }

func TestCase_A4(t *testing.T) {
	t.Parallel()
	signed := func(approveOnly bool) nativeclient.Rights {
		_, answer := signIn(t, "", 7)
		answer.ApproveOnly = approveOnly
		stated, err := nativeclient.NewRights(mySession, answer)
		if err != nil {
			t.Fatal(err)
		}
		return stated
	}
	for _, run := range []struct {
		name         string
		old, new     nativeclient.Rights
		otherContext bool
	}{
		{"every call states the new rights", rights("full"), rights("other"), true},
		{"every call states the new rights, which differ in approve_only alone", signed(false), signed(true), false},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if other := run.old.Context != run.new.Context; other != run.otherContext || run.old.Authority == run.new.Authority {
					t.Fatalf("the rights go from %+v to %+v, want another authority and another context %t", run.old, run.new, run.otherContext)
				}
				r := newRig(t, reviewer)
				r.config.Rights = run.old
				r.host.answers = func(g *given) *nativeclient.Answer {
					if g.Text == "two" {
						return &nativeclient.Never
					}
					return &nativeclient.Handled
				}
				r.start(t)
				after(time.Second)
				before := 0
				r.svc.with(func() { before = len(r.svc.requests) })
				r.SetRights(run.new)
				after(time.Second)
				r.svc.store(reviewer, "one")
				r.svc.store(reviewer, "two")
				after(time.Second)
				r.Release(reviewer)
				after(2 * time.Minute)

				states := map[string][]string{}
				r.svc.with(func() {
					for _, q := range r.svc.requests[before:] {
						states[q.Verb] = append(states[q.Verb], q.Authority)
					}
				})
				for _, verb := range []string{
					native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbCatchup,
					native.RoleCallVerbReceipt, native.RoleCallVerbRefuse, native.RoleCallVerbRelease,
				} {
					if len(states[verb]) == 0 {
						t.Errorf("no %s went out after the change", verb)
					}
					for _, authority := range states[verb] {
						if authority != run.new.Authority {
							t.Errorf("a %s states the rights %q, want %q", verb, authority, run.new.Authority)
						}
					}
				}
			})
		})
	}
	t.Run("the stand-in fails a call that states the old ones", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			present := rights("other")
			for authority, want := range map[string]int{"other": 0, "full": 1} {
				judge := &tenureJudge{TB: t}
				c, err := newService(judge).dial(t.Context(), present, nativeclient.Events{})
				if err != nil {
					t.Fatal(err)
				}
				subject, err := native.RoleCallSubject(native.RoleCallVerbRead, mySession, present.Context)
				if err != nil {
					t.Fatal(err)
				}
				body := must(native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: reviewer.Name, Project: reviewer.Project}))
				if _, err := c.Send(subject, nats.Header{native.RoleAuthorityHeader: {authority}}, body, "id"); err != nil {
					t.Fatal(err)
				}
				if judge.failures != want {
					t.Errorf("a call with the rights %q under %q failed the test %d times, want %d", authority, present.Authority, judge.failures, want)
				}
			}
		})
	})
}

func TestCase_A5(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Rights = nativeclient.Rights{}
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Minute)
		tenureClaim(t, r, tester, false)
		after(10 * time.Minute)
		r.svc.with(func() {
			for _, q := range r.svc.requests {
				if q.Verb != native.HeartbeatVerb {
					t.Errorf("a %s went out without rights", q.Verb)
				}
			}
		})
		wantHeard(t, r, nativeclient.Role{}, nativeclient.WordNoRights)
		rightsNone(t, r, reviewer)
		rightsNone(t, r, tester)
		dials := func() (n int) {
			r.svc.with(func() { n = r.svc.conns })
			return n
		}
		if n := dials(); n != 0 {
			t.Errorf("the session dials %d times without rights", n)
		}

		r.SetRights(rights("full"))
		after(time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		wantHeard(t, r, tester, nativeclient.WordHeld)
		wantTexts(t, r, reviewer, "one")
		if n := dials(); n != 1 {
			t.Errorf("the session dials %d times once it has its rights, want once", n)
		}
	})
}

func rightsNone(t *testing.T, r *rig, role nativeclient.Role, heard ...nativeclient.WordKind) {
	t.Helper()
	wantHeard(t, r, role, heard...)
	for _, s := range r.Status() {
		if s.Role == role && (s.Reason != nativeclient.ReasonNoRights || s.Since.IsZero() || !s.NextTry.IsZero()) {
			t.Errorf("the session says %+v, want that it has no rights and tries nothing", s)
		}
	}
}

func TestCase_A5_TheRightsAreTakenAway(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(time.Second)
		r.SetRights(nativeclient.Rights{})
		after(time.Second)
		sent := len(r.svc.requests)
		r.svc.store(reviewer, "one")
		after(10 * time.Minute)
		if n := len(r.svc.requests); n != sent {
			t.Errorf("%d requests went out without rights", n-sent)
		}
		wantHeard(t, r, nativeclient.Role{}, nativeclient.WordNoRights)
		rightsNone(t, r, reviewer, nativeclient.WordHeld)
		if n := len(r.logs.lines("ERROR")); n != 1 {
			t.Errorf("%d errors were logged, want the one that names the rights: %q", n, r.logs.lines("ERROR"))
		}

		r.svc.with(func() { r.svc.refuse = errors.New("the server is not there") })
		r.SetRights(rights("full"))
		after(3 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)
		r.svc.with(func() { r.svc.refuse = nil })
		after(time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
		wantTexts(t, r, reviewer, "one")
	})
}

func TestCase_A6(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.config.Dial = tenureLateDial(r.svc)
		r.svc.store(planner, "one")
		r.svc.treat = func(q request, _ int) *treatment {
			switch {
			case q.Verb != native.RoleCallVerbClaim:
			case q.Authority == "full":
				return &treatment{delay: 4 * time.Second}
			case q.Authority == "narrow":
				return &treatment{delay: 8 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{
					Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed,
				})}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.SetRights(rights("narrow"))
		after(time.Second)
		r.SetRights(rights("other"))
		after(time.Second)
		epoch := r.svc.leaseOf(planner).epoch
		wantHeard(t, r, planner, nativeclient.WordHeld)
		var states []string
		for _, q := range r.svc.sent(native.RoleCallVerbClaim, planner) {
			states = append(states, q.Authority)
		}
		if !slices.Equal(states, []string{"full", "narrow", "other"}) {
			t.Fatalf("the claims state the rights %q", states)
		}

		after(20 * time.Second)
		wantHeld(t, r, planner, epoch)
		tenureReleased(t, r, planner)
		tenureCount(t, r, native.RoleCallVerbRead, planner, 0)
		tenureCount(t, r, native.RoleCallVerbClaim, planner, 3)
		wantHeard(t, r, planner, nativeclient.WordHeld)
		if s := r.Status(); len(s) != 1 || !s[0].Held {
			t.Errorf("the session says %+v, want that it holds the role", s)
		}
		wantTexts(t, r, planner, "one")
	})
}

func TestCase_A7_TheOlderClaimComesAfterTenMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && q.Authority == "full" {
				return &treatment{delay: 10*time.Minute + time.Second}
			}
			return nil
		}
		r.svc.pushEachMinute(t.Context(), reviewer)
		r.start(t)
		after(time.Second)
		changed := time.Now()
		r.SetRights(rights("other"))
		after(9*time.Minute + 40*time.Second)
		pushReconnect(r)
		after(time.Until(changed.Add(11 * time.Minute)))
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "full" {
			t.Fatalf("the claim of the old rights did not come last: %+v", l)
		}
		r.svc.store(reviewer, "one")
		after(2 * time.Minute)
		wantTexts(t, r, reviewer, "one")
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "other" {
			t.Errorf("the lease is %+v, want it under the present rights", l)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		after(10 * time.Minute)
		if last := slices.DeleteFunc(r.svc.sent(native.RoleCallVerbClaim, reviewer), func(q request) bool { return q.At.Sub(changed) < rightsLate }); len(last) != 1 {
			t.Errorf("%d claims went out after the twelve minutes, want one: %+v", len(last), last)
		}
	})
}

func TestCase_A7(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && q.Role == reviewer && q.Authority == "full" {
				return &treatment{delay: time.Minute}
			}
			return nil
		}
		r.svc.pushEachMinute(t.Context(), reviewer, tester)
		r.start(t)
		after(time.Second)
		r.HandBack(tester)
		after(time.Second)
		if l := r.svc.leaseOf(tester); !l.handedBack {
			t.Fatalf("%s is not handed back: %+v", tester, l)
		}
		changed := time.Now()
		r.SetRights(rights("other"))
		after(time.Second)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "other" {
			t.Fatalf("the claim of the new rights did not come first: %+v", l)
		}
		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "full" {
			t.Fatalf("the claim of the old rights did not come last: %+v", l)
		}

		after(3 * time.Minute)
		stored := time.Now()
		r.svc.store(reviewer, "one")
		after(2 * time.Minute)
		wantTexts(t, r, reviewer, "one")
		for _, g := range r.host.of(reviewer) {
			if waited := g.At.Sub(stored); waited > 2*time.Minute {
				t.Errorf("the message came after %v", waited)
			}
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld)

		after(15 * time.Minute)
		tenureLooks(t, r, native.RoleCallVerbClaim, reviewer, changed, rightsLate)
		for _, q := range tenureUnder(r.svc.sent(native.RoleCallVerbClaim, reviewer), "other") {
			if since := q.At.Sub(changed); q.claim.Mode != native.RoleClaimModeSoft || since > rightsLate {
				t.Errorf("a %s claim went %v after the change of the rights, want soft ones and none after %v", q.claim.Mode, since, rightsLate)
			}
		}
		tenureCount(t, r, native.RoleCallVerbClaim, tester, 1)
		if len(tenureUnder(r.svc.sent(native.RoleCallVerbRead, tester), "other")) == 0 {
			t.Errorf("nobody asks who holds %s after the change", tester)
		}
		if l := r.svc.leaseOf(tester); !l.handedBack {
			t.Errorf("%s is taken back: %+v", tester, l)
		}
	})
}

func TestCase_A8(t *testing.T) {
	t.Parallel()
	t.Run("the answer is for the present rights", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, planner)
			r.svc.treat = func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbClaim && n == 1 {
					return &treatment{loseAnswer: true}
				}
				return nil
			}
			r.start(t)
			after(time.Second)
			l := r.svc.leaseOf(planner)
			if !tenureMine(l) {
				t.Fatalf("the claim did not succeed: %+v", l)
			}
			r.SetRights(rights("narrow"))
			after(30 * time.Second)
			tenureCount(t, r, native.RoleCallVerbClaim, planner, 2)
			tenureCount(t, r, native.RoleCallVerbRead, planner, 1)
			tenureReleased(t, r, planner, l.epoch)
			wantHeard(t, r, planner, nativeclient.WordNotAllowed)
			if l := r.svc.leaseOf(planner); !l.free {
				t.Errorf("another session cannot get the role: %+v", l)
			}
			taken := r.svc.take(planner)
			after(5 * time.Minute)
			tenureOthers(t, r, planner, taken)
			tenureCount(t, r, native.RoleCallVerbClaim, planner, 2)
			wantHeard(t, r, planner, nativeclient.WordNotAllowed)
		})
	})
	t.Run("the answer is for older rights", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, planner)
			r.config.Dial = tenureLateDial(r.svc)
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb != native.RoleCallVerbClaim:
				case n == 1:
					return &treatment{loseAnswer: true}
				case q.Authority == "narrow":
					return &treatment{delay: 4 * time.Second, answer: claimAnswer(native.RoleClaimAnswer{
						Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed,
					})}
				}
				return nil
			}
			r.start(t)
			after(time.Second)
			l := r.svc.leaseOf(planner)
			if !tenureMine(l) {
				t.Fatalf("the claim did not succeed: %+v", l)
			}
			r.SetRights(rights("narrow"))
			after(time.Second)
			if narrow := tenureUnder(r.svc.sent(native.RoleCallVerbClaim, planner), "narrow"); len(narrow) != 1 {
				t.Fatalf("%d claims went out under the middle rights, want 1", len(narrow))
			}
			r.SetRights(rights("other"))
			after(5 * time.Minute)
			tenureReleased(t, r, planner)
			wantHeld(t, r, planner, l.epoch)
			wantHeard(t, r, planner, nativeclient.WordHeld)
			r.svc.store(planner, "one")
			after(time.Second)
			wantTexts(t, r, planner, "one")
		})
	})
}

func TestAReadWithoutRightsNamesTheOwnLeaseOnly(t *testing.T) {
	t.Parallel()
	own := func(l *lease) { l.session, l.process = mySession, myProcess }
	for _, run := range []struct {
		name   string
		change func(*lease)
		hides  bool
		want   native.LeaseResult
	}{
		{"another session", func(*lease) {}, false, native.LeaseResultNotAllowed},
		{"this session and process", own, false, native.LeaseResultLease},
		{"another process of this session", func(l *lease) { own(l); l.process = "process-0" }, false, native.LeaseResultLease},
		{"handed back 299 seconds ago", func(l *lease) { own(l); l.handedBack, l.backAt = true, time.Now().Add(-299*time.Second) }, false, native.LeaseResultLease},
		{"handed back 300 seconds ago", func(l *lease) { own(l); l.handedBack, l.backAt = true, time.Now().Add(-300*time.Second) }, false, native.LeaseResultNotAllowed},
		{"released", func(l *lease) { own(l); l.free = true }, false, native.LeaseResultNotAllowed},
		{"the service of today", own, true, native.LeaseResultNotAllowed},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newService(t)
				s.take(planner)
				s.hidesOwnLease = run.hides
				s.with(func() { run.change(s.leases[planner]) })
				read, err := native.DecodeRoleLeaseRead(s.serve(request{Verb: native.RoleCallVerbRead, Role: planner, Authority: "narrow"}))
				if err != nil || read.Result != run.want {
					t.Errorf("the read says %+v, %v, want %s", read, err, run.want)
				}
			})
		})
	}
}

func TestASecondHandBackKeepsTheTimeOfTheFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newService(t)
		l := s.grant(planner, mySession, myProcess)
		back := request{Verb: native.RoleCallVerbRelease, Role: planner, Epoch: l.epoch, release: native.RoleReleaseRequest{Mode: native.RoleReleaseModeHandBack}}
		s.serve(back)
		time.Sleep(299 * time.Second)
		s.serve(back)
		if l.isNobodys() {
			t.Error("299 seconds after the first hand-back the role is nobody's")
		}
		time.Sleep(time.Second)
		if !l.isNobodys() {
			t.Error("300 seconds after the first hand-back the role is still the session's")
		}
	})
}

func TestCase_A8_TheReadDoesNotNameTheOwnLease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.svc.hidesOwnLease = true
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 1 {
				return &treatment{loseAnswer: true}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		epoch := r.svc.leaseOf(planner).epoch
		r.SetRights(rights("narrow"))
		after(time.Hour)
		tenureCount(t, r, native.RoleCallVerbClaim, planner, 2)
		tenureReleased(t, r, planner)
		quick := r.svc.last(native.RoleCallVerbClaim, planner).At.Add(rightsLate + rightsBeat)
		if n := len(slices.DeleteFunc(r.svc.sent(native.RoleCallVerbRead, planner), func(q request) bool { return q.At.After(quick) })); n != 9 {
			t.Errorf("%d reads went out in twelve minutes, want one at once and one with each of the eight heartbeats", n)
		}
		slowLooks(t, r, planner, quick)
		wantHeard(t, r, planner, nativeclient.WordNotAllowed)

		r.SetRights(rights("other"))
		after(time.Minute)
		wantHeld(t, r, planner, epoch)
		wantHeard(t, r, planner, nativeclient.WordNotAllowed, nativeclient.WordHeld)
	})
}

func TestCase_A9(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, rights string
		heard        nativeclient.WordKind
		claimsOn     bool
	}{
		{name: "the role is forbidden", rights: "narrow", heard: nativeclient.WordNotAllowed},
		{name: "the role was never forbidden", rights: "full", heard: nativeclient.WordPending, claimsOn: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.config.Rights = rights(run.rights)
				var crashed lease
				r.svc.with(func() { crashed = *r.svc.grant(planner, mySession, "process-0") })
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb != native.RoleCallVerbRead {
						return nil
					}
					return &treatment{answer: leaseAnswer(native.RoleLeaseRead{
						Result: native.LeaseResultLease, Holder: crashed.holder(), HolderEpoch: crashed.epoch,
					})}
				}
				r.start(t)
				after(2 * time.Second)
				wantHeard(t, r, planner, run.heard)
				after(15 * time.Minute)

				claims := r.svc.sent(native.RoleCallVerbClaim, planner)
				reads := r.svc.sent(native.RoleCallVerbRead, planner)
				if len(reads) == 0 {
					t.Fatal("nobody asked who holds the role")
				}
				wantHeard(t, r, planner, run.heard)
				tenureReleased(t, r, planner)
				if l := r.svc.leaseOf(planner); l != crashed {
					t.Errorf("the lease is %+v, want %+v", l, crashed)
				}
				if run.claimsOn {
					if len(claims) < 2 {
						t.Errorf("%d claims of a pending role went out, want one after each wait", len(claims))
					}
					return
				}
				tenureCount(t, r, native.RoleCallVerbClaim, planner, 1)
				tenureCount(t, r, native.RoleCallVerbCatchup, planner, 0)
				rightsLooks(t, r, planner, claims[0].At)
				if asked := reads[0].At.Sub(claims[0].At); asked != 2*lag {
					t.Errorf("the holder was read %v after the claim, want it on the answer", asked)
				}
			})
		})
	}
}

func TestCase_A12_EachClaimOfTheHostGoesOut(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		for _, apart := range []time.Duration{300 * time.Millisecond, 6 * time.Second, 13 * time.Minute} {
			for _, opens := range []bool{false, true} {
				t.Run(fmt.Sprintf("by force %t, %s apart, the project turns visible %t", byForce, apart, opens), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, planner)
						r.config.Rights = rights("narrow")
						r.svc.store(planner, "one")
						r.start(t)
						after(20 * time.Minute)
						wantHeard(t, r, planner, nativeclient.WordNotAllowed)
						verb := native.RoleCallVerbClaim
						if byForce {
							verb = native.RoleCallVerbRead
						}
						heard, first := []nativeclient.WordKind{nativeclient.WordNotAllowed}, len(r.svc.sent(verb, planner))
						for word := range 3 {
							before, claims := len(r.svc.sent(verb, planner)), len(r.svc.sent(native.RoleCallVerbClaim, planner))
							tenureClaim(t, r, planner, byForce)
							after(apart)
							if apart < time.Second && word < 2 {
								heard = append(heard, nativeclient.WordNotAllowed)
								continue
							}
							heard = append(heard, nativeclient.WordNotAllowed)
							after(5 * time.Minute)
							if n := len(r.svc.sent(verb, planner)) - before; n == 0 {
								t.Errorf("no %s goes out for the host's claim", verb)
							}
							if n := len(r.svc.sent(native.RoleCallVerbClaim, planner)) - claims; n > 1 || byForce && n != 0 {
								t.Errorf("%d claims go out for one of the host's", n)
							}
						}
						wantHeard(t, r, planner, heard...)
						if n := len(r.svc.sent(verb, planner)) - first; n < 3 {
							t.Errorf("%d of the calls go out for three claims of the host", n)
						}
						if !opens {
							return
						}
						r.svc.with(func() { r.svc.visible = true })
						after(10 * time.Minute)
						if n := len(r.host.of(planner)); n != 0 {
							t.Errorf("the library claims a role by itself that it was refused, and %d messages come", n)
						}
						tenureClaim(t, r, planner, byForce)
						after(time.Second)
						wantHeard(t, r, planner, append(heard, nativeclient.WordHeld)...)
						if n := len(r.host.of(planner)); n != 1 {
							t.Errorf("%d messages come once the project is visible, want one", n)
						}
					})
				})
			}
		}
	}
}

func TestCase_A7_AnOutageCoversTheEndOfTheSoftClaims(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{false, true} {
		t.Run(fmt.Sprintf("the claim after it is answered unavailable %t", waits), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				var back time.Time
				r.svc.treat = func(q request, _ int) *treatment {
					switch {
					case q.Verb != native.RoleCallVerbClaim:
					case q.Authority == "full":
						return &treatment{delay: 10*time.Minute + time.Second}
					case waits && !back.IsZero() && q.At.Sub(back) < 30*time.Second:
						return &treatment{answer: unavailable(q.Verb, time.Minute)}
					}
					return nil
				}
				r.svc.pushEachMinute(t.Context(), reviewer)
				r.start(t)
				after(time.Second)
				changed := time.Now()
				r.SetRights(rights("other"))
				after(9*time.Minute + 40*time.Second)
				r.svc.lose(errors.New("the server is not there"))
				after(time.Until(changed.Add(12*time.Minute + 30*time.Second)))
				r.svc.with(func() { r.svc.refuse, back = nil, time.Now() })
				r.svc.store(reviewer, "one")
				after(2 * time.Minute)
				wantTexts(t, r, reviewer, "one")
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "other" {
					t.Errorf("the lease is %+v, want it under the present rights", l)
				}
			})
		})
	}
}

func TestCase_A10(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const takes = 2 * time.Second
		r := newRig(t, reviewer)
		var dialled []string
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			r.svc.with(func() { dialled = append(dialled, rights.Authority) })
			time.Sleep(takes)
			return r.svc.dial(ctx, rights, events)
		}
		begun := time.Now()
		r.start(t)
		after(time.Second)
		r.SetRights(rights("other"))
		after(time.Minute)
		r.svc.with(func() {
			if !slices.Equal(dialled, []string{"full", "other"}) {
				t.Errorf("the session dialled under %q, want the old rights once and then the new ones", dialled)
			}
			for _, q := range r.svc.requests {
				if q.At.Sub(begun) < 2*takes || q.Verb != native.HeartbeatVerb && q.Authority != "other" {
					t.Errorf("a %s went out %s after the start under the rights %q, want none before the second connection", q.Verb, q.At.Sub(begun), q.Authority)
				}
			}
		})
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestCase_A11(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		back := time.Now()
		pushReconnect(r)
		after(5 * time.Minute)
		beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
		last := beats[len(beats)-1]
		if n := len(beats); n < 5 || last.beat.Presence == nil || time.Since(last.At) > 90*time.Second {
			t.Errorf("%d heartbeats went out, the last one %s ago, want one every 90 seconds over the new connection too", n, time.Since(last.At))
		}
		if claims := r.svc.sent(native.RoleCallVerbClaim, reviewer); len(claims) != 2 || claims[1].At.Before(back) || claims[1].Authority != "full" {
			t.Errorf("the claims are %+v, want one more under the rights that the session still has", claims)
		}
		r.SetRights(rights("other"))
		after(time.Second)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "other" {
			t.Errorf("the lease is %+v, want it under the new rights", l)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestNothingGoesOutUnderReplacedRights(t *testing.T) {
	t.Parallel()
	for _, whileCallsGo := range []bool{false, true} {
		t.Run(fmt.Sprintf("they are replaced while calls go out %t", whileCallsGo), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var roles []nativeclient.Role
				if whileCallsGo {
					roles = []nativeclient.Role{reviewer, tester, planner}
				}
				r := newRig(t, roles...)
				var session atomic.Pointer[nativeclient.Session]
				var replaced atomic.Bool
				var sent, late, made atomic.Int64
				replace := func() {
					session.Load().SetRights(rights("other"))
					replaced.Store(true)
				}
				r.config.Dial = func(ctx context.Context, under nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
					time.Sleep(time.Second)
					c, err := r.svc.dial(ctx, under, events)
					return statusConnection{c, func() {
						switch {
						case under.Authority != "full":
						case replaced.Load():
							late.Add(1)
						case whileCallsGo && sent.Add(1) == 2:
							replace()
						}
					}}, err
				}
				presence := r.config.Presence
				r.config.Presence = func() native.Presence {
					if made.Add(1) == 2 && !whileCallsGo {
						replace()
					}
					return presence()
				}
				r.start(t)
				session.Store(r.Session)
				after(3 * time.Minute)
				if !replaced.Load() || late.Load() != 0 {
					t.Errorf("%d requests went out over the connection under the old rights after they were replaced (%t), want none", late.Load(), replaced.Load())
				}
				for _, role := range roles {
					if l := r.svc.leaseOf(role); !tenureMine(l) || l.authority != "other" {
						t.Errorf("the lease of %s is %+v, want it under the new rights", role, l)
					}
				}
			})
		})
	}
}

func TestCase_A12(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		byForce bool
	}{{"the host asks", false}, {"the host asks by force", true}} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.start(t)
				after(time.Second)
				r.HandBack(planner)
				after(time.Second)
				r.SetRights(rights("narrow"))
				after(time.Second)
				claims, heard := len(r.svc.sent(native.RoleCallVerbClaim, planner)), len(r.host.heard(planner))
				tenureClaim(t, r, planner, run.byForce)
				after(20 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbClaim, planner)) - claims; n != 1 {
					t.Errorf("%d claims went out under rights that do not see the role, want 1", n)
				}
				if words := r.host.heard(planner)[heard:]; len(words) != 1 || words[0] != nativeclient.WordNotAllowed {
					t.Errorf("the host heard %v, want once that the role is not allowed", words)
				}
				r.SetRights(rights("full"))
				after(time.Second)
				if !tenureMine(r.svc.leaseOf(planner)) {
					t.Errorf("the rights see the role again, and the session does not hold it: %+v", r.svc.leaseOf(planner))
				}
			})
		})
	}
}

func TestCase_A7_ASecondChangeOfTheRights(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		slow := false
		r.svc.treat = func(q request, _ int) *treatment {
			if slow && q.Verb == native.RoleCallVerbClaim && q.Authority == "other" {
				return &treatment{delay: 10*time.Minute + time.Second}
			}
			return nil
		}
		r.svc.pushEachMinute(t.Context(), reviewer)
		r.start(t)
		after(time.Second)
		r.SetRights(rights("other"))
		after(20 * time.Minute)
		r.svc.with(func() { slow = true })
		pushReconnect(r)
		after(time.Second)
		changed := time.Now()
		r.SetRights(rights("full"))
		after(9*time.Minute + 40*time.Second)
		pushReconnect(r)
		after(time.Until(changed.Add(11 * time.Minute)))
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "other" {
			t.Fatalf("the claim of the old rights did not come last: %+v", l)
		}
		r.svc.store(reviewer, "one")
		after(2 * time.Minute)
		wantTexts(t, r, reviewer, "one")
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) || l.authority != "full" {
			t.Errorf("the lease is %+v, want it under the present rights", l)
		}
	})
}

func TestALookThatNewRightsDropLeavesNoSilence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(80 * time.Second)
		r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
		r.SetRights(rights("other"))
		after(20 * time.Minute)
		if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n < 2 {
			t.Fatalf("%d looks went out in 20 minutes, want one more after the claims that follow new rights", n)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		if errs := r.logs.lines("ERROR"); len(errs) != 0 {
			t.Errorf("nothing stood still, and the log has %q", errs)
		}
	})
}

func TestARoleComesBackBesideAReleaseThatIsToldToWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRelease {
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		epoch := r.svc.leaseOf(planner).epoch
		r.SetRights(rights("narrow"))
		after(5 * time.Second)
		r.SetRights(rights("full"))
		after(5 * time.Second)
		wantHeld(t, r, planner, epoch)
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed, nativeclient.WordHeld)
		after(5 * time.Minute)
		tenureCount(t, r, native.RoleCallVerbRelease, planner, 1)
	})
}

func TestAHostThatGaveTheRoleUpHearsNoRefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Second)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				return &treatment{delay: time.Second, answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})}
			}
			return nil
		}
		r.svc.await(native.RoleCallVerbRead, reviewer, 1, 100*time.Millisecond)
		r.Release(reviewer)
		after(5 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		if l := r.svc.leaseOf(reviewer); tenureMine(l) {
			t.Errorf("the session still holds the role: %+v", l)
		}
	})
}

func TestCase_A1_TheLookGoesBesideTheRelease(t *testing.T) {
	t.Parallel()
	for name, treats := range map[string]func(string) *treatment{
		"the release has no answer":       func(string) *treatment { return &treatment{loseRequest: true} },
		"the service names a wait for it": func(verb string) *treatment { return &treatment{answer: unavailable(verb, 10*time.Minute)} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbRelease {
						return treats(q.Verb)
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				looks := len(r.svc.sent(native.RoleCallVerbRead, planner))
				r.SetRights(rights("narrow"))
				after(3 * time.Second)
				wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed)
				tenureCount(t, r, native.RoleCallVerbRelease, planner, 1)
				tenureCount(t, r, native.RoleCallVerbRead, planner, looks+1)
			})
		})
	}
}

func TestCase_A7_TheLookBeforeAClaimByForceHasNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbRead}
		}
		r.start(t)
		after(10 * time.Second)
		r.SetRights(rights("other"))
		after(10 * time.Second)
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		tenureClaim(t, r, reviewer, true)
		after(12 * time.Minute)
		soft := 0
		for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer)[claims:] {
			if q.claim.Mode != native.RoleClaimModeSoft {
				t.Errorf("a claim by force goes without a look: %+v", q)
			}
			soft++
		}
		if soft < 7 || soft > 8 {
			t.Errorf("%d soft claims go in the 12 minutes after new rights, want one at each heartbeat", soft)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)
	})
}

func TestCase_A7_ALateAnswerToASoftClaimBringsNoOtherOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Times.Heartbeat = 12*time.Minute - time.Second
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && n == 3 {
				return &treatment{delay: 8 * time.Second}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		r.SetRights(rights("other"))
		changed := r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond).At
		after(13 * time.Minute)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 4)
		pushWithin(t, "the soft claim at the heartbeat goes", r.svc.nth(native.RoleCallVerbClaim, reviewer, 3).At.Sub(changed), 11*time.Minute, 12*time.Minute-time.Nanosecond)
		pushWithin(t, "its repeat goes", r.svc.nth(native.RoleCallVerbClaim, reviewer, 4).At.Sub(changed), 12*time.Minute, 13*time.Minute)
		after(12 * time.Minute)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 4)
	})
}

func TestNotAllowedReleasesNoEpochThatIsOver(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(*rig){
		"another session has taken the role": func(r *rig) {
			r.svc.take(planner)
			r.svc.push(planner)
			after(3 * time.Minute)
		},
		"another process of the session has it": func(r *rig) {
			old := r.svc.leaseOf(planner).epoch
			r.svc.with(func() { r.svc.grant(planner, mySession, "process-0") })
			pushRaw(r, planner.Name, old)
			after(3 * time.Minute)
		},
		"its release is answered": func(r *rig) {
			r.Release(planner)
			after(20 * time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.start(t)
				after(20 * time.Second)
				ends(r)
				releases := len(r.svc.sent(native.RoleCallVerbRelease, planner))
				r.SetRights(rights("narrow"))
				after(time.Second)
				tenureClaim(t, r, planner, false)
				after(time.Minute)
				if heard := r.host.heard(planner); heard[len(heard)-1] != nativeclient.WordNotAllowed {
					t.Errorf("the host heard %q, want not_allowed at last", heard)
				}
				tenureCount(t, r, native.RoleCallVerbRelease, planner, releases)
			})
		})
	}
}

func TestWhatIsOwedOutlivesAProjectThatIsPrivateForATime(t *testing.T) {
	t.Parallel()
	for _, done := range []string{"before", "while"} {
		t.Run("the host is done "+done+" the project is private", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(3 * time.Second)
				private, epoch := false, r.svc.leaseOf(reviewer).epoch
				r.svc.with(func() {
					delete(r.svc.leases, reviewer)
					r.svc.treat = func(q request, _ int) *treatment {
						switch {
						case q.Verb == native.RoleCallVerbReceipt && private:
							return &treatment{loseRequest: true}
						case !private:
							return nil
						case q.Verb == native.RoleCallVerbClaim:
							return &treatment{answer: claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})}
						case q.Verb == native.RoleCallVerbRead:
							return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})}
						}
						return nil
					}
					private = true
				})
				one := r.host.open(reviewer)[0]
				if done == "before" {
					r.host.answer(one, nativeclient.Handled)
				}
				pushRaw(r, reviewer.Name, epoch)
				after(5 * time.Second)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordNotAllowed)
				if done == "while" {
					r.host.answer(one, nativeclient.Handled)
				}
				after(time.Second)
				r.svc.with(func() { private = false })
				tenureClaim(t, r, reviewer, false)
				after(time.Minute)
				wantTexts(t, r, reviewer, "one")
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestALookThatWaitsGivesWayToTheOneBeforeAClaimByForce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.start(t)
		after(10 * time.Second)
		looks := len(r.svc.sent(native.RoleCallVerbRead, planner))
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRead && n == looks+1 {
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		tenureClaim(t, r, planner, true)
		after(time.Second)
		r.SetRights(rights("narrow"))
		after(5 * time.Second)
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordNotAllowed)
		tenureClaim(t, r, planner, true)
		after(3 * time.Minute)
		at := map[time.Time]int{}
		for _, q := range r.svc.sent(native.RoleCallVerbRead, planner)[looks:] {
			if at[q.At]++; at[q.At] > 1 {
				t.Errorf("%d reads of the holder go out in one moment, %s", at[q.At], q.At)
			}
		}
		if len(at) < 2 {
			t.Fatalf("%d reads go out, want one after the time that the service named", len(at))
		}
	})
}

func TestCase_A1_ALateEpochGoesAsTheHostSaidAfterNotAllowed(t *testing.T) {
	t.Parallel()
	for _, handsBack := range []bool{false, true} {
		t.Run(fmt.Sprintf("hands back %t", handsBack), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: 10 * time.Second}
					}
					return nil
				}
				r.start(t)
				after(500 * time.Millisecond)
				r.SetRights(rights("narrow"))
				after(2 * time.Second)
				wantHeard(t, r, planner, nativeclient.WordNotAllowed)
				want := native.RoleReleaseModeRelease
				if handsBack {
					want = native.RoleReleaseModeHandBack
					r.HandBack(planner)
				} else {
					r.Release(planner)
				}
				after(10 * time.Second)
				if l := r.svc.leaseOf(planner); !tenureMine(l) {
					t.Fatalf("the slow claim of the older rights took no lease: %+v", l)
				}
				after(3 * time.Minute)
				gone := r.svc.sent(native.RoleCallVerbRelease, planner)
				if len(gone) != 1 || gone[0].release.Mode != want {
					t.Errorf("the releases are %+v, want one by %s", gone, want)
				}
				wantHeard(t, r, planner, nativeclient.WordNotAllowed)
			})
		})
	}
}

func TestCase_A2_AStandingStillEndsWithTheWish(t *testing.T) {
	t.Parallel()
	const claim = native.RoleCallVerbClaim
	for name, run := range map[string]struct {
		ends, comesBack func(t *testing.T, r *rig)
		word            nativeclient.WordKind
		isSilent        bool
	}{
		"another session has the role": {
			ends: func(_ *testing.T, r *rig) { r.svc.take(planner) },
			comesBack: func(t *testing.T, r *rig) {
				r.svc.with(func() { r.svc.leases[planner].free = true })
				tenureClaim(t, r, planner, false)
			},
			word:     nativeclient.WordLost,
			isSilent: true,
		},
		"the rights do not reach the role": {
			ends:      func(_ *testing.T, r *rig) { r.SetRights(rights("narrow")) },
			comesBack: func(_ *testing.T, r *rig) { r.SetRights(rights("full")) },
			word:      nativeclient.WordNotAllowed,
		},
		"the host lets the role go": {
			ends:      func(_ *testing.T, r *rig) { r.Release(planner) },
			comesBack: func(t *testing.T, r *rig) { tenureClaim(t, r, planner, false) },
		},
	} {
		for _, isBack := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, and comes back %t", name, isBack), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == claim && n == 1 {
							return &treatment{answer: unavailable(claim, time.Hour)}
						}
						return nil
					}
					r.start(t)
					after(time.Second)
					tenureClaim(t, r, planner, false)
					after(3 * time.Minute)
					wantHeard(t, r, planner, nativeclient.WordStill)

					over := time.Now()
					run.ends(t, r)
					after(4 * time.Minute)
					want := []nativeclient.WordKind{nativeclient.WordStill}
					if run.word != "" {
						want = append(want, run.word)
						over = wordsOf(r, planner, run.word)[0].At
					}
					if !run.isSilent {
						want = append(want, nativeclient.WordMoves)
					}
					wantHeard(t, r, planner, want...)
					if moves := wordsOf(r, planner, nativeclient.WordMoves); len(moves) == 1 && !moves[0].At.Equal(over) {
						t.Errorf("the host hears that the role moves again in %+v, want it at %s, when the standing still ends", moves, over)
					}

					if !isBack {
						after(2 * time.Hour)
						wantHeard(t, r, planner, want...)
						return
					}
					asked := time.Now()
					run.comesBack(t, r)
					after(2*time.Minute - time.Second)
					wantHeard(t, r, planner, want...)
					after(2 * time.Second)
					wantHeard(t, r, planner, append(want, nativeclient.WordStill)...)
					if still := wordsOf(r, planner, nativeclient.WordStill); len(still) == 2 && still[1].Since.Before(asked) {
						t.Errorf("the role stands still since %s, want not before %s, when there was something to do again", still[1].Since, asked)
					}
					tenureCount(t, r, claim, planner, 1)
				})
			})
		}
	}
}

func TestCase_A2_AHeldRoleStandsStillAndTheHostLetsItGo(t *testing.T) {
	t.Parallel()
	const catchup, release = native.RoleCallVerbCatchup, native.RoleCallVerbRelease
	for name, run := range map[string]struct {
		before, ends func(r *rig)
		says         []nativeclient.WordKind
	}{
		"the release has to wait": {
			before: func(*rig) {},
			ends:   func(*rig) {},
			says:   []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves},
		},
		"there is no connection": {
			before: func(r *rig) { r.svc.lose(errors.New("the server is not there")) },
			ends:   func(r *rig) { r.svc.with(func() { r.svc.refuse = nil }) },
			says:   []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordStill},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == catchup && n > 1:
						return &treatment{loseRequest: true}
					case q.Verb == release && n == 1 && name == "the release has to wait":
						return &treatment{answer: unavailable(release, 20*time.Minute)}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				r.svc.store(reviewer, "one")
				r.svc.push(reviewer)
				run.before(r)
				after(3 * time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)

				let := time.Now()
				r.Release(reviewer)
				after(2*time.Minute - time.Second)
				wantHeard(t, r, reviewer, run.says...)
				if moves := wordsOf(r, reviewer, nativeclient.WordMoves); len(moves) == 1 && !moves[0].At.Equal(let) {
					t.Errorf("the host hears that the role moves again at %s, want it at %s, when it lets the role go", moves[0].At, let)
				}

				after(time.Minute)
				wantHeard(t, r, reviewer, append(run.says, nativeclient.WordStill)...)
				if still := wordsOf(r, reviewer, nativeclient.WordStill); len(still) == 2 && still[1].Since.Before(let) {
					t.Errorf("the release stands still since %s, want not before %s", still[1].Since, let)
				}
				run.ends(r)
				after(25 * time.Minute)
				wantHeard(t, r, reviewer, append(run.says, nativeclient.WordStill, nativeclient.WordMoves)...)
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the lease is %+v, want it given up", l)
				}
			})
		})
	}
}

func TestCase_A2_AStandingStillThatEndsWithoutRightsIsNotToldLater(t *testing.T) {
	t.Parallel()
	for _, hasRights := range []bool{true, false} {
		for _, handsBack := range []bool{false, true} {
			t.Run(fmt.Sprintf("rights %t, handed back %t", hasRights, handsBack), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.RoleCallVerbCatchup && n > 1 {
							return &treatment{loseRequest: true}
						}
						return nil
					}
					r.start(t)
					after(time.Second)
					r.svc.store(reviewer, "one")
					r.svc.push(reviewer)
					after(3 * time.Minute)
					wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)

					tenureClaim(t, r, reviewer, false)
					after(time.Second)
					want := []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordHeld}
					wantHeard(t, r, reviewer, want...)
					if !hasRights {
						r.SetRights(nativeclient.Rights{})
						after(time.Second)
					}
					let := time.Now()
					if handsBack {
						r.HandBack(reviewer)
					} else {
						r.Release(reviewer)
					}
					after(time.Minute)
					r.SetRights(rights("full"))
					after(20 * time.Minute)
					if hasRights {
						want = append(want, nativeclient.WordMoves)
					}
					wantHeard(t, r, reviewer, want...)
					for _, w := range wordsOf(r, reviewer, nativeclient.WordMoves) {
						if !w.At.Equal(let) {
							t.Errorf("the host hears that the role moves again %s after it has let it go", w.At.Sub(let))
						}
					}
				})
			})
		}
	}
}

func TestCase_A2_TheStatusInAWordIsTheOneThatTheWordTellsOf(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		type seen struct {
			at     time.Time
			word   nativeclient.WordKind
			status nativeclient.RoleStatus
		}
		var all []seen
		r := newRig(t)
		isTold, read := make(chan struct{}, 1), uint64(0)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && q.Epoch != read {
				read = q.Epoch
				<-isTold
			}
			return nil
		}
		r.host.busy = func(w nativeclient.Word) {
			if w.Role != planner {
				return
			}
			if all = append(all, seen{time.Now(), w.Kind, r.Status()[0]}); w.Kind == nativeclient.WordHeld {
				isTold <- struct{}{}
			}
		}
		r.start(t)
		after(time.Second)
		tenureClaim(t, r, planner, false)
		after(20 * time.Second)
		r.svc.take(planner)
		r.svc.store(planner, "one")
		r.svc.push(planner)
		after(20 * time.Second)
		tenureClaim(t, r, planner, true)
		after(20 * time.Second)
		wantHeard(t, r, planner, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
		for _, x := range all {
			isHeld, since := x.word == nativeclient.WordHeld, time.Time{}
			if isHeld {
				since = x.at
			}
			if s := x.status; s.Held != isHeld || (s.Epoch != 0) != isHeld || !s.HeldSince.Equal(since) {
				t.Errorf("in the word %s the status says held %t, epoch %d, since %s", x.word, s.Held, s.Epoch, s.HeldSince)
			}
		}
	})
}

func TestCase_A2_TheMailWaitsAndTheRoleIsLost(t *testing.T) {
	t.Parallel()
	for _, minutes := range []time.Duration{1, 3} {
		t.Run(fmt.Sprintf("after %d minutes", minutes), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbCatchup {
						return &treatment{answer: unavailable(q.Verb, 30*time.Minute)}
					}
					return nil
				}
				r.start(t)
				after(minutes * time.Minute)
				r.svc.take(reviewer)
				after(time.Hour)
				want := []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordLost}
				if minutes > 2 {
					want = []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordLost}
				}
				wantHeard(t, r, reviewer, want...)
			})
		})
	}
}

func TestCase_A2_NoPageComesWhateverTheClaimsBring(t *testing.T) {
	t.Parallel()
	for _, isNew := range []bool{true, false} {
		t.Run(fmt.Sprintf("each claim gets a new epoch %t", isNew), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				isLost := true
				r.svc.treat = func(q request, _ int) *treatment {
					if !isLost || q.Verb != native.RoleCallVerbCatchup {
						return nil
					}
					if isNew {
						delete(r.svc.leases, reviewer)
					}
					return &treatment{answer: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultClaimAgain})}
				}
				r.start(t)
				after(10 * time.Minute)
				first := r.svc.nth(native.RoleCallVerbCatchup, reviewer, 1)
				if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n < 5 {
					t.Fatalf("%d reads of the mail go out in ten minutes, want one behind each claim", n)
				}
				still := wordsOf(r, reviewer, nativeclient.WordStill, nativeclient.WordMoves)
				if len(still) != 1 || still[0].Kind != nativeclient.WordStill || !still[0].Since.Equal(first.At) {
					t.Fatalf("in ten minutes without a page the host heard %+v, want once that the role stands still since %s", still, first.At)
				}
				pushWithin(t, "the host hears it after", still[0].At.Sub(first.At), 2*time.Minute, 2*time.Minute+time.Second)
				lines := slices.DeleteFunc(logOf(t, r, reviewer), func(l logLine) bool { return l.WaitsFor == "" })
				if len(lines) != 1 || lines[0].Level != "WARN" || !strings.Contains(lines[0].WaitsFor, "page") {
					t.Errorf("ten minutes without a page brought the lines %+v, want one warning that names a page", lines)
				}
				r.svc.with(func() { isLost = false })
				after(2 * time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
			})
		})
	}
}
