package nativeclient_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func playsSuccessor(t *testing.T, name string, play func(t *testing.T, r *mailRig)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) { play(t, newSuccessorRig(t)) })
	})
}

func (h *mailHost) mailOf(session string) (texts []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.items {
		if m := g.Item.Mail.Message; m != nil && m.Mail.Session == session {
			texts = append(texts, g.Text)
		}
	}
	return texts
}

func (h *mailHost) gaps() (gaps []native.SessionMailPageGap) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.items {
		if g.Item.Mail.Gap != nil {
			gaps = append(gaps, g.Item.Mail.Gap.Gap)
		}
	}
	return gaps
}

func (r *mailRig) answersEachAfter(d time.Duration) {
	r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
		time.AfterFunc(d, func() { g.answer(nativeclient.Handled) })
		return nil
	})
}

func (r *mailRig) hasGap(id int, kind, session, to string, since time.Time) native.SessionMailPageGap {
	g := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", id), Kind: kind, Session: session, MailboxID: "m1", Since: uint64(since.UnixMilli()), To: to}
	r.svc.with(func() { r.svc.gaps = append(r.svc.gaps, g) })
	return g
}

func TestSessionMail_SU24_OwnLiveMailWaitsForTheFirstPageOfTheReplacedMailbox(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "its first page takes three seconds", func(t *testing.T, r *mailRig) {
		r.start()
		after(10 * time.Second)
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		r.svc.inherits(replacedA, "of A 1", "of A 2")
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			if q.Verb != native.SessionCallVerbMail || n != reads+1 {
				return nil
			}
			time.AfterFunc(time.Second, func() {
				for _, text := range []string{"own 1", "own 2", "own 3"} {
					r.svc.stores(text)
				}
			})
			return &mailTreatment{answerDelay: 3 * time.Second}
		})
		after(2 * time.Minute)
		r.host.got("of A 1", "of A 2", "own 1", "own 2", "own 3")
		if q := r.svc.nth(native.SessionCallVerbMail, reads+2); q.mail.Reach != 3 {
			t.Errorf("the next read names %d as the highest number that it has heard of, want 3", q.mail.Reach)
		}
		r.svc.placeIs(3)
	})
}

func TestSessionMail_SU24_AllMailOfTheReplacedSessionComesBeforeWhatTheLibraryAlreadyHad(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "a hundred and fifty copies, and a page takes over a minute", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		var own []string
		for n := range 30 {
			own = append(own, fmt.Sprint("own ", n+1))
			r.svc.stores(own[n])
		}
		old := inheritedTexts(150)
		r.start()
		after(time.Second)
		r.host.got(own[:16]...)
		r.svc.inherits(replacedA, old...)
		after(2 * time.Minute)
		r.host.got(own[:16]...)
		r.answersEachAfter(12 * time.Second)
		for n := range 16 {
			r.host.nth(n + 1).answer(nativeclient.Handled)
		}
		began := time.Now()
		for len(r.host.mailOf(replacedA)) < 100 && time.Since(began) < time.Hour {
			r.svc.stores(fmt.Sprint("own ", len(own)+1))
			own = append(own, fmt.Sprint("own ", len(own)+1))
			after(5 * time.Second)
		}
		if d := time.Since(began); d < time.Minute {
			t.Fatalf("the host has the first page after %s, want a page that takes over a minute", d)
		}
		after(10 * time.Minute)
		r.host.got(slices.Concat(own[:16], old, own[16:])...)
	})
}

func TestSessionMail_SU8_TheMailOfALiveSessionComesOnceItIsGone(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		r.svc.replaced[replacedA] = replacedWord(native.SessionReplacedStatusLater)
		r.svc.stores("own 1")
		r.start()
		after(2 * time.Second)
		r.host.got("own 1")
		r.svc.stores("own 2")
		after(time.Second)
		r.host.got("own 1", "own 2")
		r.wishes(topicTwo, false)
		after(5 * time.Minute)
		r.svc.inherits(replacedA, "of A 1", "of A 2", "of A 3")
		after(2 * time.Minute)
		r.host.got("own 1", "own 2", "of A 1", "of A 2", "of A 3")
		if got, want := r.host.mailOf(replacedA), []string{"of A 1", "of A 2", "of A 3"}; !slices.Equal(got, want) {
			t.Errorf("%q come as mail of the replaced session, want %q", got, want)
		}
		r.names([]string{replacedA}, nil)
		_, news := r.host.stored()
		for _, n := range news {
			if len(n.Missing) != 0 || n.LeftOut != nil || slices.ContainsFunc(n.Replaced, func(s nativeclient.ReplacedSession) bool { return s.Answer != nativeclient.ReplacedLater }) {
				t.Errorf("the host is told %+v", n)
			}
		}
		for kind, n := range r.wordsHeard() {
			want := 0
			if kind == nativeclient.WordLastHandled {
				want = 1
			}
			if n != want {
				t.Errorf("the host hears the word %q %d times, want %d", kind, n, want)
			}
		}
	})
}

