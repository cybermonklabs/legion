package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

type mailEnd struct {
	r       *mailRig
	forGood bool
	began   time.Time
	over    chan time.Time
}

func (r *mailRig) ends(ctx context.Context, forGood bool) *mailEnd {
	e := &mailEnd{r: r, forGood: forGood, began: time.Now(), over: make(chan time.Time, 1)}
	r.mu.Lock()
	s := r.Session
	r.mu.Unlock()
	go func() {
		if forGood {
			s.End(ctx)
		} else {
			s.Stop(ctx)
		}
		e.over <- time.Now()
	}()
	return e
}

func (e *mailEnd) lasts() time.Duration {
	e.r.t.Helper()
	select {
	case at := <-e.over:
		return at.Sub(e.began)
	default:
		e.r.t.Fatalf("the end does not end: %s", e.r.logs)
		return 0
	}
}

func (e *mailEnd) judge(verbs ...string) {
	e.r.t.Helper()
	var after []string
	byes, first := 0, 0
	for _, q := range e.r.svc.state().requests {
		if !q.At.After(e.began) && q.beat.End == "" && q.list.End == "" {
			continue
		}
		switch {
		case q.beat.End != "":
			byes++
			after = append(after, "goodbye")
		case q.list.End != "":
			after = append(after, "end of "+q.list.End)
		default:
			after = append(after, q.Verb)
			if byes == 0 {
				first = len(after)
			}
		}
	}
	slices.Sort(after[first:])
	if !slices.Equal(slices.Compact(slices.Clone(after)), verbs) {
		e.r.t.Errorf("after the host's word %q goes, want %q", after, verbs)
	}
	e.r.svc.with(func() {
		if byes == 0 || len(e.r.svc.presence) != 0 {
			e.r.t.Errorf("%d goodbyes went, and the presences %v are left", byes, e.r.svc.presence)
		}
		if gone := e.r.svc.list == nil; gone != e.forGood {
			e.r.t.Errorf("the list is gone %t, want %t", gone, e.forGood)
		}
	})
}

func eachEnd(t *testing.T, play func(t *testing.T, r *mailRig, forGood bool, last []string)) {
	t.Helper()
	playsMail(t, "the program stops", func(t *testing.T, r *mailRig) { play(t, r, false, []string{"goodbye"}) })
	playsMail(t, "the session ends for good", func(t *testing.T, r *mailRig) { play(t, r, true, []string{"end of sign-in-102", "goodbye"}) })
}

func TestSessionMail_EN1_AnEndWaitsForTheHostAndItsReceipts(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Text == "one" {
				return &nativeclient.Handled
			}
			return nil
		})
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbReceipt && n == 1}
		})
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Second)
		e := r.ends(context.Background(), forGood)
		after(time.Second)
		r.svc.stores("late")
		r.wishes(topicTwo, false)
		after(time.Second)
		r.host.nth(3).answer(nativeclient.Handled)
		r.host.nth(2).answer(nativeclient.Handled)
		after(time.Minute)
		if d := e.lasts(); d < 2*time.Second || d > 8*time.Second {
			t.Errorf("the end lasts %s, want it soon after the answers and the receipt that goes again", d)
		}
		r.host.got("one", "two", "three")
		if forGood {
			e.judge(append([]string{"receipt"}, last...)...)
		} else {
			e.judge("list", "receipt", "goodbye")
		}
		r.svc.placeIs(3)
	})
}

func TestSessionMail_EN1_AnAnswerToAnyTryCounts(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		slow := func(q mailRequest, _ int) *mailTreatment {
			if q.beat.End != "" || q.list.End != "" {
				return &mailTreatment{delay: 1200 * time.Millisecond}
			}
			return nil
		}
		r.signedIn(topicOne)
		r.svc.treats(slow)
		e := r.ends(context.Background(), forGood)
		after(time.Minute)
		if d := e.lasts(); d > 1500*time.Millisecond {
			t.Errorf("the end lasts %s, want it over with the answer to the first try", d)
		}
	})
}

func TestSessionMail_EN2_TheHostGivesOneSecond(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		r.svc.stores("two")
		after(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		e := r.ends(ctx, forGood)
		after(100 * time.Millisecond)
		r.host.nth(2).answer(nativeclient.Handled)
		after(time.Minute)
		if d := e.lasts(); d < 500*time.Millisecond || d > time.Second {
			t.Errorf("the end lasts %s, want the host's second at most and half of it for the open call", d)
		}
		e.judge(append([]string{"receipt"}, last...)...)
		r.svc.placeIs(0)
		if h := r.svc.state().handled; h == nil || h.MessageID != messageID(2) {
			t.Errorf("the service knows %+v as the last handled message, want the second", h)
		}
	})
}

