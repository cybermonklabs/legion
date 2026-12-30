package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type boxWord int

const (
	boxHandled boxWord = iota
	boxNotNow
	boxNever
)

type boxItem struct {
	key    string
	seq    uint64
	store  string
	copy   *native.SessionMailCopy
	gap    *native.SessionMailGap
	reason *native.SessionRefuseReason
	state  entryState
	old    bool
	given  uint64
}

type boxCall struct {
	number uint64
	tries  int
	at     time.Time
	beat   bool
}

type boxRefusal struct {
	boxCall
	seq    uint64
	store  string
	reason native.SessionRefuseReason
}

type boxLimits struct {
	open                       int
	putOff, repeat, repeatMost time.Duration
	spread                     func(time.Duration) time.Duration
	judge                      func(native.SessionMailCopy) (reason *native.SessionRefuseReason, silent bool)
}

type boxGive struct {
	key   string
	given uint64
}

type boxDue struct {
	gives    []boxGive
	mail     *native.SessionMailRequest
	receipt  *native.SessionReceiptRequest
	refusals []native.SessionRefuseRequest
	unsafe   bool
}

type inbox struct {
	*mailbox
	limits boxLimits

	online    bool
	listed    bool
	first     listNumber
	items     []*boxItem
	putOffs   uint64
	restFrom  int
	restUntil time.Time
	gapHeard  bool
	saved     []native.SessionMailGap
	refusals  map[string]*boxRefusal

	calls       uint64
	read        boxCall
	readAfter   *uint64
	receipt     boxCall
	sentHandled *native.SessionHandled
	toldHandled *native.SessionHandled
	sentGaps    []native.SessionMailGap
	answeredAt  uint64
}

func newInbox(session string, limits boxLimits) *inbox {
	return &inbox{mailbox: newMailbox(session), limits: limits, refusals: map[string]*boxRefusal{}}
}

func gapKey(g native.SessionMailGap) string { return fmt.Sprintf("gap %+v", g) }

func callID(number uint64) string { return fmt.Sprintf("%032x", number) }

func (b *inbox) holds(id string) bool {
	r := b.refusals[id]
	return r != nil && r.store == b.store || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == id })
}

func (b *inbox) count(state entryState) (n int) {
	for _, i := range b.items {
		if i.state == state {
			n++
		}
	}
	return n
}

func (b *inbox) connect(now time.Time) {
	b.connected()
	b.online, b.gapHeard, b.restUntil = true, false, time.Time{}
	b.dropWaiting()
	for _, i := range b.items {
		i.old = true
	}
	b.read, b.receipt = boxCall{at: now}, boxCall{at: now}
	for _, r := range b.refusals {
		r.boxCall = boxCall{at: now}
	}
}

func (b *inbox) disconnect() {
	b.connected()
	b.online, b.listed = false, false
	b.dropWaiting()
	b.read, b.receipt = boxCall{}, boxCall{}
	for _, r := range b.refusals {
		r.boxCall = boxCall{}
	}
}

func (b *inbox) list(first listNumber) { b.listed, b.first = true, first }

func (b *inbox) isFree(now time.Time) bool {
	return b.count(open) < b.limits.open && b.count(waiting) == 0 && b.count(putOff) == 0 && !now.Before(b.restUntil)
}

func (b *inbox) live(c liveCopy, whole native.SessionMailCopy, now time.Time) {
	if !b.online {
		return
	}
	if b.arrives(c, b.first, b.isFree(now), b.holds) == nextInLine {
		b.put(whole, now)
	}
}

func (b *inbox) put(c native.SessionMailCopy, now time.Time) {
	item := &boxItem{key: c.MessageID, seq: c.Seq, store: b.store, copy: &c}
	if r := b.refusals[c.MessageID]; r != nil {
		b.refuse(item, r.reason, now)
		return
	}
	reason, silent := b.limits.judge(c)
	if reason != nil && silent {
		b.refuse(item, *reason, now)
		return
	}
	item.reason = reason
	b.items = append(b.items, item)
}

func (b *inbox) refuse(i *boxItem, reason native.SessionRefuseReason, now time.Time) {
	b.refusals[i.key] = &boxRefusal{boxCall: boxCall{at: now}, seq: i.seq, store: i.store, reason: reason}
}

func (b *inbox) call(c *boxCall, now time.Time) uint64 {
	b.calls++
	c.number, c.beat = b.calls, false
	c.at = now.Add(b.limits.spread(doubled(b.limits.repeat, c.tries, b.limits.repeatMost)))
	c.tries++
	return c.number
}

func (c *boxCall) ends(number uint64) bool {
	if number == 0 || c.number != number {
		return false
	}
	c.number = 0
	return true
}

