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
		{name: "with a shorter deadline", first: 20 * time.Second, second: time.Second, comes: time.Second, silent: true, lasts: time.Second, says: 500 * time.Millisecond},
		{name: "with a shorter deadline than the library's own", second: time.Second, comes: time.Second, silent: true, lasts: time.Second, says: 500 * time.Millisecond},
		{name: "with a shorter deadline once the goodbye has no answer", first: 20 * time.Second, second: time.Second, comes: 16 * time.Second, silent: true, lasts: time.Second, says: -time.Second},
		{name: "with a longer deadline", first: 8 * time.Second, second: time.Minute, comes: time.Second, silent: true, lasts: 7 * time.Second, says: 3 * time.Second},
		{name: "without a deadline, and the first has a minute", first: time.Minute, comes: time.Second, lasts: 20 * time.Second, says: 20*time.Second - 2*lag, reads: true},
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

func TestASecondEndStillGivesBackWhatALateClaimWins(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbClaim {
				return &treatment{delay: 2500 * time.Millisecond}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		tenureClaim(t, r, reviewer, false)
		after(lag)
		r.Release(reviewer)
		first, cancelFirst := bounded(t, 20*time.Second)
		defer cancelFirst()
		begun := time.Now()
		go r.End(first)
		after(time.Second)
		second, cancelSecond := bounded(t, 5*time.Second)
		defer cancelSecond()
		r.End(second)
		goodbyeGoesLast(t, r, begun, 6*time.Second)
		tenureReleased(t, r, reviewer, r.svc.leaseOf(reviewer).epoch)
	})
}

func TestCase_E1_TheHostGivesMoreTimeThanTheLibrarysOwn(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name        string
		bound       time.Duration
		treats      func(q request, n int) *treatment
		starts      func(r *rig)
		least, most time.Duration
		isFree      bool
	}{
		{
			name: "a message is with the host for 15 seconds", bound: 20 * time.Second,
			starts: func(r *rig) {
				time.AfterFunc(14*time.Second, func() { endHandlesAll(r, r.host.open(reviewer)) })
			},
			least: 14 * time.Second, most: 15 * time.Second,
		},
		{
			name: "the release is told to wait for 12 seconds", bound: time.Minute,
			treats: func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbRelease && n == 1 {
					return &treatment{answer: unavailable(q.Verb, 12*time.Second)}
				}
				return nil
			},
			starts: func(r *rig) {
				endHandlesAll(r, r.host.open(reviewer))
				after(time.Second)
				r.Release(reviewer)
				after(2 * lag)
			},
			least: 12 * time.Second, most: 15*time.Second + 4*lag, isFree: true,
		},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				r.svc.store(reviewer, "one")
				r.svc.treat = run.treats
				r.start(t)
				after(time.Second)
				run.starts(r)
				ctx, cancel := bounded(t, run.bound)
				defer cancel()
				begun := time.Now()
				r.End(ctx)
				pushWithin(t, "the end takes", time.Since(begun), run.least-2*lag, run.most)
				goodbyeGoesLast(t, r, begun, run.most)
				if unread := r.svc.unread(reviewer); unread != 0 {
					t.Errorf("%d messages are unread after the end", unread)
				}
				if l := r.svc.leaseOf(reviewer); l.free != run.isFree {
					t.Errorf("the lease is %+v, want it free %t", l, run.isFree)
				}
			})
		})
	}
}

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
					receipts := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer))
					for _, g := range r.host.open(reviewer) {
						r.host.answer(g, nativeclient.Handled)
					}
					after(time.Minute)
					if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); n != receipts || r.svc.unread(reviewer) != 3 {
						t.Errorf("%d receipts go to the messages of another session, which has %d of three", n-receipts, r.svc.unread(reviewer))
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

func TestTheEndGivesUpTheAnswerToAnOpenHeartbeat(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		silent  time.Duration
		refusal *native.HeartbeatRefusal
		want    []nativeclient.WordKind
	}{
		"it is refused":                          {0, &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}, nil},
		"it is the first answer after a silence": {5 * time.Minute, nil, []nativeclient.WordKind{nativeclient.WordStill}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				begin, isLate := time.Now(), atomic.Bool{}
				r.svc.treat = func(q request, _ int) *treatment {
					switch passed := time.Since(begin); {
					case q.Verb != native.HeartbeatVerb || q.beat.End != "" || passed < time.Second:
						return nil
					case passed < run.silent:
						return &treatment{loseAnswer: true}
					}
					isLate.Store(true)
					if run.refusal == nil {
						return &treatment{delay: 2 * time.Second}
					}
					return &treatment{delay: 2 * time.Second, answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{
						RequestID: q.beat.RequestID, Refusal: run.refusal,
					}))}
				}
				r.start(t)
				for !isLate.Load() {
					after(100 * time.Millisecond)
				}
				r.End(context.Background())
				after(time.Minute)
				wantHeard(t, r, nativeclient.Role{}, run.want...)
			})
		})
	}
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
				r.host.answer(r.host.nth(reviewer, 2), nativeclient.Never)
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
			for _, handles := range []time.Duration{-time.Second, 0, time.Second, 8 * time.Second} {
				t.Run(fmt.Sprintf("hands back %t, the answer %s, handled %s after the release", handsBack, answer, handles), func(t *testing.T) {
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
						handle := func() { r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled) }
						if handles < 0 {
							handle()
							after(-handles)
						}
						if handsBack {
							r.HandBack(reviewer)
						} else {
							r.Release(reviewer)
						}
						if handles >= 0 {
							after(handles)
							handle()
						}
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
			r.host.answer(one, nativeclient.Never)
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

func TestCase_E1_TheLeaseIsNotKnownYet(t *testing.T) {
	t.Parallel()
	const lost, late, never = "is lost", "comes late", "is lost, and so was the claim"
	for _, byForce := range []bool{false, true} {
		for _, releases := range []bool{false, true} {
			for _, answer := range []string{lost, late, never} {
				for _, handles := range []time.Duration{-time.Second, 2 * time.Second} {
					t.Run(fmt.Sprintf("by force %t, released %t, the answer %s, handled %s after the end begins", byForce, releases, answer, handles), func(t *testing.T) {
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
									case q.Verb == native.RoleCallVerbClaim && n >= 2 && answer == late:
										return &treatment{delay: 4 * time.Second}
									case q.Verb == native.RoleCallVerbClaim && n >= 2:
										return &treatment{loseAnswer: true, loseRequest: answer == never}
									case q.Verb == native.RoleCallVerbReceipt && n == 1:
										return &treatment{delay: 1500 * time.Millisecond}
									}
									return nil
								}
							})
							r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
							r.svc.with(func() { delete(r.svc.leases, reviewer) })
							_ = r.Claim(reviewer, byForce)
							r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
							after(time.Second)
							two := func() { r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled) }
							if handles < 0 {
								two()
								after(-handles)
							}
							if releases {
								r.Release(reviewer)
							}
							begun, over := time.Now(), make(chan struct{})
							go func() {
								r.End(context.Background())
								close(over)
							}()
							if handles > 0 {
								after(handles)
								two()
							}
							<-over
							pushWithin(t, "the end takes", time.Since(begun), 0, endBound+endFarewell+lag)
							after(time.Minute)
							for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
								if q.At.After(begun) {
									t.Errorf("a claim goes out %s after the end has begun", q.At.Sub(begun))
								}
							}
							for _, q := range r.svc.sent(native.RoleCallVerbReceipt, reviewer) {
								if q.At.After(begun) && q.Epoch == first {
									t.Errorf("a receipt goes out under the old epoch %s after the end has begun", q.At.Sub(begun))
								}
							}
							l := r.svc.leaseOf(reviewer)
							if answer == never {
								reads := slices.DeleteFunc(r.svc.sent(native.RoleCallVerbRead, reviewer), func(q request) bool { return q.At.Before(begun) })
								if l.epoch != 0 || len(reads) < 5 || len(reads) > 11 {
									t.Errorf("the lease is %+v after %d looks in the ending, want none and one look each second until the claim is 10 seconds old", l, len(reads))
								}
								return
							}
							if n := r.svc.unread(reviewer); n != 0 {
								t.Errorf("the next holder gets %d messages that the host has handled; receipts %+v", n, r.svc.sent(native.RoleCallVerbReceipt, reviewer))
							}
							if l.epoch == first || l.free != releases {
								t.Errorf("the lease is %+v, want a new one, and it is free %t", l, releases)
							}
						})
					})
				}
			}
		}
	}
}

func TestCase_E5_TheAnswerToTheClaimIsLost(t *testing.T) {
	t.Parallel()
	const lost, late, never, other = "its answer is lost", "it comes late", "it is lost", "another session has the role"
	for _, first := range []bool{false, true} {
		for _, handsBack := range []bool{false, true} {
			for _, claim := range []string{lost, late, never, other} {
				for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
					for _, ago := range []time.Duration{0, 500 * time.Millisecond, 5 * time.Minute} {
						t.Run(fmt.Sprintf("the first claim %t, hands back %t, %s, %s before the end, which has %s", first, handsBack, claim, ago, bound), func(t *testing.T) {
							t.Parallel()
							synctest.Test(t, func(t *testing.T) {
								r := newRig(t)
								silent := false
								r.svc.treat = func(q request, _ int) *treatment {
									if q.Verb != native.RoleCallVerbClaim || !silent {
										return nil
									}
									if claim == late {
										return &treatment{delay: 3 * time.Second, loseAnswer: true}
									}
									return &treatment{loseAnswer: true, loseRequest: claim != lost}
								}
								r.start(t)
								after(time.Second)
								if !first {
									tenureClaim(t, r, reviewer, false)
									after(3 * time.Second)
								}
								claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
								r.svc.with(func() { silent = true })
								if first {
									tenureClaim(t, r, reviewer, false)
								} else {
									r.svc.with(func() { delete(r.svc.leases, reviewer) })
									r.svc.lose(nil)
								}
								r.svc.await(native.RoleCallVerbClaim, reviewer, claims+1, 10*time.Millisecond)
								after(500 * time.Millisecond)
								if handsBack {
									r.HandBack(reviewer)
								} else {
									r.Release(reviewer)
								}
								if claim == other {
									r.svc.take(reviewer)
								}
								after(ago)
								begun := time.Now()
								ctx, cancel := context.WithTimeout(t.Context(), bound)
								defer cancel()
								r.End(ctx)
								took := time.Since(begun)
								after(time.Minute)
								l := r.svc.leaseOf(reviewer)
								switch claim {
								case other:
									if l.session != otherSession || l.free {
										t.Errorf("the lease is %+v, want the other session's", l)
									}
								case late:
									if bound < time.Minute && ago < time.Minute {
										break
									}
									fallthrough
								default:
									if tenureMine(l) && !l.free && !l.handedBack {
										t.Errorf("the host has given the role up, and the session that has ended keeps it: %+v", l)
									}
								}
								if quick := claim == lost || ago > time.Minute; quick {
									pushWithin(t, "the end takes", took, 0, 2*time.Second)
								} else {
									pushWithin(t, "the end takes", took, 0, min(bound, endBound+endFarewell+lag))
								}
								goodbyeGoesLast(t, r, begun, bound)
							})
						})
					}
				}
			}
		}
	}
}

