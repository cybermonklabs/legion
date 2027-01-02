package nativeclient_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func (r *mailRig) isStill(since, by time.Time, waitsFor string) {
	r.t.Helper()
	still := r.host.hears(nativeclient.WordMailStill)
	if len(still) != 1 || !still[0].Since.Equal(since) || still[0].At.Before(since.Add(2*time.Minute)) || still[0].At.After(by) {
		r.t.Errorf("the host hears that the mail stands still: %+v, want it once, two minutes after %s", still, since)
	}
	lines := 0
	for _, line := range append(append(r.logs.lines("ERROR"), r.logs.lines("WARN")...), r.logs.lines("INFO")...) {
		if strings.Contains(line, "the session's mail stands still") {
			lines++
			if !strings.Contains(line, `"waits_for":"`+waitsFor+`"`) {
				r.t.Errorf("the log says %s, want that it waits for %s", line, waitsFor)
			}
		}
	}
	if lines != 1 {
		r.t.Errorf("%d lines of the log say that the mail stands still, want one", lines)
	}
}

func (r *mailRig) hasMoved(from time.Time) {
	r.t.Helper()
	if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 1 || moves[0].At.Before(from) || moves[0].At.After(from.Add(40*time.Second)) {
		r.t.Errorf("the host hears that the mail moves: %+v, want it once, soon after %s", moves, from)
	}
}

func (r *mailRig) changesConnections(every, all time.Duration) {
	for begun := time.Now(); time.Since(begun) < all; {
		after(every)
		r.breaks()
	}
}

func TestSessionMail_HB7_MailThatStandsStillIsToldOverConnections(t *testing.T) {
	t.Parallel()
	playsMail(t, "the host puts the first message off", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &nativeclient.NotNow })
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		since := r.host.nth(1).At
		r.changesConnections(50*time.Second, 4*time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "the host")
		if n := len(r.host.hears(nativeclient.WordMailMoves)); n != 0 {
			t.Errorf("the host hears %d times that the mail moves, and it still puts the message off", n)
		}
		from := time.Now()
		r.host.answersWith(handlesMail)
		after(time.Minute)
		r.hasMoved(from)
		r.svc.placeIs(1)
	})
	playsMail(t, "the host puts off a message that is given again", func(t *testing.T, r *mailRig) {
		r.hasHandled(1)
		r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &nativeclient.NotNow })
		r.operatorGives(1_000, 1, 1)
		after(2 * time.Minute)
		since := r.host.nth(2).At
		r.changesConnections(50*time.Second, 4*time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "the host")
		from := time.Now()
		r.host.answersWith(handlesMail)
		after(time.Minute)
		r.hasMoved(from)
	})
	playsMail(t, "no read is answered", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbMail}
		})
		r.hasList(topicOne)
		since := time.Now()
		r.start()
		r.changesConnections(50*time.Second, 4*time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to mail")
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
	})
	playsMail(t, "each read is told to wait", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbMail {
				return &mailTreatment{answer: tryAgain(20 * time.Second)}
			}
			return nil
		})
		r.hasList(topicOne)
		since := time.Now()
		r.start()
		after(2 * time.Hour)
		r.readsAreStill(since)
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
	})
	playsMail(t, "each read after the first page is told to wait", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbMail {
				return &mailTreatment{answer: tryAgain(10 * time.Second)}
			}
			return nil
		})
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		r.svc.with(func() { r.svc.liveDead = true })
		r.svc.stores("one")
		r.svc.with(func() { r.svc.liveDead = false })
		r.svc.stores("two")
		after(4 * time.Minute)
		since := r.svc.nth(native.SessionCallVerbMail, reads+1).At
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 1 || !still[0].Since.Equal(since) {
			t.Errorf("the host hears %+v, want once that the mail stands still since %s", still, since)
		}
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
		r.host.got("one", "two")
	})
	playsMail(t, "no list is answered", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbList}
		})
		r.hasList(topicOne)
		since := time.Now()
		r.start()
		after(4 * time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to list")
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
	})
	playsMail(t, "no connection stands", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		since := time.Now()
		r.svc.roles.lose(errClosed)
		after(4 * time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "a connection")
		from := time.Now()
		r.svc.roles.with(func() { r.svc.roles.refuse = nil })
		after(time.Minute)
		r.hasMoved(from)
	})
	playsMail(t, "no receipt is answered", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbReceipt}
		})
		r.svc.stores("one")
		after(time.Second)
		since := r.svc.last(native.SessionCallVerbReceipt).At
		after(4 * time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to receipt")
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
	})
	for name, changes := range map[string]func(r *mailRig){
		"the connection breaks": func(r *mailRig) { r.breaks() },
		"new rights come":       func(r *mailRig) { r.SetRights(rights("other")) },
	} {
		playsMail(t, "nothing is answered, and "+name, func(t *testing.T, r *mailRig) {
			r.svc.stores("for other rights")
			r.svc.with(func() { r.svc.parcels[0].hidden = true })
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbReceipt}
			})
			r.signedIn(topicOne)
			r.svc.treats(func(mailRequest, int) *mailTreatment { return &mailTreatment{loseAnswer: true} })
			first := r.svc.nth(native.SessionCallVerbReceipt, 1)
			if first.receipt.Handled != nil || first.receipt.Places[mySession].Seq != 1 {
				t.Fatalf("the receipt is %+v, want the place 1 alone", first.receipt)
			}
			since := first.At
			after(160 * time.Second)
			changes(r)
			after(time.Minute)
			r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to receipt")
			if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 0 {
				t.Errorf("the host hears that the mail moves, %+v, and nothing has been answered", moves)
			}
			from := time.Now()
			r.svc.treats(nil)
			after(time.Minute)
			r.hasMoved(from)
			r.svc.placeIs(1)
		})
	}
	for name, run := range map[string]struct {
		first, later mailTreatment
		waitsFor     string
	}{
		"no refusal is answered":       {mailTreatment{loseAnswer: true}, mailTreatment{loseAnswer: true}, "an answer to refuse"},
		"each refusal is told to wait": {mailTreatment{answer: tryAgain(130 * time.Second)}, mailTreatment{answer: tryAgain(3 * time.Second)}, "a pause that the service named for refuse"},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			never := nativeclient.Never
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &never })
			r.signedIn(topicOne)
			r.svc.treats(func(q mailRequest, n int) *mailTreatment {
				switch {
				case q.Verb != native.SessionCallVerbRefuse:
					return nil
				case n == 1:
					return &run.first
				}
				return &run.later
			})
			since := time.Now()
			r.svc.stores("one")
			after(10 * time.Minute)
			r.isStill(since.Add(lag), since.Add(2*time.Minute+time.Second), run.waitsFor)
			from := time.Now()
			r.svc.treats(nil)
			after(time.Minute)
			r.hasMoved(from)
			r.svc.placeIs(1)
		})
	}
	playsMail(t, "the rights go and come back meanwhile", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbMail}
		})
		r.hasList(topicOne)
		since := time.Now()
		r.start()
		after(3 * time.Minute)
		full := r.config.Rights
		r.SetRights(nativeclient.Rights{})
		after(5 * time.Minute)
		r.SetRights(full)
		after(time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to mail")
		if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 0 {
			t.Errorf("the host hears that the mail moves, %+v, and no read has an answer", moves)
		}
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
	})
	playsMail(t, "the agent works for an hour", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Hour)
		if n := len(r.host.hears(nativeclient.WordMailStill)); n != 0 {
			t.Errorf("the host hears %d times that the mail stands still, and it has the messages itself", n)
		}
		r.wantReach(1, 0)
		if since := r.mailbox().OldestOpenSince; !since.Equal(r.host.nth(1).At) {
			t.Errorf("the oldest open item is from %s, want %s", since, r.host.nth(1).At)
		}
	})
}