func TestSessionMail_EN4_OnePageComesBeforeTheReceipt(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbReceipt}
		})
		r.svc.stores("one")
		after(12 * time.Second)
		r.svc.treats(nil)
		r.svc.with(func() { r.svc.liveDead = true })
		r.breaks()
		for r.svc.state().conn.number == 1 {
			time.Sleep(time.Millisecond)
		}
		r.svc.stores("two")
		e := r.ends(context.Background(), forGood)
		after(time.Minute)
		if d := e.lasts(); d > 2*time.Second {
			t.Errorf("the end lasts %s, want one page and one receipt", d)
		}
		var verbs []string
		for _, q := range r.svc.state().requests {
			if q.Conn == 2 && q.Verb != native.HeartbeatVerb {
				verbs = append(verbs, q.Verb)
			}
		}
		want := []string{"mail", "receipt"}
		if forGood {
			want = append(want, "list")
		}
		if !slices.Equal(verbs, want) {
			t.Errorf("on the new connection %q goes, want %q", verbs, want)
		}
		r.host.got("one")
		r.svc.placeIs(1)
	})
}

func TestSessionMail_EN4_TheEndReadsOnToWhatStillWaits(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		answers []nativeclient.Answer
		change  func(s *readService)
		refused bool
		place   uint64
		reads   int
		open    bool
	}{
		"to a refused message":           {answers: []nativeclient.Answer{nativeclient.Handled, nativeclient.Never}, refused: true, place: 2, reads: 2},
		"to a handled message":           {answers: []nativeclient.Answer{nativeclient.Handled, nativeclient.Handled}, place: 2, reads: 2},
		"past a message for later":       {answers: []nativeclient.Answer{nativeclient.Handled, nativeclient.NotNow, nativeclient.Never}, refused: true, place: 1, reads: 3},
		"beside a call that stays open":  {answers: []nativeclient.Answer{nativeclient.Handled, nativeclient.Never}, open: true, refused: true, reads: 2},
		"not after one that is not here": {answers: []nativeclient.Answer{nativeclient.Handled, nativeclient.Never}, change: func(s *readService) { s.parcels[1].hidden = true }, place: 1, reads: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
				r.svc.pageMost = 1
				r.host.answersWith(nil)
				r.signedIn(topicOne)
				r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
					return &mailTreatment{loseRequest: q.Verb != native.HeartbeatVerb}
				})
				for i := range run.answers {
					r.svc.stores(fmt.Sprint("m", i+1))
				}
				after(time.Second)
				given := len(r.host.texts())
				for i, answer := range run.answers {
					if i > 0 || !run.open {
						r.host.nth(i + 1).answer(answer)
					}
				}
				after(time.Second)
				r.svc.with(func() {
					if run.change != nil {
						run.change(r.svc)
					}
					r.svc.liveDead = true
				})
				for i := range 6 {
					r.svc.stores(fmt.Sprint("later ", i))
				}
				r.svc.treats(nil)
				r.breaks()
				for r.svc.state().conn.number == 1 {
					time.Sleep(time.Millisecond)
				}
				e := r.ends(context.Background(), forGood)
				after(time.Minute)
				if d := e.lasts(); d > 8*time.Second && !run.open {
					t.Errorf("the end lasts %s, want a few pages and their calls", d)
				}
				reads := 0
				for _, q := range r.svc.sent(native.SessionCallVerbMail) {
					if q.Conn == 2 {
						reads++
					}
				}
				if reads != run.reads {
					t.Errorf("%d reads go on the new connection, want %d", reads, run.reads)
				}
				if last := r.svc.state().parcels[len(run.answers)-1]; last.refused != run.refused {
					t.Errorf("message %d is refused %t, want %t", len(run.answers), last.refused, run.refused)
				}
				if n := len(r.host.texts()); n != given {
					t.Errorf("the host has %d messages, want the %d from before the end", n, given)
				}
				r.svc.placeIs(run.place)
			})
		})
	}
}

func TestSessionMail_EN5_TheHostEndsItFromInsideACall(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.hasList(topicOne)
		for i := range 6 {
			r.svc.stores(fmt.Sprint("m", i+1))
		}
		var e *mailEnd
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			e = r.ends(context.Background(), forGood)
			time.Sleep(time.Millisecond)
			return &nativeclient.Handled
		})
		r.start()
		after(time.Minute)
		if e == nil {
			t.Fatal("the host has got no message")
		}
		if d := e.lasts(); d > 2*time.Second {
			t.Errorf("the end lasts %s, want it over with the receipt", d)
		}
		r.host.got("m1")
		e.judge(append([]string{"receipt"}, last...)...)
		r.svc.placeIs(1)
	})
}

func TestSessionMail_FO18_TheEndWaitsForTheSignInThatIsOut(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		how   mailTreatment
		ended string
		lasts time.Duration
	}{
		"its answer comes": {mailTreatment{delay: 3 * time.Second}, "end of sign-in-102", 4 * time.Second},
		"it has none":      {mailTreatment{loseRequest: true}, "", 11 * time.Second},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.hasList(topicOne)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb == native.SessionCallVerbList && q.list.End == "" {
					return &run.how
				}
				return nil
			})
			r.start()
			after(time.Second)
			lists := len(r.svc.sent(native.SessionCallVerbList))
			e := r.ends(context.Background(), true)
			after(time.Minute)
			if d := e.lasts(); d < run.lasts-2*time.Second || d > run.lasts {
				t.Errorf("the end lasts %s, want about %s", d, run.lasts)
			}
			got := ""
			for _, q := range r.svc.sent(native.SessionCallVerbList)[lists:] {
				got += "end of " + q.list.End
			}
			if got != run.ended {
				t.Errorf("after the host's word the list calls are %q, want %q", got, run.ended)
			}
			if left := r.svc.state().presence; len(left) != 0 {
				t.Errorf("the presences %v are left", left)
			}
		})
	}
}