func TestCase_E5_TheReadPassesTheClaim(t *testing.T) {
	t.Parallel()
	for _, releases := range []bool{false, true} {
		for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
			for _, run := range []struct {
				lost  bool
				later time.Duration
			}{{false, 2 * time.Millisecond}, {true, 2 * time.Millisecond}, {false, 180 * time.Millisecond}, {true, 180 * time.Millisecond}} {
				t.Run(fmt.Sprintf("released %t, %s for the end, the claim wins %s after it went, its answer is lost %t", releases, bound, run.later, run.lost), func(t *testing.T) {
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
							r.svc.treat = func(q request, _ int) *treatment {
								if q.Verb == native.RoleCallVerbClaim {
									return &treatment{delay: run.later, loseAnswer: run.lost}
								}
								return nil
							}
						})
						pushRaw(r, reviewer.Name, first)
						claim := r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
						looks := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
						r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
						if releases {
							r.Release(reviewer)
						}
						ctx, cancel := context.WithTimeout(t.Context(), bound)
						defer cancel()
						begun := time.Now()
						r.End(ctx)
						pushWithin(t, "the end takes", time.Since(begun), 0, 2*time.Second)
						after(time.Minute)
						goodbyeGoesLast(t, r, begun, bound)
						pushWithin(t, "the claim wins after the end's first look was read", claim.At.Add(run.later).Sub(r.svc.nth(native.RoleCallVerbRead, reviewer, looks+1).At), time.Nanosecond, run.later)
						if l := r.svc.leaseOf(reviewer); l.epoch <= first || l.free != releases {
							t.Errorf("the lease is %+v, want the claim's, and it is free %t", l, releases)
						}
						if n := r.svc.unread(reviewer); n != 0 {
							t.Errorf("the next holder gets %d messages that the host has handled; receipts %+v", n, r.svc.sent(native.RoleCallVerbReceipt, reviewer))
						}
					})
				})
			}
		}
	}
}

func TestCase_E1_TheOldLeaseSeemsToStand(t *testing.T) {
	t.Parallel()
	for _, releases := range []bool{false, true} {
		for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
			for _, stands := range []bool{false, true} {
				t.Run(fmt.Sprintf("released %t, %s for the end, the lease stands %t", releases, bound, stands), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, reviewer)
						r.host.answers = func(*given) *nativeclient.Answer { return nil }
						r.svc.store(reviewer, "one")
						r.svc.store(reviewer, "two")
						r.start(t)
						after(20 * time.Second)
						first := r.svc.leaseOf(reviewer).epoch
						r.svc.with(func() {
							if !stands {
								delete(r.svc.leases, reviewer)
							}
							r.svc.treat = func(q request, _ int) *treatment {
								return &treatment{loseAnswer: q.Verb == native.RoleCallVerbClaim || q.Verb != native.RoleCallVerbRead && q.Epoch == first && !stands}
							}
						})
						r.svc.lose(nil)
						after(3 * time.Second)
						r.host.answer(r.host.open(reviewer)[0], nativeclient.Never)
						after(time.Second)
						if releases {
							r.Release(reviewer)
						}
						reads := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
						begun, over := time.Now(), make(chan struct{})
						go func() {
							ctx, cancel := context.WithTimeout(t.Context(), bound)
							defer cancel()
							r.End(ctx)
							close(over)
						}()
						after(125 * time.Millisecond)
						r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
						<-over
						within, looks := time.Second, 2
						if stands && releases {
							within, looks = min(bound, 10*time.Second), 8
						}
						pushWithin(t, "the end takes", time.Since(begun), 0, within)
						after(time.Minute)
						goodbyeGoesLast(t, r, begun, bound)
						if l := r.svc.leaseOf(reviewer); (l.epoch == first) != stands || l.free != releases {
							t.Errorf("the lease is %+v, want epoch %d %t, and it is free %t", l, first, stands, releases)
						}
						if n := r.svc.unread(reviewer); n != 0 {
							t.Errorf("the next holder gets %d messages that the host is done with; receipts %+v", n, r.svc.sent(native.RoleCallVerbReceipt, reviewer))
						}
						if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)) - reads; n > looks {
							t.Errorf("the ending asks %d times who has the role, want %d at most", n, looks)
						}
					})
				})
			}
		}
	}
}

func TestCase_E1_AnotherSessionIsNamedAndTheHostWantsTheRole(t *testing.T) {
	t.Parallel()
	for _, holder := range []string{"another session", "another process of this session"} {
		t.Run(holder, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(20 * time.Second)
				first := r.svc.leaseOf(reviewer).epoch
				r.svc.with(func() {
					delete(r.svc.leases, reviewer)
					r.svc.treat = func(q request, _ int) *treatment {
						return &treatment{loseRequest: q.Verb == native.RoleCallVerbClaim}
					}
				})
				pushRaw(r, reviewer.Name, first)
				r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
				r.svc.take(reviewer)
				if holder != "another session" {
					r.svc.with(func() { r.svc.leases[reviewer].session, r.svc.leases[reviewer].process = mySession, "another-process" })
				}
				r.Release(reviewer)
				_ = r.Claim(reviewer, false)
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				begun := time.Now()
				r.End(t.Context())
				pushWithin(t, "the end takes", time.Since(begun), 0, time.Second)
				after(time.Minute)
				goodbyeGoesLast(t, r, begun, time.Second)
				if l := r.svc.leaseOf(reviewer); l.free || tenureMine(l) {
					t.Errorf("the lease is %+v, want the other holder's", l)
				}
			})
		})
	}
}

func TestCase_E5_ARenewalLandsAfterTheRelease(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		for _, slow := range []time.Duration{500 * time.Millisecond, 3 * time.Second} {
			t.Run(fmt.Sprintf("a message is open %t, the claim takes %s", open, slow), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					if open {
						r.svc.store(reviewer, "one")
					}
					r.start(t)
					after(20 * time.Second)
					r.svc.with(func() {
						r.svc.treat = func(q request, n int) *treatment {
							if q.Verb == native.RoleCallVerbClaim && n == 2 {
								return &treatment{delay: slow}
							}
							return nil
						}
					})
					r.svc.lose(nil)
					r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
					r.Release(reviewer)
					time.AfterFunc(190*time.Millisecond, func() {
						for _, g := range r.host.open(reviewer) {
							r.host.answer(g, nativeclient.Handled)
						}
					})
					begun := time.Now()
					r.End(context.Background())
					pushWithin(t, "the end takes", time.Since(begun), 0, 5*time.Second)
					after(time.Minute)
					goodbyeGoesLast(t, r, begun, 5*time.Second)
					if l := r.svc.leaseOf(reviewer); !l.free {
						t.Errorf("the host has given the role up, and the session that has ended has it: %+v", l)
					}
				})
			})
		}
	}
}

func TestCase_E5_ASlowRenewalWhateverTheBound(t *testing.T) {
	t.Parallel()
	for bound, slow := range map[time.Duration]time.Duration{time.Second: 250 * time.Millisecond, 5 * time.Second: 1500 * time.Millisecond, time.Minute: 4 * time.Second} {
		for _, open := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s for the end, the claim takes %s, a message is open %t", bound, slow, open), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					if open {
						r.svc.store(reviewer, "one")
					}
					r.start(t)
					after(20 * time.Second)
					r.svc.with(func() {
						r.svc.treat = func(q request, n int) *treatment {
							if q.Verb == native.RoleCallVerbClaim && n == 2 {
								return &treatment{delay: slow}
							}
							return nil
						}
					})
					r.svc.lose(nil)
					r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
					r.Release(reviewer)
					time.AfterFunc(100*time.Millisecond, func() {
						for _, g := range r.host.open(reviewer) {
							r.host.answer(g, nativeclient.Handled)
						}
					})
					ctx, cancel := bounded(t, bound)
					defer cancel()
					begun := time.Now()
					r.End(ctx)
					after(time.Minute)
					goodbyeGoesLast(t, r, begun, bound)
					if l := r.svc.leaseOf(reviewer); !l.free {
						t.Errorf("the host has given the role up, and the session that has ended has it: %+v", l)
					}
					if n := r.svc.unread(reviewer); n != 0 {
						t.Errorf("the next holder gets %d messages that the host has handled", n)
					}
				})
			})
		}
	}
}

func TestCase_E5_AnEarlierTryWinsAfterTheHostHasHeardLost(t *testing.T) {
	t.Parallel()
	const claim, receipt, release = native.RoleCallVerbClaim, native.RoleCallVerbReceipt, native.RoleCallVerbRelease
	const third = "01a2a80a-e8ad-7241-9081-1218b905ccc0"
	for _, bound := range []time.Duration{5 * time.Second, time.Minute} {
		for _, isTold := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s for the end, the host has heard lost before %t", bound, isTold), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.host.answers = nil
					r.svc.store(reviewer, "one")
					r.start(t)
					after(10 * time.Second)
					want := []string{third}
					if isTold {
						own := r.svc.leaseOf(reviewer).epoch
						r.svc.take(reviewer)
						pushRaw(r, reviewer.Name, own)
						after(time.Second)
						want = []string{otherSession, third}
					}
					var theirs uint64
					r.svc.with(func() {
						theirs = r.svc.grant(reviewer, third, "third").epoch
						isFirst := true
						r.svc.treat = func(q request, _ int) *treatment {
							if q.Verb != claim || !isFirst {
								return nil
							}
							isFirst = false
							return &treatment{delay: 7 * time.Second}
						}
					})
					before := len(r.svc.sent(claim, reviewer))
					tenureClaim(t, r, reviewer, false)
					first := r.svc.await(claim, reviewer, before+1, time.Millisecond)
					r.svc.await(claim, reviewer, before+2, time.Millisecond)
					time.AfterFunc(400*time.Millisecond, func() { r.svc.with(func() { r.svc.leases[reviewer].free = true }) })
					time.AfterFunc(time.Until(first.At.Add(7*time.Second+4*lag)), func() { endHandlesAll(r, r.host.open(reviewer)) })
					ctx, cancel := bounded(t, bound)
					defer cancel()
					begun := time.Now()
					r.End(ctx)
					after(time.Minute)
					goodbyeGoesLast(t, r, begun, bound)
					if names := namesLost(r, reviewer); !slices.Equal(names, want) {
						t.Errorf("the host hears lost with %q, want %q", names, want)
					}
					l := r.svc.leaseOf(reviewer)
					if l.epoch <= theirs || l.session != mySession || !l.free {
						t.Fatalf("the lease is %+v, want this session's with an epoch above %d, given up", l, theirs)
					}
					if n := r.svc.unread(reviewer); n != 0 && !isTold {
						t.Errorf("the next holder gets %d messages that the host has handled", n)
					}
					if receipts := r.svc.sent(receipt, reviewer); len(receipts) != 0 && (receipts[len(receipts)-1].Epoch != l.epoch || receipts[len(receipts)-1].At.After(r.svc.sent(release, reviewer)[0].At)) {
						t.Errorf("the receipts are %+v, want the last one under the epoch %d and before its release", receipts, l.epoch)
					}
				})
			})
		}
	}
}