func aPageEvery(pause time.Duration) func(q mailRequest, n int) *mailTreatment {
	var page time.Time
	return func(q mailRequest, _ int) *mailTreatment {
		if q.Verb != native.SessionCallVerbMail {
			return nil
		}
		if page.IsZero() || time.Since(page) >= pause {
			page = time.Now()
			return nil
		}
		return &mailTreatment{answer: tryAgain(3 * time.Second)}
	}
}

func TestSessionMail_HB7_EachRefusalHasItsOwnTwoMinutes(t *testing.T) {
	t.Parallel()
	never := nativeclient.Never
	for name, run := range map[string]struct {
		how      mailTreatment
		waitsFor string
	}{
		"has no answer":   {mailTreatment{loseAnswer: true}, "an answer to refuse"},
		"is told to wait": {mailTreatment{answer: tryAgain(25 * time.Second)}, "a pause that the service named for refuse"},
	} {
		playsMail(t, "the first one "+name+", and another is answered each minute", func(t *testing.T, r *mailRig) {
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &never })
			r.signedIn(topicOne)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb != native.SessionCallVerbRefuse || q.refuse.Seq != 1 {
					return nil
				}
				return &run.how
			})
			r.svc.stores("one")
			after(time.Second)
			since := r.svc.nth(native.SessionCallVerbRefuse, 1).At
			for i := range 10 {
				after(time.Minute)
				r.svc.stores(fmt.Sprint("other ", i))
			}
			after(time.Second)
			r.isStill(since, since.Add(2*time.Minute+time.Second), run.waitsFor)
			if n := len(r.host.hears(nativeclient.WordMailMoves)); n != 0 {
				t.Errorf("the host hears %d times that the mail moves, and the first refusal still waits", n)
			}
			from := time.Now()
			r.svc.treats(nil)
			after(time.Minute)
			r.hasMoved(from)
			r.svc.placeIs(11)
		})
	}
}

