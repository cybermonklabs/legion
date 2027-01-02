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

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func (r *mailRig) hasAnotherLog() {
	r.svc.with(func() {
		l := *r.svc.list
		r.svc.log, l.LogID = "l2", "l2"
		r.svc.list = &l
	})
}

func (r *mailRig) endsWithin(bound time.Duration, forGood bool) *mailEnd {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	r.t.Cleanup(cancel)
	return r.ends(ctx, forGood)
}

func (e *mailEnd) confirmsFirst(place uint64, bound time.Duration) {
	e.r.t.Helper()
	e.r.svc.placeIs(place)
	e.confirmsIn(mySession, place, bound)
}

func (e *mailEnd) confirmsIn(session string, place uint64, bound time.Duration) {
	e.r.t.Helper()
	if d := e.lasts(); d > bound {
		e.r.t.Errorf("the end lasts %s, want no more than %s", d, bound)
	}
	var confirmed, ended time.Time
	for _, q := range e.r.svc.state().requests {
		switch {
		case q.Verb == native.SessionCallVerbReceipt && q.receipt.Places[session].Seq == place:
			confirmed = q.At
		case (q.list.End != "" || q.beat.End != "") && ended.IsZero():
			ended = q.At
		}
	}
	if confirmed.IsZero() || ended.IsZero() || !confirmed.Before(ended) {
		e.r.t.Errorf("the last receipt for %d goes at %s and the first end at %s, want the receipt before it", place, confirmed, ended)
	}
}

func handledAway(r *mailRig, texts ...string) {
	r.config.Times.Redial, r.config.Times.HeartbeatMost = 50*time.Millisecond, 50*time.Millisecond
	r.host.answersWith(nil)
	r.signedIn(topicOne)
	for _, text := range texts {
		r.svc.stores(text)
	}
	after(time.Second)
	r.host.got(texts...)
	r.svc.roles.lose(errors.New("the network is away"))
	for n := range texts {
		r.host.nth(n + 1).answer(nativeclient.Handled)
	}
	after(time.Second)
	r.svc.placeIs(0)
}

func TestSessionMail_EN7_TheReceiptGoesBesideTheSignInForAnotherLog(t *testing.T) {
	t.Parallel()
	const isLost = "no answer"
	plays := func(answer string, texts []string, isLate bool) func(t *testing.T, r *mailRig, forGood bool, _ []string) {
		return func(t *testing.T, r *mailRig, forGood bool, _ []string) {
			handledAway(r, texts...)
			r.hasAnotherLog()
			r.svc.with(func() { r.svc.pageMost = 1 })
			begun := time.Now()
			signsIn := func() bool {
				return slices.ContainsFunc(r.svc.sent(native.SessionCallVerbList), func(q mailRequest) bool { return q.list.Start && !q.At.Before(begun) })
			}
			isOut := false
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				switch {
				case q.Verb == native.SessionCallVerbMail && !isOut && isLate:
					return &mailTreatment{answerDelay: 3 * lag}
				case q.Verb == native.SessionCallVerbMail && !isOut:
					return &mailTreatment{answerDelay: lag / 2}
				case q.Verb != native.SessionCallVerbList || !q.list.Start:
					return nil
				}
				isOut = true
				switch answer {
				case native.SessionListStatusStored:
					return r.svc.says(answer, func(a *native.SessionListResult) { a.List.LogID = "l2" })
				case isLost:
					return &mailTreatment{loseAnswer: true}
				}
				return nil
			})
			r.connectsAgain()
			for range 20 {
				if !signsIn() {
					after(lag)
				}
			}
			if !signsIn() {
				t.Fatal("no sign-in goes for the other log")
			}
			reads := slices.DeleteFunc(r.svc.sent(native.SessionCallVerbMail), func(q mailRequest) bool { return q.At.Before(begun) })
			if len(reads) != 1 {
				t.Fatalf("%d reads go before the sign-in, want the one whose page is dropped", len(reads))
			}
			if came := reads[0].At.Add(2*lag + lag/2); !isLate {
				until(came.Add(lag / 10))
				if at := r.svc.nth(native.SessionCallVerbList, len(r.svc.sent(native.SessionCallVerbList))).At; !at.Before(came) || !time.Now().Before(at.Add(2*lag)) {
					t.Fatalf("the page comes at %s and the sign-in goes at %s, want the page between it and its answer", came, at)
				}
			}
			if n := len(slices.DeleteFunc(r.svc.sent(native.SessionCallVerbReceipt), func(q mailRequest) bool { return q.At.Before(begun) })); n != 0 {
				t.Fatalf("%d receipts go before the host's word, want none: the page is dropped", n)
			}
			e := r.endsWithin(20*time.Second, forGood)
			after(time.Minute)
			e.confirmsFirst(uint64(len(texts)), 20*time.Second)
			if again := len(slices.DeleteFunc(r.svc.sent(native.SessionCallVerbMail), func(q mailRequest) bool { return q.At.Before(e.began) })); !isLate && again != len(texts) {
				t.Errorf("%d reads go after the dropped page, want %d: the receipt waits until a page has shown each message", again, len(texts))
			}
		}
	}
	for which, texts := range map[string][]string{"the page has the message": {"one"}, "the page says more before the message": {"one", "two"}} {
		for when, isLate := range map[string]bool{"and is dropped before the word": false, "and comes after the word": true} {
			for _, answer := range []string{native.SessionListStatusStored, native.SessionListStatusChanged} {
				t.Run(which+" "+when+", "+answer, func(t *testing.T) {
					t.Parallel()
					eachEnd(t, plays(answer, texts, isLate))
				})
			}
			playsMail(t, which+" "+when+", "+isLost, func(t *testing.T, r *mailRig) { plays(isLost, texts, isLate)(t, r, true, nil) })
		}
	}
}

