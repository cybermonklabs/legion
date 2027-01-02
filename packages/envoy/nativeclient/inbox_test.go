package nativeclient

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type storedCopy struct {
	seq       uint64
	hidden    bool
	id        string
	late      bool
	elsewhere bool
	refusable bool
	isUnshown bool
	isLitLive bool
	isGone    bool
}

type airCall struct {
	number  uint64
	at      time.Time
	lost    bool
	after   *uint64
	reach   uint64
	ofID    string
	place   uint64
	gaps    []native.SessionGapID
	store   string
	conn    int
	sign    uint64
	handled *native.SessionHandled
	isLeft  bool
	isStale bool
	made    *native.SessionMailPage
	known   string
}

type storeFacts struct {
	told      map[uint64]uint64
	here      map[uint64]bool
	heard     map[string]uint64
	shownAs   map[string]uint64
	droppedAs map[string]uint64
	nameless  map[uint64]uint64
	believed  map[uint64]string
	crossed   map[uint64]crossing
}

type crossing struct {
	id   string
	read uint64
}

func newStoreFacts() *storeFacts {
	return &storeFacts{told: map[uint64]uint64{}, here: map[uint64]bool{}, heard: map[string]uint64{}, shownAs: map[string]uint64{}, droppedAs: map[string]uint64{}, nameless: map[uint64]uint64{}, believed: map[uint64]string{}, crossed: map[uint64]crossing{}}
}

func (f *storeFacts) clone() *storeFacts {
	return &storeFacts{told: maps.Clone(f.told), here: maps.Clone(f.here), heard: maps.Clone(f.heard), shownAs: maps.Clone(f.shownAs), droppedAs: maps.Clone(f.droppedAs), nameless: maps.Clone(f.nameless), believed: maps.Clone(f.believed), crossed: maps.Clone(f.crossed)}
}

func (f *storeFacts) isTold(id string, seq, read uint64) {
	f.told[seq], f.heard[id] = read, max(f.heard[id], seq)
	if _, isHere := f.here[seq]; !isHere {
		f.here[seq] = false
	}
}

const belowReach = "a page below the reach"

type awayPause struct {
	at, atMost time.Time
	tries      int
}

type mailWorld struct {
	*storeFacts
	facts map[string]*storeFacts

	box *inbox
	now time.Time

	stored  []storedCopy
	place   uint64
	gaps    []native.SessionMailPageGap
	losses  uint64
	air     []liveCopy
	mail    *airCall
	receipt *airCall
	refusal []airCall
	conn    int

	open     map[string]uint64
	order    []string
	handled  map[string]bool
	refused  map[string]bool
	saved    map[string]bool
	last     uint64
	past     uint64
	lastRead uint64
	words    map[uint64]uint64
	shown    map[uint64]bool
	wrong    string

	given         map[string]int
	needPage      map[string]bool
	quiet         time.Time
	pageWaitStore string
	earlier       *airCall
	beat          *boxBeat
	readBy        time.Time
	pausedFor     map[string]time.Time
	more          bool
	handing       []boxGive
	hasSpoken     bool
	went          map[string][]time.Time
	causes        []time.Time
	had           map[string]bool
	hadLeast      uint64
	hadMost       uint64
	settled       map[string]bool
	refusing      map[string]bool
	isNarrow      bool
	sentAway      map[string]awayPause
	readsInARow   int
	owesFirst     bool
	recovers      bool
	cameLive      map[string]bool
	isAgain       map[string]bool
	openIn        map[string]string
	turns         int
	wordOfOther   *uint64
	owesStart     bool
	isSignedIn    bool
	openedWith    uint64
	fullGaps      map[native.SessionGapID]bool
	isCause       bool
	isSent        func(verb string, c airCall)
	isGiven       func(key string, seq uint64)
	saidPlace     uint64
	isSetBack     bool
	pageEnds      map[uint64]spot
	former        map[uint64]string
	older         []liveCopy
	wasHeld       map[string]bool
	isFrozen      string
	began         uint64
	counted       map[uint64]bool
	store         string
	log           string
	rights        int
	dialling      bool
	oldReceipt    *airCall
	low           uint64
	left          map[string]bool
	sign          uint64
	shut          bool
	mark          bool
	answerGap     *native.SessionMailPageGap
	beaten        uint64
	answeredRead  uint64
	answeredBeat  *boxBeat
	met           map[string]bool
	receiptAfter  time.Time
	placesSentTo  string
	highestSent   uint64
	highestHeard  uint64
	toldHandled   *native.SessionHandled
	checks        bool
	pageMost      int

	recovery   uint64
	word       uint64
	proven     bool
	unread     map[string]bool
	savedOnce  map[string]bool
	ended      map[string]bool
	numbers    map[string]uint64
	boxStore   string
	pagedAt    time.Time
	storeIsOut bool
	named      uint64
	first      uint64
	stands     uint64
	isReading  bool
	dropped    uint64
	long       bool
}

const (
	putOffPause = 5 * time.Second

	searchOpen = 2
	searchPage = 2
)

func searchLimits() boxLimits {
	return boxLimits{
		open: searchOpen, putOff: putOffPause, repeat: 5 * time.Second, repeatMost: 30 * time.Second,
		spread: func(d time.Duration) time.Duration { return d },
		judge:  func(native.SessionMailCopy) *mailFault { return nil },
	}
}

func newMailWorld() *mailWorld {
	w := &mailWorld{
		storeFacts: newStoreFacts(), facts: map[string]*storeFacts{},
		box: newInbox(me, searchLimits()), now: boxStart, open: map[string]uint64{},
		handled: map[string]bool{}, refused: map[string]bool{}, saved: map[string]bool{}, shown: map[uint64]bool{},
		given: map[string]int{}, needPage: map[string]bool{},
		store: storeOne, log: logOne,
		left: map[string]bool{}, words: map[uint64]uint64{}, pausedFor: map[string]time.Time{},
		sign: 1, met: map[string]bool{}, checks: true, pageMost: searchPage,
		unread: map[string]bool{}, savedOnce: map[string]bool{}, had: map[string]bool{}, settled: map[string]bool{}, refusing: map[string]bool{}, sentAway: map[string]awayPause{}, cameLive: map[string]bool{}, isAgain: map[string]bool{}, openIn: map[string]string{}, went: map[string][]time.Time{}, pageEnds: map[uint64]spot{}, former: map[uint64]string{}, counted: map[uint64]bool{}, ended: map[string]bool{}, numbers: map[string]uint64{},
	}
	w.box.limits.spread = mostSpread
	w.box.limits.judge = w.judges
	w.connects()
	return w
}

const (
	refusableBody = "the library refuses this one"
	modeBody      = "this one has a mode of its own"
)

func (w *mailWorld) judges(c native.SessionMailCopy) *mailFault {
	if c.Body == refusableBody || c.Body == modeBody && w.isNarrow {
		return &mailFault{silent: true, isMode: c.Body == modeBody}
	}
	return nil
}

func hasMode(id string) bool { return strings.HasSuffix(id, "2") || strings.HasSuffix(id, "4") }

func (w *mailWorld) refusesWithoutAWord() {
	for id := range w.box.refusals {
		if w.ended[id] {
			continue
		}
		if !w.isRefusable(id) {
			w.fails("%s is refused, and neither the host nor its mode asks for that", id)
		}
		w.isRefusedWithoutAWord(id)
	}
}

func mostSpread(d time.Duration) time.Duration { return d + d/4 }

func (w *mailWorld) namesWait() (ms uint64, lasts time.Duration) {
	if w.long {
		return 30 * 24 * 3600 * 1000, 24 * time.Hour
	}
	return 7000, 8750 * time.Millisecond
}

func isOwnLoss(g native.SessionMailPageGap) bool {
	return g.Session == me && g.Kind == native.SessionMailGapKindLost
}

func (w *mailWorld) notes(g native.SessionMailPageGap) {
	w.gaps = append(w.gaps, g)
	if w.shut && w.mark && w.word != w.recovery && isOwnLoss(g) {
		w.unread[gapKey(g.GapID)] = true
	}
}

func (w *mailWorld) hasSaved(key string) bool { return w.saved[key] || w.savedOnce[key] }

func (w *mailWorld) losesTheList() {
	w.shut, w.mark, w.proven = true, true, false
	w.recovery++
	for _, g := range w.gaps {
		if key := gapKey(g.GapID); isOwnLoss(g) && !w.hasSaved(key) {
			w.unread[key] = true
		}
	}
}

func (w *mailWorld) changesStore() {
	if w.box.store == w.boxStore {
		return
	}
	if w.boxStore != "" {
		w.proven, w.named, w.first, w.stands, w.past, w.dropped, w.readBy = false, 0, 0, 0, 0, 0, time.Time{}
		w.isReading = false
		clear(w.numbers)
		for _, i := range w.box.items {
			f, hasShown := w.factsOf(w.box.store), false
			for seq := range f.told {
				hasShown = hasShown || f.here[seq] && w.knownIn(f, seq) == i.key
			}
			for _, c := range f.crossed {
				hasShown = hasShown || c.id == i.key && f.shownAs[c.id] != 0
			}
			w.left[i.key] = i.copy != nil && !hasShown
		}
		for key := range w.given {
			w.given[key] = 0
		}
	}
	w.storeFacts = w.factsOf(w.box.store)
	w.words = maps.Clone(w.told)
	maps.DeleteFunc(w.words, func(seq, _ uint64) bool { return !w.isUnread(w.knownAs(seq)) })
	clear(w.pageEnds)
	if w.pageWaitStore != "" && w.pageWaitStore != w.box.store {
		w.quiet, w.pageWaitStore = time.Time{}, ""
	}
	if w.mail != nil && w.boxStore != "" {
		w.mail.isStale = true
	}
	for _, c := range []*airCall{w.receipt, w.oldReceipt} {
		if c != nil && w.boxStore != "" {
			c.isLeft = true
		}
	}
	w.receiptAfter, w.highestSent, w.highestHeard, w.wordOfOther = time.Time{}, 0, 0, nil
	w.hadLeast, w.hadMost, w.boxStore = 0, 0, w.box.store
}

func (w *mailWorld) factsOf(store string) *storeFacts {
	if w.facts[store] == nil {
		w.facts[store] = newStoreFacts()
	}
	return w.facts[store]
}

func (w *mailWorld) takesLive(seq uint64, isTaken bool) {
	for _, i := range w.box.items {
		if isTaken && i.state != open && !(i.copy != nil && i.copy.Seq == seq) && w.now.Before(w.pausedFor[i.key]) {
			w.fails("the live copy %d is taken, and %s is still put off", seq, i.key)
		}
	}
}

func (w *mailWorld) isGivenAgain(i *boxItem) {
	if w.ended[i.key] {
		w.fails("%s has ended and is taken again as %d: it was heard of as %d, and the answered place is %d", i.key, i.copy.Seq, w.heard[i.key], w.stood())
	}
	w.heard[i.key] = max(w.heard[i.key], i.copy.Seq)
	delete(w.ended, i.key)
	maps.DeleteFunc(w.words, func(seq, _ uint64) bool { return w.knownAs(seq) == i.key })
}

func (w *mailWorld) joins() {
	w.box.slept, w.box.answerGaps = w.mark, nil
	if w.answerGap != nil {
		w.box.answerGaps = []string{w.answerGap.GapID}
	}
}

func (w *mailWorld) closes() {
	holds := slices.ContainsFunc(w.box.items, func(i *boxItem) bool {
		return i.gap != nil && i.gap.Session == me && !w.saved[i.key]
	})
	if got, want := w.box.isReadToTheEnd(), w.proven && !holds && w.answerGap == nil; got != want {
		w.fails("the own record is read to its end %t, want %t", got, want)
	}
	if w.mark && w.word == 0 && w.box.isReadToTheEnd() {
		w.word = w.recovery
		w.meets("the closing word goes out")
	}
}

func (w *mailWorld) hearsOfAnotherStore() {
	if w.storeIsOut && w.box.store != w.store && w.box.online && !w.shut && w.mail == nil && !w.now.Before(w.quiet) && !w.now.Before(w.box.until) && w.box.handing == nil && !w.now.Before(w.sentAway["read"+w.box.store].atMost) && !w.now.Before(w.sentAway[belowReach].atMost) {
		w.fails("the library has heard of another mailbox than its own, and no read goes")
	}
}

func (w *mailWorld) startsAgain() {
	w.box = newInbox(me, w.box.limits)
	w.air, w.mail, w.receipt, w.refusal, w.beat, w.earlier, w.oldReceipt = nil, nil, nil, nil, nil, nil, nil
	w.order, w.handing, w.answerGap, w.toldHandled, w.answeredBeat = nil, nil, nil, nil, nil
	w.hasSpoken, w.hadLeast, w.hadMost, w.wordOfOther = false, 0, 0, nil
	clear(w.settled)
	clear(w.refusing)
	clear(w.sentAway)
	clear(w.had)
	clear(w.cameLive)
	clear(w.isAgain)
	clear(w.openIn)
	clear(w.went)
	clear(w.pageEnds)
	w.began = 0
	clear(w.counted)
	maps.Copy(w.savedOnce, w.saved)
	clear(w.left)
	clear(w.pausedFor)
	for _, forgotten := range []map[string]uint64{w.open, w.numbers} {
		clear(forgotten)
	}
	clear(w.saved)
	clear(w.ended)
	clear(w.needPage)
	clear(w.given)
	w.word, w.answeredRead, w.named, w.first, w.stands, w.past, w.lastRead, w.dropped, w.low = 0, 0, 0, 0, 0, 0, 0, 0, 0
	clear(w.words)
	w.storeFacts, w.facts = newStoreFacts(), map[string]*storeFacts{}
	w.quiet, w.readBy, w.receiptAfter, w.pageWaitStore, w.boxStore = time.Time{}, time.Time{}, time.Time{}, "", ""
	w.shut, w.storeIsOut = false, false
	w.sign, w.owesFirst = w.sign+1, true
	w.connects()
}

func (w *mailWorld) fails(format string, args ...any) {
	if w.wrong == "" {
		w.wrong = fmt.Sprintf(format, args...)
	}
}

func (w *mailWorld) meets(event string) {
	if w.checks {
		w.met[event] = true
	}
}

func (w *mailWorld) heartbeat() boxBeat {
	w.beaten++
	return boxBeat{at: w.now.Add(time.Duration(w.beaten)), store: w.store, newest: w.newest(), gaps: len(w.gaps) > 0, receipts: w.box.receipts, confirms: !w.shut && w.answerGap == nil}
}

func (w *mailWorld) newest() uint64 {
	if len(w.stored) == 0 {
		return 0
	}
	return w.stored[len(w.stored)-1].seq
}

func (w *mailWorld) id(seq uint64) string {
	for _, c := range w.stored {
		if c.seq == seq && c.id != "" {
			return c.id
		}
	}
	return nameOf(seq)
}

func (w *mailWorld) isRefusable(id string) bool {
	return w.isNarrow && hasMode(id) && w.cameLive[id] || w.isNeverTaken(id)
}

func (w *mailWorld) isNeverTaken(id string) bool {
	return slices.ContainsFunc(w.stored, func(c storedCopy) bool { return c.refusable && w.id(c.seq) == id })
}

func (w *mailWorld) isRefusedWithoutAWord(id string) {
	if _, isOpen := w.open[id]; isOpen || !w.isRefusable(id) {
		return
	}
	if !w.ended[id] {
		w.hadMost = max(w.hadMost, w.shownAs[id], w.droppedAs[id])
		delete(w.had, id)
	}
	w.ended[id] = true
	w.letsGo(id)
	maps.DeleteFunc(w.words, func(seq, _ uint64) bool { return w.knownAs(seq) == id })
}

