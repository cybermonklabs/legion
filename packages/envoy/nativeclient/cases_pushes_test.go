package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

type pushCall struct {
	verb  string
	role  nativeclient.Role
	skip  int
	cause func(r *rig)
	mail  []string
}

var pushRoleCalls = []pushCall{
	{native.RoleCallVerbClaim, reviewer, 0, func(*rig) {}, []string{"first"}},
	{native.RoleCallVerbRead, reviewer, 0, func(*rig) { after(90 * time.Second) }, []string{"first"}},
	{native.RoleCallVerbCatchup, reviewer, 1, func(r *rig) { r.svc.store(reviewer, "next") }, []string{"first", "next"}},
	{native.RoleCallVerbReceipt, reviewer, 1, func(r *rig) { r.svc.store(reviewer, "next") }, []string{"first", "next"}},
	{native.RoleCallVerbRefuse, reviewer, 0, func(r *rig) { r.svc.store(reviewer, "refused") }, []string{"first", "refused"}},
	{native.RoleCallVerbRelease, reviewer, 0, func(r *rig) { r.Release(reviewer) }, []string{"first"}},
}

var pushHeartbeat = pushCall{native.HeartbeatVerb, nativeclient.Role{}, 1, func(*rig) { after(90 * time.Second) }, []string{"first"}}

func (c pushCall) start(t testing.TB, disturb func(n int) *treatment, sets ...func(*nativeclient.Times)) *rig {
	t.Helper()
	r := newRig(t, reviewer)
	r.svc.treat = func(q request, n int) *treatment {
		if q.Verb != c.verb || n <= c.skip {
			return nil
		}
		return disturb(n - c.skip)
	}
	r.host.answers = func(g *given) *nativeclient.Answer {
		if g.Text == "refused" {
			return &nativeclient.Never
		}
		return &nativeclient.Handled
	}
	r.svc.store(reviewer, "first")
	for _, set := range sets {
		set(&r.config.Times)
	}
	r.start(t)
	after(time.Second)
	c.cause(r)
	after(time.Second)
	if len(c.sent(r)) == 0 {
		t.Fatalf("no %s went out, so the case was not reached", c.verb)
	}
	return r
}

func (c pushCall) sent(r *rig) []request {
	all := r.svc.sent(c.verb, c.role)
	return all[min(c.skip, len(all)):]
}

func pushWithin(t testing.TB, what string, got, least, most time.Duration) {
	t.Helper()
	if got < least || got > most {
		t.Errorf("%s: %s, want %s to %s", what, got, least, most)
	}
}

func pushConnections(r *rig) (n int) {
	r.svc.with(func() { n = r.svc.conns })
	return n
}

func pushReconnect(r *rig) {
	n := pushConnections(r)
	r.svc.lose(nil)
	for begun := time.Now(); pushConnections(r) == n; after(time.Millisecond) {
		if time.Since(begun) > time.Hour {
			r.svc.t.Fatal("the session makes no new connection")
		}
	}
}

func pushRaw(r *rig, name string, epoch uint64) {
	var c *connection
	r.svc.with(func() { c = r.svc.conn })
	c.events.Push(must(native.EncodeRolePush(native.RolePush{Role: name, HolderEpoch: epoch})))
}

func TestCase_P1(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		second := nativeclient.Role{Project: "OPS", Name: reviewer.Name}
		r := newRig(t, reviewer, second)
		r.start(t)
		after(time.Second)
		for _, run := range []struct{ named, other nativeclient.Role }{{second, reviewer}, {reviewer, second}} {
			before := len(r.svc.sent(native.RoleCallVerbCatchup, run.other))
			r.svc.store(run.named, "for "+run.named.Project)
			after(time.Second)
			wantTexts(t, r, run.named, "for "+run.named.Project)
			if n := len(r.svc.sent(native.RoleCallVerbCatchup, run.other)); n != before {
				t.Errorf("a push for %s brought %d reads of %s", run.named, n-before, run.other)
			}
		}
		pushRaw(r, reviewer.Name, 1)
		after(time.Second)
		for _, role := range []nativeclient.Role{reviewer, second} {
			if n := len(r.svc.sent(native.RoleCallVerbCatchup, role)); n != 2 {
				t.Errorf("%s was read %d times, want once at its start and once for its own push", role, n)
			}
		}
	})
}

func TestCase_P2(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const slow = 3 * time.Second
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && n == 2 {
				return &treatment{delay: slow}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.svc.store(reviewer, "one")
		after(200 * time.Millisecond)
		for range 10 {
			r.svc.push(reviewer)
			after(200 * time.Millisecond)
		}
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 2 {
			t.Fatalf("%d reads went out by the last push, want the one at the start and the open one", n)
		}
		after(30 * time.Second)
		reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(reads) != 3 {
			t.Fatalf("%d reads went out, want one at the start, the open one and one more", len(reads))
		}
		if wait := reads[2].At.Sub(reads[1].At); wait < slow+2*lag {
			t.Errorf("the read more went %s after the open one, which was answered after %s", wait, slow+2*lag)
		}
		wantTexts(t, r, reviewer, "one")
	})
}

func TestCase_P3(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		again bool
	}{{"the repeats are answered", false}, {"the repeats have no answer", true}} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				writer := nativeclient.Role{Project: "OPS", Name: "writer"}
				r := newRig(t, reviewer, tester, planner, writer)
				silent := true
				r.svc.treat = func(q request, n int) *treatment {
					disturbed := q.Verb == native.RoleCallVerbClaim && q.Role == tester ||
						q.Verb == native.RoleCallVerbCatchup && n > 1 || q.Verb == native.RoleCallVerbReceipt ||
						q.Verb == native.RoleCallVerbRelease || q.Verb == native.RoleCallVerbRead && q.Role == writer
					if silent && disturbed {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				copies := []string{r.svc.store(reviewer, "one"), r.svc.store(reviewer, "two")}
				r.start(t)
				after(time.Second)
				r.svc.store(reviewer, "three")
				r.Release(planner)
				if err := r.Claim(writer, true); err != nil {
					t.Fatal(err)
				}
				after(100 * time.Second)

				of := func(verb string, role nativeclient.Role, id string) []request {
					return slices.DeleteFunc(r.svc.sent(verb, role), func(q request) bool { return q.Copy != id })
				}
				calls := []struct {
					what, verb string
					role       nativeclient.Role
					id         string
					before     int
				}{
					{what: "the claim", verb: native.RoleCallVerbClaim, role: tester},
					{what: "the read", verb: native.RoleCallVerbCatchup, role: reviewer},
					{what: "the first receipt", verb: native.RoleCallVerbReceipt, role: reviewer, id: copies[0]},
					{what: "the second receipt", verb: native.RoleCallVerbReceipt, role: reviewer, id: copies[1]},
					{what: "the release", verb: native.RoleCallVerbRelease, role: planner},
					{what: "the read of the holder", verb: native.RoleCallVerbRead, role: writer},
				}
				for i, c := range calls {
					sent := of(c.verb, c.role, c.id)
					calls[i].before = len(sent)
					if len(sent) < 4 {
						t.Fatalf("%s went %d times before the connection broke, so its wait is still short", c.what, len(sent))
					}
				}
				if open := of(native.RoleCallVerbCatchup, reviewer, ""); open[len(open)-1].After == 0 {
					t.Fatal("the open read starts from the first copy already")
				}

				r.svc.with(func() { silent = run.again })
				broke := time.Now()
				r.svc.lose(nil)
				after(4 * time.Second)
				if n := pushConnections(r); n != 2 {
					t.Fatalf("%d connections were made, want 2", n)
				}
				for _, c := range calls {
					again := of(c.verb, c.role, c.id)[c.before:]
					if len(again) != 1 {
						t.Errorf("%s went %d times on the new connection, want once", c.what, len(again))
						continue
					}
					pushWithin(t, c.what+" goes again after", again[0].At.Sub(broke), 0, time.Second)
					if c.verb == native.RoleCallVerbCatchup && again[0].After != 0 {
						t.Errorf("the read on the new connection starts after %d, want from the first copy", again[0].After)
					}
				}

				r.svc.with(func() { silent = false })
				after(10 * time.Minute)
				wantTexts(t, r, reviewer, "one", "two", "three")
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are still unread", n)
				}
				if l := r.svc.leaseOf(tester); l.session != mySession {
					t.Errorf("the lease of %s is %+v, want this session's", tester, l)
				}
				if l := r.svc.leaseOf(planner); !l.free {
					t.Errorf("the lease of %s is %+v, want a free one", planner, l)
				}
				wantHeld(t, r, writer, r.svc.leaseOf(writer).epoch)
			})
		})
	}
}