func TestSessionMail_EN8_TheEndWaitsForNoListUnderNewRightsIfNothingIsOwed(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		r.svc.placeIs(1)
		lists := len(r.svc.sent(native.SessionCallVerbList))
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbList || q.list.End != "" {
				return nil
			}
			return &mailTreatment{answerDelay: 5 * time.Second}
		})
		r.SetRights(rights("other"))
		after(3 * lag)
		if n := len(r.svc.sent(native.SessionCallVerbList)); n != lists+1 {
			t.Fatalf("%d lists go under the new rights, want one", n-lists)
		}
		e := r.endsWithin(20*time.Second, forGood)
		after(30 * time.Second)
		if d := e.lasts(); d > time.Second {
			t.Errorf("the end lasts %s, want it without the answer to the list: nothing is owed", d)
		}
		e.judge(last...)
	})
}

func TestSessionMail_EN8_OnlyAStoredListUnderNewRightsBringsTheReceiptBeforeTheEnd(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{"stored": native.SessionListStatusStored, "changed": native.SessionListStatusChanged, "lost": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, _ []string) {
				handledAway(r, "one")
				lists := len(r.svc.sent(native.SessionCallVerbList))
				r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
					switch {
					case q.Verb != native.SessionCallVerbList || q.list.End != "":
						return nil
					case answer == "":
						return &mailTreatment{loseAnswer: true}
					}
					treatment := r.svc.says(answer, func(a *native.SessionListResult) {
						if answer == native.SessionListStatusChanged {
							a.ContextID = rights("nobody").Context
						}
					})
					treatment.answerDelay = time.Second
					return treatment
				})
				r.SetRights(rights("other"))
				r.connectsAgain()
				for range 20 {
					if len(r.svc.sent(native.SessionCallVerbList)) == lists {
						after(lag)
					}
				}
				if n := len(r.svc.sent(native.SessionCallVerbList)) - lists; n != 1 {
					t.Fatalf("%d lists go under the new rights, want one", n)
				}
				e := r.endsWithin(20*time.Second, forGood)
				after(time.Minute)
				if answer == native.SessionListStatusStored {
					e.confirmsFirst(1, 20*time.Second)
					var calls []string
					for _, q := range r.callsOfTheMail(e.began) {
						if q.Verb != native.SessionCallVerbList {
							calls = append(calls, q.Verb)
						}
					}
					if !slices.Equal(calls, []string{native.SessionCallVerbMail, native.SessionCallVerbReceipt}) {
						t.Errorf("after the list is stored %v go, want one read and the receipt", calls)
					}
				}
				if forGood && !slices.ContainsFunc(r.svc.sent(native.SessionCallVerbList), func(q mailRequest) bool { return q.list.End != "" }) {
					t.Error("the session ends for good, and its list never ends")
				}
				if answer == native.SessionListStatusStored {
					return
				}
				if d := e.lasts(); d > 20*time.Second {
					t.Errorf("the end lasts %s, want it within its 20s", d)
				}
				if n := len(slices.DeleteFunc(r.svc.sent(native.HeartbeatVerb), func(q mailRequest) bool { return q.beat.End == "" })); n == 0 {
					t.Error("no goodbye goes")
				}
			})
		})
	}
}

