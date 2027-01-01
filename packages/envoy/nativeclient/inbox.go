package nativeclient

import (
	"cmp"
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
	key        string
	copy       *native.SessionMailCopy
	gap        *native.SessionMailPageGap
	fault      *mailFault
	state      entryState
	old        bool
	given      uint64
	page       bool
	slept      bool
	recordOnly bool
	store      string
}

type boxCall struct {
	number uint64
	tries  int
	at     time.Time
	beat   bool
	until  time.Time
	stale  bool
}

func (c *boxCall) goes(number uint64, now time.Time, least, most time.Duration, spread func(time.Duration) time.Duration) {
	c.number, c.until, c.stale = number, time.Time{}, false
	c.at = now.Add(spread(doubled(least, c.tries, most)))
	c.tries++
}

func (c *boxCall) connected(now time.Time) {
	c.number, c.tries, c.stale, c.beat = 0, 0, false, false
	c.at = c.earliest(now)
}

func (c *boxCall) earliest(at time.Time) time.Time {
	if c.until.After(at) {
		return c.until
	}
	return at
}

type callKind int

const (
	aRead callKind = iota
	aReceipt
	aRefusal
)

type callTo struct {
	kind  callKind
	store string
}

type boxRefusal struct {
	boxCall
	store  string
	left   uint64
	leftAs callTo
	seq    uint64
	went   uint64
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
	signRead  bool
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
	sentAway  map[callTo]boxCall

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
	enteredWith    uint64
	pagedAt        time.Time
	pagedWith      uint64
	nothingMissing time.Time

	came       [2]uint64
	readsGone  readCounts
	oldsPutOff bool

	settled      uint64
	finished     bool
	sentFinished bool
}

func newInbox(session string, limits boxLimits) *inbox {
	return &inbox{
		mailbox: newMailbox(session), limits: limits, refusals: map[string]*boxRefusal{}, pauses: map[string]time.Time{}, knownGaps: map[string]bool{},
		sentAway: map[callTo]boxCall{},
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

func (b *inbox) connect(now time.Time) {
	b.run++
	b.connected()
	b.online, b.signRead, b.restUntil = true, false, time.Time{}
	b.restart(now, false)
}

func (b *inbox) triesAgain(now time.Time) {
	b.read.at, b.receipt.at = b.read.earliest(now), b.receipt.earliest(now)
	for _, r := range b.refusals {
		r.at = r.earliest(now)
	}
}

func (b *inbox) disconnect() {
	b.run++
	b.connected()
	b.online = false
	b.restart(time.Time{}, false)
}

func (b *inbox) restart(now time.Time, sameConnection bool) {
	b.dropWaiting("")
	for _, i := range b.items {
		i.old = true
	}
	for _, c := range []*boxCall{&b.read, &b.receipt} {
		switch {
		case !sameConnection:
			c.connected(now)
		case c.number != 0:
			c.stale = true
		}
	}
	for _, r := range b.refusals {
		if sameConnection {
			if r.number != 0 {
				r.left, r.leftAs = r.number, callTo{aRefusal, r.store}
			}
			r.number = 0
		} else {
			r.connected(now)
		}
	}
}

func (b *inbox) opens(sign uint64, first listNumber) {
	if sign != b.sign {
		b.shuts()
		b.sign, b.signRead, b.restUntil = sign, true, time.Time{}
		b.read.tries, b.read.at = 0, b.read.until
	}
	b.reads, b.first, b.log = true, first, cmp.Or(first.logID, b.log)
}

func (b *inbox) shuts() {
	if b.reads {
		b.reads = false
		b.resets()
	}
}

func (b *inbox) resets() {
	b.again()
	b.dropWaiting("")
	b.read.stale = true
}

func (b *inbox) readsAgain(at time.Time) {
	isOwed := b.reading != readingStands && (b.read.number == 0 || b.read.stale)
	b.resets()
	if !isOwed || at.Before(b.restUntil) {
		b.restUntil = at
	}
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
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.state == waiting && (i.page || now.Before(b.pauses[i.key])) })
	inLine := ""
	if b.arrives(c, b.first, free, b.calls, b.isHeld) == nextInLine {
		b.put(whole, false, now)
		inLine = c.id
	}
	b.readsWhatIsHeardOf(now, inLine)
}