func TestSessionMail_SU13_AnAnswerThatSaysNothingEndsNoReplacedMailbox(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		r.answersEachAfter(time.Minute)
		old := inheritedTexts(60)
		r.svc.inherits(replacedA, old...)
		r.svc.stores("own 1")
		r.start()
		after(5 * time.Second)
		r.svc.with(func() { r.svc.unknown = 5 * time.Second })
		refused := 0
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbReceipt || refused == 2 {
				return nil
			}
			refused++
			return &mailTreatment{answer: tryAgain(5 * time.Second)}
		})
		after(2 * time.Minute)
		if got := len(r.host.texts()); got < 32 || got == 61 {
			t.Fatalf("two minutes on the host has %d messages, want some of the replaced mailbox still to come", got)
		}
		after(10 * time.Minute)
		r.host.got(append(slices.Clone(old), "own 1")...)
		if refused != 2 || len(r.svc.sent(native.HeartbeatVerb)) < 5 {
			t.Errorf("%d receipts are refused and %d heartbeats go out, want two and five or more", refused, len(r.svc.sent(native.HeartbeatVerb)))
		}
	})
}

func TestSessionMail_SU9_EachWordOnAnotherSessionReachesTheHost(t *testing.T) {
	t.Parallel()
	words := []string{native.SessionHandledElsewhereNo, native.SessionHandledElsewhereYes, native.SessionHandledElsewhereMaybe, "perhaps"}
	for _, isOwn := range []bool{false, true} {
		playsSuccessor(t, fmt.Sprint("in the own mailbox ", isOwn), func(t *testing.T, r *mailRig) {
			box := replacedA
			r.svc.inherits(replacedA, inheritedTexts(4)...)
			r.svc.with(func() {
				for n, word := range words {
					r.svc.inherited[replacedA].parcels[n].HandledElsewhere = word
				}
			})
			if isOwn {
				box = mySession
				r.svc.with(func() {
					copies := r.svc.inherited[replacedA].parcels
					r.svc.inherited = nil
					r.svc.treat = func(q mailRequest, n int) *mailTreatment {
						if q.Verb != native.SessionCallVerbMail || n != 1 {
							return nil
						}
						return &mailTreatment{answer: func(q mailRequest) []byte {
							p := r.svc.page(q.mail)
							for _, c := range copies {
								c.Session = mySession
								p.Copies = append(p.Copies, c)
							}
							p.Through[mySession] = native.SessionPlace{Seq: 4, LogID: "l1", LogSeq: 40}
							return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: p}))
						}}
					}
				})
			}
			r.start()
			after(5 * time.Second)
			r.host.got(inheritedTexts(4)...)
			for n, want := range []string{words[0], words[1], words[2], native.SessionHandledElsewhereMaybe} {
				m := r.host.nth(n + 1).Item.Mail.Message
				if m == nil || m.Mail.HandledElsewhere != want || m.Mail.Session != box {
					t.Errorf("message %d reaches the host as %+v, want the word %q in the mailbox of %s", n+1, m, want, box)
				}
			}
		})
	}
}