func TestSessionMail_HB7_OnlyAListThatHoldsTheMailBackIsToldAsStandingMail(t *testing.T) {
	t.Parallel()
	losesEachList := func(r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbList}
		})
	}
	playsMail(t, "another program changes the list, and the mail goes on", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		lists := len(r.svc.sent(native.SessionCallVerbList))
		losesEachList(r)
		r.anotherProgramStores(topicTwo)
		var want []string
		for i := range 20 {
			after(time.Minute)
			want = append(want, fmt.Sprint("m", i))
			r.svc.stores(want[i])
		}
		after(time.Second)
		r.host.got(want...)
		if n := len(r.svc.sent(native.SessionCallVerbList)) - lists; n < 10 {
			t.Errorf("%d lists go without an answer, want many", n)
		}
		if heard := r.host.hears(nativeclient.WordMailStill); len(heard) != 0 {
			t.Errorf("the host hears %+v, and the mail goes on", heard)
		}
	})
	for name, holds := range map[string]func(r *mailRig){
		"new rights come": func(r *mailRig) { r.SetRights(rights("other")) },
		"a heartbeat names another log": func(r *mailRig) {
			r.svc.with(func() {
				l := *r.svc.list
				r.svc.log, l.LogID = "l2", "l2"
				r.svc.list = &l
			})
			after(90 * time.Second)
		},
	} {
		playsMail(t, name+", and the mail waits for the list", func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			lists := len(r.svc.sent(native.SessionCallVerbList))
			losesEachList(r)
			holds(r)
			after(time.Second)
			since := r.svc.nth(native.SessionCallVerbList, lists+1).At
			r.svc.stores("one")
			until(since.Add(4 * time.Minute))
			r.host.got()
			still := r.host.hears(nativeclient.WordMailStill)
			if len(still) != 1 || still[0].Since.Before(since.Add(-time.Second)) || still[0].Since.After(since) {
				t.Fatalf("the host hears %+v, want once that the mail stands still since %s", still, since)
			}
			r.isStill(still[0].Since, since.Add(2*time.Minute+time.Second), "an answer to list")
			from := time.Now()
			r.svc.treats(nil)
			after(time.Minute)
			r.hasMoved(from)
			r.host.got("one")
		})
	}
}

func TestSessionMail_HB7_EmptyPagesBesideKnownMailAreToldOnce(t *testing.T) {
	t.Parallel()
	const noNewOne = 0
	plays := func(name string, handled int, first uint64, wait, every time.Duration) {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			for range handled {
				r.svc.stores("early")
			}
			after(5 * time.Minute)
			r.svc.with(func() { r.svc.liveDead = true })
			for range 9 - handled {
				r.svc.stores("unseen")
			}
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb != native.SessionCallVerbMail {
					return nil
				}
				return &mailTreatment{answer: func(q mailRequest) []byte {
					at := native.SessionPlace{Seq: first, LogID: r.svc.log}
					if _, isLater := q.mail.After[mySession]; isLater {
						at.Seq = uint64(handled)
					}
					at.LogSeq = 10 * at.Seq
					return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: &native.SessionMailPage{
						MailboxID: r.svc.store, LogID: r.svc.log, RetryAfterMs: uint64(wait.Milliseconds()), Through: map[string]native.SessionPlace{mySession: at},
					}}))
				}}
			})
			reads := len(r.svc.sent(native.SessionCallVerbMail))
			if every == noNewOne {
				after(12 * time.Minute)
			} else {
				r.changesConnections(every, 12*time.Minute)
			}
			since := r.svc.nth(native.SessionCallVerbMail, reads+1).At
			still, moves := r.host.hears(nativeclient.WordMailStill), r.host.hears(nativeclient.WordMailMoves)
			if len(still) != 1 || len(moves) != 0 || still[0].Since.Before(since) || still[0].Since.After(since.Add(time.Second)) || still[0].At.Sub(since) > 2*time.Minute+2*time.Second {
				t.Errorf("the host hears %+v and %+v, want once that the mail stands still since %s, and nothing of a move", still, moves, since)
			}
		})
	}
	for _, handled := range []int{0, 1} {
		for _, wait := range []time.Duration{0, time.Second} {
			for _, every := range []time.Duration{noNewOne, 50 * time.Second, 100 * time.Second, 150 * time.Second} {
				plays(fmt.Sprintf("%d handled, a wait of %s, a new connection every %s", handled, wait, every), handled, uint64(handled), wait, every)
			}
		}
	}
	plays("the first page of each connection names a lower place", 1, 0, 0, 50*time.Second)
}

func theNextPageNames(r *mailRig, wait time.Duration) func(mailRequest, int) *mailTreatment {
	isNamed := false
	return func(q mailRequest, _ int) *mailTreatment {
		if q.Verb != native.SessionCallVerbMail || isNamed {
			return nil
		}
		isNamed = true
		return &mailTreatment{answer: func(q mailRequest) []byte {
			p := r.svc.page(q.mail)
			p.More, p.RetryAfterMs = false, uint64(wait.Milliseconds())
			return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: p}))
		}}
	}
}

func TestSessionMail_HB7_AnEmptyPageThatNamesAWaitEndsTheStandstill(t *testing.T) {
	t.Parallel()
	for name, isMore := range map[string]bool{"nothing more is known": false, "a push names more": true} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.stores("m1")
			after(time.Minute)
			r.svc.treats(theNextPageNames(r, 8*time.Minute))
			r.breaks()
			after(time.Minute)
			if !isMore {
				after(15 * time.Minute)
				if heard := r.host.hears(nativeclient.WordMailStill, nativeclient.WordMailMoves); len(heard) != 0 {
					t.Errorf("the host hears %+v, want nothing: there is no more to read", heard)
				}
				return
			}
			since := time.Now().Add(lag)
			r.svc.stores("m2")
			after(15 * time.Minute)
			r.isStill(since, since.Add(2*time.Minute+time.Second), "a pause that the service named for mail")
			r.host.got("m1", "m2")
		})
	}
}

