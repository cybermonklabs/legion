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
	copy  *native.SessionMailCopy
	gap   *native.SessionMailPageGap
	fault *mailFault
	state entryState
	old   bool
	given uint64
	page  bool
	slept bool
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
	given     uint64
	restUntil time.Time
	pauses    map[string]time.Time
	gapHeard  bool
	saved     []native.SessionGapID
	knownGaps map[string]bool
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
	receipts       uint64
	beatAt         time.Time
	enteredAt      time.Time
	pagedAt        time.Time
	nothingMissing time.Time

	came       [2]uint64
	readsGone  readCounts
	oldsPutOff bool
}

func newInbox(session string, limits boxLimits) *inbox {
	return &inbox{
		mailbox: newMailbox(session), limits: limits, refusals: map[string]*boxRefusal{}, pauses: map[string]time.Time{}, knownGaps: map[string]bool{},
	}
}

func (b *inbox) knows(gapID string) bool { return slices.Contains(b.answerGaps, gapID) }

func gapKey(id string) string { return "gap " + id }

func callID(number uint64) string { return fmt.Sprintf("%032x", number) }

func (b *inbox) count(state entryState) (n int) {
	for _, i := range b.items {
		if i.state == state {
			n++
		}
	}
	return n
}

func (b *inbox) connect(now time.Time) { if broken == "F3" { b.connect__100(now); return }; if broken == "F3-read" { b.connect__154(now); return };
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

func (b *inbox) restart(now time.Time, sameConnection bool) { if broken == "rec-34" { b.restart__29(now, sameConnection); return }; if broken == "v38-20" { b.restart__159(now, sameConnection); return }; if broken == "v38-21" { b.restart__160(now, sameConnection); return };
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

func (b *inbox) opens(sign uint64, first listNumber) { if broken == "rec-47" { b.opens__44(sign, first); return }; if broken == "rec-48" { b.opens__45(sign, first); return }; if broken == "F14" { b.opens__80(sign, first); return }; if broken == "v38-45" { b.opens__167(sign, first); return };
	if sign != b.sign {
		b.shuts()
		b.sign, b.restUntil = sign, time.Time{}
		b.read.tries, b.read.at = 0, b.read.until
	}
	b.reads, b.first = true, first
}

func (b *inbox) shuts() {
	if b.reads {
		b.reads = false
		b.resets()
	}
}

func (b *inbox) resets() { if broken == "v35-40" { b.resets__142(); return };
	b.again()
	b.dropWaiting()
	b.read.stale = true
}

func (b *inbox) readsAgain(at time.Time) { if broken == "v38-22" { b.readsAgain__161(at); return };
	b.resets()
	b.restUntil = at
	if at.Before(b.read.at) {
		b.read.at = b.read.earliest(at)
	}
}

func (b *inbox) isFree(now time.Time) bool {
	return b.count(open) < b.limits.open && b.count(waiting) == 0 && b.count(putOff) == 0 && !now.Before(b.restUntil)
}

func (b *inbox) live(c liveCopy, whole native.SessionMailCopy, now time.Time) { if broken == "core-end-live" { b.live__148(c, whole, now); return };
	if !b.online || b.ending {
		return
	}
	free := b.count(open)+b.count(waiting) < b.limits.open && b.count(putOff) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.page && i.state == waiting })
	if b.arrives(c, b.first, free, b.calls, b.isHeld) == nextInLine {
		b.put(whole, false, now)
	}
	b.readsWhatIsHeardOf(now)
}

func (b *inbox) readsWhatIsHeardOf(now time.Time) { if broken == "rec-43" { b.readsWhatIsHeardOf__38(now); return };
	if b.reading == readingStands && b.isOwedARead(b.number.Seq, b.isHeld) {
		b.resets()
		b.restUntil = now
	}
}

func (b *inbox) put(c native.SessionMailCopy, page bool, now time.Time) {
	item := &boxItem{key: c.MessageID, copy: &c, page: page}
	item.fault = b.limits.judge(c)
	if item.fault != nil && item.fault.silent {
		b.refuse(item, item.fault.reason, now)
		return
	}
	b.items = append(b.items, item)
}

func (b *inbox) refuse(i *boxItem, reason native.SessionRefuseReason, now time.Time) { if broken == "rec-13" { b.refuse__12(i, reason, now); return };
	b.refusals[i.key] = &boxRefusal{boxCall: boxCall{at: now}, store: b.store, reason: reason}
}

func (b *inbox) isHeld(id string) bool { if broken == "rev-11" { return b.isHeld__60(id) }; if broken == "rev-12" { return b.isHeld__61(id) }; if broken == "mailbox34-58" { return b.isHeld__75(id) };
	return b.refusals[id] != nil || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.copy != nil && i.key == id })
}

func (b *inbox) isSaved(i *boxItem) bool { return i.gap != nil && b.knownGaps[i.gap.GapID] }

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