func (w *mailWorld) wasReadElsewhere(id string) bool {
	return slices.ContainsFunc(w.stored, func(c storedCopy) bool { return c.elsewhere && w.id(c.seq) == id })
}

func (w *mailWorld) knownAs(seq uint64) string { return w.knownIn(w.storeFacts, seq) }

func (w *mailWorld) knownIn(f *storeFacts, seq uint64) string {
	return cmp.Or(f.believed[seq], w.id(seq))
}

func (w *mailWorld) letsGo(id string) {
	for seq, read := range w.told {
		if w.knownAs(seq) == id && seq <= w.past && read < w.began {
			delete(w.told, seq)
			delete(w.words, seq)
		}
	}
	maps.DeleteFunc(w.crossed, func(seq uint64, c crossing) bool { return c.id == id && seq <= w.past && c.read < w.began })
}

func (w *mailWorld) logSeqOf(seq uint64, id string) uint64 {
	if id == w.former[seq] {
		return spotOf(seq).LogSeq
	}
	return w.spotAt(seq).LogSeq
}

func (w *mailWorld) isKnownAs(seq uint64, id string) {
	for _, numbers := range []map[uint64]uint64{w.told, w.words} {
		delete(numbers, seq)
	}
	delete(w.here, seq)
	if w.pageEnds[seq].LogSeq < w.logSeqOf(seq, id) {
		delete(w.pageEnds, seq)
	}
	if delete(w.believed, seq); id != w.id(seq) {
		w.believed[seq] = id
	}
}

func (w *mailWorld) isShownAs(seq uint64, id string, read uint64) {
	other := w.knownAs(seq)
	heard, isTold := w.told[seq]
	if c := w.crossed[seq]; c.id == id || c.read < read && !w.wasHeld[c.id] {
		delete(w.crossed, seq)
	}
	if other == id {
		return
	}
	if isTold && w.wasHeld[other] {
		w.crossed[seq] = crossing{id: other}
	} else if isTold && heard >= read && !w.isDone(other) {
		w.crossed[seq] = crossing{id: other, read: heard}
	}
	w.isKnownAs(seq, id)
}

func (w *mailWorld) comesInLine(id string, seq uint64) {
	before, other := w.crossed[seq], w.knownAs(seq)
	heard, isTold := w.told[seq]
	w.isShownAs(seq, id, w.lastRead+1)
	switch {
	case isTold && other != id && !w.isDone(other):
		w.crossed[seq] = crossing{id: other, read: heard}
	case before.id != "" && before.id != id:
		w.crossed[seq] = before
	}
}

func (w *mailWorld) isHeld(id string) bool {
	return slices.ContainsFunc(w.box.items, func(i *boxItem) bool { return i.copy != nil && i.key == id })
}

func (w *mailWorld) isDone(id string) bool { return w.ended[id] && w.isFinished(id) }

func (w *mailWorld) refusesInDoubt(seq uint64) bool {
	isInDoubt := func(id string) bool {
		if !w.ended[id] || w.isFinished(id) {
			return false
		}
		for at := range w.told {
			if at <= w.past && w.knownAs(at) == id && w.here[at] && w.crossed[at].read == 0 {
				return false
			}
		}
		return true
	}
	_, isTold := w.told[seq]
	c := w.crossed[seq]
	return c.id != "" && c.read != 0 && isInDoubt(c.id) || isTold && isInDoubt(w.knownAs(seq))
}

func (w *mailWorld) isOnlyHeardOf(seq uint64) bool {
	_, isWord := w.words[seq]
	_, isNameless := w.nameless[seq]
	c := w.crossed[seq]
	return isWord || isNameless || c.id != "" && c.read != 0 && w.isUnread(c.id) || w.refusesInDoubt(seq)
}

func (w *mailWorld) isUnheard(seq uint64) bool {
	return w.knownAs(seq) != w.id(seq) && w.crossed[seq].id != w.id(seq)
}

func (w *mailWorld) spotAt(seq uint64) spot {
	at := spotOf(seq)
	at.LogID = w.log
	if w.former[seq] != "" {
		at.LogSeq += 10
	}
	return at
}

func (w *mailWorld) copyOf(seq uint64) native.SessionMailCopy { return w.copyAs(seq, w.id(seq)) }

func (w *mailWorld) copyAs(seq uint64, id string) native.SessionMailCopy {
	c := copyOf(seq)
	c.LogSeq = w.spotAt(seq).LogSeq
	if c.MessageID = id; w.isNeverTaken(c.MessageID) {
		c.Body = refusableBody
	} else if hasMode(c.MessageID) {
		c.Body = modeBody
	}
	return c
}

func (w *mailWorld) holdsUpTo(seq uint64) bool {
	return slices.ContainsFunc(w.stored, func(c storedCopy) bool {
		return c.seq <= seq && w.holds(c.seq)
	})
}

func (w *mailWorld) isEnded(seq uint64) bool { return w.handled[w.id(seq)] || w.refused[w.id(seq)] }

func (w *mailWorld) connects() {
	if len(w.open) == searchOpen {
		w.meets("a new connection with a full row")
	}
	for _, r := range w.refusal {
		if r.store == w.store {
			w.meets("a refusal crosses a break")
		}
	}
	w.receiptAfter, w.highestSent = time.Time{}, w.highestHeard
	delete(w.sentAway, belowReach)
	w.dialling, w.recovers = false, false
	clear(w.went)
	w.conn++
	w.earlier, w.oldReceipt = w.mail, w.receipt
	w.older = nil
	w.air, w.mail, w.receipt, w.refusal, w.beat = nil, nil, nil, nil, nil
	w.readBy, w.more, w.proven, w.past, w.isReading = time.Time{}, false, false, 0, false
	w.owesStart, w.isSignedIn, w.fullGaps = false, false, nil
	w.box.connect(w.now)
	w.keepsOnlyWhatIsOpen("on a new connection")
	if !w.shut {
		w.opensMail()
	}
	w.pump()
}

func (w *mailWorld) opensMail() {
	w.isSignedIn, w.openedWith = w.isSignedIn || w.sign != w.openedWith, w.sign
	w.box.opens(w.sign, listNumber{w.log, 1})
	w.box.isSignedIn = w.isSignedIn
}

func (w *mailWorld) keepsOnlyWhatIsOpen(when string) {
	if at := slices.IndexFunc(w.box.items, func(i *boxItem) bool { return i.state != open }); at >= 0 {
		w.fails("%s waits in memory %s", w.box.items[at].key, when)
	}
}

var searchAnswers = []string{
	"the page comes", "the receipt is answered", "the refusal is answered", "time passes", "the host call succeeds", "the host call fails",
	"the read's answer is lost", "the receipt's answer is lost", "the refusal's answer is lost", "the service makes the page",
}

func lastMinute(times []time.Time, now time.Time) []time.Time {
	return slices.DeleteFunc(slices.Clone(times), func(at time.Time) bool { return now.Sub(at) >= time.Minute })
}

func (w *mailWorld) mayGo() int {
	unanswered := 0
	for pause, at := w.box.limits.repeat, time.Duration(0); at < time.Minute; pause = min(2*pause, w.box.limits.repeatMost) {
		unanswered++
		at += pause
	}
	most := unanswered + len(w.stored) + int(w.losses) + len(lastMinute(w.causes, w.now))
	if w.isCause {
		most++
	}
	return most
}

func (w *mailWorld) waitsLonger(to string) {
	p := w.sentAway[to]
	pause := doubled(w.box.limits.repeat, p.tries, w.box.limits.repeatMost)
	p.at, p.atMost = w.now.Add(pause), w.now.Add(w.box.limits.spread(pause))
	p.tries++
	w.sentAway[to] = p
}

func (w *mailWorld) isAnswered(to string, isElsewhere bool) {
	if _, waits := w.sentAway[to]; isElsewhere && !waits {
		w.waitsLonger(to)
	} else if !isElsewhere {
		delete(w.sentAway, to)
	}
}

func (w *mailWorld) sends(what string, was *airCall, c *airCall) *airCall {
	c.at = w.now
	if w.isSent != nil {
		w.isSent(what, *c)
	}
	if p, waits := w.sentAway[what+c.store]; waits {
		if w.now.Before(p.at) {
			w.fails("a %s goes to the same mailbox %s before the pause after the answer with another one is over", what, p.at.Sub(w.now))
		}
		w.waitsLonger(what + c.store)
	}
	w.went[what+c.ofID] = append(lastMinute(w.went[what+c.ofID], w.now), w.now)
	if n, most := len(w.went[what+c.ofID]), w.mayGo(); n > most {
		w.fails("a %s goes %d times in a minute, and at most %d have a reason", what, n, most)
	}
	if was != nil && was.sign == c.sign && w.now.Sub(was.at) < w.box.limits.repeat {
		w.fails("a second %s goes %s after the first, which has no answer", what, w.now.Sub(was.at))
	}
	return c
}

func (w *mailWorld) waitsForNothingLost() {
	open := map[string]bool{}
	for _, c := range w.refusal {
		open[c.ofID] = true
	}
	for id, c := range w.box.refusals {
		if c.number != 0 && !open[id] {
			w.fails("the library waits for the answer to the refusal of %s, which went on an earlier connection", id)
		}
	}
	if w.box.read.number != 0 && w.mail == nil || w.box.receipt.number != 0 && w.receipt == nil {
		w.fails("the library waits for the answer to a call that went on an earlier connection")
	}
}

func (w *mailWorld) isUnread(id string) bool {
	return !w.ended[id] && !slices.ContainsFunc(w.box.items, func(i *boxItem) bool { return i.key == id })
}

func (w *mailWorld) isSentElsewhere() {
	if w.box.store != w.store {
		w.hearsOfOther()
	}
}

func (w *mailWorld) hearsOfOther() {
	read := w.lastRead
	w.wordOfOther = &read
}

func (w *mailWorld) hearsElsewhere(store, id string, seq uint64) {
	f := w.factsOf(store)
	if f.believed[seq] != "" && id == w.id(seq) {
		delete(f.believed, seq)
		delete(f.here, seq)
	}
	f.isTold(id, seq, w.lastRead)
}

func (w *mailWorld) hearsOf(id string, seq uint64) {
	if at, isEnd := w.pageEnds[seq]; isEnd && at.LogID != w.log && w.box.log == w.log {
		delete(w.pageEnds, seq)
	}
	if _, isHere := w.here[seq]; isHere && w.knownAs(seq) != id && (id != w.id(seq) || w.box.log != w.log) {
		if c := w.crossed[seq]; c.id == "" || c.id == id || w.isDone(c.id) {
			w.crossed[seq] = crossing{id: id, read: w.lastRead}
		}
		w.isOwedARead()
		return
	}
	if other := w.knownAs(seq); other != id {
		heard, isTold := w.told[seq]
		w.isKnownAs(seq, id)
		if delete(w.crossed, seq); isTold && !w.isDone(other) {
			w.crossed[seq] = crossing{id: other, read: heard}
		}
	}
	w.isTold(id, seq, w.lastRead)
	if seq > w.stood() && w.isUnread(id) {
		w.words[seq] = w.lastRead
	}
	w.isOwedARead()
}

func (w *mailWorld) isOwedARead() bool {
	for _, c := range w.stored {
		if c.seq <= w.past && w.isOnlyHeardOf(c.seq) {
			w.proven = false
			return true
		}
	}
	return false
}

func (w *mailWorld) readsWhatIsLeft() {
	switch {
	case !w.box.online || w.shut || w.mail != nil || w.now.Before(w.quiet) || w.now.Before(w.sentAway["read"+w.box.store].atMost) || w.now.Before(w.sentAway[belowReach].atMost) || w.box.handing != nil && w.box.handingIn == w.box.run:
	case w.owesFirst:
		w.fails("no read goes after a sign-in")
	case !w.readBy.IsZero() && !w.now.Before(w.readBy):
		w.fails("no read goes %s after a copy from an earlier connection was put off", w.now.Sub(w.readBy)+putOffPause)
	case w.isOwedARead() && !w.now.Before(w.readBy):
		w.fails("the copies %v are only heard of, and no read goes from the start", slices.Sorted(maps.Keys(w.words)))
	case w.more && w.box.isFree(w.now):
		w.fails("the page said that there is more, and no read goes")
	}
}

func (w *mailWorld) pump() {
	w.changesStore()
	defer func() {
		w.waitsForNothingLost()
		w.changesStore()
		w.namesWhatTheHostHas()
		w.keepsARecordOfEach()
		if at := w.box.answered(); at != w.stood() && !slices.ContainsFunc(w.stored, func(c storedCopy) bool { return w.refusesTheFormer(c.seq) }) {
			w.fails("the answered place is %d, want %d", at, w.stood())
		}
	}()
	defer w.readsWhatIsLeft()
	defer w.hearsOfAnotherStore()
	w.changesStore()
	w.joins()
	w.closes()
	for range 20 {
		due := w.box.next(w.now)
		w.refusesWithoutAWord()
		if due.unsafe {
			w.fails("the check before a receipt fails")
		}
		for _, g := range due.gives {
			if until := w.pausedFor[g.key]; w.now.Before(until) {
				w.fails("the host is given %s %s before the pause after its last \"not now\" is over", g.key, until.Sub(w.now))
			}
			if at := slices.IndexFunc(w.box.items, func(i *boxItem) bool { return i.key == g.key }); at >= 0 {
				i := w.box.items[at]
				if slices.ContainsFunc(w.box.items[:at], func(before *boxItem) bool { return before.state != open }) {
					w.fails("the host is given %s, and what stands before it waits", g.key)
				}
				if i.copy != nil && slices.ContainsFunc(w.stored, func(c storedCopy) bool { return c.seq == i.copy.Seq && c.hidden && !c.isGone }) {
					w.fails("the host is given %s under rights that hide it", g.key)
				}
				if i.copy != nil && w.isRefusable(g.key) {
					w.fails("the host is given %s in a mode that it does not take", g.key)
				}
				if i.gap != nil && w.saved[i.key] {
					w.fails("the host is given a gap that it has saved")
				}
				if i.copy != nil {
					if w.isGiven != nil {
						w.isGiven(g.key, i.copy.Seq)
					}
					w.numbers[g.key] = i.copy.Seq
				}
			}
			if w.needPage[g.key] {
				w.fails("the host is given %s again from memory, which it put off after a new connection", g.key)
			}
			if later := w.waitsForLater(w.itemOf(g.key)); later != "" {
				w.fails("the host is given %s again, and %s, which comes later, is still open", g.key, later)
			}
			delete(w.isAgain, g.key)
			w.openIn[g.key] = w.box.store
			w.given[g.key] = w.conn
			w.handing = append(w.handing, g)
		}
		if r := due.mail; r != nil {
			if w.shut {
				w.fails("a read goes while the list gate is shut")
			}
			if w.box.reading != noReading && w.box.handing != nil && w.box.handingIn == w.box.run {
				w.fails("a read goes before the present page has entered the host calls")
			}
			if w.now.Before(w.quiet) {
				w.fails("a read goes %s before the service's wait is over", w.quiet.Sub(w.now))
			}
			if w.now.Before(w.readBy) && w.wordOfOther == nil {
				w.fails("a read goes %s before the pause after a put-off is over", w.readBy.Sub(w.now))
			}
			isFree := r.MailboxID == "" && w.now.Before(w.sentAway["read"+w.box.store].atMost)
			for seq := range w.words {
				if !isFree && len(r.After) == 0 && seq <= w.past && r.Reach < seq {
					w.fails("copy %d is only heard of, and the new reading asks for %d at least", seq, r.Reach)
				}
			}
			if !isFree && len(r.After) == 0 && r.Reach < w.dropped {
				w.fails("copy %d was dropped, and the new reading asks for %d at least", w.dropped, r.Reach)
			}
			w.earlier = w.mail
			if _, isShort := w.sentAway[belowReach]; !isShort && (w.mail == nil || w.mail.sign != w.sign) {
				w.readsInARow = 0
			}
			w.readsInARow++
			w.mail = w.sends("read", w.mail, &airCall{number: w.box.read.number, reach: r.Reach, store: r.MailboxID, conn: w.conn, sign: w.sign, known: w.box.store})
			w.owesFirst = false
			w.readBy, w.more, w.lastRead = time.Time{}, false, w.box.read.number
			if after, named := r.After[me]; named {
				w.mail.after = &after
			}
		}
		if r := due.receipt; r != nil {
			if w.placesSentTo != r.MailboxID {
				w.placesSentTo, w.highestSent, w.highestHeard = r.MailboxID, 0, 0
			}
			if w.now.Before(w.receiptAfter) && r.Places[me].Seq <= w.highestSent {
				w.fails("a receipt repairs a lower answer without its pause")
			}
			w.receiptAfter, w.highestSent, w.low = time.Time{}, max(w.highestSent, r.Places[me].Seq), 0
			w.oldReceipt = w.receipt
			w.receipt = w.sends("receipt", w.receipt, &airCall{number: w.box.receipt.number, place: r.Places[me].Seq, gaps: r.Gaps, store: r.MailboxID, conn: w.conn, handled: r.Handled})
			w.checksReceipt(r)
		}
		for _, r := range due.refusals {
			var was *airCall
			id := w.id(r.Seq)
			if at := slices.IndexFunc(w.stored, func(c storedCopy) bool { return c.seq == r.Seq }); at >= 0 && w.isUnheard(r.Seq) {
				id, w.stored[at].elsewhere = w.knownAs(r.Seq), true
			}
			if former := w.former[r.Seq]; w.refusesTheFormer(r.Seq) && r.RequestID == callID(w.box.refusals[former].number) {
				id = former
			}
			if w.box.refusals[id] == nil {
				w.fails("number %d is refused, and it belongs to %s", r.Seq, id)
				continue
			}
			if at := slices.IndexFunc(w.refusal, func(c airCall) bool { return c.ofID == id && c.store == r.MailboxID }); at >= 0 {
				was = &w.refusal[at]
			}
			c := w.sends("refusal", was, &airCall{number: w.box.refusals[id].number, ofID: id, place: r.Seq, store: r.MailboxID, conn: w.conn})
			w.refusal = slices.DeleteFunc(w.refusal, func(old airCall) bool { return old.ofID == c.ofID })
			w.refusal = append(w.refusal, *c)
		}
		if len(due.gives) == 0 && due.mail == nil && due.receipt == nil && len(due.refusals) == 0 {
			w.givesAtOnce()
			return
		}
	}
	w.fails("the library finds something due without end")
}

