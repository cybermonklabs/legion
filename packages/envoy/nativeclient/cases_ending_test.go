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

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

var (
	endBound    = nativeclient.DefaultTimes().End
	endFarewell = nativeclient.DefaultTimes().Farewell
)

func endHandlesAll(r *rig, items []*given) {
	for _, g := range items {
		r.host.answer(g, nativeclient.Handled)
	}
}

func TestCase_E1(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name     string
		stuck    bool
		unheard  int
		farewell time.Duration
	}{
		{"the open calls end", false, 1, 1500 * time.Millisecond},
		{"one open call does not end", true, 1, 1500 * time.Millisecond},
		{"no answer to end comes", false, 1000, endFarewell + lag},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer, tester)
				r.host.answers = nil
				ends := 0
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb != native.HeartbeatVerb || q.beat.End == "" {
						return nil
					}
					if ends++; ends <= run.unheard {
						return &treatment{loseAnswer: true}
					}
					return nil
				}
				begun := time.Now()
				r.start(t)
				after(time.Second)
				epochs := map[nativeclient.Role]uint64{reviewer: r.svc.leaseOf(reviewer).epoch, tester: r.svc.leaseOf(tester).epoch}
				var texts []string
				for i := range 17 {
					texts = append(texts, fmt.Sprintf("m%02d", i))
					r.svc.store(reviewer, texts[i])
				}
				r.svc.store(tester, "t1")
				after(84 * time.Second)
				if n := len(r.host.open(reviewer)); n != 16 {
					t.Fatalf("the host has %d messages, want 16 and one that waits", n)
				}

				asked := time.Now()
				due := begun.Add(nativeclient.DefaultTimes().Heartbeat)
				over := make(chan time.Time, 1)
				go func() {
					r.End(context.Background())
					over <- time.Now()
				}()
				after(time.Second)
				r.svc.store(reviewer, "late")
				after(time.Until(due.Add(-600 * time.Millisecond)))
				open := append(r.host.open(reviewer), r.host.open(tester)...)
				if run.stuck {
					open = open[1:]
				}
				endHandlesAll(r, open)
				after(time.Minute)

				var ended time.Time
				select {
				case ended = <-over:
				default:
					t.Fatal("the end does not end")
				}
				wantTexts(t, r, reviewer, texts[:16]...)
				wantTexts(t, r, tester, "t1")
				beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
				at := slices.IndexFunc(beats, func(q request) bool { return q.beat.End != "" })
				if at < 0 {
					t.Fatal("no heartbeat said that the process ends")
				}
				first := beats[at].At
				if run.stuck {
					pushWithin(t, "the wait for the call that does not end", first.Sub(asked), endBound, endBound+lag)
				} else if !first.Before(due) || !ended.After(due) {
					t.Fatalf("the first end went at %s and the last thing at %s, so no heartbeat was due between them", first, ended)
				}
				for _, q := range beats[at:] {
					if q.beat.Presence != nil {
						t.Errorf("a heartbeat with a presence went %s after the first end", q.At.Sub(first))
					} else if q.beat.End != myProcess {
						t.Errorf("an end names the process %q, want %q", q.beat.End, myProcess)
					}
				}
				if n := len(beats) - at; run.unheard == 1 && n != 2 {
					t.Errorf("end went %d times, want once more after the lost answer and not after it was heard", n)
				} else if run.unheard > 1 && n < 3 {
					t.Errorf("end went %d times in %s without an answer, want it again and again", n, endFarewell)
				}
				pushWithin(t, "the end after the first `end`", ended.Sub(first), 0, run.farewell)
				alive := false
				r.svc.with(func() { alive = r.svc.presence[myProcess] })
				if alive {
					t.Error("the process still has a presence")
				}

				receipts := append(r.svc.sent(native.RoleCallVerbReceipt, reviewer), r.svc.sent(native.RoleCallVerbReceipt, tester)...)
				if len(receipts) != len(open) {
					t.Errorf("%d receipts went out for %d answers of the host", len(receipts), len(open))
				}
				for _, q := range receipts {
					if !q.At.Before(first) {
						t.Errorf("a receipt went %s after the first end", q.At.Sub(first))
					}
				}
				if n, want := r.svc.unread(reviewer)+r.svc.unread(tester), 19-len(open); n != want {
					t.Errorf("%d messages are unread, want %d", n, want)
				}
				for role, epoch := range epochs {
					if n := len(r.svc.sent(native.RoleCallVerbRelease, role)); n != 0 {
						t.Errorf("%s was released %d times", role, n)
					}
					wantHeld(t, r, role, epoch)
					for _, verb := range []string{native.RoleCallVerbCatchup, native.RoleCallVerbClaim} {
						for _, q := range r.svc.sent(verb, role) {
							if !q.At.Before(asked) {
								t.Errorf("a %s of %s went %s after the end was asked for", verb, role, q.At.Sub(asked))
							}
						}
					}
				}
			})
		})
	}
}

func TestCase_E1_TheEndDoesNotWaitForReceiptsPastItsBound(t *testing.T) {
	t.Parallel()
	for _, within := range []time.Duration{0, time.Second} {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.host.answers = handles
			r.svc.treat = func(q request, _ int) *treatment {
				return &treatment{loseRequest: q.Verb == native.RoleCallVerbReceipt}
			}
			r.start(t)
			after(2 * time.Second)
			r.svc.store(reviewer, "one")
			after(time.Second)
			ctx, bound := context.Background(), 10*time.Second
			if within > 0 {
				limited, cancel := context.WithTimeout(ctx, within)
				defer cancel()
				ctx, bound = limited, within
			}
			began := time.Now()
			r.End(ctx)
			if took := time.Since(began); took > bound+4*lag {
				t.Errorf("the end takes %s while a receipt has no answer, want at most %s", took, bound)
			}
			if last := r.svc.last(native.HeartbeatVerb, nativeclient.Role{}); last.beat.End == "" {
				t.Error("the session says no goodbye")
			}
		})
	}
}

// A second End waits for the first one, and a sooner deadline of its own shortens both.
func TestASecondEndWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name                 string
		first, second, comes time.Duration
		silent               bool
		lasts                time.Duration
		says                 time.Duration
		reads                bool
	}{
		{name: "without a deadline", comes: time.Second, lasts: 4 * time.Second, says: 4*time.Second - 2*lag, reads: true},
		{name: "without a deadline, and the first has a minute", first: time.Minute, comes: time.Second, lasts: 20 * time.Second, says: 20*time.Second - 2*lag, reads: true},
		{name: "with a shorter deadline", first: 20 * time.Second, second: time.Second, comes: time.Second, silent: true, lasts: time.Second, says: 500 * time.Millisecond},
		{name: "with a shorter deadline than the library's own", second: time.Second, comes: time.Second, silent: true, lasts: time.Second, says: 500 * time.Millisecond},
		{name: "with a shorter deadline once the goodbye has no answer", first: 20 * time.Second, second: time.Second, comes: 16 * time.Second, silent: true, lasts: time.Second, says: -time.Second},
		{name: "with a longer deadline", first: 8 * time.Second, second: time.Minute, comes: time.Second, silent: true, lasts: 7 * time.Second, says: 3 * time.Second},
		{name: "without a deadline while nobody answers", first: 8 * time.Second, comes: time.Second, silent: true, lasts: 7 * time.Second, says: 3 * time.Second},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				if run.silent {
					r.svc.with(func() { r.svc.treat = func(request, int) *treatment { return &treatment{loseRequest: true} } })
				} else {
					time.AfterFunc(run.comes+run.lasts-4*lag, func() { endHandlesAll(r, r.host.open(reviewer)) })
				}
				first, cancelFirst := bounded(t, run.first)
				defer cancelFirst()
				go r.End(first)
				after(run.comes)

				second, cancelSecond := bounded(t, run.second)
				defer cancelSecond()
				asked := time.Now()
				r.End(second)
				pushWithin(t, "the second end", time.Since(asked), run.lasts-lag, run.lasts+lag)
				after(time.Minute)
				if unread := r.svc.unread(reviewer); (unread == 0) != run.reads {
					t.Errorf("%d messages are unread after the end", unread)
				}
				said := goodbyes(r)
				if len(said) == 0 {
					t.Fatal("no goodbye goes out")
				}
				pushWithin(t, "the first goodbye goes", said[0].At.Sub(asked), run.says-lag, run.says+lag)
			})
		})
	}
}