func TestSessionMail_HB7_AWaitThatAPageNamesCounts(t *testing.T) {
	t.Parallel()
	const wait = 8 * time.Minute
	gap := native.SessionMailPageGap{GapID: strings.Repeat("9", 32), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
	for name, run := range map[string]struct {
		messages int
		during   func(r *mailRig) (since time.Time)
		texts    []string
	}{
		"nothing more is known":      {messages: 1, texts: []string{"m1"}},
		"a heartbeat has named more": {messages: 2, texts: []string{"m1", "m2"}},
		"a push names more": {messages: 1, texts: []string{"m1", "m2"}, during: func(r *mailRig) time.Time {
			r.svc.stores("m2")
			return time.Now().Add(lag)
		}},
		"a heartbeat names a gap": {messages: 1, during: func(r *mailRig) time.Time {
			r.svc.with(func() { r.svc.gaps = []native.SessionMailPageGap{gap} })
			beats := len(r.svc.sent(native.HeartbeatVerb))
			for len(r.svc.sent(native.HeartbeatVerb)) == beats {
				time.Sleep(time.Millisecond)
			}
			return r.svc.nth(native.HeartbeatVerb, beats+1).At.Add(2 * lag)
		}},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.svc.pageMost = 1
			r.svc.with(func() { r.svc.liveDead = true })
			for i := range run.messages {
				r.svc.stores(fmt.Sprint("m", i+1))
			}
			r.svc.treats(theNextPageNames(r, wait))
			r.hasList(topicOne)
			r.start()
			after(time.Minute)
			since := r.svc.nth(native.SessionCallVerbMail, 1).At.Add(2 * lag)
			r.svc.with(func() { r.svc.liveDead = false })
			if run.during != nil {
				since = run.during(r)
			}
			after(4 * time.Minute)
			if run.messages == 1 && run.during == nil {
				after(10 * time.Minute)
				if heard := r.host.hears(nativeclient.WordMailStill, nativeclient.WordMailMoves); len(heard) != 0 {
					t.Errorf("the host hears %+v, want nothing: there is no more to read", heard)
				}
				r.host.got(run.texts...)
				return
			}
			r.isStill(since, since.Add(2*time.Minute+time.Second), "a pause that the service named for mail")
			after(6 * time.Minute)
			if run.texts != nil {
				r.host.got(run.texts...)
			}
			r.hasMoved(r.svc.nth(native.SessionCallVerbMail, 2).At)
		})
	}
}

func TestSessionMail_HB7_TheTwoMinutesBeginWithTheFirstPageThatIsWanted(t *testing.T) {
	t.Parallel()
	const mail, list = native.SessionCallVerbMail, native.SessionCallVerbList
	quiet := func(r *mailRig) {
		r.signedIn(topicOne)
		r.svc.stores("early")
		after(5 * time.Hour)
	}
	each := func(verb string, how mailTreatment) func(q mailRequest, n int) *mailTreatment {
		return func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != verb {
				return nil
			}
			return &how
		}
	}
	first := func(r *mailRig, verb string, from time.Time) time.Time {
		all := r.svc.sent(verb)
		i := slices.IndexFunc(all, func(q mailRequest) bool { return !q.At.Before(from) })
		if i < 0 {
			r.t.Fatalf("no %s goes from %s on", verb, from)
		}
		return all[i].At
	}
	misses := func(r *mailRig) {
		r.svc.with(func() { r.svc.liveDead = true })
		r.svc.stores("one")
		r.svc.with(func() { r.svc.liveDead = false })
		r.svc.stores("two")
	}
	for name, run := range map[string]func(r *mailRig) (since time.Time){
		"five quiet hours, and one answer is lost": func(r *mailRig) time.Time {
			quiet(r)
			lost := false
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				isFirst := q.Verb == mail && !lost
				lost = lost || isFirst
				return &mailTreatment{loseAnswer: isFirst}
			})
			misses(r)
			after(10 * time.Minute)
			r.host.got("early", "one", "two")
			return time.Time{}
		},
		"five quiet hours, and no read is answered": func(r *mailRig) time.Time {
			quiet(r)
			r.svc.treats(each(mail, mailTreatment{loseAnswer: true}))
			from := time.Now()
			misses(r)
			after(10 * time.Minute)
			return first(r, mail, from)
		},
		"each read is told to try again, over new connections": func(r *mailRig) time.Time {
			quiet(r)
			r.svc.treats(each(mail, mailTreatment{answer: tryAgain(3 * time.Second)}))
			from := time.Now()
			misses(r)
			r.changesConnections(50*time.Second, 10*time.Minute)
			return first(r, mail, from)
		},
		"an hour of new connections, and nothing to read": func(r *mailRig) time.Time {
			quiet(r)
			r.changesConnections(50*time.Second, time.Hour)
			return time.Time{}
		},
		"the mailbox was set back, and its first pages hold nothing that the rights see": func(r *mailRig) time.Time {
			const before, hidden = 50_000, 30_000
			r.hasList(topicOne)
			r.svc.with(func() { r.svc.seq = before })
			r.svc.treats(pagesWithoutACopy(native.SessionMailPageMaxCopies, before)(r))
			r.svc.stores("early")
			r.start()
			after(5 * time.Hour)
			r.svc.with(func() {
				r.svc.store, r.svc.place, r.svc.parcels, r.svc.seq = "m2", native.SessionPlace{}, nil, hidden
			})
			pages := pagesWithoutACopy(native.SessionMailPageMaxCopies, hidden)(r)
			r.svc.treats(func(q mailRequest, n int) *mailTreatment {
				how := pages(q, n)
				if how != nil {
					how.answerDelay = time.Second
				}
				return how
			})
			r.svc.stores("behind them")
			r.breaks()
			after(10 * time.Minute)
			r.host.got("early", "behind them")
			return time.Time{}
		},
		"other rights show a message every 100 seconds below the place that was read": func(r *mailRig) time.Time {
			r.host.answersWith(func(i *mailItem) *nativeclient.Answer {
				if i.Text == "held" {
					return nil
				}
				return &nativeclient.Handled
			})
			r.svc.pageMost = 1
			r.signedIn(topicOne)
			r.svc.stores("held")
			r.svc.with(func() { r.svc.liveDead = true })
			for i := range 20 {
				r.svc.stores("m")
				r.svc.with(func() { r.svc.parcels[i+1].hidden = true })
			}
			after(time.Hour)
			r.svc.with(func() {
				for _, p := range r.svc.parcels {
					p.hidden = false
				}
			})
			r.svc.treats(aPageEvery(100 * time.Second))
			r.breaks()
			after(20 * time.Minute)
			if n := len(r.host.texts()); n < 10 {
				r.t.Errorf("the host has %d messages after 20 minutes, want one every 100 seconds", n)
			}
			return time.Time{}
		},
		"a page with a message every 100 seconds": func(r *mailRig) time.Time {
			r.svc.pageMost = 1
			r.svc.with(func() { r.svc.liveDead = true })
			for range 20 {
				r.svc.stores("m")
			}
			r.svc.treats(aPageEvery(100 * time.Second))
			r.hasList(topicOne)
			r.start()
			after(20 * time.Minute)
			if n := len(r.host.texts()); n < 10 {
				r.t.Errorf("the host has %d messages after 20 minutes, want one every 100 seconds", n)
			}
			return time.Time{}
		},
		"each list is told to try again": func(r *mailRig) time.Time {
			r.svc.treats(each(list, mailTreatment{answer: tryAgain(3 * time.Second)}))
			r.hasList(topicOne)
			from := time.Now()
			r.start()
			after(10 * time.Minute)
			return first(r, list, from)
		},
		"each list is called malformed": func(r *mailRig) time.Time {
			r.svc.treats(each(list, mailTreatment{answer: malformed}))
			r.hasList(topicOne)
			from := time.Now()
			r.start()
			after(10 * time.Minute)
			return first(r, list, from)
		},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			since := run(r)
			still, moves := r.host.hears(nativeclient.WordMailStill), r.host.hears(nativeclient.WordMailMoves)
			switch {
			case since.IsZero():
				if len(still)+len(moves) != 0 {
					t.Errorf("the host hears %+v and %+v, want nothing", still, moves)
				}
			case len(still) != 1 || len(moves) != 0 || !still[0].Since.Equal(since) || still[0].At.Sub(since) > 2*time.Minute+time.Second:
				t.Errorf("the host hears %+v and %+v, want once that the mail stands still since %s, two minutes after that", still, moves, since)
			}
		})
	}
}

