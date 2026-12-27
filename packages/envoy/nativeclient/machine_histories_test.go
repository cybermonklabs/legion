package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-pair-change, case 6: every history of the restores of ENVOY_NOTIFICATIONS that a context can
// meet, up to a bound, with the real Machine as the library. The histories are generated, since a
// list of them written by hand leaves out the one that loses a copy.
//
// The world is one context N and one sibling context of its session. Their mailboxes are one stored
// order of items: a stream_replaced gap marker of N's mailbox (G), N's registration marker at pair p
// (Mp), the sibling's copy of message k (Sk) and N's own copy of it (Ok). At each step one thing
// happens:
//   - ENVOY_NOTIFICATIONS is restored: a pair that was in force before is in force again, or the
//     registration is lost, and then lands again at a new pair, later than every other;
//   - fan-out, which may lag, takes a restore and stores G, resolves the pair in force, or stores its
//     marker, as it does at the end of the rebuild after each restore. It holds the session's copies
//     while N resolves to no pair, and a copy whose source stands before a new pair's place goes to
//     the sibling alone, before that pair's marker. The copies of a message that it resolved before
//     the restore may land late, after G;
//   - a message is published, and fan-out stores its copies;
//   - the session stops, or starts from its stored position;
//   - the library takes the next item of its view, or the answer of a tail check it waits for, which
//     names the pair in force at that moment. While the registration is lost it gets no answer and
//     takes nothing.
//
// Every k stored in either mailbox is owed to the host. A context at rest, whose fan-out has stored
// the marker of the pair in force and whose library has nothing left to take, has given the host each
// of them and is activated; and no context reads its view for ever while nothing else happens.

// historyBounds are how many of each thing a generated history holds at most.
type historyBounds struct {
	restores, messages, stops int8
}

// noPair is the pair of a lost registration, and of a context fan-out has not resolved.
const noPair = int8(-1)

// The kinds of a stored item, one byte of a history's mailboxes: the kind in its high half, and the
// pair or the message in its low one.
const (
	itemGap byte = (iota + 1) << 4
	itemMarker
	itemSibling
	itemOwn
	itemKind = 0xf0
)

// keptMessage is the message whose copies a restored start's mailboxes kept.
const keptMessage = 9

// historyFanout is fan-out's state: the restore it has taken, the pair it resolved N to, the last
// pair whose marker it stored, whether it owes the resolved pair's marker, and whether that pair has
// had none before, so that the session's copies go to the sibling alone until it is stored.
type historyFanout struct {
	taken          int8
	pair, applied  int8
	owes, newcomer bool
}

// historyLibrary is what tells two quiet states of the library apart: the stored position, whether a
// held marker waits for its tail check, whether a read is wanted, and the live frame it buffers.
type historyLibrary struct {
	pair                int8
	read, mailbox, live uint8
	activated           bool
	held, reading       bool
}

// cursor is what the library's next read starts from: read_seq, and for an activated context, which
// reads its own mailbox alone, mailbox_seq.
func (l historyLibrary) cursor() uint8 {
	if l.activated {
		return l.mailbox
	}
	return l.read
}

// history is one state of the world and the library.
type history struct {
	restores, published, landed int8
	inForce                     int8
	fanout                      historyFanout
	mailboxes                   string
	library                     historyLibrary
	up                          bool
	stops                       int8
	shown                       uint16
}

// historyEvent is what led from one state to the next: its words, and the item it is about, 0 for
// none, where a pair stands as its marker.
type historyEvent struct {
	words string
	item  byte
}

func (e historyEvent) String() string {
	if e.item == 0 {
		return e.words
	}
	return e.words + " " + itemName(e.item)
}

// historyRun is one search: its bounds, fan-out's rule, the stream its mailboxes are in, what a
// restore of ENVOY_MAILBOXES kept of them, and the frames and library steps it has made, which
// histories share.
type historyRun struct {
	t      *testing.T
	bounds historyBounds
	// everyRestore says fan-out stores the marker of the pair in force after each restore; otherwise
	// it stores it only where the pair is not the one whose marker it stored last.
	everyRestore bool
	stream       string
	through      *uint64

	ctx, mailbox, sibling string
	ids                   int
	stored                map[byte]map[string][]string
	bodies                map[byte][]byte
	steps                 map[libraryStep]*libraryResult
}