func (w *mailWorld) lowestHere(id string) (lowest uint64) {
	for seq := range w.told {
		if w.knownAs(seq) == id && (lowest == 0 || seq < lowest) {
			lowest = seq
		}
	}
	for seq, c := range w.crossed {
		if c.id == id && (lowest == 0 || seq < lowest) {
			lowest = seq
		}
	}
	return lowest
}

func (w *mailWorld) waitsForLater(i *boxItem) (later string) {
	if !w.isAgain[i.key] {
		return ""
	}
	at := slices.Index(w.box.items, i)
	number := func(i *boxItem) uint64 { return cmp.Or(w.lowestHere(i.key), i.copy.Seq) }
	for n, other := range w.box.items {
		isLater := n > at
		if i.gap == nil && other.gap == nil {
			isLater = number(other) > number(i)
		}
		if _, isOpen := w.open[other.key]; isLater && isOpen && w.openIn[other.key] == w.box.store {
			return other.key
		}
	}
	return ""
}

func (w *mailWorld) givesAtOnce() {
	b := w.box
	at := slices.IndexFunc(b.items, func(i *boxItem) bool { return i.state != open })
	if at < 0 || b.handing != nil || b.count(open) == searchOpen {
		return
	}
	i := b.items[at]
	if w.now.Before(w.pausedFor[i.key]) || w.waitsForLater(i) != "" {
		return
	}
	w.fails("%s waits for the host, and nothing holds it", i.key)
}

func (w *mailWorld) checksReceipt(r *native.SessionReceiptRequest) {
	isOfAFullRecord := len(r.Places) == 0 && r.Handled == nil && len(r.Gaps) > 0 && !slices.ContainsFunc(r.Gaps, func(g native.SessionGapID) bool { return !w.fullGaps[g] })
	if w.box.reading == noReading && !isOfAFullRecord {
		w.fails("a receipt goes before the first normal page of this connection")
	}
	if w.answerGap != nil && slices.Contains(r.Gaps, idsOf(*w.answerGap)[0]) && !w.saved[gapKey(w.answerGap.GapID)] {
		w.fails("a receipt confirms a list answer's gap before its save")
	}
	at := r.Places[me]
	for i, c := range w.stored {
		if c.seq <= at.Seq && w.isOnlyHeardOf(c.seq) {
			w.fails("a receipt names %d, and copy %d is only heard of", at.Seq, c.seq)
		}
		w.stored[i].elsewhere = c.elsewhere || c.seq <= at.Seq && w.isUnheard(c.seq)
	}
	if at.Seq > w.newest() {
		w.fails("a receipt names %d, and the newest copy is %d", at.Seq, w.newest())
	}
	isHeld := w.holdsUpTo(w.named) || at.Seq >= w.stood() && w.first != 0 && !(w.ended[w.knownAs(w.first)] && w.isFinished(w.knownAs(w.first)))
	isSeen := slices.ContainsFunc(w.stored, func(c storedCopy) bool { return at.Seq < c.seq && c.seq <= w.named && !c.hidden })
	if at.Seq != 0 && at.Seq < w.named && w.box.number.Seq >= w.named && !isHeld && isSeen {
		w.fails("a receipt names %d, and one before it has named %d", at.Seq, w.named)
	}
	if at.Seq >= w.named {
		w.named, w.first = at.Seq, 0
	}
	for _, c := range w.stored {
		if c.isLitLive && !w.holds(c.seq) {
			continue
		}
		if c.seq > w.place && c.seq <= at.Seq && !w.isEnded(c.seq) && !c.hidden && !w.wasReadElsewhere(w.id(c.seq)) {
			w.fails("a receipt names %d, and %d is neither handled nor refused", at.Seq, c.seq)
		}
	}
	for _, g := range r.Gaps {
		if !w.saved[gapKey(g.GapID)] {
			w.fails("a receipt names a gap that the host has not saved")
		}
	}
	if h := r.Handled; h != nil && (!w.handled[h.MessageID] || !w.counted[h.LogSeq/100] || w.id(h.LogSeq/100) != h.MessageID && w.former[h.LogSeq/100] != h.MessageID) {
		w.fails("a receipt names %s at log place %d as handled by the host", h.MessageID, h.LogSeq)
	}
	if at.Seq > w.place && at.LogSeq != w.spotAt(at.Seq).LogSeq && w.believed[at.Seq] == "" {
		w.fails("a receipt names %d by the log place %d of the message that had this number before", at.Seq, at.LogSeq)
	}
	if at.Seq != 0 && at.Seq != w.past && !w.isPlace(at.Seq) {
		w.fails("a receipt names %d, where neither a page ends nor the library has finished a copy", at.Seq)
	}
}

func (w *mailWorld) itemOf(key string) *boxItem {
	return w.box.items[slices.IndexFunc(w.box.items, func(i *boxItem) bool { return i.key == key })]
}

func (w *mailWorld) gives(g boxGive) {
	if _, open := w.open[g.key]; open {
		w.fails("the host is given %s a second time beside its open call", g.key)
	}
	w.open[g.key] = g.given
	w.order = append(w.order, g.key)
	if len(w.open) > searchOpen {
		w.fails("the host has %d open calls", len(w.open))
	}
	i := w.itemOf(g.key)
	if i.copy == nil {
		return
	}
	w.had[i.key], w.hadLeast = true, max(w.hadLeast, w.shownAs[i.key])
	for _, c := range w.stored {
		seenID := slices.ContainsFunc(w.stored, func(other storedCopy) bool { return w.id(other.seq) == w.id(c.seq) && w.shown[other.seq] })
		isNews := w.former[c.seq] != "" && (w.believed[c.seq] != "" || w.given[i.key] < w.conn)
		if c.seq < i.copy.Seq && !isNews && !c.hidden && !c.late && !w.wasReadElsewhere(w.id(c.seq)) && !seenID && !w.handled[w.id(c.seq)] && !w.refused[w.id(c.seq)] && !w.isRefusable(w.id(c.seq)) && !w.ended[w.id(c.seq)] && w.id(c.seq) != i.key {
			w.fails("the host is given %d before %d", i.copy.Seq, c.seq)
		}
	}
	w.shown[i.copy.Seq] = true
	for _, c := range w.stored {
		if w.id(c.seq) == i.key {
			w.shown[c.seq] = true
		}
	}
}

func (w *mailWorld) page() native.SessionMailPage {
	from := w.place
	if w.mail.after != nil {
		from = *w.mail.after
	}
	p := native.SessionMailPage{MailboxID: w.store, LogID: w.log, Gaps: pageGaps(w.gaps...)}
	through := from
	for _, c := range w.stored {
		if c.seq <= from {
			continue
		}
		if len(p.Copies) == w.pageMost {
			p.More = true
			break
		}
		through = c.seq
		if !c.hidden {
			copy := w.copyOf(c.seq)
			copy.LogID = w.log
			p.Copies = append(p.Copies, copy)
		}
	}
	p.Through = map[string]native.SessionPlace{me: w.spotAt(through)}
	if len(p.Copies) == 0 && len(w.stored) > 0 && through > from {
		w.meets("a page holds only hidden copies")
	}
	return p
}

func (w *mailWorld) answersPage() native.SessionMailPage {
	if p := w.mail.made; p != nil {
		return *p
	}
	return w.page()
}

var searchEvents = []string{
	"a copy is stored", "a hidden copy is stored", "a copy that the library refuses is stored", "the live copy arrives", "the live copy arrives damaged", "the live copy arrives without the number before it", "the live copy is lost", "the page comes",
	"the read is told to wait", "the read's answer is lost", "an earlier read is answered", "the page ends before a copy that cannot be judged", "the host handles the oldest", "the host handles the newest", "the host puts off the oldest",
	"the host refuses the oldest", "the receipt is answered", "the receipt's answer is lost", "the refusal is answered",
	"the connection changes", "time passes", "a gap is told", "a heartbeat", "a heartbeat goes out", "that heartbeat is answered", "the hidden copies come to light", "a hidden copy comes live", "a hidden copy comes live without its id",
	"the host call succeeds", "the host call fails",
	"the host handles it before its call returns", "the host puts it off before its call returns", "the host refuses it before its call returns",
	"the rights grow", "the rights shrink", "the new connection stands",
	"the mailbox store is restored", "the mailbox before comes back", "the mailbox before comes back without a heartbeat", "the log is restored", "a message gets a second number", "a message gets a second number that no page shows", "the mailbox is set back, and its oldest number goes to another message", "the mailbox is set back under the connection", "the mailbox loses its oldest message under the connection", "the older live copy of a set-back number arrives late", "the host changes a topic", "the host's modes change",
	"the receipt is told to wait", "the refusal is told to wait", "the refusal's answer is lost", "an earlier receipt is answered",
	"the list gate shuts", "the list gate opens", "a list answer brings a gap", "the answer gap is saved",
	"the records are restored", "the records are restored to place 1", "the records are restored without a heartbeat", "a receipt answers with a lower place", "a read is answered twice", "a heartbeat is answered twice",
	"an unknown heartbeat is answered", "a full-record page comes", "the service makes the page",
	"the page ends after its first gap", "a gap that is no own loss is told", "the closing word is saved", "the closing word is not saved",
	"the program starts again", "another program confirms all", "the page ends early without a word", "the page only names a wait",
}