func TestSessionMail_HB2_AnUnknownMailPart(t *testing.T) {
	t.Parallel()
	playsMail(t, "for an hour", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.unknown = 10 * time.Second })
		after(90 * time.Second)
		beats := r.svc.sent(native.HeartbeatVerb)
		since := beats[1].At.Add(2 * lag)
		after(time.Hour)
		beats = r.svc.sent(native.HeartbeatVerb)
		for i := range beats[2:] {
			if d := beats[i+2].At.Sub(beats[i+1].At); d < 10*time.Second || d > 13*time.Second {
				t.Fatalf("heartbeat %d goes %s after the one before, want the wait of 10 seconds that the service named", i+2, d)
			}
		}
		r.isStill(since, since.Add(2*time.Minute+time.Second), "a heartbeat that says how the mail stands")
		if heard := r.host.hears(nativeclient.WordStill, nativeclient.WordHeartbeatRefused); len(heard) != 0 {
			t.Errorf("the host hears %+v of the presence, which stands", heard)
		}
		r.svc.stores("one")
		after(time.Second)
		r.host.got("one")
		from := time.Now()
		r.svc.with(func() { r.svc.unknown = 0 })
		after(time.Minute)
		r.hasMoved(from)
	})
}

func TestSessionMail_HB2_AWaitOfTheMailPartHoldsBackNoRegularHeartbeat(t *testing.T) {
	t.Parallel()
	playsMail(t, "it is longer than a session stays live without one", func(t *testing.T, r *mailRig) {
		const live = 5 * time.Minute
		r.signedIn(topicOne)
		held := r.svc.roles.leaseOf(reviewer).epoch
		over := time.AfterFunc(live, func() { r.svc.roles.take(reviewer) })
		defer over.Stop()
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.HeartbeatVerb {
				over.Reset(live)
			}
			return nil
		})
		r.svc.with(func() { r.svc.unknown = live + time.Minute })
		after(2 * time.Minute)
		r.svc.stores("one")
		r.wishes(topicTwo, false)
		after(18 * time.Minute)
		beats := r.svc.sent(native.HeartbeatVerb)
		if len(beats) != 14 {
			t.Errorf("%d heartbeats go in 20 minutes, want 14", len(beats))
		}
		for i, q := range beats[1:] {
			if d := q.At.Sub(beats[i].At); d != 90*time.Second || q.beat.Mail == nil {
				t.Errorf("heartbeat %d goes %s after the one before, with the mail part %+v, want the regular 90 seconds and the part", i+1, d, q.beat.Mail)
			}
		}
		if l := r.svc.roles.leaseOf(reviewer); l.session != mySession || l.epoch != held {
			t.Errorf("the role is held by %s at epoch %d, want by the session at %d", l.session, l.epoch, held)
		}
		if heard := r.host.hears(nativeclient.WordLost, nativeclient.WordStill, nativeclient.WordHeartbeatRefused); len(heard) != 0 {
			t.Errorf("the host hears %+v of a session that is live", heard)
		}
	}, reviewer)
}

