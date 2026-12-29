package nativeclient

import (
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

var everyMailOrder = flag.Bool("every-mail-order", false, "play every order of five events of session mail, and not only of three")

type storedCopy struct {
	seq    uint64
	hidden bool
	id     string
	late   bool
}

type airCall struct {
	number uint64
	at     time.Time
	lost   bool
	after  *uint64
	reach  uint64
	ofID   string
	place  uint64
	gaps   []native.SessionGapID
	store  string
	conn   int
}

type mailWorld struct {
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

	open    map[string]uint64
	order   []string
	handled map[string]bool
	refused map[string]bool
	saved   map[string]bool
	last    uint64
	shown   map[uint64]bool
	wrong   string

	given      map[string]int
	needPage   map[string]bool
	quiet      time.Time
	earlier    *airCall
	beat       *boxBeat
	readBy     time.Time
	more       bool
	handing    []boxGive
	store      string
	log        string
	rights     int
	dialling   bool
	oldReceipt *airCall
	answeredAt map[string]uint64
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
		judge:  func(native.SessionMailCopy) (*native.SessionRefuseReason, bool) { return nil, false },
	}
}

func newMailWorld() *mailWorld {
	w := &mailWorld{
		box: newInbox(me, searchLimits()), now: boxStart, open: map[string]uint64{},
		handled: map[string]bool{}, refused: map[string]bool{}, saved: map[string]bool{}, shown: map[uint64]bool{},
		given: map[string]int{}, needPage: map[string]bool{},
		store: storeOne, log: logOne,
		answeredAt: map[string]uint64{},
	}
	w.connects()
	return w
}

func (w *mailWorld) fails(format string, args ...any) {
	if w.wrong == "" {
		w.wrong = fmt.Sprintf(format, args...)
	}
}