// libraryStep is what one step of the library depends on, and libraryResult what it does: the state
// it leaves the library in, the messages it gave the host, and what it was.
type libraryStep struct {
	library   historyLibrary
	mailboxes string
	inForce   int8
	up        bool
}

type libraryResult struct {
	library *librarySession
	state   historyLibrary
	shown   uint16
	event   historyEvent
}

// librarySession is a Machine with nothing in progress but the request it waits for, and the last
// position it stored. No search steps it: each step steps a clone.
type librarySession struct {
	m         *nativeclient.Machine
	record    native.NativePosition
	tail      string
	read      *listenerwire.CatchupCatchupRequest
	heartbeat nativeclient.TimerFired
	shown     uint16
}

func newHistoryRun(t *testing.T, bounds historyBounds, everyRestore bool, stream string, through *uint64) *historyRun {
	r := &historyRun{t: t, bounds: bounds, everyRestore: everyRestore, stream: stream, through: through, ctx: contextID(t, "scope-o"),
		stored: map[byte]map[string][]string{}, bodies: map[byte][]byte{}, steps: map[libraryStep]*libraryResult{}}
	r.mailbox, r.sibling = mailboxOf(t, r.ctx), mailboxOf(t, contextID(t, "scope-n"))
	r.stored[itemGap] = gapHeader(stream, native.GapKindStreamReplaced)
	for pair := range bounds.restores + 1 {
		r.stored[itemMarker|byte(pair)] = registrationMarkerHeader(stream, historyPair(pair).Seq)
	}
	for k := range int8(keptMessage + 1) {
		r.stored[itemSibling|byte(k)] = copyHeader(t, r.sibling, stream, uint64(k)+1)
		r.stored[itemOwn|byte(k)] = copyHeader(t, r.mailbox, stream, uint64(k)+1)
		r.bodies[itemSibling|byte(k)] = envelopeBody(t, uint64(k)+1)
		r.bodies[itemOwn|byte(k)] = r.bodies[itemSibling|byte(k)]
	}
	return r
}

// historyPair is the registration pair that a history names by its index.
func historyPair(pair int8) native.ContextRetirementPair {
	return native.ContextRetirementPair{Seq: registrationSeq + uint64(pair), Stream: registrationStream}
}

// world gives next each state that something other than the library leads to from s, and late each
// one that fan-out leads to by storing a message's copies late, after the G of the next restore.
func (r *historyRun) world(s history, next, late func(historyEvent, history)) {
	if s.restores < r.bounds.restores {
		n := s
		n.restores++
		n.inForce = noPair
		next(historyEvent{"a restore loses the registration", 0}, n)
		for pair := range s.landed {
			n.inForce = pair
			next(historyEvent{"a restore brings back the pair of", itemMarker | byte(pair)}, n)
		}
	}
	if s.inForce == noPair {
		n := s
		n.inForce = n.landed
		n.landed++
		next(historyEvent{"the registration lands at the pair of", itemMarker | byte(n.inForce)}, n)
	}
	f := s.fanout
	copies := f.pair != noPair && s.published < r.bounds.messages && (f.newcomer || !f.owes)
	publish := func(to func(historyEvent, history), n history, when string) {
		n.mailboxes += string(rune(itemSibling | byte(s.published)))
		how := " alone"
		if !f.owes {
			n.mailboxes += string(rune(itemOwn | byte(s.published)))
			how = " with N's own copy"
		}
		n.published++
		to(historyEvent{when + how, itemSibling | byte(s.published)}, n)
	}
	switch {
	case f.taken != s.restores:
		n := s
		n.fanout = historyFanout{taken: s.restores, pair: noPair, applied: f.applied}
		n.mailboxes += string(rune(itemGap))
		next(historyEvent{"fan-out takes the restore and stores", itemGap}, n)
		if copies {
			publish(late, n, "fan-out takes the restore, stores G and then, late and")
		}
	case f.pair == noPair && s.inForce != noPair:
		n := s
		n.fanout.pair = s.inForce
		n.fanout.owes = r.everyRestore || s.inForce != f.applied
		n.fanout.newcomer = s.inForce == s.landed-1 && !strings.ContainsRune(s.mailboxes, rune(itemMarker|byte(s.inForce)))
		next(historyEvent{"fan-out resolves the pair of", itemMarker | byte(s.inForce)}, n)
	}
	if f.pair != noPair && f.owes {
		n := s
		n.fanout = historyFanout{taken: f.taken, pair: f.pair, applied: f.pair}
		n.mailboxes += string(rune(itemMarker | byte(f.pair)))
		next(historyEvent{"fan-out stores", itemMarker | byte(f.pair)}, n)
	}
	if copies {
		publish(next, s, "fan-out stores")
	}
}

