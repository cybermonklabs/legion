package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const ciSubject = "notifications.github.acme.widgets.ci.check_run.completed"

func ciReference(object int) string {
	payload := string(must(json.Marshal(map[string]any{
		"repository": map[string]any{"full_name": "acme/widgets", "id": 42}, "head_sha": strings.Repeat("6", 40), "kind": "check_run", "object_id": object,
		"raw_stream": "ENVOY_CI_COPIES", "raw_sequence": object, "raw_epoch": 1, "receipt_sequence": object,
	})))
	return string(must(json.Marshal(map[string]any{
		"event_id": "e", "source": "envoy", "source_event_id": "s", "topic": ciSubject, "dedupe_key": "d", "trace_id": "t", "issued_at": 1798387190,
		"payload_summary": fmt.Sprint("reference ", object), "payload": payload,
	})))
}

func (s *readService) storesEvent(answer native.SessionReadOneResult) (seq uint64) {
	return s.stores("", func(c *native.SessionMailCopy) {
		c.OriginSubject, c.Body = ciSubject, ciReference(int(c.Seq))
		if s.events == nil {
			s.events = map[uint64]native.SessionReadOneResult{}
		}
		if answer.Status == native.SessionReadOneStatusMessage {
			whole := *c
			whole.Body = body(fmt.Sprint("event ", c.Seq))
			answer.Message = &whole
		}
		s.events[c.LogSeq] = answer
	})
}

func became(status string) native.SessionReadOneResult {
	return native.SessionReadOneResult{Status: status}
}

func (h *mailHost) events() (reasons []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.items {
		if m := g.Item.Mail.Message; m != nil && m.CIEvent != nil {
			reasons = append(reasons, fmt.Sprintf("%d %s %s %s", m.CIEvent.ObjectID, m.CIEvent.Repository, m.CIEvent.Action, m.CIEvent.Reason))
		}
	}
	return reasons
}

func TestSessionMail_CI1_ASilentStoreHoldsTheMailForThirtySecondsOnce(t *testing.T) {
	t.Parallel()
	playsMail(t, "forty references with ordinary mail between them", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		begun, isSilent := time.Now(), true
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseRequest: isSilent && q.Verb == native.SessionCallVerbRead}
		})
		var want []string
		for n := 1; n <= 80; n += 2 {
			r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
			r.svc.stores(fmt.Sprint("mail ", n+1))
			want = append(want, fmt.Sprint("reference ", n), fmt.Sprint("mail ", n+1))
			if n == 21 || n == 41 {
				after(20 * time.Second)
				r.breaks()
			}
			after(15 * time.Second)
		}
		after(time.Minute)
		r.host.got(want...)
		held := time.Duration(0)
		r.host.mu.Lock()
		for i, g := range r.host.items {
			since := g.At.Sub(begun)
			if i == 0 && (since < 30*time.Second || since > 31*time.Second) {
				t.Errorf("the first event comes after %s without its text, want 30 seconds", since)
			}
			if c := g.Item.Mail.Message.Mail; i > 0 {
				if d := g.At.Sub(time.UnixMilli(int64(c.FirstAt))); d > 2*time.Second {
					held += d
				}
			}
		}
		r.host.mu.Unlock()
		if most := 15*time.Second + 11*6*2*time.Second + 2*20*time.Second; held > most {
			t.Errorf("a silent store held the other mail for %s in all, want %s at most", held, most)
		}
		if reasons := r.host.events(); len(reasons) != 40 || slices.ContainsFunc(reasons, func(s string) bool { return !strings.HasSuffix(s, " unavailable") }) {
			t.Errorf("the host hears %q of the events, want each of the 40 as unavailable", reasons)
		}
		isSilent = false
		after(time.Minute)
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		after(time.Second)
		r.host.got(append(want, "event 81", "event 82")...)
	})
}

func TestSessionMail_CI1_ManyEventsHoldTheMailBehindThemNoLonger(t *testing.T) {
	t.Parallel()
	playsMail(t, "150 wait at the start, and their store is well", func(t *testing.T, r *mailRig) {
		for range 150 {
			r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		}
		r.svc.stores("plain")
		r.hasList(topicOne)
		r.start()
		after(30 * time.Second)
		if got := r.host.texts(); len(got) != 151 || got[150] != "plain" {
			t.Errorf("after half a minute the host has %d messages, want the 150 events and the plain one behind them", len(got))
		}
		if reasons := r.host.events(); len(reasons) != 0 {
			t.Errorf("the host hears %q, want each event with its text", reasons)
		}
	})
}