func TestSessionMail_ALostEndGoesAgain(t *testing.T) {
	t.Parallel()
	for name, isLost := range map[string]func(q mailRequest) bool{
		"both ends":            func(q mailRequest) bool { return q.beat.End != "" || q.list.End != "" },
		"the list's end alone": func(q mailRequest) bool { return q.list.End != "" },
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			lost := map[string]bool{}
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				first := !lost[q.Verb]
				lost[q.Verb] = true
				return &mailTreatment{loseRequest: first && isLost(q)}
			})
			e := r.ends(context.Background(), true)
			after(time.Minute)
			if d := e.lasts(); d > 3*time.Second {
				t.Errorf("the end lasts %s, want a second try soon", d)
			}
			if left := r.svc.state(); left.list != nil || len(left.presence) != 0 {
				t.Errorf("the list %+v and the presences %v are left", left.list, left.presence)
			}
		})
	}
}

func TestSessionMail_TheEndsHaveAllTheTimeOfTheHost(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.config.Times.Redial, r.config.Times.HeartbeatMost = 200*time.Millisecond, 200*time.Millisecond
		r.signedIn(topicOne)
		after(17 * time.Second)
		r.svc.roles.lose(errors.New("the network is away"))
		after(500 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		e := r.ends(ctx, forGood)
		after(2700 * time.Millisecond)
		r.svc.roles.lose(nil)
		after(time.Minute)
		if d := e.lasts(); d > 5*time.Second {
			t.Errorf("the end lasts %s, want no more than the host's five seconds", d)
		}
		if n := len(r.svc.state().presence); n != 0 || (r.svc.state().list == nil) != forGood {
			t.Errorf("%d presences are left and the list is %+v, want both ended where the session is over: %s", n, r.svc.state().list, r.logs)
		}
	})
}

func TestSessionMail_CloseIsACrash(t *testing.T) {
	t.Parallel()
	playsMail(t, "with an open item", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		calls := len(r.svc.state().requests)
		r.Session.Close()
		after(time.Minute)
		if is := r.svc.state(); len(is.requests) != calls || is.list == nil || len(is.presence) != 1 {
			t.Errorf("%d calls went after a crash, the list is %+v and the presences are %v", len(is.requests)-calls, is.list, is.presence)
		}
		r.host.answersWith(handlesMail)
		r.start()
		after(time.Second)
		r.host.got("one", "one")
		r.svc.placeIs(1)
	})
}

func TestSessionMail_FO18_EachEndGoesAgainUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]mailTreatment{
		"an answer is lost":             {loseAnswer: true},
		"try again after half a minute": {answer: tryAgain(30 * time.Second)},
	} {
		for _, bound := range []time.Duration{time.Minute, 3 * time.Second, time.Second} {
			playsMail(t, fmt.Sprint(name, ", within ", bound), func(t *testing.T, r *mailRig) {
				r.signedIn(topicOne)
				tries := map[string][]time.Time{}
				r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
					if q.beat.End == "" && q.list.End == "" {
						return nil
					}
					tries[q.Verb] = append(tries[q.Verb], q.At)
					if len(tries[q.Verb]) == 1 {
						return &fault
					}
					return nil
				})
				ctx, cancel := context.WithTimeout(context.Background(), bound)
				defer cancel()
				e := r.ends(ctx, true)
				after(2 * time.Minute)
				if d := e.lasts(); d > min(bound, 1500*time.Millisecond) {
					t.Errorf("the end lasts %s, want it over soon after the second tries", d)
				}
				for _, verb := range []string{native.HeartbeatVerb, native.SessionCallVerbList} {
					if len(tries[verb]) != 2 {
						t.Fatalf("the end by %s went at %v, want two tries", verb, tries[verb])
					}
					most := min(time.Second, max(250*time.Millisecond, bound/4))
					if d := tries[verb][1].Sub(tries[verb][0]); d < 250*time.Millisecond || d > most {
						t.Errorf("the end by %s goes again after %s, want 250 milliseconds to %s", verb, d, most)
					}
				}
				if left := r.svc.state(); left.list != nil || len(left.presence) != 0 {
					t.Errorf("the list %+v and the presences %v are left", left.list, left.presence)
				}
			})
		}
	}
}

