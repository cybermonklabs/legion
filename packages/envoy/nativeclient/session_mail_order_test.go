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

func (r *mailRig) holdsAGive(text string) (goesOn func()) {
	r.t.Helper()
	release, isHeld := make(chan struct{}), true
	r.host.blocks = func() {
		if isHeld {
			isHeld = false
			<-release
		}
	}
	r.wishes(topicTwo, false)
	after(time.Second)
	if isHeld {
		r.t.Fatal("the host is asked to store nothing")
	}
	before := len(r.host.texts())
	r.svc.stores(text)
	after(time.Second)
	if n := len(r.host.texts()); n != before {
		r.t.Fatalf("the host got %d items while its write does not return, want %d", n, before)
	}
	return func() { close(release) }
}

func TestSessionMail_AGiveThatWaitsBehindAnotherCallOfTheHost(t *testing.T) {
	t.Parallel()
	playsMail(t, "new rights hide its message", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		goesOn := r.holdsAGive("hidden from now on")
		r.svc.with(func() { r.svc.parcels[0].hidden = true })
		r.SetRights(rights("other"))
		goesOn()
		after(time.Minute)
		r.host.got()
		r.svc.stores("one")
		after(time.Second)
		r.judge([]string{topicOne, topicTwo}, "one")
	})
	for name, forGood := range map[string]bool{"the program stops": false, "the session ends": true} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			goesOn := r.holdsAGive("for the next program")
			e := r.ends(context.Background(), forGood)
			after(100 * time.Millisecond)
			goesOn()
			after(time.Minute)
			if d := e.lasts(); d > time.Second {
				t.Errorf("the end lasts %s, and the host has no item", d)
			}
			r.host.got()
		})
	}
	playsMail(t, "the host puts an earlier one off", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("one")
		r.svc.stores("two")
		after(time.Second)
		goesOn := r.holdsAGive("three")
		if n := r.host.nth(2).answer(nativeclient.NotNow); n != 1 {
			t.Errorf("the host is given the number %d, want 1", n)
		}
		last := r.host.nth(1).answer(nativeclient.NotNow)
		if last != 2 {
			t.Errorf("the host is given the number %d, want 2", last)
		}
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Item.PutOffs < last {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		})
		goesOn()
		after(time.Second)
		r.host.got("one", "two", "three")
		if n := r.host.nth(3).Item.PutOffs; n != 0 {
			t.Errorf("the third carries the number %d, want 0: it was decided before the host put the others off", n)
		}
		after(time.Minute)
		r.judge([]string{topicOne, topicTwo}, "one", "two", "three", "one", "two", "three")
	})
}

func TestSessionMail_TheHostFailsAtAnItem(t *testing.T) {
	t.Parallel()
	playsMail(t, "once", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		failed := 0
		r.host.fails = func(g *mailItem) error {
			if failed++; failed == 1 {
				return errors.New("the agent's queue is gone")
			}
			return nil
		}
		r.svc.stores("one")
		after(3 * time.Second)
		r.host.got("one")
		after(time.Minute)
		r.judge([]string{topicOne}, "one", "one")
		first, second := r.host.nth(1), r.host.nth(2)
		if d := second.At.Sub(first.At); d != 5*time.Second || first.Item.PutOffs != 0 || second.Item.PutOffs != 1 {
			t.Errorf("it comes again after %s with the number %d, want 5 seconds and 1", d, second.Item.PutOffs)
		}
		if n := first.answer(nativeclient.NotNow); n != 1 {
			t.Errorf("a late answer to the failed call gives the number %d, want 1", n)
		}
	})
	playsMail(t, "for good, so the host never has it", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.host.fails = func(*mailItem) error { return errors.New("the agent's queue is gone") }
		r.svc.stores("one")
		after(2 * time.Minute)
		if q := r.svc.last(native.HeartbeatVerb); q.beat.Mail == nil || q.beat.Mail.AtHost != nil {
			t.Errorf("the heartbeat says %+v of the mail, want that the host has nothing", q.beat.Mail)
		}
	})
}

