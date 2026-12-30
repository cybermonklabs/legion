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
	key   string
	seq   uint64
	store string
	copy  *native.SessionMailCopy
	gap   *native.SessionMailPageGap
	fault *mailFault
	state entryState
	old   bool
	given uint64
	page  bool
	slept bool
	saved bool
}

type boxCall struct {
	number uint64
	tries  int
	at     time.Time
	beat   bool
	until  time.Time
	stale  bool
	isLeft bool
}

func (c *boxCall) goes(number uint64, now time.Time, least, most time.Duration, spread func(time.Duration) time.Duration) {
	c.number, c.until, c.stale, c.isLeft = number, time.Time{}, false, false
	c.at = now.Add(spread(doubled(least, c.tries, most)))
	c.tries++
}

func (c *boxCall) connected(now time.Time) {
	c.number, c.stale, c.isLeft, c.beat = 0, false, false, false
	c.at = c.earliest(now)
}

func (c *boxCall) earliest(at time.Time) time.Time {
	if c.until.After(at) {
		return c.until
	}
	return at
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
	judge                      func(native.SessionMailCopy) *mailFault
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

const (
	readFirst = iota
	readHigher
	readMore
	readGap
	readPutOff
	readAgain
)

type readCounts [readAgain + 1]uint64

type inbox struct {
	*mailbox
	ending     bool
	limits     boxLimits
	slept      bool
	answerGaps []string

	online    bool
	reads     bool
	listDue   bool
	sign      uint64
	first     listNumber
	items     []*boxItem
	run       uint64
	handing   *boxItem
	handingIn uint64
	restUntil time.Time
	pauses    map[string]time.Time
	gapHeard  bool
	saved     []native.SessionGapID
	refusals  map[string]*boxRefusal

	calls          uint64
	read           boxCall
	readAfter      *uint64
	readStore      string
	readReach      uint64
	readWanted     bool
	readForOther   bool
	receipt        boxCall
	placeFell      bool
	sent           native.SessionReceiptRequest
	toldHandled    *native.SessionHandled
	confirmedGaps  []native.SessionGapID
	receipts       uint64
	hostNumber     uint64
	beatAt         time.Time
	enteredAt      time.Time
	nothingMissing time.Time

	came       [2]uint64
	readsGone  readCounts
	oldsPutOff bool
}

func newInbox(session string, limits boxLimits) *inbox {
	return &inbox{
		mailbox: newMailbox(session), limits: limits, refusals: map[string]*boxRefusal{}, pauses: map[string]time.Time{},
	}
}

func (b *inbox) knows(gapID string) bool { return slices.Contains(b.answerGaps, gapID) }

func gapKey(id string) string { return "gap " + id }

func callID(number uint64) string { return fmt.Sprintf("%032x", number) }

func (b *inbox) holds(id string) bool {
	return b.refusals[id] != nil || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == id })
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
	b.run++
	b.connected()
	b.online, b.restUntil = true, time.Time{}
	b.restart(now, false)
}

func (b *inbox) disconnect() {
	b.run++
	b.connected()
	b.online = false
	b.restart(time.Time{}, false)
}

func (b *inbox) restart(now time.Time, sameConnection bool) {
	b.dropWaiting()
	for _, i := range b.items {
		i.old = true
	}
	for _, c := range []*boxCall{&b.read, &b.receipt} {
		switch {
		case !sameConnection:
			c.connected(now)
		case c.number != 0:
			c.stale, c.isLeft = true, true
		}
	}
	for _, r := range b.refusals {
		if sameConnection {
			r.number = 0
		} else {
			r.connected(now)
		}
	}
}

func (b *inbox) opens(sign uint64, first listNumber) {
	if sign != b.sign {
		b.shuts()
		b.sign, b.restUntil = sign, time.Time{}
		if b.read.number == 0 {
			b.read.at = b.read.until
		}
	}
	b.reads, b.first = true, first
}

func (b *inbox) shuts() {
	if b.reads {
		b.reads = false
		b.resets()
	}
}

func (b *inbox) resets() {
	b.again()
	b.dropWaiting()
	b.read.stale = true
}

func (b *inbox) readsAgain(at time.Time) {
	b.resets()
	b.restUntil = at
	if at.Before(b.read.at) {
		b.read.at = b.read.earliest(at)
	}
}

func (b *inbox) isFree(now time.Time) bool {
	return b.count(open) < b.limits.open && b.count(waiting) == 0 && b.count(putOff) == 0 && !now.Before(b.restUntil)
}