func bounded(t *testing.T, bound time.Duration) (context.Context, context.CancelFunc) {
	if bound == 0 {
		return context.WithCancel(t.Context())
	}
	return context.WithTimeout(t.Context(), bound)
}

func goodbyes(r *rig) (all []request) {
	for _, q := range r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}) {
		if q.beat.End != "" {
			all = append(all, q)
		}
	}
	return all
}

// E1 where something is in the way of the goodbye: a call of the host is open in each run.
func TestCase_E1_TheGoodbyeKeepsItsShare(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		bound   time.Duration
		before  func(*rig)
		treat   func(r *rig, q request, ends int) *treatment
		answers time.Duration
		within  time.Duration
	}{
		{name: "the host gives one second and the first end is lost", bound: time.Second, within: time.Second,
			treat: func(_ *rig, q request, ends int) *treatment {
				if ends == 1 {
					return &treatment{loseRequest: true}
				}
				return nil
			}},
		{name: "the host gives one second and the first end is answered unavailable for 20 seconds", bound: time.Second, within: time.Second,
			treat: func(_ *rig, q request, ends int) *treatment {
				if ends == 1 {
					return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
						RequestID: q.beat.RequestID,
						Refusal:   &native.HeartbeatRefusal{Code: native.HeartbeatRefusalUnavailable, RetryAfterMs: 20_000},
					}))}
				}
				return nil
			}},
		{name: "the host gives one second and the open call ends in it", bound: time.Second, answers: 200 * time.Millisecond, within: time.Second},
		{name: "the connection breaks under the first end", within: endBound + endFarewell,
			treat: func(r *rig, _ request, ends int) *treatment {
				if ends == 1 {
					go r.svc.lose(nil)
					return &treatment{loseRequest: true}
				}
				return nil
			}},
		{name: "a claim is due while the call is waited for", within: endBound + 2*lag,
			before: func(r *rig) { r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") }) }},
		{name: "a claim waits out the pause that the service named", within: endBound + 2*lag,
			before: func(r *rig) {
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && q.Role == reviewer {
						return &treatment{answer: unavailable(q.Verb, 4*time.Second)}
					}
					return nil
				}
			}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer, tester)
				r.host.answers = nil
				if run.before != nil {
					run.before(r)
				}
				r.svc.store(tester, "one")
				r.start(t)
				after(2 * time.Second)
				if n := len(r.host.open(tester)); n != 1 {
					t.Fatalf("%d calls of the host are open, want one", n)
				}
				ends, before := 0, r.svc.treat
				r.svc.with(func() {
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.HeartbeatVerb && q.beat.End != "" {
							ends++
							if run.treat != nil {
								return run.treat(r, q, ends)
							}
						}
						if before != nil {
							return before(q, n)
						}
						return nil
					}
				})

				ctx := context.Background()
				if run.bound > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, run.bound)
					defer cancel()
				}
				if run.answers > 0 {
					time.AfterFunc(run.answers, func() { endHandlesAll(r, r.host.open(tester)) })
				}
				asked := time.Now()
				r.End(ctx)
				pushWithin(t, "the end", time.Since(asked), 0, run.within)
				after(time.Minute)

				r.svc.with(func() {
					if r.svc.presence[myProcess] {
						t.Error("the process still has a presence")
					}
				})
				for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
					if !q.At.Before(asked) {
						t.Errorf("a claim went %s after the end was asked for", q.At.Sub(asked))
					}
				}

				beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
				at := slices.IndexFunc(beats, func(q request) bool { return q.beat.End != "" })
				if at < 0 {
					t.Fatal("no heartbeat said that the process ends")
				}
				var goodbyes []request
				for _, q := range beats[at:] {
					if q.beat.Presence != nil {
						t.Errorf("a heartbeat with a presence went %s after the first end", q.At.Sub(beats[at].At))
						continue
					}
					goodbyes = append(goodbyes, q)
				}
				if len(goodbyes) > 1 {
					pushWithin(t, "the second end goes after the first", goodbyes[1].At.Sub(goodbyes[0].At), 3*lag, time.Second)
				}
				receipts, answered := r.svc.sent(native.RoleCallVerbReceipt, tester), 0
				if run.answers > 0 {
					answered = 1
				}
				if len(receipts) != answered {
					t.Errorf("%d receipts went out for %d answers of the host before its bound", len(receipts), answered)
				}
				for _, q := range receipts {
					if !q.At.Before(beats[at].At) {
						t.Errorf("a receipt went %s after the first end", q.At.Sub(beats[at].At))
					}
				}
			})
		})
	}
}

func TestCase_E2(t *testing.T) {
	t.Parallel()
	for _, how := range []struct {
		mode string
		give func(*nativeclient.Session, nativeclient.Role)
	}{
		{native.RoleReleaseModeRelease, (*nativeclient.Session).Release},
		{native.RoleReleaseModeHandBack, (*nativeclient.Session).HandBack},
	} {
		for _, run := range []struct {
			answer string
			before func(s *service)
			waits  bool
		}{
			{answer: native.RoleEndResultDone},
			{answer: native.RoleEndResultSuperseded, before: func(s *service) { s.take(reviewer) }},
			{answer: native.RoleEndResultClaimAgain, before: func(s *service) { s.with(func() { delete(s.leases, reviewer) }) }},
			{answer: native.RoleEndResultUnavailable, waits: true},
		} {
			t.Run(how.mode+" answered "+run.answer, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					const pause = 20 * time.Second
					r := newRig(t, reviewer)
					r.svc.treat = func(q request, n int) *treatment {
						if run.waits && q.Verb == native.RoleCallVerbRelease && n == 1 {
							return &treatment{answer: unavailable(q.Verb, pause)}
						}
						return nil
					}
					r.start(t)
					after(time.Second)
					epoch := r.svc.leaseOf(reviewer).epoch
					if run.before != nil {
						run.before(r.svc)
					}
					asked := time.Now()
					how.give(r.Session, reviewer)
					after(time.Second)
					first := r.svc.sent(native.RoleCallVerbRelease, reviewer)
					if len(first) != 1 {
						t.Fatalf("%d releases went out, want one", len(first))
					}
					pushWithin(t, "the release goes after", first[0].At.Sub(asked), 0, lag)
					if first[0].release.Mode != how.mode || first[0].Epoch != epoch {
						t.Errorf("the release is %+v, want %s of epoch %d", first[0], how.mode, epoch)
					}
					if run.waits {
						after(pause + pause/4)
					}

					if s := r.Status()[0]; s.Held || s.Reason != nativeclient.ReasonNotHeld {
						t.Errorf("after %s the library says %+v, want that it does not hold the role", run.answer, s)
					}
					r.svc.store(reviewer, "later")
					pushRaw(r, reviewer.Name, epoch)
					after(15 * time.Minute)
					releases := r.svc.sent(native.RoleCallVerbRelease, reviewer)
					want := 1
					if run.waits {
						want = 2
					}
					if len(releases) != want {
						t.Fatalf("%d releases went out, want %d", len(releases), want)
					}
					if run.waits {
						pushWithin(t, "the release goes again after", releases[1].At.Sub(first[0].At.Add(2*lag)), pause, pause+pause/4)
					}
					if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != 1 {
						t.Errorf("the role was claimed %d times, want once at the start", n)
					}
					if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 1 {
						t.Errorf("the role was read %d times, want once at the start", n)
					}
					wantTexts(t, r, reviewer)
					if s := r.Status()[0]; s.Held {
						t.Errorf("a quarter of an hour later the library says %+v", s)
					}
					if l := r.svc.leaseOf(reviewer); (run.waits || run.answer == native.RoleEndResultDone) && !l.free && !l.handedBack {
						t.Errorf("the lease is %+v, want one that was given up", l)
					}
				})
			})
		}
	}
}