func TestCase_E5_TheEndWaitsForNoClaimOfARoleThatTheHostWants(t *testing.T) {
	t.Parallel()
	const claim = native.RoleCallVerbClaim
	for _, bound := range []time.Duration{5 * time.Second, time.Minute} {
		t.Run(bound.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == claim {
						return &treatment{delay: 20 * time.Second}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				tenureClaim(t, r, reviewer, false)
				r.svc.await(claim, reviewer, 2, 10*time.Millisecond)
				ctx, cancel := bounded(t, bound)
				defer cancel()
				begun := time.Now()
				r.End(ctx)
				pushWithin(t, "the end takes", time.Since(begun), 0, time.Second)
				after(time.Minute)
				goodbyeGoesLast(t, r, begun, time.Second)
				tenureReleased(t, r, reviewer)
			})
		})
	}
}

func TestCase_E5_NobodyHasTheRole(t *testing.T) {
	t.Parallel()
	for _, releases := range []bool{false, true} {
		t.Run(fmt.Sprintf("released %t", releases), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(20 * time.Second)
				r.svc.take(reviewer)
				r.svc.with(func() {
					r.svc.leases[reviewer].free = true
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.RoleCallVerbClaim && n == 2 {
							return &treatment{delay: 450 * time.Millisecond}
						}
						return nil
					}
				})
				r.svc.lose(nil)
				r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				after(50 * time.Millisecond)
				if releases {
					r.Release(reviewer)
				}
				after(60 * time.Millisecond)
				begun := time.Now()
				r.End(context.Background())
				pushWithin(t, "the end takes", time.Since(begun), 0, 2*time.Second)
				after(time.Minute)
				goodbyeGoesLast(t, r, begun, 2*time.Second)
				if l := r.svc.leaseOf(reviewer); l.session != mySession || l.free != releases {
					t.Errorf("the lease is %+v, want the claim's, and it is free %t", l, releases)
				}
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("the next holder gets %d messages that the host has handled", n)
				}
				if heard := r.host.heard(reviewer); slices.Contains(heard, nativeclient.WordLost) {
					t.Errorf("the host heard %q, and the role is its session's", heard)
				}
			})
		})
	}
}

func TestCase_E1_AClaimByForceIsOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(5 * time.Second)
		r.svc.take(reviewer)
		r.svc.push(reviewer)
		pushRaw(r, reviewer.Name, 1001)
		after(10 * time.Second)
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbClaim {
					return &treatment{delay: 300 * time.Millisecond}
				}
				return nil
			}
		})
		tenureClaim(t, r, reviewer, true)
		r.svc.await(native.RoleCallVerbClaim, reviewer, claims+1, time.Millisecond)
		r.Release(reviewer)
		r.End(context.Background())
		after(time.Minute)
		if l := r.svc.leaseOf(reviewer); l.session == mySession && !l.free {
			t.Errorf("the host has given the role up, and the session that has ended has taken it: %+v", l)
		}
	})
}

func TestCase_E5_TheClaimNeverWentOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(20 * time.Second)
		r.Release(reviewer)
		after(20 * time.Second)
		r.SetRights(rights("other"))
		_ = r.Claim(reviewer, false)
		after(time.Millisecond)
		r.Release(reviewer)
		begun := time.Now()
		r.End(context.Background())
		pushWithin(t, "the end takes", time.Since(begun), 0, time.Second)
	})
}

func TestCase_E5_NoClaimWentOutUnderTheNewRights(t *testing.T) {
	t.Parallel()
	for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
		t.Run(fmt.Sprintf("%s for the end", bound), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.config.Times.Redial = 10 * time.Millisecond
				r.start(t)
				after(20 * time.Second)
				r.svc.with(func() { r.svc.refuse = errors.New("no connection before the host has let the role go") })
				r.SetRights(rights("other"))
				tenureClaim(t, r, reviewer, false)
				r.Release(reviewer)
				r.svc.with(func() { r.svc.refuse = nil })
				ctx, cancel := bounded(t, bound)
				defer cancel()
				begun := time.Now()
				r.End(ctx)
				pushWithin(t, "the end takes", time.Since(begun), 0, min(bound/2, 1200*time.Millisecond))
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 0)
				goodbyeGoesLast(t, r, begun, bound)
			})
		})
	}
}

func TestCase_E1_TheHostHearsNoLossWhereTheLookNamesTheSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
		r.svc.treat = func(q request, n int) *treatment {
			switch {
			case q.Verb == native.RoleCallVerbClaim && n == 1:
				return &treatment{delay: 9 * time.Second}
			case q.Verb == native.RoleCallVerbRead && n == 2:
				return &treatment{loseAnswer: true}
			}
			return nil
		}
		r.start(t)
		after(8 * time.Second)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		after(3 * time.Second)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		over := make(chan struct{})
		go func() {
			r.End(context.Background())
			close(over)
		}()
		after(7 * time.Second)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		<-over
		if n := r.svc.unread(reviewer); n != 0 {
			t.Errorf("the next holder gets %d messages that the host has handled", n)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld)
	})
}

func TestCase_E5_AnOlderTryLandsAfterALaterOne(t *testing.T) {
	t.Parallel()
	for _, handsBack := range []bool{false, true} {
		for _, late := range []time.Duration{7 * time.Second, 9 * time.Second} {
			t.Run(fmt.Sprintf("hands back %t, the first try is %s late", handsBack, late), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.start(t)
					after(20 * time.Second)
					r.svc.with(func() {
						r.svc.treat = func(q request, n int) *treatment {
							if q.Verb == native.RoleCallVerbClaim && n == 2 {
								return &treatment{delay: late}
							}
							return nil
						}
						delete(r.svc.leases, reviewer)
					})
					r.svc.lose(nil)
					after(6500 * time.Millisecond)
					if handsBack {
						r.HandBack(reviewer)
					} else {
						r.Release(reviewer)
					}
					begun := time.Now()
					r.End(context.Background())
					pushWithin(t, "the end takes", time.Since(begun), 0, 5*time.Second)
					after(time.Minute)
					if l := r.svc.leaseOf(reviewer); len(r.svc.sent(native.RoleCallVerbClaim, reviewer)) != 3 || !l.free && !l.handedBack {
						t.Errorf("the lease is %+v after the claims %+v, want it given up", l, r.svc.sent(native.RoleCallVerbClaim, reviewer))
					}
				})
			})
		}
	}
}

func TestCase_E1_ARoleThatIsSettledCostsTheEndNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(20 * time.Second)
		first := r.svc.leaseOf(reviewer).epoch
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		pushRaw(r, reviewer.Name, first)
		after(3 * time.Second)
		if l := r.svc.leaseOf(reviewer); l.epoch <= first {
			t.Fatalf("the lease is %+v, want a new one", l)
		}
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		r.Release(reviewer)
		after(3 * time.Second)
		reads := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
		r.End(t.Context())
		if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)) - reads; n != 0 {
			t.Errorf("the end asks %d times who holds a role that no claim can have won", n)
		}
	})
}

func TestCase_E1_TheGoodbyeGoesWithTheNextConnection(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		roles   []nativeclient.Role
		isTried bool
	}{
		"no role":                                 {},
		"a role that the host has let go":         {roles: []nativeclient.Role{reviewer}},
		"the goodbye before it has had no answer": {isTried: true},
	} {
		for _, comes := range []time.Duration{400 * time.Millisecond, 1100 * time.Millisecond, 1700 * time.Millisecond} {
			t.Run(fmt.Sprintf("%s, and the connection comes after %s", name, comes), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, run.roles...)
					r.config.Times.Redial = 100 * time.Millisecond
					dial, up := r.config.Dial, time.Time{}
					r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
						c, err := dial(ctx, rights, events)
						if err == nil {
							up = time.Now()
						}
						return c, err
					}
					r.start(t)
					after(20 * time.Second)
					for _, role := range run.roles {
						r.Release(role)
					}
					after(20 * time.Second)
					away := errors.New("the server is not there")
					if isLost := false; run.isTried {
						r.svc.with(func() {
							r.svc.treat = func(q request, _ int) *treatment {
								if isLost || q.Verb != native.HeartbeatVerb || q.beat.End == "" {
									return nil
								}
								isLost = true
								go r.svc.lose(away)
								return &treatment{loseRequest: true}
							}
						})
					} else {
						r.svc.lose(away)
						after(time.Second)
					}
					time.AfterFunc(comes, func() { r.svc.with(func() { r.svc.refuse = nil }) })
					begun := time.Now()
					r.End(t.Context())
					said, due := goodbyes(r), up
					at := slices.IndexFunc(said, func(q request) bool { return !q.At.Before(up) })
					if !up.After(begun) || at < 0 {
						t.Fatalf("the last connection has come at %s, and the goodbyes are %+v", up, said)
					}
					if next := said[0].At.Add(time.Second); run.isTried && next.After(up) {
						due = next
					}
					pushWithin(t, "the goodbye goes after its time", said[at].At.Sub(due), 0, 0)
				})
			})
		}
	}
}

func goodbyeGoesLast(t *testing.T, r *rig, begun time.Time, within time.Duration) {
	t.Helper()
	beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
	at := slices.IndexFunc(beats, func(q request) bool { return q.beat.End != "" })
	if at < 0 {
		t.Error("no goodbye goes out")
		return
	}
	pushWithin(t, "the goodbye goes", beats[at].At.Sub(begun), 0, within)
	for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbReceipt, native.RoleCallVerbRelease} {
		for _, q := range r.svc.sent(verb, reviewer) {
			if q.At.After(beats[at].At) {
				t.Errorf("a %s goes out %s after the goodbye", verb, q.At.Sub(beats[at].At))
			}
		}
	}
}