func (c *boxCall) isDue(now time.Time) bool { return !c.beat && !now.Before(c.at) }

func (c *boxCall) refused(r native.SessionCallRefusal, now time.Time, spread func(time.Duration) time.Duration) {
	switch r.Code {
	case native.SessionCallRefusalUnavailable:
		c.tries, c.at = 0, now.Add(spread(waitOf(r.RetryAfterMs).wait))
	case native.SessionCallRefusalNoList:
	default:
		c.beat = true
	}
}

func (b *inbox) readDue(now time.Time) bool {
	if !b.online || !b.listed || !b.read.isDue(now) {
		return false
	}
	if b.reading == noReading {
		return true
	}
	if now.Before(b.until) {
		return false
	}
	return b.reading == readingAgain || b.isFree(now) && b.isMore()
}

func (b *inbox) isMore() bool {
	return b.rests() || b.reach > b.number.Seq || b.otherStore || b.gapHeard
}

func (b *inbox) next(now time.Time) (due boxDue) {
	due.gives = b.giveNext(now)
	if b.readDue(now) {
		b.readAfter = nil
		request := native.SessionMailRequest{Reach: b.reach, After: map[string]uint64{}}
		if b.reading == readingStands {
			after := b.number.Seq
			b.readAfter, request.After[b.session] = &after, after
		}
		if b.readAfter != nil || b.reach != 0 {
			request.MailboxID = b.store
		}
		b.gapHeard = false
		request.RequestID = callID(b.call(&b.read, now))
		due.mail = &request
	}
	if !b.online || b.reading == noReading {
		return due
	}
	for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
		if r := b.refusals[id]; r.store == b.store && r.isDue(now) {
			due.refusals = append(due.refusals, native.SessionRefuseRequest{
				RequestID: callID(b.call(&r.boxCall, now)), MailboxID: b.store, Session: b.session, Seq: r.seq, Reason: r.reason,
			})
		}
	}
	if at, wanted := b.confirms(); wanted && b.receipt.isDue(now) {
		if !b.isSafe(at) {
			due.unsafe = true
			b.again()
			b.receipt.tries++
			b.read.at = now.Add(b.limits.spread(doubled(b.limits.repeat, b.receipt.tries-1, b.limits.repeatMost)))
			b.receipt.at = b.read.at
			return due
		}
		b.sentHandled, b.sentGaps = b.handled, slices.Clone(b.saved)
		request := native.SessionReceiptRequest{
			RequestID: callID(b.call(&b.receipt, now)), MailboxID: b.store, LogID: b.log,
			Places: map[string]native.SessionPlace{}, Gaps: b.sentGaps,
		}
		if at.Seq != 0 {
			request.Places[b.session] = at
		}
		if b.handled != nil && !sameHandled(b.handled, b.toldHandled) {
			request.Handled = b.handled
		}
		due.receipt = &request
	}
	return due
}

func sameHandled(a, b *native.SessionHandled) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (b *inbox) confirms() (at spot, wanted bool) {
	at, moves := b.place()
	return at, moves || len(b.saved) > 0 || !sameHandled(b.handled, b.toldHandled)
}

func (b *inbox) isSafe(at spot) bool {
	if at.Seq <= b.answered.Seq {
		return true
	}
	for _, i := range b.items {
		if i.copy != nil && i.store == b.store && i.seq <= at.Seq {
			return false
		}
	}
	for _, r := range b.refusals {
		if r.store == b.store && r.seq <= at.Seq {
			return false
		}
	}
	return b.isWithin(at)
}

func (b *inbox) giveNext(now time.Time) (gives []boxGive) {
	if b.count(putOff) > 0 {
		if slices.ContainsFunc(b.items[b.restFrom:], func(i *boxItem) bool { return i.state == open }) || now.Before(b.restUntil) {
			return nil
		}
		for _, i := range b.items {
			if i.state == putOff {
				i.state = waiting
			}
		}
	}
	if !b.online || now.Before(b.restUntil) {
		return nil
	}
	calls := b.count(open)
	for _, i := range b.items {
		if calls == b.limits.open {
			break
		}
		if i.state != waiting {
			continue
		}
		calls++
		i.state, i.old = open, false
		i.given++
		gives = append(gives, boxGive{i.key, i.given})
	}
	return gives
}

func (b *inbox) said(key string, given uint64, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.key == key })
	if at < 0 || b.items[at].state != open || b.items[at].given != given {
		return
	}
	i := b.items[at]
	if word == boxNever && (i.gap != nil || i.reason != nil) {
		word = boxNotNow
	}
	if word == boxNotNow {
		b.putsOff(at, now)
		return
	}
	b.remove(at)
	switch {
	case i.gap != nil:
		b.saved = append(b.saved, *i.gap)
	case i.reason != nil:
		b.refuse(i, *i.reason, now)
	case word == boxNever:
		b.refuse(i, reason, now)
	default:
		b.finished(i.key, true)
	}
}