func (w *mailWorld) heartbeat() boxBeat {
	return boxBeat{store: w.store, newest: w.newest(), gaps: len(w.gaps) > 0, receipts: w.box.receipts}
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

func (w *mailWorld) isEnded(seq uint64) bool { return w.handled[w.id(seq)] || w.refused[w.id(seq)] }

func (w *mailWorld) connects() {
	w.dialling = false
	w.conn++
	w.earlier, w.oldReceipt = w.mail, w.receipt
	w.air, w.mail, w.receipt, w.refusal, w.beat = nil, nil, nil, nil, nil
	w.readBy, w.more = time.Time{}, false
	w.box.connect(w.now)
	w.keepsOnlyWhatIsOpen("on a new connection")
	w.box.list(listNumber{w.log, 1})
	w.pump()
}

func (w *mailWorld) keepsOnlyWhatIsOpen(when string) {
	if at := slices.IndexFunc(w.box.items, func(i *boxItem) bool { return i.state != open }); at >= 0 {
		w.fails("%s waits in memory %s", w.box.items[at].key, when)
	}
}

func (w *mailWorld) sends(what string, was *airCall, c *airCall) *airCall {
	c.at = w.now
	if was != nil && w.now.Sub(was.at) < w.box.limits.repeat {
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
		if c.store == w.box.store && c.number != 0 && !open[id] {
			w.fails("the library waits for the answer to the refusal of %s, which went on an earlier connection", id)
		}
	}
	if w.box.read.number != 0 && w.mail == nil || w.box.receipt.number != 0 && w.receipt == nil {
		w.fails("the library waits for the answer to a call that went on an earlier connection")
	}
}

func (w *mailWorld) readsWhatIsLeft() {
	switch {
	case !w.box.online || w.mail != nil || w.now.Before(w.quiet) || !w.box.read.isDue(w.now) || w.box.handing != nil && w.box.handingIn == w.box.run:
	case !w.readBy.IsZero() && !w.now.Before(w.readBy):
		w.fails("no read goes %s after a copy from an earlier connection was put off", w.now.Sub(w.readBy)+putOffPause)
	case w.more && w.box.isFree(w.now):
		w.fails("the page said that there is more, and no read goes")
	}
}

func (w *mailWorld) pump() {
	defer w.waitsForNothingLost()
	defer w.readsWhatIsLeft()
	for range 20 {
		due := w.box.next(w.now)
		if due.unsafe {
			w.fails("the check before a receipt fails")
		}
		for _, g := range due.gives {
			if at := slices.IndexFunc(w.box.items, func(i *boxItem) bool { return i.key == g.key }); at >= 0 {
				i := w.box.items[at]
				if i.copy != nil && slices.ContainsFunc(w.stored, func(c storedCopy) bool { return c.seq == i.seq && c.hidden }) {
					w.fails("the host is given %s under rights that hide it", g.key)
				}
			}
			w.handing = append(w.handing, g)
		}
		if r := due.mail; r != nil {
			if w.box.reading != noReading && w.box.handing != nil && w.box.handingIn == w.box.run {
				w.fails("a read goes before the present page has entered the host calls")
			}
			if w.now.Before(w.quiet) {
				w.fails("a read goes %s before the service's wait is over", w.quiet.Sub(w.now))
			}
			w.earlier = w.mail
			w.mail = w.sends("read", w.mail, &airCall{number: w.box.read.number, reach: r.Reach, store: r.MailboxID, conn: w.conn})
			w.readBy, w.more = time.Time{}, false
			if after, named := r.After[me]; named {
				w.mail.after = &after
			}
		}
		if r := due.receipt; r != nil {
			w.oldReceipt = w.receipt
			w.receipt = w.sends("receipt", w.receipt, &airCall{number: w.box.receipt.number, place: r.Places[me].Seq, gaps: r.Gaps, store: r.MailboxID, conn: w.conn})
			w.checksReceipt(r)
		}
		for _, r := range due.refusals {
			var was *airCall
			id := w.id(r.Seq)
			if at := slices.IndexFunc(w.refusal, func(c airCall) bool { return c.ofID == id }); at >= 0 {
				was = &w.refusal[at]
			}
			c := w.sends("refusal", was, &airCall{number: w.box.refusals[id].number, ofID: id, store: r.MailboxID, conn: w.conn})
			w.refusal = slices.DeleteFunc(w.refusal, func(old airCall) bool { return old.ofID == c.ofID })
			w.refusal = append(w.refusal, *c)
		}
		if len(due.gives) == 0 && due.mail == nil && due.receipt == nil && len(due.refusals) == 0 {
			return
		}
	}
	w.fails("the library finds something due without end")
}

func (w *mailWorld) checksReceipt(r *native.SessionReceiptRequest) {
	at := r.Places[me]
	if at.Seq > w.newest() {
		w.fails("a receipt names %d, and the newest copy is %d", at.Seq, w.newest())
	}
	for _, c := range w.stored {
		if c.seq > w.place && c.seq <= at.Seq && !w.isEnded(c.seq) && !c.hidden {
			w.fails("a receipt names %d, and %d is neither handled nor refused", at.Seq, c.seq)
		}
	}
	for _, g := range r.Gaps {
		if !w.saved[gapKey(g.GapID)] {
			w.fails("a receipt names a gap that the host has not saved")
		}
	}
	if h := r.Handled; h != nil && !w.handled[h.MessageID] {
		w.fails("a receipt names %s as handled by the host", h.MessageID)
	}
}

func (w *mailWorld) gives(g boxGive) {
	if _, open := w.open[g.key]; open {
		w.fails("the host is given %s a second time beside its open call", g.key)
	}
	if w.needPage[g.key] {
		w.fails("the host is given %s again from memory, which it put off after a new connection", g.key)
	}
	w.open[g.key], w.given[g.key] = g.given, w.conn
	w.order = append(w.order, g.key)
	if len(w.open) > searchOpen {
		w.fails("the host has %d open calls", len(w.open))
	}
	at := slices.IndexFunc(w.box.items, func(i *boxItem) bool { return i.key == g.key })
	i := w.box.items[at]
	if i.copy == nil {
		return
	}
	if (w.handled[g.key] || w.refused[g.key]) && w.answeredAt[g.key] < i.seq && !slices.ContainsFunc(w.stored, func(c storedCopy) bool { return c.id == g.key }) {
		w.fails("the host is given %s again, which has ended", g.key)
	}
	for _, c := range w.stored {
		seenID := slices.ContainsFunc(w.stored, func(other storedCopy) bool { return w.id(other.seq) == w.id(c.seq) && w.shown[other.seq] })
		if c.seq < i.seq && !c.hidden && !c.late && !seenID && !w.handled[w.id(c.seq)] && !w.refused[w.id(c.seq)] && w.id(c.seq) != i.key {
			w.fails("the host is given %d before %d", i.seq, c.seq)
		}
	}
	w.shown[i.seq] = true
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
		if len(p.Copies) == searchPage {
			p.More = true
			break
		}
		through = c.seq
		if !c.hidden {
			copy := copyOf(c.seq)
			copy.MessageID = w.id(c.seq)
			copy.LogID = w.log
			p.Copies = append(p.Copies, copy)
		}
	}
	p.Through = map[string]native.SessionPlace{me: spotOf(through)}
	if w.mail.after == nil {
		clear(w.needPage)
		w.readBy = time.Time{}
	}
	return p
}