func TestCase_E5_AnOlderClaimArrivesLate(t *testing.T) {
	t.Parallel()
	for _, releases := range []bool{false, true} {
		for _, handles := range []bool{false, true} {
			for _, how := range []treatment{{delay: 9 * time.Second}, {delay: 9 * time.Second, loseAnswer: true}} {
				for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
					if !releases && !handles {
						continue
					}
					t.Run(fmt.Sprintf("released %t, handled %t, its answer lost %t, %s for the end", releases, handles, how.loseAnswer, bound), func(t *testing.T) {
						t.Parallel()
						synctest.Test(t, func(t *testing.T) {
							r := newRig(t, reviewer)
							r.host.answers = func(*given) *nativeclient.Answer { return nil }
							r.svc.store(reviewer, "one")
							r.svc.treat = func(q request, n int) *treatment {
								if q.Verb == native.RoleCallVerbClaim && n == 1 {
									return &how
								}
								if q.Verb == native.RoleCallVerbRead && how.loseAnswer {
									return &treatment{delay: lag}
								}
								return nil
							}
							r.start(t)
							after(8 * time.Second)
							first := r.svc.leaseOf(reviewer).epoch
							r.svc.with(func() { delete(r.svc.leases, reviewer) })
							after(3 * time.Second)
							if l := r.svc.leaseOf(reviewer); first == 0 || l.epoch <= first {
								t.Fatalf("the lease is %+v after epoch %d, want the late claim's", l, first)
							}
							if handles {
								r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
							} else {
								r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
							}
							if releases {
								r.Release(reviewer)
							}
							ctx, cancel := context.WithTimeout(t.Context(), bound)
							defer cancel()
							begun := time.Now()
							r.End(ctx)
							pushWithin(t, "the end takes", time.Since(begun), 0, time.Second)
							after(time.Minute)
							goodbyeGoesLast(t, r, begun, bound)
							if l := r.svc.leaseOf(reviewer); l.epoch <= first || l.free != releases {
								t.Errorf("the lease is %+v, want the late claim's, and it is free %t", l, releases)
							}
							if n := r.svc.unread(reviewer); (n == 0) != handles {
								t.Errorf("%d messages are left, and the host has handled it %t", n, handles)
							}
							if handles && how.loseAnswer {
								if q := r.svc.nth(native.RoleCallVerbReceipt, reviewer, 1); q.Epoch != first {
									t.Errorf("the first receipt names the epoch %d, want %d, which is over", q.Epoch, first)
								}
							}
						})
					})
				}
			}
		}
	}
}

func TestCase_E1_ALateClaimWinsARoleThatTheHostKnowsAsLost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(20 * time.Second)
		r.svc.with(func() {
			claims := 0
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb != native.RoleCallVerbClaim {
					return nil
				}
				if claims++; claims > 1 {
					return nil
				}
				return &treatment{delay: 7 * time.Second}
			}
		})
		other := r.svc.take(reviewer)
		_ = r.Claim(reviewer, false)
		after(6500 * time.Millisecond)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		begun := time.Now()
		r.End(t.Context())
		after(time.Minute)
		goodbyeGoesLast(t, r, begun, 11*time.Second)
		if l := r.svc.leaseOf(reviewer); l.epoch <= other || !l.free {
			t.Errorf("the lease is %+v, want a newer one than %d, given up", l, other)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
	})
}

func TestCase_E1_ALateClaimOfAnOpenWishKeepsTheRoleAtTheEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(20 * time.Second)
		r.svc.with(func() {
			claims := 0
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb != native.RoleCallVerbClaim {
					return nil
				}
				if claims++; claims > 1 {
					return nil
				}
				return &treatment{delay: 1700 * time.Millisecond}
			}
		})
		other := r.svc.take(reviewer)
		_ = r.Claim(reviewer, false)
		after(200 * time.Millisecond)
		r.svc.lose(nil)
		after(100 * time.Millisecond)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		begun := time.Now()
		r.End(t.Context())
		after(time.Minute)
		goodbyeGoesLast(t, r, begun, 11*time.Second)
		if l := r.svc.leaseOf(reviewer); l.epoch <= other || l.free {
			t.Errorf("the lease is %+v, want a newer one than %d, kept", l, other)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
	})
}

func TestCase_E1_TheEndLooksForALeaseOnlyWhereOneCanBe(t *testing.T) {
	t.Parallel()
	const short = 2 * time.Second
	for _, run := range []struct {
		name          string
		handles       bool
		claims, reads *treatment
		again         bool
		unread        int
		within        time.Duration
	}{
		{name: "the host has little time, and the answer to the claim is lost", handles: true, claims: &treatment{loseAnswer: true}, unread: 0, within: short},
		{name: "nothing is owed, and the claim is lost", claims: &treatment{loseRequest: true}, unread: 1, within: 500 * time.Millisecond},
		{name: "the claim has not gone out", handles: true, again: true, unread: 1, within: 500 * time.Millisecond},
		{name: "the look names the epoch that is over", handles: true, claims: &treatment{loseRequest: true}, reads: &treatment{}, unread: 1, within: short},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(3 * time.Second)
				loses := func() uint64 {
					epoch := r.svc.leaseOf(reviewer).epoch
					r.svc.with(func() { delete(r.svc.leases, reviewer) })
					pushRaw(r, reviewer.Name, epoch)
					after(500 * time.Millisecond)
					return epoch
				}
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.svc.push(reviewer)
				after(time.Second)
				first := r.svc.leaseOf(reviewer).epoch
				if run.again {
					first = loses()
				}
				r.svc.with(func() {
					r.svc.treat = func(q request, _ int) *treatment {
						switch {
						case q.Verb == native.RoleCallVerbClaim:
							return run.claims
						case q.Verb == native.RoleCallVerbRead && run.reads != nil:
							return &treatment{answer: leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: first, Holder: (&lease{session: mySession, process: myProcess}).holder()})}
						}
						return nil
					}
				})
				loses()
				if run.handles {
					r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				} else {
					r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
				}
				after(100 * time.Millisecond)
				ctx, cancel := context.WithTimeout(t.Context(), short)
				defer cancel()
				begun := time.Now()
				r.End(ctx)
				pushWithin(t, "the end takes", time.Since(begun), 0, run.within)
				after(time.Minute)
				if n := r.svc.unread(reviewer); n != run.unread {
					t.Errorf("%d messages are left, want %d; receipts %+v", n, run.unread, r.svc.sent(native.RoleCallVerbReceipt, reviewer))
				}
				for _, q := range r.svc.sent(native.RoleCallVerbReceipt, reviewer) {
					if q.Epoch == first {
						t.Errorf("a receipt goes out under the epoch that is over: %+v", q)
					}
				}
			})
		})
	}
}

func TestCase_E1_ARoleIsGivenUpAndTheOpenCallDoesNotEnd(t *testing.T) {
	t.Parallel()
	for _, handsBack := range []bool{false, true} {
		for _, bound := range []time.Duration{time.Second, 5 * time.Second, 10 * time.Second, time.Minute, 0} {
			for _, later := range []time.Duration{0, 20 * time.Millisecond, 4 * time.Second} {
				t.Run(fmt.Sprintf("hands back %t, %s for the end, which begins %s later", handsBack, bound, later), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, reviewer)
						r.host.answers = func(*given) *nativeclient.Answer { return nil }
						r.svc.store(reviewer, "one")
						r.start(t)
						after(time.Second)
						want := native.RoleReleaseModeRelease
						if handsBack {
							want = native.RoleReleaseModeHandBack
							r.HandBack(reviewer)
						} else {
							r.Release(reviewer)
						}
						after(later)
						ctx, cancel := bounded(t, bound)
						defer cancel()
						begun, most := time.Now(), bound
						if bound == 0 {
							most = endBound + endFarewell
						}
						r.End(ctx)
						after(time.Second)
						goodbyeGoesLast(t, r, begun, most)
						gone := r.svc.sent(native.RoleCallVerbRelease, reviewer)
						if len(gone) != 1 || gone[0].release.Mode != want {
							t.Fatalf("the releases are %+v, want one by %s", gone, want)
						}
						if end := goodbyes(r)[0].At; !end.After(gone[0].At) {
							t.Errorf("the goodbye goes %s after the release, want it later", end.Sub(gone[0].At))
						}
						if l := r.svc.leaseOf(reviewer); !l.free && !l.handedBack {
							t.Errorf("the host has given the role up, and the session that has ended keeps it: %+v", l)
						}
					})
				})
			}
		}
	}
}

func TestCase_E1_AClaimByForceAfterTheEndHasBegun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(3 * time.Second)
		r.svc.take(reviewer)
		r.svc.push(reviewer)
		after(200 * time.Millisecond)
		over := make(chan struct{})
		go func() {
			r.End(context.Background())
			close(over)
		}()
		after(100 * time.Millisecond)
		claims := len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
		if err := r.Claim(reviewer, true); err == nil {
			t.Error("a claim by force is taken while the session ends")
		}
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		<-over
		after(time.Minute)
		if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != claims {
			t.Errorf("%d claims go out after the end has begun", n-claims)
		}
		if l := r.svc.leaseOf(reviewer); l.session != otherSession {
			t.Errorf("the lease is %+v, want the other session's", l)
		}
	})
}

func TestCase_E1_AReceiptIsOwedForALostRoleAndTheHostClaimsByForceAtTheEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(3 * time.Second)
		r.svc.take(reviewer)
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				return &treatment{loseRequest: q.Verb == native.RoleCallVerbRead}
			}
		})
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(6 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		tenureCount(t, r, native.RoleCallVerbReceipt, reviewer, 1)
		r.svc.with(func() { r.svc.treat = nil })
		over := make(chan struct{})
		go func() {
			r.End(context.Background())
			close(over)
		}()
		after(time.Millisecond)
		if err := r.Claim(reviewer, true); err == nil {
			t.Error("a claim by force is taken while the session ends")
		}
		<-over
		after(time.Minute)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 1)
		tenureCount(t, r, native.RoleCallVerbReceipt, reviewer, 1)
		if l := r.svc.leaseOf(reviewer); l.session != otherSession {
			t.Errorf("the lease is %+v, want the other session's", l)
		}
	})
}

func TestCase_E5_TheConnectionComesBackInTheShareOfTheEnd(t *testing.T) {
	t.Parallel()
	for _, releases := range []bool{false, true} {
		for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
			t.Run(fmt.Sprintf("released %t, %s for the end", releases, bound), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.config.Times.Redial, r.config.Times.HeartbeatMost = 10*time.Millisecond, 10*time.Millisecond
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					r.svc.store(reviewer, "one")
					r.start(t)
					after(20 * time.Second)
					r.svc.lose(errors.New("nobody answers"))
					r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
					if releases {
						r.Release(reviewer)
					}
					after(time.Second)
					goodbye := min(5*time.Second, bound/2)
					roles := min(10*time.Second, bound-goodbye)
					go func() {
						time.Sleep(roles + goodbye/10)
						r.svc.with(func() { r.svc.refuse = nil })
					}()
					ctx, cancel := context.WithTimeout(t.Context(), bound)
					defer cancel()
					begun := time.Now()
					r.End(ctx)
					pushWithin(t, "the end takes", time.Since(begun), roles, roles+goodbye)
					goodbyeGoesLast(t, r, begun, bound)
					if n := r.svc.unread(reviewer); n != 0 {
						t.Errorf("the next holder gets %d messages that the host has handled", n)
					}
					if l := r.svc.leaseOf(reviewer); l.free != releases {
						t.Errorf("the lease is %+v, want it free %t", l, releases)
					}
					receipts, gone := r.svc.sent(native.RoleCallVerbReceipt, reviewer), r.svc.sent(native.RoleCallVerbRelease, reviewer)
					if releases && (len(receipts) != 1 || len(gone) != 1 || gone[0].At.Sub(receipts[0].At) < lag) {
						t.Errorf("the receipts are %+v and the releases %+v, want one release after the answer to one receipt", receipts, gone)
					}
				})
			})
		}
	}
}