func TestSessionMail_EN9_ARefusedGoodbyeGoesOnce(t *testing.T) {
	t.Parallel()
	for name, isOpen := range map[string]bool{"no heartbeat is open": false, "a heartbeat is open": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, last []string) {
				r.svc.treats(func(q mailRequest, n int) *mailTreatment {
					switch {
					case q.Verb != native.HeartbeatVerb:
						return nil
					case q.beat.End != "":
						return &mailTreatment{answer: malformed}
					case isOpen && n == 2:
						return &mailTreatment{delay: 2 * time.Second}
					}
					return nil
				})
				r.signedIn(topicOne)
				r.svc.stores("one")
				after(time.Second)
				r.svc.placeIs(1)
				for range 2000 {
					if isOpen && len(r.svc.sent(native.HeartbeatVerb)) < 2 {
						after(lag)
					}
				}
				began := time.Now()
				e := r.endsWithin(20*time.Second, forGood)
				after(time.Minute)
				if d := e.lasts(); d > 3*time.Second {
					t.Errorf("the end lasts %s, want it over with the answers", d)
				}
				byes := slices.DeleteFunc(r.svc.sent(native.HeartbeatVerb), func(q mailRequest) bool { return q.beat.End == "" || q.At.Before(began) })
				if len(byes) != 1 {
					t.Errorf("the refused goodbye goes %d times, want once", len(byes))
				}
				said := slices.DeleteFunc(r.logs.lines("WARN"), func(line string) bool {
					return !strings.Contains(line, "goodbye") || !strings.Contains(line, string(native.HeartbeatRefusalBadRequest))
				})
				if len(said) != 1 {
					t.Errorf("the log names the refusal in %q, want one line with its reason", said)
				}
			})
		})
	}
}

func TestSessionMail_LO20_AHandledMessageIsConfirmedAfterAnotherLogResetsTheReading(t *testing.T) {
	t.Parallel()
	const mail, list = native.SessionCallVerbMail, native.SessionCallVerbList
	for when, verb := range map[string]string{"the sign-in has no answer yet": list, "the page has not come yet": mail} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, _ []string) {
				handledAway(r, "one")
				r.hasAnotherLog()
				r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
					if q.Verb != mail && (q.Verb != list || q.list.End != "") {
						return nil
					}
					return &mailTreatment{answerDelay: 2 * time.Second}
				})
				began := time.Now()
				isOut := func() bool {
					signsIn := time.Time{}
					for _, q := range r.callsOfTheMail(began) {
						if q.Verb == list && signsIn.IsZero() {
							signsIn = q.At
						}
						if q.Verb == verb && !signsIn.IsZero() && (verb == list || q.At.After(signsIn)) {
							return true
						}
					}
					return false
				}
				r.connectsAgain()
				for range 200 {
					if !isOut() {
						after(lag)
					}
				}
				if !isOut() {
					t.Fatalf("no %s goes for the other log: %s", verb, r.logs)
				}
				after(lag)
				r.svc.placeIs(0)
				e := r.endsWithin(20*time.Second, forGood)
				after(time.Minute)
				e.confirmsFirst(1, 20*time.Second)
			})
		})
	}
}

func TestSessionMail_RC23_TheEndConfirmsTheSecondPageBesideASlowReceipt(t *testing.T) {
	t.Parallel()
	for name, session := range map[string]string{"the own mailbox": mySession, "a replaced session's mailbox": replacedA} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, _ []string) {
				r.config.Times.Redial, r.config.Times.HeartbeatMost = 50*time.Millisecond, 50*time.Millisecond
				place := func(q mailRequest) uint64 { return q.receipt.Places[session].Seq }
				confirmed := func() (at uint64) {
					r.svc.with(func() {
						if at = r.svc.place.Seq; session == replacedA {
							at = r.svc.inherited[replacedA].place.Seq
						}
					})
					return at
				}
				if session == replacedA {
					r.host.disk.Replaced = []nativeclient.ReplacedSession{{Session: replacedA}}
					r.svc.replaced = map[string]native.SessionReplaced{replacedA: replacedWord(native.SessionReplacedStatusTaken)}
					r.svc.inherits(replacedA, inheritedTexts(16)...)
				}
				r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
					switch {
					case q.Verb != native.SessionCallVerbReceipt:
						return nil
					case q.Conn == 1:
						return &mailTreatment{loseRequest: true}
					}
					return &mailTreatment{answerDelay: time.Second}
				})
				r.hasList(topicOne)
				r.start()
				after(time.Second)
				if session == mySession {
					for i := range 16 {
						r.svc.stores(fmt.Sprint("m", i))
					}
				}
				isSent := func() bool {
					return slices.ContainsFunc(r.svc.sent(native.SessionCallVerbReceipt), func(q mailRequest) bool { return place(q) == 16 })
				}
				for range 30 {
					if !isSent() {
						after(time.Second)
					}
				}
				if !isSent() || confirmed() != 0 {
					t.Fatalf("a receipt for 16 goes on the first connection: %t, and the service has the place %d, want one without an answer", isSent(), confirmed())
				}
				after(lag)
				r.svc.with(func() { r.svc.pageMost = 8 })
				r.breaks()
				after(20 * time.Millisecond)
				e := r.endsWithin(5*time.Second, forGood)
				after(30 * time.Second)
				e.confirmsIn(session, 16, 5*time.Second)
				if at := confirmed(); at != 16 {
					t.Errorf("the service has the place %d, want 16: the next program gets the rest again", at)
				}
				var paged, freed time.Time
				for _, q := range r.svc.state().requests {
					switch {
					case q.Conn == 1:
					case q.Verb == native.SessionCallVerbMail && freed.IsZero():
						paged = q.At.Add(2 * lag)
					case q.Verb == native.SessionCallVerbReceipt && place(q) == 8 && freed.IsZero():
						freed = q.At.Add(2*lag + time.Second)
					case q.Verb == native.SessionCallVerbReceipt && place(q) == 16:
						if freed.IsZero() || !paged.Before(freed) {
							t.Fatalf("the second page comes at %s and the receipt for 8 is answered at %s, want the page first", paged, freed)
						}
						if q.At.After(freed.Add(lag)) {
							t.Errorf("the receipt for 16 goes %s after the answer to the one for 8, want it at once", q.At.Sub(freed))
						}
						return
					}
				}
				t.Errorf("no receipt for 16 goes on the second connection: %s", r.logs)
			})
		})
	}
}