func (w *mailWorld) happens(event string) (happened bool) {
	w.isCause = !slices.Contains(searchAnswers, event)
	defer func() {
		if happened && w.isCause {
			w.causes = append(lastMinute(w.causes, w.now), w.now)
			if strings.HasSuffix(event, "is told to wait") {
				w.causes = append(w.causes, w.now)
			}
		}
		w.isCause = false
	}()
	w.joins()
	waitMs, wait := w.namesWait()
	switch event {
	case "the page ends after its first gap":
		if w.mail == nil || w.mail.lost || len(w.gaps) == 0 {
			return false
		}
		p := w.page()
		if len(p.Gaps) == 1 && len(p.Copies) == 0 && !p.More {
			return false
		}
		from := w.place
		if w.mail.after != nil {
			from = *w.mail.after
		}
		p.Gaps, p.Copies, p.More = p.Gaps[:1], nil, w.mail.after == nil
		p.Through = map[string]native.SessionPlace{me: w.spotAt(from)}
		if !p.More {
			p.RetryAfterMs = waitMs
		}
		w.takesPage(p)
	case "a gap that is no own loss is told":
		if len(w.gaps) == 2 {
			return false
		}
		w.losses++
		g := otherGap(w.losses)
		if w.losses%2 == 0 {
			g.Session, g.Kind = me, native.SessionMailGapKindWentBack
		}
		w.notes(g)
		w.beats()
	case "the closing word is saved":
		if w.word == 0 {
			return false
		}
		if w.word == w.recovery {
			for _, g := range w.gaps {
				if key := gapKey(g.GapID); w.unread[key] && !w.hasSaved(key) {
					w.fails("the recovery is closed, and the host has not saved %s", key)
				}
			}
			clear(w.unread)
			w.mark = false
			w.meets("the closing word ends the mark")
		} else {
			w.meets("a late closing word leaves the later mark")
		}
		w.word = 0
	case "the closing word is not saved":
		if w.word == 0 {
			return false
		}
		w.word = 0
	case "the program starts again":
		w.startsAgain()
	case "another program confirms all":
		if w.place == w.newest() {
			return false
		}
		for i := range w.stored {
			w.stored[i].elsewhere = w.stored[i].elsewhere || w.stored[i].seq > w.place
		}
		w.place = w.newest()
	case "the page only names a wait":
		if w.mail == nil || w.mail.lost {
			return false
		}
		w.takesPage(native.SessionMailPage{MailboxID: w.store, LogID: w.log, RetryAfterMs: waitMs})
	case "the page ends early without a word":
		if w.mail == nil || w.mail.lost {
			return false
		}
		p := w.page()
		if len(p.Copies) == 0 {
			return false
		}
		last := p.Copies[len(p.Copies)-1]
		p.Copies, p.More = p.Copies[:len(p.Copies)-1], false
		p.Through = map[string]native.SessionPlace{me: w.spotAt(last.Seq - 1)}
		w.takesPage(p)
	case "the service names long waits":
		if w.long {
			return false
		}
		w.long = true
	case "the list gate shuts":
		if w.shut {
			return false
		}
		w.losesTheList()
		w.box.shuts()
		w.keepsOnlyWhatIsOpen("while the list gate is shut")
	case "the list gate opens":
		if !w.shut {
			return false
		}
		w.shut, w.readBy, w.recovers = false, time.Time{}, true
		w.sign, w.owesFirst = w.sign+1, true
		w.opensMail()
	case "a list answer brings a gap":
		if w.answerGap != nil {
			return false
		}
		if len(w.gaps) == 0 {
			w.losses++
			w.notes(caseGap(w.losses))
		}
		g := w.gaps[len(w.gaps)-1]
		w.answerGap = &g
	case "the answer gap is saved":
		if w.answerGap == nil {
			return false
		}
		g := *w.answerGap
		w.answerGap, w.mark, w.word = nil, false, 0
		clear(w.unread)
		w.saved[gapKey(g.GapID)] = true
		w.box.answerGapIsSaved(idsOf(g)[0])
	case "the records are restored", "the records are restored to place 1", "the records are restored without a heartbeat":
		to := uint64(0)
		if event == "the records are restored to place 1" {
			to = 1
		}
		if w.place <= to {
			return false
		}
		w.place = to
		w.losses++
		w.notes(caseGap(w.losses))
		if event != "the records are restored without a heartbeat" {
			w.beats()
		}
	case "a receipt answers with a lower place":
		if w.receipt == nil || w.receipt.place <= w.place || w.receipt.store != w.store {
			return false
		}
		w.isAnswered("receipt"+w.receipt.store, false)
		w.takesReceiptGaps()
		if !w.receipt.isLeft {
			w.counts(w.place)
			w.receiptAfter, w.highestHeard = w.receipt.at.Add(w.box.limits.repeat), max(w.highestHeard, w.receipt.place)
		}
		number := w.receipt.number
		w.receipt = nil
		w.box.receipted(number, w.standing(), w.now)
	case "a read is answered twice":
		if w.answeredRead == 0 {
			return false
		}
		before := boxState(w.box)
		p := pageOf(99, 99)
		p.Gaps = pageGaps(caseGap(99))
		_, err := w.box.paged(w.answeredRead, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now)
		w.box.paged(w.answeredRead, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
			Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 99_000,
		}}, w.now)
		if boxState(w.box) != before || err != nil {
			w.fails("a second answer to one read changes mail")
		}
	case "a heartbeat is answered twice":
		if w.answeredBeat == nil {
			return false
		}
		h := *w.answeredBeat
		h.unknown, h.gaps, h.newest, h.store = !h.unknown, true, 99, storeTwo
		before := boxState(w.box)
		w.box.beats(h, w.now)
		if boxState(w.box) != before {
			w.fails("a second answer to one heartbeat changes mail")
		}
	case "an unknown heartbeat is answered":
		h := w.heartbeat()
		h.unknown = true
		w.hears(h)
	case "a full-record page comes":
		if w.mail == nil || w.mail.lost || len(w.gaps) == 0 {
			return false
		}
		p := native.SessionMailPage{MailboxID: w.store, LogID: w.log, GapsFull: true, Gaps: pageGaps(w.gaps...), RetryAfterMs: waitMs}
		w.takesPage(p)
	case "the host call succeeds", "the host call fails":
		if len(w.handing) == 0 {
			return false
		}
		g := w.handing[0]
		w.handing = w.handing[1:]
		failed, hasSpoken := event == "the host call fails", w.hasSpoken
		w.hasSpoken = false
		if !failed && !hasSpoken {
			w.gives(g)
		}
		needsPage := w.needsPage(g.key)
		w.box.gave(g.key, g.given, failed, w.now)
		if failed && !hasSpoken {
			w.isPutOff(g.key, needsPage)
		}
	case "the host handles it before its call returns", "the host puts it off before its call returns", "the host refuses it before its call returns":
		if len(w.handing) == 0 || w.hasSpoken {
			return false
		}
		w.gives(w.handing[0])
		w.hasSpoken = true
		w.speaks(w.handing[0].key, map[string]boxWord{
			"the host handles it before its call returns":  boxHandled,
			"the host puts it off before its call returns": boxNotNow,
			"the host refuses it before its call returns":  boxNever,
		}[event])
	case "the rights grow", "the rights shrink":
		if w.dialling {
			return false
		}
		w.rights++
		w.dialling = true
		w.earlier = w.mail
		w.box.disconnect()
		w.box.shuts()
		w.shut, w.proven, w.isReading, w.past = true, false, false, 0
		w.mail, w.receipt, w.refusal = nil, nil, nil
		w.air = nil
		if event == "the rights shrink" {
			for i := range w.stored {
				if w.stored[i].seq%2 == 0 {
					w.stored[i].hidden = true
				}
			}
		}
	case "the new connection stands":
		if !w.dialling {
			return false
		}
		w.shut = false
		w.sign, w.owesFirst = w.sign+1, true
		w.connects()
	case "the mailbox store is restored", "the mailbox store is restored without a heartbeat",
		"the mailbox before comes back", "the mailbox before comes back without a heartbeat", "the mailbox before comes back without its newest message":
		from, to := storeOne, storeTwo
		if strings.HasPrefix(event, "the mailbox before") {
			from, to = to, from
		}
		if w.store != from {
			return false
		}
		w.store, w.storeIsOut = to, false
		if strings.HasSuffix(event, "without its newest message") {
			w.stored = w.stored[:len(w.stored)-1]
		}
		if len(w.open) > 0 {
			w.meets("a restore with open calls")
		}
		w.receiptAfter = time.Time{}
		w.place = 0
		w.air = nil
		w.losses++
		w.gaps = nil
		w.notes(native.SessionMailPageGap{GapID: callID(w.losses), Kind: native.SessionMailGapKindLost, Session: me, MailboxID: w.store, Since: w.losses})
		if !strings.HasSuffix(event, "without a heartbeat") {
			w.hears(w.heartbeat())
		}
	case "the log is restored":
		if w.log == logTwo {
			return false
		}
		w.log = logTwo
		w.shut, w.proven, w.isReading, w.past = true, false, false, 0
		w.box.shuts()
		w.box.disconnect()
		w.dialling = true
		w.mail, w.receipt, w.refusal = nil, nil, nil
		w.air = nil
	case "a message gets a second number", "a message gets a second number that no page shows":
		if len(w.stored) == 0 || w.isFrozen == w.store {
			return false
		}
		n := w.newest() + 1
		id := w.id(w.stored[0].seq)
		isUnshown := event != "a message gets a second number"
		if _, isOpen := w.open[id]; isUnshown && !w.isEnded(w.stored[0].seq) && !(isOpen && w.box.store == w.store && w.shownAs[id] != 0) {
			return false
		}
		w.stored = append(w.stored, storedCopy{seq: n, id: id, hidden: isUnshown, isUnshown: isUnshown})
		w.air = append(w.air, liveCopy{seenCopy: seenCopy{w.spotAt(n), id}, store: w.store, before: n - 1, list: listNumber{w.log, 1}})
	case "the mailbox is set back, and its oldest number goes to another message", "the mailbox is set back under the connection":
		if len(w.stored) == 0 || w.dialling || w.store != w.box.store || w.isFrozen == w.store || w.former[w.stored[0].seq] != "" {
			return false
		}
		n := w.stored[0].seq
		former := liveCopy{seenCopy: seenCopy{w.spotAt(n), w.id(n)}, store: w.store, before: n - 1, list: listNumber{w.log, 1}}
		w.former[n] = w.id(n)
		for _, f := range w.facts {
			f.believed[n] = w.former[n]
		}
		for _, c := range w.stored[1:] {
			w.shown[c.seq] = w.shown[c.seq] || w.shown[n] && w.id(c.seq) == w.former[n]
		}
		w.stored[0] = storedCopy{seq: n, id: fmt.Sprintf("another %d", n)}
		delete(w.shown, n)
		w.place = min(w.place, n-1)
		w.losses++
		w.notes(caseGap(w.losses))
		if event != "the mailbox is set back under the connection" {
			w.connects()
			break
		}
		for _, r := range []*airCall{w.receipt, w.oldReceipt} {
			w.stored[0].elsewhere = w.stored[0].elsewhere || r != nil && r.place >= n
		}
		w.beat, w.stored[0].late, w.older = nil, true, []liveCopy{former}
		w.air = slices.DeleteFunc(w.air, func(c liveCopy) bool { return c.Seq == n })
		w.air = append(w.air, liveCopy{seenCopy: seenCopy{w.spotAt(n), w.id(n)}, store: w.store, before: n - 1, list: listNumber{w.log, 1}})
	case "the host's modes change":
		w.isNarrow = !w.isNarrow
	case "the host changes a topic":
		if !w.shut {
			w.opensMail()
		}
	case "the receipt is told to wait":
		if w.receipt == nil {
			return false
		}
		w.box.receipted(w.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: waitMs}}, w.now)
		w.receipt = nil
	case "the refusal is told to wait":
		if len(w.refusal) == 0 {
			return false
		}
		r := w.refusal[0]
		w.refusal = w.refusal[1:]
		w.box.refusalAnswered(r.ofID, r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: waitMs}}, w.now)
	case "the refusal's answer is lost":
		if len(w.refusal) == 0 || w.refusal[0].lost {
			return false
		}
		w.refusal[0].lost = true
		w.refused[w.refusal[0].ofID] = true
	case "an earlier receipt is answered":
		if w.oldReceipt == nil {
			return false
		}
		r := w.oldReceipt
		w.oldReceipt = nil
		if r.number == w.box.receipt.number {
			w.isAnswered("receipt"+r.store, r.store != w.store)
		}
		if r.store != w.store {
			w.box.receipted(r.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{
				Code: native.SessionCallRefusalOtherMailbox, MailboxID: w.store,
			}}, w.now)
			w.endsAWait(r.at)
			w.isSentElsewhere()
			if w.receipt != nil && w.receipt.number == r.number {
				w.receipt = nil
			}
			break
		}
		if r.number == w.box.receipt.number && !r.isLeft {
			w.counts(r.place)
		}
		w.box.receipted(r.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{MailboxID: w.store, LogID: w.log, Places: map[string]spot{me: w.spotAt(r.place)}}}, w.now)
		if w.receipt != nil && w.receipt.number == r.number {
			w.receipt = nil
		}
	case "a copy is stored", "a hidden copy is stored", "a copy that the library refuses is stored":
		if w.isFrozen == w.store {
			return false
		}
		before := w.newest()
		isHidden := event == "a hidden copy is stored"
		w.stored = append(w.stored, storedCopy{seq: before + 1, hidden: isHidden, refusable: event == "a copy that the library refuses is stored"})
		if !isHidden {
			w.air = append(w.air, liveCopy{seenCopy: seenCopy{w.spotAt(before + 1), nameOf(before + 1)}, store: w.store, before: before, list: listNumber{w.log, 1}})
		}
	case "the live copy arrives without the number before it":
		if len(w.air) == 0 || w.air[0].id == "" {
			return false
		}
		w.air[0].before = math.MaxUint64
		w.meets(event)
		return w.happens("the live copy arrives")
	case "the live copy arrives damaged":
		if len(w.air) == 0 {
			return false
		}
		w.air[0] = liveCopy{seenCopy: seenCopy{spot: spot{Seq: w.air[0].Seq}}, store: w.air[0].store}
		w.meets(event)
		return w.happens("the live copy arrives")
	case "the mailbox loses its oldest message under the connection":
		if len(w.stored) == 0 || w.dialling || w.store != w.box.store || w.stored[0].isGone || w.former[w.stored[0].seq] != "" {
			return false
		}
		n := w.stored[0].seq
		w.stored[0].hidden, w.stored[0].isGone, w.isFrozen = true, true, w.store
		w.place = min(w.place, n-1)
		w.losses++
		w.notes(caseGap(w.losses))
		w.beat, w.air = nil, slices.DeleteFunc(w.air, func(c liveCopy) bool { return c.Seq == n })
		w.older = []liveCopy{{seenCopy: seenCopy{w.spotAt(n), w.id(n)}, store: w.store, before: n - 1, list: listNumber{w.log, 1}}}
	case "the older live copy of a set-back number arrives late":
		if len(w.older) == 0 || !w.box.online || w.box.store != w.older[0].store {
			return false
		}
		w.air, w.older = slices.Concat(w.older, w.air), nil
		w.meets(event)
		return w.happens("the live copy arrives")
	case "the live copy arrives", "the live copy is lost":
		if len(w.air) == 0 {
			return false
		}
		c := w.air[0]
		w.air = w.air[1:]
		for i := range w.stored {
			if w.stored[i].seq == c.Seq && w.stored[i].isUnshown {
				w.stored[i].hidden, w.stored[i].isUnshown = false, false
			}
		}
		if event == "the live copy arrives" {
			whole := w.copyAs(c.Seq, c.id)
			whole.LogSeq = c.LogSeq
			if c.id == "" {
				whole = native.SessionMailCopy{}
			}
			items, number, wasUnread := len(w.box.items), w.box.number.Seq, c.id != "" && w.isUnread(c.id)
			w.box.live(c, whole, w.now)
			if wasUnread && w.box.number.Seq == c.Seq && number != c.Seq && !w.isHeld(c.id) && w.box.refusals[c.id] == nil {
				w.fails("%s comes live in line as %d, and the row has lost it before the host gets it", c.id, c.Seq)
			}
			w.changesStore()
			w.storeIsOut = w.storeIsOut || w.box.online && c.store != w.box.store
			switch {
			case c.store != w.box.store && w.box.online:
				if c.id == "" {
					w.factsOf(c.store).nameless[c.Seq] = w.lastRead
				} else {
					w.hearsElsewhere(c.store, c.id, c.Seq)
				}
				w.hearsOfOther()
			case c.id == "" && w.box.online:
				w.nameless[c.Seq] = w.lastRead
				if w.isOwedARead() && w.mail != nil && w.mail.after != nil {
					w.mail.isStale = true
				}
			case len(w.box.items) > items || wasUnread && w.isHeld(c.id):
				w.comesInLine(c.id, c.Seq)
				w.cameLive[c.id] = true
				w.takesLive(c.Seq, true)
				w.isGivenAgain(w.box.items[slices.IndexFunc(w.box.items, func(i *boxItem) bool { return i.key == c.id })])
				w.past, w.told[c.Seq] = c.Seq, w.lastRead
				w.hasShown(c.id, c.Seq)
				if w.isOwedARead() && w.mail != nil && w.mail.after != nil {
					w.mail.isStale = true
				}
			case c.store == w.box.store && w.box.online:
				isTaken := w.box.number.Seq == c.Seq && number != c.Seq
				w.takesLive(c.Seq, isTaken)
				w.heard[c.id] = max(w.heard[c.id], c.Seq)
				if isTaken {
					w.comesInLine(c.id, c.Seq)
					w.cameLive[c.id] = true
					w.past = max(w.past, c.Seq)
					w.hasShown(c.id, c.Seq)
					w.isRefusedWithoutAWord(c.id)
				}
				w.hearsOf(c.id, c.Seq)
				if w.mail != nil && w.mail.after != nil && w.isOwedARead() {
					w.mail.isStale = true
				}
			}
			w.pump()
		}
	case "the service makes the page":
		if w.mail == nil || w.mail.lost || w.mail.made != nil {
			return false
		}
		p := w.page()
		w.mail.made = &p
	case "the page comes":
		if w.mail == nil || w.mail.lost {
			return false
		}
		w.takesPage(w.answersPage())
	case "the read's answer is lost":
		if w.mail == nil || w.mail.lost {
			return false
		}
		w.mail.lost = true
	case "an earlier read is answered":
		if w.earlier == nil {
			return false
		}
		latest := w.mail
		w.mail = w.earlier
		p, number, after, asked := w.answersPage(), w.earlier.number, w.earlier.after, w.earlier.store
		w.mail, w.earlier = latest, nil
		isHeard := number == w.box.read.number
		if isHeard && asked != "" {
			w.isAnswered("read"+asked, false)
		}
		if _, err := w.box.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
			w.fails("the page of an earlier read is not read: %v", err)
		}
		if latest != nil && latest.number == number {
			w.mail = nil
		}
		if isHeard {
			w.changesStore()
			w.shows(p, after)
			w.forgets()
		}
	case "the page ends before a copy that cannot be judged":
		if w.mail == nil || w.mail.lost {
			return false
		}
		p := w.page()
		if p.More || len(p.Copies) == 0 {
			return false
		}
		last := p.Copies[len(p.Copies)-1]
		p.Copies = p.Copies[:len(p.Copies)-1]
		p.Through = map[string]native.SessionPlace{me: {LogID: logOne}}
		if last.Seq > 1 {
			p.Through[me] = w.spotAt(last.Seq - 1)
		}
		p.RetryAfterMs = waitMs
		w.takesPage(p)
	case "the read is told to wait":
		if w.mail == nil || w.mail.lost {
			return false
		}
		number := w.mail.number
		w.pageWaitStore = ""
		w.owesStart = w.owesStart || w.mail.after == nil && !w.mail.isStale
		w.mail, w.quiet = nil, w.now.Add(wait)
		w.answeredRead = number
		delete(w.sentAway, belowReach)
		w.box.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: waitMs}}, w.now)
	case "the host handles the oldest", "the host handles the newest", "the host puts off the oldest", "the host refuses the oldest":
		return w.host(event)
	case "the receipt is answered":
		if w.receipt == nil || w.receipt.lost {
			return false
		}
		w.answersReceipt()
	case "the receipt's answer is lost":
		if w.receipt == nil || w.receipt.lost {
			return false
		}
		w.oldReceipt = w.receipt
		w.takesReceipt()
		w.receipt.lost = true
	case "the refusal is answered":
		if len(w.refusal) == 0 {
			return false
		}
		r := w.refusal[0]
		w.refusal = w.refusal[1:]
		w.refused[r.ofID] = true
		if open := w.box.refusals[r.ofID]; open != nil && open.number == r.number {
			w.settled[r.ofID] = true
		}
		w.isAnswered("refusal"+r.store, false)
		if _, isHere := w.here[r.place]; isHere && r.store == w.box.store {
			w.here[r.place] = true
		}
		w.box.refusalAnswered(r.ofID, r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	case "the connection changes":
		w.connects()
	case "time passes":
		at := w.box.wake(w.now)
		if at.IsZero() {
			return false
		}
		w.now = at
	case "a gap is told":
		if len(w.gaps) == 2 {
			return false
		}
		w.losses++
		w.notes(native.SessionMailPageGap{GapID: callID(w.losses), Kind: native.SessionMailGapKindLost, Session: me, MailboxID: w.store, Since: w.losses})
		w.beats()
	case "a heartbeat":
		w.beats()
	case "a heartbeat goes out":
		if w.beat != nil {
			return false
		}
		h := w.heartbeat()
		w.beat = &h
	case "that heartbeat is answered":
		if w.beat == nil {
			return false
		}
		h := *w.beat
		w.beat = nil
		w.hears(h)
	case "a hidden copy comes live", "a hidden copy comes live without its id":
		i := slices.IndexFunc(w.stored, func(c storedCopy) bool { return c.hidden && !c.isUnshown && !c.isGone })
		if i < 0 || !w.box.online || w.dialling {
			return false
		}
		c := &w.stored[i]
		c.hidden, c.late, c.isLitLive = false, true, true
		w.air = append([]liveCopy{{seenCopy: seenCopy{w.spotAt(c.seq), w.id(c.seq)}, store: w.store, before: c.seq - 1, list: listNumber{w.log, 1}}}, w.air...)
		w.meets(event)
		if event != "a hidden copy comes live" {
			return w.happens("the live copy arrives damaged")
		}
		return w.happens("the live copy arrives")
	case "the hidden copies come to light":
		lit := false
		for i := range w.stored {
			if w.stored[i].isGone {
				continue
			}
			lit = lit || w.stored[i].hidden && w.stored[i].seq > w.place
			if w.stored[i].hidden && w.stored[i].seq > w.place {
				w.stored[i].late = w.stored[i].seq <= w.last
			}
			w.stored[i].hidden = w.stored[i].hidden && w.stored[i].seq <= w.place
		}
		if !lit {
			return false
		}
		w.connects()
	}
	w.pump()
	w.meets(event)
	return true
}