func TestSessionMail_FO9_AHeartbeatFromBeforeTheList(t *testing.T) {
	t.Parallel()
	playsMail(t, "its answer comes after the list's", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{answerDelay: map[bool]time.Duration{true: 5 * time.Second}[q.Verb == native.HeartbeatVerb]}
		})
		after(88*time.Second + 2*lag)
		r.wishes(topicTwo, false)
		after(20 * time.Second)
		if n := len(r.svc.sent(native.SessionCallVerbList)); n != 2 {
			t.Errorf("%d lists went out, want the start and the change: the heartbeat's answer is older", n)
		}
		r.judge([]string{topicOne, topicTwo})
	})
}

func TestSessionMail_FO14_AnAnswerToAnyTryOfAListCounts(t *testing.T) {
	t.Parallel()
	playsMail(t, "each one takes 40 seconds", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{answerDelay: map[bool]time.Duration{true: 40 * time.Second}[q.Verb == native.SessionCallVerbList]}
		})
		r.hasList(topicOne)
		r.svc.stores("one")
		r.start()
		after(41 * time.Second)
		r.host.got("one")
		r.svc.treats(nil)
		after(5 * time.Minute)
		r.judge([]string{topicOne}, "one")
	})
}

func TestSessionMail_RD8_AMalformedReadWhileNoHeartbeatSpeaksOfTheMail(t *testing.T) {
	t.Parallel()
	playsMail(t, "goes again with the next one", func(t *testing.T, r *mailRig) {
		reads := 0
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			switch q.Verb {
			case native.HeartbeatVerb:
				return &mailTreatment{answer: func(q mailRequest) []byte {
					return []byte(`{"request_id":"` + q.id + `","result":{"presence":"stands","mail":{"state":7}}}`)
				}}
			case native.SessionCallVerbMail:
				if reads++; reads == 1 {
					return &mailTreatment{answer: malformed}
				}
			}
			return nil
		})
		r.hasList(topicOne)
		r.svc.stores("one")
		r.start()
		after(80 * time.Second)
		r.host.got()
		after(11 * time.Second)
		r.host.got("one")
	})
}

func TestSessionMail_TheSameRightsAgain(t *testing.T) {
	t.Parallel()
	playsMail(t, "every ten minutes", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		for range 12 {
			r.SetRights(r.config.Rights)
			after(10 * time.Minute)
		}
		if n := len(r.svc.sent(native.SessionCallVerbList)); n != 1 {
			t.Errorf("%d lists went out, want the start alone: nobody asked for new rights", n)
		}
		verbs := []string{}
		for _, q := range r.svc.state().requests {
			verbs = append(verbs, q.Verb)
		}
		if n := r.svc.state().conn.number; slices.Contains(verbs[3:], native.SessionCallVerbMail) || n != 1 {
			t.Errorf("the calls are %q over %d connections, want heartbeats on one", verbs, n)
		}
	})
}

func TestSessionMail_GP1_AHeartbeatFromBeforeTheReceiptOfItsGap(t *testing.T) {
	t.Parallel()
	playsMail(t, "its answer comes after the receipt's", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{answerDelay: map[bool]time.Duration{true: 5 * time.Second}[q.Verb == native.HeartbeatVerb]}
		})
		gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 7), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
		r.svc.with(func() { r.svc.gaps, r.svc.liveDead = []native.SessionMailPageGap{gap}, true })
		r.svc.stores("one")
		beats := len(r.svc.sent(native.HeartbeatVerb))
		for len(r.svc.sent(native.HeartbeatVerb)) == beats {
			after(100 * time.Millisecond)
		}
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		r.svc.with(func() { r.svc.liveDead = false })
		r.svc.stores("two")
		after(20 * time.Second)
		r.host.got("gap "+gap.GapID, "one", "two")
		if n := len(r.svc.sent(native.SessionCallVerbMail)); n != reads+1 {
			t.Errorf("%d reads went out, want the one for the message that was missing", n-reads)
		}
		r.svc.placeIs(2)
	})
}

func TestSessionMail_LO9_TheServiceWantsTheNames(t *testing.T) {
	t.Parallel()
	playsMail(t, "once", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		lists := len(r.svc.sent(native.SessionCallVerbList))
		r.svc.with(func() { r.svc.names = true })
		after(5 * time.Minute)
		all := r.svc.sent(native.SessionCallVerbList)[lists:]
		if len(all) != 1 || !all[0].list.Start || len(all[0].list.Add) != 0 {
			t.Errorf("the lists are %+v, want one sign-in without a change", all)
		}
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 0 {
			t.Errorf("the host hears %+v, and the mail waits for nothing", still)
		}
	})
}