func TestSessionMail_EN5_WhatComesDuringTheEndLeadsToNoRead(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		e := r.ends(context.Background(), forGood)
		after(100 * time.Millisecond)
		r.svc.with(func() { r.svc.liveDead = true })
		r.svc.stores("two")
		r.svc.with(func() { r.svc.liveDead = false })
		r.svc.stores("three")
		after(time.Second)
		r.host.nth(1).answer(nativeclient.Handled)
		after(time.Minute)
		if n := len(r.svc.sent(native.SessionCallVerbMail)); n != reads {
			t.Errorf("%d reads went out after the host's word, want none", n-reads)
		}
		r.host.got("one")
		e.judge(append([]string{"receipt"}, last...)...)
		r.svc.placeIs(1)
	})
}

func TestSessionMail_AnEndAfterAStopNeedsAnotherStart(t *testing.T) {
	t.Parallel()
	playsMail(t, "the list stays until then", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.Stop(context.Background())
		calls := len(r.svc.state().requests)
		if err := r.End(context.Background()); !errors.Is(err, nativeclient.ErrNoEnd) {
			t.Errorf("the end after the stop says %v, want that it is not taken", err)
		}
		after(time.Minute)
		if is := r.svc.state(); len(is.requests) != calls || is.list == nil {
			t.Fatalf("%d calls went after the stop, and the list is %+v, want none and the list as it was", len(is.requests)-calls, is.list)
		}
		r.start()
		after(time.Second)
		if err := r.End(context.Background()); err != nil {
			t.Errorf("the end of the next program says %v, want that it is taken", err)
		}
		if is := r.svc.state(); is.list != nil || len(is.presence) != 0 {
			t.Errorf("the list %+v and the presences %v are left", is.list, is.presence)
		}
	})
	playsMail(t, "the stop still runs", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		stop := r.ends(context.Background(), false)
		after(time.Second)
		if len(stop.over) != 0 {
			t.Fatal("the stop is over before the end comes, want the two side by side")
		}
		ended := make(chan error, 1)
		go func() { ended <- r.End(context.Background()) }()
		after(time.Second)
		r.host.nth(1).answer(nativeclient.Handled)
		after(time.Second)
		stop.lasts()
		if err := <-ended; !errors.Is(err, nativeclient.ErrNoEnd) || r.svc.state().list == nil {
			t.Errorf("the end beside the stop says %v, and the list is %+v, want that it is not taken and the list as it was", err, r.svc.state().list)
		}
	})
	playsMail(t, "the session is closed", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.Close()
		if err := r.End(context.Background()); !errors.Is(err, nativeclient.ErrNoEnd) {
			t.Errorf("the end after the close says %v, want that it is not taken", err)
		}
	})
}

func (r *mailRig) endsWithoutAConnection(bound time.Duration, forGood bool) *mailEnd {
	r.t.Helper()
	r.config.Times.Redial, r.config.Times.HeartbeatMost = 50*time.Millisecond, 50*time.Millisecond
	r.signedIn(topicOne)
	after(13 * time.Second)
	r.svc.roles.lose(errors.New("the network is away"))
	after(200 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	r.t.Cleanup(cancel)
	return r.ends(ctx, forGood)
}

func (r *mailRig) connectsAgain() {
	r.svc.roles.with(func() { r.svc.roles.refuse = nil })
	after(50 * time.Millisecond)
}

func (e *mailEnd) noPresenceGoes(from time.Duration) {
	e.r.t.Helper()
	for _, q := range e.r.svc.sent(native.HeartbeatVerb) {
		if q.At.After(e.began.Add(from)) && q.beat.Presence != nil {
			e.r.t.Errorf("a heartbeat with a presence goes on connection %d, %s after the host's word, want the ends alone", q.Conn, q.At.Sub(e.began))
		}
	}
}

func TestSessionMail_TheEndsGoWithTheConnectionThatComes(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		e := r.endsWithoutAConnection(time.Second, forGood)
		after(580 * time.Millisecond)
		r.connectsAgain()
		after(time.Minute)
		if d := e.lasts(); d > time.Second {
			t.Errorf("the end lasts %s, want no more than the host's second", d)
		}
		came, ends := r.svc.state().conn.at, 0
		for _, q := range r.svc.state().requests {
			if q.beat.End == "" && q.list.End == "" {
				continue
			}
			if ends++; !q.At.Equal(came) {
				t.Errorf("an end goes with %s %s after the connection has come, want it at once", q.Verb, q.At.Sub(came))
			}
		}
		if ends != len(last) {
			t.Errorf("%d ends went out, want %q once", ends, last)
		}
		e.judge(last...)
	})
}