func TestCase_P4(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		goes func(t *testing.T, r *rig, verb string)
	}{
		{"on a new connection", func(_ *testing.T, r *rig, _ string) { r.svc.lose(nil) }},
		{"under new rights", func(t *testing.T, r *rig, verb string) {
			r.SetRights(rights("other"))
			if verb == native.RoleCallVerbRead {
				after(time.Second)
				if err := r.Claim(reviewer, true); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		for _, c := range pushRoleCalls {
			t.Run(c.verb+" "+run.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := c.start(t, func(n int) *treatment {
						if n == 1 {
							return &treatment{answer: unavailable(c.verb, time.Minute)}
						}
						return nil
					})
					answered := c.sent(r)[0].At.Add(2 * lag)
					after(time.Until(answered.Add(10 * time.Second)))
					run.goes(t, r, c.verb)
					after(time.Second)
					if n := pushConnections(r); n != 2 {
						t.Fatalf("%d connections were made, want 2", n)
					}
					after(90 * time.Second)
					sent := c.sent(r)
					if len(sent) < 2 {
						t.Fatalf("the %s did not go again", c.verb)
					}
					most := 75 * time.Second
					if c.verb == native.RoleCallVerbRead {
						most = 101 * time.Second
					}
					pushWithin(t, "the next "+c.verb+" goes after", sent[1].At.Sub(answered), time.Minute, most)
				})
			})
		}
	}
}

func TestANewClaimDoesNotShortenANamedWait(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbCatchup, native.RoleCallVerbReceipt} {
		for _, gives := range []bool{false, true} {
			if verb == native.RoleCallVerbClaim && gives {
				continue
			}
			t.Run(verb, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = handles
					r.svc.store(reviewer, "one")
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == verb && n == 1 {
							return &treatment{answer: unavailable(verb, 5*time.Minute)}
						}
						return nil
					}
					r.start(t)
					after(20 * time.Second)
					if gives {
						r.Release(reviewer)
						after(20 * time.Second)
					}
					tenureClaim(t, r, reviewer, false)
					after(10 * time.Minute)
					sent := r.svc.sent(verb, reviewer)
					if len(sent) < 2 {
						t.Fatalf("%d of the calls go out, want a second one", len(sent))
					}
					pushWithin(t, "the call goes again", sent[1].At.Sub(sent[0].At), 5*time.Minute, 5*time.Minute*5/4+4*lag)
					readingUnread(t, r, reviewer, 0)
				})
			})
		}
	}
}

func TestANamedWaitUnderOneSecondCountsAsOne(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbCatchup, native.RoleCallVerbReceipt} {
		t.Run(verb, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = handles
				r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == verb && n == 1 {
						return &treatment{answer: unavailable(verb, 20*time.Millisecond)}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				sent := r.svc.sent(verb, reviewer)
				if len(sent) < 2 {
					t.Fatalf("%d of the calls go out, want a second one", len(sent))
				}
				pushWithin(t, "the call goes again", sent[1].At.Sub(sent[0].At), time.Second, 1250*time.Millisecond+4*lag)
			})
		})
	}
}

func TestCase_P5(t *testing.T) {
	t.Parallel()
	for _, c := range pushRoleCalls {
		t.Run("no answer to "+c.verb, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				silent, namesPause := true, false
				paused := 0
				r := c.start(t, func(n int) *treatment {
					switch {
					case namesPause:
						namesPause, paused = false, n
						return &treatment{answer: unavailable(c.verb, time.Second)}
					case silent:
						return &treatment{loseRequest: true}
					}
					return nil
				})
				first := c.sent(r)[0].At
				after(time.Until(first.Add(2*time.Minute - time.Millisecond)))
				if all := pushLines(r); len(all) != 0 {
					t.Errorf("these lines came before two minutes had passed: %q", all)
				}
				if n := len(wordsOf(r, reviewer, nativeclient.WordStill)); n != 0 {
					t.Error("the host was told before two minutes had passed")
				}

				after(time.Until(first.Add(30 * time.Minute)))
				sent := c.sent(r)
				if len(sent) < 9 {
					t.Fatalf("%d requests went in half an hour, too few for the longest wait", len(sent))
				}
				looks := r.svc.sent(native.RoleCallVerbRead, reviewer)
				var least, most time.Duration
				for i := 1; i < len(sent); i++ {
					standard := min(5*time.Second<<min(i-1, 6), 24*time.Second)
					wait := sent[i].At.Sub(sent[i-1].At)
					if c.verb == native.RoleCallVerbClaim && slices.ContainsFunc(looks, func(q request) bool { return q.At.Add(2 * lag).Equal(sent[i].At) }) {
						wait = max(standard, wait-2*lag)
					}
					pushWithin(t, fmt.Sprintf("wait %d", i), wait, standard, standard+standard/4+4*lag)
					share := (wait - standard) * 1000 / standard
					switch {
					case i == 4:
						least, most = share, share
					case i > 4:
						least, most = min(least, share), max(most, share)
					}
				}
				if most-least < 10 {
					t.Errorf("each of the longest waits is longer by the same share, %d to %d thousandths, so no part of it is random", least, most)
				}
				if n := len(r.logs.lines("ERROR")); n != 1 || len(pushLines(r)) != 1 {
					t.Errorf("half an hour without an answer brought these lines, want one error: %q", pushLines(r))
				}
				still := wordsOf(r, reviewer, nativeclient.WordStill)
				if len(still) != 1 {
					t.Fatalf("the host was told %d times that the role stands still, want once", len(still))
				}
				pushWithin(t, "the host is told after", still[0].At.Sub(first), 2*time.Minute, 2*time.Minute+time.Second)
				if !still[0].Since.Equal(first) {
					t.Errorf("the host is told since %s, want since the first request at %s", still[0].Since, first)
				}

				r.svc.with(func() { namesPause = true })
				for range 400 {
					if len(c.sent(r)) > len(sent) {
						break
					}
					after(time.Second)
				}
				after(15 * time.Second)
				back := c.sent(r)
				if paused == 0 {
					t.Fatal("no request was answered with a pause, so the case was not reached")
				}
				if len(back) < paused+2 {
					t.Fatalf("%d requests went within 15 seconds of the first answer, want two: it sets the wait back", len(back)-paused)
				}
				pushWithin(t, "the wait after the first answer", back[paused+1].At.Sub(back[paused].At), 5*time.Second, 6250*time.Millisecond+4*lag)

				r.svc.with(func() { silent = false })
				after(time.Minute)
				if n := len(wordsOf(r, reviewer, nativeclient.WordStill)); n != 1 {
					t.Errorf("the host was told %d times that the role stands still, want once", n)
				}
				if n := len(wordsOf(r, reviewer, nativeclient.WordMoves)); n != 1 {
					t.Errorf("the host was told %d times that the role moves again, want once", n)
				}
				if n := len(r.logs.lines("ERROR")); n != 1 {
					t.Errorf("%d errors were logged, want one", n)
				}
			})
		})
		t.Run("a late answer to "+c.verb, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := c.start(t, func(n int) *treatment {
					if n == 1 {
						return &treatment{delay: 3*time.Second - 2*lag}
					}
					return nil
				})
				after(30 * time.Second)
				if n := len(c.sent(r)); n != 1 {
					t.Errorf("the %s went %d times, want once: its answer came 3 seconds after it", c.verb, n)
				}
				wantTexts(t, r, reviewer, c.mail...)
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are still unread", n)
				}
				if free := r.svc.leaseOf(reviewer).free; free != (c.verb == native.RoleCallVerbRelease) {
					t.Errorf("after the late answer to %s, the role being free is %t", c.verb, free)
				}
			})
		})
	}
}

func pushLines(r *rig) []string {
	return slices.Concat(r.logs.lines("DEBUG"), r.logs.lines("INFO"), r.logs.lines("WARN"), r.logs.lines("ERROR"))
}

func TestCase_P6(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		var texts []string
		for i := range 100 {
			texts = append(texts, fmt.Sprintf("m%03d", i))
			r.svc.store(reviewer, texts[i])
		}
		r.start(t)
		after(time.Second)
		for i := 1; len(r.host.of(reviewer)) < 60; i++ {
			r.host.answer(r.host.nth(reviewer, i), nativeclient.Handled)
			after(lag)
		}
		after(time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 1 {
			t.Fatalf("the 60 messages took %d reads, want one page", n)
		}

		r.svc.lose(errors.New("no server"))
		after(time.Second)
		open := r.host.open(reviewer)
		if len(open) != 16 {
			t.Fatalf("the host has %d messages, want 16", len(open))
		}
		for _, g := range open[:5] {
			r.host.answer(g, nativeclient.Handled)
		}
		after(time.Second)
		wantTexts(t, r, reviewer, texts[:60]...)

		r.svc.take(reviewer)
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		r.svc.with(func() { r.svc.refuse = nil })
		after(30 * time.Second)
		for _, g := range r.host.open(reviewer) {
			r.host.answer(g, nativeclient.Handled)
		}
		after(time.Minute)
		wantTexts(t, r, reviewer, texts[:60]...)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		lost := wordsOf(r, reviewer, nativeclient.WordLost)
		if len(lost) == 0 || lost[0].Holder == nil || lost[0].Holder.Session != otherSession {
			t.Errorf("the host was told %+v, want that %s has the role", lost, otherSession)
		}
		sent := r.svc.sent(native.RoleCallVerbClaim, reviewer)[claims:]
		if len(sent) != 1 || len(lost) == 1 && lost[0].At.Before(sent[0].At.Add(2*lag)) {
			t.Errorf("the host was told at %+v, and the claims of the new connection are %+v, want one before the word", lost, sent)
		}
		if n := r.svc.unread(reviewer); n != 56 {
			t.Errorf("%d messages are unread, want the 56 that were not confirmed before the loss", n)
		}
	})
}