var searchEvents = []string{
	"a copy is stored", "a hidden copy is stored", "the live copy arrives", "the live copy is lost", "the page comes",
	"the read is told to wait", "the read's answer is lost", "an earlier read is answered", "the page ends before a copy that cannot be judged", "the host handles the oldest", "the host handles the newest", "the host puts off the oldest",
	"the host refuses the oldest", "the receipt is answered", "the receipt's answer is lost", "the refusal is answered",
	"the connection changes", "time passes", "a gap is told", "a heartbeat", "a heartbeat goes out", "that heartbeat is answered", "the hidden copies come to light",
	"the host call succeeds", "the host call fails", "the rights grow", "the rights shrink", "the new connection stands",
	"the mailbox store is restored", "the log is restored", "a message gets a second number", "the host changes a topic",
	"the receipt is told to wait", "the refusal is told to wait", "the refusal's answer is lost", "an earlier receipt is answered",
}

func (w *mailWorld) happens(event string) (happened bool) {
	switch event {
	case "the host call succeeds", "the host call fails":
		if len(w.handing) == 0 {
			return false
		}
		g := w.handing[0]
		w.handing = w.handing[1:]
		if event == "the host call succeeds" {
			w.gives(g)
		}
		w.box.gave(g.key, g.given, event == "the host call fails", w.now)
	case "the rights grow", "the rights shrink":
		if w.dialling {
			return false
		}
		w.rights++
		w.dialling = true
		w.earlier = w.mail
		w.box.disconnect()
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
		w.connects()
	case "the mailbox store is restored":
		if w.store == storeTwo {
			return false
		}
		w.store = storeTwo
		w.place = 0
		w.air = nil
		w.losses++
		w.gaps = []native.SessionMailPageGap{{GapID: callID(w.losses), Kind: "lost", Session: me, MailboxID: w.store, Since: w.losses}}
		w.hears(w.heartbeat())
	case "the log is restored":
		if w.log == logTwo {
			return false
		}
		w.log = logTwo
		w.box.disconnect()
		w.dialling = true
		w.mail, w.receipt, w.refusal = nil, nil, nil
		w.air = nil
	case "a message gets a second number":
		if len(w.stored) == 0 {
			return false
		}
		n := w.newest() + 1
		id := w.id(w.stored[0].seq)
		w.stored = append(w.stored, storedCopy{seq: n, id: id})
		w.air = append(w.air, liveCopy{seenCopy: seenCopy{spotOf(n), id}, store: w.store, before: n - 1, list: listNumber{w.log, 1}})
	case "the host changes a topic":
		w.box.list(listNumber{w.log, 1})
	case "the receipt is told to wait":
		if w.receipt == nil {
			return false
		}
		w.box.receipted(w.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 7000}}, w.now)
		w.receipt = nil
	case "the refusal is told to wait":
		if len(w.refusal) == 0 {
			return false
		}
		r := w.refusal[0]
		w.refusal = w.refusal[1:]
		w.box.refusalAnswered(r.ofID, r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 7000}}, w.now)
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
		w.box.receipted(r.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{MailboxID: w.store, LogID: w.log, Places: map[string]spot{me: spotOf(r.place)}}}, w.now)
		if w.receipt != nil && w.receipt.number == r.number {
			w.receipt = nil
		}
	case "a copy is stored", "a hidden copy is stored":
		before := w.newest()
		w.stored = append(w.stored, storedCopy{seq: before + 1, hidden: event != "a copy is stored"})
		if event == "a copy is stored" {
			w.air = append(w.air, liveCopy{seenCopy: seenCopy{spotOf(before + 1), nameOf(before + 1)}, store: w.store, before: before, list: listNumber{w.log, 1}})
		}
	case "the live copy arrives", "the live copy is lost":
		if len(w.air) == 0 {
			return false
		}
		c := w.air[0]
		w.air = w.air[1:]
		if event == "the live copy arrives" {
			whole := copyOf(c.Seq)
			whole.MessageID = c.id
			w.box.live(c, whole, w.now)
			w.pump()
		}
	case "the page comes":
		if w.mail == nil || w.mail.lost {
			return false
		}
		p, number, stale := w.page(), w.mail.number, w.box.read.stale
		if err := w.box.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
			w.fails("the page is not read: %v", err)
		}
		w.mail = nil
		if !stale {
			w.more = p.More
			w.last = max(w.last, p.Through[me].Seq)
		}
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
		p, number := w.page(), w.earlier.number
		w.mail, w.earlier = latest, nil
		if err := w.box.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
			w.fails("the page of an earlier read is not read: %v", err)
		}
		if latest != nil && latest.number == number {
			w.mail = nil
		}
	case "the page ends before a copy that cannot be judged":
		if w.mail == nil || w.mail.lost {
			return false
		}
		p, number, stale := w.page(), w.mail.number, w.box.read.stale
		if p.More || len(p.Copies) == 0 {
			return false
		}
		last := p.Copies[len(p.Copies)-1]
		p.Copies = p.Copies[:len(p.Copies)-1]
		p.Through = map[string]native.SessionPlace{me: {LogID: logOne}}
		if last.Seq > 1 {
			p.Through[me] = spotOf(last.Seq - 1)
		}
		p.RetryAfterMs = 7000
		if err := w.box.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
			w.fails("the page is not read: %v", err)
		}
		if !stale {
			w.last = max(w.last, p.Through[me].Seq)
		}
		w.mail, w.quiet = nil, w.now.Add(7*time.Second)
	case "the read is told to wait":
		if w.mail == nil || w.mail.lost {
			return false
		}
		number := w.mail.number
		w.mail, w.quiet = nil, w.now.Add(7*time.Second)
		_ = w.box.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 7000}}, w.now)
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
		w.gaps = append(w.gaps, native.SessionMailPageGap{GapID: callID(w.losses), Kind: native.SessionMailGapKindLost, Session: me, MailboxID: w.store, Since: w.losses})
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
	case "the hidden copies come to light":
		lit := false
		for i := range w.stored {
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
	return true
}