func TestSessionMail_HB14_ATopicThatWaitsHoldsNoMailAndNoReceipt(t *testing.T) {
	t.Parallel()
	const begins = 30 * time.Second
	stores := []time.Duration{time.Minute, 5 * time.Minute, 9 * time.Minute, 14 * time.Minute}
	plays := func(t *testing.T, topics []string, wait time.Duration) (took []time.Duration) {
		t.Helper()
		synctest.Test(t, func(t *testing.T) {
			r := newMailRig(t)
			r.svc.later = map[string]time.Duration{}
			for _, topic := range topics {
				r.svc.later[topic] = wait
			}
			r.signedIn(topicOne)
			r.svc.with(func() { r.svc.liveDead = true })
			after(begins)
			begun := time.Now()
			for _, topic := range topics {
				r.wishes(topic, false)
			}
			stored := []time.Time{}
			for i, at := range stores {
				until(begun.Add(at))
				stored = append(stored, time.Now())
				r.svc.stores(fmt.Sprint("m", i))
			}
			until(begun.Add(17 * time.Minute))
			r.host.got("m0", "m1", "m2", "m3")
			for i, at := range stored {
				took = append(took, r.host.nth(i+1).At.Sub(at))
			}
			if lists := len(r.svc.sent(native.SessionCallVerbList)); len(topics) > 0 && lists < 100 {
				t.Errorf("%d lists go, want one after each wait that the service names", lists)
			}
		})
		return took
	}
	alone := plays(t, nil, 0)
	for name, took := range map[string][]time.Duration{
		"one topic and a second":        plays(t, []string{topicTwo}, time.Second),
		"three topics and five seconds": plays(t, []string{topicTwo, topicThree, "notifications.acme.four"}, 5*time.Second),
	} {
		for i := range took {
			if took[i] > alone[i]+10*time.Second {
				t.Errorf("%s: a lost message reaches the host after %s, and without the topics after %s: want no more than 10s between them", name, took, alone)
				break
			}
		}
	}
	for _, topics := range [][]string{{topicTwo}, {topicTwo, topicThree, "notifications.acme.four"}} {
		playsMail(t, fmt.Sprintf("%d topics, and the reads bring nothing", len(topics)), func(t *testing.T, r *mailRig) {
			for _, topic := range topics {
				r.svc.later[topic] = time.Second
			}
			r.signedIn(topicOne)
			r.host.answersWith(nil)
			for i := range 5 {
				r.svc.stores(fmt.Sprint("m", i))
			}
			after(time.Second)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb != native.SessionCallVerbMail {
					return nil
				}
				return &mailTreatment{answer: func(q mailRequest) []byte {
					at := q.mail.After[mySession]
					return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: &native.SessionMailPage{
						MailboxID: r.svc.store, LogID: r.svc.log, Through: map[string]native.SessionPlace{mySession: {Seq: at, LogID: r.svc.log, LogSeq: 10 * at}},
					}}))
				}}
			})
			r.svc.with(func() { r.svc.liveDead = true })
			r.svc.stores("lost")
			for _, topic := range topics {
				r.wishes(topic, false)
			}
			for n := range 5 {
				after(3 * time.Minute)
				due := time.Now()
				r.host.nth(n + 1).answer(nativeclient.Handled)
				after(time.Minute)
				i := slices.IndexFunc(r.callsOfTheMail(due), func(q mailRequest) bool { return q.Verb == native.SessionCallVerbReceipt })
				if i < 0 {
					t.Fatalf("no receipt goes in the minute after message %d is handled", n+1)
				}
				if d := r.callsOfTheMail(due)[i].At.Sub(due); d > 10*time.Second {
					t.Errorf("the receipt for message %d goes after %s, want it within 10s", n+1, d)
				}
			}
			r.svc.placeIs(5)
		})
	}
}