func (c *boxCall) refused(r native.SessionCallRefusal, now time.Time, spread func(time.Duration) time.Duration) { if broken == "mailbox34-67" { c.refused__136(r, now, spread); return }; if broken == "v35-5" { c.refused__141(r, now, spread); return }; if broken == "list35-7" { c.refused__143(r, now, spread); return }; if broken == "F14-tries" { c.refused__147(r, now, spread); return };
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

func (b *inbox) readDue(now time.Time) bool { if broken == "v39-32" { return b.readDue__96(now) }; if broken == "v39-33" { return b.readDue__97(now) }; if broken == "core-end-page" { return b.readDue__150(now) }; if broken == "core-end-more" { return b.readDue__151(now) }; if broken == "F2-read" { return b.readDue__153(now) }; if broken == "again-1" { return b.readDue__179(now) }; if broken == "again-2" { return b.readDue__180(now) }; if broken == "again-3" { return b.readDue__181(now) };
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

func (b *inbox) owes() bool { if broken == "rec-35" { return b.owes__30() }; if broken == "core-end-refusal" { return b.owes__81() };
	for id := range b.refusals {
		if b.numberOf(id) != 0 {
			return true
		}
	}
	_, owes := b.confirms()
	return owes || b.reading == noReading && b.placeBelow(b.ownEnd()).Seq > b.stands.Seq
}

func (b *inbox) isMore() bool {
	return b.readWanted || b.rests() || b.reach > b.number.Seq || b.otherStore || b.gapHeard
}

func (b *inbox) next(now time.Time) (due boxDue) { if broken == "rec-33" { return b.next__28(now) }; if broken == "mailbox34-59" { return b.next__76(now) }; if broken == "core-end-gives" { return b.next__149(now) }; if broken == "v39-16" { return b.next__172(now) };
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
		r, seq := b.refusals[id], b.numberOf(id)
		if seq != 0 && r.store != b.store {
			r.boxCall, r.store = boxCall{at: r.earliest(now), until: r.until}, b.store
		}
		if seq != 0 && r.isDue(now) {
			due.refusals = append(due.refusals, native.SessionRefuseRequest{
				RequestID: callID(b.call(&r.boxCall, now)), MailboxID: b.store, Session: b.session, Seq: seq, Reason: r.reason,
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

func (b *inbox) nextReceipt(now time.Time) (request *native.SessionReceiptRequest, unsafe bool) { if broken == "v35-0" { return b.nextReceipt__138(now) }; if broken == "v35-4" { return b.nextReceipt__140(now) }; if broken == "v39-4" { return b.nextReceipt__170(now) };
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
		Places: map[string]native.SessionPlace{}, Gaps: b.owedGaps(),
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
	return at, moves || len(b.owedGaps()) > 0 || !sameHandled(b.handled, b.toldHandled)
}

func (b *inbox) owedGaps() []native.SessionGapID { if broken == "rec-30" { return b.owedGaps__27() };
	return slices.DeleteFunc(slices.Clone(b.saved), func(g native.SessionGapID) bool { return b.knows(g.GapID) })
}

func (b *inbox) isSafe(at spot) bool { if broken == "rec-38" { return b.isSafe__33(at) }; if broken == "rec-39" { return b.isSafe__34(at) };
	if at.Seq == 0 {
		return true
	}
	isUpToIt := func(seq uint64) bool { return seq != 0 && seq <= at.Seq }
	for _, i := range b.items {
		if i.copy != nil && isUpToIt(b.numberOf(i.key)) {
			return false
		}
	}
	for id := range b.refusals {
		if isUpToIt(b.numberOf(id)) {
			return false
		}
	}
	return b.isWithin(at)
}

func (b *inbox) giveNext(now time.Time) (gives []boxGive) { if broken == "rec-52" { return b.giveNext__49(now) };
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
		b.countsCopy(i)
		b.given++
		i.given = b.given
		b.handing, b.handingIn = i, b.run
		return []boxGive{{i.key, i.given}}
	}
	return gives
}

func (b *inbox) countsCopy(i *boxItem) {
	switch {
	case i.copy == nil || i.given != 0:
	case i.page:
		b.came[0]++
	default:
		b.came[1]++
	}
}

func (b *inbox) gave(key string, given uint64, failed bool, now time.Time) { if broken == "rec-49" { b.gave__46(key, given, failed, now); return }; if broken == "rec-51" { b.gave__48(key, given, failed, now); return };
	if b.handing == nil || b.handing.key != key || b.handing.given != given {
		return
	}
	b.handing = nil
	switch i := b.openItem(key, given); {
	case i == nil:
	case failed:
		b.answers(i, boxNotNow, native.SessionRefuseReason{}, now)
	case i.copy != nil:
		b.isHad(key)
	}
}

func (b *inbox) openItem(key string, given uint64) *boxItem {
	at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.key == key && i.state == open && i.given == given })
	if at < 0 {
		return nil
	}
	return b.items[at]
}

func (b *inbox) said(key string, given uint64, word boxWord, reason native.SessionRefuseReason, now time.Time) { if broken == "rec-50" { b.said__47(key, given, word, reason, now); return };
	i := b.openItem(key, given)
	if i == nil {
		return
	}
	if i.copy != nil {
		b.isHad(key)
	}
	b.answers(i, word, reason, now)
}

func (b *inbox) answers(i *boxItem, word boxWord, reason native.SessionRefuseReason, now time.Time) { if broken == "rev-13" { b.answers__62(i, word, reason, now); return }; if broken == "rev-14" { b.answers__63(i, word, reason, now); return };
	if word == boxNever && (i.gap != nil || i.fault != nil) {
		word = boxNotNow
	}
	if word == boxNotNow && !b.isSaved(i) {
		b.putsOff(i, now)
		return
	}
	b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })
	switch {
	case i.gap != nil:
		if !b.isSaved(i) {
			b.savesGap(native.SessionGapID{Session: i.gap.Session, GapID: i.gap.GapID})
		}
	case i.fault != nil:
		b.refuse(i, i.fault.reason, now)
	case word == boxNever:
		b.refuse(i, reason, now)
	default:
		b.isHandled(i.key)
	}
}

func (b *inbox) savesGap(id native.SessionGapID) { if broken == "mailbox34-27" { b.savesGap__127(id); return };
	b.knownGaps[id.GapID] = true
	if !slices.Contains(b.saved, id) {
		b.saved = append(b.saved, id)
	}
}

func (b *inbox) answerGapIsSaved(id native.SessionGapID, _ time.Time) {
	b.savesGap(id)
	b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), func(sent native.SessionGapID) bool { return sent == id })
	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return b.isSaved(i) && i.state != open })
}