func (b *inbox) live(c liveCopy, whole native.SessionMailCopy, now time.Time) {
	if !b.online || b.ending {
		return
	}
	free := b.count(open)+b.count(waiting) < b.limits.open && b.count(putOff) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.page && i.state == waiting })
	switch b.arrives(c, b.first, free, b.holds) {
	case nextInLine:
		b.put(whole, false, now)
	case alreadyKnown:
		b.observed(whole, now)
	case dropped:
		if c.store == b.store {
			b.renumbers(c.id, c.Seq, now)
		}
	}
}

func (b *inbox) renumbers(id string, seq uint64, now time.Time) {
	if r := b.refusals[id]; r != nil && r.store != b.store {
		*r = boxRefusal{boxCall: boxCall{at: r.earliest(now), until: r.until}, seq: seq, store: b.store, reason: r.reason}
	}
}

func (b *inbox) put(c native.SessionMailCopy, page bool, now time.Time) {
	item := &boxItem{key: c.MessageID, seq: c.Seq, store: b.store, copy: &c, page: page}
	item.fault = b.limits.judge(c)
	if item.fault != nil && item.fault.silent {
		b.refuse(item, item.fault.reason, now)
		return
	}
	b.items = append(b.items, item)
}

func (b *inbox) observed(c native.SessionMailCopy, now time.Time) {
	if c.Session != b.session {
		return
	}
	b.renumbers(c.MessageID, c.Seq, now)
	hostHasIt := b.isDone(c.MessageID)
	for _, i := range b.items {
		if i.key == c.MessageID {
			if i.store != b.store {
				i.store, i.seq = b.store, c.Seq
				i.copy = &c
			}
			hostHasIt = i.state == open && i != b.handing
		}
	}
	if hostHasIt {
		b.hostNumber = max(b.hostNumber, c.Seq)
	}
}

func (b *inbox) refuse(i *boxItem, reason native.SessionRefuseReason, now time.Time) {
	seq, store := i.seq, i.store
	if first := b.numberOf(i.key); store != b.store && first != 0 {
		seq, store = first, b.store
	}
	b.refusals[i.key] = &boxRefusal{boxCall: boxCall{at: now}, seq: seq, store: store, reason: reason}
}

func (b *inbox) call(c *boxCall, now time.Time) uint64 {
	b.calls++
	c.goes(b.calls, now, b.limits.repeat, b.limits.repeatMost, b.limits.spread)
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
	c.tries = 0
	switch r.Code {
	case native.SessionCallRefusalUnavailable:
		c.until = c.earliest(now.Add(namedWait(waitOf(r.RetryAfterMs).wait, spread)))
		c.at = c.until
	case native.SessionCallRefusalNoList:
	default:
		c.beat = true
	}
}

func (b *inbox) readDue(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || b.listDue || !b.read.isDue(now) || now.Before(b.restUntil) && !isForOther || now.Before(b.until) {
		return false
	}
	if b.reading == noReading {
		return !b.ending || b.owes()
	}
	if b.ending {
		return false
	}
	if b.handing != nil && b.handingIn == b.run {
		return false
	}
	return b.reading == readingAgain || isForOther || b.isFree(now) && b.isMore()
}

func (b *inbox) owes() bool {
	for _, r := range b.refusals {
		if r.store == b.store {
			return true
		}
	}
	_, owes := b.confirms()
	return owes
}

func (b *inbox) isMore() bool {
	return b.readWanted || b.rests() || b.reach > b.number.Seq || b.otherStore || b.gapHeard
}

