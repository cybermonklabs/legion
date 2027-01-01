package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func TestSessionMail_GP4_AGapIsToldOnceAlsoIfAPageFromBeforeItsReceiptStillHasIt(t *testing.T) {
	t.Parallel()
	const receiptTakes = 2 * time.Second
	gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 7), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
	for page, hasRisen := range map[string]bool{"a page whose number has not risen": false, "an ordinary page": true} {
		for when, pageTakes := range map[string]time.Duration{"before": time.Second, "after": 3 * time.Second} {
			playsMail(t, fmt.Sprintf("%s comes %s the receipt's answer", page, when), func(t *testing.T, r *mailRig) {
				r.signedIn(topicOne)
				storesOneThatIsDropped := func(hidden, dropped string) {
					r.svc.with(func() { r.svc.liveDead = true })
					r.svc.stores(hidden)
					r.svc.with(func() { r.svc.liveDead = false })
					r.svc.stores(dropped)
				}
				var confirmed, paged time.Time
				r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
					switch {
					case q.Verb == native.SessionCallVerbReceipt && len(q.receipt.Gaps) != 0 && confirmed.IsZero():
						confirmed = q.At.Add(2*lag + receiptTakes)
						return &mailTreatment{answerDelay: receiptTakes}
					case q.Verb == native.SessionCallVerbMail && !confirmed.IsZero() && paged.IsZero():
						paged = q.At.Add(2*lag + pageTakes)
						return &mailTreatment{answerDelay: pageTakes, answer: func(q mailRequest) []byte {
							p := r.svc.page(q.mail)
							p.Gaps = []native.SessionMailPageGap{gap}
							if after := q.mail.After[mySession]; !hasRisen {
								p.Copies, p.Through[mySession] = nil, native.SessionPlace{Seq: after, LogID: r.svc.log, LogSeq: 10 * after}
							}
							return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: p}))
						}}
					}
					return nil
				})
				r.svc.with(func() { r.svc.gaps = []native.SessionMailPageGap{gap} })
				storesOneThatIsDropped("one", "two")
				after(time.Second)
				storesOneThatIsDropped("three", "four")
				after(20 * time.Second)
				r.host.got("gap "+gap.GapID, "one", "two", "three", "four")
				r.svc.with(func() {
					if confirmed.IsZero() || paged.IsZero() || paged.Before(confirmed) != (pageTakes < receiptTakes) {
						t.Errorf("the receipt of the gap is answered at %s, and the page that still has it comes at %s", confirmed, paged)
					}
				})
				r.svc.placeIs(4)
			})
		}
	}
}

type mailboxLoss struct {
	meanwhile func(s *readService, q mailRequest) []byte
	settles   func(s *readService, lost native.SessionMailCopy)
	wants     string
}

func lossesOfTheMailboxAlone() map[string]mailboxLoss {
	gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 9), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
	return map[string]mailboxLoss{
		"says try again, and a new mailbox has the message": {
			func(_ *readService, q mailRequest) []byte { return tryAgain(4 * time.Second)(q) },
			func(s *readService, lost native.SessionMailCopy) {
				s.store, s.parcels, s.place = "m2", nil, native.SessionPlace{}
				lost.Seq, lost.Before = 1, 0
				s.keeps(lost)
			}, "one",
		},
		"names a wait, and the message is back under its number": {
			func(s *readService, q mailRequest) []byte {
				p := s.page(q.mail)
				p.More, p.RetryAfterMs = false, 4000
				return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: p}))
			},
			func(s *readService, lost native.SessionMailCopy) { s.keeps(lost) }, "one",
		},
		"tells of a gap": {
			nil,
			func(s *readService, lost native.SessionMailCopy) {
				s.keeps(lost)
				s.parcels[len(s.parcels)-1].hidden = true
				s.gaps = []native.SessionMailPageGap{gap}
			}, "gap " + gap.GapID,
		},
	}
}

func withID(id uint64) func(*native.SessionMailCopy) {
	return func(c *native.SessionMailCopy) { c.MessageID = messageID(id) }
}

func (r *mailRig) bringsAStray(text string, seq uint64, isDamaged bool) {
	r.svc.mu.Lock()
	c, conn := r.svc.writes(text, seq), r.svc.conn
	r.svc.mu.Unlock()
	withID(100 + seq)(&c)
	header, raw := r.svc.liveText(c, conn.rights)
	if isDamaged {
		delete(header, native.HeaderMessageID)
	}
	conn.brings(header, raw)
}