func TestCase_P7(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		begun := time.Now()
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.HeartbeatVerb && q.At.Sub(begun) < 10*time.Minute {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.svc.store(reviewer, "r1")
		r.svc.store(tester, "t1")
		r.start(t)
		after(time.Second)
		for role, text := range map[nativeclient.Role]string{reviewer: "r1", tester: "t1"} {
			claims := r.svc.sent(native.RoleCallVerbClaim, role)
			if len(claims) != 1 {
				t.Fatalf("%d claims of %s went out in the first second, want one", len(claims), role)
			}
			pushWithin(t, "the claim goes after", claims[0].At.Sub(begun), 0, lag)
			wantHeard(t, r, role, nativeclient.WordHeld)
			wantTexts(t, r, role, text)
		}

		after(8 * time.Minute)
		r.svc.store(reviewer, "r2")
		after(time.Second)
		wantTexts(t, r, reviewer, "r1", "r2")

		after(5 * time.Minute)
		for _, role := range []nativeclient.Role{reviewer, tester} {
			wantHeard(t, r, role, nativeclient.WordHeld)
			if n := r.svc.unread(role); n != 0 {
				t.Errorf("%d messages of %s are still unread", n, role)
			}
		}
		wantHeard(t, r, nativeclient.Role{}, nativeclient.WordStill, nativeclient.WordMoves)
	})
}

func pushUnavailable(q request, wait time.Duration) *treatment {
	return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
		RequestID: q.beat.RequestID,
		Refusal:   &native.HeartbeatRefusal{Code: native.HeartbeatRefusalUnavailable, RetryAfterMs: uint64(wait.Milliseconds())},
	}))}
}

func TestCase_P8(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		answer func(q request) *treatment
	}{
		{"no answer", func(request) *treatment { return &treatment{loseRequest: true} }},
		{"unavailable for longer than half a minute", func(q request) *treatment {
			return pushUnavailable(q, 10*time.Minute)
		}},
		{"an answer that it cannot read", func(request) *treatment { return &treatment{answer: []byte("{}")} }},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer, tester)
				silent := false
				r.svc.treat = func(q request, _ int) *treatment {
					if silent && q.Verb == native.HeartbeatVerb {
						return run.answer(q)
					}
					return nil
				}
				begun := time.Now()
				r.start(t)
				after(time.Second)
				epochs := map[nativeclient.Role]uint64{reviewer: r.svc.leaseOf(reviewer).epoch, tester: r.svc.leaseOf(tester).epoch}
				before := len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}))
				r.svc.with(func() { silent = true })

				var texts []string
				for i := range 12 {
					after(5 * time.Minute)
					texts = append(texts, fmt.Sprintf("m%d", i))
					r.svc.store(reviewer, texts[i])
					after(time.Second)
					wantTexts(t, r, reviewer, texts...)
					if n := r.svc.unread(reviewer); n != 0 {
						t.Fatalf("%d messages are not confirmed after %d minutes", n, 5*(i+1))
					}
					if i == 5 {
						asked := time.Now()
						if err := r.Claim(planner, false); err != nil {
							t.Fatal(err)
						}
						after(time.Second)
						claims := r.svc.sent(native.RoleCallVerbClaim, planner)
						if len(claims) != 1 {
							t.Fatalf("%d claims of the new role went out, want one", len(claims))
						}
						pushWithin(t, "the claim of the new role goes after", claims[0].At.Sub(asked), 0, lag)
						wantHeard(t, r, planner, nativeclient.WordHeld)
					}
				}
				for role, epoch := range epochs {
					wantHeld(t, r, role, epoch)
					wantHeard(t, r, role, nativeclient.WordHeld)
					tenureLooks(t, r, native.RoleCallVerbRead, role, begun, time.Since(begun))
				}

				beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})[before:]
				var longest time.Duration
				for i := 1; i < len(beats); i++ {
					wait := beats[i].At.Sub(beats[i-1].At)
					pushWithin(t, fmt.Sprintf("wait %d of the heartbeat", i), wait, time.Second, 40*time.Second)
					longest = max(longest, wait)
				}
				if len(beats) < 90 || longest <= 18*time.Second {
					t.Errorf("%d heartbeats went in the hour and their longest wait is %s, want one that has grown", len(beats), longest)
				}
				wantHeard(t, r, nativeclient.Role{}, nativeclient.WordStill)
				if still := wordsOf(r, nativeclient.Role{}, nativeclient.WordStill); len(still) > 0 && len(beats) > 0 {
					pushWithin(t, "the host is told of the time", still[0].Since.Sub(beats[0].At), 0, lag)
				}
				if n := len(r.logs.lines("ERROR")); n != 1 {
					t.Errorf("%d errors were logged, want one: %q", n, r.logs.lines("ERROR"))
				}

				r.svc.with(func() { silent = false })
				after(2 * time.Minute)
				wantHeard(t, r, nativeclient.Role{}, nativeclient.WordStill, nativeclient.WordMoves)
			})
		})
	}
}

func TestTheHeartbeatGoesBeforeTheClaimsOnEachConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		r.start(t)
		for _, change := range []func(){func() { r.SetRights(rights("other")) }, func() { pushReconnect(r) }, func() { pushReconnect(r) }} {
			after(20 * time.Second)
			before := 0
			r.svc.with(func() { before = len(r.svc.requests) })
			change()
			after(time.Second)
			var verbs []string
			r.svc.with(func() {
				for _, q := range r.svc.requests[before:] {
					verbs = append(verbs, q.Verb)
				}
			})
			if beat, claim := slices.Index(verbs, native.HeartbeatVerb), slices.Index(verbs, native.RoleCallVerbClaim); beat < 0 || claim < beat {
				t.Errorf("on the new connection go %s, want the heartbeat before the claims", strings.Join(verbs, ", "))
			}
		}
	})
}

func TestCase_P9(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb != native.HeartbeatVerb || n != 2 {
				return nil
			}
			return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
				RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest},
			}))}
		}
		r.start(t)
		after(time.Second)
		epochs := map[nativeclient.Role]uint64{reviewer: r.svc.leaseOf(reviewer).epoch, tester: r.svc.leaseOf(tester).epoch}
		after(10 * time.Minute)
		beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
		if len(beats) < 3 {
			t.Fatalf("%d heartbeats went out in ten minutes", len(beats))
		}
		for i := 1; i < len(beats); i++ {
			pushWithin(t, fmt.Sprintf("heartbeat %d goes after", i+1), beats[i].At.Sub(beats[i-1].At), 90*time.Second-lag, 90*time.Second+lag)
		}
		wantHeard(t, r, nativeclient.Role{}, nativeclient.WordHeartbeatRefused)
		if refused := wordsOf(r, nativeclient.Role{}, nativeclient.WordHeartbeatRefused); len(refused) == 1 && refused[0].Reason != string(native.HeartbeatRefusalBadRequest) {
			t.Errorf("the host was told the reason %q, want %q", refused[0].Reason, native.HeartbeatRefusalBadRequest)
		}
		r.svc.store(reviewer, "after")
		after(time.Second)
		wantTexts(t, r, reviewer, "after")
		for role, epoch := range epochs {
			wantHeld(t, r, role, epoch)
			wantHeard(t, r, role, nativeclient.WordHeld)
			if n := len(r.svc.sent(native.RoleCallVerbClaim, role)); n != 1 {
				t.Errorf("%s was claimed %d times, want once", role, n)
			}
		}
	})
}

func TestCase_P10(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && n == 2 {
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.store(reviewer, "one")
		after(time.Second)
		reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(reads) != 2 {
			t.Fatalf("%d reads went out, want the one at the start and the one that is told to wait", len(reads))
		}
		answered := reads[1].At.Add(2 * lag)
		after(time.Until(answered.Add(10 * time.Second)))

		changed := time.Now()
		r.SetRights(rights("narrow"))
		after(time.Second)
		if n := pushConnections(r); n != 2 {
			t.Fatalf("%d connections were made a second after the change, want 2", n)
		}
		claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
		if len(claims) != 2 {
			t.Fatalf("%d claims went out, want one at the start and one after the change", len(claims))
		}
		pushWithin(t, "the claim goes after", claims[1].At.Sub(changed), 0, lag)
		if claims[1].Authority != "narrow" || claims[1].claim.Mode != native.RoleClaimModeSoft {
			t.Errorf("the claim after the change is %+v, want a soft one under the new rights", claims[1])
		}
		r.svc.push(reviewer)

		after(90 * time.Second)
		reads = r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(reads) < 3 {
			t.Fatal("no read went out after the wait")
		}
		pushWithin(t, "the next read goes after", reads[2].At.Sub(answered), time.Minute, 75*time.Second)
		if reads[2].Authority != "narrow" || reads[2].After != 0 {
			t.Errorf("the next read is %+v, want one under the new rights from the first copy", reads[2])
		}
		wantTexts(t, r, reviewer, "one")
		wantHeld(t, r, reviewer, epoch)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestCase_P11(t *testing.T) {
	t.Parallel()
	for _, c := range append(slices.Clone(pushRoleCalls), pushHeartbeat) {
		t.Run(c.verb, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := c.start(t, func(n int) *treatment {
					if n == 1 {
						return &treatment{loseRequest: true}
					}
					return nil
				})
				after(40 * time.Second)
				sent := c.sent(r)
				if len(sent) != 2 {
					t.Fatalf("the %s went %d times, want once and once more", c.verb, len(sent))
				}
				least, most := 5*time.Second, 6250*time.Millisecond+4*lag
				if c.verb == native.HeartbeatVerb {
					least, most = 11*time.Second, 40*time.Second
				} else if sent[1].Body != sent[0].Body {
					t.Errorf("the repeat says %s, want what the lost request said: %s", sent[1].Body, sent[0].Body)
				}
				pushWithin(t, "the "+c.verb+" goes again after", sent[1].At.Sub(sent[0].At), least, most)

				after(5 * time.Minute)
				r.svc.store(reviewer, "last")
				after(time.Second)
				mail, unread := append(slices.Clone(c.mail), "last"), 0
				if c.verb == native.RoleCallVerbRelease {
					mail, unread = c.mail, 1
				}
				wantTexts(t, r, reviewer, mail...)
				if n := r.svc.unread(reviewer); n != unread {
					t.Errorf("%d messages are unread, want %d", n, unread)
				}
				if free := r.svc.leaseOf(reviewer).free; free != (c.verb == native.RoleCallVerbRelease) {
					t.Errorf("after the repeat of the %s, the role being free is %t", c.verb, free)
				}
				if n := pushConnections(r); n != 1 {
					t.Errorf("%d connections were made, want 1", n)
				}
				if all := pushLines(r); len(all) != 0 {
					t.Errorf("a request that was dropped once brought these lines: %q", all)
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				wantHeard(t, r, nativeclient.Role{})
			})
		})
	}
}