func (b *inbox) next(now time.Time) (due boxDue) {
	if b.ending {
		b.dropWaiting()
	}
	due.gives = b.giveNext(now)
	if b.readDue(now) {
		due.mail = b.nextRead(now)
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
	due.receipt, due.unsafe = b.nextReceipt(now)
	return due
}

func (b *inbox) countsRead() {
	why := readAgain
	switch {
	case b.reading == noReading:
		why = readFirst
	case b.reach > b.number.Seq:
		why = readHigher
	case b.rests():
		why = readMore
	case b.gapHeard:
		why = readGap
	case b.oldsPutOff:
		why = readPutOff
	}
	b.readsGone[why]++
	b.oldsPutOff = false
}

func (b *inbox) nextRead(now time.Time) *native.SessionMailRequest {
	b.countsRead()
	b.readAfter = nil
	request := native.SessionMailRequest{Reach: b.reach, After: map[string]uint64{}}
	if b.reading == readingStands {
		after := b.number.Seq
		b.readAfter, request.After[b.session] = &after, after
	}
	if b.readAfter != nil || b.reach != 0 {
		request.MailboxID = b.store
	}
	b.readForOther = b.readForOther || b.otherStore
	b.gapHeard, b.otherStore = false, false
	b.readWanted, b.readReach, b.readStore = true, b.reach, b.store
	request.RequestID = callID(b.call(&b.read, now))
	return &request
}

func (b *inbox) nextReceipt(now time.Time) (request *native.SessionReceiptRequest, unsafe bool) {
	at, wanted := b.confirms()
	if b.placeFell && at.Seq > b.sentMost {
		b.receipt, b.placeFell = boxCall{at: now}, false
	}
	if !wanted || !b.receipt.isDue(now) {
		return nil, false
	}
	if !b.isSafe(at) {
		b.receipt.at = now.Add(b.limits.spread(doubled(b.limits.repeat, b.receipt.tries, b.limits.repeatMost)))
		b.receipt.tries++
		if b.reading == readingStands {
			b.readsAgain(b.receipt.at)
		}
		return nil, true
	}
	b.shown = 0
	b.sent = native.SessionReceiptRequest{
		RequestID: callID(b.call(&b.receipt, now)), MailboxID: b.store, LogID: b.log,
		Places: map[string]native.SessionPlace{}, Gaps: slices.Clone(b.saved),
	}
	b.placeFell = false
	if at.Seq != 0 {
		b.sent.Places[b.session] = at
		b.sentMost = max(b.sentMost, at.Seq)
	}
	if !sameHandled(b.handled, b.toldHandled) {
		b.sent.Handled = b.handled
	}
	sent := b.sent
	return &sent, false
}

func sameHandled(a, b *native.SessionHandled) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (b *inbox) confirms() (at spot, wanted bool) {
	at, moves := b.place()
	return at, moves || len(b.saved) > 0 || !sameHandled(b.handled, b.toldHandled)
}

func (b *inbox) isSafe(at spot) bool {
	if at.Seq == 0 {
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
	if b.handing != nil {
		return nil
	}
	if at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.state == putOff }); at >= 0 {
		if now.Before(b.pauses[b.items[at].key]) || slices.ContainsFunc(b.items[at:], func(i *boxItem) bool { return i.state == open }) {
			return nil
		}
		for _, i := range b.items {
			if i.state == putOff {
				i.state = waiting
			}
		}
	}
	calls := b.count(open)
	for _, i := range b.items {
		if calls == b.limits.open {
			break
		}
		if i.state != waiting {
			continue
		}
		if now.Before(b.pauses[i.key]) {
			break
		}
		i.state = open
		i.given++
		b.handing, b.handingIn = i, b.run
		b.countsCopy(i)
		return []boxGive{{i.key, i.given}}
	}
	return gives
}

func (b *inbox) countsCopy(i *boxItem) {
	switch {
	case i.copy == nil || i.given > 1:
	case i.page:
		b.came[0]++
	default:
		b.came[1]++
	}
}

func (b *inbox) gave(key string, given uint64, failed bool, now time.Time) {
	i := b.handing
	if i == nil || i.key != key || i.given != given {
		return
	}
	if !failed && i.store == b.store {
		b.hostNumber = max(b.hostNumber, i.seq)
	}
	b.handing = nil
	if failed {
		b.said(key, given, boxNotNow, native.SessionRefuseReason{}, now)
	}
}

func (b *inbox) atHost() uint64 { return b.hostNumber }

func (b *inbox) said(key string, given uint64, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.key == key })
	if at < 0 || b.items[at].state != open || b.items[at].given != given {
		return
	}
	i := b.items[at]
	if word == boxNever && (i.gap != nil || i.fault != nil) {
		word = boxNotNow
	}
	if word == boxNotNow && !i.saved {
		b.putsOff(i, now)
		return
	}
	b.items = slices.Delete(b.items, at, at+1)
	switch {
	case i.gap != nil:
		if !i.saved {
			b.savesGap(native.SessionGapID{Session: i.gap.Session, GapID: i.gap.GapID})
		}
	case i.fault != nil:
		b.refuse(i, i.fault.reason, now)
	case word == boxNever:
		b.refuse(i, reason, now)
	default:
		b.finished(i.key, true)
		b.names(seenCopy{spot{Seq: i.copy.Seq, LogID: i.copy.LogID, LogSeq: i.copy.LogSeq}, i.key})
	}
}