func (r *mailRig) losesTheLastMessage(hasPage bool, how mailboxLoss) (isSettled func() bool) {
	var lost *native.SessionMailCopy
	reads, answers, settled := 0, 0, false
	r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
		if q.Verb != native.SessionCallVerbMail {
			return nil
		}
		reads++
		treatment := &mailTreatment{answer: func(q mailRequest) []byte {
			s := r.svc
			if lost == nil {
				page := s.serve(q, nativeclient.Rights{})
				last := len(s.parcels) - 1
				lost, s.seq, s.parcels = &s.parcels[last].copy, s.parcels[last].copy.Before, s.parcels[:last]
				if hasPage {
					return page
				}
			}
			if answers++; how.meanwhile != nil && answers <= 2 {
				return how.meanwhile(s, q)
			}
			if !settled {
				settled = true
				how.settles(s, *lost)
			}
			return s.serve(q, nativeclient.Rights{})
		}}
		if reads == 1 {
			treatment.delay = 3 * time.Second
		}
		return treatment
	})
	return func() (is bool) {
		r.svc.with(func() { is = settled })
		return is
	}
}

func (r *mailRig) hearsOfTheLoss(how mailboxLoss, isSettled func() bool, had, want int) {
	r.t.Helper()
	count := func() (n int) {
		for _, got := range r.host.texts() {
			if got == "one" {
				n++
			}
		}
		return n
	}
	for range 120 {
		if after(500 * time.Millisecond); !isSettled() && count() > had {
			r.t.Fatal("the library still has the message that the mailbox has lost, so this order plays nothing")
		}
	}
	if !isSettled() {
		r.t.Fatal("no read has come after the loss")
	}
	after(4 * time.Minute)
	r.svc.stores("later", withID(200))
	after(time.Minute)
	got := r.host.texts()
	if n := count(); n != want || !slices.Contains(got, how.wants) || !slices.Contains(got, "later") {
		r.t.Errorf("the host got %q, want the lost message %d times, %q and the later message", got, want, how.wants)
	}
	r.svc.with(func() {
		if r.svc.place.Seq != r.svc.seq {
			r.t.Errorf("the place is %d, want %d", r.svc.place.Seq, r.svc.seq)
		}
	})
}

func (r *mailRig) putsOffWhileItReadsAnew(how mailboxLoss) {
	r.t.Helper()
	r.host.answersWith(nil)
	r.signedIn(topicOne)
	isSettled := r.losesTheLastMessage(false, how)
	r.bringsAStray("damaged", 1, true)
	after(200 * time.Millisecond)
	r.svc.stores("one")
	after(200 * time.Millisecond)
	r.host.got("one")
	r.host.answersWith(handlesMail)
	r.host.nth(1).answer(nativeclient.NotNow)
	r.hearsOfTheLoss(how, isSettled, 1, 2)
}

func (r *mailRig) dropsThePageThatWasOnItsWay(how mailboxLoss) {
	r.t.Helper()
	r.signedIn(topicOne)
	r.svc.stores("zero")
	after(time.Second)
	isSettled := r.losesTheLastMessage(true, how)
	r.bringsAStray("damaged", 2, true)
	after(200 * time.Millisecond)
	r.bringsAStray("in line", 2, false)
	after(200 * time.Millisecond)
	r.host.got("zero", "in line")
	r.svc.with(func() { r.svc.liveDead = true })
	r.svc.stores("beside it")
	r.svc.stores("one")
	r.svc.with(func() { r.svc.liveDead = false })
	want := 0
	if how.wants == "one" {
		want++
	}
	r.hearsOfTheLoss(how, isSettled, 0, want)
}

func TestSessionMail_RD3_WhatTheMailboxAloneHasLostComesAgainOrIsTold(t *testing.T) {
	t.Parallel()
	playsMail(t, "the host puts it off while the library reads anew, and the service has lost it for good", func(t *testing.T, r *mailRig) {
		r.putsOffWhileItReadsAnew(mailboxLoss{settles: func(*readService, native.SessionMailCopy) {}, wants: "one"})
	})
	playsMail(t, "its page is dropped since a newer message came live, and the service has lost it for good", func(t *testing.T, r *mailRig) {
		r.dropsThePageThatWasOnItsWay(mailboxLoss{settles: func(*readService, native.SessionMailCopy) {}, wants: "one"})
	})
	for name, how := range lossesOfTheMailboxAlone() {
		playsMail(t, "the host puts it off while the library reads anew, and the service "+name, func(t *testing.T, r *mailRig) { r.putsOffWhileItReadsAnew(how) })
		playsMail(t, "its page is dropped since a newer message came live, and the service "+name, func(t *testing.T, r *mailRig) { r.dropsThePageThatWasOnItsWay(how) })
	}
}