func (w *mailWorld) beats() {
	w.hears(w.heartbeat())
}

func (w *mailWorld) hears(h boxBeat) {
	before := w.box.nothingMissing
	store := w.box.store
	w.storeIsOut = w.storeIsOut || w.box.online && !h.unknown && h.at.After(w.box.beatAt) && h.store == w.store && h.store != store
	w.box.beats(h, w.now)
	if store != w.box.store {
		w.endsAWait(h.at)
		w.refusal = slices.DeleteFunc(w.refusal, func(r airCall) bool { return r.store != w.box.store })
	}
	if w.box.online && !h.unknown && h.store != w.box.store {
		w.hearsOfOther()
	}
	w.answeredBeat = &h
	if !w.box.nothingMissing.Equal(before) {
		if !h.confirms || h.gaps || h.unknown || w.box.nothingMissing != h.at {
			w.fails("an ineligible heartbeat advances the loss evidence")
		}
		for _, c := range w.stored {
			id := w.id(c.seq)
			_, isOpen := w.open[id]
			if c.isLitLive && !w.holds(c.seq) || w.isUnheard(c.seq) {
				continue
			}
			if c.seq <= h.newest && !c.hidden && !w.wasReadElsewhere(w.id(c.seq)) && !w.isEnded(c.seq) && !isOpen && w.box.refusals[id] == nil {
				w.fails("a heartbeat confirms that nothing is missing, and the host does not have %d", c.seq)
			}
		}
	}
}

func (w *mailWorld) takesPage(p native.SessionMailPage) {
	asked, b := *w.mail, w.box
	w.mail, w.answeredRead, w.pagedAt = nil, asked.number, w.now
	delete(w.sentAway, belowReach)
	if asked.store != "" {
		w.isAnswered("read"+asked.store, asked.store != p.MailboxID)
	}
	if asked.store != "" && asked.store != p.MailboxID {
		b.paged(asked.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
			Code: native.SessionCallRefusalOtherMailbox, MailboxID: p.MailboxID,
		}}, w.now)
		if b.store != p.MailboxID {
			w.hearsOfOther()
		}
		return
	}
	through, isNamed := p.Through[me]
	more := p.More || isNamed && through.Seq < asked.reach && p.RetryAfterMs == 0 && !p.GapsFull
	dropped := w.shut || asked.sign != w.sign || asked.isStale || asked.known != b.store && p.MailboxID != b.store
	if _, wait := w.namesWait(); p.RetryAfterMs != 0 && (!dropped || p.GapsFull || b.store == "" || b.store == p.MailboxID) {
		w.quiet, w.pageWaitStore = w.now.Add(wait), p.MailboxID
	}
	if p.GapsFull {
		w.pageWaitStore = ""
	}
	reading := func() string {
		return fmt.Sprint(b.reading, b.number, b.more, b.pastGaps)
	}
	answered, stands, saved, places := b.answered(), b.stands, slices.Clone(b.saved), slices.Clone(b.places)
	before, items := reading(), len(b.items)
	number, store := b.number.Seq, b.store
	inRow := map[string]bool{}
	for _, i := range b.items {
		inRow[i.key] = true
	}
	counts, err := b.paged(asked.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now)
	if err != nil {
		w.fails("the page is not read: %v", err)
	} else if counts == (dropped || p.GapsFull) {
		w.fails("the page counts %t, want %t", counts, !counts)
	}
	for _, c := range p.Copies {
		isNew := counts && !inRow[c.MessageID] && !w.ended[c.MessageID] && (asked.after == nil || c.Seq > *asked.after)
		if isNew && !w.isHeld(c.MessageID) && b.refusals[c.MessageID] == nil {
			w.fails("%s comes with the page as %d, and the row has lost it before the host gets it", c.MessageID, c.Seq)
		}
	}
	if asked.after != nil && b.store == store && b.number.Seq < number {
		w.fails("a page after copy %d takes the number from %d back to %d", *asked.after, number, b.number.Seq)
	}
	for _, i := range b.items[min(items, len(b.items)):] {
		if i.gap != nil && (i.slept != ((w.mark || p.GapsFull && !w.isSignedIn) && isOwnLoss(*i.gap)) || b.knows(i.gap.GapID)) {
			w.fails("the host is told of %s, and that the follows slept %t", i.key, i.slept)
		}
		if w.unread[i.key] && !i.slept {
			w.fails("%s was there when the list was lost, and is told without the word", i.key)
		}
	}
	if p.GapsFull && !dropped {
		w.fullGaps = maps.Clone(w.fullGaps)
		if w.fullGaps == nil {
			w.fullGaps = map[native.SessionGapID]bool{}
		}
		for _, id := range idsOf(p.Gaps...) {
			w.fullGaps[id] = true
		}
		w.owesStart = w.owesStart || asked.after == nil
		for _, g := range p.Gaps {
			delete(w.needPage, gapKey(g.GapID))
		}
	}
	if dropped || p.GapsFull {
		w.changesStore()
		if dropped && len(b.items) != items || reading() != before {
			w.fails("a page that counts for nothing makes of %s this: %s", before, reading())
		}
		if slices.ContainsFunc(b.places, func(at spot) bool { return !slices.Contains(places, at) }) {
			w.fails("a page that counts for nothing makes of the places %v these: %v", places, b.places)
		}
		mayLower := !p.GapsFull && asked.after == nil && p.MailboxID == b.store
		if b.answered() > answered || b.stands.Seq > stands.Seq || !mayLower && b.stands != stands {
			w.fails("a page that counts for nothing makes of the answered places %d and %d these: %d and %d", answered, stands.Seq, b.answered(), b.stands.Seq)
		}
		comesBack := func(id native.SessionGapID) bool {
			return w.saved[gapKey(id.GapID)] && slices.ContainsFunc(p.Gaps, func(g native.SessionMailPageGap) bool { return g.GapID == id.GapID })
		}
		if len(b.saved) < len(saved) || slices.ContainsFunc(b.saved, func(id native.SessionGapID) bool { return !slices.Contains(saved, id) && !comesBack(id) }) {
			w.fails("a page that counts for nothing makes of the gaps %v these: %v", saved, b.saved)
		}
		w.shows(p, asked.after)
		for _, c := range p.Copies {
			if p.MailboxID == b.store {
				w.hearsOf(c.MessageID, c.Seq)
				w.droppedAs[c.MessageID] = max(w.droppedAs[c.MessageID], c.Seq)
			} else {
				w.hearsElsewhere(p.MailboxID, c.MessageID, c.Seq)
			}
		}
		if dropped && len(p.Gaps) > 0 {
			w.meets("a page is dropped with its gap")
		}
		return
	}
	w.changesStore()
	bringsNothing := more && !p.More && asked.after != nil && through.Seq <= *asked.after
	if w.wordOfOther != nil && *w.wordOfOther < asked.number && !bringsNothing {
		w.wordOfOther = nil
	}
	w.wasHeld = inRow
	for _, c := range p.Copies {
		w.isShownAs(c.Seq, c.MessageID, asked.number)
	}
	w.wasHeld = nil
	if _, named := p.Through[me]; !named {
		w.forgets()
		return
	}
	w.shows(p, asked.after)
	from := uint64(0)
	if asked.after != nil {
		from = *asked.after
	} else {
		w.past, w.began, w.owesStart = 0, asked.number, false
	}
	w.past, w.isReading = max(w.past, p.Through[me].Seq), true
	for seq, read := range w.told {
		if from >= seq || seq > p.Through[me].Seq || read >= asked.number {
			continue
		}
		if inRow[w.knownAs(seq)] {
			w.told[seq] = 0
			continue
		}
		delete(w.words, seq)
		delete(w.told, seq)
	}
	isPassed := func(seq, read uint64) bool { return from < seq && seq <= p.Through[me].Seq && read < asked.number }
	maps.DeleteFunc(w.nameless, isPassed)
	for seq, c := range w.crossed {
		if isPassed(seq, c.read) && inRow[c.id] {
			w.crossed[seq] = crossing{id: c.id}
		} else if isPassed(seq, c.read) {
			delete(w.crossed, seq)
		}
	}
	if at := p.Through[me]; at.Seq != 0 {
		if _, isTold := w.told[at.Seq]; !isTold && from < at.Seq && w.isUnheard(at.Seq) && at.LogSeq == w.spotAt(at.Seq).LogSeq {
			w.isKnownAs(at.Seq, w.id(at.Seq))
		}
		w.pageEnds[at.Seq] = at
	}
	for _, c := range p.Copies {
		delete(w.words, c.Seq)
		w.isTold(c.MessageID, c.Seq, asked.number)
		w.hasShown(c.MessageID, c.Seq)
		if !inRow[c.MessageID] {
			delete(w.cameLive, c.MessageID)
			w.isRefusedWithoutAWord(c.MessageID)
		}
	}
	for _, i := range b.items[min(items, len(b.items)):] {
		if i.copy != nil {
			w.isGivenAgain(i)
		}
	}
	w.forgets()
	if asked.after == nil {
		clear(w.needPage)
		w.readBy, w.recovers, w.proven, w.dropped, w.first = time.Time{}, false, false, 0, 0
		if len(p.Copies) > 0 {
			w.first = p.Copies[0].Seq
		}
	}
	if bringsNothing {
		pause := doubled(b.limits.repeat, w.readsInARow-1, b.limits.repeatMost)
		w.sentAway[belowReach] = awayPause{atMost: asked.at.Add(b.limits.spread(pause))}
	}
	w.more, w.last = more, max(w.last, p.Through[me].Seq)
	w.proven = w.proven || len(p.Copies) > 0 || !more && p.RetryAfterMs == 0 || asked.after != nil && p.Through[me].Seq > *asked.after
	w.isOwedARead()
}

func (w *mailWorld) standing() *native.SessionCallAnswer[native.SessionPlaces] {
	at := w.spotAt(w.place)
	if w.place == 0 {
		at = spot{LogID: logOne}
	}
	return &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
		MailboxID: w.store, LogID: w.log, Places: map[string]native.SessionPlace{me: at},
	}}
}

func (w *mailWorld) takesReceipt() {
	if w.receipt.store != w.store {
		return
	}
	w.place = max(w.place, w.receipt.place)
	w.takesReceiptGaps()
}

func (w *mailWorld) counts(place uint64) {
	if w.low != 0 && w.low <= place {
		place = w.placeBelow(w.low)
	}
	w.stands = place
	w.forgets()
}

func (w *mailWorld) refusesTheFormer(seq uint64) bool {
	former := w.former[seq]
	return former != "" && w.place >= seq && w.box.refusals[former] != nil
}

func (w *mailWorld) holds(seq uint64) bool {
	_, isNameless := w.nameless[seq]
	return isNameless || w.isAwaited(seq)
}

func (w *mailWorld) isAwaited(seq uint64) bool {
	_, isTold := w.told[seq]
	c := w.crossed[seq]
	return c.id != "" && !w.isDone(c.id) || isTold && !w.isDone(w.knownAs(seq))
}

func (w *mailWorld) isFinished(id string) bool {
	return w.handled[id] && !w.refusing[id] || w.settled[id]
}

func (w *mailWorld) stood() uint64 { return min(w.stands, w.ownPlace()) }