func (b *inbox) putsOff(i *boxItem, now time.Time) { if broken == "rec-53" { b.putsOff__42(i, now); return }; if broken == "v39-30" { b.putsOff__95(i, now); return }; if broken == "v39-39" { b.putsOff__99(i, now); return };
	maps.DeleteFunc(b.pauses, func(_ string, until time.Time) bool { return !now.Before(until) })
	b.pauses[i.key] = now.Add(b.limits.putOff)
	if i.copy != nil {
		seq := b.numberOf(i.key)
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

func (b *inbox) paged(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) { if broken == "v39-15" { return b.paged__92(number, a, now) }; if broken == "v39-18" { return b.paged__101(number, a, now) }; if broken == "mailbox34-4" { return b.paged__111(number, a, now) }; if broken == "mailbox34-28" { return b.paged__128(number, a, now) }; if broken == "mailbox34-29" { return b.paged__129(number, a, now) }; if broken == "mailbox34-63" { return b.paged__132(number, a, now) }; if broken == "mailbox34-64" { return b.paged__133(number, a, now) }; if broken == "mailbox34-65" { return b.paged__134(number, a, now) }; if broken == "v38-6" { return b.paged__155(number, a, now) }; if broken == "v38-24" { return b.paged__163(number, a, now) }; if broken == "v39-23" { return b.paged__173(number, a, now) }; if broken == "v39-28" { return b.paged__174(number, a, now) }; if broken == "v39-37" { return b.paged__176(number, a, now) }; if broken == "v44-1" { return b.paged__178(number, a, now) }; if broken == "again-4" { return b.paged__182(number, a, now) };
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) isReadToTheEnd() bool { if broken == "rev-15" { return b.isReadToTheEnd__64() }; if broken == "mailbox34-21" { return b.isReadToTheEnd__102() }; if broken == "mailbox34-22" { return b.isReadToTheEnd__103() }; if broken == "mailbox34-23" { return b.isReadToTheEnd__104() }; if broken == "mailbox34-24" { return b.isReadToTheEnd__105() }; if broken == "mailbox34-26" { return b.isReadToTheEnd__106() }; if broken == "mailbox34-19" { return b.isReadToTheEnd__125() }; if broken == "mailbox34-20" { return b.isReadToTheEnd__126() };
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) })
}

func (b *inbox) forget() { if broken == "rec-26" { b.forget__23(); return }; if broken == "rec-27" { b.forget__24(); return };
	if b.read.number == 0 && b.reading == readingStands {
		b.forgets(b.answered.Seq, b.isHeld)
	}
}

func (b *inbox) gapsStand(gaps []native.SessionMailPageGap) { if broken == "rec-29" { b.gapsStand__26(gaps); return }; if broken == "v39-21" { b.gapsStand__94(gaps); return };
	for _, g := range gaps {
		if !b.knownGaps[g.GapID] {
			continue
		}
		b.savesGap(native.SessionGapID{Session: g.Session, GapID: g.GapID})
		b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), func(told native.SessionGapID) bool { return told.GapID == g.GapID })
	}
}

func (b *inbox) takesGaps(gaps []native.SessionMailPageGap) { if broken == "rec-28" { b.takesGaps__25(gaps); return }; if broken == "mailbox34-0" { b.takesGaps__107(gaps); return }; if broken == "mailbox34-1" { b.takesGaps__108(gaps); return }; if broken == "mailbox34-2" { b.takesGaps__109(gaps); return }; if broken == "mailbox34-3" { b.takesGaps__110(gaps); return }; if broken == "mailbox34-5" { b.takesGaps__112(gaps); return };
	for _, g := range gaps {
		if b.knows(g.GapID) || b.knownGaps[g.GapID] ||
			slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }) {
			continue
		}
		slept := b.slept && g.Session == b.session && g.Kind == native.SessionMailGapKindLost
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) waitUntil(wait uint64, now time.Time) time.Time { if broken == "mailbox34-66" { return b.waitUntil__135(wait, now) };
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

func (b *inbox) entersStore(now time.Time) { if broken == "v38-19" { b.entersStore__86(now); return }; if broken == "v38-23" { b.entersStore__162(now); return };
	b.run++
	b.enteredAt, b.restUntil = now, time.Time{}
	b.readForOther = false
	if b.placeFell {
		b.receipt, b.placeFell = boxCall{at: now}, false
	}
	b.restart(now, true)
}

func (b *inbox) receipted(number uint64, a *native.SessionCallAnswer[native.SessionPlaces], now time.Time) { if broken == "rec-37" { b.receipted__32(number, a, now); return }; if broken == "v38-7" { b.receipted__85(number, a, now); return }; if broken == "v38-25" { b.receipted__164(number, a, now); return }; if broken == "v39-38" { b.receipted__177(number, a, now); return };
	if a == nil || !b.receipt.ends(number) {
		return
	}
	stale := b.receipt.stale
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.receipt.tries = 0
		b.otherStore = b.otherStore || stale && r.MailboxID != b.store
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

func (b *inbox) isReceived(p native.SessionPlaces, now time.Time) { if broken == "v39-3" { b.isReceived__87(p, now); return }; if broken == "v35-1" { b.isReceived__139(p, now); return }; if broken == "v38-12" { b.isReceived__157(p, now); return };
	b.receipts++
	if b.sent.Handled != nil {
		b.toldHandled = b.sent.Handled
	}
	b.saved = slices.DeleteFunc(b.saved, func(g native.SessionGapID) bool { return slices.Contains(b.sent.Gaps, g) })
	place, isRead := p.Places[b.session]
	if isRead {
		if b.shown != 0 && b.shown <= place.Seq {
			place = b.placeBelow(b.shown)
		}
		b.confirmed(place)
		b.forget()
	}
	if at, _ := b.place(); place.Seq < max(at.Seq, b.sent.Places[b.session].Seq) {
		b.placeFell = true
	} else {
		b.receipt = boxCall{at: now}
	}
}

func (b *inbox) refusalAnswered(id string, number uint64, a *native.SessionCallAnswer[native.SessionRefuseResult], now time.Time) { if broken == "v38-8" { b.refusalAnswered__156(id, number, a, now); return }; if broken == "v38-26" { b.refusalAnswered__165(id, number, a, now); return };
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
		b.isRefused(id)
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

func (b *inbox) beats(h boxBeat, now time.Time) { if broken == "rec-36" { b.beats__31(h, now); return }; if broken == "wait-1" { b.beats__65(h, now); return }; if broken == "wait-2" { b.beats__66(h, now); return }; if broken == "F5-mail" { b.beats__83(h, now); return }; if broken == "v38-5" { b.beats__84(h, now); return };
	if !h.at.After(b.beatAt) {
		return
	}
	b.beatAt = h.at
	if !b.online || h.unknown {
		return
	}
	switch {
	case h.store == b.store:
	case b.store == "":
		b.enters(h.store)
	case h.at.Before(b.enteredAt), !b.until.IsZero() && h.at.Before(b.pagedAt):
		b.otherStore = true
		return
	default:
		b.moves(h.store, now)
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

func (b *inbox) hostHasAll(newest uint64) bool { if broken == "v38-17" { return b.hostHasAll__158(newest) };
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

func (b *inbox) refuse__12(i *boxItem, reason native.SessionRefuseReason, now time.Time) {
	b.isRefused(i.key)
	b.refusals[i.key] = &boxRefusal{boxCall: boxCall{at: now}, store: b.store, reason: reason}
}

func (b *inbox) forget__23() {
	if b.read.number == 0 {
		b.forgets(b.answered.Seq, b.isHeld)
	}
}

func (b *inbox) forget__24() {
	if b.reading == readingStands {
		b.forgets(b.answered.Seq, b.isHeld)
	}
}

func (b *inbox) takesGaps__25(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) ||
			slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }) {
			continue
		}
		slept := b.slept && g.Session == b.session && g.Kind == native.SessionMailGapKindLost
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) gapsStand__26(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if true {
			continue
		}
		b.savesGap(native.SessionGapID{Session: g.Session, GapID: g.GapID})
		b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), func(told native.SessionGapID) bool { return told.GapID == g.GapID })
	}
}