func TestSessionMail_NoHeartbeatGoesOnceTheEndsAreDue(t *testing.T) {
	t.Parallel()
	for name, bound := range map[string]time.Duration{"alone": 20 * time.Second, "beside a role whose host has a message": 4 * time.Second} {
		var roles []nativeclient.Role
		if bound == 4*time.Second {
			roles = append(roles, reviewer)
		}
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			if len(roles) > 0 {
				r.host.host.answers = nil
				r.svc.roles.store(reviewer, "for the role")
			}
			e := r.endsWithoutAConnection(bound, true)
			if len(roles) > 0 {
				after(2 * time.Second)
			}
			after(630 * time.Millisecond)
			r.connectsAgain()
			after(20 * time.Millisecond)
			r.SetRights(rights("other"))
			after(time.Minute)
			if n := r.svc.state().conn.number; n != 3 {
				t.Fatalf("%d connections have stood, want one after the end's begin and one more with new rights", n)
			}
			e.lasts()
			due, goes := time.Duration(0), []string{"end of sign-in-102", "goodbye"}
			if len(roles) > 0 {
				goodbyes, lists := e.ends()
				due, goes = min(goodbyes[0], lists[0]), append([]string{native.HeartbeatVerb}, goes...)
				if goodbyes[0] != lists[0] {
					t.Errorf("the goodbye goes after %s and the end of the list after %s, want both at one time, behind the role", goodbyes[0], lists[0])
				}
			}
			e.noPresenceGoes(due)
			e.judge(goes...)
		}, roles...)
	}
}

func TestSessionMail_ARolesReceiptGoesBeforeTheGoodbye(t *testing.T) {
	t.Parallel()
	playsMail(t, "on a connection that comes in the share of the ends", func(t *testing.T, r *mailRig) {
		r.host.host.answers = nil
		r.svc.roles.store(reviewer, "for the role")
		e := r.endsWithoutAConnection(4*time.Second, false)
		r.host.host.answer(r.host.host.nth(reviewer, 1), nativeclient.Handled)
		after(2630 * time.Millisecond)
		r.connectsAgain()
		after(time.Minute)
		e.lasts()
		if n := r.svc.roles.unread(reviewer); n != 0 {
			t.Errorf("%d messages of the role are left, and the host has handled the one that there was", n)
		}
		if len(r.svc.state().presence) != 0 {
			t.Errorf("the presences %v are left", r.svc.state().presence)
		}
	}, reviewer)
}

func (e *mailEnd) ends() (goodbyes, lists []time.Duration) {
	for _, q := range e.r.svc.state().requests {
		switch {
		case q.beat.End != "":
			goodbyes = append(goodbyes, q.At.Sub(e.began))
		case q.list.End != "":
			lists = append(lists, q.At.Sub(e.began))
		}
	}
	return goodbyes, lists
}

func TestSessionMail_BothEndsGoAgainAtOneTimeOnTheNextConnection(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		bound, breaks, connects, again time.Duration
	}{
		{20 * time.Second, 100 * time.Millisecond, 300 * time.Millisecond, time.Second},
		{20 * time.Second, 100 * time.Millisecond, 1500 * time.Millisecond, 1500 * time.Millisecond},
		{time.Second, 50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond},
		{time.Second, 50 * time.Millisecond, 600 * time.Millisecond, 600 * time.Millisecond},
	} {
		playsMail(t, fmt.Sprintf("within %s, connected after %s", run.bound, run.connects), func(t *testing.T, r *mailRig) {
			r.config.Times.Redial, r.config.Times.HeartbeatMost = 50*time.Millisecond, 50*time.Millisecond
			r.signedIn(topicOne)
			after(13 * time.Second)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				return &mailTreatment{loseRequest: q.beat.End != "" || q.list.End != ""}
			})
			ctx, cancel := context.WithTimeout(context.Background(), run.bound)
			defer cancel()
			e := r.ends(ctx, true)
			after(run.breaks)
			r.svc.roles.lose(errors.New("the network is away"))
			r.svc.treats(nil)
			after(run.connects - run.breaks - 10*time.Millisecond)
			r.connectsAgain()
			after(time.Minute)
			if came := r.svc.state().conn.at.Sub(e.began); came != run.connects {
				t.Fatalf("the next connection has come after %s, want %s", came, run.connects)
			}
			e.lasts()
			goodbyes, lists := e.ends()
			if want := []time.Duration{0, run.again}; !slices.Equal(goodbyes, want) || !slices.Equal(lists, want) {
				t.Errorf("the goodbye goes after %v and the end of the list after %v, want both after %v", goodbyes, lists, want)
			}
			e.judge("end of sign-in-102", "goodbye")
		})
	}
}

func TestSessionMail_TheGoodbyeBesideAnOpenHeartbeatGoesOnceMoreAtItsAnswer(t *testing.T) {
	t.Parallel()
	for _, bound := range []time.Duration{time.Second, time.Minute} {
		eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
			r.signedIn(topicOne)
			after(88*time.Second + 20*time.Millisecond)
			if n := len(r.svc.sent(native.HeartbeatVerb)); n != 2 {
				t.Fatalf("%d heartbeats have gone, want the second one on its way", n)
			}
			ctx, cancel := context.WithTimeout(context.Background(), bound)
			defer cancel()
			e := r.ends(ctx, forGood)
			after(2 * time.Minute)
			const again = 250 * time.Millisecond
			if d := e.lasts(); d != again+2*lag {
				t.Errorf("the end lasts %s, want it over with the second goodbye, after %s", d, again+2*lag)
			}
			if goodbyes, _ := e.ends(); !slices.Equal(goodbyes, []time.Duration{0, again}) {
				t.Errorf("the goodbye goes after %v, want it once more, 250 milliseconds after the first one", goodbyes)
			}
			e.judge(last...)
		})
	}
}