func (w *mailWorld) ownPlace() uint64 {
	for _, c := range w.stored {
		if (!w.isReading || c.seq <= w.past) && w.holds(c.seq) {
			return w.placeBelow(c.seq)
		}
	}
	if !w.isReading {
		return w.placeBelow(w.newest() + 1)
	}
	return w.past
}

func (w *mailWorld) isPlace(seq uint64) bool {
	isShown, isHere := w.here[seq]
	_, isEnd := w.pageEnds[seq]
	return isEnd || isHere && isShown && !w.isAwaited(seq) && w.ended[w.knownAs(seq)] && w.isFinished(w.knownAs(seq))
}

func (w *mailWorld) placeBelow(seq uint64) uint64 {
	for at := seq; at > 1; at-- {
		if w.isPlace(at - 1) {
			return at - 1
		}
	}
	return 0
}

func (w *mailWorld) hasShown(id string, seq uint64) {
	w.shownAs[id] = max(w.shownAs[id], seq)
	delete(w.left, id)
	w.here[seq], w.counted[seq] = true, true
	delete(w.pageEnds, seq)
}

func (w *mailWorld) forgets() {
	if w.mail != nil || w.box.reading != readingStands {
		return
	}
	for id, seq := range w.heard {
		isElsewhere := false
		for _, other := range w.facts {
			isElsewhere = isElsewhere || other != w.storeFacts && other.heard[id] != 0
		}
		isHandled := w.ended[id] && w.handled[id] && !w.settled[id] && !w.refusing[id]
		if isElsewhere || seq > w.stood() || !isHandled && !w.isUnread(id) {
			continue
		}
		for at, isShown := range w.here {
			if w.knownAs(at) == id {
				end, named := spot{Seq: at, LogID: w.log, LogSeq: w.logSeqOf(at, id)}, w.pageEnds[at]
				if isHandled && isShown && (named.LogID != w.log || named.LogSeq < end.LogSeq) {
					w.pageEnds[at] = end
				}
				delete(w.here, at)
			}
		}
		maps.DeleteFunc(w.crossed, func(_ uint64, c crossing) bool { return c.id == id })
		if w.had[id] {
			w.hadMost = max(w.hadMost, w.shownAs[id], w.droppedAs[id])
		}
		for _, numbers := range []map[string]uint64{w.heard, w.shownAs, w.droppedAs} {
			delete(numbers, id)
		}
		delete(w.ended, id)
		maps.DeleteFunc(w.told, func(seq, _ uint64) bool { return w.knownAs(seq) == id })
	}
}

func (w *mailWorld) shows(p native.SessionMailPage, after *uint64) {
	if p.GapsFull || p.MailboxID != w.box.store {
		return
	}
	for _, c := range p.Copies {
		w.heard[c.MessageID] = max(w.heard[c.MessageID], c.Seq)
	}
	through, named := p.Through[me]
	if after != nil || !named {
		return
	}
	low := through.Seq + 1
	if len(p.Copies) > 0 {
		low = min(low, p.Copies[0].Seq)
	}
	if w.low == 0 || low < w.low {
		w.low = low
	}
	if low <= w.stands {
		w.stands = w.placeBelow(low)
	}
	if at := w.box.stands.Seq; at >= low {
		w.fails("a page from the start shows a place below %d, and %d stays as answered", low, at)
	}
}

func (w *mailWorld) endsAWait(asked time.Time) {
	if w.box.store != w.boxStore && w.pageWaitStore != "" && w.now.Before(w.quiet) && asked.Before(w.pagedAt) {
		w.fails("a word from before the page that named the wait ends it")
	}
}

func (w *mailWorld) takesReceiptGaps() {
	if w.receipt.handled != nil {
		w.toldHandled = w.receipt.handled
	}
	w.gaps = slices.DeleteFunc(w.gaps, func(g native.SessionMailPageGap) bool {
		return slices.Contains(w.receipt.gaps, native.SessionGapID{Session: g.Session, GapID: g.GapID})
	})
}

func (w *mailWorld) answersReceipt() {
	w.isAnswered("receipt"+w.receipt.store, w.receipt.store != w.store)
	if w.receipt.store != w.store {
		number, asked := w.receipt.number, w.receipt.at
		w.receipt = nil
		w.box.receipted(number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{
			Code: native.SessionCallRefusalOtherMailbox, MailboxID: w.store,
		}}, w.now)
		w.endsAWait(asked)
		w.isSentElsewhere()
		return
	}
	w.takesReceipt()
	if !w.receipt.isLeft && w.box.store != "" {
		w.counts(w.place)
		w.highestHeard = max(w.highestHeard, w.receipt.place)
	}
	w.receiptAfter = time.Time{}
	number := w.receipt.number
	w.receipt = nil
	w.box.receipted(number, w.standing(), w.now)
}

func (w *mailWorld) needsPage(key string) bool {
	return w.given[key] < w.conn || w.box.reading == readingAgain
}

func (w *mailWorld) lowestTold(id string) uint64 {
	lowest := w.numbers[id]
	for seq := range w.told {
		if w.knownAs(seq) == id {
			lowest = min(lowest, seq)
		}
	}
	return lowest
}

func (w *mailWorld) isOwedWithoutTheNotNow() bool {
	isOut := w.mail != nil && w.mail.after == nil && !w.mail.isStale
	return !isOut && (!w.isReading || w.owesStart || w.wordOfOther != nil || w.isOwedARead())
}

func (w *mailWorld) isPutOff(key string, needsPage bool) {
	if w.saved[key] {
		return
	}
	w.pausedFor[key], w.isAgain[key] = w.now.Add(putOffPause), true
	if w.left[key] {
		for seq, read := range w.told {
			if w.knownAs(seq) == key {
				w.words[seq] = read
			}
		}
		w.isOwedARead()
		return
	}
	if !needsPage {
		return
	}
	w.needPage[key] = true
	w.dropped, w.proven = max(w.dropped, w.lowestTold(key)), false
	if w.recovers && w.isReading {
		for seq, read := range w.told {
			if w.knownAs(seq) == key && w.mail != nil && read == w.mail.number {
				w.words[seq] = read
			}
		}
		return
	}
	if w.readBy.IsZero() && !w.isOwedWithoutTheNotNow() {
		w.readBy = w.now.Add(putOffPause)
	}
	if w.mail != nil {
		w.mail.isStale = true
	}
	w.keepsOnlyWhatIsOpen("after a copy from an earlier connection was put off")
}

func (w *mailWorld) host(event string) bool {
	var open []string
	for _, key := range w.order {
		if _, is := w.open[key]; is && !slices.Contains(open, key) {
			open = append(open, key)
		}
	}
	if len(open) == 0 || len(open) == 1 && event == "the host handles the newest" {
		return false
	}
	key, word := open[0], boxHandled
	switch event {
	case "the host handles the newest":
		key = open[len(open)-1]
	case "the host puts off the oldest":
		word = boxNotNow
	case "the host refuses the oldest":
		word = boxNever
	}
	w.speaks(key, word)
	w.pump()
	w.meets(event)
	return true
}

func (w *mailWorld) speaks(key string, word boxWord) {
	given := w.open[key]
	delete(w.open, key)
	if word == boxNever {
		w.hadMost = max(w.hadMost, w.shownAs[key], w.droppedAs[key])
		delete(w.had, key)
	}
	isGap := strings.HasPrefix(key, "gap ")
	putOff, needsPage := word == boxNotNow || word == boxNever && isGap, w.needsPage(key)
	w.ended[key] = word != boxNotNow && !isGap
	if word == boxNever && !isGap {
		w.refusing[key] = true
		w.letsGo(key)
	} else {
		delete(w.refusing, key)
	}
	switch {
	case word == boxHandled && isGap:
		w.saved[key] = true
	case word == boxHandled:
		w.handled[key] = true
	}
	w.box.said(key, given, word, native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: "never"}}, w.now)
	if putOff {
		w.isPutOff(key, needsPage)
	}
	w.isOwedARead()
}

func (w *mailWorld) namesWhatTheHostHas() {
	most := max(w.hadLeast, w.hadMost)
	for id := range w.had {
		if _, isOpen := w.open[id]; isOpen || w.ended[id] {
			w.hadLeast = max(w.hadLeast, w.shownAs[id])
		}
		most = max(most, w.shownAs[id], w.droppedAs[id])
	}
	if at := w.box.atHost(); at < w.hadLeast || at > most {
		w.fails("at_host names %d, and the mailbox has shown what the host has as %d, at most as %d", at, w.hadLeast, most)
	}
}

func (w *mailWorld) keepsARecordOfEach() {
	for _, i := range w.box.items {
		if k := w.box.known[i.key]; i.copy != nil && (k == nil || k.end != endNone) {
			w.fails("%s stands in the row, and its record is %+v", i.key, k)
		}
	}
	for id := range w.box.refusals {
		if k := w.box.known[id]; k == nil || k.end != endRefusing {
			w.fails("the refusal of %s has no answer, and its record is %+v", id, k)
		}
	}
}

func (w *mailWorld) heals() string {
	if w.dialling || !w.box.online {
		w.causes = append(w.causes, w.now)
		w.connects()
	}
	if w.shut {
		w.happens("the list gate opens")
	}
	w.happens("the answer gap is saved")
	begun, most := w.now, 2*time.Minute
	if w.long {
		most += 24 * time.Hour
	}
	for range 80 {
		for w.wrong == "" && (w.happens("the host call succeeds") || w.happens("the live copy arrives") || w.happens("the refusal is answered") || w.happens("the receipt is answered") ||
			w.happens("the page comes") || w.happens("the host handles the oldest") || w.happens("the closing word is saved")) {
			continue
		}
		if w.wrong != "" {
			return w.wrong
		}
		if w.now.Sub(begun) > most {
			break
		}
		currentRefusal := false
		for id := range w.box.refusals {
			currentRefusal = currentRefusal || w.box.refusalNumber(id, w.box.number.Seq) != 0
		}
		if w.place == w.newest() && w.box.number.Seq >= w.newest() && len(w.gaps) == 0 && len(w.box.items) == 0 && !currentRefusal && !w.mark && w.proven &&
			len(w.box.saved) == 0 && w.box.reading == readingStands && !w.box.isMore() && sameHandled(w.box.handled, w.toldHandled) {
			h := w.heartbeat()
			w.hears(h)
			if w.wrong == "" && !w.box.nothingMissing.Equal(h.at) {
				w.fails("the host has all, and a heartbeat that confirms the list does not say so")
			}
			return w.wrong
		}
		if !w.happens("time passes") {
			w.happens("a heartbeat")
			w.now = w.now.Add(time.Second)
		}
	}
	return fmt.Sprintf("the place stays at %d of %d with %d gaps, %d items and %d refusals", w.place, w.newest(), len(w.gaps), len(w.box.items), len(w.box.refusals))
}

