package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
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