func TestCase_E3(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		stuck  bool
		silent bool
	}{
		{"all are answered", false, false},
		{"one open call does not end", true, false},
		{"the two receipts have no answer", false, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(g *given) *nativeclient.Answer {
					switch g.Text {
					case "one", "two":
						return &nativeclient.Handled
					case "six":
						return &nativeclient.NotNow
					}
					return nil
				}
				var owed []string
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbReceipt && slices.Contains(owed, q.Copy) && (n <= 2 || run.silent) {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				for _, text := range []string{"one", "two"} {
					owed = append(owed, r.svc.store(reviewer, text))
				}
				for _, text := range []string{"three", "four", "five", "six"} {
					r.svc.store(reviewer, text)
				}
				r.start(t)
				after(time.Second)
				open := r.host.open(reviewer)
				if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); len(open) != 3 || n != 2 {
					t.Fatalf("%d calls are open and %d receipts went out, want three and two", len(open), n)
				}
				if run.stuck {
					open = open[:2]
				}

				released := time.Now()
				r.Release(reviewer)
				after(time.Second)
				r.svc.store(reviewer, "seven")
				for _, g := range open {
					r.host.answer(g, nativeclient.Handled)
					after(time.Second)
				}
				after(time.Minute)
				wantTexts(t, r, reviewer, "one", "two", "three", "four", "five", "six")
				for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
					if q.At.After(released) {
						t.Errorf("a read went %s after the release was asked for", q.At.Sub(released))
					}
				}

				releases := r.svc.sent(native.RoleCallVerbRelease, reviewer)
				if len(releases) != 1 {
					t.Fatalf("%d releases went out, want one", len(releases))
				}
				at := releases[0].At
				receipts := r.svc.sent(native.RoleCallVerbReceipt, reviewer)
				var last time.Time
				goes := map[string]int{}
				for _, q := range receipts {
					goes[q.Copy]++
					last = q.At
				}
				if len(goes) != len(owed)+len(open) {
					t.Errorf("receipts went out for %d messages, want %d", len(goes), len(owed)+len(open))
				}
				for _, id := range owed {
					if goes[id] < 2 {
						t.Errorf("a receipt without an answer went %d times, want it again before the release", goes[id])
					}
				}
				if run.stuck || run.silent {
					pushWithin(t, "the release goes after", at.Sub(released), endBound, endBound+lag)
				} else {
					pushWithin(t, "the release goes after the last receipt", at.Sub(last), 2*lag, 3*lag)
					pushWithin(t, "the release goes after", at.Sub(released), 0, endBound+lag)
				}
				if last.After(at) {
					t.Errorf("a receipt went %s after the release", last.Sub(at))
				}
				left := 2
				if run.stuck {
					left = 3
				}
				if run.silent {
					left = 4
				}
				if n := r.svc.unread(reviewer); n != left {
					t.Errorf("%d messages are unread, want %d", n, left)
				}
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the lease is %+v, want a free one", l)
				}

				for _, g := range r.host.open(reviewer) {
					r.host.answer(g, nativeclient.Handled)
				}
				after(time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); n != len(receipts) {
					t.Errorf("%d receipts went out after the release", n-len(receipts))
				}
			})
		})
	}
}

// E3 while a claim is on its way: its answer comes after the host gave the role up.
func TestCase_E3_AClaimIsOnItsWay(t *testing.T) {
	t.Parallel()
	loseTheLease := func(r *rig, first *given) {
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		r.host.answer(first, nativeclient.Handled)
	}
	for _, run := range []struct {
		name    string
		claim   func(r *rig, first *given)
		another bool
	}{
		{"it brings the same lease", func(r *rig, _ *given) { r.SetRights(rights("narrow")) }, false},
		{"it brings another lease", loseTheLease, false},
		{"it brings none", loseTheLease, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const late = 2 * time.Second
				r := newRig(t, reviewer)
				r.host.answers = nil
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 2 {
						return &treatment{delay: late}
					}
					return nil
				}
				for _, text := range []string{"one", "two", "three"} {
					r.svc.store(reviewer, text)
				}
				r.start(t)
				after(time.Second)
				open := r.host.open(reviewer)
				if len(open) != 3 {
					t.Fatalf("%d calls are open, want three", len(open))
				}

				run.claim(r, open[0])
				after(time.Second)
				claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
				if len(claims) != 2 {
					t.Fatalf("%d claims went out, want two", len(claims))
				}
				r.HandBack(reviewer)
				after(lag)
				if run.another {
					r.svc.take(reviewer)
				}
				after(late)
				releases := r.svc.sent(native.RoleCallVerbRelease, reviewer)
				if run.another {
					if len(releases) != 0 {
						t.Errorf("the releases are %+v, want none for a lease that is gone", releases)
					}
					if l := r.svc.leaseOf(reviewer); l.session != otherSession || l.free {
						t.Errorf("the lease is %+v, want the other session's", l)
					}
					return
				}
				if len(releases) != 0 {
					t.Fatalf("the role is released while %d calls are open", len(r.host.open(reviewer)))
				}
				for _, g := range r.host.open(reviewer) {
					r.host.answer(g, nativeclient.Handled)
				}
				after(time.Minute)
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are unread, want none", n)
				}
				last := r.svc.last(native.RoleCallVerbReceipt, reviewer).At
				releases = r.svc.sent(native.RoleCallVerbRelease, reviewer)
				if len(releases) != 1 || releases[0].release.Mode != native.RoleReleaseModeHandBack {
					t.Fatalf("the releases are %+v, want one that hands the role back", releases)
				}
				pushWithin(t, "the release goes after the last receipt", releases[0].At.Sub(last), 2*lag, 3*lag)
				if l := r.svc.leaseOf(reviewer); !l.handedBack {
					t.Errorf("the lease is %+v, want one that is handed back", l)
				}
			})
		})
	}
}

func TestNoClaimGoesOutOnceTheEndHasBegun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(tester, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && q.Role == reviewer && n == 2 {
				return &treatment{answer: unavailable(q.Verb, 4*time.Second)}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		pushReconnect(r)
		after(time.Second)
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		go r.End(t.Context())
		after(time.Second)
		if err := r.Claim(planner, false); err == nil {
			t.Error("a claim while the session ends was taken")
		}
		after(20 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != claims {
			t.Errorf("%d claims went out after the end began", n-claims)
		}
	})
}

func TestNoReleaseGoesForAnEpochThatIsOver(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		how   treatment
		again bool
		heard []nativeclient.WordKind
	}{
		{"the release has no answer", treatment{loseAnswer: true}, false, []nativeclient.WordKind{nativeclient.WordHeld}},
		{"its answer cannot be read", treatment{answer: []byte("{}")}, false, []nativeclient.WordKind{nativeclient.WordHeld}},
		{"the service names a wait for it", treatment{answer: unavailable(native.RoleCallVerbRelease, time.Minute)}, false, []nativeclient.WordKind{nativeclient.WordHeld}},
		{"the host asks for the role again", treatment{loseAnswer: true}, true, []nativeclient.WordKind{nativeclient.WordHeld, nativeclient.WordLost}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb == native.RoleCallVerbCatchup && n == 2:
						return &treatment{delay: 2 * time.Second}
					case q.Verb == native.RoleCallVerbRelease:
						return &run.how
					}
					return nil
				}
				r.start(t)
				after(2 * time.Minute)
				r.svc.push(reviewer)
				after(time.Second)
				taken := r.svc.take(reviewer)
				r.Release(reviewer)
				after(500 * time.Millisecond)
				if run.again {
					tenureClaim(t, r, reviewer, false)
				}
				after(3 * time.Minute)
				tenureCount(t, r, native.RoleCallVerbCatchup, reviewer, 2)
				tenureCount(t, r, native.RoleCallVerbRelease, reviewer, 1)
				tenureOthers(t, r, reviewer, taken)
				wantHeard(t, r, reviewer, run.heard...)
			})
		})
	}
}