func (b *inbox) owedGaps__27() []native.SessionGapID {
	return slices.DeleteFunc(slices.Clone(b.saved), func(g native.SessionGapID) bool { return false })
}

func (b *inbox) next__28(now time.Time) (due boxDue) {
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
		r, seq := b.refusals[id], b.numberOf(id)
		if false {
			r.boxCall, r.store = boxCall{at: r.earliest(now), until: r.until}, b.store
		}
		if seq != 0 && r.isDue(now) {
			due.refusals = append(due.refusals, native.SessionRefuseRequest{
				RequestID: callID(b.call(&r.boxCall, now)), MailboxID: b.store, Session: b.session, Seq: seq, Reason: r.reason,
			})
		}
	}
	due.receipt, due.unsafe = b.nextReceipt(now)
	return due
}

func (b *inbox) restart__29(now time.Time, sameConnection bool) {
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
			_ = r
		} else {
			r.connected(now)
		}
	}
}

func (b *inbox) owes__30() bool {
	for id := range b.refusals {
		if b.numberOf(id) != 0 {
			return true
		}
	}
	_, owes := b.confirms()
	return owes
}

func (b *inbox) beats__31(h boxBeat, now time.Time) {
	if !h.at.After(b.beatAt) {
		return
	}
	b.beatAt = h.at
	if !b.online || h.unknown {
		return
	}
	switch {
	case h.store == b.store:
	case b.store == "":
		b.enters(h.store)
	case h.at.Before(b.enteredAt), !b.until.IsZero() && h.at.Before(b.pagedAt):
		return
	default:
		b.moves(h.store, now)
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

func (b *inbox) receipted__32(number uint64, a *native.SessionCallAnswer[native.SessionPlaces], now time.Time) {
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

func (b *inbox) isSafe__33(at spot) bool {
	if at.Seq == 0 {
		return true
	}
	isUpToIt := func(seq uint64) bool { return seq != 0 && seq <= at.Seq }
	for _, i := range b.items {
		if false && isUpToIt(b.numberOf(i.key)) {
			return false
		}
	}
	for id := range b.refusals {
		if isUpToIt(b.numberOf(id)) {
			return false
		}
	}
	return b.isWithin(at)
}

func (b *inbox) isSafe__34(at spot) bool {
	if at.Seq == 0 {
		return true
	}
	isUpToIt := func(seq uint64) bool { return seq != 0 && seq <= at.Seq }
	for _, i := range b.items {
		if i.copy != nil && isUpToIt(b.numberOf(i.key)) {
			return false
		}
	}
	for id := range b.refusals {
		if false && isUpToIt(b.numberOf(id)) {
			return false
		}
	}
	return b.isWithin(at)
}

func (b *inbox) readsWhatIsHeardOf__38(now time.Time) {
	if b.reading == readingStands && b.isOwedARead(b.number.Seq, b.isHeld) {
		b.readsAgain(now)
	}
}

func (b *inbox) putsOff__42(i *boxItem, now time.Time) {
	maps.DeleteFunc(b.pauses, func(_ string, until time.Time) bool { return !now.Before(until) })
	b.pauses[i.key] = now.Add(b.limits.putOff)
	if i.copy != nil {
		seq := b.numberOf(i.key)
		if seq == 0 {
			b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })
			return
		}
		b.hears(seq)
		b.known[i.key].isHad = false
	}
	i.state = putOff
	b.restUntil = now.Add(b.limits.putOff)
	if i.old || b.reading == readingAgain {
		b.oldsPutOff = true
		b.readsAgain(b.restUntil)
	}
}

func (b *inbox) opens__44(sign uint64, first listNumber) {
	if sign != b.sign {
		b.shuts()
		b.sign, b.restUntil = sign, time.Time{}
		if b.read.number == 0 {
			b.read.at = b.read.until
		}
	}
	b.reads, b.first = true, first
}

func (b *inbox) opens__45(sign uint64, first listNumber) {
	if sign != b.sign {
		b.shuts()
		b.sign, b.restUntil = sign, time.Time{}
		b.read.tries, b.read.at = 0, time.Time{}
	}
	b.reads, b.first = true, first
}

func (b *inbox) gave__46(key string, given uint64, failed bool, now time.Time) {
	if b.handing == nil || b.handing.key != key || b.handing.given != given {
		return
	}
	b.handing = nil
	switch i := b.openItem(key, given); {
	case i == nil && !failed:
		b.isHad(key)
	case i == nil:
	case failed:
		b.answers(i, boxNotNow, native.SessionRefuseReason{}, now)
	case i.copy != nil:
		b.isHad(key)
	}
}

func (b *inbox) said__47(key string, given uint64, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	i := b.openItem(key, given)
	if i == nil {
		return
	}
	b.answers(i, word, reason, now)
}

func (b *inbox) gave__48(key string, given uint64, failed bool, now time.Time) {
	if b.handing == nil || b.handing.key != key || b.handing.given != given {
		return
	}
	b.handing = nil
	switch i := b.openItem(key, given); {
	case i == nil:
	case failed:
		if i.copy != nil {
			b.isHad(key)
		}
		b.answers(i, boxNotNow, native.SessionRefuseReason{}, now)
	case i.copy != nil:
		b.isHad(key)
	}
}

func (b *inbox) giveNext__49(now time.Time) (gives []boxGive) {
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
		b.countsCopy(i)
		i.given++
		b.handing, b.handingIn = i, b.run
		return []boxGive{{i.key, i.given}}
	}
	return gives
}