func TestSessionMail_HB2_NoLaterAnswerShortensTheWaitOfTheMailPart(t *testing.T) {
	t.Parallel()
	const regular, long, short = 90 * time.Second, 6 * time.Minute, 10 * time.Second
	unknown := func(r *mailRig, wait time.Duration) { r.svc.with(func() { r.svc.unknown = wait }) }
	for name, run := range map[string]struct {
		first time.Duration
		then  func(r *mailRig)
		extra time.Duration
	}{
		"a shorter one is named": {long, func(r *mailRig) { unknown(r, short) }, long},
		"a shorter one is named on a new connection": {long, func(r *mailRig) {
			after(20 * time.Second)
			unknown(r, short)
			r.breaks()
		}, long},
		"an answer in between says how the mail stands": {long, func(r *mailRig) {
			unknown(r, 0)
			after(regular)
			unknown(r, short)
		}, 2*regular + short},
		"an answer in between cannot be read": {100 * time.Second, func(r *mailRig) {
			unknown(r, 0)
			r.svc.treats(r.spoilsTheMailPart)
			after(regular)
			r.svc.treats(nil)
			unknown(r, short)
		}, 2*regular + short},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			unknown(r, run.first)
			after(regular)
			run.then(r)
			after(10 * time.Minute)
			beats := r.svc.sent(native.HeartbeatVerb)
			named := beats[1].At
			for i, q := range beats[2:] {
				before := beats[i+1]
				if d := q.At.Sub(before.At); d != regular && q.Conn == before.Conn {
					if at := q.At.Sub(named); at < run.extra || at > (run.extra+short)*5/4+time.Second {
						t.Errorf("the first extra heartbeat goes %s after the long wait was named, want it %s after that, or up to a quarter later", at, run.extra)
					}
					return
				}
			}
			t.Error("no extra heartbeat goes once the wait is over")
		})
	}
}

func (r *mailRig) spoilsTheMailPart(q mailRequest, _ int) *mailTreatment {
	if q.Verb != native.HeartbeatVerb {
		return nil
	}
	return &mailTreatment{answer: func(q mailRequest) []byte {
		raw := string(r.svc.serve(q, r.svc.conn.rights))
		spoiled := strings.Replace(raw, `"list_seq":`, `"list_seq":"many","was":`, 1)
		if spoiled == raw {
			r.t.Errorf("the answer has no list_seq: %s", raw)
		}
		return []byte(spoiled)
	}}
}

func TestSessionMail_HB9_AMailPartThatCannotBeRead(t *testing.T) {
	t.Parallel()
	playsMail(t, "a number is a text", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(r.spoilsTheMailPart)
		r.svc.with(func() { r.svc.liveDead = true })
		r.svc.stores("one")
		after(10 * time.Minute)
		beats := r.svc.sent(native.HeartbeatVerb)
		for i := range beats[1:] {
			if d := beats[i+1].At.Sub(beats[i].At); d != 90*time.Second {
				t.Errorf("heartbeat %d goes %s after the one before, want the regular 90 seconds", i+1, d)
			}
		}
		if heard := r.host.hears(nativeclient.WordStill, nativeclient.WordHeartbeatRefused); len(heard) != 0 || len(r.svc.state().presence) != 1 {
			t.Errorf("the host hears %+v of the presence, which stands: %v", heard, r.svc.state().presence)
		}
		r.host.got()
		since := beats[1].At.Add(2 * lag)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "a heartbeat that says how the mail stands")
		r.svc.treats(nil)
		after(90 * time.Second)
		r.host.got("one")
	})
}

func TestSessionMail_HB8_HowTheMailArrives(t *testing.T) {
	t.Parallel()
	playsMail(t, "the live way is dead for ten minutes", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.liveDead = true })
		var moved time.Time
		for i := range 5 {
			r.svc.stores(string(rune('a' + i)))
			after(2 * time.Minute)
			moved = r.mailbox().AnsweredMovedAt
			if d := time.Since(moved); d > 2*time.Minute || r.mailbox().Answered != uint64(i+1) {
				t.Errorf("message %d: the place %d moved %s ago", i+1, r.mailbox().Answered, d)
			}
		}
		b := r.mailbox()
		want := map[nativeclient.ReadReason]uint64{nativeclient.ReadFirstPage: 1, nativeclient.ReadHigherNumber: 5}
		if b.CameByPage != 5 || b.CameLive != 0 || !maps.Equal(b.Reads, want) || b.Number != 5 || b.Reach != 5 || b.HandledAbove != 0 {
			t.Errorf("the mailbox stands as %+v, want five by a page, none live and the reads %v", b, want)
		}
		r.svc.with(func() { r.svc.liveDead = false })
		for i := range 3 {
			r.svc.stores(string(rune('f' + i)))
			after(time.Second)
		}
		if b := r.mailbox(); b.CameByPage != 5 || b.CameLive != 3 || !maps.Equal(b.Reads, want) || !b.AnsweredMovedAt.After(moved) {
			t.Errorf("the mailbox stands as %+v, want three more live", b)
		}
		r.host.got("a", "b", "c", "d", "e", "f", "g", "h")
	})
	playsMail(t, "one message stays open", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Text == "a" {
				return nil
			}
			return &nativeclient.Handled
		})
		r.signedIn(topicOne)
		for i := range 4 {
			r.svc.stores(string(rune('a' + i)))
		}
		after(time.Second)
		if b := r.mailbox(); b.HandledAbove != 3 || b.Answered != 0 || b.Number != 4 {
			t.Errorf("the mailbox stands as %+v, want three handled above the place 0", b)
		}
	})
}