func (w *mailWorld) beats() {
	w.hears(w.heartbeat())
}

func (w *mailWorld) hears(h boxBeat) {
	run := w.box.run
	w.box.beats(h, w.now)
	if run != w.box.run {
		w.mail, w.receipt, w.refusal = nil, nil, nil
	}
}

func (w *mailWorld) takesReceipt() {
	w.place = max(w.place, w.receipt.place)
	for _, c := range w.stored {
		if c.seq <= w.place && w.isEnded(c.seq) {
			w.answeredAt[w.id(c.seq)] = max(w.answeredAt[w.id(c.seq)], c.seq)
		}
	}
	w.gaps = slices.DeleteFunc(w.gaps, func(g native.SessionMailPageGap) bool {
		return slices.Contains(w.receipt.gaps, native.SessionGapID{Session: g.Session, GapID: g.GapID})
	})
}

func (w *mailWorld) answersReceipt() {
	w.takesReceipt()
	number := w.receipt.number
	w.receipt = nil
	stands := spotOf(w.place)
	if w.place == 0 {
		stands = spot{LogID: logOne}
	}
	w.box.receipted(number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
		MailboxID: w.store, LogID: w.log, Places: map[string]native.SessionPlace{me: stands},
	}}, w.now)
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
	given := w.open[key]
	delete(w.open, key)
	fromBefore := word == boxNotNow && w.given[key] < w.conn
	switch isGap := strings.HasPrefix(key, "gap "); {
	case word == boxHandled && isGap:
		w.saved[key] = true
	case word == boxHandled:
		w.handled[key] = true
	}
	w.box.said(key, given, word, native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: "never"}}, w.now)
	if fromBefore {
		w.needPage[key] = true
		if w.readBy.IsZero() {
			w.readBy = w.now.Add(putOffPause)
		}
		w.keepsOnlyWhatIsOpen("after a copy from an earlier connection was put off")
	}
	w.pump()
	return true
}