func (b *inbox) savesGap(id native.SessionGapID) {
	if !slices.Contains(b.saved, id) {
		b.saved = append(b.saved, id)
	}
}

func (b *inbox) answerGapIsSaved(id native.SessionGapID, _ time.Time) {
	b.savesGap(id)
	b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), func(sent native.SessionGapID) bool { return sent == id })
	for _, i := range b.items {
		i.saved = i.saved || i.key == gapKey(id.GapID)
	}
	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return i.saved && i.state != open })
}

func (b *inbox) putsOff(i *boxItem, now time.Time) {
	maps.DeleteFunc(b.pauses, func(_ string, until time.Time) bool { return !now.Before(until) })
	b.pauses[i.key] = now.Add(b.limits.putOff)
	if i.copy != nil {
		seq := i.seq
		if i.store != b.store {
			seq = b.numberOf(i.key)
		}
		if seq == 0 {
			b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })
			return
		}
		b.hears(seq)
	}
	i.state = putOff
	b.restUntil = now.Add(b.limits.putOff)
	if i.old || b.reading == readingAgain {
		b.oldsPutOff = true
		b.readsAgain(b.restUntil)
	}
}

func (b *inbox) dropWaiting() {
	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return i.state != open })
}

func (b *inbox) paged(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.read.tries = 0
		if b.read.isLeft || b.moves(r.MailboxID, now) || stale {
			b.read.at = now
		}
		return false, nil
	case r != nil:
		b.read.refused(*r, now, b.limits.spread)
		return !stale, nil
	case a.Result.GapsFull:
		b.read.refused(native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: a.Result.RetryAfterMs}, now, b.limits.spread)
		b.gapsStand(a.Result.Gaps)
		if !stale {
			b.takesGaps(a.Result.Gaps)
		}
		return false, nil
	case stale:
		if b.store == "" {
			b.store = a.Result.MailboxID
		}
		b.pageIsDropped(*a.Result, b.readAfter)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), b.holds)
	if err != nil {
		return false, err
	}
	b.readWanted, b.readForOther = false, false
	if reach > b.readReach && store == b.store {
		b.reach = max(b.reach, reach)
	}
	b.otherStore = other
	if store != "" && store != b.store {
		b.entersStore(now)
	}
	for _, c := range a.Result.Copies {
		b.observed(c, now)
	}
	for _, i := range b.items {
		if i.copy != nil && i.store == b.store {
			b.takes(seenCopy{spot{Seq: i.seq, LogID: i.copy.LogID, LogSeq: i.copy.LogSeq}, i.key})
		}
	}
	if len(a.Result.Gaps) > 0 {
		b.gapHeard = false
	}
	b.read = boxCall{at: now}
	if i := b.handing; i != nil && (slices.ContainsFunc(a.Result.Copies, func(c native.SessionMailCopy) bool { return c.MessageID == i.key }) ||
		slices.ContainsFunc(a.Result.Gaps, func(g native.SessionMailPageGap) bool { return gapKey(g.GapID) == i.key })) {
		b.handingIn = b.run
	}
	b.gapsStand(a.Result.Gaps)
	b.takesGaps(a.Result.Gaps)
	b.confirmedGaps = nil
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.forget(false)
	maps.DeleteFunc(b.heard, func(h storeID, _ uint64) bool { return h.store != b.store && !b.holds(h.id) })
	return true, nil
}

func (b *inbox) isReadToTheEnd() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !i.saved })
}

func (b *inbox) gapsStand(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) {
			continue
		}
		isGap := func(told native.SessionGapID) bool { return told.GapID == g.GapID }
		if slices.ContainsFunc(b.confirmedGaps, isGap) {
			b.savesGap(native.SessionGapID{Session: g.Session, GapID: g.GapID})
		}
		b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), isGap)
	}
}

func (b *inbox) takesGaps(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		isGap := func(told native.SessionGapID) bool { return told.GapID == g.GapID }
		if b.knows(g.GapID) || slices.ContainsFunc(b.saved, isGap) ||
			slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }) {
			continue
		}
		slept := b.slept && g.Session == b.session && g.Kind == native.SessionMailGapKindLost
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) waitUntil(wait uint64, now time.Time) time.Time {
	if wait == 0 {
		return time.Time{}
	}
	return now.Add(namedWait(waitOf(wait).wait, b.limits.spread))
}

func (b *inbox) moves(store string, now time.Time) (moved bool) {
	if !b.moved(store) {
		return false
	}
	b.entersStore(now)
	return true
}