func TestARoleIsGivenUpAsTheHostAsked(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		gave func(*rig)
		mode string
	}{
		{"it hands the role back", func(r *rig) { r.HandBack(planner) }, native.RoleReleaseModeHandBack},
		{"it releases the role", func(r *rig) { r.Release(planner) }, native.RoleReleaseModeRelease},
		{"it hands the role back and asks again, and then the rights do not reach the role", func(r *rig) {
			r.HandBack(planner)
			_ = r.Claim(planner, false)
			r.SetRights(rights("narrow"))
		}, native.RoleReleaseModeRelease},
	} {
		for _, late := range []time.Duration{3 * time.Second, 30 * time.Second} {
			t.Run(fmt.Sprintf("%s, and the claim is answered after %s", run.name, late), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, planner)
					r.svc.treat = func(q request, _ int) *treatment {
						if q.Verb == native.RoleCallVerbClaim {
							return &treatment{delay: late}
						}
						return nil
					}
					r.start(t)
					after(time.Second)
					run.gave(r)
					after(3 * time.Minute)
					releases := r.svc.sent(native.RoleCallVerbRelease, planner)
					if len(releases) != 1 || releases[0].release.Mode != run.mode {
						t.Errorf("the releases are %+v, want one by %s", releases, run.mode)
					}
				})
			})
		}
	}
}

func TestCase_E4(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb != native.HeartbeatVerb || q.beat.End == "" {
				return nil
			}
			return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
				RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest},
			}))}
		}
		r.start(t)
		after(time.Second)
		begun := time.Now()
		r.End(t.Context())
		pushWithin(t, "the end takes", time.Since(begun), 0, 3*lag)
		if lines := r.logs.lines("WARN"); len(lines) != 1 || !strings.Contains(lines[0], string(native.HeartbeatRefusalBadRequest)) || !strings.Contains(lines[0], "300 seconds") {
			t.Errorf("the warnings are %q, want one with the service's reason and how long the session can look alive", lines)
		}
		ends := 0
		for _, q := range r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}) {
			if q.beat.End != "" {
				ends++
			}
		}
		if ends != 1 {
			t.Errorf("the end went out %d times, want once", ends)
		}
	})
}

func TestCase_E3_TheLookIsToldToWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				return &treatment{answer: unavailable(q.Verb, 5*time.Minute)}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Minute)
		gone := time.Now()
		r.Release(reviewer)
		after(time.Minute)
		tenureCount(t, r, native.RoleCallVerbRelease, reviewer, 1)
		pushWithin(t, "the release goes after", r.svc.nth(native.RoleCallVerbRelease, reviewer, 1).At.Sub(gone), 0, lag)
		if l := r.svc.leaseOf(reviewer); !l.free {
			t.Errorf("the lease is %+v, want it free", l)
		}
	})
}

func TestCase_E1_AHeartbeatIsOpenWhenTheEndBegins(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name        string
		how         treatment
		ends        int
		least, most time.Duration
	}{
		{"it is written after the first end", treatment{delay: 2 * time.Second}, 2, time.Second, 2 * time.Second},
		{"its answer is lost", treatment{loseAnswer: true}, 1, 5 * time.Second, 5*time.Second + lag},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.HeartbeatVerb && n == 2 {
						return &run.how
					}
					return nil
				}
				r.start(t)
				after(90*time.Second + 500*time.Millisecond)
				begun := time.Now()
				r.End(t.Context())
				pushWithin(t, "the end takes", time.Since(begun), run.least, run.most)
				beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
				if len(beats) != 2+run.ends {
					t.Fatalf("%d heartbeats went out, want two and %d ends", len(beats), run.ends)
				}
				for _, q := range beats[2:] {
					if q.beat.End == "" {
						t.Errorf("a heartbeat with a presence went after the end: %+v", q.beat)
					}
				}
				pushWithin(t, "the first end goes after", beats[2].At.Sub(begun), 0, lag)
				r.svc.with(func() {
					if len(r.svc.presence) != 0 {
						t.Errorf("the presences %v stand after the end", r.svc.presence)
					}
				})
			})
		})
	}
}

func TestARefusedClaimLeavesNoRole(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		hostAnswers(r, func(*given) *nativeclient.Answer { return nil })
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			r.End(t.Context())
		}()
		after(time.Second)
		if err := r.Claim(planner, false); err == nil {
			t.Error("a claim is taken while the session ends")
		}
		if all := r.Status(); len(all) != 1 || all[0].Role != reviewer {
			t.Errorf("the status names %+v, want the one role of the session", all)
		}
		<-ended
	})
}

func TestCase_E3_AReleaseWithoutAConnection(t *testing.T) {
	t.Parallel()
	for name, gives := range map[string]func(*rig){
		"release":   func(r *rig) { r.Release(planner) },
		"hand back": func(r *rig) { r.HandBack(planner) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, planner)
				r.start(t)
				after(20 * time.Minute)
				r.svc.lose(errors.New("the server is not there"))
				after(time.Second)
				gives(r)
				after(time.Second)
				r.svc.with(func() { r.svc.refuse = nil })
				after(2 * time.Minute)
				if l := r.svc.leaseOf(planner); !l.free && !l.handedBack {
					t.Errorf("the host gave the role up while the connection was down, and the session still holds it: %+v", l)
				}
			})
		})
	}
}

func TestCase_E1_TheEndWaitsForARelease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, planner)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRelease && n == 1 {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(time.Minute)
		r.Release(planner)
		r.End(t.Context())
		if l := r.svc.leaseOf(planner); !l.free {
			t.Errorf("the host released the role and ended the program, and the session still holds it: %+v", l)
		}
	})
}

func TestTheHostHearsNothingOfARoleThatItGaveUp(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name     string
		asks     func(t *testing.T, r *rig)
		releases int
	}{
		{"the read before its claim by force shows its own lease", func(t *testing.T, r *rig) {
			tenureClaim(t, r, reviewer, true)
		}, 1},
		{"the look of a heartbeat shows another holder", func(_ *testing.T, r *rig) {
			after(80 * time.Second)
			r.svc.with(func() { r.svc.grant(reviewer, otherSession, "other") })
			r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
		}, 0},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbRead {
						return &treatment{delay: 2 * time.Second}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				run.asks(t, r)
				after(time.Second)
				heard := len(r.host.heard(reviewer))
				r.Release(reviewer)
				after(time.Minute)
				if words := r.host.heard(reviewer)[heard:]; len(words) != 0 {
					t.Errorf("after it gave the role up the host heard %q", words)
				}
				if n := len(r.svc.sent(native.RoleCallVerbRelease, reviewer)); n != run.releases {
					t.Errorf("%d releases went out, want %d", n, run.releases)
				}
			})
		})
	}
}

func TestCase_K18(t *testing.T) {
	t.Parallel()
	for _, handsBack := range []bool{true, false} {
		for name, first := range map[string]treatment{
			"has no answer":   {loseRequest: true},
			"is told to wait": {answer: unavailable(native.RoleCallVerbRelease, time.Minute)},
		} {
			waits := 5 * time.Second
			if !first.loseRequest {
				waits = time.Minute
			}
			t.Run(fmt.Sprintf("the first call %s, and the host hands the role back at last %t", name, handsBack), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.RoleCallVerbRelease && n == 1 {
							return &first
						}
						return nil
					}
					r.start(t)
					after(5 * time.Second)
					before, last, want := r.HandBack, r.Release, native.RoleReleaseModeRelease
					if handsBack {
						before, last, want = r.Release, r.HandBack, native.RoleReleaseModeHandBack
					}
					before(reviewer)
					after(time.Second)
					last(reviewer)
					after(2 * time.Minute)
					sent := r.svc.sent(native.RoleCallVerbRelease, reviewer)
					if len(sent) != 2 || sent[1].release.Mode != want {
						t.Fatalf("the releases are %+v, want two, and the second to %q", sent, want)
					}
					pushWithin(t, "the release goes again after", sent[1].At.Sub(sent[0].At), waits, waits*5/4+4*lag)
					if l := r.svc.leaseOf(reviewer); l.handedBack != handsBack || l.free == handsBack {
						t.Errorf("the lease is %+v", l)
					}
				})
			})
		}
	}
}