func TestSessionMail_GP2_TheHostRefusesAGap(t *testing.T) {
	t.Parallel()
	playsMail(t, "and gets it again", func(t *testing.T, r *mailRig) {
		gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 7), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
		r.host.answersWith(nil)
		r.hasList(topicOne)
		r.svc.with(func() { r.svc.gaps = []native.SessionMailPageGap{gap} })
		r.start()
		after(time.Second)
		if n := r.host.nth(1).answer(nativeclient.Never("no use for it")); n != 1 {
			t.Errorf("the host is given the number %d, want 1: a gap can only be put off", n)
		}
		r.host.answersWith(handlesMail)
		after(10 * time.Second)
		r.host.got("gap "+gap.GapID, "gap "+gap.GapID)
		if n := r.host.nth(2).Item.PutOffs; n != 1 {
			t.Errorf("the gap comes again with the number %d, want 1", n)
		}
	})
}

func TestSessionMail_FO17_AFollowThatTheLibraryMadeOutlivesACrash(t *testing.T) {
	t.Parallel()
	playsMail(t, "of a lost list, while its topic can't be judged", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne, topicTwo)
		r.svc.with(func() {
			r.svc.list, r.svc.lastWrite = nil, ""
			r.svc.later[topicTwo] = 30 * time.Second
		})
		r.start()
		after(5 * time.Second)
		disk, _ := r.host.stored()
		if len(disk.Changes) != 1 || disk.Changes[0].Topic != topicTwo || disk.Changes[0].ID == "" {
			t.Fatalf("the host keeps the changes %+v, want the follow of the second topic", disk.Changes)
		}
		r.Session.Close()
		r.svc.with(func() { delete(r.svc.later, topicTwo) })
		r.start()
		after(time.Minute)
		r.judge([]string{topicOne, topicTwo})
	})
}

func TestSessionMail_AGapOfTheListsAnswer(t *testing.T) {
	t.Parallel()
	playsMail(t, "is stored with the list, and confirmed", func(t *testing.T, r *mailRig) {
		gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 7), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
		r.hasList(topicOne)
		r.svc.with(func() { r.svc.answerGap, r.svc.gaps = &gap, []native.SessionMailPageGap{gap} })
		r.start()
		after(10 * time.Second)
		_, news := r.host.stored()
		if len(news) == 0 || news[0].List == nil || news[0].Gap == nil || news[0].Gap.Gap.GapID != gap.GapID {
			t.Errorf("the host is to store %+v, want the list and its gap in one write", news)
		}
		r.host.got()
		if left := len(r.svc.sent(native.SessionCallVerbReceipt)); left == 0 {
			t.Error("no receipt has gone for the gap")
		}
	})
}

func TestSessionMail_RD8_AnotherTryOfAHeartbeatIsNoRegularOne(t *testing.T) {
	t.Parallel()
	playsMail(t, "while the mail part is unknown", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.unknown, r.svc.liveDead = 10*time.Second, true })
		regular := len(r.svc.sent(native.HeartbeatVerb)) + 1
		for len(r.svc.sent(native.HeartbeatVerb)) < regular {
			after(time.Second)
		}
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbMail {
				return &mailTreatment{answer: malformed}
			}
			return nil
		})
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		r.svc.stores("one")
		r.svc.with(func() { r.svc.liveDead = false })
		r.svc.stores("two")
		after(time.Minute)
		if n, beats := len(r.svc.sent(native.SessionCallVerbMail))-reads, len(r.svc.sent(native.HeartbeatVerb))-regular; n != 1 || beats < 3 {
			t.Errorf("%d reads went beside %d more tries of a heartbeat, want the malformed one alone beside several", n, beats)
		}
		after(50 * time.Second)
		if n := len(r.svc.sent(native.SessionCallVerbMail)) - reads; n != 2 {
			t.Errorf("%d reads went, want one more with the next regular heartbeat", n)
		}
	})
}