func TestSessionMail_SU15_AFinishedMailboxIsReadAgainAfterARestore(t *testing.T) {
	t.Parallel()
	for _, then := range []string{"the connection stays", "the connection breaks", "the program starts again"} {
		playsSuccessor(t, then, func(t *testing.T, r *mailRig) {
			restarts := then == "the program starts again"
			r.config.Times.Heartbeat = 20 * time.Minute
			r.svc.inherits(replacedA, "of A 1", "of A 2", "of A 3")
			r.start()
			after(24 * time.Hour)
			r.host.got("of A 1", "of A 2", "of A 3")
			if _, isRead := r.MailStatus().Mailboxes[replacedA]; isRead {
				t.Fatal("the library still reads the mailbox that is through")
			}
			if restarts {
				r.Close()
			}
			r.hasAnotherLog()
			r.svc.inherits(replacedA, "of A anew")
			r.svc.with(func() {
				b := r.svc.inherited[replacedA]
				b.place = native.SessionPlace{Seq: 1, LogID: "l2", LogSeq: 10}
				b.parcels = []native.SessionMailCopy{b.parcels[0], b.parcels[3], b.parcels[1], b.parcels[2]}
				for n := range b.parcels {
					c := &b.parcels[n]
					c.LogID, c.Seq, c.LogSeq = "l2", uint64(n+1), uint64(10*(n+1))
				}
			})
			if restarts {
				r.start()
			} else {
				r.host.starts()
			}
			if then == "the connection breaks" {
				r.breaks()
			}
			after(25 * time.Minute)
			r.host.got("of A 1", "of A 2", "of A 3", "of A anew")
			r.svc.with(func() {
				if at := r.svc.inherited[replacedA].place; at.Seq != 4 {
					t.Errorf("the service has the place %+v in the replaced mailbox, want 4", at)
				}
			})
		})
	}
}

func TestSessionMail_SU17_ACrashBeforeTheFirstAnswerLeavesNoMailBehind(t *testing.T) {
	t.Parallel()
	for _, hasEnded := range []bool{true, false} {
		playsSuccessor(t, fmt.Sprint("the replaced session has said its end ", hasEnded), func(t *testing.T, r *mailRig) {
			r.start()
			after(50 * time.Millisecond)
			r.Close()
			if disk, news := r.host.stored(); len(news) != 0 || !slices.Equal(disk.Replaced, []nativeclient.ReplacedSession{{Session: replacedA}}) {
				t.Fatalf("before the crash the host has stored %+v and %+v, want the name alone", disk.Replaced, news)
			}
			if !hasEnded {
				r.svc.replaced[replacedA] = replacedWord(native.SessionReplacedStatusLater)
			}
			comes := func() {
				r.svc.inherits(replacedA, "of A 1", "of A 2")
				r.svc.with(func() {
					r.svc.inherited[replacedA].parcels[0].HandledElsewhere = native.SessionHandledElsewhereMaybe
				})
			}
			if hasEnded {
				comes()
			}
			r.start()
			after(time.Minute)
			if !hasEnded {
				comes()
				after(2 * time.Minute)
			}
			r.names([]string{replacedA}, []string{replacedA}, []string{replacedA})
			r.host.got("of A 1", "of A 2")
			if m := r.host.nth(1).Item.Mail.Message.Mail; m.HandledElsewhere != native.SessionHandledElsewhereMaybe || m.Session != replacedA {
				t.Errorf("the message reaches the host as %+v, want one of the replaced session that may be a repeat", m)
			}
		})
	}
}

func TestSessionMail_SU19_EachMoveOfTheMailIsToldAgainAfterACrash(t *testing.T) {
	t.Parallel()
	for _, moves := range []int{1, 2} {
		playsMail(t, fmt.Sprint("moves ", moves), func(t *testing.T, r *mailRig) {
			r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
				if g.Item.Mail.Gap != nil {
					return nil
				}
				return &nativeclient.Handled
			})
			for _, text := range []string{"one", "two", "three"} {
				r.svc.stores(text)
			}
			r.svc.with(func() { r.svc.place = native.SessionPlace{Seq: 1, LogID: "l1", LogSeq: 10} })
			first := time.Now().Add(-time.Hour)
			want := []native.SessionMailPageGap{r.hasGap(1, native.SessionMailGapKindWentTo, mySession, otherSession, first)}
			if moves == 2 {
				want = append(want, r.hasGap(2, native.SessionMailGapKindWentTo, mySession, replacedB, first.Add(30*time.Minute)))
			}
			r.signedIn(topicOne)
			after(time.Second)
			if got := r.host.gaps(); !slices.Equal(got, want) {
				t.Fatalf("the host is told of %+v, want %+v", got, want)
			}
			if got := r.host.mailOf(mySession); !slices.Equal(got, []string{"two", "three"}) {
				t.Errorf("the host gets %q, want what lies after the session's own place", got)
			}
			r.Close()
			r.host.answersWith(handlesMail)
			r.start()
			after(time.Minute)
			if got := r.host.gaps()[moves:]; !slices.Equal(got, want) {
				t.Errorf("after the crash the host is told of %+v, want %+v again", got, want)
			}
			r.svc.with(func() {
				if len(r.svc.gaps) != 0 {
					t.Errorf("the service still has %+v, and the host has stored each", r.svc.gaps)
				}
			})
			r.svc.placeIs(3)
		})
	}
}

