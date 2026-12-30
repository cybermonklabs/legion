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
}

type airCall struct {
	number uint64
	at     time.Time
	lost   bool
	after  *uint64
	reach  uint64
	ofID   string
	place  uint64
	gaps   []native.SessionMailGap
}

type mailWorld struct {
	box *inbox
	now time.Time

	stored  []storedCopy
	place   uint64
	gaps    []native.SessionMailGap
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

	given    map[string]int
	needPage map[string]bool
	quiet    time.Time
	earlier  *airCall
	readBy   time.Time
	more     bool
}

const (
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
	}
	w.connects()
	return w
}

func (w *mailWorld) fails(format string, args ...any) {
	if w.wrong == "" {
		w.wrong = fmt.Sprintf(format, args...)
	}
}

func (w *mailWorld) newest() uint64 {
	if len(w.stored) == 0 {
		return 0
	}
	return w.stored[len(w.stored)-1].seq
}

func (w *mailWorld) isEnded(seq uint64) bool { return w.handled[nameOf(seq)] || w.refused[nameOf(seq)] }

func (w *mailWorld) connects() {
	w.conn++
	w.air, w.mail, w.receipt, w.refusal, w.earlier, w.quiet = nil, nil, nil, nil, nil, time.Time{}
	w.readBy, w.more = time.Time{}, false
	w.box.connect(w.now)
	w.keepsOnlyWhatIsOpen("on a new connection")
	w.box.list(listNumber{logOne, 1})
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
		if c.number != 0 && !open[id] {
			w.fails("the library waits for the answer to the refusal of %s, which went on an earlier connection", id)
		}
	}
	if w.box.read.number != 0 && w.mail == nil || w.box.receipt.number != 0 && w.receipt == nil {
		w.fails("the library waits for the answer to a call that went on an earlier connection")
	}
}