func TestARefusedGoodbyeGoesOnceBesideAnOpenHeartbeat(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		beats := 0
		r.svc.treat = func(q request, _ int) *treatment {
			switch {
			case q.Verb != native.HeartbeatVerb:
				return nil
			case q.beat.End != "":
				return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
					RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest},
				}))}
			}
			if beats++; beats == 2 {
				return &treatment{delay: 2 * time.Second}
			}
			return nil
		}
		r.start(t)
		after(80 * time.Second)
		r.svc.await(native.HeartbeatVerb, nativeclient.Role{}, 2, 10*time.Millisecond)
		r.End(context.Background())
		ends := 0
		for _, q := range r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}) {
			if q.beat.End != "" {
				ends++
			}
		}
		if ends != 1 {
			t.Errorf("the refused end went out %d times, want once", ends)
		}
	})
}

func TestTheEndReleasesNoRoleThatTheHostWantsAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRelease && n == 1 {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(10 * time.Second)
		r.Release(reviewer)
		after(time.Second)
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		r.End(context.Background())
		if n := len(r.svc.sent(native.RoleCallVerbRelease, reviewer)); n != 1 {
			t.Errorf("%d releases went out, want only the one from before the host asked for the role again", n)
		}
		if l := r.svc.leaseOf(reviewer); l.free {
			t.Errorf("after the end the lease is %+v, and the host wants the role", l)
		}
	})
}

func TestCase_E3_TheBoundEndsWithoutAConnection(t *testing.T) {
	t.Parallel()
	for name, gives := range map[string]func(*rig){
		"release":   func(r *rig) { r.Release(reviewer) },
		"hand back": func(r *rig) { r.HandBack(reviewer) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				r.svc.store(reviewer, "one")
				r.svc.store(reviewer, "two")
				r.start(t)
				after(20 * time.Second)
				gives(r)
				after(time.Second)
				r.svc.lose(errors.New("the server is not there"))
				after(time.Second)
				r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
				r.host.answer(r.host.nth(reviewer, 2), nativeclient.Never("not for this agent"))
				after(30 * time.Second)
				r.svc.with(func() { r.svc.refuse = nil })
				after(2 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !l.free && !l.handedBack {
					t.Errorf("the role is still held: %+v", l)
				}
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("the host was done with two messages before the role went, and %d of them are left for the next holder", n)
				}
				if n := len(r.svc.sent(native.RoleCallVerbRelease, reviewer)); n != 1 {
					t.Errorf("%d releases went out, want 1", n)
				}
			})
		})
	}
}

func TestAClaimBehindASecondReleaseGoesRoundInNoLoop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbRelease && n == 1 {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(5 * time.Second)
		r.Release(reviewer)
		r.svc.await(native.RoleCallVerbRelease, reviewer, 1, 10*time.Millisecond)
		after(time.Second)
		r.Release(reviewer)
		tenureClaim(t, r, reviewer, false)
		r.SetRights(rights("other"))
		after(time.Minute)
		l := r.svc.leaseOf(reviewer)
		if !tenureMine(l) {
			t.Errorf("the lease is %+v, want this process", l)
		}
		wantHeld(t, r, reviewer, l.epoch)
	})
}

func TestCase_E3_TheHostWantsTheRoleBeforeTheReleaseGoes(t *testing.T) {
	t.Parallel()
	for _, byForce := range []bool{false, true} {
		t.Run(fmt.Sprintf("by force %t", byForce), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.store(reviewer, "one")
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbReceipt && n == 1 {
						return &treatment{delay: 4 * time.Second}
					}
					return nil
				}
				r.start(t)
				r.svc.await(native.RoleCallVerbReceipt, reviewer, 1, 10*time.Millisecond)
				epoch := r.svc.leaseOf(reviewer).epoch
				r.Release(reviewer)
				after(time.Second)
				reads := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
				verb := native.RoleCallVerbClaim
				if byForce {
					verb = native.RoleCallVerbRead
				}
				calls := len(r.svc.sent(verb, reviewer))
				tenureClaim(t, r, reviewer, byForce)
				after(time.Second)
				if len(r.svc.sent(verb, reviewer)) == calls {
					t.Errorf("no %s went out for what the host asked", verb)
				}
				after(5 * time.Minute)
				tenureCount(t, r, native.RoleCallVerbRelease, reviewer, 0)
				for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
					if q.claim.Mode == native.RoleClaimModeHard {
						t.Errorf("a claim by force went out for a role that the session holds: %+v", q)
					}
				}
				wantHeld(t, r, reviewer, epoch)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordHeld)
				if again := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[reads:]; len(again) == 0 || again[0].After != 0 {
					t.Errorf("the reads after the host wanted the role again are %+v, want one from the first copy", again)
				}
				wantTexts(t, r, reviewer, "one")
			})
		})
	}
}

func TestAnOldReleaseEndsNoNewOne(t *testing.T) {
	t.Parallel()
	for again := 24 * time.Second; again <= 25*time.Second; again += 20 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.host.answers = func(*given) *nativeclient.Answer { return nil }
			r.svc.store(reviewer, "one")
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbClaim && n == 1:
					return &treatment{delay: 20 * time.Second}
				case q.Verb == native.RoleCallVerbRelease && n == 1:
					return &treatment{loseAnswer: true}
				}
				return nil
			}
			begun := time.Now()
			r.start(t)
			until := func(d time.Duration) { after(time.Until(begun.Add(d))) }
			until(9 * time.Second)
			r.Release(reviewer)
			until(19800 * time.Millisecond)
			tenureClaim(t, r, reviewer, false)
			until(21 * time.Second)
			for _, g := range r.host.open(reviewer) {
				r.host.answer(g, nativeclient.Handled)
			}
			until(again)
			r.Release(reviewer)
			after(time.Minute)
			if l := r.svc.leaseOf(reviewer); !l.free {
				t.Errorf("the host released the role after %s for the last time, and a minute later the lease is %+v", again, l)
			}
		})
	}
}

func TestTheReadBeforeAClaimByForceReleasesALeaseThatNobodyWants(t *testing.T) {
	t.Parallel()
	for again := time.Duration(0); again <= 150*time.Millisecond; again += 10 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t)
			r.svc.treat = func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbClaim && n == 1:
					return &treatment{delay: 20 * time.Second}
				case q.Verb == native.RoleCallVerbRead && n == 1:
					return &treatment{answer: unavailable(q.Verb, 12*time.Minute)}
				}
				return nil
			}
			r.start(t)
			after(time.Second)
			tenureClaim(t, r, reviewer, false)
			after(time.Second)
			r.Release(reviewer)
			after(5 * time.Second)
			tenureClaim(t, r, reviewer, true)
			after(time.Second)
			after(time.Until(statusOf(t, r, reviewer).NextTry))
			if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n != 2 {
				t.Fatalf("%d reads went out, want the second one now", n)
			}
			after(again)
			r.Release(reviewer)
			after(3 * time.Minute)
			if l := r.svc.leaseOf(reviewer); !l.free {
				t.Errorf("the host released the role %s after the read went, and three minutes later the lease is %+v", again, l)
			}
		})
	}
}

func TestAReceiptOutlivesTheReleaseOfALostLease(t *testing.T) {
	t.Parallel()
	for claims := 10 * time.Millisecond; claims <= 200*time.Millisecond; claims += 10 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.host.answers = func(*given) *nativeclient.Answer { return nil }
			r.svc.store(reviewer, "one")
			r.start(t)
			after(time.Second)
			r.Release(reviewer)
			after(9900 * time.Millisecond)
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			after(80 * time.Millisecond)
			r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
			after(20*time.Millisecond + claims)
			tenureClaim(t, r, reviewer, false)
			after(time.Minute)
			wantTexts(t, r, reviewer, "one")
			if n := r.svc.unread(reviewer); n != 0 {
				t.Errorf("the host claimed %s after the release, and %d messages that it had handled are still unread", claims, n)
			}
		})
	}
}