func TestCase_P12(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		order   []int
		between time.Duration
	}{
		{"the first is put off before the second", []int{0, 1}, time.Second},
		{"the second is put off before the first", []int{1, 0}, time.Second},
		{"the first is put off just before the second", []int{0, 1}, 0},
		{"the second is put off just before the first", []int{1, 0}, 0},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const hidden = 2
				r := newRig(t, reviewer)
				r.config.Rights = rights("narrow")
				r.host.answers = nil
				paused := false
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbCatchup && q.After != 0 && !paused {
						paused = true
						return &treatment{answer: unavailable(q.Verb, 10*time.Second)}
					}
					return nil
				}
				for i := range hidden {
					r.svc.store(reviewer, fmt.Sprintf("hidden %d", i))
					r.svc.with(func() { r.svc.mail[reviewer][i].hidden = true })
				}
				r.svc.store(reviewer, "first")
				r.start(t)
				after(time.Second)
				wantTexts(t, r, reviewer, "first")
				r.svc.storeCopy(reviewer, body("second"), "envoy.roles.v1.send.session."+otherSession+".c1", false)
				pushReconnect(r)
				after(time.Second)
				open := r.host.open(reviewer)
				if len(open) != 2 || open[0].Text != "first" || open[1].Text != "second" {
					t.Fatalf("the host has %d messages, %q, want the first and the second", len(open), r.host.texts(reviewer))
				}

				r.svc.with(func() { r.svc.pageLooksAt = hidden })
				before := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
				for i, at := range run.order {
					if n := r.host.answer(open[at], nativeclient.NotNow); n != uint64(i+1) {
						t.Errorf("the library counts %d \"not now\"s, want %d", n, i+1)
					}
					if i == 0 && run.between > 0 {
						after(run.between)
					}
				}
				last := time.Now()
				r.host.mu.Lock()
				r.host.answers = handles
				r.host.mu.Unlock()
				after(time.Minute)

				wantTexts(t, r, reviewer, "first", "second", "first", "second")
				reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[before:]
				if len(reads) < 3 || reads[0].After != 0 || reads[len(reads)-1].After != hidden {
					t.Fatalf("%d reads went out, want one from the first copy whose second page is told to wait", len(reads))
				}
				brought := reads[len(reads)-1].At.Add(2 * lag)
				for _, g := range r.host.of(reviewer)[2:] {
					if g.At.Before(brought) || g.At.Before(last.Add(5*time.Second)) {
						t.Errorf("%q comes again %s after the last answer, and the read brought it after %s", g.Text, g.At.Sub(last), brought.Sub(last))
					}
					if g.Item.PutOffs != 2 {
						t.Errorf("%q comes again with the number %d, want 2", g.Text, g.Item.PutOffs)
					}
				}
				if n := r.svc.unread(reviewer); n != hidden {
					t.Errorf("%d messages are unread, want the %d hidden ones", n, hidden)
				}
			})
		})
	}
}

func TestCase_P13(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name        string
		answer      func(q request) *treatment
		least, most time.Duration
		drawn       bool
	}{
		{"each answer is late", func(q request) *treatment {
			late := pushUnavailable(q, time.Millisecond)
			late.delay = 29 * time.Second
			return late
		}, 11 * time.Second, 40 * time.Second, true},
		{"the service names a longer wait than the longest", func(q request) *treatment {
			return pushUnavailable(q, time.Minute)
		}, 30 * time.Second, 30*time.Second + 2*lag, false},
		{"the service names a shorter wait than the drawn one", func(q request) *treatment {
			return pushUnavailable(q, time.Millisecond)
		}, time.Second, 30*time.Second + 2*lag, true},
		{"the service names a wait that is shorter than the longest", func(q request) *treatment {
			return pushUnavailable(q, 20*time.Second)
		}, 20 * time.Second, 30*time.Second + 2*lag, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.HeartbeatVerb {
						return run.answer(q)
					}
					return nil
				}
				r.start(t)
				after(time.Hour)
				beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
				if len(beats) < 80 {
					t.Fatalf("%d heartbeats went out in an hour, want one every 40 seconds at least", len(beats))
				}
				var waits []time.Duration
				for i := 1; i < len(beats); i++ {
					waits = append(waits, beats[i].At.Sub(beats[i-1].At))
					pushWithin(t, fmt.Sprintf("heartbeat %d goes after", i+1), waits[i-1], run.least, run.most)
				}
				if run.drawn {
					pushGrownAndDrawn(t, waits, run.least)
				}
			})
		})
	}
}

func pushGrownAndDrawn(t *testing.T, waits []time.Duration, least time.Duration) {
	t.Helper()
	if len(waits) < 12 {
		t.Fatalf("there are %d waits, too few to judge", len(waits))
	}
	grown := waits[4:]
	shortest, longest := slices.Min(grown), slices.Max(grown)
	if longest < least+10*time.Second {
		t.Errorf("the longest wait is %s, want one that has grown", longest)
	}
	if longest-shortest < 5*time.Second {
		t.Errorf("the grown waits are all between %s and %s, so no part of them is random", shortest, longest)
	}
}

type droppedConnection struct{}

func (droppedConnection) Send(string, nats.Header, []byte, string) (nativeclient.Pending, error) {
	return droppedConnection{}, nil
}

func (droppedConnection) Answer(ctx context.Context) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (droppedConnection) Close() {}

func TestCase_P5_OneKindOfCallStandsStill(t *testing.T) {
	t.Parallel()
	catchup, receipt := native.RoleCallVerbCatchup, native.RoleCallVerbReceipt
	for _, run := range []struct {
		name, verb, level string
		how               treatment
		changed, others   bool
	}{
		{"no answer to catchup", catchup, "ERROR", treatment{loseRequest: true}, false, false},
		{"no answer to receipt", receipt, "ERROR", treatment{loseRequest: true}, false, false},
		{"no answer to one receipt among others", receipt, "ERROR", treatment{loseRequest: true}, false, true},
		{"a pause for catchup", catchup, "WARN", treatment{answer: unavailable(catchup, 10*time.Minute)}, false, false},
		{"a pause for catchup, and the rights change", catchup, "WARN", treatment{answer: unavailable(catchup, 10*time.Minute)}, true, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				one := r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == run.verb && (!run.others || q.Copy == one) {
						return &run.how
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				first := r.svc.sent(run.verb, reviewer)[0].At
				if run.others {
					go func() {
						for range 9 {
							time.Sleep(50 * time.Second)
							r.svc.store(reviewer, "another")
						}
					}()
				}
				if run.changed {
					r.SetRights(rights("other"))
				}
				after(time.Until(first.Add(2*time.Minute - time.Millisecond)))
				if n := len(wordsOf(r, reviewer, nativeclient.WordStill)); n != 0 || len(pushLines(r)) != 0 {
					t.Errorf("before two minutes had passed the host was told %d times, and the log has %q", n, pushLines(r))
				}
				after(8 * time.Minute)
				still := wordsOf(r, reviewer, nativeclient.WordStill)
				if len(still) != 1 || !still[0].Since.Equal(first) {
					t.Fatalf("the words are %+v, want one that names %s", still, first)
				}
				pushWithin(t, "the word comes", still[0].At.Sub(first), 2*time.Minute, 2*time.Minute+lag)
				if all := pushLines(r); len(all) != 1 || len(r.logs.lines(run.level)) != 1 {
					t.Errorf("the log has %q, want one line of the level %s", all, run.level)
				}
				looks := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
				if run.changed {
					looks = len(r.svc.sent(native.RoleCallVerbClaim, reviewer)) - 2
				}
				if looks <= 0 {
					t.Error("no look at the lease was answered meanwhile, so the case was not reached")
				}
			})
		})
	}
}