func TestSessionMail_EN1_BothEndsGoAfterTheRolesAndTheOwnMail(t *testing.T) {
	t.Parallel()
	const never = time.Hour
	for _, run := range []struct {
		name             string
		role, own, bound time.Duration
		both             time.Duration
	}{
		{"a role alone is open", 3 * time.Second, 0, time.Minute, 3*time.Second + 2*lag},
		{"a role is open longer", 3 * time.Second, time.Second, time.Minute, 3*time.Second + 2*lag},
		{"the own mail is open longer", time.Second, 3 * time.Second, time.Minute, 3*time.Second + 2*lag},
		{"a role is open at the bound", never, 0, 4 * time.Second, 2 * time.Second},
		{"a role is open at the bound, and the own mail is through", never, time.Second, 4 * time.Second, 2 * time.Second},
		{"the own mail is open at the bound", time.Second, never, 4 * time.Second, 2 * time.Second},
	} {
		playsMail(t, run.name, func(t *testing.T, r *mailRig) {
			r.host.host.answers = nil
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return nil })
			r.svc.roles.store(reviewer, "for the role")
			r.signedIn(topicOne)
			if run.own != 0 {
				r.svc.stores("one")
			}
			after(time.Second)
			ctx, cancel := context.WithTimeout(context.Background(), run.bound)
			defer cancel()
			if run.role != never {
				time.AfterFunc(run.role, func() { r.host.host.answer(r.host.host.nth(reviewer, 1), nativeclient.Handled) })
			}
			if run.own != 0 && run.own != never {
				time.AfterFunc(run.own, func() { r.host.nth(1).answer(nativeclient.Handled) })
			}
			e := r.ends(ctx, true)
			after(time.Minute)
			e.lasts()
			goodbyes, lists := e.ends()
			if want := []time.Duration{run.both}; !slices.Equal(goodbyes, want) || !slices.Equal(lists, want) {
				t.Errorf("the goodbye goes after %v and the end of the list after %v, want both after %v", goodbyes, lists, want)
			}
			for _, q := range r.svc.sent(native.HeartbeatVerb) {
				if q.beat.Presence != nil && q.At.Sub(e.began) >= run.both {
					t.Errorf("a heartbeat with a presence goes %s after the host's word, want none beside the ends", q.At.Sub(e.began))
				}
			}
			if is := r.svc.state(); is.list != nil || len(is.presence) != 0 {
				t.Errorf("the list %+v and the presences %v are left", is.list, is.presence)
			}
		}, reviewer)
	}
}

type heldConnection struct {
	nativeclient.Connection
	holds func(subject string, body []byte)
}

func (c heldConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.holds(subject, body)
	return c.Connection.Send(subject, header, body, id)
}

func TestSessionMail_NoHeartbeatGoesBetweenTheTwoEnds(t *testing.T) {
	t.Parallel()
	for i := range 10 {
		playsMail(t, fmt.Sprint("one is about to go when the end of the list goes, play ", i), func(t *testing.T, r *mailRig) {
			r.config.Times.Heartbeat = time.Second
			dial, presence, isAsked := r.config.Dial, r.config.Presence, make(chan struct{})
			r.config.Presence = func() native.Presence {
				select {
				case isAsked <- struct{}{}:
				default:
				}
				return presence()
			}
			isHeld := false
			r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
				c, err := dial(ctx, rights, events)
				return heldConnection{c, func(subject string, body []byte) {
					if q, err := native.DecodeSessionListRequest(body); !strings.HasPrefix(subject, native.CatchupPrefix+native.SessionCallVerbList) || err != nil || q.End == "" || isHeld {
						return
					}
					isHeld = true
					<-isAsked
					for range 100 {
						runtime.Gosched()
					}
				}}, err
			}
			r.signedIn(topicOne)
			e := r.ends(context.Background(), true)
			after(time.Minute)
			e.lasts()
			if !isHeld {
				t.Fatal("no end of the list has gone")
			}
			all := r.svc.state().requests
			end := slices.IndexFunc(all, func(q mailRequest) bool { return q.list.End != "" })
			if slices.ContainsFunc(all[end:], func(q mailRequest) bool { return q.beat.Presence != nil }) {
				t.Error("a heartbeat with a presence goes after the end of the list, want the goodbye alone")
			}
		})
	}
}

