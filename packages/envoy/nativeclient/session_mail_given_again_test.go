package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func (r *mailRig) hasHandled(n int) (texts []string) {
	r.signedIn(topicOne)
	for i := range n {
		texts = append(texts, fmt.Sprint("message ", i+1))
		r.svc.stores(texts[i])
	}
	after(5 * time.Second)
	r.host.got(texts...)
	return texts
}

func (r *mailRig) operatorGives(at, from, to uint64) (texts []string) {
	r.svc.with(func() { r.svc.again = &stretchGivenAgain{at, from, to} })
	for seq := from; seq <= to; seq++ {
		texts = append(texts, fmt.Sprintf("message %d at %d", seq, at))
	}
	return texts
}

func TestSessionMail_RC10_WhatAnOperatorGivesAgainComesOnce(t *testing.T) {
	t.Parallel()
	for name, treat := range map[string]func(q mailRequest, n int) *mailTreatment{
		"each call is answered": nil,
		"each second receipt has no answer": func(q mailRequest, n int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbReceipt && n%2 == 0}
		},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			had := r.hasHandled(40)
			r.svc.treats(treat)
			again := r.operatorGives(1_000, 3, 38)
			after(5 * time.Minute)
			r.svc.stores("new")
			after(10 * time.Second)
			r.host.got(slices.Concat(had, again, []string{"new"})...)
			r.svc.placeIs(41)
			r.svc.with(func() {
				if r.svc.again != nil {
					t.Errorf("the service still has %+v to give", *r.svc.again)
				}
			})
			if n := len(r.svc.sent(native.SessionCallVerbRefuse)); n != 0 {
				t.Errorf("%d refusals went out", n)
			}
			later := r.operatorGives(2_000, 3, 4)
			after(5 * time.Minute)
			r.host.got(slices.Concat(had, again, []string{"new"}, later)...)
		})
	}
}

func TestSessionMail_RC20_WhatIsHandledAgainHoldsNoCallBack(t *testing.T) {
	t.Parallel()
	playsMail(t, "the agent takes 50 ms for each of 150", func(t *testing.T, r *mailRig) {
		had, isFree := r.hasHandled(150), time.Now()
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if now := time.Now(); isFree.Before(now) {
				isFree = now
			}
			isFree = isFree.Add(50 * time.Millisecond)
			time.AfterFunc(time.Until(isFree), func() { g.answer(nativeclient.Handled) })
			return nil
		})
		again := r.operatorGives(1_000, 1, 150)
		after(2 * time.Minute)
		r.host.got(slices.Concat(had, again)...)
		if strings.Contains(r.logs.String(), "settled nothing") {
			t.Error("a call waits since the answers before it settled nothing, and the host has handled a message before each")
		}
	})
}

func TestSessionMail_RC16_AMessageGivenAgainHoldsNoOrdinaryMail(t *testing.T) {
	t.Parallel()
	playsMail(t, "the host puts one off for two minutes", func(t *testing.T, r *mailRig) {
		had := r.hasHandled(4)
		since := time.Now()
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if m := g.Item.Mail.Message; m != nil && m.GivenAt != 0 && m.Mail.Seq == 1 && time.Since(since) < 4*time.Minute {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		})
		r.operatorGives(1_000, 1, 4)
		after(3 * time.Minute)
		r.svc.stores("new")
		after(time.Second)
		if got := r.host.texts(); got[len(got)-1] != "new" {
			t.Errorf("the host got %q last, want the new message at once", got[len(got)-1])
		}
		r.svc.placeIs(5)
		r.svc.with(func() {
			if r.svc.again == nil || r.svc.again.next != 1 {
				t.Errorf("the service has %+v to give, want it from 1 on, since the host has not handled 1", r.svc.again)
			}
		})
		after(2 * time.Minute)
		r.svc.with(func() {
			if r.svc.again != nil {
				t.Errorf("the service still has %+v to give", *r.svc.again)
			}
		})
		count := map[string]int{}
		for _, text := range r.host.texts() {
			count[text]++
		}
		for _, text := range append(had, "message 2 at 1000", "message 3 at 1000", "message 4 at 1000") {
			if count[text] != 1 {
				t.Errorf("the host got %q %d times, want once", text, count[text])
			}
		}
	})
}

func TestSessionMail_RC10_WhatIsHandledAgainGoesOnAtAClear(t *testing.T) {
	t.Parallel()
	playsMail(t, "the receipt has no answer", func(t *testing.T, r *mailRig) {
		r.hasHandled(2)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbReceipt}
		})
		r.operatorGives(1_000, 1, 1)
		after(2 * time.Minute)
		h := r.handsOver()
		after(time.Minute)
		h.returns(5*time.Second, 5*time.Second+100*time.Millisecond, messageID(1)+" 1000")
	})
}

func TestSessionMail_RC16_PuttingAGivenMessageOffDelaysNoOrdinaryOneOnItsWay(t *testing.T) {
	t.Parallel()
	playsMail(t, "the host goes by the number of its put-offs", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Text == "one" {
				return &nativeclient.Handled
			}
			return nil
		})
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		r.operatorGives(1_000, 1, 1)
		after(2 * time.Minute)
		r.svc.stores("two")
		after(time.Second)
		r.host.got("one", "one at 1000", "two")
		putOffs, two := r.host.nth(2).answer(nativeclient.NotNow), r.host.nth(3)
		if two.Item.PutOffs < putOffs {
			t.Errorf("the host has to put the ordinary message off with the one given again: it came after %d put-offs, and now there are %d", two.Item.PutOffs, putOffs)
		}
		two.answer(nativeclient.Handled)
		after(time.Minute)
		r.host.got("one", "one at 1000", "two", "one at 1000")
	})
}