func TestSessionMail_SU21_WhatIsOpenIsNotGivenAgainWhenTheRecordsAreRestored(t *testing.T) {
	t.Parallel()
	for _, store := range []string{"m1", "m2"} {
		playsSuccessor(t, "the mailboxes are then "+store, func(t *testing.T, r *mailRig) {
			r.host.answersWith(nil)
			r.svc.inherits(replacedA, inheritedTexts(3)...)
			r.start()
			after(5 * time.Second)
			r.host.got(inheritedTexts(3)...)
			r.svc.inherits(replacedA, "of A 4", "of A 5")
			r.svc.with(func() {
				r.svc.store = store
				for n := range r.svc.inherited[replacedA].parcels {
					r.svc.inherited[replacedA].parcels[n].HandledElsewhere = native.SessionHandledElsewhereMaybe
				}
			})
			r.breaks()
			after(2 * time.Minute)
			r.host.got(inheritedTexts(5)...)
			for n := 4; n <= 5; n++ {
				if m := r.host.nth(n).Item.Mail.Message; m.Mail.HandledElsewhere != native.SessionHandledElsewhereMaybe {
					t.Errorf("message %d comes with the word %q, want %q", n, m.Mail.HandledElsewhere, native.SessionHandledElsewhereMaybe)
				}
			}
			for n := 1; n <= 5; n++ {
				r.host.nth(n).answer(nativeclient.Handled)
			}
			after(time.Minute)
			r.svc.with(func() {
				if at := r.svc.inherited[replacedA].place.Seq; at != 5 {
					t.Errorf("the service has the place %d in the replaced mailbox, want 5", at)
				}
			})
			r.host.got(inheritedTexts(5)...)
		})
	}
}

func TestSessionMail_SU25_UnknownReachesTheHostWithTheNameAndNoTime(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		const third = "01a2a80a-e8ad-7241-9081-00000000000d"
		unknown := replacedWord(native.SessionReplacedStatusUnknown)
		r.host.disk.Replaced = []nativeclient.ReplacedSession{{Session: replacedA}, {Session: replacedB}, {Session: third}}
		r.svc.replaced = map[string]native.SessionReplaced{replacedA: unknown, replacedB: unknown, third: unknown}
		r.start()
		after(10 * time.Minute)
		r.Close()
		r.start()
		after(10 * time.Minute)
		var told []nativeclient.ReplacedSession
		_, news := r.host.stored()
		for _, n := range news {
			told = append(told, n.Replaced...)
			if len(n.Missing) != 0 || n.Gap != nil {
				t.Errorf("the host is told of missing mail with a time of the library's: %+v, %+v", n.Missing, n.Gap)
			}
		}
		want := []nativeclient.ReplacedSession{{Session: replacedA, Answer: nativeclient.ReplacedUnknown}, {Session: replacedB, Answer: nativeclient.ReplacedUnknown}, {Session: third, Answer: nativeclient.ReplacedUnknown}}
		if !slices.Equal(told, want) {
			t.Errorf("the host is told of %+v, want %+v once", told, want)
		}
		r.host.got()
	})
}

func TestSessionMail_SU30_AMessageForTheReplacedSessionComesLiveInTheOwnMailbox(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		r.start()
		after(5 * time.Second)
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		subjects := []string{"notifications.agent.ACME." + replacedA, "notifications.agent." + replacedA, "notifications.dispatch.agent.ACME." + replacedA}
		for n, subject := range subjects {
			r.svc.stores(fmt.Sprint("for A ", n+1), func(c *native.SessionMailCopy) { c.OriginSubject = subject })
		}
		after(time.Second)
		r.host.got("for A 1", "for A 2", "for A 3")
		for n, subject := range subjects {
			if m := r.host.nth(n + 1).Item.Mail.Message.Mail; m.Session != mySession || m.OriginSubject != subject || m.HandledElsewhere != "" {
				t.Errorf("message %d reaches the host from the mailbox of %s, for %s, with the word %q, want the own mailbox, %s and no word", n+1, m.Session, m.OriginSubject, m.HandledElsewhere, subject)
			}
		}
		if n := len(r.svc.sent(native.SessionCallVerbMail)); n != reads || r.mailbox().CameLive != 3 {
			t.Errorf("%d more reads go out and %d messages come live, want none and three", n-reads, r.mailbox().CameLive)
		}
		after(time.Minute)
		r.svc.placeIs(3)
	})
}