func TestSessionMail_HB11_TheFirstHeartbeatOfAConnectionCounts(t *testing.T) {
	t.Parallel()
	playsMail(t, "its answer is there at once", func(t *testing.T, r *mailRig) {
		dial := r.config.Dial
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			c, err := dial(ctx, rights, events)
			if err != nil {
				return nil, err
			}
			return answersAtOnce{c.(*mailConnection)}, nil
		}
		r.signedIn(topicOne)
		for range 50 {
			r.breaks()
			after(10 * time.Second)
			if came, confirmed := r.svc.state().conn.at, r.MailStatus().ListConfirmedAt; !confirmed.Equal(came) {
				t.Fatalf("the list counts as confirmed at %s, want %s, when the connection came with its first heartbeat", confirmed, came)
			}
		}
	})
}

type answersAtOnce struct{ *mailConnection }

func (c answersAtOnce) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	verb := strings.Split(subject, ".")[3]
	if !strings.HasPrefix(subject, native.CatchupPrefix) || verb != native.HeartbeatVerb {
		return c.mailConnection.Send(subject, header, body, id)
	}
	q := c.s.read(verb, body)
	c.s.arrives(q)
	p := &pending{c: c.connection, answer: make(chan []byte, 1)}
	c.s.with(func() { p.answer <- c.s.serve(q, c.rights) })
	return p, nil
}

func TestSessionMail_HB11_TheTimesOfTheStatus(t *testing.T) {
	t.Parallel()
	playsMail(t, "idle", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		after(3 * time.Minute)
		sent := r.svc.last(native.HeartbeatVerb).At
		if s := r.MailStatus(); !s.ListConfirmedAt.Equal(sent) || !s.NothingMissingAt[mySession].Equal(sent) {
			t.Errorf("the status is %+v, want both times at %s, when the last heartbeat went out", s, sent)
		}
		r.svc.stores("one")
		after(90 * time.Second)
		if q := r.svc.last(native.HeartbeatVerb); q.beat.Mail == nil || q.beat.Mail.MailboxID != "m1" || q.beat.Mail.AtHost[mySession] != 1 {
			t.Errorf("the heartbeat says %+v of the mail, want that the host has the copy 1", q.beat.Mail)
		}
	})
}

func TestSessionMail_HB7_ARefusalOfAMailboxThatIsGoneIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	loses := func(verbs ...string) func(mailRequest, int) *mailTreatment {
		return func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: slices.Contains(verbs, q.Verb)}
		}
	}
	refusesOne := func(r *mailRig) (since time.Time) {
		never := nativeclient.Never
		r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &never })
		r.signedIn(topicOne)
		r.svc.treats(loses(native.SessionCallVerbRefuse))
		r.svc.stores("one")
		after(time.Second)
		return r.svc.last(native.SessionCallVerbRefuse).At
	}
	moves := func(r *mailRig) {
		r.svc.with(func() { r.svc.store, r.svc.parcels, r.svc.seq, r.svc.place = "m2", nil, 0, native.SessionPlace{} })
	}
	playsMail(t, "the mailbox moves before two minutes are over", func(t *testing.T, r *mailRig) {
		refusesOne(r)
		moves(r)
		after(15 * time.Minute)
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 0 {
			t.Errorf("the host hears %+v, and the mailbox of the refused message is gone", still)
		}
	})
	isGone := func(r *mailRig) {
		refusesOne(r)
		r.breaks()
		after(15 * time.Minute)
	}
	playsMail(t, "the next connection's page goes past the message without it", func(t *testing.T, r *mailRig) {
		isGone(r)
		if heard := r.host.hears(nativeclient.WordMailStill, nativeclient.WordMailMoves); len(heard) != 0 {
			t.Errorf("the host hears %+v, and the refusal is over", heard)
		}
	})
	playsMail(t, "the break takes the answer with it, and more messages come", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(i *mailItem) *nativeclient.Answer {
			if i.Text == "refused" {
				return &nativeclient.Never
			}
			return &nativeclient.Handled
		})
		r.signedIn(topicOne)
		r.svc.stores("refused")
		after(2*lag + 10*time.Millisecond)
		r.breaks()
		if p := r.svc.state().parcels[0]; !p.refused {
			t.Fatal("the service has not taken the refusal before the break")
		}
		want := []string{"refused"}
		for i := range 10 {
			after(time.Minute)
			want = append(want, fmt.Sprint("m", i))
			r.svc.stores(want[i+1])
		}
		after(time.Second)
		r.host.got(want...)
		r.svc.placeIs(11)
		if heard := r.host.hears(nativeclient.WordMailStill, nativeclient.WordMailMoves); len(heard) != 0 {
			t.Errorf("the host hears %+v, and ten messages have come since the refusal", heard)
		}
	})
	playsMail(t, "after such a refusal the mail really stands still", func(t *testing.T, r *mailRig) {
		isGone(r)
		r.svc.treats(loses(native.SessionCallVerbMail))
		r.svc.with(func() { r.svc.liveDead = true })
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		r.svc.stores("two")
		after(6 * time.Minute)
		since := r.svc.nth(native.SessionCallVerbMail, reads+1).At
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to mail")
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
	})
	playsMail(t, "each connection's first page ends before the message", func(t *testing.T, r *mailRig) {
		never := nativeclient.Never
		r.host.answersWith(func(i *mailItem) *nativeclient.Answer {
			if i.Text == "open" {
				return nil
			}
			return &never
		})
		r.svc.pageMost = 1
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbRefuse}
		})
		r.svc.stores("open")
		r.svc.stores("refused")
		after(time.Second)
		since := r.svc.nth(native.SessionCallVerbRefuse, 1).At
		r.changesConnections(50*time.Second, 4*time.Minute)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to refuse")
	})
	playsMail(t, "the refusal itself hears of the new mailbox", func(t *testing.T, r *mailRig) {
		never := nativeclient.Never
		r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &never })
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			if q.Verb != native.SessionCallVerbRefuse || n > 1 {
				return nil
			}
			r.svc.store, r.svc.parcels, r.svc.seq, r.svc.place = "m2", nil, 0, native.SessionPlace{}
			return &mailTreatment{answer: elsewhere}
		})
		r.svc.stores("one")
		after(15 * time.Minute)
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 0 {
			t.Errorf("the host hears %+v, and the refusal was answered", still)
		}
	})
	playsMail(t, "the mailbox moves later, and no read is answered at first", func(t *testing.T, r *mailRig) {
		since := refusesOne(r)
		after(150 * time.Second)
		r.svc.treats(loses(native.SessionCallVerbRefuse, native.SessionCallVerbMail))
		moves(r)
		after(90 * time.Second)
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to refuse")
		if n := len(r.host.hears(nativeclient.WordMailMoves)); n != 0 {
			t.Errorf("the host hears %d times that the mail moves, and no page of the new mailbox has come", n)
		}
		from := time.Now()
		r.svc.treats(loses(native.SessionCallVerbRefuse))
		after(time.Minute)
		r.hasMoved(from)
	})
}

