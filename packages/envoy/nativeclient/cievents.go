package nativeclient

import (
	"maps"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	ciFirstWait  = 30 * time.Second
	ciLaterWait  = 5 * time.Second
	ciLaterEvery = time.Minute
)

type ciLookup struct {
	boxCall
	tries         map[uint64]string
	key           string
	silentSince   time.Time
	silenceIsOver time.Time
}

func eventOf(c native.SessionMailCopy) *CIEvent {
	if c.Kind != native.SessionMailCopyKindMessage || c.Fault != "" {
		return nil
	}
	reference, isReference, err := native.DecodeCIReference(c.OriginSubject, c.Body)
	if !isReference || err != nil {
		return nil
	}
	return &CIEvent{CIReference: reference}
}

func (e *CIEvent) lacksText() bool { return e != nil && e.Reason == "" }

func (e *CIEvent) without(reason CIEventReason) *CIEvent {
	return &CIEvent{CIReference: e.CIReference, Reason: reason}
}

func (b *inbox) asksForText(key string, c native.SessionMailCopy, now time.Time) (isAwaited bool) {
	l := &b.lookup
	mayAsk := b.online && !l.beat && !now.Before(l.until) && b.mayGo(aLookup, now)
	switch {
	case l.silenceIsOver.IsZero():
		l.silentSince, l.silenceIsOver = now, now.Add(ciFirstWait)
	case mayAsk && !now.Before(l.silentSince.Add(ciLaterEvery)):
		l.silentSince, l.silenceIsOver = now, now.Add(ciLaterWait)
	}
	if !now.Before(l.silenceIsOver) {
		return false
	}
	if l.key != key && b.isAsked(l.key) {
		return true
	}
	if l.key != key {
		l.key, l.boxCall = key, boxCall{at: l.earliest(now), until: l.until, beat: l.beat}
	}
	if mayAsk && l.isDue(now) {
		b.goesTo(callTo{aLookup, b.store}, now)
		number := b.call(&l.boxCall, now)
		if l.tries == nil {
			l.tries = map[uint64]string{}
		}
		l.tries[number] = key
		b.asks = &native.SessionReadOneRequest{
			RequestID: callID(number), LogID: c.LogID, LogSeq: c.LogSeq,
			Copy: &native.SessionCopyPlace{MailboxID: b.store, Session: c.Session, Seq: c.Seq},
		}
	}
	return true
}

func (b *inbox) isAsked(key string) bool {
	if g := b.regiven.item(key); key == "" || g != nil && g.isGone {
		return false
	}
	i := b.itemAt(key)
	return i != nil && i.event.lacksText()
}

func (b *inbox) lookedUp(number uint64, a *native.SessionCallAnswer[native.SessionReadOneResult], now time.Time) {
	l := &b.lookup
	key, isOut := l.tries[number]
	if a == nil || !isOut {
		return
	}
	delete(l.tries, number)
	if r := a.Refusal; r != nil {
		if r.Code == native.SessionCallRefusalOtherMailbox {
			b.isElsewhere(&l.boxCall, callTo{aLookup, b.store}, number, r.MailboxID, now)
		} else {
			l.refused(*r, now, b.limits.spread)
		}
		return
	}
	delete(b.sentAway, callTo{aLookup, b.store})
	b.lookup = ciLookup{boxCall: boxCall{at: now}, tries: l.tries}
	if !b.isAsked(key) {
		return
	}
	switch r := a.Result; {
	case r.Message != nil:
		b.changesItem(key, func(c *native.SessionMailCopy, event **CIEvent) { c.Body, *event = r.Message.Body, nil })
	case r.Status == native.SessionReadOneStatusNotForYou:
		b.finishesUnseen(key)
	case r.Status == native.SessionReadOneStatusTooLarge:
		b.goesWithoutText(key, CIEventTooLarge)
	default:
		b.goesWithoutText(key, CIEventEnded)
	}
}

func (b *inbox) goesWithoutText(key string, reason CIEventReason) {
	b.changesItem(key, func(_ *native.SessionMailCopy, event **CIEvent) { *event = (*event).without(reason) })
}

func (b *inbox) changesItem(key string, change func(*native.SessionMailCopy, **CIEvent)) {
	if i := b.regiven.item(key); i != nil {
		change(&i.copy.SessionMailCopy, &i.event)
		return
	}
	i := b.itemAt(key)
	c := *i.copy
	change(&c, &i.event)
	i.copy = &c
}

func (b *inbox) finishesUnseen(key string) {
	b.finished = true
	if b.regiven.item(key) != nil {
		b.regiven.finishes(key)
		return
	}
	b.drops(func(i *boxItem) bool { return i.key == key })
	b.isFinished(key)
}

func (l ciLookup) clone() ciLookup {
	l.tries = maps.Clone(l.tries)
	return l
}