// ahead is the index, from 1, of the next item of mailboxes above cursor that a view holds: every
// item before the context's activation point, and those of its own mailbox after it. 0 is none.
func ahead(mailboxes string, cursor uint8, ownOnly bool) uint64 {
	for i := int(cursor); i < len(mailboxes); i++ {
		if !ownOnly || mailboxes[i]&itemKind != itemSibling {
			return uint64(i) + 1
		}
	}
	return 0
}

func historyTail(mailboxes string, ownOnly bool) uint64 {
	for i := len(mailboxes); i > 0; i-- {
		if !ownOnly || mailboxes[i-1]&itemKind != itemSibling {
			return uint64(i)
		}
	}
	return 0
}

// waits says the library has nothing to take in s.
func (s *history) waits() bool {
	return s.up && !s.library.held && ahead(s.mailboxes, s.library.cursor(), s.library.activated) == 0
}

// take is the library's next step from s, whose session is from, and nil where it has none: a stopped
// session's start with its tail answer, the answer of the tail check a held marker waits for, or
// the next item of its view.
func (r *historyRun) take(s *history, from *librarySession) (*libraryResult, error) {
	if s.inForce == noPair || s.waits() {
		return nil, nil
	}
	key := libraryStep{s.library, s.mailboxes, s.inForce, s.up}
	if done, ok := r.steps[key]; ok {
		return done, nil
	}
	l := &librarySession{record: from.record}
	var event historyEvent
	var err error
	if !s.up {
		event, err = historyEvent{"the session starts, answered the pair of", itemMarker | byte(s.inForce)}, r.start(l, s)
	} else {
		l.m, l.tail, l.read, l.heartbeat = nativeclient.CloneQuiet(from.m), from.tail, from.read, from.heartbeat
		if s.library.held {
			event = historyEvent{"the held marker's tail check is answered the pair of", itemMarker | byte(s.inForce)}
			id := l.tail
			l.tail = ""
			err = r.run(l, s, r.tailAnswer(id, s))
		} else {
			event, err = r.next(l, s)
		}
	}
	if err == nil && l.tail == "" && l.read != nil && ahead(s.mailboxes, uint8(cursorOf(*l.read)), l.read.MailboxSeq != nil) == 0 {
		err = r.answerRead(l, s, 0)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", event, err)
	}
	done := &libraryResult{library: l, state: l.state(r.ctx), shown: l.shown, event: event}
	r.steps[key] = done
	return done, nil
}

// state is what tells l from another quiet library: its stored position and what it waits for.
func (l *librarySession) state(ctx string) historyLibrary {
	p := l.record
	s := historyLibrary{pair: int8(p.RegistrationSeq - registrationSeq), read: uint8(p.ReadSeq), mailbox: uint8(p.MailboxSeq), activated: p.Activated, held: l.tail != "", reading: l.read != nil}
	if v, _ := l.m.View(ctx); len(v.Live) > 0 {
		s.live = uint8(v.Live[0])
	}
	return s
}

// start starts l from its record and answers its start's tail check.
func (r *historyRun) start(l *librarySession, s *history) error {
	record := l.record
	m, err := nativeclient.NewMachine(nativeclient.Config{
		Session:      session,
		Contexts:     []nativeclient.ContextConfig{{ID: r.ctx, Scope: "scope-o", Projects: []string{"INFRA"}, Topics: []string{originTopic}, Position: &record}},
		NewRequestID: func() string { r.ids++; return fmt.Sprintf("%032x", r.ids) },
		NewChangeID:  func() (string, error) { return drawnChange(1), nil },
	})
	if err != nil {
		return err
	}
	l.m = m
	if err := r.run(l, s, nativeclient.Subscribed{Now: t0, Context: r.ctx}); err != nil {
		return err
	}
	id := l.tail
	l.tail = ""
	return r.run(l, s, r.tailAnswer(id, s))
}