func TestSessionMail_BothEndsGoOverConnectionsThatComeQuickly(t *testing.T) {
	t.Parallel()
	playsMail(t, "two within the pause, and one after it", func(t *testing.T, r *mailRig) {
		stands := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 600 * time.Millisecond}
		breaks := []time.Duration{50 * time.Millisecond, 150 * time.Millisecond, 270 * time.Millisecond}
		r.config.Times.Redial, r.config.Times.HeartbeatMost = time.Millisecond, time.Millisecond
		var begun time.Time
		dial, dials := r.config.Dial, 0
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			if dials++; dials > 1 && dials <= 1+len(stands) {
				time.Sleep(time.Until(begun.Add(stands[dials-2])))
			}
			return dial(ctx, rights, events)
		}
		r.signedIn(topicOne)
		after(13 * time.Second)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: (q.beat.End != "" || q.list.End != "") && q.At.Sub(begun) < stands[2]}
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		begun = time.Now()
		for _, at := range breaks {
			time.AfterFunc(at, r.breaks)
		}
		e := r.ends(ctx, true)
		after(time.Minute)
		goodbyes, lists := e.ends()
		if want := []time.Duration{0, 250 * time.Millisecond, stands[2]}; !slices.Equal(goodbyes, want) || !slices.Equal(lists, want) {
			t.Errorf("the goodbye goes after %v and the end of the list after %v, want both after %v", goodbyes, lists, want)
		}
		if d := e.lasts(); d != stands[2]+2*lag {
			t.Errorf("the end lasts %s, want it over with the answers on the last connection", d)
		}
		e.judge("end of sign-in-102", "goodbye")
	})
}

func TestSessionMail_EN1_TheHostGivesMoreTimeThanTheLibrarysOwn(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		e := r.ends(ctx, forGood)
		after(14 * time.Second)
		r.host.nth(1).answer(nativeclient.Handled)
		after(time.Minute)
		if d := e.lasts(); d < 14*time.Second || d > 14*time.Second+4*lag {
			t.Errorf("the end lasts %s, want it over with the receipt of what the host has handled after 14 seconds", d)
		}
		e.judge(append([]string{"receipt"}, last...)...)
		r.svc.placeIs(1)
	})
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, _ []string) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		e := r.ends(ctx, forGood)
		after(2 * time.Minute)
		if d := e.lasts(); d != 35*time.Second+2*lag {
			t.Errorf("the end lasts %s, want both ends after 35 of the host's 40 seconds, since its message stays open", d)
		}
	})
}

func TestSessionMail_EN1_ASecondEndShortensTheFirst(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		first, cancelFirst := context.WithTimeout(context.Background(), time.Minute)
		defer cancelFirst()
		e := r.ends(first, forGood)
		after(5 * time.Second)
		second, cancelSecond := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancelSecond()
		r.Stop(second)
		after(2 * time.Minute)
		if d := e.lasts(); d != 7*time.Second+2*lag {
			t.Errorf("the first end lasts %s, want the ends after half of the second one's four seconds", d)
		}
		e.judge(last...)
	})
}

func TestSessionMail_AGoodbyeThatCannotGoHoldsNoReceipt(t *testing.T) {
	t.Parallel()
	playsMail(t, "of a role", func(t *testing.T, r *mailRig) {
		r.host.host.answers = nil
		r.config.Dial = dialsAgainWithin(r.config.Dial, 250*time.Millisecond)
		r.svc.roles.store(reviewer, "one")
		r.signedIn(topicOne)
		after(13 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		time.AfterFunc(2*time.Second-time.Millisecond, func() { r.svc.roles.losesUntold(50 * time.Millisecond) })
		time.AfterFunc(2*time.Second+10*time.Millisecond, func() { r.host.host.answer(r.host.host.nth(reviewer, 1), nativeclient.Handled) })
		e := r.ends(ctx, false)
		after(time.Minute)
		if d := e.lasts(); d > 4*time.Second {
			t.Errorf("the end lasts %s, want the host's four seconds at most", d)
		}
		if n := r.svc.roles.unread(reviewer); n != 0 {
			t.Errorf("%d messages of the role are left, and the host has handled the one that there was", n)
		}
		e.noPresenceGoes(2 * time.Second)
		if is := r.svc.state(); len(is.presence) != 0 {
			t.Errorf("the presences %v are left", is.presence)
		}
	}, reviewer)
}

func TestSessionMail_AGoodbyeThatCannotGoGoesWithTheNextConnection(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		const untold, dials, listPause = 50 * time.Millisecond, 250 * time.Millisecond, time.Second
		r.config.Dial = dialsAgainWithin(r.config.Dial, dials)
		r.signedIn(topicOne)
		after(13 * time.Second)
		r.svc.roles.losesUntold(untold)
		e := r.ends(context.Background(), forGood)
		after(time.Minute)
		lastTry := untold + dials
		if forGood {
			lastTry = listPause
		}
		if d := e.lasts(); d != lastTry+2*lag {
			t.Errorf("the end lasts %s, want it over with the last answer, after %s", d, lastTry+2*lag)
		}
		if goodbyes, _ := e.ends(); !slices.Equal(goodbyes, []time.Duration{untold + dials}) {
			t.Errorf("the goodbye goes after %v, want it once, with the next connection after %s", goodbyes, untold+dials)
		}
		e.noPresenceGoes(0)
		e.judge(last...)
	})
}