func (b *inbox) entersStore(now time.Time) {
	b.run++
	b.hostNumber, b.enteredAt, b.restUntil = 0, now, time.Time{}
	b.readForOther = false
	if b.placeFell {
		b.receipt, b.placeFell = boxCall{at: now}, false
	}
	b.restart(now, true)
}

func (b *inbox) receipted(number uint64, a *native.SessionCallAnswer[native.SessionPlaces], now time.Time) {
	if a == nil || !b.receipt.ends(number) {
		return
	}
	stale := b.receipt.stale
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.receipt.tries = 0
		if stale || b.moves(r.MailboxID, now) {
			b.receipt.at = now
		}
	case r != nil:
		b.receipt.refused(*r, now, b.limits.spread)
	case stale:
		b.receipt = boxCall{at: now}
	default:
		b.isReceived(*a.Result, now)
	}
}

func (b *inbox) isReceived(p native.SessionPlaces, now time.Time) {
	b.receipts++
	if b.sent.Handled != nil {
		b.toldHandled = b.sent.Handled
	}
	comes := b.read.number != 0 || b.reading != readingStands
	if comes {
		b.confirmedGaps = append(b.confirmedGaps, b.sent.Gaps...)
	}
	b.saved = slices.DeleteFunc(b.saved, func(g native.SessionGapID) bool { return slices.Contains(b.sent.Gaps, g) })
	place, isRead := p.Places[b.session]
	if isRead {
		if b.shown != 0 && b.shown <= place.Seq {
			place = b.ownBelow(b.shown)
		}
		b.confirmed(place, comes)
	}
	if at, _ := b.place(); place.Seq < max(at.Seq, b.sent.Places[b.session].Seq) {
		b.placeFell = true
	} else {
		b.receipt = boxCall{at: now}
	}
}

func (b *inbox) refusalAnswered(id string, number uint64, a *native.SessionCallAnswer[native.SessionRefuseResult], now time.Time) {
	r := b.refusals[id]
	if r == nil || a == nil || !r.ends(number) {
		return
	}
	switch refusal := a.Refusal; {
	case refusal != nil && refusal.Code == native.SessionCallRefusalOtherMailbox:
		r.tries = 0
		if b.moves(refusal.MailboxID, now) {
			r.at = now
		}
	case refusal != nil:
		r.refused(*refusal, now, b.limits.spread)
	default:
		delete(b.refusals, id)
		b.finished(id, false)
	}
}

type boxBeat struct {
	at       time.Time
	unknown  bool
	store    string
	newest   uint64
	gaps     bool
	receipts uint64
	confirms bool
}

func (b *inbox) freed(now time.Time) {
	release := func(c *boxCall) {
		if c.beat {
			c.beat, c.at = false, now
		}
	}
	release(&b.read)
	release(&b.receipt)
	for _, r := range b.refusals {
		release(&r.boxCall)
	}
}

func (b *inbox) beats(h boxBeat, now time.Time) {
	if !h.at.After(b.beatAt) {
		return
	}
	b.beatAt = h.at
	if !b.online || h.unknown || h.store != b.store && h.at.Before(b.enteredAt) {
		return
	}
	if h.store != b.store {
		if b.store == "" {
			b.store = h.store
		} else {
			b.moves(h.store, now)
		}
	}
	b.hears(h.newest)
	hasGap := len(b.answerGaps) > 0 || len(b.saved) > 0 || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil })
	if h.gaps && !hasGap && h.receipts == b.receipts {
		b.gapHeard = true
	}
	if h.confirms && !h.gaps && !hasGap && b.hostHasAll(h.newest) {
		b.nothingMissing = h.at
	}
}

func (b *inbox) hostHasAll(newest uint64) bool {
	return !b.ending && b.reading == readingStands && newest <= b.number.Seq && !b.isMore() &&
		b.handing == nil && b.count(waiting) == 0 && b.count(putOff) == 0
}

func (b *inbox) wake(now time.Time) (at time.Time) {
	soon := func(t time.Time) {
		if t.After(now) && (at.IsZero() || t.Before(at)) {
			at = t
		}
	}
	soon(b.restUntil)
	for _, i := range b.items {
		soon(b.pauses[i.key])
	}
	soon(b.until)
	if b.online {
		soon(b.read.at)
		soon(b.receipt.at)
		for _, r := range b.refusals {
			soon(r.at)
		}
	}
	return at
}