func TestAPushBeforeTheLastPageBringsNoFurtherRead(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		at    time.Duration
		reads int
	}{
		{"before the last page is asked for", lag / 2, 2},
		{"after it", 3 * lag / 2, 3},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.pageLooksAt = 1
				r.svc.store(reviewer, "one")
				r.svc.with(func() { r.svc.mail[reviewer][0].hidden = true })
				r.svc.storeCopy(reviewer, body("two"), "envoy.roles.v1.send.session."+otherSession+".c1", false)
				r.start(t)
				r.svc.await(native.RoleCallVerbCatchup, reviewer, 1, time.Millisecond)
				after(run.at)
				r.svc.push(reviewer)
				after(5 * time.Second)
				if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != run.reads {
					t.Errorf("the mailbox was read %d times, want %d", n, run.reads)
				}
			})
		})
	}
}

func TestCase_P14_AConnectionThatBringsNoAnswer(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		down time.Duration
	}{
		{"it comes before the two minutes are over", time.Minute},
		{"it comes after them", 3 * time.Minute},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.refuse = errors.New("the server is not there")
				silent := true
				r.svc.treat = func(q request, _ int) *treatment {
					return &treatment{loseRequest: silent && q.Verb == native.RoleCallVerbClaim}
				}
				began := time.Now()
				r.start(t)
				after(run.down)
				r.svc.with(func() { r.svc.refuse = nil })
				after(2*time.Minute + time.Second - run.down%(2*time.Minute))
				if len(r.svc.sent(native.RoleCallVerbClaim, reviewer)) == 0 {
					t.Fatal("no claim went out on the new connection, so the case was not reached")
				}
				still := wordsOf(r, reviewer, nativeclient.WordStill)
				if len(still) != 1 || !still[0].Since.Equal(began) || still[0].At.Sub(began) != 2*time.Minute {
					t.Errorf("the words are %+v, want one after two minutes that names the start, %s", still, began)
				}
				wantHeard(t, r, reviewer, nativeclient.WordStill)
				r.svc.with(func() { silent = false })
				after(6 * time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordStill, nativeclient.WordHeld, nativeclient.WordMoves)
			})
		})
	}
}

func TestNewRightsAreNoMoveOfARoleThatStandsStill(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		silent := true
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: silent && q.Verb == native.RoleCallVerbClaim}
		}
		r.start(t)
		after(3 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordStill)
		r.SetRights(rights("other"))
		after(3 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordStill)
		r.svc.with(func() { silent = false })
		after(6 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordStill, nativeclient.WordHeld, nativeclient.WordMoves)
	})
}

func TestCase_P16_TheHostPutsOffAMessageOfAnEarlierPage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const half, looksAt = 100, 10
		r := newRig(t, reviewer)
		r.config.Rights = rights("narrow")
		r.svc.pageLooksAt = looksAt
		hidden := func() {
			for range half {
				id := r.svc.store(reviewer, "hidden")
				r.svc.with(func() {
					for _, m := range r.svc.mail[reviewer] {
						m.hidden = m.hidden || m.copy.Copy == id
					}
				})
			}
		}
		hidden()
		r.svc.store(reviewer, "in the middle")
		hidden()
		r.svc.store(reviewer, "at the end")
		hostAnswers(r, func(*given) *nativeclient.Answer { return new(nativeclient.NotNow) })
		r.svc.pushEachMinute(t.Context(), reviewer)
		r.start(t)
		after(150 * time.Second)
		if texts := r.host.texts(reviewer); len(texts) < 2 || slices.Contains(texts, "at the end") {
			t.Fatalf("the host got %q, want the message in the middle again and again", texts)
		}
		hostAnswers(r, func(*given) *nativeclient.Answer { return new(nativeclient.Handled) })
		after(10 * time.Second)
		if texts := r.host.texts(reviewer); texts[len(texts)-1] != "at the end" {
			t.Fatalf("the host got %q, want the last message at the end", texts)
		}
		pages := 0
		for i, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
			if q.After == 0 && i > 0 {
				break
			}
			pages++
		}
		if pages < 2*half/looksAt {
			t.Errorf("the first read was left after %d pages, want all %d", pages, 2*half/looksAt)
		}
	})
}

func TestCase_P16(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const pages, looksAt = 100, 10
		r := newRig(t, reviewer)
		r.config.Rights = rights("narrow")
		r.svc.pageLooksAt = looksAt
		for range pages * looksAt {
			r.svc.store(reviewer, "hidden")
		}
		r.svc.with(func() {
			for _, m := range r.svc.mail[reviewer] {
				m.hidden = true
			}
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbCatchup {
					return &treatment{delay: 2*time.Second - lag}
				}
				return nil
			}
		})
		r.svc.store(reviewer, "seen")
		r.svc.pushEachMinute(t.Context(), reviewer)
		r.start(t)
		after((pages + 5) * 2 * time.Second)
		wantTexts(t, r, reviewer, "seen")

		after(20 * time.Minute)
		var scans []int
		for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
			if q.After == 0 {
				scans = append(scans, 0)
			}
			scans[len(scans)-1]++
		}
		reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(scans) > 1 {
			pushWithin(t, "the read for the pushes follows the last page after", reads[scans[0]].At.Sub(reads[scans[0]-1].At), 2*time.Second-lag, 2*time.Second+lag)
		}
		if len(scans) < 4 {
			t.Fatalf("the mailbox was read %d times from the first copy in 20 minutes, want once for the pushes during each read", len(scans))
		}
		for i, n := range scans[:len(scans)-1] {
			if n < pages {
				t.Errorf("read %d from the first copy was left after %d pages, want all %d", i+1, n, pages)
			}
		}
	})
}

func TestCase_P16_OneReadFollowsForAllThePushes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const pages, looksAt = 100, 10
		r := newRig(t, reviewer)
		r.svc.pageLooksAt = looksAt
		r.config.Rights = rights("narrow")
		for range pages * looksAt {
			r.svc.store(reviewer, "hidden")
		}
		r.svc.with(func() {
			for _, m := range r.svc.mail[reviewer] {
				m.hidden = true
			}
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbCatchup {
					return &treatment{delay: 2*time.Second - lag}
				}
				return nil
			}
		})
		r.start(t)
		for range 3 {
			after(time.Minute)
			r.svc.push(reviewer)
		}
		after(20 * time.Minute)
		fromTheFirst := 0
		for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
			if q.After == 0 {
				fromTheFirst++
			}
		}
		if fromTheFirst != 2 {
			t.Errorf("the mailbox is read %d times from the first copy, want once at the start and once for the three pushes", fromTheFirst)
		}
	})
}

func TestCase_P14(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		stands time.Duration
		dial   func(context.Context, nativeclient.Events) (nativeclient.Connection, error)
	}{
		{"each attempt is refused", 0, func(context.Context, nativeclient.Events) (nativeclient.Connection, error) {
			return nil, errors.New("connection refused")
		}},
		{"each attempt hangs", 0, func(ctx context.Context, _ nativeclient.Events) (nativeclient.Connection, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}},
		{"each connection is dropped", 0, func(_ context.Context, events nativeclient.Events) (nativeclient.Connection, error) {
			events.Lost(errors.New("the server closed the connection"))
			return droppedConnection{}, nil
		}},
		{"each connection is dropped after nine seconds", 9 * time.Second, func(_ context.Context, events nativeclient.Events) (nativeclient.Connection, error) {
			time.AfterFunc(9*time.Second, func() { events.Lost(errors.New("the server closed the connection")) })
			return droppedConnection{}, nil
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				roles := []nativeclient.Role{reviewer, tester}
				r := newRig(t, roles...)
				type attempt struct{ begun, ended time.Time }
				var mu sync.Mutex
				var attempts []*attempt
				back := time.Now().Add(10 * time.Minute)
				r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
					a := &attempt{begun: time.Now()}
					mu.Lock()
					attempts = append(attempts, a)
					tooMany := len(attempts) > 100
					mu.Unlock()
					defer func() {
						mu.Lock()
						defer mu.Unlock()
						a.ended = time.Now()
					}()
					if !a.begun.Before(back) {
						return r.svc.dial(ctx, rights, events)
					}
					if tooMany {
						<-ctx.Done()
					}
					return run.dial(ctx, events)
				}
				r.start(t)
				after(11 * time.Minute)

				mu.Lock()
				defer mu.Unlock()
				if len(attempts) > 100 {
					t.Fatalf("%d attempts were made in ten minutes, want a pause of seconds before each", len(attempts))
				}
				var pauses []time.Duration
				for i, a := range attempts {
					if a.ended.IsZero() {
						t.Fatalf("attempt %d has not ended after %s", i+1, time.Since(a.begun))
					}
					pushWithin(t, fmt.Sprintf("attempt %d takes", i+1), a.ended.Sub(a.begun), 0, 20*time.Second)
					if i > 0 {
						pauses = append(pauses, a.begun.Sub(attempts[i-1].ended)-run.stands)
						pushWithin(t, fmt.Sprintf("the pause before attempt %d", i+1), pauses[i-1], time.Second, 30*time.Second)
					}
				}
				pushGrownAndDrawn(t, pauses, time.Second)

				beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
				if len(beats) == 0 {
					t.Fatal("no heartbeat went on the new connection")
				}
				pushWithin(t, "the heartbeat after the connection stands", beats[0].At.Sub(attempts[len(attempts)-1].ended), 0, lag)
				for _, role := range roles {
					wantHeard(t, r, role, nativeclient.WordStill, nativeclient.WordHeld, nativeclient.WordMoves)
					if still := wordsOf(r, role, nativeclient.WordStill); len(still) == 1 {
						pushWithin(t, role.String()+" is said to stand still from the start on", still[0].Since.Sub(attempts[0].begun), 0, 0)
						pushWithin(t, role.String()+" is said to stand still after", still[0].At.Sub(attempts[0].begun), 2*time.Minute, 2*time.Minute+time.Second)
					}
					logged := slices.DeleteFunc(logOf(t, r, role), func(l logLine) bool { return l.Level != "ERROR" })
					if len(logged) != 1 {
						t.Errorf("%d errors were logged of %s, want one: %+v", len(logged), role, logged)
					}
					wantHeld(t, r, role, r.svc.leaseOf(role).epoch)
				}
				named := slices.DeleteFunc(r.logs.lines("ERROR"), func(line string) bool { return !strings.Contains(line, `"role":`) })
				if len(named) != len(roles) {
					t.Errorf("%d errors name a role, want one for each: %q", len(named), named)
				}
			})
		})
	}
}