func (w *mailWorld) key() string {
	later := func(t time.Time) time.Duration {
		if !t.After(w.now) {
			return 0
		}
		return t.Sub(w.now)
	}
	call := func(c boxCall) string {
		return fmt.Sprint(c.number != 0, c.tries, later(c.at), c.beat, later(c.until), c.stale)
	}
	b := w.box
	var s strings.Builder
	numbers := []uint64{b.read.number, b.receipt.number}
	for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
		numbers = append(numbers, b.refusals[id].number, b.refusals[id].left)
	}
	for _, number := range numbers {
		fmt.Fprint(&s, number > b.enteredWith, number > b.pagedWith)
	}
	fmt.Fprint(&s, b.reading, b.number.Seq, b.places, b.shown, b.hostHad, b.reach, b.readReach, b.readWanted, b.readForOther, b.more, later(b.until), b.otherStore, "|", later(b.restUntil), b.gapHeard, b.saved, "|")
	fmt.Fprint(&s, b.reads, w.shut, b.pastGaps, b.placeFell, b.sentMost, b.readStore == b.store, b.stands, w.mark, w.answerGap, w.answeredRead != 0, later(w.receiptAfter), w.placesSentTo, w.highestSent, w.highestHeard, w.pageWaitStore, "|")
	fmt.Fprint(&s, w.answeredBeat != nil, w.proven, w.word != 0, w.word == w.recovery, slices.Sorted(maps.Keys(w.unread)), slices.Sorted(maps.Keys(w.savedOnce)),
		w.storeIsOut, w.named, w.first, w.stands, w.isReading, w.dropped, w.low, w.left, w.long, w.past, "|")
	for _, seq := range slices.Sorted(maps.Keys(w.told)) {
		fmt.Fprint(&s, seq, w.told[seq] < b.read.number, w.told[seq] < w.began)
	}
	for _, store := range slices.Sorted(maps.Keys(w.facts)) {
		f := w.facts[store]
		fmt.Fprint(&s, store, f.here, f.heard, f.shownAs, f.droppedAs, f.believed)
		for _, seq := range slices.Sorted(maps.Keys(f.nameless)) {
			fmt.Fprint(&s, "nameless", seq, f.nameless[seq] < b.read.number)
		}
		for _, seq := range slices.Sorted(maps.Keys(f.crossed)) {
			fmt.Fprint(&s, "crossed", seq, f.crossed[seq].id, f.crossed[seq].read < b.read.number)
		}
		for _, seq := range slices.Sorted(maps.Keys(f.told)) {
			fmt.Fprint(&s, seq, f.told[seq] < b.read.number)
		}
	}
	for _, seq := range slices.Sorted(maps.Keys(w.words)) {
		fmt.Fprint(&s, seq, w.mail != nil && w.words[seq] < w.mail.number)
	}
	fmt.Fprint(&s, slices.Sorted(maps.Keys(b.pauses)))
	for _, pauses := range []map[string]time.Time{w.pausedFor, b.pauses} {
		for _, id := range slices.Sorted(maps.Keys(pauses)) {
			if left := later(pauses[id]); left > 0 {
				fmt.Fprint(&s, id, left)
			}
		}
		fmt.Fprint(&s, "|")
	}
	for _, to := range slices.Sorted(maps.Keys(w.sentAway)) {
		fmt.Fprint(&s, to, later(w.sentAway[to].at), w.sentAway[to].tries)
	}
	for _, store := range []string{storeOne, storeTwo} {
		for kind := range aRefusal + 1 {
			fmt.Fprint(&s, call(b.sentAway[callTo{kind, store}]))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(w.heard)) {
		fmt.Fprint(&s, id, w.heard[id], w.numbers[id], w.ended[id], w.given[id] < w.conn)
	}
	for _, id := range slices.Sorted(maps.Keys(b.known)) {
		k := b.known[id]
		fmt.Fprint(&s, ";", id, k.end, k.isHad, k.awaitsOwn)
		for _, c := range k.copies {
			fmt.Fprint(&s, c.store, c.Seq, c.isPassed, c.isShown, c.isDoubted, c.isOthers, c.heardWith < b.read.number, c.heardWith < b.began)
		}
	}
	fmt.Fprint(&s, w.isSignedIn, w.sign == w.openedWith, len(w.fullGaps))
	for _, i := range b.kept {
		fmt.Fprint(&s, ";kept", i.key, i.given != 0, i.copy.Seq)
	}
	for _, i := range b.items {
		fmt.Fprint(&s, ";", i.key, i.page, i.state, i.old, i.slept, i.store == b.store, i.link == b.links, w.isAgain[i.key], w.openIn[i.key] == b.store)
		if i.copy != nil {
			fmt.Fprint(&s, i.copy.Seq)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
		fmt.Fprint(&s, ";", id, b.refusals[id].store, call(b.refusals[id].boxCall))
	}
	fmt.Fprint(&s, w.pageEnds, w.counted, w.former, len(w.older), w.isFrozen == w.store)
	for _, what := range slices.Sorted(maps.Keys(w.went)) {
		if left := w.mayGo() - len(lastMinute(w.went[what], w.now)); left < 4 {
			fmt.Fprint(&s, what, left)
		}
	}
	fmt.Fprint(&s, w.hasSpoken, w.had, w.hadLeast, w.hadMost, w.settled, w.refusing, w.isNarrow, w.wordOfOther != nil, w.readsInARow, w.cameLive, w.owesFirst, w.recovers, w.owesStart)
	fmt.Fprint(&s, w.store, w.log, b.log, w.rights, w.dialling, len(w.handing), slices.Sorted(maps.Keys(w.needPage)))
	if i := b.handing; i != nil {
		fmt.Fprint(&s, i.key, b.handingIn == b.run)
	}
	fmt.Fprint(&s, "|", call(b.read), call(b.receipt), sameHandled(b.handled, b.toldHandled), "|", w.stored, w.place, w.gaps, w.losses, w.air, later(w.quiet), later(w.readBy), w.readBy.IsZero(), w.more, w.refusal, w.last, "|")
	fmt.Fprint(&s, slices.Sorted(maps.Keys(b.knownGaps)), b.sent.Gaps)
	for _, c := range []*airCall{w.mail, w.receipt, w.earlier, w.oldReceipt} {
		if c == nil {
			fmt.Fprint(&s, "nil;")
			continue
		}
		fmt.Fprint(&s, c.number == b.read.number, c.number == b.receipt.number, c.lost, later(c.at.Add(w.box.limits.repeat)), c.reach, c.place, c.gaps, c.store, c.conn == w.conn)
		fmt.Fprint(&s, c.sign == w.sign, c.known == b.store, c.handled)
		if c.after != nil {
			fmt.Fprint(&s, "after", *c.after)
		}
		if p := c.made; p != nil {
			fmt.Fprint(&s, "made", p.MailboxID == w.store && p.LogID == w.log, p.Through[me].Seq, p.More, len(p.Gaps))
			for _, copy := range p.Copies {
				fmt.Fprint(&s, copy.MessageID, copy.Seq)
			}
		}
	}
	if w.beat != nil {
		h := *w.beat
		fmt.Fprint(&s, h.at.After(b.beatAt), h.at.Before(b.enteredAt), h.at.Before(b.pagedAt))
		h.at = time.Time{}
		fmt.Fprint(&s, h)
	}
	if w.mail != nil && w.mail.after != nil {
		fmt.Fprint(&s, *w.mail.after)
	}
	if w.receipt != nil {
		fmt.Fprint(&s, "/", w.receipt.place, len(w.receipt.gaps))
	}
	fmt.Fprint(&s, slices.Sorted(maps.Keys(w.open)), slices.Sorted(maps.Keys(w.handled)), slices.Sorted(maps.Keys(w.refused)), slices.Sorted(maps.Keys(w.saved)), len(w.shown))
	return s.String()
}

func TestInbox_TheSearchWasWrittenForEachFieldOfTheLibrary(t *testing.T) {
	t.Parallel()
	for _, part := range []struct {
		of     any
		fields string
	}{
		{inbox{}, "mailbox others unpaged words isReplaced isGone ending limits slept answerGaps waitsUntil online reads listDue sign signRead first items run handing handingIn given restUntil pauses gapHeard saved knownGaps refusals sentAway calls read readAfter othersAfter readWords receiptWords readStore readReach readWanted readForOther receipt placeFell sent toldHandled receipts beatAt enteredAt enteredWith pagedAt pagedWith readsGone oldsPutOff links kept regiven lookup asks full wantsRoom readForRoom isSignedIn removals removing withheld settled finished sentFinished"},
		{boxItem{}, "key copy gap fault state old given link page slept recordOnly store givenAt event"},
		{boxCall{}, "number tries at beat until stale"},
		{boxRefusal{}, "boxCall store session left leftAs seq went reason"},
		{mailbox{}, "messages session otherStore reading number shown stands reach more isBelow until pastGaps sentMost came nothingMissing"},
		{messages{}, "store log known places began handled hostHad"},
		{message{}, "end isHad isHandedOver awaitsOwn copies"},
		{messageCopy{}, "spot store heardWith isPassed isShown isDoubted isOthers"},
	} {
		var has []string
		of := reflect.TypeOf(part.of)
		for i := range of.NumField() {
			has = append(has, of.Field(i).Name)
		}
		if got := strings.Join(has, " "); got != part.fields {
			t.Errorf("%s has the fields\n%s\nand key(), clone() and boxState() were written for\n%s", of.Name(), got, part.fields)
		}
	}
}

func (w *mailWorld) clone() *mailWorld {
	v := *w
	b := *w.box
	m := *b.mailbox
	b.mailbox, v.box = &m, &b
	r := *m.messages
	m.messages = &r
	r.places, r.known = slices.Clone(r.places), make(map[string]*message, len(r.known))
	for id, old := range w.box.known {
		k := *old
		k.copies = slices.Clone(k.copies)
		r.known[id] = &k
	}
	b.others, b.othersAfter = make(map[string]*mailbox, len(w.box.others)), maps.Clone(b.othersAfter)
	b.unpaged = maps.Clone(b.unpaged)
	for session, old := range w.box.others {
		box, copied := *old, *old.messages
		copied.places, copied.known = slices.Clone(copied.places), r.known
		box.messages = &copied
		b.others[session] = &box
	}
	b.items = make([]*boxItem, len(w.box.items))
	for at, old := range w.box.items {
		item := *old
		b.items[at] = &item
		if old == w.box.handing {
			b.handing = &item
		}
	}
	b.regiven, b.lookup = w.box.regiven.clone(), w.box.lookup.clone()
	b.full.gaps = slices.Clone(b.full.gaps)
	b.removals, b.removing, b.withheld = slices.Clone(b.removals), maps.Clone(b.removing), maps.Clone(b.withheld)
	b.kept = make([]*boxItem, len(w.box.kept))
	for at, old := range w.box.kept {
		item := *old
		b.kept[at] = &item
	}
	if b.handing == w.box.handing && b.handing != nil {
		item := *b.handing
		b.handing = &item
	}
	b.saved, b.sent.Gaps = slices.Clone(b.saved), slices.Clone(b.sent.Gaps)
	b.sent.Places = maps.Clone(b.sent.Places)
	b.knownGaps, b.sentAway = maps.Clone(b.knownGaps), maps.Clone(b.sentAway)
	b.refusals = make(map[string]*boxRefusal, len(w.box.refusals))
	for id, old := range w.box.refusals {
		r := *old
		b.refusals[id] = &r
	}
	v.stored, v.gaps, v.air, v.refusal = slices.Clone(v.stored), slices.Clone(v.gaps), slices.Clone(v.air), slices.Clone(v.refusal)
	v.order, v.handing = slices.Clone(v.order), slices.Clone(v.handing)
	v.open, v.handled, v.refused, v.saved = maps.Clone(v.open), maps.Clone(v.handled), maps.Clone(v.refused), maps.Clone(v.saved)
	v.pageEnds, v.counted = maps.Clone(v.pageEnds), maps.Clone(v.counted)
	v.former = maps.Clone(v.former)
	v.facts = make(map[string]*storeFacts, len(w.facts))
	for store, f := range w.facts {
		v.facts[store] = f.clone()
		if f == w.storeFacts {
			v.storeFacts = v.facts[store]
		}
	}
	if v.storeFacts == w.storeFacts {
		v.storeFacts = w.storeFacts.clone()
	}
	v.causes, v.went = slices.Clone(v.causes), maps.Clone(v.went)
	v.had, v.settled, v.refusing = maps.Clone(v.had), maps.Clone(v.settled), maps.Clone(v.refusing)
	v.sentAway, v.cameLive = maps.Clone(v.sentAway), maps.Clone(v.cameLive)
	v.isAgain, v.openIn = maps.Clone(v.isAgain), maps.Clone(v.openIn)
	v.given, v.needPage, v.shown = maps.Clone(v.given), maps.Clone(v.needPage), maps.Clone(v.shown)
	v.words = maps.Clone(v.words)
	v.left, v.pausedFor, b.pauses = maps.Clone(v.left), maps.Clone(v.pausedFor), maps.Clone(b.pauses)
	v.unread, v.savedOnce, v.ended, v.numbers = maps.Clone(v.unread), maps.Clone(v.savedOnce), maps.Clone(v.ended), maps.Clone(v.numbers)
	v.box.answerGaps = slices.Clone(w.box.answerGaps)
	for _, target := range []**airCall{&v.mail, &v.receipt, &v.earlier, &v.oldReceipt} {
		if *target != nil {
			c := **target
			*target = &c
		}
	}
	if v.beat != nil {
		h := *v.beat
		v.beat = &h
	}
	v.box.limits.judge = v.judges
	return &v
}

func replay(start, events []string) (w *mailWorld, happened bool) {
	w = newMailWorld()
	for _, event := range slices.Concat(start, events) {
		if happened = w.happens(event); !happened || w.wrong != "" {
			return w, happened
		}
	}
	return w, true
}

func mailStarts() map[string][]string {
	first, later := halvesOfMailStarts()
	maps.Copy(first, later)
	return first
}

func halvesOfMailStarts() (first, later map[string][]string) {
	stores := func(n int) []string { return slices.Repeat([]string{"a copy is stored", "the live copy is lost"}, n) }
	twoAreOpen := append([]string{"the page comes"}, slices.Repeat([]string{"a copy is stored", "the live copy arrives", "the host call succeeds"}, 2)...)
	refusalIsOpen := slices.Concat(twoAreOpen, []string{"the connection changes", "the page comes", "the host refuses the oldest", "the host puts off the oldest", "time passes"})
	hiddenBelow := []string{
		"a hidden copy is stored", "a copy is stored", "the live copy is lost", "the page comes", "the host call succeeds", "the host handles the oldest", "the receipt is answered",
	}
	unshown := []string{
		"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds",
		"a message gets a second number that no page shows", "a heartbeat", "the page comes", "the host handles the oldest",
	}
	return map[string][]string{
		"just connected":                nil,
		"idle":                          {"the page comes"},
		"a full row":                    twoAreOpen,
		"a page half given":             append(stores(4), "the page comes", "the host call succeeds"),
		"unread mail waits":             stores(3),
		"a gaps heartbeat read is open": {"the page comes", "a gap is told"},
		"a refusal is open while the mail is read again":            refusalIsOpen,
		"a refusal is open, and the service names waits of a month": append(slices.Clone(refusalIsOpen), "the service names long waits"),
		"all mail has been handled":                                 {"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "the host handles the oldest", "the receipt is answered"},
		"a list answer's gap waits":                                 {"the page comes", "a list answer brings a gap"},
		"a read is out behind a gate":                               {"the page comes", "a gap is told", "the list gate shuts"},
		"the host has the gap after a whole list": {
			"the page comes", "a gap is told", "the list gate shuts", "the page comes", "the list gate opens", "the page comes", "the host call succeeds",
		},
		"two gaps wait for the sign-in":                            {"the page comes", "a gap is told", "a gap is told", "the list gate shuts", "the page comes"},
		"the older copy is handled, and a list answer's gap waits": slices.Concat(twoAreOpen, []string{"the host handles the oldest", "a list answer brings a gap"}),
		"the older copy is handled, and the newer is put off":      slices.Concat(twoAreOpen, []string{"the host handles the oldest", "the host puts off the oldest"}),
		"a receipt's answer is late, and the records are restored": slices.Concat(twoAreOpen, []string{
			"the host handles the oldest", "the receipt's answer is lost", "the records are restored", "the list gate shuts", "the list gate opens",
		}),
	}, map[string][]string{
		"the row is full, and a live copy names another mailbox": slices.Concat(twoAreOpen, []string{
			"the mailbox store is restored without a heartbeat", "a copy is stored", "the live copy arrives",
		}),
		"a live copy names another mailbox while a page of the first is on its way": {
			"the page comes", "a gap is told", "the service makes the page", "the mailbox store is restored without a heartbeat", "a copy is stored", "the live copy arrives",
		},
		"a page is on its way, and its number goes to another message":               {"the page comes", "a copy is stored", "the live copy is lost", "the connection changes", "the service makes the page", "the mailbox is set back under the connection"},
		"a refusal is open, and its number goes to another message":                  {"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "the host refuses the oldest", "the mailbox is set back, and its oldest number goes to another message"},
		"the host has a message with two numbers, and the lower one goes to another": {"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "a message gets a second number", "the live copy arrives", "the mailbox is set back, and its oldest number goes to another message"},
		"the host has a message, and a lower number of it was only heard of":         {"a copy is stored", "another program confirms all", "a message gets a second number", "the live copy arrives", "the page comes", "the host call succeeds", "the connection changes"},
		"a finished message has a number that no page showed": append(slices.Clone(unshown),
			"a copy is stored", "a heartbeat", "the receipt is answered", "the live copy arrives", "the live copy arrives", "the host call succeeds",
			"the host handles the oldest", "the records are restored to place 1"),
		"the receipt for a page's end is out, and a second copy comes there": append(slices.Clone(unshown), "the live copy arrives"),
		"a message of the first mailbox comes live in the second": slices.Concat(twoAreOpen, []string{
			"the mailbox store is restored", "a message gets a second number", "the live copy arrives",
		}),
		"a hidden copy lies below the confirmed place": hiddenBelow,
		"a hidden copy lies below the confirmed place, and a receipt is out": append(slices.Clone(hiddenBelow),
			"a copy is stored", "the live copy arrives", "the host call succeeds", "the host handles the oldest"),
		"a hidden copy lies below the confirmed place, and a read from the start is out": append(slices.Clone(hiddenBelow), "the list gate shuts", "the list gate opens"),
		"a message that was set back can still come live under its number": {
			"the page comes", "a copy is stored", "the live copy is lost", "the mailbox is set back under the connection",
		},
		"the host has a message, and its number belonged to a handled one": {
			"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "the host handles the oldest",
			"the mailbox is set back under the connection", "the list gate shuts", "the list gate opens", "the page comes", "the host call succeeds",
		},
		"the host has a message whose number has gone to another one": {
			"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "the mailbox is set back under the connection",
			"the list gate shuts", "the list gate opens", "the page comes", "the host call succeeds",
		},
		"a second mailbox stands": {
			"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "the mailbox store is restored", "the page comes",
		},
		"a message has two numbers, and their page is dropped": {
			"the page comes", "a copy is stored", "the live copy is lost", "a message gets a second number", "the live copy is lost", "a heartbeat", "the list gate shuts", "the page comes", "the list gate opens",
		},
	}
}

func TestInbox_OrdersThatTheDeepSearchFound(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, start string
		events      []string
	}{
		{
			"a full record brings the gap that was put off", "the host has the gap after a whole list",
			[]string{"the connection changes", "the page comes", "the host puts off the oldest", "time passes", "a full-record page comes"},
		},
		{
			"a second copy is put off before the read of the first", "a full row",
			[]string{"the connection changes", "the host puts off the oldest", "the list gate shuts", "time passes", "the host puts off the oldest"},
		},
		{
			"a call fails before the read of a copy that was put off", "a page half given",
			[]string{"the connection changes", "the host puts off the oldest", "the list gate shuts", "time passes", "the host call fails"},
		},
	} {
		t.Run(run.name, func(t *testing.T) {
			w, happened := replay(mailStarts()[run.start], run.events)
			if !happened || w.wrong != "" {
				t.Fatalf("the order happens %t: %s", happened, w.wrong)
			}
			if stuck := w.heals(); stuck != "" {
				t.Errorf("all is healed, and then: %s", stuck)
			}
		})
	}
}

func (w *mailWorld) stops(isSlow, breaks bool, word boxWord) string {
	b := w.box
	w.wrong = ""
	for _, g := range w.handing {
		b.gave(g.key, g.given, false, w.now)
	}
	calls := map[string]uint64{}
	for _, i := range b.items {
		if i.state == open {
			calls[i.key] = i.given
		}
	}
	b.ending = true
	if breaks || !b.online {
		b.disconnect()
		b.connect(w.now)
		b.opens(w.sign, listNumber{w.log, 1})
		w.mail = nil
	}
	hasRoom, round, was := len(calls) < searchOpen, 0, ""
	for begun, answers, steps := w.now, !isSlow, 0; w.now.Sub(begun) < 3*time.Minute && steps < 1000; steps++ {
		due := b.next(w.now)
		if len(due.gives) > 0 {
			return fmt.Sprintf("the host is given %s after the stop", due.gives[0].key)
		}
		if r := due.mail; r != nil {
			if is := fmt.Sprint(b.store, b.number, b.stands, len(b.items), len(b.refusals), len(b.known), w.now); is == was {
				round++
			} else {
				round, was = 0, is
			}
			if round > 2 {
				return "the stop reads round, and nothing changes"
			}
			w.mail = &airCall{number: b.read.number, reach: r.Reach, store: r.MailboxID}
			if after, isNamed := r.After[me]; isNamed {
				w.mail.after = &after
			}
		}
		if r := due.receipt; r != nil && r.MailboxID == w.store {
			for _, c := range w.stored {
				if k := b.known[w.id(c.seq)]; w.isInReach(c) && c.seq <= r.Places[me].Seq && !c.elsewhere && !w.isEnded(c.seq) && k != nil && k.end < endRefused {
					w.fails("after the stop a receipt names %d, and the host has not finished %d", r.Places[me].Seq, c.seq)
				}
			}
		}
		if w.isAnsweredRightly() || len(due.refusals) > 0 || due.receipt != nil {
			continue
		}
		if steps == 0 || answers && len(calls) == 0 && !b.owes() && !b.awaitsPage() {
			if missing := w.isWronglyWhole(); missing != "" {
				return missing
			}
		}
		if !answers && (hasRoom || len(calls) == 0) {
			if left := w.isLeftUnrefused(); left != "" && w.now.Sub(begun) > time.Minute {
				return left + " beside the open calls"
			}
		}
		if !answers && w.now.Sub(begun) > time.Minute {
			answers = true
		}
		if answers && len(calls) > 0 {
			for key, given := range calls {
				b.said(key, given, word, native.SessionRefuseReason{}, w.now)
			}
			clear(calls)
			continue
		}
		if answers && !b.owes() && !b.awaitsPage() {
			return cmp.Or(w.wrong, w.isLeftUnrefused(), w.isLeftUnconfirmed())
		}
		at := b.wake(w.now)
		if at.IsZero() {
			at = w.now.Add(time.Second)
		}
		w.now = at
	}
	return "the stop waits, and each call has its answer"
}

func (w *mailWorld) isWronglyWhole() string {
	v := w.clone()
	h := v.heartbeat()
	v.box.beats(h, v.now)
	if !v.box.nothingMissing.Equal(h.at) {
		return ""
	}
	for _, c := range v.stored {
		id := v.id(c.seq)
		k := v.box.known[id]
		isGiven := k != nil && k.end != endNone || slices.ContainsFunc(v.box.items, func(i *boxItem) bool { return i.key == id && i.state == open })
		if !c.hidden && c.seq > v.place && !isGiven && !v.isEnded(c.seq) && !v.wasReadElsewhere(id) {
			return fmt.Sprintf("after the stop a heartbeat shows nothing missing, and the host does not have %d", c.seq)
		}
	}
	return ""
}

func (w *mailWorld) isAnsweredRightly() (isAnswered bool) {
	b := w.box
	elsewhere := &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: w.store}
	if number := b.read.number; number != 0 && w.mail != nil {
		a := &native.SessionCallAnswer[native.SessionMailPage]{Refusal: elsewhere}
		if w.mail.store == "" || w.mail.store == w.store {
			p := w.page()
			a = &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}
		}
		w.mail = nil
		_, _ = b.paged(number, a, w.now)
		return true
	}
	for id, r := range b.refusals {
		if r.number == 0 {
			continue
		}
		a := &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: elsewhere}
		if r.store == w.store {
			a = &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}
		}
		b.refusalAnswered(id, r.number, a, w.now)
		return true
	}
	if number := b.receipt.number; number != 0 {
		a := &native.SessionCallAnswer[native.SessionPlaces]{Refusal: elsewhere}
		if b.sent.MailboxID == w.store {
			w.place = max(w.place, b.sent.Places[me].Seq)
			a = w.standing()
		}
		b.receipted(number, a, w.now)
		return true
	}
	return false
}