func (b *inbox) readsWhatIsHeardOf(now time.Time, inLine string) {
	isOwed, hasID := b.isOwedARead(b.number.Seq, b.isHeld)
	if b.reading != readingStands || !isOwed {
		return
	}
	if hasID {
		b.dropWaiting(inLine)
	}
	b.again()
	b.read.stale, b.restUntil = true, now
}

func (b *inbox) put(c native.SessionMailCopy, page bool, now time.Time) {
	item := &boxItem{key: c.MessageID, copy: &c, page: page}
	if !b.refusesUnasked(item, now) {
		b.items = append(b.items, item)
	}
}

func (b *inbox) refusesUnasked(i *boxItem, now time.Time) bool {
	i.fault = b.limits.judge(*i.copy)
	i.recordOnly = i.fault != nil && i.fault.isMode && i.page
	if i.recordOnly {
		i.fault = nil
	}
	if i.fault == nil || !i.fault.silent {
		return false
	}
	b.refuse(i, i.fault.reason, now)
	return true
}

func (b *inbox) refuse(i *boxItem, reason native.SessionRefuseReason, now time.Time) {
	b.isRefusing(i.key)
	b.refusals[i.key] = &boxRefusal{boxCall: boxCall{at: now}, store: b.store, reason: reason}
}

func (b *inbox) isHeld(id string) bool {
	return slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.copy != nil && i.key == id })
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

func (b *inbox) goesTo(to callTo, now time.Time) {
	if _, waits := b.sentAway[to]; waits {
		b.waitsLonger(to, now)
	}
}

func (b *inbox) waitsLonger(to callTo, now time.Time) {
	again := b.sentAway[to]
	again.goes(0, now, b.limits.repeat, b.limits.repeatMost, b.limits.spread)
	b.sentAway[to] = again
}

func (b *inbox) mayGo(kind callKind, now time.Time) bool {
	return !now.Before(b.sentAway[callTo{kind, b.store}].at)
}

func (b *inbox) readNamesStore(now time.Time) bool {
	return b.reading == readingStands || b.reach != 0 && (b.reading != noReading && !b.signRead || b.mayGo(aRead, now))
}

func (b *inbox) readDue(now time.Time) bool {
	isForOther := b.otherStore || b.readForOther
	if !b.online || !b.reads || b.listDue || !b.read.isDue(now) || now.Before(b.restUntil) && !isForOther && !b.ending || now.Before(b.until) ||
		b.readNamesStore(now) && !b.mayGo(aRead, now) {
		return false
	}
	if b.reading == noReading {
		return !b.ending || b.owes() || b.awaitsPage()
	}
	if b.ending {
		return b.count(open) < b.limits.open && b.awaitsPage()
	}
	if b.handing != nil && b.handingIn == b.run {
		return false
	}
	return b.reading == readingAgain || isForOther || b.isFree(now) && b.isMore()
}

func (b *inbox) owes() bool {
	for id := range b.refusals {
		if b.reading == noReading && b.numberOf(id) != 0 || b.reading != noReading && b.refusalNumber(id, b.number.Seq) != 0 {
			return true
		}
	}
	_, owes := b.confirms()
	return owes || b.reading == noReading && b.ownPlace().Seq > b.stands.Seq
}

func (b *inbox) isMore() bool {
	return b.readWanted || b.rests() || b.reach > b.number.Seq || b.otherStore || b.gapHeard
}