func TestSessionMail_HB17_AnotherLogBesideAnUnansweredListHoldsTheMailWithAWord(t *testing.T) {
	t.Parallel()
	playsMail(t, "another program changed the list five minutes before", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbList}
		})
		r.anotherProgramStores(topicTwo)
		var texts []string
		for i := range 5 {
			after(time.Minute)
			texts = append(texts, fmt.Sprint("m", i))
			r.svc.stores(texts[i])
		}
		after(time.Second)
		r.host.got(texts...)
		if heard := r.host.hears(nativeclient.WordMailStill); len(heard) != 0 {
			t.Fatalf("the host hears %+v, and the mail goes on", heard)
		}
		r.hasAnotherLog()
		beats := len(r.svc.sent(native.HeartbeatVerb))
		after(2 * time.Minute)
		named := r.svc.nth(native.HeartbeatVerb, beats+1).At
		r.svc.stores("held")
		until(named.Add(10 * time.Minute))
		r.host.got(texts...)
		still := r.host.hears(nativeclient.WordMailStill)
		if len(still) != 1 || still[0].At.Before(named.Add(2*time.Minute)) || still[0].At.After(named.Add(2*time.Minute+45*time.Second)) {
			t.Fatalf("the host hears %+v, want once that the mail stands still, two minutes after %s", still, named)
		}
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
		r.host.got(append(texts, "held")...)
	})
}

func TestSessionMail_HB18_ARefusedHeartbeatGoesAgainAfterHalfAMinute(t *testing.T) {
	t.Parallel()
	playsMail(t, "the service names five minutes", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		held := r.svc.roles.leaseOf(reviewer).epoch
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.HeartbeatVerb {
				return nil
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				return must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: q.id, Refusal: &native.HeartbeatRefusal{
					Code: native.HeartbeatRefusalUnavailable, RetryAfterMs: uint64((5 * time.Minute).Milliseconds()),
				}}))
			}}
		})
		begun := time.Now()
		after(20 * time.Minute)
		beats := slices.DeleteFunc(r.svc.sent(native.HeartbeatVerb), func(q mailRequest) bool { return q.At.Before(begun) })
		if len(beats) < 30 {
			t.Fatalf("%d heartbeats go in 20 minutes, want one about every half a minute", len(beats))
		}
		for i, q := range beats[1:] {
			if d := q.At.Sub(beats[i].At); d < 30*time.Second || d > 38*time.Second {
				t.Errorf("heartbeat %d goes %s after the one that was refused, want it after 30s and up to a quarter more", i+2, d)
			}
		}
		if l := r.svc.roles.leaseOf(reviewer); l.session != mySession || l.epoch != held {
			t.Errorf("the role is held by %s at epoch %d, want by the session at %d", l.session, l.epoch, held)
		}
		if heard := r.host.hears(nativeclient.WordLost); len(heard) != 0 {
			t.Errorf("the host hears %+v, want the role kept", heard)
		}
	}, reviewer)
}

func (r *mailRig) pausesOfTheLists(begun time.Time, save time.Duration) (pauses []time.Duration) {
	r.t.Helper()
	const first, each, silence = 6, 2, 45 * time.Second
	steps := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
	beats := r.svc.sent(native.HeartbeatVerb)
	var last, rowBegan time.Time
	row := 0
	for _, q := range r.callsOfTheMail(begun) {
		if q.Verb != native.SessionCallVerbList {
			continue
		}
		d, apart := q.At.Sub(last), save+4*lag
		if len(pauses) > 0 {
			apart += steps[min(len(pauses)-1, 3)] / 4
		}
		switch {
		case last.IsZero() || d > silence:
			pauses, row, rowBegan = nil, 0, q.At
		case d > apart:
			if want := steps[min(len(pauses), 3)]; d < want {
				r.t.Fatalf("%s after the start a list goes after %s, want pause %d of its row no shorter than %s: %v", q.At.Sub(begun), d, len(pauses)+1, want, pauses)
			}
			pauses, row, rowBegan = append(pauses, d), 0, q.At
		}
		most := each
		if len(pauses) == 0 {
			most = first
		}
		for _, beat := range beats {
			if len(pauses) > 0 && !beat.At.Before(rowBegan.Add(-3*lag)) && !beat.At.After(q.At) {
				most += each
			}
		}
		if row++; row > most {
			r.t.Fatalf("%s after the start %d lists have gone at once after the pauses %v, want at most %d", q.At.Sub(begun), row, pauses, most)
		}
		last = q.At
	}
	if last.IsZero() {
		r.t.Fatal("no list goes")
	}
	return pauses
}