func TestCase_E5_TheAnswerToTheClaimEndsTheSearch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbClaim {
				return &treatment{delay: 2 * time.Second}
			}
			return nil
		}
		r.start(t)
		r.svc.take(reviewer)
		tenureClaim(t, r, reviewer, false)
		after(100 * time.Millisecond)
		r.Release(reviewer)
		begun := time.Now()
		r.End(t.Context())
		pushWithin(t, "the end takes", time.Since(begun), 1500*time.Millisecond, 3*time.Second)
	})
}

func TestAShortEndAsksEachQuarterOfItsBound(t *testing.T) {
	t.Parallel()
	for bound, pause := range map[time.Duration]time.Duration{2 * time.Second: 500 * time.Millisecond, 8 * time.Second: time.Second} {
		t.Run(bound.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, _ int) *treatment { return &treatment{loseRequest: q.Verb == native.RoleCallVerbClaim} }
				r.start(t)
				after(time.Second)
				r.Release(reviewer)
				before := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
				ctx, cancel := context.WithTimeout(context.Background(), bound)
				defer cancel()
				r.End(ctx)
				looks := r.svc.sent(native.RoleCallVerbRead, reviewer)[before:]
				if len(looks) < 2 {
					t.Fatalf("%d looks go out in the end, want one for each %s", len(looks), pause)
				}
				for i, look := range looks[1:] {
					if got := look.At.Sub(looks[i].At); got != pause {
						t.Errorf("look %d follows after %s, want %s", i+2, got, pause)
					}
				}
			})
		})
	}
}

func TestCase_E5_TheEndSpacesUnansweredLooks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbClaim || q.Verb == native.RoleCallVerbRead}
		}
		r.start(t)
		after(time.Second)
		r.Release(reviewer)
		before := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		r.End(ctx)
		looks := r.svc.sent(native.RoleCallVerbRead, reviewer)[before:]
		if len(looks) < 8 {
			t.Fatalf("%d looks go out, want at least eight unanswered looks", len(looks))
		}
		for i, q := range looks[1:] {
			if got := q.At.Sub(looks[i].At); got != time.Second {
				t.Errorf("look %d follows after %s, want one second", i+2, got)
			}
		}
	})
}

func TestCase_E5_ANewConnectionLooksBeforeTheNextSecond(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Times.Redial, r.config.Times.HeartbeatMost = 10*time.Millisecond, 10*time.Millisecond
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbClaim || q.Verb == native.RoleCallVerbRead}
		}
		r.start(t)
		after(time.Second)
		r.Release(reviewer)
		before := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
		over := make(chan struct{})
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			r.End(ctx)
			close(over)
		}()
		after(100 * time.Millisecond)
		first := r.svc.nth(native.RoleCallVerbRead, reviewer, before+1)
		r.svc.lose(nil)
		after(100 * time.Millisecond)
		looks := r.svc.sent(native.RoleCallVerbRead, reviewer)[before:]
		if len(looks) != 2 {
			t.Errorf("%d looks go out across the reconnect, want one on each connection", len(looks))
		} else {
			pushWithin(t, "the new connection looks", looks[1].At.Sub(first.At), 0, 200*time.Millisecond)
		}
		<-over
	})
}

func TestCase_E5_ASlowReceiptKeepsAReleaseBeforeTheGoodbye(t *testing.T) {
	t.Parallel()
	for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
		for _, releases := range []bool{false, true} {
			for _, never := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, released %t, unanswered %t", bound, releases, never), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r := newRig(t, reviewer)
						r.config.Times.Redial, r.config.Times.HeartbeatMost = 10*time.Millisecond, 10*time.Millisecond
						r.host.answers = func(*given) *nativeclient.Answer { return nil }
						r.svc.store(reviewer, "one")
						r.svc.treat = func(q request, _ int) *treatment {
							if q.Verb == native.RoleCallVerbReceipt {
								return &treatment{delay: 700 * time.Millisecond, loseRequest: never}
							}
							return nil
						}
						r.start(t)
						after(20 * time.Second)
						r.svc.lose(errors.New("nobody answers"))
						r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
						if releases {
							r.Release(reviewer)
						}
						after(time.Second)
						goodbye := min(5*time.Second, bound/2)
						roles := bound - goodbye
						backAt := roles + goodbye/10
						go func() {
							time.Sleep(backAt)
							r.svc.with(func() { r.svc.refuse = nil })
						}()
						ctx, cancel := context.WithTimeout(t.Context(), bound)
						defer cancel()
						begun := time.Now()
						r.End(ctx)
						goodbyeGoesLast(t, r, begun, roles+goodbye)
						receipts := r.svc.sent(native.RoleCallVerbReceipt, reviewer)
						gone := r.svc.sent(native.RoleCallVerbRelease, reviewer)
						if len(receipts) != 1 || releases && len(gone) != 1 || !releases && len(gone) != 0 {
							t.Fatalf("%d receipts and %d releases go out, want one receipt and release %t", len(receipts), len(gone), releases)
						}
						if releases {
							latest := receipts[0].At.Add((begun.Add(roles + goodbye).Sub(receipts[0].At)) / 2)
							if !gone[0].At.After(receipts[0].At) || gone[0].At.After(latest) {
								t.Errorf("the release goes at %s after the receipt at %s, want it before half the rest ends at %s", gone[0].At.Sub(begun), receipts[0].At.Sub(begun), latest.Sub(begun))
							}
							if !never && bound >= 5*time.Second && gone[0].At.Sub(receipts[0].At) < 700*time.Millisecond+2*lag {
								t.Error("the release goes before the slow receipt has its answer")
							}
						}
						beats := r.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
						at := slices.IndexFunc(beats, func(q request) bool { return q.beat.End != "" })
						if at >= 0 {
							latest := receipts[0].At.Add((begun.Add(roles + goodbye).Sub(receipts[0].At)) / 2)
							pushWithin(t, "the goodbye keeps half the rest", beats[at].At.Sub(begun), 0, latest.Sub(begun)+lag)
						}
						if l := r.svc.leaseOf(reviewer); l.free != releases {
							t.Errorf("the lease is %+v, want it free %t", l, releases)
						}
					})
				})
			}
		}
	}
}

func TestCase_K9_ALateLookEstablishesItsOwnEpochBeforeTheClaimRepeats(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "trigger")
		r.svc.store(reviewer, "one")
		r.start(t)
		after(10 * time.Second)
		begun := time.Now()
		reads, claims := 0, 0
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Role != reviewer {
					return nil
				}
				switch q.Verb {
				case native.RoleCallVerbRead:
					switch reads++; reads {
					case 1:
						return &treatment{delay: 7 * time.Second}
					case 2:
						return &treatment{loseRequest: true}
					}
				case native.RoleCallVerbClaim:
					if claims++; claims == 1 {
						return &treatment{loseRequest: true}
					}
				}
				return nil
			}
			r.svc.grant(reviewer, mySession, myProcess)
		})
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
		after(6 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		if err := r.Claim(reviewer, false); err != nil {
			t.Fatal(err)
		}
		after(2 * time.Second)
		epoch := r.svc.leaseOf(reviewer).epoch
		wantHeld(t, r, reviewer, epoch)
		if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != 2 {
			t.Errorf("%d claims have gone out before the late look is taken, want the initial claim and one lost request", n)
		}
		given := r.host.of(reviewer)
		if len(given) != 3 {
			t.Fatalf("the host gets %d copies, want trigger, one, and the new read's repeat", len(given))
		}
		if given[2].Text != "one" || !given[2].Item.Copy.Repeat {
			t.Error("the new hold does not give the put-off message with its repeat mark")
		}
		pages := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(pages) < 2 || pages[len(pages)-1].Epoch != epoch || pages[len(pages)-1].At.Sub(begun) >= 9*time.Second {
			t.Errorf("the new epoch is not read before the claim can repeat: %+v", pages)
		}
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordHeld)
	})
}

func TestCase_E5_AnyLookAnsweredWithinTheBoundCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.treat = func(q request, _ int) *treatment {
			switch q.Verb {
			case native.RoleCallVerbClaim:
				return &treatment{loseAnswer: true}
			case native.RoleCallVerbRead:
				return &treatment{delay: 7 * time.Second}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		tenureClaim(t, r, reviewer, false)
		after(200 * time.Millisecond)
		if !tenureMine(r.svc.leaseOf(reviewer)) {
			t.Fatal("the claim did not win")
		}
		r.Release(reviewer)
		begun := time.Now()
		r.End(t.Context())
		if l := r.svc.leaseOf(reviewer); tenureMine(l) {
			t.Errorf("a look answered within the bound leaves unwanted epoch %d held", l.epoch)
		}
		goodbyeGoesLast(t, r, begun, endBound+endFarewell)
	})
}