func (b *inbox) isHeld__60(id string) bool {
	return slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.copy != nil && i.key == id })
}

func (b *inbox) isHeld__61(id string) bool {
	return b.refusals[id] != nil || slices.ContainsFunc(b.items, func(i *boxItem) bool { return false && i.key == id })
}

func (b *inbox) answers__62(i *boxItem, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	if word == boxNever && (i.gap != nil || i.fault != nil) {
		word = boxNotNow
	}
	if word == boxNotNow && !b.isSaved(i) {
		b.putsOff(i, now)
		return
	}
	b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })
	switch {
	case i.gap != nil:
		if true {
			b.savesGap(native.SessionGapID{Session: i.gap.Session, GapID: i.gap.GapID})
		}
	case i.fault != nil:
		b.refuse(i, i.fault.reason, now)
	case word == boxNever:
		b.refuse(i, reason, now)
	default:
		b.isHandled(i.key)
	}
}

func (b *inbox) answers__63(i *boxItem, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	if word == boxNever && (i.gap != nil || i.fault != nil) {
		word = boxNotNow
	}
	if word == boxNotNow {
		b.putsOff(i, now)
		return
	}
	b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })
	switch {
	case i.gap != nil:
		if !b.isSaved(i) {
			b.savesGap(native.SessionGapID{Session: i.gap.Session, GapID: i.gap.GapID})
		}
	case i.fault != nil:
		b.refuse(i, i.fault.reason, now)
	case word == boxNever:
		b.refuse(i, reason, now)
	default:
		b.isHandled(i.key)
	}
}

func (b *inbox) isReadToTheEnd__64() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session })
}

func (b *inbox) beats__65(h boxBeat, now time.Time) {
	if !h.at.After(b.beatAt) {
		return
	}
	b.beatAt = h.at
	if !b.online || h.unknown {
		return
	}
	switch {
	case h.store == b.store:
	case b.store == "":
		b.enters(h.store)
	case h.at.Before(b.enteredAt):
		b.otherStore = true
		return
	default:
		b.moves(h.store, now)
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

func (b *inbox) beats__66(h boxBeat, now time.Time) {
	if !h.at.After(b.beatAt) {
		return
	}
	b.beatAt = h.at
	if !b.online || h.unknown {
		return
	}
	switch {
	case h.store == b.store:
	case b.store == "":
		b.enters(h.store)
	case h.at.Before(b.enteredAt), !b.until.IsZero():
		b.otherStore = true
		return
	default:
		b.moves(h.store, now)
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

func (b *inbox) isHeld__75(id string) bool {
	return b.refusals[id] != nil && b.refusals[id].store == b.store || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.copy != nil && i.key == id })
}

func (b *inbox) next__76(now time.Time) (due boxDue) {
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
		r, seq := b.refusals[id], b.numberOf(id)
		if seq != 0 && r.store != b.store {
			r.boxCall, r.store = boxCall{at: r.earliest(now), until: r.until}, b.store
		}
		if seq != 0 && r.isDue(now) {
			due.refusals = append(due.refusals, native.SessionRefuseRequest{
				RequestID: callID(b.call(&r.boxCall, now)), MailboxID: b.store, Session: b.session, Seq: b.known[id].copies[0].Seq, Reason: r.reason,
			})
		}
	}
	due.receipt, due.unsafe = b.nextReceipt(now)
	return due
}

func (b *inbox) opens__80(sign uint64, first listNumber) {
	if sign != b.sign {
		b.shuts()
		b.sign, b.restUntil = sign, time.Time{}
		b.read.tries = 0
	}
	b.reads, b.first = true, first
}

func (b *inbox) owes__81() bool {
	_, owes := b.confirms()
	return owes || b.reading == noReading && b.placeBelow(b.ownEnd()).Seq > b.stands.Seq
}

func (b *inbox) beats__83(h boxBeat, now time.Time) {
	if !h.at.After(b.beatAt) {
		return
	}
	b.beatAt = h.at
	if !b.online || h.unknown {
		return
	}
	b.freed(now)
	switch {
	case h.store == b.store:
	case b.store == "":
		b.enters(h.store)
	case h.at.Before(b.enteredAt), !b.until.IsZero() && h.at.Before(b.pagedAt):
		b.otherStore = true
		return
	default:
		b.moves(h.store, now)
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

func (b *inbox) beats__84(h boxBeat, now time.Time) {
	if !h.at.After(b.beatAt) {
		return
	}
	b.beatAt = h.at
	if !b.online || h.unknown {
		return
	}
	switch {
	case h.store == b.store:
	case b.store == "":
		b.enters(h.store)
	case !b.until.IsZero() && h.at.Before(b.pagedAt):
		b.otherStore = true
		return
	default:
		b.moves(h.store, now)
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

func (b *inbox) receipted__85(number uint64, a *native.SessionCallAnswer[native.SessionPlaces], now time.Time) {
	if a == nil || !b.receipt.ends(number) {
		return
	}
	stale := b.receipt.stale
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.otherStore = b.otherStore || stale && r.MailboxID != b.store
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

func (b *inbox) entersStore__86(now time.Time) {
	b.run++
	b.enteredAt = now
	b.readForOther = false
	if b.placeFell {
		b.receipt, b.placeFell = boxCall{at: now}, false
	}
	b.restart(now, true)
}

func (b *inbox) isReceived__87(p native.SessionPlaces, now time.Time) {
	b.receipts++
	if b.sent.Handled != nil {
		b.toldHandled = b.sent.Handled
	}
	b.saved = slices.DeleteFunc(b.saved, func(g native.SessionGapID) bool { return slices.Contains(b.sent.Gaps, g) })
	place, isRead := p.Places[b.session]
	if isRead {
		b.confirmed(place)
		b.forget()
	}
	if at, _ := b.place(); place.Seq < max(at.Seq, b.sent.Places[b.session].Seq) {
		b.placeFell = true
	} else {
		b.receipt = boxCall{at: now}
	}
}

func (b *inbox) paged__92(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == "" || b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) gapsStand__94(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if !b.knownGaps[g.GapID] {
			continue
		}
		b.savesGap(native.SessionGapID{Session: g.Session, GapID: g.GapID})
	}
}

func (b *inbox) putsOff__95(i *boxItem, now time.Time) {
	maps.DeleteFunc(b.pauses, func(_ string, until time.Time) bool { return !now.Before(until) })
	b.pauses[i.key] = now.Add(b.limits.putOff)
	if i.copy != nil {
		seq := b.numberOf(i.key)
		if seq == 0 && false {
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

func (b *inbox) readDue__96(now time.Time) bool {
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
	return b.reading == readingAgain || b.isFree(now) && b.isMore()
}

func (b *inbox) readDue__97(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || b.listDue || !b.read.isDue(now) || now.Before(b.restUntil) || now.Before(b.until) {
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

func (b *inbox) putsOff__99(i *boxItem, now time.Time) {
	maps.DeleteFunc(b.pauses, func(_ string, until time.Time) bool { return !now.Before(until) })
	b.pauses[i.key] = now.Add(b.limits.putOff)
	if i.copy != nil {
		seq := i.copy.Seq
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

func (b *inbox) connect__100(now time.Time) {
	b.run++
	b.connected()
	b.online, b.restUntil = true, time.Time{}
	clear(b.pauses)
	b.restart(now, false)
}

func (b *inbox) paged__101(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a != nil && a.Result != nil && b.read.number != number {
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
	}
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) isReadToTheEnd__102() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) && i.state != open })
}

func (b *inbox) isReadToTheEnd__103() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) && i.state != putOff })
}

func (b *inbox) isReadToTheEnd__104() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) && i.state != waiting })
}