func (b *inbox) next(now time.Time) (due boxDue) {
	if !b.ending {
		due.gives = b.giveNext(now)
	}
	if b.readDue(now) {
		due.mail = b.nextRead(now)
	}
	if !b.online || b.reading == noReading {
		return due
	}
	longest := func(x, y string) int {
		return cmp.Or(cmp.Compare(b.refusals[x].went, b.refusals[y].went), cmp.Compare(x, y))
	}
	for _, id := range slices.SortedFunc(maps.Keys(b.refusals), longest) {
		r, seq := b.refusals[id], b.refusalNumber(id, b.number.Seq)
		if seq != 0 && r.store != b.store {
			r.boxCall, r.store = boxCall{at: r.earliest(now), until: r.until}, b.store
		}
		if seq != 0 && r.isDue(now) && b.mayGo(aRefusal, now) {
			r.seq, r.went = seq, b.calls+1
			b.goesTo(callTo{aRefusal, b.store}, now)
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
	request := native.SessionMailRequest{After: map[string]uint64{}}
	if b.reading == readingStands {
		after := b.number.Seq
		b.readAfter, request.After[b.session] = &after, after
	}
	if b.readNamesStore(now) {
		request.MailboxID, request.Reach = b.store, b.reach
		b.goesTo(callTo{aRead, b.store}, now)
	}
	b.readForOther = b.readForOther || b.otherStore
	b.gapHeard, b.otherStore = false, false
	b.readWanted, b.readReach, b.readStore = true, request.Reach, b.store
	request.RequestID = callID(b.call(&b.read, now))
	return &request
}

func (b *inbox) nextReceipt(now time.Time) (request *native.SessionReceiptRequest, unsafe bool) {
	at, wanted := b.confirms()
	if b.placeFell && at.Seq > b.sentMost {
		b.receipt, b.placeFell = boxCall{at: now}, false
	}
	if !wanted || !b.receipt.isDue(now) || !b.mayGo(aReceipt, now) {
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
	b.goesTo(callTo{aReceipt, b.store}, now)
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
	b.sentFinished, b.finished = b.sentFinished || b.finished, false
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

func (b *inbox) owedGaps() []native.SessionGapID {
	return slices.DeleteFunc(slices.Clone(b.saved), func(g native.SessionGapID) bool { return b.knows(g.GapID) })
}

func (b *inbox) isSafe(at spot) bool {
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
		if isUpToIt(b.known[id].lowest(b.isNamedNow)) {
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
		if b.isHeldBack(b.items[at], now) {
			return nil
		}
		for _, i := range b.items {
			if i.state == putOff {
				i.state = waiting
			}
		}
	}
	for b.count(open) < b.limits.open {
		at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.state == waiting })
		if at < 0 || b.isHeldBack(b.items[at], now) {
			return nil
		}
		i := b.items[at]
		if i.copy != nil && b.refusesUnasked(i, now) {
			b.items = slices.Delete(b.items, at, at+1)
			continue
		}
		delete(b.pauses, i.key)
		i.state, i.store = open, b.store
		b.countsCopy(i)
		b.given++
		i.given = b.given
		b.handing, b.handingIn = i, b.run
		return []boxGive{{i.key, i.given}}
	}
	return nil
}

func (b *inbox) isHeldBack(i *boxItem, now time.Time) bool {
	until, wasPutOff := b.pauses[i.key]
	return now.Before(until) || wasPutOff && slices.ContainsFunc(b.items, func(o *boxItem) bool {
		return o.state == open && o.store == b.store && b.isLater(o, i)
	})
}

func (b *inbox) isLater(i, than *boxItem) bool {
	if i.gap != nil || than.gap != nil {
		return slices.Index(b.items, i) > slices.Index(b.items, than)
	}
	return b.numberOf(i.key) > b.numberOf(than.key)
}

func (b *inbox) forgetsPauses(now time.Time) {
	if b.reading != readingStands || b.isMore() {
		return
	}
	maps.DeleteFunc(b.pauses, func(key string, until time.Time) bool {
		return !now.Before(until) && b.known[key] == nil && !slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.key == key })
	})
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

func (b *inbox) gave(key string, given uint64, failed bool, now time.Time) {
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

func (b *inbox) said(key string, given uint64, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	i := b.openItem(key, given)
	if i == nil {
		return
	}
	if i.copy != nil {
		b.isHad(key)
	}
	b.answers(i, word, reason, now)
}

func (b *inbox) answers(i *boxItem, word boxWord, reason native.SessionRefuseReason, now time.Time) {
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
			b.finished = true
		}
	case i.fault != nil:
		b.refuse(i, i.fault.reason, now)
	case word == boxNever:
		b.refuse(i, reason, now)
		b.readsWhatIsHeardOf(now, "")
	default:
		b.isHandled(i.key)
		b.finished = true
	}
}

func (b *inbox) savesGap(id native.SessionGapID) {
	b.knownGaps[id.GapID] = true
	if !slices.Contains(b.saved, id) {
		b.saved = append(b.saved, id)
	}
}

func (b *inbox) answerGapIsSaved(id native.SessionGapID) {
	b.savesGap(id)
	b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), func(sent native.SessionGapID) bool { return sent == id })
	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return b.isSaved(i) && i.state != open })
}