func (w *mailWorld) heals() string {
	if w.dialling || !w.box.online {
		w.connects()
	}
	begun := w.now
	for range 80 {
		for w.wrong == "" && (w.happens("the host call succeeds") || w.happens("the live copy arrives") || w.happens("the refusal is answered") || w.happens("the receipt is answered") ||
			w.happens("the page comes") || w.happens("the host handles the oldest")) {
			continue
		}
		if w.wrong != "" {
			return w.wrong
		}
		if w.now.Sub(begun) > 2*time.Minute {
			break
		}
		currentRefusal := false
		for _, r := range w.box.refusals {
			currentRefusal = currentRefusal || r.store == w.box.store
		}
		if w.place == w.newest() && len(w.gaps) == 0 && len(w.box.items) == 0 && !currentRefusal {
			return ""
		}
		if !w.happens("time passes") {
			w.happens("a heartbeat")
			w.now = w.now.Add(time.Second)
		}
	}
	return fmt.Sprintf("the place stays at %d of %d with %d gaps, %d items and %d refusals: %s", w.place, w.newest(), len(w.gaps), len(w.box.items), len(w.box.refusals), w.key())
}

func (w *mailWorld) key() string {
	later := func(t time.Time) time.Duration {
		if !t.After(w.now) {
			return 0
		}
		return t.Sub(w.now)
	}
	call := func(c boxCall) string {
		return fmt.Sprint(c.number != 0, c.tries, later(c.at), c.beat, c.named, c.stale)
	}
	b := w.box
	var s strings.Builder
	fmt.Fprint(&s, b.reading, b.number.Seq, b.copies, b.answered.Seq, b.reach, b.readReach, b.readWanted, b.more, later(b.until), b.otherStore, "|", later(b.restUntil), b.gapHeard, b.saved, "|")
	for _, id := range slices.Sorted(maps.Keys(b.done)) {
		fmt.Fprint(&s, id, b.done[id])
	}
	for _, i := range b.items {
		fmt.Fprint(&s, ";", i.key, i.seq, i.store, i.page, i.state, i.old)
	}
	for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
		fmt.Fprint(&s, ";", id, b.refusals[id].seq, b.refusals[id].store, call(b.refusals[id].boxCall))
	}
	fmt.Fprint(&s, w.store, w.log, w.rights, w.dialling, w.handing)
	if i := b.handing; i != nil {
		fmt.Fprint(&s, i.key, i.given, b.handingIn == b.run)
	}
	fmt.Fprint(&s, "|", call(b.read), call(b.receipt), sameHandled(b.mailbox.handled, b.toldHandled), "|", w.stored, w.place, w.gaps, w.losses, w.air, later(w.quiet), later(w.readBy), w.readBy.IsZero(), w.more, w.refusal, w.last, "|")
	fmt.Fprint(&s, b.confirmedGaps)
	for _, c := range []*airCall{w.mail, w.receipt, w.earlier, w.oldReceipt} {
		if c == nil {
			fmt.Fprint(&s, "nil;")
			continue
		}
		fmt.Fprint(&s, c.number == b.read.number, c.number == b.receipt.number, c.lost, later(c.at.Add(w.box.limits.repeat)), c.reach, c.place, c.gaps, c.store, c.conn == w.conn)
		if c.after != nil {
			fmt.Fprint(&s, "after", *c.after)
		}
	}
	if w.beat != nil {
		fmt.Fprint(&s, *w.beat)
	}
	if w.mail != nil && w.mail.after != nil {
		fmt.Fprint(&s, *w.mail.after)
	}
	if w.receipt != nil {
		fmt.Fprint(&s, "/", w.receipt.place, len(w.receipt.gaps))
	}
	fmt.Fprint(&s, slices.Sorted(maps.Keys(w.open)), slices.Sorted(maps.Keys(w.handled)), slices.Sorted(maps.Keys(w.refused)), slices.Sorted(maps.Keys(w.saved)), len(w.shown))
	for _, id := range slices.Sorted(maps.Keys(w.answeredAt)) {
		fmt.Fprint(&s, id, w.answeredAt[id])
	}
	return s.String()
}