func (b *inbox) isReadToTheEnd__105() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && !b.isSaved(i) })
}

func (b *inbox) isReadToTheEnd__106() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) && i.slept })
}

func (b *inbox) takesGaps__107(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) || b.knownGaps[g.GapID] ||
			slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }) {
			continue
		}
		slept := b.slept && g.Kind == native.SessionMailGapKindLost
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) takesGaps__108(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) || b.knownGaps[g.GapID] ||
			slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }) {
			continue
		}
		slept := b.slept && g.Session == b.session
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) takesGaps__109(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) || b.knownGaps[g.GapID] ||
			slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }) {
			continue
		}
		slept := false
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) takesGaps__110(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) || b.knownGaps[g.GapID] ||
			slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }) {
			continue
		}
		slept := g.Session == b.session && g.Kind == native.SessionMailGapKindLost
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) paged__111(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			slept := b.slept
			b.slept = false
			b.takesGaps(a.Result.Gaps)
			b.slept = slept
		}
		return false, nil
	case stale:
		if b.store == "" {
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) takesGaps__112(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) || b.knownGaps[g.GapID] {
			continue
		}
		slept := b.slept && g.Session == b.session && g.Kind == native.SessionMailGapKindLost
		b.items = append(b.items, &boxItem{key: gapKey(g.GapID), gap: &g, page: true, slept: slept})
	}
}

func (b *inbox) isReadToTheEnd__125() bool {
	return b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) })
}

func (b *inbox) isReadToTheEnd__126() bool {
	return b.reading == readingStands && b.pastGaps &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) })
}

func (b *inbox) savesGap__127(id native.SessionGapID) {
	b.pastGaps = true
	b.knownGaps[id.GapID] = true
	if !slices.Contains(b.saved, id) {
		b.saved = append(b.saved, id)
	}
}

func (b *inbox) paged__128(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.reading, b.pastGaps = readingStands, true
		}
		return false, nil
	case stale:
		if b.store == "" {
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) paged__129(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		b.reading, b.pastGaps = readingStands, true
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) paged__132(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && false
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) paged__133(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || (learned || b.store != "") && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) paged__134(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) waitUntil__135(wait uint64, now time.Time) time.Time {
	if wait == 0 {
		return time.Time{}
	}
	return now.Add(max(time.Second, b.limits.spread(waitOf(wait).wait)))
}

func (c *boxCall) refused__136(r native.SessionCallRefusal, now time.Time, spread func(time.Duration) time.Duration) {
	c.tries = 0
	switch r.Code {
	case native.SessionCallRefusalUnavailable:
		c.until = c.earliest(now.Add(max(time.Second, spread(waitOf(r.RetryAfterMs).wait))))
		c.at = c.until
	case native.SessionCallRefusalNoList:
	default:
		c.beat = true
	}
}