func TestSessionMail_FO18_TheEndOfTheListGoesEachSecondHoweverLongItTakes(t *testing.T) {
	t.Parallel()
	playsMail(t, "no end is answered for four minutes", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		after(13 * time.Second)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.beat.End != "" || q.list.End != ""}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		e := r.ends(ctx, true)
		after(5 * time.Minute)
		e.lasts()
		_, lists := e.ends()
		if len(lists) < 240 {
			t.Errorf("the end of the list goes %d times in four minutes, want 240", len(lists))
		}
		for i, at := range lists {
			if want := time.Duration(i) * time.Second; at != want {
				t.Fatalf("end %d of the list goes %s after the host's word, want one each second", i+1, at)
			}
		}
	})
}

func TestSessionMail_FO18_ASecondTryFitsOnAConnectionThatComesLate(t *testing.T) {
	t.Parallel()
	for _, left := range []time.Duration{900 * time.Millisecond, 600 * time.Millisecond} {
		playsMail(t, fmt.Sprint(left, " before the deadline"), func(t *testing.T, r *mailRig) {
			const bound = 20 * time.Second
			e := r.endsWithoutAConnection(bound, true)
			lost := map[string]bool{}
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				isFirst := (q.beat.End != "" || q.list.End != "") && !lost[q.Verb]
				lost[q.Verb] = lost[q.Verb] || isFirst
				return &mailTreatment{loseRequest: isFirst}
			})
			after(bound - left - 20*time.Millisecond)
			r.connectsAgain()
			after(time.Minute)
			came := r.svc.state().conn.at.Sub(e.began)
			if came != bound-left {
				t.Fatalf("the connection comes %s before the deadline, want %s", bound-came, left)
			}
			if d := e.lasts(); d > bound {
				t.Errorf("the end lasts %s, want no more than %s", d, bound)
			}
			goodbyes, lists := e.ends()
			if want := []time.Duration{came, came + 250*time.Millisecond}; !slices.Equal(goodbyes, want) || !slices.Equal(lists, want) {
				t.Errorf("the goodbye goes after %v and the end of the list after %v, want both after %v", goodbyes, lists, want)
			}
			if is := r.svc.state(); is.list != nil || len(is.presence) != 0 {
				t.Errorf("the list %+v and the presences %v are left", is.list, is.presence)
			}
		})
	}
}

func TestSessionMail_EN4_TheEndReadsPastMoreForWhatTheHostHasHandled(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.config.Times.Redial, r.config.Times.HeartbeatMost = 50*time.Millisecond, 50*time.Millisecond
		r.host.answersWith(nil)
		r.svc.pageMost = 8
		r.signedIn(topicOne)
		for i := range 16 {
			r.svc.stores(fmt.Sprint("m", i))
		}
		after(time.Second)
		r.svc.roles.lose(errors.New("the network is away"))
		for n := range 16 {
			r.host.nth(n + 1).answer(nativeclient.Handled)
		}
		after(time.Second)
		r.svc.placeIs(0)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		e := r.ends(ctx, forGood)
		r.connectsAgain()
		after(time.Minute)
		e.lasts()
		r.svc.placeIs(16)
		e.judge(append([]string{native.HeartbeatVerb, native.SessionCallVerbMail, native.SessionCallVerbReceipt}, last...)...)
	})
}

func TestSessionMail_ALateAnswerToAnOlderGoodbyeBringsNoneBesideTheNewest(t *testing.T) {
	t.Parallel()
	const toItsAnswer, isLate = 2500 * time.Millisecond, 3 * time.Second
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, _ []string) {
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			switch {
			case q.beat.End != "":
				return &mailTreatment{delay: isLate}
			case q.Verb == native.HeartbeatVerb && n == 2:
				return &mailTreatment{delay: 500*time.Millisecond + toItsAnswer - lag}
			}
			return nil
		})
		r.signedIn(topicOne)
		after(88*time.Second + 500*time.Millisecond)
		if n := len(r.svc.sent(native.HeartbeatVerb)); n != 2 {
			t.Fatalf("%d heartbeats have gone, want the second one on its way", n)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		e := r.ends(ctx, forGood)
		after(time.Minute)
		e.lasts()
		goodbyes, _ := e.ends()
		if last := goodbyes[len(goodbyes)-1]; last < isLate {
			t.Fatalf("the last goodbye goes after %s, want one after the answer to the heartbeat, which comes after %s", last, toItsAnswer)
		}
		for i, at := range goodbyes {
			if want := time.Duration(i) * time.Second; at != want {
				t.Errorf("goodbye %d goes %s after the host's word, want one each second", i+1, at)
			}
		}
	})
}

func TestSessionMail_BothEndsGoAgainAfterAQuarterOfTheirTime(t *testing.T) {
	t.Parallel()
	playsMail(t, "the answers of the first second are lost", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		after(13 * time.Second)
		begun := time.Now()
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: (q.beat.End != "" || q.list.End != "") && q.At.Sub(begun) <= time.Second}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		e := r.ends(ctx, true)
		after(time.Minute)
		want := []time.Duration{0, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond}
		if goodbyes, lists := e.ends(); !slices.Equal(goodbyes, want) || !slices.Equal(lists, want) {
			t.Errorf("the goodbyes go after %v and the ends of the list after %v, want both after %v", goodbyes, lists, want)
		}
	})
}