func (w *mailWorld) readsWhatIsLeft() {
	switch {
	case w.mail != nil || w.now.Before(w.quiet) || !w.box.read.isDue(w.now):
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
			w.gives(g)
		}
		if r := due.mail; r != nil {
			if w.now.Before(w.quiet) {
				w.fails("a read goes %s before the service's wait is over", w.quiet.Sub(w.now))
			}
			w.earlier = w.mail
			w.mail = w.sends("read", w.mail, &airCall{number: w.box.read.number, reach: r.Reach})
			w.readBy, w.more = time.Time{}, false
			if after, named := r.After[me]; named {
				w.mail.after = &after
			}
		}
		if r := due.receipt; r != nil {
			w.receipt = w.sends("receipt", w.receipt, &airCall{number: w.box.receipt.number, place: r.Places[me].Seq, gaps: r.Gaps})
			w.checksReceipt(r)
		}
		for _, r := range due.refusals {
			var was *airCall
			if at := slices.IndexFunc(w.refusal, func(c airCall) bool { return c.ofID == nameOf(r.Seq) }); at >= 0 {
				was = &w.refusal[at]
			}
			c := w.sends("refusal", was, &airCall{number: w.box.refusals[nameOf(r.Seq)].number, ofID: nameOf(r.Seq)})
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
		if !w.saved[gapKey(g)] {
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
	if w.isEnded(i.seq) {
		w.fails("the host is given %d again, which has ended", i.seq)
	}
	for _, c := range w.stored {
		if c.seq < i.seq && !c.hidden && !w.shown[c.seq] {
			w.fails("the host is given %d before %d", i.seq, c.seq)
		}
	}
	w.shown[i.seq] = true
}

func (w *mailWorld) page() native.SessionMailPage {
	from := w.place
	if w.mail.after != nil {
		from = *w.mail.after
	}
	p := native.SessionMailPage{MailboxID: storeOne, LogID: logOne, Gaps: slices.Clone(w.gaps)}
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
			p.Copies = append(p.Copies, copyOf(c.seq))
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
	"the connection changes", "time passes", "a gap is told", "a heartbeat", "the hidden copies come to light",
}

func (w *mailWorld) happens(event string) (happened bool) {
	switch event {
	case "a copy is stored", "a hidden copy is stored":
		before := w.newest()
		w.stored = append(w.stored, storedCopy{before + 1, event != "a copy is stored"})
		if event == "a copy is stored" {
			w.air = append(w.air, liveCopy{seenCopy: seenCopy{spotOf(before + 1), nameOf(before + 1)}, store: storeOne, before: before, list: listNumber{logOne, 1}})
		}
	case "the live copy arrives", "the live copy is lost":
		if len(w.air) == 0 {
			return false
		}
		c := w.air[0]
		w.air = w.air[1:]
		if event == "the live copy arrives" {
			w.box.live(c, copyOf(c.Seq), w.now)
			w.pump()
			if slices.ContainsFunc(w.box.items, func(i *boxItem) bool { return i.key == c.id && i.state == waiting && i.given == 0 && !w.box.rests() }) {
				w.fails("the live copy %d is kept, and the host cannot have it yet", c.Seq)
			}
		}
	case "the page comes":
		if w.mail == nil || w.mail.lost {
			return false
		}
		p, number := w.page(), w.mail.number
		if err := w.box.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
			w.fails("the page is not read: %v", err)
		}
		w.mail, w.more = nil, p.More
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
	case "the page ends before a copy that cannot be judged":
		if w.mail == nil || w.mail.lost {
			return false
		}
		p, number := w.page(), w.mail.number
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
		w.gaps = append(w.gaps, native.SessionMailGap{Kind: native.SessionMailGapKindLost, Session: me, MailboxID: storeOne, Since: w.losses})
		w.beats()
	case "a heartbeat":
		w.beats()
	case "the hidden copies come to light":
		lit := false
		for i := range w.stored {
			lit = lit || w.stored[i].hidden && w.stored[i].seq > w.place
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
	w.box.beats(boxBeat{store: storeOne, newest: w.newest(), gaps: len(w.gaps) > 0, asked: w.box.calls}, w.now)
}

func (w *mailWorld) takesReceipt() {
	w.place = max(w.place, w.receipt.place)
	w.gaps = slices.DeleteFunc(w.gaps, func(g native.SessionMailGap) bool { return slices.Contains(w.receipt.gaps, g) })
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
		MailboxID: storeOne, LogID: logOne, Places: map[string]native.SessionPlace{me: stands},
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
	begun := w.now
	for range 80 {
		for w.wrong == "" && (w.happens("the live copy arrives") || w.happens("the refusal is answered") || w.happens("the receipt is answered") ||
			w.happens("the page comes") || w.happens("the host handles the oldest")) {
			continue
		}
		if w.wrong != "" {
			return w.wrong
		}
		if w.now.Sub(begun) > 2*time.Minute {
			break
		}
		if w.place == w.newest() && len(w.gaps) == 0 && len(w.box.items) == 0 && len(w.box.refusals) == 0 {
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
	call := func(c boxCall) string { return fmt.Sprint(c.number != 0, c.tries, later(c.at), c.beat) }
	b := w.box
	var s strings.Builder
	fmt.Fprint(&s, b.reading, b.number.Seq, b.copies, b.answered.Seq, b.reach, b.more, later(b.until), b.otherStore, "|", b.restFrom, later(b.restUntil), b.gapHeard, len(b.saved), "|")
	for _, id := range slices.Sorted(maps.Keys(b.done)) {
		fmt.Fprint(&s, id, b.done[id])
	}
	for _, i := range b.items {
		fmt.Fprint(&s, ";", i.key, i.state, i.old)
	}
	for _, id := range slices.Sorted(maps.Keys(b.refusals)) {
		fmt.Fprint(&s, ";", id, call(b.refusals[id].boxCall))
	}
	fmt.Fprint(&s, "|", call(b.read), call(b.receipt), sameHandled(b.mailbox.handled, b.toldHandled), "|", w.stored, w.place, len(w.gaps), w.losses, len(w.air), w.mail != nil && w.mail.lost, w.mail != nil, w.receipt != nil && w.receipt.lost, w.receipt != nil, w.earlier != nil, len(w.needPage), later(w.quiet), later(w.readBy), w.readBy.IsZero(), w.more, len(w.refusal), "|")
	if w.mail != nil && w.mail.after != nil {
		fmt.Fprint(&s, *w.mail.after)
	}
	if w.receipt != nil {
		fmt.Fprint(&s, "/", w.receipt.place, len(w.receipt.gaps))
	}
	fmt.Fprint(&s, slices.Sorted(maps.Keys(w.open)), slices.Sorted(maps.Keys(w.handled)), slices.Sorted(maps.Keys(w.refused)), slices.Sorted(maps.Keys(w.saved)), len(w.shown))
	return s.String()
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
		"just connected":    nil,
		"idle":              {"the page comes"},
		"a full row":        append([]string{"the page comes"}, "a copy is stored", "the live copy arrives", "a copy is stored", "the live copy arrives"),
		"a page half given": append(stores(4), "the page comes"),
		"unread mail waits": stores(3),
		"a refusal is open while the mail is read again": {
			"the page comes", "a copy is stored", "the live copy arrives", "a copy is stored", "the live copy arrives", "the connection changes", "the page comes",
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
			if w, happened := replay(start, nil); !happened || w.wrong != "" {
				t.Fatalf("the start does not happen: %s", w.wrong)
			}
			seen, level, plays := map[string]bool{}, [][]string{nil}, 0
			for range most {
				var next [][]string
				for _, path := range level {
					for _, event := range searchEvents {
						events := append(slices.Clone(path), event)
						w, happened := replay(start, events)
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
						next = append(next, events)
						if stuck := w.heals(); stuck != "" {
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
	gap := native.SessionMailGap{Kind: native.SessionMailGapKindLost, Session: me, MailboxID: storeOne, Since: 1}
	for _, known := range []bool{true, false} {
		b := newInbox(me, searchLimits())
		b.connect(boxStart)
		b.list(listNumber{logOne, 1})
		b.next(boxStart)
		page := native.SessionMailPage{MailboxID: storeOne, LogID: logOne, Through: map[string]native.SessionPlace{me: {LogID: logOne}}}
		if known {
			page.Gaps = []native.SessionMailGap{gap}
		}
		if err := b.paged(b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &page}, boxStart); err != nil {
			t.Fatal(err)
		}
		b.next(boxStart)
		b.beats(boxBeat{store: storeOne, gaps: true, asked: b.calls}, boxStart)
		if read := b.next(boxStart).mail != nil; read == known {
			t.Errorf("a heartbeat names a gap that the host has: %t, and a read goes: %t", known, read)
		}
	}
}