type pushNetwork struct {
	lookup func(context.Context) ([]string, error)
	dial   func(context.Context) (net.Conn, error)
	dials  int32
}

func (n *pushNetwork) LookupHost(ctx context.Context, _ string) ([]string, error) {
	return n.lookup(ctx)
}

func (n *pushNetwork) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	atomic.AddInt32(&n.dials, 1)
	return n.dial(ctx)
}

func TestCase_P14_ADialThroughNATSIsOneAttempt(t *testing.T) {
	t.Parallel()
	finds := func(context.Context) ([]string, error) { return []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}, nil }
	for _, run := range []struct {
		name    string
		network pushNetwork
		dials   int32
	}{
		{"each address refuses", pushNetwork{lookup: finds, dial: func(context.Context) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}}, 3},
		{"the server closes the connection", pushNetwork{lookup: finds, dial: func(context.Context) (net.Conn, error) {
			end, server := net.Pipe()
			return end, server.Close()
		}}, 1},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dial := nativeclient.NATS(nativeclient.NATSConfig{
					Servers: []string{"nats://hub.example:4222"}, Session: mySession, Name: "test", Resolver: &run.network, Dialer: &run.network,
				})
				begun := time.Now()
				c, err := dial(t.Context(), rights("full"), nativeclient.Events{})
				if err == nil {
					c.Close()
					t.Fatal("the dial made a connection")
				}
				pushWithin(t, "the dial fails after", time.Since(begun), 0, 0)
				if dials := atomic.LoadInt32(&run.network.dials); dials != run.dials {
					t.Errorf("the dial tried %d addresses, want %d", dials, run.dials)
				}
			})
		})
	}
}

func TestCase_P15(t *testing.T) {
	t.Parallel()
	const private = "private words"
	place := func(window, layout string) *native.TmuxPlace {
		return &native.TmuxPlace{Socket: "s", ServerPID: "1", SessionName: "n", WindowID: "@1", WindowName: window, PaneID: "%1", Layout: layout}
	}
	in := func(text string, most int) string {
		return private + strings.Repeat(text, (most-len(private))/len(text))
	}
	type presence = func(p *native.Presence)
	title := func(text string) presence { return func(p *native.Presence) { p.Title = text } }
	dir := func(text string) presence { return func(p *native.Presence) { p.Dir = text } }
	tmux := func(place *native.TmuxPlace) presence { return func(p *native.Presence) { p.TmuxPlace = place } }
	for _, run := range []struct {
		name        string
		given, sent presence
		field       string
		bytes       int
	}{
		{"a title that is too long", title(in("\u00e9", 2013)), title(in("\u00e9", native.PresenceTitleMaxBytes)), "title", 2013},
		{"a title of characters of four bytes that is too long", title(in("\U0001F600", 4013)), title(in("\U0001F600", native.PresenceTitleMaxBytes)), "title", 4013},
		{"a title with half a character that is too long", title(private + "\xc3" + strings.Repeat("w", 2000)), title(private + "\uFFFD" + strings.Repeat("w", native.PresenceTitleMaxBytes-len(private)-len("\uFFFD"))), "title", 2014},
		{"a title of two lines", title(private + "\nand more"), title(private + " and more"), "title", 22},
		{"a title in colour", title("\x1b[31m" + private), title(" [31m" + private), "title", 18},
		{"half a character in the title", title(private + "\xc3"), title(private + "\uFFFD"), "title", 14},
		{"a directory that is too long", dir(in("\u00e9", 5013)), dir(in("\u00e9", native.PresenceDirMaxBytes)), "dir", 5013},
		{"a directory of two lines", dir(private + "\n"), dir(private + " "), "dir", 14},
		{"half a character in the directory", dir(private + "\xc3"), dir(private + "\uFFFD"), "dir", 14},
		{"a machine", func(p *native.Presence) { p.MachineID = in("m", 313) }, func(p *native.Presence) { p.MachineID = in("m", native.PresenceMachineIDMaxBytes) }, "machine_id", 313},
		{"a machine's label", func(p *native.Presence) { p.MachineLabel = private + "\xff" }, func(p *native.Presence) { p.MachineLabel = private + "\uFFFD" }, "machine_label", 14},
		{"a capability", func(p *native.Presence) { p.Capabilities = []string{"steer", private} }, func(p *native.Presence) { p.Capabilities = []string{"steer"} }, "capabilities", 19},
		{"a window name that is too long", tmux(place(in("w", 313), "l")), tmux(place(in("w", native.PresenceTmuxNameMaxBytes), "l")), "tmux_place.window_name", 313},
		{"a layout of two lines", tmux(place("w", private+"\n")), tmux(place("w", "")), "tmux_place.layout", 14},
		{"a tmux place without a socket", tmux(&native.TmuxPlace{ServerPID: "1", SessionName: private, WindowID: "@1", PaneID: "%1"}), tmux(nil), "tmux_place", 0},
		{"a tmux place that fits", tmux(place("w", "l")), tmux(place("w", "l")), "", 0},
	} {
		for _, later := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, later %t", run.name, later), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					fits := r.config.Presence()
					fits.SessionID, fits.ClientInstanceID = mySession, myProcess
					sent := fits
					run.sent(&sent)
					var spoilt atomic.Bool
					spoilt.Store(!later)
					pushPresence(r, func(p *native.Presence) {
						if spoilt.Load() {
							run.given(p)
						}
					})
					r.start(t)
					after(time.Minute)
					spoilt.Store(true)
					after(10 * time.Minute)
					beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
					if len(beats) < 7 {
						t.Fatalf("%d heartbeats went out in eleven minutes, want one every 90 seconds whatever describes the session", len(beats))
					}
					for i, b := range beats {
						want, got := sent, *b.beat.Presence
						if later && i == 0 {
							want = fits
						}
						if len(got.Capabilities) == 0 {
							got.Capabilities = nil
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("heartbeat %d says %+v, want %+v", i+1, got, want)
						}
					}
					wantHeard(t, r, nativeclient.Role{})
					wantHeard(t, r, reviewer, nativeclient.WordHeld)
					pushLogged(t, r, "WARN", run.field, run.bytes)
					if strings.Contains(r.logs.String(), private) {
						t.Errorf("the log holds the text of the field: %s", r.logs)
					}
				})
			})
		}
	}
}

func TestCase_P15_AnIDIsNeverChanged(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		spoil func(*nativeclient.Config)
		field string
	}{
		"the session's id":                {func(c *nativeclient.Config) { c.Session += "\n" }, "session id"},
		"a process that is too long":      {func(c *nativeclient.Config) { c.ClientInstanceID = strings.Repeat("p", 1000) }, "client instance id"},
		"half a character in the process": {func(c *nativeclient.Config) { c.ClientInstanceID += "\xc3" }, "client instance id"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				run.spoil(&r.config)
				if s, err := nativeclient.Start(r.config); err == nil || !strings.Contains(err.Error(), run.field) {
					t.Fatalf("the session starts as %v with the error %v, want one that names the %s", s, err, run.field)
				}
				after(10 * time.Minute)
				if beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}); len(beats) != 0 {
					t.Errorf("%d heartbeats go out, want none under an id that was changed", len(beats))
				}
			})
		})
	}
}

func TestStartRefusesAProcessIDThatNoPresenceTakes(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{
		"none":                 "",
		"one that is too long": strings.Repeat("p", native.PresenceClientInstanceIDMaxBytes+1),
		"one of two lines":     "a\nb",
		"half a character":     "a\xc3",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.config.ClientInstanceID = id
			if s, err := nativeclient.Start(r.config); err == nil {
				s.Close()
				t.Errorf("a session started with the process id %q", id)
			}
		})
	}
}