func TestSessionMail_CI2_WhatBecameOfAnEventReachesTheHost(t *testing.T) {
	t.Parallel()
	playsMail(t, "each status once, and the program starts anew", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			switch {
			case q.Verb == native.SessionCallVerbRead && q.one.LogSeq == 30:
				return &mailTreatment{answer: func(q mailRequest) []byte {
					return []byte(fmt.Sprintf(`{"request_id":%q,"result":{"status":"a_later_word"}}`, q.id))
				}}
			case q.Verb == native.SessionCallVerbRead && q.one.LogSeq == 60:
				return &mailTreatment{answer: unreadable}
			}
			return nil
		})
		for _, status := range []string{
			native.SessionReadOneStatusTooLarge, native.SessionReadOneStatusEnded, native.SessionReadOneStatusMessage,
			native.SessionReadOneStatusMessage, native.SessionReadOneStatusNotForYou, native.SessionReadOneStatusMessage,
		} {
			r.svc.storesEvent(became(status))
		}
		r.signedIn(topicOne)
		after(10 * time.Second)
		r.host.got("reference 1", "reference 2", "reference 3", "event 4", "reference 6")
		want := []string{"1 acme/widgets completed too_large", "2 acme/widgets completed ended", "3 acme/widgets completed ended", "6 acme/widgets completed ended"}
		if reasons := r.host.events(); !slices.Equal(reasons, want) {
			t.Errorf("the host hears %q of the events without a text, want %q", reasons, want)
		}
		r.svc.placeIs(6)
		unread := slices.DeleteFunc(r.logs.lines("WARN"), func(line string) bool {
			return !strings.Contains(line, "the answer with the text of a CI event cannot be read")
		})
		if len(unread) != 1 {
			t.Errorf("the log has the lines %q for the answer that cannot be read, want one", unread)
		}
		if h := r.svc.state().handled; h == nil || h.MessageID != messageID(6) {
			t.Errorf("the service knows %+v as handled last, want the sixth", h)
		}
		r.Session.Close()
		r.start()
		after(time.Minute)
		r.host.got("reference 1", "reference 2", "reference 3", "event 4", "reference 6")
	})
	playsMail(t, "nothing but an event that is not for the session", func(t *testing.T, r *mailRig) {
		r.svc.storesEvent(became(native.SessionReadOneStatusNotForYou))
		r.signedIn(topicOne)
		after(10 * time.Second)
		r.host.got()
		r.svc.placeIs(1)
		if h := r.svc.state().handled; h != nil {
			t.Errorf("the service knows %+v as handled last, want nothing", h)
		}
	})
}

func TestSessionMail_CI4_NothingPassesALiveEventWhoseTextIsOnItsWay(t *testing.T) {
	t.Parallel()
	playsMail(t, "the text takes 20 seconds", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			switch {
			case q.Verb == native.SessionCallVerbRead && n == 1:
				return &mailTreatment{answerDelay: 20 * time.Second}
			case q.Verb == native.SessionCallVerbRead:
				return &mailTreatment{answer: tryAgain(5 * time.Second)}
			}
			return nil
		})
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		r.svc.stores("two")
		r.svc.stores("three")
		after(19 * time.Second)
		r.host.got()
		if n := len(r.svc.sent(native.SessionCallVerbMail)); n != reads {
			t.Errorf("%d reads go out beside the lookup", n-reads)
		}
		after(3 * time.Second)
		r.host.got("event 1", "two", "three")
		r.svc.placeIs(3)
	})
}

func TestSessionMail_CI_ALookupIsCutOff(t *testing.T) {
	t.Parallel()
	for name, cuts := range map[string]func(*mailRig){
		"the connection breaks":   (*mailRig).breaks,
		"the program is gone":     func(r *mailRig) { r.Session.Close(); r.start() },
		"the mailbox is replaced": func(r *mailRig) { r.svc.with(func() { r.svc.store = "m2" }); after(2 * time.Minute) },
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.treats(func(q mailRequest, n int) *mailTreatment {
				return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbRead && n == 1}
			})
			r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
			after(time.Second)
			cuts(r)
			after(time.Minute)
			r.host.got("event 1")
			r.svc.placeIs(1)
		})
	}
}

func TestSessionMail_CI_WhatTheHostPutsOffKeepsItsText(t *testing.T) {
	t.Parallel()
	playsMail(t, "twice", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		asked := 0
		r.host.answersWith(func(*mailItem) *nativeclient.Answer {
			if asked++; asked < 3 {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		})
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		after(time.Minute)
		r.host.got("event 1", "event 1", "event 1")
		if n := len(r.svc.sent(native.SessionCallVerbRead)); n != 1 {
			t.Errorf("%d lookups went out, want one", n)
		}
	})
}

func TestSessionMail_CI_ARefusedLookupIsToldOnce(t *testing.T) {
	t.Parallel()
	playsMail(t, "the service takes none", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbRead {
				return nil
			}
			return &mailTreatment{answer: malformed}
		})
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		r.svc.stores("two")
		after(10 * time.Minute)
		r.host.got("reference 1", "two")
		if told := r.host.hears(nativeclient.WordCallRefused); len(told) != 1 || told[0].Reason != native.SessionCallVerbRead {
			t.Errorf("the host hears %+v, want once that the lookup is refused", told)
		}
	})
}