func TestCase_E3_TheReceiptGoesFirstOnANewConnection(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct{ changed, told bool }{
		"the rights changed":           {changed: true},
		"the receipt was told to wait": {told: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				dead, slow, told := false, false, run.told
				r.svc.treat = func(q request, _ int) *treatment {
					switch {
					case told && q.Verb == native.RoleCallVerbReceipt:
						told = false
						return &treatment{answer: unavailable(q.Verb, 8*time.Second)}
					case dead:
						return &treatment{loseRequest: true}
					case slow && q.Verb == native.RoleCallVerbReceipt:
						return &treatment{delay: time.Second}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				r.svc.with(func() { dead = !run.told })
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				after(time.Second)
				r.Release(reviewer)
				if run.told {
					r.svc.lose(errors.New("the server is not there"))
				} else {
					r.svc.await(native.RoleCallVerbRelease, reviewer, 1, 10*time.Millisecond)
				}
				after(15 * time.Second)
				r.svc.with(func() { dead, slow, r.svc.refuse = false, true, nil })
				switch {
				case run.changed:
					r.SetRights(rights("other"))
				case !run.told:
					r.svc.lose(nil)
				}
				after(time.Minute)
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("the host handled its message before it gave the role up, and %d are left for the next holder", n)
				}
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the lease is %+v, want a free one", l)
				}
			})
		})
	}
}

func TestAReceiptWaitsAnewUnderANewHold(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		release, silent, late bool
	}{
		"the host had given the role up":                                  {release: true},
		"the host had given the role up, and the receipt had no answer":   {release: true, silent: true},
		"the receipt was answered at last, and the claim is told to wait": {late: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				mute, wait := false, time.Duration(0)
				r.svc.treat = func(q request, _ int) *treatment {
					switch {
					case mute && q.Verb == native.RoleCallVerbReceipt:
						return &treatment{loseAnswer: true}
					case wait != 0 && q.Verb == native.RoleCallVerbClaim:
						defer func() { wait = 0 }()
						return &treatment{answer: unavailable(q.Verb, wait)}
					}
					return nil
				}
				r.svc.store(reviewer, "one")
				r.start(t)
				after(91 * time.Second)
				if run.release {
					r.Release(reviewer)
					after(2 * time.Second)
				}
				r.svc.with(func() {
					delete(r.svc.leases, reviewer)
					mute = run.silent || run.late
					if run.late {
						wait = 90 * time.Second
					}
				})
				after(time.Second)
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				if run.release {
					after(150 * time.Second)
					_ = r.Claim(reviewer, false)
				} else {
					after(20 * time.Second)
				}
				r.svc.with(func() { mute = false })
				after(3 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Fatalf("the lease is %+v, want this process with it", l)
				}
				if words := wordsOf(r, reviewer, nativeclient.WordStill); len(words) != 0 {
					t.Errorf("the host heard that the role stands still since %v, and no call waited for two minutes", words[0].Since)
				}
			})
		})
	}
}

func TestCase_E3_TheReceiptsTakeTheirTimeOnANewConnection(t *testing.T) {
	t.Parallel()
	const receipt, release = native.RoleCallVerbReceipt, native.RoleCallVerbRelease
	for name, run := range map[string]struct {
		back, take, goes time.Duration
		told             bool
	}{
		"it comes after the bound":            {back: 15 * time.Second, take: time.Second, goes: time.Second},
		"the bound ends meanwhile":            {back: 9 * time.Second, take: 4 * time.Second, goes: 4 * time.Second},
		"the receipts get no answer in time":  {back: 9 * time.Second, take: 7 * time.Second, goes: 5 * time.Second},
		"the bound is far, and they are slow": {back: 2 * time.Second, take: 7 * time.Second, goes: 7 * time.Second},
		"the service told them to wait":       {back: 15 * time.Second, take: time.Second, told: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.svc.store(reviewer, "two")
				dead, slow, told := false, false, run.told
				r.svc.treat = func(q request, _ int) *treatment {
					switch {
					case told && q.Verb == receipt:
						return &treatment{answer: unavailable(q.Verb, time.Minute)}
					case dead:
						return &treatment{loseRequest: true}
					case slow && q.Verb == receipt:
						return &treatment{delay: run.take}
					}
					return nil
				}
				r.start(t)
				after(10 * time.Second)
				r.svc.with(func() { dead = true })
				for _, g := range r.host.open(reviewer) {
					r.host.answer(g, nativeclient.Handled)
				}
				after(500 * time.Millisecond)
				r.svc.with(func() { told = false })
				r.Release(reviewer)
				after(run.back)
				before := len(r.svc.sent(release, reviewer))
				r.svc.with(func() { dead, slow = false, true })
				r.svc.lose(nil)
				back := time.Now()
				after(time.Minute)
				all := r.svc.sent(release, reviewer)
				if len(all) <= before {
					t.Fatal("no release went out over the new connection")
				}
				if goes := all[before].At.Sub(back); goes < run.goes || goes > run.goes+time.Second {
					t.Errorf("the release goes %s after the new connection, want about %s", goes, run.goes)
				}
				if n := r.svc.unread(reviewer); n != 0 && run.take < 5*time.Second && !run.told {
					t.Errorf("the host handled both messages, and %d are left for the next holder", n)
				}
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the lease is %+v, want a free one", l)
				}
			})
		})
	}
}

func TestCase_E3_NoMessageStartsAfterTheRelease(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]func(*rig){
		"release":   func(r *rig) { r.Release(reviewer) },
		"hand back": func(r *rig) { r.HandBack(reviewer) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			late := 0
			const plays = 50
			for range plays {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					for i := range 20 {
						r.svc.store(reviewer, fmt.Sprint("m", i))
					}
					var calls atomic.Int64
					started := make(chan struct{})
					r.host.answers = func(*given) *nativeclient.Answer {
						<-started
						if calls.Add(1) == 1 {
							gone(r)
						}
						return &nativeclient.Handled
					}
					r.start(t)
					close(started)
					after(10 * time.Minute)
					began := int(calls.Load())
					late += began - 1
					if left := r.svc.unread(reviewer); left != 20-began {
						t.Errorf("the host has handled %d of 20 messages, and %d are left", began, left)
					}
					if l := r.svc.leaseOf(reviewer); tenureMine(l) {
						t.Errorf("the session still holds the role: %+v", l)
					}
				})
			}
			if late > 0 {
				t.Errorf("in %d plays the host gets %d messages of the role after it gave the role up", plays, late)
			}
		})
	}
}

func TestCase_E1_TheServiceIsSlowerThanTheTries(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("it refuses the end %t", refused), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const takes = 300 * time.Millisecond
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					switch {
					case q.Verb != native.HeartbeatVerb || q.beat.End == "":
						return nil
					case refused:
						return &treatment{delay: takes, answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
							RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest},
						}))}
					}
					return &treatment{delay: takes}
				}
				r.start(t)
				after(2 * time.Second)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				begun := time.Now()
				r.End(ctx)
				pushWithin(t, "the end takes", time.Since(begun), takes, takes+3*lag)
			})
		})
	}
}

func TestCase_E3_TwoReleasesWithoutAConnection(t *testing.T) {
	t.Parallel()
	for _, takes := range []time.Duration{time.Second, 4 * time.Second} {
		t.Run(fmt.Sprintf("the receipts take %s", takes), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				how := treatment{loseRequest: true}
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbReceipt {
						return &how
					}
					return nil
				}
				r.svc.store(reviewer, "one")
				r.svc.store(reviewer, "two")
				r.start(t)
				r.svc.await(native.RoleCallVerbReceipt, reviewer, 2, 10*time.Millisecond)
				r.svc.lose(errors.New("the server is not there"))
				synctest.Wait()
				r.svc.with(func() { how = treatment{delay: takes} })
				after(time.Second)
				r.Release(reviewer)
				after(time.Second)
				_ = r.Claim(reviewer, false)
				after(time.Second)
				r.Release(reviewer)
				after(15 * time.Second)
				r.svc.with(func() { r.svc.refuse = nil })
				after(5 * time.Minute)
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d handled messages are left for the next holder", n)
				}
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the session still holds the role: %+v", l)
				}
			})
		})
	}
}

func TestCase_E3_TheLookHasNoAnswer(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		asks   bool
		waited time.Duration
	}{
		{false, 0}, {false, 4 * time.Second}, {false, time.Minute}, {true, 0}, {true, time.Second}, {true, 7 * time.Second}, {true, time.Minute},
	} {
		t.Run(fmt.Sprintf("the host asks by force %t, the release comes after %s", run.asks, run.waited), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbRead {
						return &treatment{loseRequest: true}
					}
					return nil
				}
				r.start(t)
				if run.asks {
					after(3 * time.Second)
					tenureClaim(t, r, reviewer, true)
				}
				r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
				after(run.waited)
				r.Release(reviewer)
				after(5*time.Second + 3*lag)
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("no release has gone out: %+v", l)
				}
			})
		})
	}
}