func TestSessionMail_HB7_AnotherMailboxThatIsTheNamedOneIsNoAnswer(t *testing.T) {
	t.Parallel()
	for verb, says := range map[string]nativeclient.Answer{
		native.SessionCallVerbReceipt: nativeclient.Handled,
		native.SessionCallVerbRefuse:  nativeclient.Never,
		native.SessionCallVerbMail:    nativeclient.Handled,
	} {
		playsMail(t, "for each "+verb, func(t *testing.T, r *mailRig) {
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &says })
			r.signedIn(topicOne)
			r.svc.with(func() { r.svc.liveDead = verb == native.SessionCallVerbMail })
			var first time.Time
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb != verb || !namesAMailbox(q) {
					return nil
				}
				if first.IsZero() {
					first = q.At
				}
				return &mailTreatment{answer: hearsItsOwn}
			})
			r.svc.stores("one")
			after(10 * time.Minute)
			r.isStill(first, first.Add(2*time.Minute+time.Second), "an answer to "+verb)
			from := time.Now()
			r.svc.treats(nil)
			after(time.Minute)
			r.hasMoved(from)
			r.host.got("one")
			r.svc.placeIs(1)
		})
	}
}

func TestSessionMail_RD3_AReadWhoseAnswerIsOfAnotherMailboxStandsStill(t *testing.T) {
	t.Parallel()
	namesNone := func(q mailRequest) bool { return q.Verb == native.SessionCallVerbMail && q.mail.MailboxID == "" }
	for name, run := range map[string]struct {
		signedIn bool
		wrong    func(q mailRequest) bool
		answer   func(s *readService, q mailRequest) []byte
	}{
		"it named none, and hears of another": {false, namesNone, func(_ *readService, q mailRequest) []byte { return elsewhere(q) }},
		"its page is of another": {true, func(q mailRequest) bool { return q.Verb == native.SessionCallVerbMail && !namesNone(q) }, func(s *readService, q mailRequest) []byte {
			page := s.page(q.mail)
			page.MailboxID = "m2"
			return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: page}))
		}},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.hasList(topicOne)
			if run.signedIn {
				r.start()
				after(2 * time.Second)
			}
			since, calls := time.Now(), 0
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if !run.wrong(q) {
					return nil
				}
				if calls++; calls == 1 && run.signedIn {
					since = q.At
				}
				answer := run.answer(r.svc, q)
				return &mailTreatment{answer: func(mailRequest) []byte { return answer }}
			})
			r.svc.with(func() { r.svc.liveDead = true })
			if run.signedIn {
				r.svc.stores("one")
			} else {
				r.start()
			}
			after(10 * time.Minute)
			r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to mail")
			if calls < 10 || calls > growingCalls {
				t.Errorf("%d reads go in ten minutes, want them with growing pauses", calls)
			}
			if !run.signedIn {
				r.svc.stores("one")
			}
			from := time.Now()
			r.svc.treats(nil)
			after(time.Minute)
			r.hasMoved(from)
			r.host.got("one")
			r.svc.placeIs(1)
		})
	}
}