// next has l take the next item of its view in s: from the read it waits for, from its live frame, or
// from the read that its live frame or its heartbeat's tail check starts.
func (r *historyRun) next(l *librarySession, s *history) (historyEvent, error) {
	const attempts = 4
	for range attempts {
		cursor := l.state(r.ctx).cursor()
		if l.read != nil {
			i := ahead(s.mailboxes, uint8(cursorOf(*l.read)), l.read.MailboxSeq != nil)
			if i == 0 {
				return historyEvent{"a read", 0}, fmt.Errorf("the read %+v finds nothing, though the library's view holds an item past %d", *l.read, cursor)
			}
			return historyEvent{"a read takes", s.mailboxes[i-1]}, r.answerRead(l, s, i)
		}
		if i := ahead(s.mailboxes, cursor, true); i != 0 {
			taken := l.record.Activated
			item := s.mailboxes[i-1]
			last := uint64(0)
			for at := i - 1; at > 0 && last == 0; at-- {
				if s.mailboxes[at-1]&itemKind != itemSibling {
					last = at
				}
			}
			frame := republished(r.t, r.stored[item], r.mailbox, i, last, r.bodies[item])
			event := historyEvent{"a live frame gives", item}
			if err := r.run(l, s, nativeclient.LiveMessage{Now: t0, Context: r.ctx, Header: frame.header, Data: frame.data}); err != nil || taken {
				return event, err
			}
			continue
		}
		if err := r.run(l, s, l.heartbeat); err != nil {
			return historyEvent{"a heartbeat", 0}, err
		}
		id := l.tail
		l.tail = ""
		if err := r.run(l, s, r.tailAnswer(id, s)); err != nil {
			return historyEvent{"a heartbeat", 0}, err
		}
	}
	return historyEvent{"nothing", 0}, fmt.Errorf("the library took no item in %d turns, though its view holds one past %d", attempts, l.state(r.ctx).cursor())
}

// answerRead answers the read l waits for with the item at i, as a read that ends at its bound there,
// or, for i 0, as one that found nothing up to the tail.
func (r *historyRun) answerRead(l *librarySession, s *history, i uint64) error {
	req := l.read
	l.read = nil
	last := cursorOf(*req)
	if i != 0 {
		item := s.mailboxes[i-1]
		mailbox := r.mailbox
		if item&itemKind == itemSibling {
			mailbox = r.sibling
		}
		frame := serviceFrame(r.t, r.stored[item], mailbox, i, r.stream, req.RequestID, last, r.bodies[item])
		if err := r.run(l, s, nativeclient.LiveMessage{Now: t0, Context: r.ctx, Header: frame.header, Data: frame.data}); err != nil {
			return err
		}
		last = i
	}
	return r.run(l, s, nativeclient.CatchupAnswer{Now: t0, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: req.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: r.stream, TailSeq: max(cursorOf(*req), historyTail(s.mailboxes, req.MailboxSeq != nil)), TailAt: t0, LastFrameSeq: last, BoundEnded: i != 0},
	}})
}

// tailAnswer answers tail check id with the registration in force in s, whose first watermark every
// answer for it carries.
func (r *historyRun) tailAnswer(id string, s *history) nativeclient.TailAnswer {
	reg := tailRegistrationOf(historyPair(s.inForce), r.stream, t0)
	reg.AccountedAt = t0
	return nativeclient.TailAnswer{Now: t0, Context: r.ctx, RestoredThrough: r.through, Answer: listenerwire.CatchupTailAnswer{
		RequestID: id,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: r.stream, TailSeq: historyTail(s.mailboxes, s.library.activated && s.library.pair == s.inForce), TailAt: t0, Registration: reg},
	}}
}