func TestCase_E3_TheClaimAfterLostLeasesHasNoAnswer(t *testing.T) {
	t.Parallel()
	const lost, wait, readOpen = "is lost", "names a wait", "is lost, and a read is open"
	for _, handsBack := range []bool{false, true} {
		for _, answer := range []string{lost, wait, readOpen} {
			for _, handles := range []time.Duration{0, time.Second, 8 * time.Second} {
				t.Run(fmt.Sprintf("hands back %t, the answer %s, handled after %s", handsBack, answer, handles), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, reviewer)
						r.host.answers = func(*given) *nativeclient.Answer { return nil }
						r.svc.store(reviewer, "one")
						r.start(t)
						after(3 * time.Second)
						first := r.svc.leaseOf(reviewer).epoch
						r.svc.with(func() {
							delete(r.svc.leases, reviewer)
							r.svc.treat = func(q request, n int) *treatment {
								switch {
								case q.Verb == native.RoleCallVerbClaim && answer == wait:
									r.svc.grant(reviewer, mySession, myProcess).authority = q.Authority
									return &treatment{answer: unavailable(q.Verb, time.Minute)}
								case q.Verb == native.RoleCallVerbClaim:
									return &treatment{loseAnswer: true}
								case q.Verb == native.RoleCallVerbRead && n == 2:
									return &treatment{delay: 3 * time.Second}
								}
								return nil
							}
						})
						r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
						if answer == readOpen {
							if err := r.Claim(reviewer, true); err != nil {
								t.Fatal(err)
							}
							r.svc.await(native.RoleCallVerbRead, reviewer, 2, 10*time.Millisecond)
						}
						after(200 * time.Millisecond)
						l := r.svc.leaseOf(reviewer)
						if !tenureMine(l) || l.epoch == first {
							t.Fatalf("the lost claim took no new lease: %+v", l)
						}
						if handsBack {
							r.HandBack(reviewer)
						} else {
							r.Release(reviewer)
						}
						after(handles)
						r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
						after(5 * time.Minute)
						if n := r.svc.unread(reviewer); n != 0 {
							t.Errorf("the next holder gets the handled message again; receipts %+v", r.svc.sent(native.RoleCallVerbReceipt, reviewer))
						}
						tenureReleased(t, r, reviewer, l.epoch)
					})
				})
			}
		}
	}
}

func TestCase_E3_TheLookAfterALossFindsTheOwnClaim(t *testing.T) {
	t.Parallel()
	for _, gone := range []string{"release", "hand back", "keep"} {
		for _, handles := range []time.Duration{0, time.Second, 4 * time.Second} {
			t.Run(fmt.Sprintf("the host says %s, and handles the second message after %s", gone, handles), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					r.svc.store(reviewer, "one")
					r.svc.store(reviewer, "two")
					r.start(t)
					after(3 * time.Second)
					first := r.svc.leaseOf(reviewer).epoch
					r.svc.with(func() {
						r.svc.treat = func(q request, n int) *treatment {
							switch {
							case q.Verb == native.RoleCallVerbClaim && n == 2:
								return &treatment{loseAnswer: true}
							case q.Verb == native.RoleCallVerbReceipt && n == 1:
								return &treatment{delay: 3 * time.Second, answer: endAnswer(native.RoleEndResultSuperseded)}
							case q.Verb == native.RoleCallVerbRead:
								return &treatment{delay: 3 * time.Second}
							}
							return nil
						}
					})
					two := r.host.open(reviewer)[1]
					r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
					after(50 * time.Millisecond)
					r.svc.with(func() { delete(r.svc.leases, reviewer) })
					_ = r.Claim(reviewer, false)
					r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
					after(100 * time.Millisecond)
					l := r.svc.leaseOf(reviewer)
					if !tenureMine(l) || l.epoch == first {
						t.Fatalf("the lost claim took no new lease: %+v", l)
					}
					switch gone {
					case "release":
						r.Release(reviewer)
					case "hand back":
						r.HandBack(reviewer)
					}
					after(handles)
					r.host.answer(two, nativeclient.Handled)
					after(5 * time.Minute)
					if n := r.svc.unread(reviewer); n != 0 {
						t.Errorf("%d handled messages are left; receipts %+v", n, r.svc.sent(native.RoleCallVerbReceipt, reviewer))
					}
					wantTexts(t, r, reviewer, "one", "two")
					if gone == "keep" {
						tenureReleased(t, r, reviewer)
					} else {
						tenureReleased(t, r, reviewer, l.epoch)
					}
				})
			})
		}
	}
}

func TestCase_E3_TheEpochIsOverAndTheOwnClaimHasTheNext(t *testing.T) {
	t.Parallel()
	const slowReceipt = 3 * time.Second
	for _, run := range []struct {
		name     string
		play     func(t *testing.T, r *rig, one *given)
		released int
	}{
		{"a new connection reads the mail beside the claim", func(t *testing.T, r *rig, one *given) {
			r.svc.lose(nil)
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
			r.Release(reviewer)
			r.host.answer(one, nativeclient.Handled)
		}, 1},
		{"the host has released when the receipt is answered", func(t *testing.T, r *rig, one *given) {
			r.host.answer(one, nativeclient.Handled)
			after(50 * time.Millisecond)
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			_ = r.Claim(reviewer, false)
			after(time.Second)
			r.Release(reviewer)
		}, 1},
		{"the host refuses the message between the word and the look", func(t *testing.T, r *rig, one *given) {
			r.svc.lose(nil)
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
			r.host.answer(one, nativeclient.Never("too late"))
			after(10 * time.Millisecond)
			r.Release(reviewer)
		}, 1},
		{"the release of the old epoch is answered", func(t *testing.T, r *rig, one *given) {
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
			_ = r.Claim(reviewer, false)
			after(time.Second)
			r.Release(reviewer)
			r.svc.await(native.RoleCallVerbRelease, reviewer, 1, 10*time.Millisecond)
			after(time.Second)
			r.host.answer(one, nativeclient.Handled)
		}, 2},
	} {
		t.Run(run.name, func(t *testing.T) {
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
							return &treatment{loseAnswer: true}
						case q.Verb == native.RoleCallVerbReceipt && n == 1 && q.Epoch == first:
							return &treatment{delay: slowReceipt, answer: endAnswer(native.RoleEndResultSuperseded)}
						case q.Verb == native.RoleCallVerbCatchup && q.Epoch == first:
							return &treatment{answer: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded})}
						case q.Verb == native.RoleCallVerbRead:
							return &treatment{delay: time.Second}
						}
						return nil
					}
				})
				run.play(t, r, r.host.open(reviewer)[0])
				after(5 * time.Minute)
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("the next holder gets a message that the host is done with; receipts %+v", r.svc.sent(native.RoleCallVerbReceipt, reviewer))
				}
				wantTexts(t, r, reviewer, "one")
				l, sent := r.svc.leaseOf(reviewer), r.svc.sent(native.RoleCallVerbRelease, reviewer)
				if l.epoch == first || !l.free || len(sent) != run.released || sent[len(sent)-1].Epoch != l.epoch {
					t.Errorf("the lease is %+v after the releases %+v, want %d and the last one for it", l, sent, run.released)
				}
			})
		})
	}
}

func (r *rig) dialsAgainWithin(d time.Duration) {
	dial, dials := r.config.Dial, 0
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		if dials++; dials > 1 {
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return dial(ctx, rights, events)
	}
}

func (s *service) losesUntold(told time.Duration) {
	var c *connection
	s.with(func() { c, s.conn = s.conn, nil })
	c.Close()
	time.AfterFunc(told, func() { c.events.Lost(errors.New("the server closed the connection")) })
}