func TestSessionMail_SU31_AnOldNameIsNamedAgainAfterARestore(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		r.config.Times.Heartbeat = time.Hour
		r.start()
		after(5 * 24 * time.Hour)
		lists := len(r.svc.sent(native.SessionCallVerbList))
		r.svc.with(func() {
			r.svc.names = true
			r.svc.replaced[replacedA] = native.SessionReplaced{Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: 20_000}
		})
		after(time.Hour + 2*time.Minute)
		r.svc.with(func() { r.svc.replaced[replacedA] = replacedWord(native.SessionReplacedStatusTaken) })
		after(30 * time.Second)
		all := r.svc.sent(native.SessionCallVerbList)[lists:]
		for n, q := range all {
			if n != 0 && (q.list.Start || !slices.Equal(q.list.Replaces, []string{replacedA}) || len(q.list.Add)+len(q.list.Remove) != 0) {
				t.Errorf("list %d is %+v, want one that asks for the name again and does nothing else", n+1, q.list)
			}
		}
		if len(all) < 2 || !all[0].list.Start || !slices.Equal(all[0].list.Replaces, []string{replacedA}) || len(all[0].list.Add)+len(all[0].list.Remove) != 0 {
			t.Errorf("the lists are %+v, want first a sign-in that names the replaced session and changes no topic", all)
		}
		r.svc.inherits(replacedA, "of A 1")
		after(time.Hour + 2*time.Minute)
		r.host.got("of A 1")
	})
}

func TestSessionMail_SU33_TheHostHearsOfItsFirstListOnlyOnceItIsStored(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			if q.Verb != native.SessionCallVerbList || n != 1 {
				return nil
			}
			return &mailTreatment{loseRequest: true}
		})
		hasStored := func() bool {
			_, news := r.host.stored()
			return slices.ContainsFunc(news, func(n nativeclient.SessionNews) bool { return n.List != nil })
		}
		r.start()
		after(4 * time.Second)
		if len(r.svc.sent(native.HeartbeatVerb)) == 0 || hasStored() {
			t.Error("the presence stands and no list is stored, and the host is given a list")
		}
		after(10 * time.Second)
		if !hasStored() {
			t.Fatal("the list is stored, and the host is given none")
		}
		ofChild := func(parent string) string {
			return "notifications.agent." + native.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(parent)) + "~child"
		}
		ofMine, ofA := ofChild(mySession), ofChild(replacedA)
		r.svc.stores("for my child", func(c *native.SessionMailCopy) { c.OriginSubject = ofMine })
		r.svc.stores("for its child, live", func(c *native.SessionMailCopy) { c.OriginSubject = ofA })
		after(time.Second)
		r.svc.inherits(replacedA, "for its child")
		r.svc.with(func() { r.svc.inherited[replacedA].parcels[0].OriginSubject = ofA })
		after(2 * time.Minute)
		r.host.got("for my child", "for its child, live", "for its child")
		for n, want := range []string{ofMine, ofA, ofA} {
			if got := r.host.nth(n + 1).Item.Mail.Message.Mail.OriginSubject; got != want {
				t.Errorf("reply %d reaches the host for %q, want %q", n+1, got, want)
			}
		}
	})
}

func TestSessionMail_SU36_AMoveOfTheReplacedMailIsToldOfThatSession(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{native.SessionMailGapKindWentTo, native.SessionMailGapKindWentBack} {
		playsSuccessor(t, kind, func(t *testing.T, r *mailRig) {
			r.svc.replaced[replacedA] = replacedWord(native.SessionReplacedStatusLater)
			r.start()
			after(5 * time.Second)
			r.host.answersWith(nil)
			g := r.hasGap(7, kind, replacedA, map[string]string{native.SessionMailGapKindWentTo: otherSession}[kind], time.Now())
			after(2 * time.Minute)
			receipts := len(r.svc.sent(native.SessionCallVerbReceipt))
			r.Close()
			r.host.answersWith(handlesMail)
			r.start()
			after(2 * time.Minute)
			if got, want := r.host.gaps(), []native.SessionMailPageGap{g, g}; !slices.Equal(got, want) {
				t.Errorf("the host is told of %+v, want %+v once before the restart and once after it", got, want)
			}
			var named []native.SessionGapID
			for n, q := range r.svc.sent(native.SessionCallVerbReceipt) {
				if len(q.receipt.Gaps) != 0 && n < receipts {
					t.Errorf("a receipt names %+v before the host has stored it", q.receipt.Gaps)
				}
				named = append(named, q.receipt.Gaps...)
			}
			if want := []native.SessionGapID{{Session: replacedA, GapID: g.GapID}}; !slices.Equal(named, want) {
				t.Errorf("the receipts name %+v, want %+v", named, want)
			}
		})
	}
}