func (r *mailRig) listsGoWithGrowingPauses(begun time.Time, save time.Duration) {
	r.t.Helper()
	pauses := r.pausesOfTheLists(begun, save)
	sum := time.Duration(0)
	for _, d := range pauses {
		sum += d
	}
	if sum < 9*time.Minute || len(pauses) < 15 {
		r.t.Errorf("the row of lists has the pauses %v, want it to go on for ten minutes", pauses)
	}
}

func TestSessionMail_FO35_LowerListsAndStoredPartsInTurnGoWithGrowingPauses(t *testing.T) {
	t.Parallel()
	for _, save := range []time.Duration{0, 3 * time.Second} {
		playsMail(t, fmt.Sprintf("saves of %s", save), func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.host.saves = func(int) (time.Duration, error) { return save, nil }
			turn := uint64(0)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				switch {
				case q.Verb != native.SessionCallVerbList:
					return nil
				case len(q.list.Add) > 1:
					return &mailTreatment{answer: refuses(native.SessionCallRefusalListTooLarge, 0)}
				}
				turn++
				at, status := 5000-turn, native.SessionListStatusStored
				if turn%2 == 1 {
					status = native.SessionListStatusChanged
				}
				return r.svc.says(status, func(a *native.SessionListResult) {
					if a.List.ListSeq = at; status == native.SessionListStatusStored {
						a.List.Topics = append(a.List.Topics, q.list.Add...)
					}
				})
			})
			begun := time.Now()
			r.wishes(topicTwo, false)
			r.wishes(topicThree, false)
			after(12 * time.Minute)
			r.listsGoWithGrowingPauses(begun, save)
		})
	}
}

func (r *mailRig) pageUpTo(q mailRequest, at uint64) []byte {
	return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: &native.SessionMailPage{
		MailboxID: r.svc.store, LogID: r.svc.log, More: true, Through: map[string]native.SessionPlace{mySession: {Seq: at, LogID: r.svc.log, LogSeq: 10 * at}},
	}}))
}

func (r *mailRig) isToldOnce(from, to time.Time) {
	r.t.Helper()
	still, moves := r.host.hears(nativeclient.WordMailStill), r.host.hears(nativeclient.WordMailMoves)
	if len(still) != 1 || len(moves) != 0 || still[0].At.Before(from.Add(2*time.Minute)) || still[0].At.After(to.Add(2*time.Minute)) {
		r.t.Errorf("the host hears %+v and %+v, want once that the mail stands still, two minutes after the last page that went further, which came between %s and %s", still, moves, from, to)
	}
}

func TestSessionMail_HB16_MailThatStandsStillOverTwoServersIsToldOnce(t *testing.T) {
	t.Parallel()
	playsMail(t, "two mailboxes in turn", func(t *testing.T, r *mailRig) {
		const a, b = "m1", "m2"
		ends := map[string]uint64{a: 57, b: 23}
		r.hasList(topicOne)
		r.svc.with(func() { r.svc.seq = 60 })
		further := map[string]time.Time{}
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbMail {
				return nil
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				if q.mail.MailboxID != "" && q.mail.MailboxID != r.svc.store {
					return names(q, r.svc.store)
				}
				if further[r.svc.store].IsZero() {
					further[r.svc.store] = time.Now()
				}
				return r.pageUpTo(q, ends[r.svc.store])
			}}
		})
		r.start()
		for range 14 {
			after(50 * time.Second)
			r.svc.with(func() { r.svc.store = map[string]string{a: b, b: a}[r.svc.store] })
		}
		if further[a].IsZero() || further[b].IsZero() {
			t.Fatalf("the library reads in the mailboxes from %v on, want it in both", further)
		}
		r.isToldOnce(further[b], further[b].Add(3*time.Second))
		from := time.Now()
		r.svc.treats(nil)
		r.svc.with(func() { r.svc.store = a })
		r.svc.stores("at last")
		after(2 * time.Minute)
		if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 1 || moves[0].At.Before(from) {
			t.Errorf("the host hears %+v, want once that the mail moves", moves)
		}
		r.host.got("at last")
	})
	for _, keeps := range []bool{true, false} {
		playsMail(t, fmt.Sprintf("the last page is never answered, and the service keeps the place: %t", keeps), func(t *testing.T, r *mailRig) {
			const newest, step = 57, 20
			r.hasList(topicOne)
			r.svc.with(func() { r.svc.seq = newest })
			furthest, last := uint64(0), time.Time{}
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				switch q.Verb {
				case native.SessionCallVerbMail:
					at, isLater := q.mail.After[mySession]
					if !isLater {
						at = r.svc.place.Seq
					}
					if at += step; at > newest {
						return &mailTreatment{loseAnswer: true}
					}
					return &mailTreatment{answer: func(q mailRequest) []byte {
						if at > furthest {
							furthest, last = at, time.Now()
						}
						return r.pageUpTo(q, at)
					}}
				case native.SessionCallVerbReceipt:
					if !keeps {
						return &mailTreatment{answer: func(q mailRequest) []byte {
							return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: q.id, Result: &native.SessionPlaces{
								MailboxID: r.svc.store, LogID: r.svc.log, Places: map[string]native.SessionPlace{mySession: r.svc.at(r.svc.place)},
							}}))
						}}
					}
				}
				return nil
			})
			r.start()
			r.changesConnections(50*time.Second, 12*time.Minute)
			if furthest != 2*step {
				t.Fatalf("the pages reach %d, want %d", furthest, 2*step)
			}
			r.isToldOnce(last, last.Add(3*time.Second))
			from := time.Now()
			r.svc.treats(nil)
			r.svc.stores("at last")
			after(2 * time.Minute)
			if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 1 || moves[0].At.Before(from) {
				t.Errorf("the host hears %+v, want once that the mail moves", moves)
			}
			r.host.got("at last")
		})
	}
}