func (b *inbox) remove(at int) {
	b.items = slices.Delete(b.items, at, at+1)
	if b.restFrom > at {
		b.restFrom--
	}
}

func (b *inbox) putsOff(at int, now time.Time) {
	i := b.items[at]
	b.putOffs++
	b.restUntil = now.Add(b.limits.putOff)
	if i.old || b.reading == readingAgain {
		if b.reading == readingStands {
			b.again()
			b.read.at = b.restUntil
		}
		b.remove(at)
		b.dropWaiting()
		return
	}
	if b.count(putOff) == 0 || at < b.restFrom {
		b.restFrom = at
	}
	i.state = putOff
}

func (b *inbox) dropWaiting() {
	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return i.state != open })
	b.restFrom = 0
}

func (b *inbox) paged(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (told error) {
	if a == nil || !b.read.ends(number) {
		return nil
	}
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.moves(r.MailboxID, now)
		return nil
	case r != nil:
		b.read.refused(*r, now, b.limits.spread)
		return nil
	}
	fresh, err := b.page(*a.Result, b.readAfter, now, b.holds)
	if err != nil {
		return err
	}
	b.read = boxCall{at: now}
	gaps := slices.DeleteFunc(slices.Clone(a.Result.Gaps), func(g native.SessionMailGap) bool {
		return b.holds(gapKey(g)) || slices.Contains(b.saved, g)
	})
	for _, g := range gaps {
		b.items = append(b.items, &boxItem{key: gapKey(g), gap: &g})
	}
	for _, c := range fresh {
		b.put(c, now)
	}
	b.forget(false)
	return nil
}

func (b *inbox) moves(store string, now time.Time) {
	if store == b.store {
		return
	}
	b.moved(store)
	b.dropWaiting()
	b.read, b.receipt = boxCall{at: now}, boxCall{at: now}
}

func (b *inbox) receipted(number uint64, a *native.SessionCallAnswer[native.SessionPlaces], now time.Time) {
	if a == nil || !b.receipt.ends(number) {
		return
	}
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.moves(r.MailboxID, now)
	case r != nil:
		b.receipt.refused(*r, now, b.limits.spread)
	default:
		b.receipt = boxCall{at: now}
		b.answeredAt = b.calls
		b.toldHandled = b.sentHandled
		b.saved = slices.DeleteFunc(b.saved, func(g native.SessionMailGap) bool { return slices.Contains(b.sentGaps, g) })
		if place, reads := a.Result.Places[b.session]; reads {
			b.confirmed(place, b.read.number != 0)
		}
	}
}

func (b *inbox) refusalAnswered(id string, number uint64, a *native.SessionCallAnswer[native.SessionRefuseResult], now time.Time) {
	r := b.refusals[id]
	if r == nil || a == nil || !r.ends(number) {
		return
	}
	switch refusal := a.Refusal; {
	case refusal != nil && refusal.Code == native.SessionCallRefusalOtherMailbox:
		b.moves(refusal.MailboxID, now)
	case refusal != nil:
		r.refused(*refusal, now, b.limits.spread)
	default:
		delete(b.refusals, id)
		b.finished(id, false)
	}
}

type boxBeat struct {
	store  string
	newest uint64
	gaps   bool
	asked  uint64
}

func (b *inbox) beats(h boxBeat, now time.Time) {
	if !b.online {
		return
	}
	for _, c := range append(slices.Collect(b.refusalCalls()), &b.read, &b.receipt) {
		if c.beat {
			c.beat, c.at = false, now
		}
	}
	if h.store != b.store {
		if b.store == "" {
			b.store = h.store
		} else {
			b.moves(h.store, now)
		}
	}
	b.hears(h.newest)
	hasGap := len(b.saved) > 0 || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil })
	if h.gaps && !hasGap && h.asked >= b.answeredAt {
		b.gapHeard = true
	}
}

func (b *inbox) refusalCalls() func(yield func(*boxCall) bool) {
	return func(yield func(*boxCall) bool) {
		for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
			if !yield(&b.refusals[id].boxCall) {
				return
			}
		}
	}
}

func (b *inbox) wake(now time.Time) (at time.Time) {
	soon := func(t time.Time) {
		if t.After(now) && (at.IsZero() || t.Before(at)) {
			at = t
		}
	}
	soon(b.restUntil)
	soon(b.until)
	if b.online {
		soon(b.read.at)
		soon(b.receipt.at)
		for c := range b.refusalCalls() {
			soon(c.at)
		}
	}
	return at
}