func TestSessionMail_HB10_AHeartbeatNamesWhatTheHostHasInEachMailbox(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "later copies wait in the library", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.svc.inherits(replacedA, inheritedTexts(10)...)
		r.svc.inherits(replacedB, inheritedTexts(20)...)
		r.svc.with(func() {
			for n := range r.svc.inherited[replacedB].parcels {
				r.svc.inherited[replacedB].parcels[n].MessageID = messageID(uint64(n + 1))
			}
		})
		r.start()
		after(2 * time.Minute)
		if got, want := r.svc.last(native.HeartbeatVerb).beat.Mail.AtHost, map[string]uint64{replacedA: 10, replacedB: 6}; !maps.Equal(got, want) {
			t.Errorf("the heartbeat says %v, want %v", got, want)
		}
	})
	playsSuccessor(t, "more mailboxes than a heartbeat holds", func(t *testing.T, r *mailRig) {
		var others []string
		places := map[string]native.SessionPlace{mySession: {LogID: "l1"}}
		for n := range 70 {
			others = append(others, fmt.Sprintf("01a2a80a-e8ad-7241-9081-%012d", n))
			places[others[n]] = native.SessionPlace{LogID: "l1"}
		}
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			if q.Verb == native.SessionCallVerbReceipt {
				return &mailTreatment{answer: func(q mailRequest) []byte {
					maps.Copy(places, q.receipt.Places)
					return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: q.id, Result: &native.SessionPlaces{
						MailboxID: "m1", LogID: "l1", Places: maps.Clone(places),
					}}))
				}}
			}
			if q.Verb != native.SessionCallVerbMail || n > 2 {
				return nil
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				p := &native.SessionMailPage{MailboxID: "m1", LogID: "l1", Through: map[string]native.SessionPlace{}}
				some := others[:64]
				if n == 2 {
					some = others[64:]
				}
				p.MoreMailboxes = uint64(len(others) - len(some))
				for _, session := range slices.Concat(some, []string{mySession}) {
					c := r.svc.writes("of "+session, 1)
					c.Session, c.HandledElsewhere, c.MessageID = session, "no", fmt.Sprintf("%064s", strings.ReplaceAll(session, "-", ""))
					p.Through[session] = native.SessionPlace{Seq: 1, LogID: "l1", LogSeq: 10}
					if _, isRead := q.mail.After[session]; !isRead {
						p.Copies = append(p.Copies, c)
					}
				}
				if n == 1 {
					p.RetryAfterMs = 1000
				}
				return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: p}))
			}}
		})
		r.start()
		after(95 * time.Second)
		if n := len(r.host.texts()); n != 71 {
			t.Fatalf("the host has %d messages, want one of each of 71 mailboxes", n)
		}
		at := r.svc.nth(native.HeartbeatVerb, 2).beat.Mail.AtHost
		if len(at) != native.SessionMaxMailboxes || at[mySession] != 1 {
			t.Errorf("the heartbeat names %d mailboxes and %d in the own, want %d with the own one", len(at), at[mySession], native.SessionMaxMailboxes)
		}
	})
}