func pushPresence(r *rig, with func(p *native.Presence)) {
	given := r.config.Presence
	r.config.Presence = func() native.Presence {
		p := given()
		with(&p)
		return p
	}
}

func pushLogged(t *testing.T, r *rig, level, field string, bytes int) {
	t.Helper()
	lines := append(r.logs.lines("WARN"), r.logs.lines("ERROR")...)
	if field == "" {
		if len(lines) != 0 {
			t.Errorf("the log warns with %q, want no word", lines)
		}
		return
	}
	want := fmt.Sprintf(`"field":%q,"bytes":%d`, field, bytes)
	if len(lines) != 1 || len(r.logs.lines(level)) != 1 || !strings.Contains(lines[0], want) {
		t.Errorf("the log warns with %q, want one line of the level %s with %s", lines, level, want)
	}
}

func TestCase_P5_TheConnectionBreaksEachMinute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		silent := true
		r.svc.treat = func(q request, _ int) *treatment {
			if silent && q.Verb == native.RoleCallVerbCatchup {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.svc.store(reviewer, "one")
		r.start(t)
		for range 20 {
			after(time.Minute)
			r.svc.lose(nil)
		}
		first := r.svc.nth(native.RoleCallVerbCatchup, reviewer, 1).At
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)
		if still := wordsOf(r, reviewer, nativeclient.WordStill); len(still) == 1 {
			pushWithin(t, "the role is said to stand still after", still[0].At.Sub(first), 2*time.Minute, 2*time.Minute+time.Second)
			pushWithin(t, "it is said to stand still from the first read on", still[0].Since.Sub(first), 0, 0)
		}
		if lines := r.logs.lines("ERROR"); len(lines) != 1 || !strings.Contains(lines[0], native.RoleCallVerbCatchup) {
			t.Errorf("the errors are %q, want one that names the read", lines)
		}
		r.svc.with(func() { silent = false })
		after(time.Minute)
		wantTexts(t, r, reviewer, "one")
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
	})
}

func TestCase_P14_AnIdleSessionLosesItsConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		roles := []nativeclient.Role{reviewer, tester}
		r := newRig(t, roles...)
		r.start(t)
		after(time.Minute)
		lost := time.Now()
		r.svc.lose(errors.New("the server is not there"))
		after(10 * time.Minute)
		for _, role := range roles {
			wantHeard(t, r, role, nativeclient.WordHeld, nativeclient.WordStill)
			if still := wordsOf(r, role, nativeclient.WordStill); len(still) == 1 {
				pushWithin(t, role.String()+" is said to stand still from the loss on", still[0].Since.Sub(lost), 0, lag)
				pushWithin(t, role.String()+" is said to stand still after", still[0].At.Sub(lost), 2*time.Minute, 2*time.Minute+time.Second)
			}
		}
		if lines := r.logs.lines("ERROR"); len(lines) != len(roles) {
			t.Errorf("the errors are %q, want one for each role", lines)
		}
		r.svc.with(func() { r.svc.refuse = nil })
		after(time.Minute)
		for _, role := range roles {
			wantHeard(t, r, role, nativeclient.WordHeld, nativeclient.WordStill, nativeclient.WordMoves)
		}
	})
}

func TestCase_P4_TheWaitOfAReadThatWasGivenUp(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name     string
		handBack bool
		release  *treatment
	}{
		{"the release takes three seconds", false, &treatment{delay: 3 * time.Second}},
		{"the hand-back takes three seconds", true, &treatment{delay: 3 * time.Second}},
		{"the first release is lost", false, &treatment{loseRequest: true}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				reads, releases := 0, 0
				armed := false
				r.svc.treat = func(q request, _ int) *treatment {
					switch q.Verb {
					case native.RoleCallVerbCatchup:
						if armed {
							if reads++; reads == 1 {
								return &treatment{answer: unavailable(q.Verb, 10*time.Minute), delay: 2 * time.Second}
							}
						}
					case native.RoleCallVerbRelease:
						if releases++; releases == 1 {
							return run.release
						}
					}
					return nil
				}
				r.start(t)
				after(5 * time.Second)
				r.svc.with(func() { armed = true })
				r.svc.store(planner, "one")
				after(time.Second)
				if run.handBack {
					r.HandBack(planner)
				} else {
					r.Release(planner)
				}
				after(10 * time.Second)
				tenureClaim(t, r, planner, false)
				after(time.Second)
				if n := len(r.host.of(planner)); n != 1 {
					t.Errorf("a second after the new claim the host has %d messages, want 1: the answer to a read that was given up named a wait", n)
				}
			})
		})
	}
}

func TestCase_P9_ARefusalAfterAHeartbeatThatWasTaken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb != native.HeartbeatVerb || n != 2 && n != 9 {
				return nil
			}
			return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
				RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest},
			}))}
		}
		r.start(t)
		after(30 * time.Minute)
		wantHeard(t, r, nativeclient.Role{}, nativeclient.WordHeartbeatRefused, nativeclient.WordHeartbeatRefused)
	})
}

func TestCase_P4_AWaitOfMoreThanADay(t *testing.T) {
	t.Parallel()
	for _, c := range pushRoleCalls {
		for _, days := range []uint64{1, 30, 200_000} {
			for name, changes := range map[string]func(*rig){
				"the connection stays":  func(*rig) {},
				"the connection breaks": func(r *rig) { r.svc.lose(nil) },
				"the rights change":     func(r *rig) { r.SetRights(rights("other")) },
			} {
				t.Run(fmt.Sprintf("%s, %d days, %s", c.verb, days, name), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r := c.start(t, func(n int) *treatment {
							if n == 1 {
								return &treatment{answer: unavailableFor(c.verb, days*24*60*60*1000)}
							}
							return nil
						}, func(times *nativeclient.Times) {
							if c.verb != native.RoleCallVerbRead {
								times.Heartbeat = time.Hour
							}
						})
						answered := c.sent(r)[0].At.Add(2 * lag)
						after(time.Until(answered.Add(time.Hour)))
						changes(r)
						if c.verb == native.RoleCallVerbRead {
							after(time.Second)
							tenureClaim(t, r, reviewer, true)
						}
						deadline := answered.Add(24 * time.Hour)
						after(time.Until(deadline.Add(-time.Millisecond)))
						if n := len(c.sent(r)); n != 1 {
							t.Errorf("the %s goes %d times within the day, want once", c.verb, n)
						}
						after(time.Millisecond)
						if sent := c.sent(r); len(sent) != 2 || !sent[1].At.Equal(deadline) {
							t.Errorf("the calls of %s are %+v, want the second exactly 24 hours after the answer", c.verb, sent)
						}
						after(time.Second)
						wantTexts(t, r, reviewer, c.mail...)
						readingUnread(t, r, reviewer, 0)
						if free := r.svc.leaseOf(reviewer).free; free != (c.verb == native.RoleCallVerbRelease) {
							t.Errorf("the role is free %t after the %s", free, c.verb)
						}
					})
				})
			}
		}
	}
}

func TestCase_P8_TheServicePushesOnlyToALiveHolder(t *testing.T) {
	t.Parallel()
	const lastPush, waits, heardAgain = 5 * time.Minute, 10 * time.Minute, 62 * time.Minute
	for name, isToldToWait := range map[string]bool{"each read is answered": false, "the service names a wait for one read": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				begun, waitsFrom := time.Now(), time.Time{}
				r.svc.treat = func(q request, _ int) *treatment {
					switch at := time.Since(begun); {
					case q.Verb == native.HeartbeatVerb && at > time.Minute && at < heardAgain:
						return &treatment{loseRequest: true}
					case q.Verb == native.RoleCallVerbCatchup && isToldToWait && at > 20*time.Minute && waitsFrom.IsZero():
						waitsFrom = time.Now()
						return &treatment{answer: unavailable(q.Verb, waits)}
					}
					return nil
				}
				r.start(t)
				var texts []string
				for _, minute := range []time.Duration{2, 4, 6, 8, 30, 59} {
					after(time.Until(begun.Add(minute * time.Minute)))
					texts = append(texts, fmt.Sprint(int(minute)))
					r.svc.storeCopy(reviewer, body(texts[len(texts)-1]), "envoy.roles.v1.send.session."+otherSession+".c1", minute*time.Minute < lastPush)
					after(95 * time.Second)
					if !isToldToWait || minute != 30 {
						wantTexts(t, r, reviewer, texts...)
					}
				}
				after(time.Until(begun.Add(heardAgain + time.Minute)))
				wantHeard(t, r, nativeclient.Role{}, nativeclient.WordStill, nativeclient.WordMoves)
				reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
				var last time.Time
				for _, read := range reads {
					if least := 90 * time.Second; read.At.Sub(begun) > lastPush && read.At.Sub(last) < least {
						t.Errorf("a read goes %s after the one before, want %s or more", read.At.Sub(last), least)
					}
					if since := read.At.Sub(waitsFrom); !waitsFrom.IsZero() && since > 0 && since < waits {
						t.Errorf("a read goes %s after one that was told to wait %s", since, waits)
					}
					last = read.At
				}
				after(15 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != len(reads) {
					t.Errorf("%d reads go once a heartbeat is answered, want none without a push", n-len(reads))
				}
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are not confirmed", n)
				}
			})
		})
	}
}