func TestCase_E3_EachWayToAnEpochThatTheHostLetsGo(t *testing.T) {
	t.Parallel()
	silentClaims := func(q request, n int) bool { return q.Verb == native.RoleCallVerbClaim && n > 1 }
	loseLeases := func(r *rig) { r.svc.with(func() { delete(r.svc.leases, reviewer) }) }
	treat := func(r *rig, how func(q request, n int) *treatment) { r.svc.with(func() { r.svc.treat = how }) }
	oldRead := catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded})
	reconnects := func(r *rig, first uint64, look *treatment) time.Time {
		treat(r, func(q request, n int) *treatment {
			switch {
			case silentClaims(q, n):
				return &treatment{loseAnswer: true}
			case q.Verb == native.RoleCallVerbCatchup && q.Epoch == first:
				return &treatment{answer: oldRead}
			case q.Verb == native.RoleCallVerbRead:
				return look
			}
			return nil
		})
		r.svc.lose(nil)
		loseLeases(r)
		return r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond).At
	}
	type play struct {
		name  string
		beat  time.Duration
		mail  []string
		upTo  func(t *testing.T, r *rig, first uint64)
		lapse time.Duration
	}
	plays := []play{
		{name: "the heartbeat's look finds no lease", upTo: func(_ *testing.T, r *rig, _ uint64) {
			treat(r, func(q request, n int) *treatment { return &treatment{loseAnswer: silentClaims(q, n)} })
			loseLeases(r)
			r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
			after(200 * time.Millisecond)
		}},
		{name: "the host claims by force just before", upTo: func(t *testing.T, r *rig, _ uint64) {
			treat(r, func(q request, n int) *treatment {
				if q.Verb == native.RoleCallVerbRead && n == 2 {
					return &treatment{delay: 3 * time.Second}
				}
				return &treatment{loseAnswer: silentClaims(q, n)}
			})
			loseLeases(r)
			r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
			tenureClaim(t, r, reviewer, true)
			r.svc.await(native.RoleCallVerbRead, reviewer, 2, 10*time.Millisecond)
			after(200 * time.Millisecond)
		}},
		{name: "a look is out when the service tells the claim to wait", beat: 8 * time.Second, upTo: func(t *testing.T, r *rig, _ uint64) {
			const slow = 3500 * time.Millisecond
			treat(r, func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbClaim && n == 3:
					r.svc.grant(reviewer, mySession, myProcess).authority = q.Authority
					return &treatment{delay: slow, answer: unavailable(q.Verb, time.Minute)}
				case q.Verb == native.RoleCallVerbRead && n > 1:
					return &treatment{delay: 3 * time.Second}
				}
				return &treatment{loseRequest: silentClaims(q, n)}
			})
			looks := len(r.svc.sent(native.RoleCallVerbRead, reviewer))
			loseLeases(r)
			claim := r.svc.await(native.RoleCallVerbClaim, reviewer, 3, 10*time.Millisecond)
			look := r.svc.await(native.RoleCallVerbRead, reviewer, looks+2, 10*time.Millisecond)
			told := claim.At.Add(slow + 2*lag)
			if !look.At.Before(told) || !told.Before(look.At.Add(3*time.Second)) {
				t.Fatalf("the look goes at %s and the claim is told to wait at %s, want that while the look is out", look.At, told)
			}
			after(time.Until(told) + 10*time.Millisecond)
		}},
		{name: "a new connection reads the mail beside the claim", upTo: func(_ *testing.T, r *rig, first uint64) {
			reconnects(r, first, &treatment{delay: time.Second})
			after(100 * time.Millisecond)
		}},
		{name: "no look is answered within the five seconds", upTo: func(t *testing.T, r *rig, first uint64) {
			look := &treatment{loseRequest: true}
			reconnects(r, first, look)
			after(6 * time.Second)
			r.svc.with(func() { look.loseRequest = false })
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		}},
	}
	for _, slow := range []time.Duration{1500 * time.Millisecond, 3 * time.Second, 4500 * time.Millisecond} {
		plays = append(plays, play{name: fmt.Sprintf("the receipt of an earlier message is superseded after %s", slow), mail: []string{"earlier"}, upTo: func(t *testing.T, r *rig, first uint64) {
			treat(r, func(q request, n int) *treatment {
				switch {
				case q.Verb == native.RoleCallVerbReceipt && n == 1:
					return &treatment{delay: slow - 2*lag, answer: endAnswer(native.RoleEndResultSuperseded)}
				case q.Verb == native.RoleCallVerbRead:
					return &treatment{delay: time.Second}
				}
				return &treatment{loseAnswer: silentClaims(q, n)}
			})
			r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
			synctest.Wait()
			loseLeases(r)
			tenureClaim(t, r, reviewer, false)
			r.svc.await(native.RoleCallVerbRead, reviewer, 1, 10*time.Millisecond)
			after(100 * time.Millisecond)
		}})
	}
	for _, p := range plays {
		for _, handsBack := range []bool{false, true} {
			for _, refuses := range []bool{false, true} {
				for _, later := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s, hands back %t, refuses %t, after the release %t", p.name, handsBack, refuses, later), func(t *testing.T) {
						t.Parallel()
						synctest.Test(t, func(t *testing.T) {
							r := newRig(t, reviewer)
							r.config.Times.Heartbeat = p.beat
							r.host.answers = func(*given) *nativeclient.Answer { return nil }
							mail := append(p.mail[:len(p.mail):len(p.mail)], "one")
							for _, text := range mail {
								r.svc.store(reviewer, text)
							}
							r.start(t)
							after(3 * time.Second)
							first := r.svc.leaseOf(reviewer).epoch
							p.upTo(t, r, first)
							l := r.svc.leaseOf(reviewer)
							if !tenureMine(l) || l.epoch == first || len(r.svc.sent(native.RoleCallVerbRelease, reviewer)) != 0 {
								t.Fatalf("the claim without an answer took no new lease: %+v", l)
							}
							answer := nativeclient.Handled
							if refuses {
								answer = nativeclient.Never
							}
							ends := func() { r.host.answer(r.host.open(reviewer)[0], answer) }
							if !later {
								ends()
								after(50 * time.Millisecond)
							}
							if handsBack {
								r.HandBack(reviewer)
							} else {
								r.Release(reviewer)
							}
							if later {
								after(700 * time.Millisecond)
								ends()
							}
							after(5 * time.Minute)
							if n := r.svc.unread(reviewer); n != 0 {
								t.Errorf("the next holder gets %d messages that the host is done with", n)
							}
							wantTexts(t, r, reviewer, mail...)
							tenureReleased(t, r, reviewer, l.epoch)
							if l := r.svc.leaseOf(reviewer); l.handedBack != handsBack || l.free == handsBack {
								t.Errorf("the lease is %+v, want it given up as the host said", l)
							}
						})
					})
				}
			}
		}
	}
}

func TestARefusalAnsweredSupersededGoesUnderTheSessionsNextEpoch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		first := r.svc.leaseOf(reviewer).epoch
		r.svc.with(func() { r.svc.grant(reviewer, mySession, myProcess) })
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Never)
		after(10 * time.Second)
		var under []uint64
		for _, q := range r.svc.sent(native.RoleCallVerbRefuse, reviewer) {
			under = append(under, q.Epoch)
		}
		if !slices.Equal(under, []uint64{first, first + 1}) {
			t.Errorf("the refusal goes under the epochs %d, want %d and then %d", under, first, first+1)
		}
		readingUnread(t, r, reviewer, 0)
		wantTexts(t, r, reviewer, "one")
	})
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

func TestCase_E5_NobodyHasTheRoleWhateverTheBound(t *testing.T) {
	t.Parallel()
	for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
		t.Run(fmt.Sprintf("%s for the end", bound), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(20 * time.Second)
				r.svc.with(func() {
					delete(r.svc.leases, reviewer)
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == native.RoleCallVerbClaim && n == 2 {
							return &treatment{delay: 200 * time.Millisecond}
						}
						return nil
					}
				})
				r.svc.lose(nil)
				r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
				r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
				ctx, cancel := bounded(t, bound)
				defer cancel()
				begun := time.Now()
				r.End(ctx)
				after(time.Minute)
				goodbyeGoesLast(t, r, begun, bound)
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("the next holder gets %d messages that the host has handled", n)
				}
				tenureReleased(t, r, reviewer)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Errorf("the host still wants the role, and the lease is %+v", l)
				}
			})
		})
	}
}

func TestCase_E5_TheConnectionComesBackInTheShareOfTheEndAndTheLeaseIsUnknown(t *testing.T) {
	t.Parallel()
	for _, releases := range []bool{false, true} {
		for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
			t.Run(fmt.Sprintf("released %t, %s for the end", releases, bound), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.config.Times.Redial, r.config.Times.HeartbeatMost = 10*time.Millisecond, 10*time.Millisecond
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					r.svc.store(reviewer, "one")
					r.start(t)
					after(20 * time.Second)
					r.svc.with(func() {
						delete(r.svc.leases, reviewer)
						r.svc.treat = func(q request, _ int) *treatment {
							return &treatment{loseAnswer: q.Verb == native.RoleCallVerbClaim}
						}
					})
					tenureClaim(t, r, reviewer, false)
					after(100 * time.Millisecond)
					l := r.svc.leaseOf(reviewer)
					r.svc.lose(errors.New("nobody answers"))
					r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
					if releases {
						r.Release(reviewer)
					}
					after(time.Second)
					goodbye := min(5*time.Second, bound/2)
					roles := min(10*time.Second, bound-goodbye)
					time.AfterFunc(roles+goodbye/10, func() { r.svc.with(func() { r.svc.refuse = nil }) })
					ctx, cancel := bounded(t, bound)
					defer cancel()
					begun := time.Now()
					r.End(ctx)
					pushWithin(t, "the end takes", time.Since(begun), roles, roles+goodbye)
					after(time.Minute)
					goodbyeGoesLast(t, r, begun, bound)
					if n := r.svc.unread(reviewer); n != 0 {
						t.Errorf("the next holder gets %d messages that the host has handled", n)
					}
					if releases {
						tenureReleased(t, r, reviewer, l.epoch)
					} else {
						tenureReleased(t, r, reviewer)
					}
				})
			})
		}
	}
}

type endingConnection struct {
	*connection
	reply func(request, int, *pending)
}

func (c endingConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	verb := strings.Split(subject, ".")[3]
	if verb != native.RoleCallVerbClaim && verb != native.RoleCallVerbRead {
		return c.connection.Send(subject, header, body, id)
	}
	q := c.s.read(verb, header, body)
	n := len(c.s.sent(verb, q.Role)) + 1
	c.s.with(func() { c.s.arrives(q) })
	p := &pending{c: c.connection, answer: make(chan []byte, 1)}
	c.reply(q, n, p)
	return p, nil
}

func TestCase_E5_AnEpochBelongsToTheClaimsThatCouldWinWhenTheLookWentOut(t *testing.T) {
	t.Parallel()
	for _, isOvertaken := range []bool{true, false} {
		for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
			t.Run(fmt.Sprintf("a newer look overtakes the first %t, %s for the end", isOvertaken, bound), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					ending, looks := false, 0
					isRepeatServed := false
					roles := min(10*time.Second, bound-min(5*time.Second, bound/2))
					pause := min(time.Second, bound/4)
					dial := r.config.Dial
					r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
						conn, err := dial(ctx, rights, events)
						if err != nil {
							return nil, err
						}
						return endingConnection{connection: conn.(*connection), reply: func(q request, n int, p *pending) {
							switch q.Verb {
							case native.RoleCallVerbClaim:
								if n == 1 {
									r.svc.with(func() { r.svc.grant(reviewer, mySession, myProcess) })
								} else {
									time.AfterFunc(9500*time.Millisecond, func() {
										r.svc.with(func() {
											r.svc.serve(q)
											isRepeatServed = true
										})
									})
								}
							case native.RoleCallVerbRead:
								if !ending {
									return
								}
								looks++
								if isOvertaken && looks == 1 {
									time.AfterFunc(pause+50*time.Millisecond, func() {
										p.answer <- leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
									})
									return
								}
								var raw []byte
								r.svc.with(func() {
									raw = r.svc.serve(q)
									if isOvertaken && looks == 2 {
										delete(r.svc.leases, reviewer)
									}
								})
								if isOvertaken && looks == 2 {
									time.AfterFunc(100*time.Millisecond, func() { p.answer <- raw })
								} else {
									p.answer <- raw
								}
							}
						}}, nil
					}
					r.start(t)
					first := r.svc.await(native.RoleCallVerbClaim, reviewer, 1, time.Millisecond)
					second := r.svc.await(native.RoleCallVerbClaim, reviewer, 2, time.Millisecond)
					pushWithin(t, "the repeat goes", second.At.Sub(first.At), 5*time.Second, 6250*time.Millisecond)
					r.Release(reviewer)
					after(time.Until(first.At.Add(11040 * time.Millisecond)))
					ending = true
					ctx, cancel := bounded(t, bound)
					defer cancel()
					begun := time.Now()
					r.End(ctx)
					goodbyeGoesLast(t, r, begun, bound)
					if bound < time.Minute {
						pushWithin(t, "the unresolved second claim keeps the roles' share", goodbyes(r)[0].At.Sub(begun), roles, bound)
						endingAsksUntil(t, r, begun, begun.Add(roles), pause)
						return
					}
					if l := r.svc.leaseOf(reviewer); !l.free || !isRepeatServed {
						t.Errorf("the second claim has reached the service %t, and the lease is %+v, want it free after that claim", isRepeatServed, l)
					}
					after(time.Minute)
					if l := r.svc.leaseOf(reviewer); !l.free {
						t.Errorf("a later claim restores the ended session's lease: %+v", l)
					}
				})
			})
		}
	}
}