// run steps l with in and carries out what follows until l waits: the host takes each copy and gap at
// once, and each position write lands at once.
func (r *historyRun) run(l *librarySession, s *history, in nativeclient.Input) error {
	effects := stepTold(l.m, in)
	for len(effects) > 0 {
		e := effects[0]
		effects = effects[1:]
		var answer nativeclient.Input
		switch e := e.(type) {
		case nativeclient.Deliver:
			if e.Copy.MailboxSeq == 0 || e.Copy.MailboxSeq > uint64(len(s.mailboxes)) {
				return fmt.Errorf("the host was given a copy at %d", e.Copy.MailboxSeq)
			}
			l.shown |= 1 << (s.mailboxes[e.Copy.MailboxSeq-1] &^ itemKind)
			answer = nativeclient.HostAnswer{Now: t0, Context: r.ctx, Ticket: e.Ticket, Outcome: nativeclient.HostApplied}
		case nativeclient.ReportGap:
			answer = nativeclient.HostAnswer{Now: t0, Context: r.ctx, Ticket: e.Ticket, Outcome: nativeclient.HostApplied}
		case nativeclient.WritePosition:
			l.record = e.Position
			answer = nativeclient.PositionWritten{Now: t0, Context: r.ctx, Write: e.Write}
		case nativeclient.SendTail:
			l.tail = e.Request.RequestID
		case nativeclient.SendCatchup:
			l.read = &e.Request
		case nativeclient.Arm:
			if e.Timer.Kind == nativeclient.TimerHeartbeat {
				l.heartbeat = nativeclient.TimerFired{Now: e.At, Timer: e.Timer}
			}
		case nativeclient.SendRegistration, nativeclient.Close:
			return fmt.Errorf("the library emitted %T", e)
		}
		if answer != nil {
			effects = append(effects, stepTold(l.m, answer)...)
		}
	}
	return nil
}

func itemName(item byte) string {
	what := int8(item &^ itemKind)
	switch item & itemKind {
	case itemGap:
		return "G"
	case itemMarker:
		return "M" + string(rune('A'+what))
	case itemSibling:
		return fmt.Sprintf("S%d", what)
	}
	return fmt.Sprintf("O%d", what)
}

// owed is the messages that mailboxes hold.
func owed(mailboxes string) uint16 {
	var all uint16
	for i := range len(mailboxes) {
		if kind := mailboxes[i] & itemKind; kind == itemSibling || kind == itemOwn {
			all |= 1 << (mailboxes[i] &^ itemKind)
		}
	}
	return all
}

// atRest is why s breaks a rule of a context at rest, and "" where it breaks none or s is not at rest.
func (s *history) atRest() string {
	f := s.fanout
	if !s.up || s.inForce == noPair || f.taken != s.restores || f.pair != s.inForce || f.owes || !s.waits() {
		return ""
	}
	if missing := owed(s.mailboxes) &^ s.shown; missing != 0 {
		return fmt.Sprintf("the host never got the messages %b", missing)
	}
	if !s.library.activated {
		return "the context is not activated"
	}
	return ""
}

// visit is how the search reached a state: from which, by what, and the state the library's own step
// leads to from there, -1 for none.
type visit struct {
	from, next int32
	event      historyEvent
}

// search walks every history within the run's bounds from first, whose library's record is record:
// first those with no late copy, then those with one. It returns how many states the first reach, how
// many all of them reach, and the first fault it found: a context at rest that lost a copy or is not
// activated, a library that stopped taking its view, or one that takes it for ever.
func (r *historyRun) search(first history, record native.NativePosition) (prompt, all int, err error) {
	seen := map[history]int32{}
	var states []history
	var sessions []*librarySession
	var visits []visit
	add := func(s history, l *librarySession, v visit) int32 {
		at, ok := seen[s]
		if !ok {
			at = int32(len(states))
			seen[s] = at
			v.next = -1
			states, sessions, visits = append(states, s), append(sessions, l), append(visits, v)
		}
		return at
	}
	fault := func(at int32, why string) error {
		var path []string
		for i := at; i > 0; i = visits[i].from {
			path = append(path, visits[i].event.String())
		}
		slices.Reverse(path)
		var items []string
		for i := range len(states[at].mailboxes) {
			items = append(items, itemName(states[at].mailboxes[i]))
		}
		return fmt.Errorf("%s in the mailboxes [%s], after:\n  %s", why, strings.Join(items, " "), strings.Join(path, "\n  "))
	}

	l := &librarySession{record: record}
	if err := r.start(l, &first); err != nil {
		return 0, 0, err
	}
	if ahead(first.mailboxes, 0, false) == 0 {
		if err := r.answerRead(l, &first, 0); err != nil {
			return 0, 0, err
		}
	}
	first.library = l.state(r.ctx)
	add(first, l, visit{from: -1})
	type lateCopy struct {
		state   history
		session *librarySession
		visit   visit
	}
	var held []lateCopy
	for at := int32(0); int(at) < len(states); at++ {
		s, l := states[at], sessions[at]
		if why := s.atRest(); why != "" {
			return prompt, len(states), fault(at, why)
		}
		step, err := r.take(&s, l)
		if err != nil {
			return prompt, len(states), fault(at, err.Error())
		}
		if step != nil {
			n := s
			n.up, n.library = true, step.state
			n.shown |= step.shown
			visits[at].next = add(n, step.library, visit{from: at, event: step.event})
		}
		r.world(s, func(e historyEvent, n history) { add(n, l, visit{from: at, event: e}) }, func(e historyEvent, n history) {
			if prompt == 0 {
				held = append(held, lateCopy{n, l, visit{from: at, event: e}})
				return
			}
			add(n, l, visit{from: at, event: e})
		})
		if s.up && s.stops < r.bounds.stops {
			n := s
			n.up = false
			n.stops++
			n.library.held, n.library.reading, n.library.live = false, false, 0
			add(n, l, visit{from: at, event: historyEvent{"the session stops", 0}})
		}
		if prompt == 0 && int(at) == len(states)-1 {
			prompt = len(states)
			for _, c := range held {
				add(c.state, c.session, c.visit)
			}
		}
	}
	// A chain of the library's own steps that meets a state of its own again never ends.
	const ends = -1
	chain := make([]int32, len(states))
	for i := range states {
		number := int32(i) + 1
		at := int32(i)
		for at != -1 && chain[at] == 0 {
			chain[at] = number
			at = visits[at].next
		}
		if at != -1 && chain[at] == number {
			return prompt, len(states), fault(at, "the library reads its view for ever")
		}
		for at := int32(i); at != -1 && chain[at] == number; at = visits[at].next {
			chain[at] = ends
		}
	}
	return prompt, len(states), nil
}