func (b *inbox) putsOff(i *boxItem, now time.Time) {
	b.pauses[i.key] = now.Add(b.limits.putOff)
	if i.copy != nil {
		seq := b.numberOf(i.key)
		if !b.isShownHere(i.key) {
			b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })
			b.readsWhatIsHeardOf(now, "")
			return
		}
		b.hears(seq)
	}
	i.state = putOff
	if i.old || b.reading == readingAgain {
		b.oldsPutOff = true
		if b.reading == readingAgain && b.signRead {
			b.items = slices.DeleteFunc(b.items, func(old *boxItem) bool { return old == i })
			return
		}
		b.readsAgain(b.pauses[i.key])
	}
}

func (b *inbox) dropWaiting(but string) {
	b.items = slices.DeleteFunc(b.items, func(i *boxItem) bool { return i.state != open && i.key != but })
}

func (b *inbox) paged(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) (counts bool, err error) {
	if a == nil || !b.read.ends(number) {
		return false, nil
	}
	learned, named := b.store != b.readStore, b.readAfter != nil || b.readReach != 0
	stale := b.read.stale || learned && a.Result != nil && a.Result.MailboxID != b.store
	isElsewhere := a.Result != nil && named && a.Result.MailboxID != b.readStore ||
		a.Refusal != nil && !named && a.Refusal.Code == native.SessionCallRefusalOtherMailbox
	if isElsewhere {
		if stale {
			b.read.at = now
		}
		return false, errOtherStore
	}
	if a.Result != nil {
		b.pagedAt, b.pagedWith = now, b.calls
		if named && pageFault(b.session, *a.Result, b.readAfter) == nil {
			delete(b.sentAway, callTo{aRead, b.readStore})
		}
	}
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		if b.isElsewhere(&b.read, callTo{aRead, b.readStore}, number, r.MailboxID, now) || stale {
			b.read.at = now
		}
		return false, nil
	case r != nil:
		b.read.refused(*r, now, b.limits.spread)
		return !stale, nil
	case a.Result.GapsFull:
		b.read.refused(native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: a.Result.RetryAfterMs}, now, b.limits.spread)
		b.gapsStand(a.Result.Gaps)
		if stale {
			b.gapsAreDropped(*a.Result, b.calls)
		} else {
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
	store := b.store
	fresh, err := b.page(*a.Result, b.readAfter, b.waitUntil(a.Result.RetryAfterMs, now), number, b.readReach, b.isHeld)
	if err != nil {
		return false, err
	}
	if b.reading == readingStands {
		b.restUntil, b.signRead = time.Time{}, false
	}
	if store != "" && store != b.store {
		b.entersStore(now)
	}
	if len(a.Result.Gaps) > 0 {
		b.gapHeard = false
	}
	if at := a.Result.Through[b.session].Seq; b.readAfter == nil || at > *b.readAfter || !b.isShort(*a.Result, b.readReach) {
		b.read, b.readWanted, b.readForOther = boxCall{at: now}, false, false
	}
	if i := b.handing; i != nil && (slices.ContainsFunc(a.Result.Copies, func(c native.SessionMailCopy) bool { return c.MessageID == i.key }) ||
		slices.ContainsFunc(a.Result.Gaps, func(g native.SessionMailPageGap) bool { return gapKey(g.GapID) == i.key })) {
		b.handingIn = b.run
	}
	b.gapsStand(a.Result.Gaps)
	b.takesGaps(a.Result.Gaps)
	for _, c := range fresh {
		b.put(c, true, now)
	}
	b.forgetsPauses(now)
	b.readsWhatIsHeardOf(now, "")
	b.forget()
	return true, nil
}

func (b *inbox) isReadToTheEnd() bool {
	return b.reading == readingStands && b.pastGaps && len(b.answerGaps) == 0 &&
		!slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil && i.gap.Session == b.session && !b.isSaved(i) })
}

func (b *inbox) forget() {
	if b.read.number == 0 && b.reading == readingStands {
		b.forgets(b.answered(), b.isHeld)
	}
}

func (b *inbox) gapsStand(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if !b.knownGaps[g.GapID] {
			continue
		}
		b.savesGap(native.SessionGapID{Session: g.Session, GapID: g.GapID})
		b.sent.Gaps = slices.DeleteFunc(slices.Clone(b.sent.Gaps), func(told native.SessionGapID) bool { return told.GapID == g.GapID })
	}
}