func TestSessionMail_CI_AReferenceThatCannotBeReadIsToldAndRefused(t *testing.T) {
	t.Parallel()
	playsMail(t, "it names no commit", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.stores("", func(c *native.SessionMailCopy) {
			c.OriginSubject, c.Body = ciSubject, strings.Replace(ciReference(1), strings.Repeat("6", 40), "none", 1)
		})
		after(time.Second)
		r.host.got("unreadable " + messageID(1))
		if n, refused := len(r.svc.sent(native.SessionCallVerbRead)), len(r.svc.sent(native.SessionCallVerbRefuse)); n != 0 || refused != 1 {
			t.Errorf("%d lookups and %d refusals went out, want none and one", n, refused)
		}
	})
}

func TestSessionMail_CI_AnEventThatIsGivenAgainComesWithItsText(t *testing.T) {
	t.Parallel()
	playsMail(t, "three events, of which one is not for the session", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		for range 3 {
			r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		}
		after(time.Second)
		r.host.got("event 1", "event 2", "event 3")
		r.svc.with(func() { r.svc.events[20] = became(native.SessionReadOneStatusNotForYou) })
		r.operatorGives(1_000, 1, 3)
		after(3 * time.Minute)
		r.host.got("event 1", "event 2", "event 3", "event 1 at 1000", "event 3 at 1000")
		r.svc.with(func() {
			if r.svc.again != nil {
				t.Errorf("the service still has %+v to give", *r.svc.again)
			}
		})
	})
}

func TestSessionMail_CI_AnEventThatTheHostHasOverABreakKeepsItsText(t *testing.T) {
	t.Parallel()
	playsMail(t, "it was given again", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		after(time.Second)
		r.host.answersWith(func(*mailItem) *nativeclient.Answer { return nil })
		r.operatorGives(1_000, 1, 1)
		after(3 * time.Minute)
		r.breaks()
		after(10 * time.Second)
		r.host.answersWith(handlesMail)
		r.host.nth(2).answer(nativeclient.NotNow)
		after(time.Minute)
		r.host.got("event 1", "event 1 at 1000", "event 1 at 1000")
	})
}

func TestSessionMail_CI_ALookupThatLeavesTheMemoryHoldsNoOther(t *testing.T) {
	t.Parallel()
	playsMail(t, "the service gives the first event again no more", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		after(time.Second)
		isLost := true
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseRequest: isLost && q.Verb == native.SessionCallVerbRead}
		})
		r.operatorGives(1_000, 1, 1)
		for range 200 {
			if after(time.Second); len(r.svc.sent(native.SessionCallVerbRead)) > 1 {
				break
			}
		}
		r.svc.with(func() { r.svc.again = nil })
		isLost = false
		r.breaks()
		after(5 * time.Second)
		r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		after(time.Second)
		r.host.got("event 1", "event 2")
	})
}

func TestSessionMail_CI_NoEventWaitsForALookupThatNobodySends(t *testing.T) {
	t.Parallel()
	playsMail(t, "the host puts the first event off while the lookup of the second is cut off", func(t *testing.T, r *mailRig) {
		isFirst := true
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if !isFirst {
				return &nativeclient.Handled
			}
			isFirst = false
			time.AfterFunc(1100*time.Millisecond, func() { g.answer(nativeclient.NotNow) })
			return nil
		})
		r.signedIn(topicOne)
		lost := false
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			isLost := !lost && q.Verb == native.SessionCallVerbRead && q.one.LogSeq == 20
			lost = lost || isLost
			return &mailTreatment{loseAnswer: isLost}
		})
		for range 3 {
			r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		}
		r.svc.stores("plain")
		after(time.Second)
		r.breaks()
		after(20 * time.Second)
		r.host.got("event 1", "event 1", "event 2", "event 3", "plain")
	})
}

func TestSessionMail_CI2_TheOwnCopiesOfHiddenEventsComeWithoutAWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const events = 80
		r := newSuccessorRig(t)
		r.svc.inherits(replacedA, inheritedTexts(events)...)
		for i := range r.svc.inherited[replacedA].parcels {
			c := &r.svc.inherited[replacedA].parcels[i]
			c.OriginSubject, c.Body, c.MessageID = ciSubject, ciReference(i+1), messageID(uint64(i+1))
			r.svc.storesEvent(became(native.SessionReadOneStatusMessage))
		}
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbRead || q.one.Copy.Session == mySession {
				return nil
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				hidden := became(native.SessionReadOneStatusNotForYou)
				return must(native.EncodeSessionReadOneAnswer(native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: q.id, Result: &hidden}))
			}}
		})
		r.start()
		after(5 * time.Minute)
		var want []string
		for n := range events {
			want = append(want, fmt.Sprint("event ", n+1))
		}
		r.host.got(want...)
		if d := r.host.nth(events).At.Sub(r.host.nth(1).At); d > events*5*lag {
			t.Errorf("the events come within %s, want them one after the other without a wait", d)
		}
	})
}