func TestSessionMail_RI7_ALostProjectOfTheReplacedSessionTakesNothingFromThisOne(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		r.svc.with(func() { r.svc.lists = 1 })
		r.hasList(topicOne)
		r.svc.inherits(replacedA, "of A 1", "of A 2", "")
		r.svc.with(func() {
			c := &r.svc.inherited[replacedA].parcels[2]
			*c = native.SessionMailCopy{
				Session: c.Session, Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq, ListSeq: c.ListSeq, MessageID: c.MessageID,
				Kind: native.SessionMailCopyKindProjectRemoved, HandledElsewhere: c.HandledElsewhere, FirstAt: c.FirstAt, OriginProject: "ACME",
			}
		})
		r.svc.stores("own 1")
		r.start()
		after(10 * time.Second)
		r.svc.stores("own 2")
		after(5 * time.Minute)
		r.host.got("of A 1", "of A 2", "own 1", "own 2")
		r.svc.with(func() {
			if at := r.svc.inherited[replacedA].place.Seq; at != 3 {
				t.Errorf("the service has the place %d in the replaced mailbox, want 3", at)
			}
		})
		if words := r.host.hears(nativeclient.WordProjectGone, nativeclient.WordRightsWanted); len(words) != 0 {
			t.Errorf("the host hears %+v of a project that the other session lost", words)
		}
		if gone, missing := r.hearsOfProjects(); len(gone)+len(missing) != 0 {
			t.Errorf("the host is told of the projects %q and of %+v", gone, missing)
		}
	})
}

func TestSessionMail_CI3_TheEventsThatWaitComeAfterTheFollowHasEnded(t *testing.T) {
	t.Parallel()
	playsMail(t, "", func(t *testing.T, r *mailRig) {
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbRead {
				return nil
			}
			return &mailTreatment{delay: 3 * time.Second}
		})
		r.signedIn(topicOne, ciSubject)
		r.host.got()
		r.wishes(ciSubject, true)
		after(time.Second)
		r.svc.follows(topicOne)
		after(time.Minute)
		r.host.got("event 1", "event 2")
		for _, q := range r.svc.sent(native.SessionCallVerbRead) {
			if want := (native.SessionCopyPlace{MailboxID: "m1", Session: mySession, Seq: q.one.LogSeq / 10}); q.one.Copy == nil || *q.one.Copy != want {
				t.Errorf("the lookup of %d names the copy %+v, want %+v", q.one.LogSeq, q.one.Copy, want)
			}
		}
	})
}

type toldAtClose struct {
	nativeclient.Connection
	tell func()
}

func (c toldAtClose) Close() {
	c.tell()
	c.Connection.Close()
}

func TestSessionMail_RI14_TheMailComesOnceARefusedSignInIsLetIn(t *testing.T) {
	t.Parallel()
	playsMail(t, "", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		dial := r.config.Dial
		r.Close()
		var differs string
		var until time.Time
		var tries []time.Time
		atClose := func() {}
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			if now := time.Now(); now.Before(until) {
				tries = append(tries, now)
				return nil, fmt.Errorf("NATS lets the session not in: %w", &nativeclient.ListHeldError{Differs: differs})
			}
			conn, err := dial(ctx, rights, events)
			if err != nil {
				return nil, err
			}
			return toldAtClose{conn, func() { atClose() }}, nil
		}
		pausesAreRight := func() {
			t.Helper()
			if last := tries[len(tries)-1]; until.Sub(last) > 38*time.Second {
				t.Errorf("the last refused try goes out %s before the sign-in is let in, want half a minute and a quarter more at most", until.Sub(last))
			}
			for i := range tries[1:] {
				pause := min(30*time.Second, 5*time.Second<<min(i, 3))
				if d := tries[i+1].Sub(tries[i]); d < pause || d > pause*5/4 {
					t.Errorf("the session dials again %s after try %d, want %s and a quarter more at most", d, i+1, pause)
				}
			}
		}
		refused := func(reasons ...string) {
			t.Helper()
			words := r.host.hears(nativeclient.WordSignInRefused)
			if len(words) != len(reasons) {
				t.Fatalf("the host hears %+v of refused sign-ins, want the reasons %q", words, reasons)
			}
			for i, reason := range reasons {
				if want := (nativeclient.Word{Kind: nativeclient.WordSignInRefused, Reason: reason}); !reflect.DeepEqual(words[i].Word, want) {
					t.Errorf("the host hears %+v, want %+v", words[i].Word, want)
				}
			}
		}
		differs, until = "projects access", time.Now().Add(4*time.Minute)
		r.start()
		r.svc.with(func() { r.svc.liveDead = true })
		r.svc.stores("one")
		after(3 * time.Minute)
		r.host.got()
		if words := r.host.hears(nativeclient.WordMailStill); len(words) != 1 {
			t.Errorf("the host hears %+v while the mail waits, want it once", words)
		}
		refused("projects")
		after(3 * time.Minute)
		r.host.got("one")
		if words := r.host.hears(nativeclient.WordMailStill, nativeclient.WordMailMoves); len(words) != 2 || words[1].Kind != nativeclient.WordMailMoves {
			t.Errorf("the host hears %+v, want that the mail stood still and that it moves", words)
		}
		pausesAreRight()
		refused("projects")
		tries, differs, until = nil, "a part that this library does not know", time.Now().Add(2*time.Minute)
		oneMore := r.config.Rights
		oneMore.Context, oneMore.Authority, oneMore.Projects = rights("more").Context, rights("more").Authority, []string{"ACME", "OPS"}
		atClose = func() { r.SetRights(oneMore) }
		r.breaks()
		after(3 * time.Minute)
		pausesAreRight()
		refused("projects", "")
	})
}