func TestSessionMail_GP11_AGapThatWasPutOffComesNoLaterThanTheReadThatWaitsWithIt(t *testing.T) {
	t.Parallel()
	playsMail(t, "the page takes 4.5 seconds", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 7), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
		r.svc.with(func() { r.svc.gaps = []native.SessionMailPageGap{gap} })
		r.breaks()
		after(10 * time.Second)
		r.host.got("one", "gap "+gap.GapID)
		var came time.Time
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbMail {
				return nil
			}
			if _, isLater := q.mail.After[mySession]; !isLater && came.IsZero() {
				came = q.At.Add(4500 * time.Millisecond)
			}
			return &mailTreatment{answerDelay: 4500*time.Millisecond - 2*lag}
		})
		off := time.Now()
		r.host.nth(1).answer(nativeclient.NotNow)
		r.host.nth(2).answer(nativeclient.NotNow)
		after(20 * time.Second)
		if came.Before(off.Add(5*time.Second)) || came.After(off.Add(12*time.Second)) {
			t.Fatalf("a read without a place is answered %s after the host put both off, want it about 9.5s after", came.Sub(off))
		}
		r.host.got("one", "gap "+gap.GapID, "gap "+gap.GapID, "one")
		if at := r.host.nth(3).At; at.After(came.Add(time.Millisecond)) {
			t.Errorf("the gap comes again %s after the page, want it no later than the page", at.Sub(came))
		}
	})
}

func listSays(result native.SessionListResult) *mailTreatment {
	return &mailTreatment{answer: func(q mailRequest) []byte {
		return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: q.id, Result: &result}))
	}}
}