func TestCase_P8_AHeartbeatThatIsRefusedDoesNotStand(t *testing.T) {
	t.Parallel()
	const lastPush, standsAgain = 5 * time.Minute, 62 * time.Minute
	for _, code := range []native.HeartbeatRefusalCode{native.HeartbeatRefusalBadRequest, "not_allowed"} {
		for name, silent := range map[string][2]time.Duration{
			"from the second heartbeat on":           {},
			"after ten minutes without an answer":    {time.Minute, 10 * time.Minute},
			"with ten minutes of silence in between": {10 * time.Minute, 20 * time.Minute},
		} {
			t.Run(fmt.Sprintf("%s, %s", code, name), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					begun := time.Now()
					r.svc.treat = func(q request, _ int) *treatment {
						switch at := time.Since(begun); {
						case q.Verb != native.HeartbeatVerb || at < time.Minute || at > standsAgain:
							return nil
						case at >= silent[0] && at < silent[1]:
							return &treatment{loseRequest: true}
						}
						return &treatment{answer: fmt.Appendf(nil, `{"request_id":%q,"refusal":{"code":%q}}`, q.beat.RequestID, code)}
					}
					r.start(t)
					var texts []string
					for _, minute := range []time.Duration{2, 4, 6, 8, 30, 59} {
						after(time.Until(begun.Add(minute * time.Minute)))
						if minute == 30 {
							tenureClaim(t, r, planner, false)
							after(time.Second)
							pushWithin(t, "the claim of one more role goes after", r.svc.nth(native.RoleCallVerbClaim, planner, 1).At.Sub(begun), minute*time.Minute, minute*time.Minute+lag)
							wantHeard(t, r, planner, nativeclient.WordHeld)
						}
						texts = append(texts, fmt.Sprint(int(minute)))
						r.svc.storeCopy(reviewer, body(texts[len(texts)-1]), "envoy.roles.v1.send.session."+otherSession+".c1", minute*time.Minute < lastPush)
						after(95 * time.Second)
						wantTexts(t, r, reviewer, texts...)
					}
					if refused := wordsOf(r, nativeclient.Role{}, nativeclient.WordHeartbeatRefused); len(refused) != 1 || refused[0].Reason != string(code) {
						t.Errorf("the host hears %+v of refused heartbeats, want one word with %s", refused, code)
					}
					after(time.Until(begun.Add(standsAgain + 2*time.Minute)))
					beats, refusals := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}), 0
					for i, beat := range beats[1:] {
						if at := beats[i].At.Sub(begun); at >= time.Minute && at <= standsAgain && (at < silent[0] || at >= silent[1]) {
							refusals++
							pushWithin(t, "the heartbeat behind a refused one goes after", beat.At.Sub(beats[i].At), 90*time.Second-lag, 90*time.Second+lag)
						}
					}
					if refusals < 30 {
						t.Errorf("%d heartbeats are refused in the hour, want 30 or more", refusals)
					}
					wantHeld(t, r, reviewer, r.svc.nth(native.RoleCallVerbCatchup, reviewer, 1).Epoch)
					reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
					var last time.Time
					for _, read := range reads {
						if last.Sub(begun) > lastPush {
							pushWithin(t, "a read goes after the one before", read.At.Sub(last), 90*time.Second, 90*time.Second+lag)
						}
						last = read.At
					}
					after(15 * time.Minute)
					if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != len(reads) {
						t.Errorf("%d reads go once a heartbeat stands, want none without a push", n-len(reads))
					}
				})
			})
		}
	}
}

func TestCase_P8_TheConnectionBreaksEachMinute(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(*rig){
		"it comes back after half a second": func(r *rig) {
			r.svc.lose(errors.New("the server is not there"))
			after(500 * time.Millisecond)
			r.svc.with(func() { r.svc.refuse = nil })
		},
		"it comes back after twenty seconds": func(r *rig) {
			r.svc.lose(errors.New("the server is not there"))
			after(20 * time.Second)
			r.svc.with(func() { r.svc.refuse = nil })
		},
		"it is dialled again at once": func(r *rig) { r.svc.lose(nil) },
		"it is replaced for new rights": func(r *rig) {
			next := "other"
			if r.svc.last(native.RoleCallVerbClaim, reviewer).Authority == next {
				next = "full"
			}
			r.SetRights(rights(next))
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				silent := true
				r.svc.treat = func(q request, _ int) *treatment {
					if silent && q.Verb == native.HeartbeatVerb {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				first := time.Now()
				for minute := range 20 {
					after(time.Until(first.Add(time.Duration(minute+1) * time.Minute)))
					breaks(r)
				}
				session := nativeclient.Role{}
				wantHeard(t, r, session, nativeclient.WordStill)
				if still := wordsOf(r, session, nativeclient.WordStill); len(still) == 1 {
					pushWithin(t, "the host hears it after", still[0].At.Sub(first), 2*time.Minute, 2*time.Minute+lag)
					pushWithin(t, "it is said to hold from the first heartbeat on", still[0].Since.Sub(first), 0, 0)
				}
				if n := len(r.logs.lines("ERROR")); n != 1 {
					t.Errorf("%d errors were logged, want one: %q", n, r.logs.lines("ERROR"))
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				r.svc.with(func() { silent = false })
				breaks(r)
				after(time.Minute)
				wantHeard(t, r, session, nativeclient.WordStill, nativeclient.WordMoves)
			})
		})
	}
}

func TestCase_P8_NoConnectionLastsAsLongAsTheAnswerTakes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.HeartbeatVerb {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		first := time.Now()
		r.start(t)
		for time.Since(first) < 10*time.Minute {
			after(5 * time.Second)
			r.svc.lose(nil)
		}
		session := nativeclient.Role{}
		wantHeard(t, r, session, nativeclient.WordStill)
		if still := wordsOf(r, session, nativeclient.WordStill); len(still) == 1 {
			pushWithin(t, "the host hears it after", still[0].At.Sub(first), 2*time.Minute, 2*time.Minute+lag)
		}
	})
}

func TestCase_P4_NotNowToAnOlderMessageKeepsTheWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "old")
		armed := false
		r.svc.treat = func(q request, _ int) *treatment {
			if armed && q.Verb == native.RoleCallVerbCatchup {
				armed = false
				return &treatment{answer: unavailable(q.Verb, 10*time.Minute), delay: time.Second}
			}
			return nil
		}
		r.start(t)
		after(2 * time.Second)
		pushReconnect(r)
		after(5 * time.Second)
		r.svc.with(func() { armed = true })
		r.svc.store(reviewer, "new")
		after(500 * time.Millisecond)
		reads := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.NotNow)
		after(9 * time.Minute)
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)) - reads; n != 0 {
			t.Errorf("%d reads went out in the ten minutes that the service named", n)
		}
	})
}

func TestCase_P5_AClaimAnswersWhatTheReadAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(130 * time.Second)
		silent, waits := true, true
		r.svc.treat = func(q request, _ int) *treatment {
			switch {
			case silent && q.Verb == native.RoleCallVerbRead:
				return &treatment{loseRequest: true}
			case waits && q.Verb == native.RoleCallVerbClaim:
				waits = false
				return &treatment{answer: unavailable(q.Verb, time.Minute)}
			}
			return nil
		}
		old := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, old)
		after(time.Second)
		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		tenureClaim(t, r, reviewer, false)
		after(90 * time.Second)
		if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
			t.Fatalf("the session does not hold the role: %+v", l)
		}
		r.svc.with(func() { silent = false })
		after(10 * time.Minute)
		for _, w := range r.host.heard(reviewer) {
			if w == nativeclient.WordStill || w == nativeclient.WordMoves {
				t.Errorf("every call was answered since the role was held again, and the host heard %v", r.host.heard(reviewer))
				break
			}
		}
	})
}

func TestCase_P5_ALookGoesOutOnADeadConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		silent := false
		r.svc.treat = func(q request, _ int) *treatment {
			if silent {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(89 * time.Second)
		r.svc.with(func() { silent = true })
		r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
		after(40 * time.Second)
		r.svc.with(func() { silent = false })
		r.svc.lose(nil)
		after(10 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
		if errs := r.logs.lines("ERROR"); len(errs) != 0 {
			t.Errorf("an outage of 40 seconds is no standstill, and the log has %q", errs)
		}
	})
}

func TestANewWordOfTheHostEndsTheLibrarysOwnPauseOfAClaim(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("the service named the pause %t", named), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, _ int) *treatment {
					if named && q.Verb == native.RoleCallVerbClaim {
						return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
					}
					return &treatment{loseRequest: q.Verb == native.RoleCallVerbClaim}
				}
				r.start(t)
				tenureClaim(t, r, reviewer, false)
				if !named {
					r.svc.await(native.RoleCallVerbClaim, reviewer, 5, 10*time.Millisecond)
				}
				after(6 * time.Second)
				claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
				tenureClaim(t, r, reviewer, false)
				after(10 * time.Millisecond)
				if named {
					tenureCount(t, r, native.RoleCallVerbClaim, reviewer, claims)
				} else {
					tenureCount(t, r, native.RoleCallVerbClaim, reviewer, claims+1)
				}
			})
		})
	}
}