func TestSessionMail_GP7_TwoLossesOfTheReplacedMailboxAreToldAndConfirmedEachAlone(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		for n := range 20 {
			r.svc.stores(fmt.Sprint("own ", n+1))
		}
		r.start()
		after(time.Minute)
		r.svc.placeIs(20)
		since := time.Now().Add(-time.Hour)
		var want []native.SessionMailPageGap
		for n := range 2 {
			r.hasGap(n+1, native.SessionMailGapKindLost, replacedA, "", since)
			r.svc.with(func() {
				r.svc.gaps[n].LastLost, r.svc.gaps[n].OpenStart = 12, true
				want = append(want, r.svc.gaps[n])
			})
		}
		receipts := len(r.svc.sent(native.SessionCallVerbReceipt))
		named := func() (ids []native.SessionGapID) {
			for _, q := range r.svc.sent(native.SessionCallVerbReceipt)[receipts:] {
				ids = append(ids, q.receipt.Gaps...)
			}
			return ids
		}
		r.host.answersWith(nil)
		after(2 * time.Minute)
		if got := r.host.gaps(); !slices.Equal(got, want) {
			t.Fatalf("the host is told of %+v, want %+v", got, want)
		}
		for n := range 2 {
			r.host.nth(22 - n).answer(nativeclient.Handled)
			after(10 * time.Second)
			confirmed := []native.SessionGapID{{Session: replacedA, GapID: want[1].GapID}, {Session: replacedA, GapID: want[0].GapID}}[:n+1]
			if got := named(); !slices.Equal(got, confirmed) {
				t.Errorf("the host has stored %d of them, and the receipts name %+v, want %+v", n+1, got, confirmed)
			}
		}
		after(10 * time.Minute)
		if got := r.host.gaps(); !slices.Equal(got, want) {
			t.Errorf("the host is told of %+v, want each of %+v once", got, want)
		}
	})
}

func TestSessionMail_GP9_TheStatusGivesTheReplacedMailboxNoTimeOfTheOwnOne(t *testing.T) {
	t.Parallel()
	playsSuccessor(t, "", func(t *testing.T, r *mailRig) {
		const beat = 20 * time.Minute
		r.config.Times.Heartbeat = beat
		r.start()
		for n := range 48 {
			r.svc.stores(fmt.Sprint("own ", n+1))
			after(time.Hour)
		}
		own := r.MailStatus().NothingMissingAt[mySession]
		if time.Since(own) > 2*beat {
			t.Fatalf("nothing was missing in the own mailbox at %s, want the time of the last heartbeat", own)
		}
		r.svc.inherits(replacedA, "of A 1")
		r.hasGap(1, native.SessionMailGapKindLost, replacedA, "", time.Now().Add(-72*time.Hour))
		r.svc.with(func() { r.svc.gaps[0].OpenStart = true })
		r.host.answersWith(nil)
		after(2 * time.Hour)
		if got := r.host.gaps(); len(got) != 1 || got[0].Session != replacedA || !got[0].OpenStart {
			t.Fatalf("the host is told of %+v, want the loss of the replaced session with its mark", got)
		}
		s := r.MailStatus()
		if at, isSaid := s.NothingMissingAt[replacedA]; isSaid {
			t.Errorf("the status says that nothing was missing in the replaced mailbox at %s, and no heartbeat has shown that", at)
		}
		if at := s.NothingMissingAt[mySession]; at.After(own.Add(2*beat)) || s.ListConfirmedAt.After(own.Add(2*beat)) {
			t.Errorf("with a loss open the times go on to %s and %s, want them to stay near %s", at, s.ListConfirmedAt, own)
		}
	})
}