func (b *inbox) takesGaps(gaps []native.SessionMailPageGap) {
	for _, g := range gaps {
		if b.knows(g.GapID) || b.knownGaps[g.GapID] ||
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
	b.otherStore = false
	b.entersStore(now)
	return true
}

func (b *inbox) isOutdated(asked time.Time) bool {
	return asked.Before(b.enteredAt) || !b.until.IsZero() && asked.Before(b.pagedAt)
}

func (b *inbox) isOlder(call uint64) bool {
	return call <= b.enteredWith || !b.until.IsZero() && call <= b.pagedWith
}

func (b *inbox) isElsewhere(c *boxCall, to callTo, call uint64, store string, now time.Time) (goesAgain bool) {
	if store == to.store {
		return false
	}
	if _, waits := b.sentAway[to]; !waits {
		b.waitsLonger(to, now)
	}
	c.tries = 0
	if !b.isOlder(call) {
		return b.moves(store, now)
	}
	b.otherStore = b.otherStore || store != b.store
	return true
}

func (b *inbox) entersStore(now time.Time) {
	b.run++
	b.enteredAt, b.enteredWith, b.restUntil = now, b.calls, time.Time{}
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
	to, stale := callTo{aReceipt, b.sent.MailboxID}, b.receipt.stale
	if a.Result != nil && a.Result.MailboxID != b.sent.MailboxID {
		if stale {
			b.receipt.at = now
		}
		return
	}
	if a.Refusal == nil {
		delete(b.sentAway, to)
	}
	switch r := a.Refusal; {
	case r != nil && r.Code == native.SessionCallRefusalOtherMailbox:
		if b.isElsewhere(&b.receipt, to, number, r.MailboxID, now) || stale {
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
	if b.sentFinished {
		b.settled++
		b.sentFinished = false
	}
	b.gapHeard = b.gapHeard && len(b.sent.Gaps) == 0
	if b.sent.Handled != nil {
		b.toldHandled = b.sent.Handled
	}
	b.saved = slices.DeleteFunc(b.saved, func(g native.SessionGapID) bool { return slices.Contains(b.sent.Gaps, g) })
	place, isRead := p.Places[b.session]
	if isRead {
		if b.shown != 0 && b.shown <= place.Seq {
			place = b.placeBelow(b.shown)
		}
		b.stands = place
		b.forget()
	}
	if at, _ := b.place(); place.Seq < max(at.Seq, b.sent.Places[b.session].Seq) {
		b.placeFell = true
	} else {
		b.receipt = boxCall{at: now}
	}
}

func (b *inbox) refusalAnswered(id string, number uint64, a *native.SessionCallAnswer[native.SessionRefuseResult], now time.Time) {
	r := b.refusals[id]
	if r != nil && a != nil && number == r.left && a.Refusal == nil {
		delete(b.sentAway, r.leftAs)
		if r.number == 0 {
			r.boxCall = boxCall{at: r.earliest(now), until: r.until}
		}
	}
	if r == nil || a == nil || !r.ends(number) {
		return
	}
	switch refusal := a.Refusal; {
	case refusal != nil && refusal.Code == native.SessionCallRefusalOtherMailbox:
		if b.isElsewhere(&r.boxCall, callTo{aRefusal, r.store}, number, refusal.MailboxID, now) {
			r.at = r.earliest(now)
		}
	case refusal != nil:
		r.refused(*refusal, now, b.limits.spread)
	default:
		delete(b.sentAway, callTo{aRefusal, r.store})
		delete(b.refusals, id)
		b.isRefused(id, r.seq)
		b.settled++
		b.finished = true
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
	if !b.online || h.unknown {
		return
	}
	switch {
	case h.store == b.store:
	case b.store == "":
		b.enters(h.store)
	case b.isOutdated(h.at):
		b.otherStore = true
		return
	default:
		b.moves(h.store, now)
	}
	b.hears(h.newest)
	hasGap := len(b.answerGaps) > 0 || slices.ContainsFunc(b.items, func(i *boxItem) bool { return i.gap != nil })
	if h.gaps && !hasGap && len(b.saved) == 0 && h.receipts == b.receipts {
		b.gapHeard = true
	}
	if h.confirms && !h.gaps && !hasGap && b.hostHasAll(h.newest) {
		b.nothingMissing = h.at
	}
}

func (b *inbox) hostHasAll(newest uint64) bool {
	return b.reading == readingStands && newest <= b.number.Seq && !b.isMore() &&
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
		for to, again := range b.sentAway {
			if to.store == b.store {
				soon(again.at)
			}
		}
		for _, r := range b.refusals {
			soon(r.at)
		}
	}
	return at
}