func TestSessionMail_FO35_EachRowOfListsGoesWithGrowingPausesForTenMinutes(t *testing.T) {
	t.Parallel()
	const stored, changed, refused = native.SessionListStatusStored, native.SessionListStatusChanged, "the refusal no_list"
	names := func(n int) string { return fmt.Sprint("notifications.t", n) }
	takesOff := func(r *mailRig, status string, gone func(n int) string) func(q mailRequest, n int) *mailTreatment {
		n := 0
		return func(q mailRequest, _ int) *mailTreatment {
			n++
			topic := gone(n)
			return r.svc.says(status, func(a *native.SessionListResult) { a.List.TakenOff = map[string][]string{closedProject: {topic}} })
		}
	}
	same, another, two := func(int) string { return topicTwo }, names, func(n int) string { return names(n % 2) }
	overtaken := func(gone func(n int) string, hears func(r *mailRig, n int) *mailTreatment) func(r *mailRig) func(mailRequest, int) *mailTreatment {
		return func(r *mailRig) func(mailRequest, int) *mailTreatment {
			brings := takesOff(r, stored, gone)
			return func(q mailRequest, n int) *mailTreatment {
				if len(q.list.Saved) == 0 {
					return brings(q, n)
				}
				return hears(r, n)
			}
		}
	}
	hasNone := func(r *mailRig, _ int) *mailTreatment {
		return listSays(native.SessionListResult{Status: native.SessionListStatusNoList, LastWrite: r.svc.lastWrite})
	}
	for name, run := range map[string]struct {
		begins  func(r *mailRig)
		answers func(r *mailRig) func(q mailRequest, n int) *mailTreatment
	}{
		"ended to an ordinary list": {func(r *mailRig) { r.wishes(topicTwo, false) }, func(r *mailRig) func(mailRequest, int) *mailTreatment {
			return func(mailRequest, int) *mailTreatment {
				return listSays(native.SessionListResult{Status: native.SessionListStatusEnded})
			}
		}},
		"stored names the same removal again":    {nil, func(r *mailRig) func(mailRequest, int) *mailTreatment { return takesOff(r, stored, same) }},
		"stored names another removal each time": {nil, func(r *mailRig) func(mailRequest, int) *mailTreatment { return takesOff(r, stored, another) }},
		"changed names two removals in turn":     {nil, func(r *mailRig) func(mailRequest, int) *mailTreatment { return takesOff(r, changed, two) }},
		refused: {func(r *mailRig) { r.wishes(topicTwo, false) }, func(*mailRig) func(mailRequest, int) *mailTreatment {
			return func(mailRequest, int) *mailTreatment {
				return &mailTreatment{answer: refuses(native.SessionCallRefusalNoList, 0)}
			}
		}},
		"stored adds a topic each time": {nil, func(r *mailRig) func(mailRequest, int) *mailTreatment {
			return func(mailRequest, int) *mailTreatment {
				return r.svc.says(stored, func(a *native.SessionListResult) {
					a.List.Topics, a.Added = append(a.List.Topics, topicTwo), []string{topicTwo}
				})
			}
		}},
		"saved hears changed, and another list names another removal": {nil, overtaken(another, func(r *mailRig, n int) *mailTreatment {
			r.svc.log = map[string]string{"l1": "l2", "l2": "l1"}[r.svc.log]
			return r.svc.says(changed, func(a *native.SessionListResult) { a.List.TakenOff = map[string][]string{closedProject: {names(n)}} })
		})},
		"saved hears changed, and another list names the removal anew": {nil, overtaken(same, func(r *mailRig, _ int) *mailTreatment {
			r.svc.log = map[string]string{"l1": "l2", "l2": "l1"}[r.svc.log]
			return r.svc.says(changed, func(a *native.SessionListResult) { a.List.TakenOff = map[string][]string{closedProject: {topicTwo}} })
		})},
		"saved hears no_list, and another list names another removal":  {nil, overtaken(another, hasNone)},
		"saved hears no_list, and another list names the removal anew": {nil, overtaken(same, hasNone)},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			answers := run.answers(r)
			r.svc.treats(func(q mailRequest, n int) *mailTreatment {
				if q.Verb != native.SessionCallVerbList {
					return nil
				}
				return answers(q, n)
			})
			begun := time.Now()
			if run.begins != nil {
				run.begins(r)
			} else {
				r.svc.with(func() { r.svc.list.TakenOff = map[string][]string{closedProject: {topicTwo}} })
			}
			after(12 * time.Minute)
			if name != refused {
				r.listsGoWithGrowingPauses(begun, 0)
				return
			}
			if lists := len(slices.DeleteFunc(r.callsOfTheMail(begun), func(q mailRequest) bool { return q.Verb != native.SessionCallVerbList })); lists < 5 || lists > 12 {
				t.Errorf("%d lists go in 12 minutes, want one with each regular heartbeat", lists)
			}
		})
	}
}

func TestSessionMail_FO36_StoredAndNewRemovalsInTurnGoWithPauses(t *testing.T) {
	t.Parallel()
	const stored, changed = native.SessionListStatusStored, native.SessionListStatusChanged
	for where, at := range map[string]func(turn int) (string, uint64){
		"one log":          func(turn int) (string, uint64) { return "l1", 200 + uint64(turn) },
		"two logs in turn": func(turn int) (string, uint64) { return []string{"l1", "l2"}[turn%2], 200 + uint64(turn) },
	} {
		for _, first := range []string{stored, changed} {
			for _, save := range []time.Duration{0, 3 * time.Second} {
				playsMail(t, fmt.Sprintf("%s, %s first, saves of %s", where, first, save), func(t *testing.T, r *mailRig) {
					r.signedIn(topicOne)
					begun := time.Now()
					r.host.saves = func(int) (time.Duration, error) { return save, nil }
					r.svc.treats(storedAndRemovalsInTurn(first, at)(r))
					r.svc.with(func() { r.svc.list.TakenOff = map[string][]string{closedProject: {topicTwo}} })
					after(12 * time.Minute)
					r.pausesOfTheLists(begun, save)
				})
			}
		}
	}
}