func (w *mailWorld) isInReach(c storedCopy) bool { return !c.hidden && c.seq > w.place }

func (w *mailWorld) isKnownThere(seq uint64) bool {
	k := w.box.known[w.id(seq)]
	return k.lowest(func(at messageCopy) bool { return at.store == w.store && !at.isOthers }) == 0 || k.lowest(func(at messageCopy) bool { return at.store == w.store && at.Seq == seq && at.heardWith >= w.box.began }) != 0
}

func (w *mailWorld) isHeldBelow(seq uint64) bool {
	for id, k := range w.box.known {
		if at := k.numberIn(w.store); id != withoutID && k.end == endNone && at != 0 && at < seq {
			return true
		}
	}
	return false
}

func (w *mailWorld) isLeftUnrefused() string {
	for _, c := range w.stored {
		if w.isInReach(c) && w.box.refusals[w.id(c.seq)] != nil && w.isKnownThere(c.seq) {
			return fmt.Sprintf("the program has stopped, and number %d, which the host refuses, is not refused", c.seq)
		}
	}
	return ""
}

func (w *mailWorld) isLeftUnconfirmed() string {
	for _, c := range w.stored {
		if isConfirmed := c.seq <= w.box.stands.Seq; isConfirmed || !w.isInReach(c) {
			continue
		}
		k := w.box.known[w.id(c.seq)]
		if k == nil || k.end < endRefused {
			break
		}
		if !w.isKnownThere(c.seq) || w.isHeldBelow(c.seq) {
			break
		}
		return fmt.Sprintf("the program has stopped, and number %d, which the host has finished, is not confirmed", c.seq)
	}
	return ""
}

func TestInbox_EN4_AStopLeavesNothingBehindThatCouldGo(t *testing.T) {
	t.Parallel()
	twoAreOpen := append([]string{"the page comes"}, slices.Repeat([]string{"a copy is stored", "the live copy arrives", "the host call succeeds"}, 2)...)
	starts := mailStarts()
	maps.Copy(starts, map[string][]string{
		"the first is handled and the second refused": slices.Concat(twoAreOpen, []string{"the host handles the oldest", "the host refuses the oldest"}),
		"both are handled": slices.Concat(twoAreOpen, []string{"the host handles the oldest", "the host handles the oldest"}),
		"the second is handled beside the open first": slices.Concat(twoAreOpen, []string{"the host handles the newest"}),
		"an open message had a second number, which the mailbox has lost when it comes back": {
			"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "a message gets a second number", "the live copy arrives",
			"the mailbox store is restored", "the page comes", "the mailbox before comes back without its newest message", "the page comes",
		},
	})
	most := 2
	if *EverySearch {
		most = 3
	}
	search := NewSearch(t, "a stop after each order of up to %d events from each of %d starts, with one copy to a page", most, len(starts))
	t.Run("starts", func(t *testing.T) {
		for name, start := range starts {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ends := search.Part()
				level := [][]string{nil}
				for depth := range most + 1 {
					var next [][]string
					for _, events := range level {
						w, happened := replay(start, events)
						saysLess := slices.Contains(events, "the page ends early without a word")
						if !happened || w.wrong != "" || saysLess || w.isBeyondAStop() {
							continue
						}
						for _, isSlow := range []bool{false, true} {
							for _, breaks := range []bool{false, true} {
								for _, word := range []boxWord{boxHandled, boxNever} {
									if w.shut && !breaks {
										continue
									}
									v := w.clone()
									v.pageMost = 1
									search.Plays.Add(1)
									if left := v.stops(isSlow, breaks, word); left != "" {
										search.Stops(t, left, fmt.Sprintf("%s: %s, and the program stops, over a new connection %t, and the host refuses %t", name, strings.Join(events, "; "), breaks, word == boxNever))
									}
								}
							}
						}
						for _, event := range searchEvents {
							if depth < most {
								next = append(next, append(slices.Clone(events), event))
							}
						}
					}
					level = next
				}
				ends()
			})
		}
	})
}

func (w *mailWorld) isBeyondAStop() bool {
	outlastsTheEnd, isGivenToAnother := w.long, len(w.former) > 0
	return outlastsTheEnd || isGivenToAnother
}

func searchMailFrom(t *testing.T, starts map[string][]string) (met map[string]bool) {
	t.Helper()
	most := 3
	if *EverySearch {
		most = 5
	}
	search := NewSearch(t, "orders of up to %d events of session mail from each of %d starts", most, len(starts))
	var mu sync.Mutex
	met = map[string]bool{}
	t.Run("starts", func(t *testing.T) {
		for name, start := range starts {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				reached := searchMail(t, search, name, start, most)
				mu.Lock()
				defer mu.Unlock()
				maps.Copy(met, reached)
			})
		}
	})
	return met
}

func TestInbox_EveryOrderOfAFewEvents(t *testing.T) {
	t.Parallel()
	first, _ := halvesOfMailStarts()
	met := searchMailFrom(t, first)
	if t.Failed() {
		return
	}
	for _, what := range slices.Concat(searchEvents, []string{
		"a page holds only hidden copies", "a new connection with a full row", "a restore with open calls", "a refusal crosses a break",
		"a page is dropped with its gap", "the closing word goes out", "the closing word ends the mark", "a late closing word leaves the later mark",
	}) {
		if !met[what] {
			t.Errorf("no run of the search has met this: %s", what)
		}
	}
}

func TestInbox_EveryOrderOfAFewEventsFromTheLaterStarts(t *testing.T) {
	t.Parallel()
	_, later := halvesOfMailStarts()
	searchMailFrom(t, later)
}

func searchMail(t *testing.T, search *Search, name string, start []string, most int) (met map[string]bool) {
	ends := search.Part()
	first, happened := replay(start, nil)
	if !happened || first.wrong != "" {
		t.Fatalf("the start does not happen: %s", first.wrong)
	}
	seen, level, plays := map[[sha256.Size]byte]bool{sha256.Sum256([]byte(first.key())): true}, [][]string{nil}, 0
	for depth := range most {
		var next [][]string
		for _, path := range level {
			parent, _ := replay(start, path)
			parent.met = first.met
			spare := parent.clone()
			for _, event := range searchEvents {
				w := spare
				if !w.happens(event) {
					continue
				}
				spare = parent.clone()
				events := append(slices.Clone(path), event)
				plays++
				search.Plays.Add(1)
				if w.wrong != "" {
					search.Stops(t, w.wrong, name+": "+strings.Join(events, "; "))
					continue
				}
				key := sha256.Sum256([]byte(w.key()))
				if seen[key] {
					continue
				}
				seen[key] = true
				if depth+1 < most {
					next = append(next, events)
				}
				w.checks = false
				if stuck := w.heals(); stuck != "" {
					search.Stops(t, stuck, name+": "+strings.Join(events, "; ")+", and then all is healed")
				}
			}
		}
		level = next
	}
	t.Logf("%d orders, %d states", plays, len(seen))
	ends()
	return first.met
}

func TestInbox_LV5_ALiveCopyWaitsForThePage(t *testing.T) {
	t.Parallel()
	b := newInbox(me, searchLimits())
	b.connect(boxStart)
	b.opens(1, listNumber{logOne, 1})
	b.next(boxStart)
	page := native.SessionMailPage{
		MailboxID: storeOne, LogID: logOne, Through: map[string]native.SessionPlace{me: spotOf(1)}, Copies: []native.SessionMailCopy{copyOf(1)},
	}
	if _, err := b.paged(b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &page}, boxStart); err != nil {
		t.Fatal(err)
	}
	b.live(liveCopy{seenCopy: seenCopy{spotOf(2), nameOf(2)}, store: storeOne, before: 1, list: listNumber{logOne, 1}}, copyOf(2), boxStart)
	if len(b.items) != 1 || b.reach != 2 {
		t.Errorf("%d copies are in the row and %d is heard of, want the page's one, and 2 to read", len(b.items), b.reach)
	}
}

func TestInbox_GP_AGapThatIsWithTheHostIsNotReadAgain(t *testing.T) {
	t.Parallel()
	gap := native.SessionMailPageGap{GapID: callID(1), Kind: native.SessionMailGapKindLost, Session: me, MailboxID: storeOne, Since: 1}
	for _, known := range []bool{true, false} {
		b := newInbox(me, searchLimits())
		b.connect(boxStart)
		b.opens(1, listNumber{logOne, 1})
		b.next(boxStart)
		page := native.SessionMailPage{MailboxID: storeOne, LogID: logOne, Through: map[string]native.SessionPlace{me: {LogID: logOne}}}
		if known {
			page.Gaps = pageGaps(gap)
		}
		if _, err := b.paged(b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &page}, boxStart); err != nil {
			t.Fatal(err)
		}
		b.next(boxStart)
		b.beats(boxBeat{at: boxStart, store: storeOne, gaps: true, receipts: b.receipts}, boxStart)
		if read := b.next(boxStart).mail != nil; read == known {
			t.Errorf("a heartbeat names a gap that the host has: %t, and a read goes: %t", known, read)
		}
	}
}

func boxState(b *inbox) string {
	var s strings.Builder
	fmt.Fprint(&s, b.online, b.reads, b.listDue, b.sign, b.signRead, b.first, b.pastGaps, b.readStore, b.run, b.handingIn, b.restUntil, b.waitsUntil, b.pauses, b.gapHeard,
		b.saved, b.calls, b.read, b.readReach, b.readWanted, b.readForOther, b.receipt, b.sent, b.toldHandled,
		b.receipts, b.hostHad, b.beatAt, b.nothingMissing, b.sentAway, b.enteredWith, b.pagedWith, b.regiven.text(), b.words, b.readWords, b.receiptWords, len(b.others), len(b.othersAfter), b.unpaged, b.lookup, b.removing, b.withheld, b.full, b.wantsRoom, b.readForRoom, b.isSignedIn)
	for _, i := range b.kept {
		fmt.Fprint(&s, "kept", i.key, i.copy, i.given, i.link)
	}
	if b.readAfter != nil {
		fmt.Fprint(&s, *b.readAfter)
	}
	fmt.Fprint(&s, b.store, b.log, b.otherStore, b.reading, b.number, b.places, b.shown, b.handled, b.stands, b.reach, b.more, b.until)
	for _, id := range slices.Sorted(maps.Keys(b.known)) {
		fmt.Fprint(&s, id, *b.known[id])
	}
	fmt.Fprint(&s, slices.Sorted(maps.Keys(b.knownGaps)))
	for _, i := range b.items {
		fmt.Fprint(&s, i.key, i.copy, i.gap, i.fault, i.state, i.old, i.given, i.link, i.page, i.slept, i == b.handing)
	}
	for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
		fmt.Fprint(&s, id, *b.refusals[id])
	}
	return s.String()
}