func TestCase_E5_ABeforeEndLookCountsClaimsForTenSeconds(t *testing.T) {
	t.Parallel()
	for _, bound := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
		t.Run(fmt.Sprintf("%s for the end", bound), func(t *testing.T) {
			t.Parallel()
			for range 60 {
				if endsBesideALookBeforeTheSecondClaim(t, bound) {
					return
				}
			}
			t.Fatal("in no play does the second claim go after the first look")
		})
	}
}
func endsBesideALookBeforeTheSecondClaim(t *testing.T, bound time.Duration) (reached bool) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Times.Heartbeat = 5050 * time.Millisecond
		ending, served := false, 0
		var looks []request
		dial := r.config.Dial
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			conn, err := dial(ctx, rights, events)
			if err != nil {
				return nil, err
			}
			return endingConnection{connection: conn.(*connection), reply: func(q request, n int, p *pending) {
				if q.Verb == native.RoleCallVerbClaim {
					delay := 9500 * time.Millisecond
					if n == 1 {
						delay = 9 * time.Second
					}
					time.AfterFunc(delay, func() {
						r.svc.with(func() {
							r.svc.serve(q)
							served++
						})
					})
					return
				}
				if !ending {
					looks = append(looks, q)
				}
				var raw []byte
				r.svc.with(func() { raw = r.svc.serve(q) })
				p.answer <- raw
			}}, nil
		}
		r.start(t)
		first := r.svc.await(native.RoleCallVerbClaim, reviewer, 1, time.Millisecond).At
		after(time.Until(first.Add(9500 * time.Millisecond)))
		r.Release(reviewer)
		after(time.Until(first.Add(11500 * time.Millisecond)))
		if second := r.svc.nth(native.RoleCallVerbClaim, reviewer, 2).At.Sub(first); second <= r.config.Times.Heartbeat {
			return
		}
		reached = true
		if len(looks) < 2 {
			t.Fatalf("only %d looks before the end, want no_lease then the first claim's epoch", len(looks))
		}
		pushWithin(t, "the first look goes", looks[0].At.Sub(first), 5050*time.Millisecond, 5050*time.Millisecond)
		pushWithin(t, "the later look goes", looks[1].At.Sub(first), 9500*time.Millisecond, 9500*time.Millisecond)
		if l := r.svc.leaseOf(reviewer); l.epoch == 0 || !l.free {
			t.Fatalf("the later look has not found and released the first claim's epoch: %+v", l)
		}
		pushWithin(t, "the second claim goes", r.svc.nth(native.RoleCallVerbClaim, reviewer, 2).At.Sub(first), 5050*time.Millisecond, 6250*time.Millisecond)
		ending = true
		ctx, cancel := bounded(t, bound)
		defer cancel()
		begun := time.Now()
		r.End(ctx)
		goodbyeGoesLast(t, r, begun, bound)
		if bound == time.Minute {
			settled := 0
			r.svc.with(func() { settled = served })
			if l := r.svc.leaseOf(reviewer); settled != 2 || !l.free {
				t.Errorf("the end is over after %d of two claims, and the lease is %+v, want both and a free one", settled, l)
			}
			after(time.Minute)
			if l := r.svc.leaseOf(reviewer); !l.free {
				t.Errorf("a later claim leaves the ended session's lease held: %+v", l)
			}
			return
		}
		roles := min(10*time.Second, bound-min(5*time.Second, bound/2))
		pushWithin(t, "the unresolved second claim keeps the roles' share", goodbyes(r)[0].At.Sub(begun), roles, bound)
		endingAsksUntil(t, r, begun, begun.Add(roles), min(time.Second, bound/4))
	})
	return reached
}

func endingAsksUntil(t *testing.T, r *rig, begun, until time.Time, pause time.Duration) {
	t.Helper()
	last := begun
	for _, q := range r.svc.sent(native.RoleCallVerbRead, reviewer) {
		if q.At.Before(begun) || q.At.After(until) {
			continue
		}
		pushWithin(t, "the next look of the end goes", q.At.Sub(last), 0, pause+4*lag)
		last = q.At
	}
	pushWithin(t, "the last look goes before the roles' share is over", until.Sub(last), 0, pause+4*lag)
}

func TestCase_E5_TheConnectionBreaksAgainInTheShareOfTheEnd(t *testing.T) {
	t.Parallel()
	const receipt = native.RoleCallVerbReceipt
	lost := treatment{loseRequest: true}
	for _, run := range []struct {
		name                  string
		bound, farewell       time.Duration
		returns, breaks, last time.Duration
		first                 treatment
		isEarly               bool
		releases              []bool
	}{
		{name: "it is back within the roles' new time", bound: 20 * time.Second, farewell: 5 * time.Second,
			returns: 15500 * time.Millisecond, breaks: 15700 * time.Millisecond, last: 16500 * time.Millisecond, first: lost, releases: []bool{false, true}},
		{name: "it is back after that time", bound: 20 * time.Second, farewell: 5 * time.Second,
			returns: 15500 * time.Millisecond, breaks: 15700 * time.Millisecond, last: 18730 * time.Millisecond, first: lost, releases: []bool{false, true}},
		{name: "the receipt still has to wait then", bound: 150 * time.Second, farewell: 50 * time.Second,
			returns: 100500 * time.Millisecond, breaks: 121 * time.Second, last: 126 * time.Second,
			first: treatment{delay: 20 * time.Second, answer: unavailable(receipt, 8*time.Second)}, releases: []bool{false}},
		{name: "the receipt has to wait longer than the end", bound: 150 * time.Second, farewell: 50 * time.Second,
			returns: 100500 * time.Millisecond, breaks: 100700 * time.Millisecond, last: 126 * time.Second,
			first: treatment{answer: unavailable(receipt, 10*time.Minute)}, isEarly: true, releases: []bool{true}},
	} {
		for _, releases := range run.releases {
			t.Run(fmt.Sprintf("%s, released %t", run.name, releases), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.config.Times.Redial, r.config.Times.HeartbeatMost = 10*time.Millisecond, 10*time.Millisecond
					r.config.Times.Repeat, r.config.Times.RepeatMost, r.config.Times.Farewell = time.Minute, time.Minute, run.farewell
					r.host.answers = func(*given) *nativeclient.Answer { return nil }
					r.svc.store(reviewer, "one")
					r.svc.treat = func(q request, n int) *treatment {
						if q.Verb == receipt && n == 1 {
							return &run.first
						}
						return nil
					}
					r.start(t)
					after(20 * time.Second)
					handled := func() { r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled) }
					if run.isEarly {
						handled()
						after(time.Second)
					}
					r.svc.lose(errors.New("nobody answers"))
					if !run.isEarly {
						handled()
					}
					if releases {
						r.Release(reviewer)
					}
					after(time.Second)
					comesBack := func() { r.svc.with(func() { r.svc.refuse = nil }) }
					time.AfterFunc(run.returns, comesBack)
					time.AfterFunc(run.breaks, func() { r.svc.lose(errors.New("it breaks again")) })
					time.AfterFunc(run.last, comesBack)
					ctx, cancel := context.WithTimeout(t.Context(), run.bound)
					defer cancel()
					begun := time.Now()
					r.End(ctx)
					pushWithin(t, "the end takes", time.Since(begun), run.last, run.bound)
					goodbyeGoesLast(t, r, begun, run.bound)
					if n := r.svc.unread(reviewer); n != 0 && !run.isEarly {
						t.Errorf("the next holder gets %d messages that the host has handled", n)
					}
					if l := r.svc.leaseOf(reviewer); l.free != releases {
						t.Errorf("the lease is %+v, want it free %t", l, releases)
					}
				})
			})
		}
	}
}

func TestCase_E3_AGoodbyeThatCannotGoHoldsNoReceipt(t *testing.T) {
	t.Parallel()
	const bound, share = 4 * time.Second, 2 * time.Second
	for _, run := range []struct {
		name       string
		answers    time.Duration
		isOnItsWay bool
	}{
		{"the host answers after it", share + 10*time.Millisecond, false},
		{"the receipt has gone before it and has no answer", share - 200*time.Millisecond, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				r.svc.treat = func(q request, n int) *treatment {
					return &treatment{loseRequest: run.isOnItsWay && q.Verb == native.RoleCallVerbReceipt && n == 1}
				}
				dial, dials := r.config.Dial, 0
				r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
					if dials++; dials > 1 {
						time.Sleep(250 * time.Millisecond)
					}
					return dial(ctx, rights, events)
				}
				r.svc.store(reviewer, "one")
				r.start(t)
				after(13 * time.Second)
				ctx, cancel := context.WithTimeout(t.Context(), bound)
				defer cancel()
				time.AfterFunc(run.answers, func() { r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled) })
				time.AfterFunc(share-time.Millisecond, func() { r.svc.losesUntold(50 * time.Millisecond) })
				begun := time.Now()
				r.End(ctx)
				pushWithin(t, "the end takes", time.Since(begun), share, bound)
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are unread after the end, and the host has handled the one that there was", n)
				}
				if n := len(goodbyes(r)); n == 0 {
					t.Error("no goodbye goes out")
				}
			})
		})
	}
}

func (s *service) losesUntold(told time.Duration) {
	var c *connection
	s.with(func() { c, s.conn = s.conn, nil })
	c.Close()
	time.AfterFunc(told, func() { c.events.Lost(errors.New("the server closed the connection")) })
}