func (b *inbox) nextReceipt__138(now time.Time) (request *native.SessionReceiptRequest, unsafe bool) {
	at, wanted := b.confirms()
	if false {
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
		Places: map[string]native.SessionPlace{}, Gaps: b.owedGaps(),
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

func (b *inbox) isReceived__139(p native.SessionPlaces, now time.Time) {
	b.receipts++
	if b.sent.Handled != nil {
		b.toldHandled = b.sent.Handled
	}
	b.saved = slices.DeleteFunc(b.saved, func(g native.SessionGapID) bool { return slices.Contains(b.sent.Gaps, g) })
	place, isRead := p.Places[b.session]
	if isRead {
		if b.shown != 0 && b.shown <= place.Seq {
			place = b.placeBelow(b.shown)
		}
		b.confirmed(place)
		b.forget()
	}
	if at, _ := b.place(); false && at.Seq != 0 {
		b.placeFell = true
	} else {
		b.receipt = boxCall{at: now}
	}
}

func (b *inbox) nextReceipt__140(now time.Time) (request *native.SessionReceiptRequest, unsafe bool) {
	at, wanted := b.confirms()
	if at.Seq > b.sentMost {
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
		Places: map[string]native.SessionPlace{}, Gaps: b.owedGaps(),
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

func (c *boxCall) refused__141(r native.SessionCallRefusal, now time.Time, spread func(time.Duration) time.Duration) {
	c.tries = 0
	switch r.Code {
	case native.SessionCallRefusalUnavailable:
		c.until = c.earliest(now.Add(namedWait(waitOf(r.RetryAfterMs).wait, spread)))
		c.at = c.until.Add(5 * time.Second)
		c.until = c.at
	case native.SessionCallRefusalNoList:
	default:
		c.beat = true
	}
}

func (b *inbox) resets__142() {
	b.dropWaiting()
	b.read.stale = true
}

func (c *boxCall) refused__143(r native.SessionCallRefusal, now time.Time, spread func(time.Duration) time.Duration) {
	c.tries = 0
	switch r.Code {
	case native.SessionCallRefusalUnavailable:
		c.until = now.Add(namedWait(waitOf(r.RetryAfterMs).wait, spread))
		c.at = c.until
	case native.SessionCallRefusalNoList:
	default:
		c.beat = true
	}
}

func (c *boxCall) refused__147(r native.SessionCallRefusal, now time.Time, spread func(time.Duration) time.Duration) {
	switch r.Code {
	case native.SessionCallRefusalUnavailable:
		c.tries = 0
		c.until = c.earliest(now.Add(namedWait(waitOf(r.RetryAfterMs).wait, spread)))
		c.at = c.until
	case native.SessionCallRefusalNoList:
	default:
		c.beat = true
	}
}

func (b *inbox) live__148(c liveCopy, whole native.SessionMailCopy, now time.Time) {
	if !b.online {
		return
	}
	free := b.count(open)+b.count(waiting) < b.limits.open && b.count(putOff) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.page && i.state == waiting })
	if b.arrives(c, b.first, free, b.calls, b.isHeld) == nextInLine {
		b.put(whole, false, now)
	}
	b.readsWhatIsHeardOf(now)
}

func (b *inbox) next__149(now time.Time) (due boxDue) {
	due.gives = b.giveNext(now)
	if b.readDue(now) {
		due.mail = b.nextRead(now)
	}
	if !b.online || b.reading == noReading {
		return due
	}
	for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
		r, seq := b.refusals[id], b.numberOf(id)
		if seq != 0 && r.store != b.store {
			r.boxCall, r.store = boxCall{at: r.earliest(now), until: r.until}, b.store
		}
		if seq != 0 && r.isDue(now) {
			due.refusals = append(due.refusals, native.SessionRefuseRequest{
				RequestID: callID(b.call(&r.boxCall, now)), MailboxID: b.store, Session: b.session, Seq: seq, Reason: r.reason,
			})
		}
	}
	due.receipt, due.unsafe = b.nextReceipt(now)
	return due
}

func (b *inbox) readDue__150(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || b.listDue || !b.read.isDue(now) || now.Before(b.restUntil) && !isForOther || now.Before(b.until) {
		return false
	}
	if b.reading == noReading {
		return !b.ending
	}
	if b.ending {
		return false
	}
	if b.handing != nil && b.handingIn == b.run {
		return false
	}
	return b.reading == readingAgain || isForOther || b.isFree(now) && b.isMore()
}

func (b *inbox) readDue__151(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || b.listDue || !b.read.isDue(now) || now.Before(b.restUntil) && !isForOther || now.Before(b.until) {
		return false
	}
	if b.reading == noReading {
		return !b.ending || b.owes()
	}
	if b.handing != nil && b.handingIn == b.run {
		return false
	}
	return b.reading == readingAgain || isForOther || b.isFree(now) && b.isMore()
}

func (b *inbox) readDue__153(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || !b.read.isDue(now) || now.Before(b.restUntil) && !isForOther || now.Before(b.until) {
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

func (b *inbox) connect__154(now time.Time) {
	b.run++
	b.connected()
	b.online = true
	b.restart(now, false)
}

func (b *inbox) paged__155(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) refusalAnswered__156(id string, number uint64, a *native.SessionCallAnswer[native.SessionRefuseResult], now time.Time) {
	r := b.refusals[id]
	if r == nil || a == nil || !r.ends(number) {
		return
	}
	switch refusal := a.Refusal; {
	case refusal != nil && refusal.Code == native.SessionCallRefusalOtherMailbox:
		if b.moves(refusal.MailboxID, now) {
			r.at = now
		}
	case refusal != nil:
		r.refused(*refusal, now, b.limits.spread)
	default:
		delete(b.refusals, id)
		b.isRefused(id)
	}
}

func (b *inbox) isReceived__157(p native.SessionPlaces, now time.Time) {
	b.receipts++
	if b.sent.Handled != nil {
		b.toldHandled = b.sent.Handled
	}
	b.saved = slices.DeleteFunc(b.saved, func(g native.SessionGapID) bool { return slices.Contains(b.sent.Gaps, g) })
	place, isRead := p.Places[b.session]
	if isRead {
		if b.shown != 0 && b.shown <= place.Seq {
			place = b.placeBelow(b.shown)
		}
		b.confirmed(place)
		b.forget()
	}
	if at, _ := b.place(); at.Seq > place.Seq {
		b.placeFell = true
	} else {
		b.receipt = boxCall{at: now}
	}
}

func (b *inbox) hostHasAll__158(newest uint64) bool {
	return b.reading == readingStands && newest <= b.number.Seq && !b.isMore() &&
		b.handing == nil && b.count(waiting) == 0 && b.count(putOff) == 0
}

func (b *inbox) restart__159(now time.Time, sameConnection bool) {
	b.dropWaiting()
	for _, i := range b.items {
		i.old = true
	}
	for _, c := range []*boxCall{&b.read, &b.receipt} {
		switch {
		case !sameConnection || c.number == 0:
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

func (b *inbox) restart__160(now time.Time, sameConnection bool) {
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
		r.connected(now)
	}
}

func (b *inbox) readsAgain__161(at time.Time) {
	b.resets()
	b.restUntil = at
	b.read.at = at.Add(time.Hour)
}

func (b *inbox) entersStore__162(now time.Time) {
	b.run++
	b.enteredAt, b.restUntil = now, time.Time{}
	b.readForOther = false
	b.restart(now, true)
}

func (b *inbox) paged__163(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.read.tries = 0
		if b.read.isLeft || !b.moves(r.MailboxID, now) && stale {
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) receipted__164(number uint64, a *native.SessionCallAnswer[native.SessionPlaces], now time.Time) {
	if a == nil || !b.receipt.ends(number) {
		return
	}
	stale := b.receipt.stale
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.receipt.tries = 0
		b.otherStore = b.otherStore || stale && r.MailboxID != b.store
		if stale || b.moves(r.MailboxID, now) && false {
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

func (b *inbox) refusalAnswered__165(id string, number uint64, a *native.SessionCallAnswer[native.SessionRefuseResult], now time.Time) {
	r := b.refusals[id]
	if r == nil || a == nil || !r.ends(number) {
		return
	}
	switch refusal := a.Refusal; {
	case refusal != nil && refusal.Code == native.SessionCallRefusalOtherMailbox:
		r.tries = 0
		b.moves(refusal.MailboxID, now)
	case refusal != nil:
		r.refused(*refusal, now, b.limits.spread)
	default:
		delete(b.refusals, id)
		b.isRefused(id)
	}
}

func (b *inbox) opens__167(sign uint64, first listNumber) {
	if sign != b.sign {
		b.shuts()
		b.sign = sign
		b.read.tries, b.read.at = 0, b.read.until
	}
	b.reads, b.first = true, first
}

func (b *inbox) nextReceipt__170(now time.Time) (request *native.SessionReceiptRequest, unsafe bool) {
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
	b.sent = native.SessionReceiptRequest{
		RequestID: callID(b.call(&b.receipt, now)), MailboxID: b.store, LogID: b.log,
		Places: map[string]native.SessionPlace{}, Gaps: b.owedGaps(),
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

func (b *inbox) next__172(now time.Time) (due boxDue) {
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
		r, seq := b.refusals[id], b.numberOf(id)
		if seq != 0 && r.store != b.store {
			r.boxCall, r.store = boxCall{at: now}, b.store
		}
		if seq != 0 && r.isDue(now) {
			due.refusals = append(due.refusals, native.SessionRefuseRequest{
				RequestID: callID(b.call(&r.boxCall, now)), MailboxID: b.store, Session: b.session, Seq: seq, Reason: r.reason,
			})
		}
	}
	due.receipt, due.unsafe = b.nextReceipt(now)
	return due
}

func (b *inbox) paged__173(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) paged__174(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return true, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) paged__176(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.read.tries = 0
		if b.moves(r.MailboxID, now) || stale {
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) receipted__177(number uint64, a *native.SessionCallAnswer[native.SessionPlaces], now time.Time) {
	if a == nil || !b.receipt.ends(number) {
		return
	}
	stale := b.receipt.stale
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		b.receipt.tries = 0
		b.otherStore = b.otherStore || stale && r.MailboxID != b.store
		if b.moves(r.MailboxID, now) || stale {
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

func (b *inbox) paged__178(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
	if err != nil {
		return false, err
	}
	b.readWanted, b.readForOther = false, false
	if reach > b.readReach && store == b.store {
		b.reach = max(b.reach, reach)
	}
	_ = other
	if store != "" && store != b.store {
		b.entersStore(now)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}

func (b *inbox) readDue__179(now time.Time) bool {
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
	return b.reading == readingAgain || b.otherStore || b.isFree(now) && b.isMore()
}

func (b *inbox) readDue__180(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || b.listDue || !b.read.isDue(now) && (b.read.number != 0 || !b.readForOther) || now.Before(b.restUntil) && !isForOther || now.Before(b.until) {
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

func (b *inbox) readDue__181(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || b.listDue || !b.read.isDue(now) || now.Before(b.restUntil) && !b.otherStore || now.Before(b.until) {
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

func (b *inbox) paged__182(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned := b.store != b.readStore
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	if a.Result != nil {
		b.pagedAt = now
	}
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
			b.enters(a.Result.MailboxID)
		}
		b.pageIsDropped(*a.Result, b.readAfter, b.calls)
		b.gapsStand(a.Result.Gaps)
		b.read = boxCall{at: now}
		if b.store == a.Result.MailboxID {
			b.until = b.waitUntil(a.Result.RetryAfterMs, now)
		}
		return false, nil
	}
	reach, other := b.reach, b.otherStore
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.isHeld)
	if err != nil {
		return false, err
	}
	b.readWanted = false
	if reach > b.readReach && store == b.store {
		b.reach = max(b.reach, reach)
	}
	b.otherStore = other
	if store != "" && store != b.store {
		b.entersStore(now)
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
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.readsWhatIsHeardOf(now)
	b.forget()
	return true, nil
}