// A context that has read nothing yet meets every history of two restores, two messages and one stop,
// and of three restores, one message and one stop; and so does a context whose ENVOY_MAILBOXES was
// restored under a new identity before it was activated, where the restore kept the marker of its
// pair and one message's copies, each tail answer names restored_through 3, and fan-out owes the
// marker again. In each the host gets every copy, the context at rest is activated, and no read goes
// on for ever. A fan-out that stores the marker of the pair in force only where the pair changed
// breaks the same rules, so the search can fail. Catches: a library that passes a marker of its own
// pair while it is activated, and one that starts under another pair with its record's pair and
// read_seq, which a read of its own mailbox alone has moved past the sibling's copy: the first
// loses a copy at both bounds, and the second only at the larger bound; one that activates at a
// marker at or below the mailbox_seq its last start of the view kept, which reads its view for ever;
// and, after the restore of the mailboxes, one that takes restored_through alone as that bound.
func TestEveryHistoryOfRestoresGivesTheHostEachCopyAndActivatesTheContext(t *testing.T) {
	t.Parallel()
	through := uint64(3)
	begun := history{landed: 1, fanout: historyFanout{pair: 0, applied: noPair, owes: true}, up: true}
	unread := func(stream string) native.NativePosition {
		record := *positionAt(contextID(t, "scope-o"), 0, 0)
		record.MailboxStreamID, record.SourceStreamID, record.Outcome = stream, "", native.OutcomeRegistered
		return record
	}
	for _, tc := range []struct {
		name         string
		bounds       historyBounds
		everyRestore bool
		restored     bool
	}{
		{"2 restores, 2 messages, 1 stop", historyBounds{2, 2, 1}, true, false},
		{"3 restores, 1 message, 1 stop", historyBounds{3, 1, 1}, true, false},
		{"2 restores, 2 messages, 1 stop after a restore of the mailboxes", historyBounds{2, 2, 1}, true, true},
		{"a fan-out that stores a marker only for a changed pair", historyBounds{2, 2, 1}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, first := newHistoryRun(t, tc.bounds, tc.everyRestore, streamA, nil), begun
			if tc.restored {
				r = newHistoryRun(t, tc.bounds, tc.everyRestore, streamB, &through)
				first.mailboxes = string([]byte{itemMarker, itemSibling | keptMessage, itemOwn | keptMessage})
			}
			prompt, all, err := r.search(first, unread(r.stream))
			if !tc.everyRestore {
				if err == nil {
					t.Fatalf("none of the %d states failed, though fan-out stored no marker for a pair that came back unchanged", all)
				}
				return
			}
			if err != nil {
				t.Fatalf("after %d states: %v", all, err)
			}
			t.Logf("the histories with no late copy reach %d states of the world and the library, and those with one reach %d more", prompt, all-prompt)
		})
	}
}