func dialsAgainWithin(dial nativeclient.Dial, d time.Duration) nativeclient.Dial {
	dials := 0
	return func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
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

func TestASessionOfAPresenceAloneEndsAtOnce(t *testing.T) {
	t.Parallel()
	const answered = 2 * lag
	type ending struct {
		goodbyes []time.Duration
		lasts    time.Duration
	}
	for _, run := range []struct {
		name                string
		wait, breaks, dials time.Duration
		bound, noBound      ending
	}{
		{
			name: "its connection stands", wait: 13 * time.Second, breaks: time.Hour,
			bound:   ending{[]time.Duration{0}, answered},
			noBound: ending{[]time.Duration{0}, answered},
		},
		{
			name: "a heartbeat is on its way", wait: 90*time.Second + 20*time.Millisecond, breaks: time.Hour,
			bound:   ending{[]time.Duration{0, answered}, 2 * answered},
			noBound: ending{[]time.Duration{0, answered}, 2 * answered},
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
					r.config.Dial = dialsAgainWithin(r.config.Dial, run.dials)
					r.start(t)
					after(run.wait)
					ctx, cancel := context.Background(), context.CancelFunc(func() {})
					if bound != 0 {
						ctx, cancel = context.WithTimeout(ctx, bound)
					}
					defer cancel()
					begun, before := time.Now(), len(r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}))
					switch {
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
				r.config.Dial = dialsAgainWithin(r.config.Dial, time.Hour)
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

func TestCase_E3_ARepeatedReleaseWaitsForTheReceiptAlsoWhereTheHostWantsTheRoleAgain(t *testing.T) {
	t.Parallel()
	const never = time.Duration(-1)
	for _, wants := range []bool{true, false} {
		for _, handsBack := range []bool{false, true} {
			for _, late := range []time.Duration{time.Second, 4 * time.Second, never} {
				t.Run(fmt.Sprintf("the host wants it again %t, it was handed back %t, the receipt is answered after %v", wants, handsBack, map[bool]any{true: "never", false: late}[late == never]), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) {
						r, isBack, next := newRig(t, reviewer), false, 0
						r.svc.store(reviewer, "m1")
						r.svc.treat = func(q request, _ int) *treatment {
							if q.Verb == native.RoleCallVerbClaim && isBack && next == 0 {
								next = 1 + len(r.svc.mail[reviewer])
							}
							switch {
							case q.Verb != native.RoleCallVerbReceipt && q.Verb != native.RoleCallVerbRelease:
							case !isBack, q.Verb == native.RoleCallVerbReceipt && late == never:
								return &treatment{loseRequest: true}
							case q.Verb == native.RoleCallVerbReceipt:
								return &treatment{delay: late}
							}
							return nil
						}
						r.start(t)
						after(time.Second)
						if handsBack {
							r.HandBack(reviewer)
						} else {
							r.Release(reviewer)
						}
						after(12 * time.Second)
						if n := len(r.svc.sent(native.RoleCallVerbRelease, reviewer)); n == 0 {
							t.Fatal("no release has gone out, so the case is not reached")
						}
						if wants {
							tenureClaim(t, r, reviewer, false)
							after(time.Second)
						}
						receipts, releases, claims := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)), len(r.svc.sent(native.RoleCallVerbRelease, reviewer)), len(r.svc.sent(native.RoleCallVerbClaim, reviewer))
						r.svc.with(func() { isBack = true })
						r.svc.lose(nil)
						after(20 * time.Second)
						receipt, release := r.svc.nth(native.RoleCallVerbReceipt, reviewer, receipts+1), r.svc.nth(native.RoleCallVerbRelease, reviewer, releases+1)
						want := late + 2*lag
						if late == never {
							want = 5 * time.Second
						}
						if waited := release.At.Sub(receipt.At); waited < want || waited > want+time.Second/2 {
							t.Errorf("the release goes %v after the receipt, want %v", waited, want)
						}
						if got := r.svc.unread(reviewer); got != 0 && late != never {
							t.Errorf("%d messages are unread, and the next holder gets them again", got)
						}
						if wants && late != never && next != 1 {
							t.Errorf("the role is free with %d messages that the host has handled", next-1)
						}
						if wants {
							if claim := r.svc.nth(native.RoleCallVerbClaim, reviewer, claims+1); claim.At.Before(release.At.Add(2 * lag)) {
								t.Errorf("the claim goes %v after the release, before its answer", claim.At.Sub(release.At))
							}
							if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
								t.Errorf("the host wants the role, and the lease is %+v", l)
							}
						}
					})
				})
			}
		}
	}
}

func owesAReceipt(t *testing.T, r *rig, behind func(q request) *treatment) {
	t.Helper()
	isBack := false
	r.svc.store(reviewer, "m1")
	r.svc.treat = func(q request, _ int) *treatment {
		switch {
		case q.Verb != native.RoleCallVerbReceipt && q.Verb != native.RoleCallVerbRelease:
		case !isBack:
			return &treatment{loseRequest: true}
		case q.Verb == native.RoleCallVerbReceipt:
			return behind(q)
		}
		return nil
	}
	r.start(t)
	after(time.Second)
	r.Release(reviewer)
	after(12 * time.Second)
	if n := len(r.svc.sent(native.RoleCallVerbRelease, reviewer)); n == 0 {
		t.Fatal("no release has gone out, so the case is not reached")
	}
	tenureClaim(t, r, reviewer, false)
	after(time.Second)
	r.svc.with(func() { isBack, r.svc.requests = true, nil })
	r.svc.lose(nil)
}

func TestCase_E3_ARepeatedReleaseWaitsOnceHoweverTheReceiptFails(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string][]byte{"it cannot be read": []byte("{"), "it is told to wait ten minutes": unavailable(native.RoleCallVerbReceipt, 10*time.Minute)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				owesAReceipt(t, r, func(request) *treatment { return &treatment{answer: answer} })
				after(20 * time.Second)
				receipt, release, claim := r.svc.nth(native.RoleCallVerbReceipt, reviewer, 1), r.svc.nth(native.RoleCallVerbRelease, reviewer, 1), r.svc.nth(native.RoleCallVerbClaim, reviewer, 1)
				if waited := release.At.Sub(receipt.At); waited != 5*time.Second {
					t.Errorf("the release goes %v after the receipt, want 5s", waited)
				}
				if waited := claim.At.Sub(release.At); waited < 2*lag || waited > time.Second {
					t.Errorf("the claim goes %v after the release, want it with the answer", waited)
				}
			})
		})
	}
}

func TestCase_E3_TheProgramEndsWhileARepeatedReleaseWaits(t *testing.T) {
	t.Parallel()
	for _, wants := range []bool{true, false} {
		for _, bound := range []time.Duration{2 * time.Second, 10 * time.Second} {
			t.Run(fmt.Sprintf("within %v, and the host still wants the role %t", bound, wants), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					owesAReceipt(t, r, func(request) *treatment { return &treatment{loseRequest: true} })
					after(time.Second)
					if !wants {
						r.Release(reviewer)
					}
					ctx, cancel := context.WithTimeout(context.Background(), bound)
					defer cancel()
					begun := time.Now()
					r.End(ctx)
					if took := time.Since(begun); took > bound {
						t.Errorf("the end takes %v, and it has %v", took, bound)
					}
					if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); n == 0 {
						t.Error("no receipt goes before the end")
					}
					if l := r.svc.leaseOf(reviewer); l.free == wants {
						t.Errorf("the lease is %+v: a role that the host still wants is not released, and another one is", l)
					}
				})
			})
		}
	}
}

func TestCase_E3_TheHostTakesItsNewWishBackWhileTheReleaseWaits(t *testing.T) {
	t.Parallel()
	for _, isAnswered := range []bool{true, false} {
		t.Run(fmt.Sprintf("the receipt is answered %t", isAnswered), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				owesAReceipt(t, r, func(request) *treatment { return &treatment{delay: 4 * time.Second, loseRequest: !isAnswered} })
				after(time.Second)
				r.Release(reviewer)
				word := time.Now()
				after(30 * time.Second)
				receipt, release := r.svc.nth(native.RoleCallVerbReceipt, reviewer, 1), r.svc.nth(native.RoleCallVerbRelease, reviewer, 1)
				want := receipt.At.Add(4*time.Second + 2*lag)
				if !isAnswered {
					want = word.Add(10 * time.Second)
				}
				if !release.At.Equal(want) {
					t.Errorf("the release goes %v after the receipt and %v after the word, want %v after the receipt", release.At.Sub(receipt.At), release.At.Sub(word), want.Sub(receipt.At))
				}
				tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 0)
				if l := r.svc.leaseOf(reviewer); !l.free {
					t.Errorf("the lease is %+v, want it given up", l)
				}
			})
		})
	}
}

func playOwedReceipt(t testing.TB, order []string, apart time.Duration) (wrong string) {
	const isLeft = "the role is free, and a message that the host has handled is still in its mailbox"
	r, hasBroken := newRig(t, reviewer), false
	r.svc.store(reviewer, "m1")
	r.svc.treat = func(q request, _ int) *treatment {
		if l := r.svc.leases[reviewer]; l != nil && (l.free || l.handedBack) && len(r.svc.mail[reviewer]) != 0 {
			wrong = isLeft
		}
		switch {
		case q.Verb != native.RoleCallVerbReceipt && q.Verb != native.RoleCallVerbRelease:
		case !hasBroken:
			return &treatment{loseRequest: true}
		case q.Verb == native.RoleCallVerbReceipt:
			return &treatment{delay: 2 * time.Second}
		}
		return nil
	}
	r.start(t)
	after(20 * time.Second)
	wants := true
	for _, event := range order {
		switch event {
		case orderBreak:
			r.svc.with(func() { hasBroken = true })
			r.svc.lose(nil)
		case wordClaim, wordForce:
			wants = true
			_ = r.Claim(reviewer, event == wordForce)
		case wordRelease:
			wants = false
			r.Release(reviewer)
		case wordBack:
			wants = false
			r.HandBack(reviewer)
		}
		after(apart)
	}
	after(time.Minute)
	switch l := r.svc.leaseOf(reviewer); {
	case wrong != "":
	case hasBroken && r.svc.unread(reviewer) != 0:
		wrong = isLeft
	case hasBroken && wants != (tenureMine(l) && !l.handedBack):
		wrong = fmt.Sprintf("the host wants the role %t, and the lease is %+v", wants, l)
	}
	return wrong
}

func TestEveryOrderOfWordsAndBreaksSendsTheReceiptFirst(t *testing.T) {
	t.Parallel()
	events, most := []string{wordClaim, wordForce, wordRelease, wordBack, orderBreak}, 3
	if *everyCall {
		most = 5
	}
	search := nativeclient.NewSearch(t, "orders of up to %d words and breaks behind a receipt without an answer, one second and eleven apart", most)
	for _, apart := range []time.Duration{time.Second, 11 * time.Second} {
		for _, one := range events {
			for _, two := range events {
				t.Run(fmt.Sprintf("%v apart: %s; %s", apart, one, two), func(t *testing.T) {
					t.Parallel()
					ends := search.Part()
					var grow func(order []string)
					grow = func(order []string) {
						synctest.Test(t, func(t *testing.T) {
							what := fmt.Sprintf("%v apart: %s", apart, strings.Join(order, "; "))
							if wrong := playOwedReceipt(search.Listens(t, what), order, apart); wrong != "" {
								search.Complains(t, 1, wrong, what)
							}
						})
						search.Plays.Add(1)
						if len(order) < most {
							for _, event := range events {
								grow(append(slices.Clone(order), event))
							}
						}
					}
					grow([]string{one, two})
					ends()
				})
			}
		}
	}
}
