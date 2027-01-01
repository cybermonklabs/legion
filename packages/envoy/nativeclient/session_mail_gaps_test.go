package nativeclient_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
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