func (w *mailWorld) clone() *mailWorld {
	v := *w
	b := *w.box
	m := *b.mailbox
	b.mailbox, v.box = &m, &b
	m.copies, m.done = slices.Clone(m.copies), maps.Clone(m.done)
	b.items = make([]*boxItem, len(w.box.items))
	for at, old := range w.box.items {
		item := *old
		b.items[at] = &item
		if old == w.box.handing {
			b.handing = &item
		}
	}
	if b.handing == w.box.handing && b.handing != nil {
		item := *b.handing
		b.handing = &item
	}
	b.saved, b.sentGaps = slices.Clone(b.saved), slices.Clone(b.sentGaps)
	b.confirmedGaps = slices.Clone(b.confirmedGaps)
	b.refusals = make(map[string]*boxRefusal, len(w.box.refusals))
	for id, old := range w.box.refusals {
		r := *old
		b.refusals[id] = &r
	}
	v.stored, v.gaps, v.air, v.refusal = slices.Clone(v.stored), slices.Clone(v.gaps), slices.Clone(v.air), slices.Clone(v.refusal)
	v.order, v.handing = slices.Clone(v.order), slices.Clone(v.handing)
	v.open, v.handled, v.refused, v.saved = maps.Clone(v.open), maps.Clone(v.handled), maps.Clone(v.refused), maps.Clone(v.saved)
	v.given, v.needPage, v.shown, v.answeredAt = maps.Clone(v.given), maps.Clone(v.needPage), maps.Clone(v.shown), maps.Clone(v.answeredAt)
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

func TestInbox_EveryOrderOfAFewEvents(t *testing.T) {
	t.Parallel()
	stores := func(n int) []string { return slices.Repeat([]string{"a copy is stored", "the live copy is lost"}, n) }
	starts := map[string][]string{
		"just connected":                nil,
		"idle":                          {"the page comes"},
		"a full row":                    append([]string{"the page comes"}, "a copy is stored", "the live copy arrives", "the host call succeeds", "a copy is stored", "the live copy arrives", "the host call succeeds"),
		"a page half given":             append(stores(4), "the page comes", "the host call succeeds"),
		"unread mail waits":             stores(3),
		"a gaps heartbeat read is open": {"the page comes", "a gap is told"},
		"a refusal is open while the mail is read again": {
			"the page comes", "a copy is stored", "the live copy arrives", "the host call succeeds", "a copy is stored", "the live copy arrives", "the host call succeeds", "the connection changes", "the page comes",
			"the host refuses the oldest", "the host puts off the oldest", "time passes",
		},
	}
	most := 3
	if *everyMailOrder {
		most = 5
	}
	for name, start := range starts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, happened := replay(start, nil)
			if !happened || first.wrong != "" {
				t.Fatalf("the start does not happen: %s", first.wrong)
			}
			type state struct {
				world *mailWorld
				path  []string
			}
			seen, level, plays := map[string]bool{first.key(): true}, []state{{world: first}}, 0
			for range most {
				var next []state
				for _, parent := range level {
					for _, event := range searchEvents {
						w := parent.world.clone()
						happened := w.happens(event)
						events := append(slices.Clone(parent.path), event)
						if !happened {
							continue
						}
						plays++
						if w.wrong != "" {
							t.Fatalf("%s: %s", strings.Join(events, "; "), w.wrong)
						}
						key := w.key()
						if seen[key] {
							continue
						}
						seen[key] = true
						next = append(next, state{world: w, path: events})
						if stuck := w.clone().heals(); stuck != "" {
							t.Fatalf("%s, and then all is healed: %s", strings.Join(events, "; "), stuck)
						}
					}
				}
				level = next
			}
			t.Logf("%d orders, %d states", plays, len(seen))
		})
	}
}

func TestInbox_LV5_ALiveCopyWaitsForThePage(t *testing.T) {
	t.Parallel()
	b := newInbox(me, searchLimits())
	b.connect(boxStart)
	b.list(listNumber{logOne, 1})
	b.next(boxStart)
	page := native.SessionMailPage{
		MailboxID: storeOne, LogID: logOne, Through: map[string]native.SessionPlace{me: spotOf(1)}, Copies: []native.SessionMailCopy{copyOf(1)},
	}
	if err := b.paged(b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &page}, boxStart); err != nil {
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
		b.list(listNumber{logOne, 1})
		b.next(boxStart)
		page := native.SessionMailPage{MailboxID: storeOne, LogID: logOne, Through: map[string]native.SessionPlace{me: {LogID: logOne}}}
		if known {
			page.Gaps = pageGaps(gap)
		}
		if err := b.paged(b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &page}, boxStart); err != nil {
			t.Fatal(err)
		}
		b.next(boxStart)
		b.beats(boxBeat{store: storeOne, gaps: true, receipts: b.receipts}, boxStart)
		if read := b.next(boxStart).mail != nil; read == known {
			t.Errorf("a heartbeat names a gap that the host has: %t, and a read goes: %t", known, read)
		}
	}
}