func TestASessionOfAPresenceAloneEndsAtOnce(t *testing.T) {
	t.Parallel()
	const answered = 2 * lag
	type ending struct {
		goodbyes []time.Duration
		lasts    time.Duration
	}
	for _, run := range []struct {
		name                        string
		wait, breaks, untold, dials time.Duration
		bound, noBound              ending
	}{
		{
			name: "its connection stands", wait: 13 * time.Second, breaks: time.Hour,
			bound:   ending{[]time.Duration{0}, answered},
			noBound: ending{[]time.Duration{0}, answered},
		},
		{
			name: "a heartbeat is on its way", wait: 90*time.Second + 20*time.Millisecond, breaks: time.Hour,
			bound:   ending{[]time.Duration{0, 250 * time.Millisecond}, 250*time.Millisecond + answered},
			noBound: ending{[]time.Duration{0, 250 * time.Millisecond}, 250*time.Millisecond + answered},
		},
		{
			name: "another connection is on its way", wait: 13 * time.Second, dials: 300 * time.Millisecond,
			bound:   ending{[]time.Duration{300 * time.Millisecond}, 300*time.Millisecond + answered},
			noBound: ending{[]time.Duration{300 * time.Millisecond}, 300*time.Millisecond + answered},
		},
		{
			name: "its connection is broken and it has not heard so", wait: 13 * time.Second, untold: 50 * time.Millisecond, dials: 250 * time.Millisecond,
			bound:   ending{[]time.Duration{300 * time.Millisecond}, 300*time.Millisecond + answered},
			noBound: ending{[]time.Duration{300 * time.Millisecond}, 300*time.Millisecond + answered},
		},
		{
			name: "its connection breaks under the goodbye", wait: 13 * time.Second, breaks: 20 * time.Millisecond, dials: 100 * time.Millisecond,
			bound:   ending{[]time.Duration{0, 250 * time.Millisecond}, 250*time.Millisecond + answered},
			noBound: ending{[]time.Duration{0, time.Second}, time.Second + answered},
		},
		{
			name: "no connection comes any more", wait: 13 * time.Second, dials: time.Hour,
			bound:   ending{nil, 500 * time.Millisecond},
			noBound: ending{nil, endFarewell},
		},
	} {
		for bound, want := range map[time.Duration]ending{time.Second: run.bound, 0: run.noBound} {
			t.Run(fmt.Sprintf("%s, bound %s", run.name, bound), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.dialsAgainWithin(run.dials)
					r.start(t)
					after(run.wait)
					ctx, cancel := context.Background(), context.CancelFunc(func() {})
					if bound != 0 {
						ctx, cancel = context.WithTimeout(ctx, bound)
					}
					defer cancel()
					begun, before := time.Now(), len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}))
					switch {
					case run.untold != 0:
						r.svc.losesUntold(run.untold)
					case run.breaks == 0:
						r.svc.lose(nil)
						synctest.Wait()
					default:
						time.AfterFunc(run.breaks, func() { r.svc.lose(nil) })
					}
					if err := r.End(ctx); err != nil {
						t.Fatal(err)
					}
					lasts := time.Since(begun)
					after(time.Minute)
					var goodbyes []time.Duration
					for _, q := range r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})[before:] {
						if q.beat.Presence != nil {
							t.Errorf("a heartbeat with a presence goes %s after the host's word", q.At.Sub(begun))
							continue
						}
						goodbyes = append(goodbyes, q.At.Sub(begun))
					}
					if lasts != want.lasts || !slices.Equal(goodbyes, want.goodbyes) {
						t.Errorf("the goodbye goes after %v and the end lasts %s, want %v and %s", goodbyes, lasts, want.goodbyes, want.lasts)
					}
					r.svc.with(func() {
						if n := len(r.svc.presence); len(goodbyes) > 0 && n != 0 {
							t.Errorf("%d presences stand after the end", n)
						}
					})
				})
			})
		}
	}
}

func TestTheEndOfAPresenceAloneIsOverWithItsContext(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name     string
		wait     time.Duration
		how      func(q request, n int) *treatment
		isDown   bool
		goodbyes int
	}{
		{"the connection is down", 13 * time.Second, nil, true, 0},
		{"the goodbye has no answer", 13 * time.Second, func(q request, _ int) *treatment {
			return &treatment{loseAnswer: q.beat.End != ""}
		}, false, 1},
		{"a heartbeat is on its way", 90*time.Second + 20*time.Millisecond, func(_ request, n int) *treatment {
			return &treatment{loseAnswer: n == 2}
		}, false, 1},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const cancelled = 200 * time.Millisecond
				r := newRig(t)
				r.dialsAgainWithin(time.Hour)
				r.svc.treat = run.how
				r.start(t)
				after(run.wait)
				before := len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}))
				if run.isDown {
					r.svc.lose(nil)
					synctest.Wait()
				}
				ctx, cancel := context.WithCancel(context.Background())
				begun := time.Now()
				time.AfterFunc(cancelled, cancel)
				if err := r.End(ctx); err != nil {
					t.Fatal(err)
				}
				if lasts := time.Since(begun); lasts != cancelled {
					t.Errorf("the end lasts %s, want it over with its context after %s", lasts, cancelled)
				}
				after(time.Minute)
				beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
				if n := len(beats) - before; n != run.goodbyes {
					t.Errorf("%d heartbeats went after the host's word, want %d", n, run.goodbyes)
				}
				if last := beats[len(beats)-1]; run.goodbyes > 0 && last.beat.End != myProcess {
					t.Errorf("the last heartbeat is %+v, want the goodbye", last.beat)
				}
			})
		})
	}
}

func TestASessionThatWasNeverPresentEndsWithoutAWord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.refuse = errors.New("the network is away")
		r.start(t)
		after(3 * time.Second)
		begun := time.Now()
		if err := r.End(context.Background()); err != nil || time.Since(begun) != 0 {
			t.Errorf("the end lasts %s and says %v, want it over at once", time.Since(begun), err)
		}
		r.svc.with(func() { r.svc.refuse = nil })
		after(time.Minute)
		if n := len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})); n != 0 {
			t.Errorf("%d heartbeats have gone, want none", n)
		}
	})
}

func TestAGoodbyeThatCannotGoHoldsNoReceipt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.dialsAgainWithin(250 * time.Millisecond)
		r.svc.store(reviewer, "one")
		r.start(t)
		after(13 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		begun := time.Now()
		time.AfterFunc(2*time.Second-time.Millisecond, func() { r.svc.losesUntold(50 * time.Millisecond) })
		time.AfterFunc(2*time.Second+10*time.Millisecond, func() { r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled) })
		if err := r.End(ctx); err != nil {
			t.Fatal(err)
		}
		if n := r.svc.unread(reviewer); n != 0 {
			t.Errorf("%d messages of the role are left, and the host has handled the one that there was", n)
		}
		beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
		if last := beats[len(beats)-1]; last.beat.End == "" || last.At.Sub(begun) != 3*time.Second {
			t.Errorf("the last heartbeat is %+v after %s, want the goodbye one pause after the one that could not go", last.beat, last.At.Sub(begun))
		}
		r.svc.with(func() {
			if len(r.svc.presence) != 0 {
				t.Errorf("the presences %v stand after the end", r.svc.presence)
			}
		})
	})
}

func TestCase_E1_ALateAnswerToAnOlderGoodbyeBringsNoneBesideTheNewest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var begun time.Time
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.beat.End != "":
				return &treatment{delay: 3 * time.Second}
			case n == 2:
				return &treatment{delay: time.Until(begun.Add(2500*time.Millisecond)) - lag}
			}
			return nil
		}
		begun = time.Now().Add(90*time.Second + 500*time.Millisecond)
		r.start(t)
		after(time.Until(begun))
		ctx, cancel := bounded(t, 40*time.Second)
		defer cancel()
		r.End(ctx)
		said := goodbyes(r)
		if last := said[len(said)-1].At.Sub(begun); last < 3*time.Second {
			t.Fatalf("the last goodbye goes after %s, want one after the answer to the heartbeat, which comes after 2.5 seconds", last)
		}
		for i := 1; i < len(said); i++ {
			if gap := said[i].At.Sub(said[i-1].At); gap < 250*time.Millisecond {
				t.Errorf("goodbye %d goes %s after the one before, %s after the host's word, want 250 milliseconds between them", i+1, gap, said[i].At.Sub(begun))
			}
		}
	})
}
