package session

import (
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const (
	ordersStream = "s"
	ordersMost   = 3
	ordersAge    = 72 * time.Hour
	ordersStates = 4_000_000

	ordersStatesEnv = "ENVOY_EXPIRY_ORDER_STATES"
)

var ordersNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

type orderDelivery struct{ message, number uint8 }

type orderPosition struct {
	stream, count, floor, floorNumber, near uint8
}

type orderState struct {
	old, near                uint8
	streamGone, consumerGone uint8

	live, creating     bool
	restarting         bool
	begins, scan, kept uint8
	count              uint8
	open               [ordersMost + 1]uint8
	again              uint8
	wire               [ordersMost + 1]orderDelivery

	taken, answered, seen, late uint8

	from, through uint8
	ahead         uint16
	last, waits   uint8

	walk            uint8
	walkReads, read bool

	judging  uint8
	position orderPosition
	first    uint8
	noted    int32
	written  bool
	slept    uint8
	stale    bool
	aged     bool

	same         bool
	earlier      uint8
	earlierAt    orderPosition
	earlierFirst uint8
	earlierNoted int32
	earlierSame  bool
	madeSince    bool

	record int32
	hour   bool

	heard        uint8
	untold, told uint8
	idle, doubt  bool

	restarts, stops, fails uint8
}

type orderRow struct {
	name                   string
	mail                   string
	old                    uint8
	limit                  uint8
	restarts, stops, fails uint8
	told                   bool
	beside                 bool
	noted                  bool
	twice                  bool
	opened                 bool
	sleeps, ahead          uint8
	// owes begins with a record that owes a message from before the first one, of the last one's access facts.
	owes bool
	// forbidden is mail that the session may not read any more: it hears of no such loss, and misses none.
	forbidden string
}

// orderNote is what the listener knew of the relay when it began to write a judgement. The session can answer a message,
// and the relay can end, between that and the write.
type orderNote struct {
	first, old, unanswered, seen uint8
	hour                         bool
	proof                        ExpiryProof
	record                       int32
}

type orderRule struct {
	noMargin      bool
	frontFirst    bool
	countCloses   bool
	oldMailOnly   bool
	openIgnored   bool
	failIgnored   bool
	floorSettles  bool
	toldDrops     bool
	answerMoves   bool
	firstReadTime bool
	absentRead    bool
	relayIgnored  bool
	noteOverrides bool
	noteReadsOn   bool
	lateWrite     bool
	unchecked     bool
	earlyIgnored  bool
	waitsIgnored  bool
	olderForgets  bool
	lateLook      bool
	unnoted       bool
}

type orderWalk struct {
	orderRow
	rule    orderRule
	records *orderRecords
}

// orderRecords holds each record that a walk has met once, so that a state names its record by a number.
type orderRecords struct {
	numbers     map[string]int32
	held        []*KnownExpiry
	noteNumbers map[orderNote]int32
	notes       []orderNote
}

func (r *orderRecords) numberOf(note orderNote) int32 {
	number, known := r.noteNumbers[note]
	if !known {
		number = int32(len(r.notes))
		r.noteNumbers[note], r.notes = number, append(r.notes, note)
	}
	return number
}

func (r *orderRecords) number(e *KnownExpiry) int32 {
	var key []byte
	text := func(values ...string) {
		for _, value := range values {
			key = append(append(key, value...), 0)
		}
	}
	number := func(values ...int64) {
		for _, value := range values {
			key = binary.AppendVarint(key, value)
		}
	}
	keys := func(values []ExpiryKey) {
		number(int64(len(values)))
		for _, value := range values {
			text(value.StreamID)
			number(int64(value.Sequence))
		}
	}
	messages := func(values []ExpiryCandidate) {
		number(int64(len(values)))
		for _, value := range values {
			text(value.StreamID)
			text(value.AccessFacts.Projects...)
			number(int64(value.Sequence), value.StoredAt, value.DueAt, int64(len(value.Behind)))
			for _, behind := range value.Behind {
				number(int64(behind.Sequence))
			}
			text(fmt.Sprint(value.Noted))
		}
	}
	messages(e.Owed)
	messages(e.Lost)
	number(int64(len(e.Open)), int64(len(e.Settled)), int64(len(e.Reports)), int64(e.Judged.Sequence))
	for _, set := range e.Open {
		text(set.AccessFacts.Projects...)
		number(int64(set.Sequence), set.StoredAt)
	}
	for _, settled := range e.Settled {
		number(int64(settled.FirstSequence), int64(settled.Sequence))
	}
	for _, report := range e.Reports {
		number(int64(report.Key.Sequence))
		keys(report.Losses)
	}
	text(fmt.Sprint(e.Told, e.Stopped))
	held, known := r.numbers[string(key)]
	if !known {
		held = int32(len(r.held))
		r.numbers[string(key)], r.held = held, append(r.held, e)
	}
	return held
}

type orderStep struct {
	name string
	next orderState
}

func orderBit(message uint8) uint8 { return 1 << message }

func (w orderWalk) count() uint8 { return uint8(len(w.mail)) }

func (w orderWalk) end() uint8 { return w.count() + 3 }

func (w orderWalk) ours(message uint8) bool { return w.mail[message-1] != 'o' }

func (w orderWalk) storedAt(message uint8) time.Time {
	return ordersNow.Add(time.Duration(message) * time.Minute)
}

func (w orderWalk) message(message uint8) ExpiryCandidate {
	return ExpiryCandidate{StreamID: ordersStream, Sequence: uint64(message), StoredAt: w.storedAt(message).UnixMilli(),
		AccessFacts: ExpiryAccessFacts{Projects: []string{w.mail[message-1 : message]}}}
}

// at is the clock of the consumer's server: the message at near has three seconds to live, and the next one 57 more.
func (w orderWalk) at(near uint8) time.Time {
	at := w.storedAt(near).Add(ordersAge - 3*time.Second)
	if w.rule.noMargin {
		at = at.Add(-ExpiryFrontMargin)
	}
	if w.rule.absentRead {
		at = at.Add(-time.Hour)
	}
	return at
}

func (w orderWalk) oldest(s orderState) time.Time { return w.storedAt(s.old).Add(time.Second) }

func (w orderWalk) recordOf(s orderState) *KnownExpiry { return w.records.held[s.record] }

func (w orderWalk) write(s *orderState, change func(e *KnownExpiry)) {
	e := *w.recordOf(*s)
	e.Owed, e.Lost, e.Open = slices.Clone(e.Owed), slices.Clone(e.Lost), slices.Clone(e.Open)
	e.Settled, e.Reports = slices.Clone(e.Settled), slices.Clone(e.Reports)
	change(&e)
	for i := range e.Lost {
		if e.Lost[i].DueAt > 0 {
			e.Lost[i].DueAt = ordersNow.Add(ExpiryLossPatience).UnixMilli()
		}
	}
	number := w.records.number(&e)
	s.written = s.written || s.judging == 5 && number != s.record
	s.record = number
}

func (w orderWalk) floorOf(s orderState) orderPosition {
	at := orderPosition{stream: s.kept, count: s.count, floor: s.kept, floorNumber: s.count, near: s.near}
	for message := w.count(); message > 0; message-- {
		if number := s.open[message]; number > 0 && number <= at.floorNumber {
			at.floor, at.floorNumber = message-1, number-1
		}
	}
	return at
}

func (w orderWalk) progress(s orderState) *ExpiryProgress {
	p := &ExpiryProgress{streamID: ordersStream, created: ordersNow, from: uint64(s.from), through: uint64(s.through), last: uint64(s.last), unanswered: map[uint64]waitingMessage{}}
	if s.last > 0 {
		p.lastAt = w.storedAt(s.last).UnixMilli()
	}
	for number := range uint64(16) {
		if s.ahead&(1<<number) != 0 {
			p.ahead = append(p.ahead, deliveryRun{first: number, last: number})
		}
	}
	for message := uint8(1); message <= w.count(); message++ {
		if s.waits&orderBit(message) != 0 {
			p.unanswered[uint64(message)] = waitingMessage{ExpiryCandidate: w.message(message)}
		}
	}
	return p
}

func (s *orderState) keep(p *ExpiryProgress) {
	s.from, s.through, s.last, s.ahead, s.waits = uint8(p.from), uint8(p.through), uint8(p.last), 0, 0
	for _, run := range p.ahead {
		for number := run.first; number <= run.last; number++ {
			s.ahead |= 1 << number
		}
	}
	for sequence := range p.unanswered {
		s.waits |= orderBit(uint8(sequence))
	}
}

func (w orderWalk) positionOf(at orderPosition) bus.SessionPosition {
	return bus.SessionPosition{StreamID: ordersStream, Created: ordersNow, Stream: uint64(at.stream), Consumer: uint64(at.count),
		Floor: uint64(at.floor), FloorConsumer: uint64(at.floorNumber), At: w.at(at.near)}
}

func (w orderWalk) read(note orderNote) ExpiryRead {
	read := ExpiryRead{StreamID: ordersStream, First: uint64(note.first), FirstAt: w.storedAt(note.first).UnixMilli(), NotedFrom: 1, MaxAge: ordersAge, Now: ordersNow, Proof: note.proof}
	if note.hour {
		read.Now = read.Now.Add(ExpiryLossPatience)
	}
	for message := uint8(1); message <= w.count(); message++ {
		if note.unanswered&orderBit(message) != 0 {
			read.Unanswered = append(read.Unanswered, w.message(message))
		}
	}
	read.Answered = func(message ExpiryCandidate) bool { return note.seen&orderBit(uint8(message.Sequence)) != 0 }
	return read
}

// judge writes a judgement by first and position. earlier says that the relay has started since the question for position.
func (w orderWalk) judge(s *orderState, first uint8, position *orderPosition, earlier bool) {
	w.writeNote(s, w.note(*s, first, position, earlier), position)
}

func (w orderWalk) note(s orderState, first uint8, position *orderPosition, earlier bool) orderNote {
	note := orderNote{first: first, old: s.old, seen: s.seen, hour: s.hour}
	var relay *ExpiryProgress
	if s.live {
		relay = w.progress(s)
		for _, message := range relay.Unanswered(w.oldest(s), 0) {
			note.unanswered |= orderBit(uint8(message.Sequence))
		}
	}
	if position == nil {
		if s.live {
			answer := relay.Looked(bus.SessionLook{Stream: uint64(s.scan), Consumer: uint64(s.count)})
			answer.First = uint64(first)
			note.proof = answer.Prove(relay, uint64(w.count()+2), w.oldest(s))
			note.proof.CaughtUp = false
		}
		return note
	}
	answer := ExpiryAnswer{Position: w.positionOf(*position), Relay: relay, First: uint64(first)}
	if w.rule.lateLook && s.live {
		answer.Position = answer.Position.After(bus.SessionLook{Stream: uint64(s.scan), Consumer: uint64(s.count)})
	}
	if earlier && !w.rule.relayIgnored {
		answer.Relay = &ExpiryProgress{}
	}
	if earlier && s.madeSince {
		answer.Position.Created = ordersNow.Add(-time.Hour)
	}
	note.proof = answer.Prove(relay, uint64(w.count()+2), w.oldest(s))
	if w.rule.countCloses {
		note.proof.CaughtUp = s.waits == 0
	}
	if w.rule.waitsIgnored && relay != nil {
		for sequence, message := range relay.unanswered {
			message.StoredAt = ordersNow.Add(time.Hour).UnixMilli()
			relay.unanswered[sequence] = message
		}
		note.proof.CaughtUp = answer.Prove(relay, uint64(w.count()+2), w.oldest(s)).CaughtUp
	}
	return note
}

func (w orderWalk) writeNote(s *orderState, note orderNote, position *orderPosition) {
	if s.walk > note.old && note.proof.Through < uint64(s.walk) && !s.stale && !w.rule.earlyIgnored {
		note.proof.CaughtUp = false
	}
	read := w.read(note)
	if s.live {
		relay := w.progress(*s)
		relay.Lose(uint64(note.first))
		s.keep(relay)
	}
	w.write(s, func(e *KnownExpiry) {
		if w.rule.floorSettles && position != nil {
			e.take(func(owed ExpiryCandidate) bool { return owed.Sequence <= uint64(position.floor) })
		}
		e.Reconcile(read)
		if w.rule.toldDrops && e.Told {
			e.Lost = slices.DeleteFunc(e.Lost, func(lost ExpiryCandidate) bool { return !e.reported(lost.Key()) })
		}
	})
	if note.hour {
		s.hour = false
	}
}

// answeredSince is each message that note names as unanswered, that the relay has seen answered since, and that the
// record owes.
func (w orderWalk) answeredSince(s orderState, note orderNote) (since uint8) {
	for message := uint8(1); message <= w.count(); message++ {
		if bit := orderBit(message); note.unanswered&s.seen&bit != 0 && w.recordOf(s).Owes(w.message(message).Key()) {
			since |= bit
		}
	}
	return since
}

func (w orderWalk) takeBack(s *orderState, note orderNote) {
	since := w.answeredSince(*s, note)
	w.write(s, func(e *KnownExpiry) {
		for message := uint8(1); message <= w.count(); message++ {
			if since&orderBit(message) != 0 {
				e.Withhold(w.message(message).Key(), ExpiryDelivery{})
			}
		}
	})
}

// register is the session's next registration: it confirms the notice it has heard, and is told what the record then
// holds. It answers what is wrong with the notice.
func (w orderWalk) register(s *orderState) (fault string) {
	if !s.creating {
		w.judge(s, s.streamGone+1, nil, false)
	}
	w.write(s, func(e *KnownExpiry) {
		if s.heard > 0 {
			e.Confirm(ExpiryReportKey(uint64(s.heard)))
			s.heard = 0
		}
		if s.creating {
			return
		}
		number := uint64(1)
		for slices.ContainsFunc(e.Reports, func(report ExpiryReport) bool { return report.Key == ExpiryReportKey(number) }) {
			number++
		}
		report, fresh := e.Report(func(facts ExpiryAccessFacts) bool { return !strings.Contains(w.forbidden, facts.Projects[0]) }, ExpiryReportKey(number), time.Time{})
		if !fresh {
			return
		}
		s.heard = uint8(number)
		named := false
		for _, lost := range report.Losses {
			if lost.StreamID != ordersStream {
				continue
			}
			message := orderBit(uint8(lost.Sequence))
			switch {
			case s.told&message != 0:
				fault = fmt.Sprintf("message %d is told a second time", lost.Sequence)
			case s.answered&message != 0 && s.late&message == 0 && s.restarts+s.stops+s.fails == 0:
				fault = fmt.Sprintf("the session answered message %d and is told that it expired unread", lost.Sequence)
			}
			s.told |= message
			named = true
		}
		if !named && max(s.streamGone, s.consumerGone) == 0 {
			fault = "the session is told of a possible loss, and nothing has left the stream"
		}
		s.doubt = s.untold == 0
		s.untold, s.idle = 0, true
	})
	return fault
}

func (w orderWalk) startAt(s *orderState, from uint8, position orderPosition) {
	at := w.positionOf(position)
	at.Start = uint64(from)
	if w.rule.openIgnored {
		at.FloorConsumer = at.Consumer
	}
	s.keep(StartExpiryProgress(at, time.Time{}, nil))
	s.judging, s.position, s.first, s.noted = 1, position, 0, 0
	if w.rule.frontFirst {
		s.judging, s.first = 2, s.streamGone+1
	}
}

func (s *orderState) send(message uint8) {
	s.count++
	at := slices.IndexFunc(s.wire[:], func(d orderDelivery) bool { return d.message == 0 })
	s.wire[at] = orderDelivery{message, s.count}
}

func (w orderWalk) unacknowledged(s orderState) (open uint8) {
	for _, number := range s.open {
		if number > 0 {
			open++
		}
	}
	return open
}

func (w orderWalk) answer(s *orderState, message uint8, fails bool) {
	bit := orderBit(message)
	s.taken &^= bit
	if message <= max(s.streamGone, s.consumerGone) && s.answered&bit == 0 {
		s.late |= bit
	}
	s.answered |= bit
	s.seen |= bit
	s.untold &^= bit
	p := w.progress(*s)
	p.Answer(uint64(message))
	s.keep(p)
	key := w.message(message).Key()
	held := w.recordOf(*s)
	if fails {
		s.fails++
		if held.Told && !w.rule.failIgnored {
			s.again |= bit
			return
		}
	} else {
		s.idle = false
		if held.AnswerCounts(key) {
			w.write(s, func(e *KnownExpiry) {
				e.Answer(key)
				if w.rule.answerMoves {
					for i := range e.Open {
						e.Open[i].Sequence = max(e.Open[i].Sequence, uint64(s.streamGone))
					}
				}
			})
		}
	}
	if held.Told {
		s.idle = false
	}
	s.open[message], s.again = 0, s.again&^bit
}

func (w orderWalk) steps(s orderState) (steps []orderStep) {
	step := func(name string, change func(next *orderState)) {
		next := s
		change(&next)
		steps = append(steps, orderStep{name, next})
	}
	n := w.count()
	if s.old < n {
		step(fmt.Sprintf("message %d is old now", s.old+1), func(next *orderState) { next.old++ })
	}
	if s.near < min(s.walk, s.old, n) {
		step(fmt.Sprintf("message %d has seconds to live", s.near+1), func(next *orderState) { next.near++ })
	}
	if s.streamGone < s.near {
		step(fmt.Sprintf("message %d leaves the stream", s.streamGone+1), w.leaveStream)
	}
	if s.consumerGone < s.near {
		step(fmt.Sprintf("the consumer's server removes message %d", s.consumerGone+1), w.leaveConsumer)
	}
	w.consumerSteps(s, step)
	w.listenerSteps(s, step)
	return steps
}

func (w orderWalk) leaveStream(s *orderState) {
	s.streamGone++
	if s.streamGone > s.consumerGone {
		w.lose(s, s.streamGone)
	}
}

func (w orderWalk) leaveConsumer(s *orderState) {
	s.consumerGone++
	if s.consumerGone > s.streamGone {
		w.lose(s, s.consumerGone)
	}
	s.open[s.consumerGone] = 0
	s.again &^= orderBit(s.consumerGone)
}

// lose begins a loss: the first server has removed the message, and the session has not answered it.
func (w orderWalk) lose(s *orderState, message uint8) {
	if bit := orderBit(message); w.ours(message) && !strings.Contains(w.forbidden, w.mail[message-1:message]) && s.answered&bit == 0 {
		s.untold |= bit
	}
}

func (w orderWalk) consumerSteps(s orderState, step func(string, func(*orderState))) {
	n := w.count()
	if !s.live || s.restarting {
		return
	}
	if s.scan < w.end() && w.unacknowledged(s) < w.limit {
		step("the consumer looks for the next message", func(next *orderState) {
			message := s.scan + 1
			for message <= n && (!w.ours(message) || message <= s.consumerGone) {
				message++
			}
			if message > n {
				next.scan = w.end()
				return
			}
			next.scan, next.kept = message, message
			next.send(message)
			next.open[message] = next.count
		})
	}
	if s.scan == w.end() && s.kept < s.scan {
		step("the consumer stores its position", func(next *orderState) { next.kept = next.scan })
	}
	for message := uint8(1); message <= n; message++ {
		bit := orderBit(message)
		if s.again&bit != 0 {
			step(fmt.Sprintf("message %d comes again", message), func(next *orderState) {
				next.again &^= bit
				next.send(message)
			})
		}
		if s.taken&bit != 0 {
			step(fmt.Sprintf("the session answers message %d", message), func(next *orderState) { w.answer(next, message, false) })
			if s.fails < w.fails && w.recordOf(s).AnswerCounts(w.message(message).Key()) {
				step(fmt.Sprintf("the session answers message %d and the write fails", message), func(next *orderState) { w.answer(next, message, true) })
			}
		}
	}
	if d := s.wire[0]; d.message > 0 {
		step(fmt.Sprintf("the relay takes message %d", d.message), func(next *orderState) { w.take(next) })
	}
}

func (w orderWalk) take(s *orderState) {
	d := s.wire[0]
	copy(s.wire[:], s.wire[1:])
	s.wire[len(s.wire)-1] = orderDelivery{}
	p := w.progress(*s)
	p.Take(w.message(d.message), uint64(d.number))
	if w.rule.oldMailOnly && d.message > s.old {
		p.Answer(uint64(d.message))
	}
	s.keep(p)
	s.taken |= orderBit(d.message)
}

// passable is the last message that the walk can pass. A walk whose clock runs ahead passes messages that are still young.
// Otherwise it passes a message an hour after the message counts as old, and a judgement says that a session has caught
// up only within that hour of its note. So it passes none that was young at such a note.
func (w orderWalk) passable(s orderState) uint8 {
	last := s.old + w.ahead
	if w.rule.lateWrite || w.ahead > 0 {
		return last
	}
	if (s.judging == 3 || s.judging == 5) && !s.stale {
		last = min(last, w.records.notes[s.noted].old)
	}
	if s.earlier == 3 {
		last = min(last, w.records.notes[s.earlierNoted].old)
	}
	return last
}

func (w orderWalk) listenerSteps(s orderState, step func(string, func(*orderState))) {
	n := w.count()
	switch {
	case s.walkReads:
		step(fmt.Sprintf("the walk writes what it read of message %d", s.walk+1), func(next *orderState) {
			next.walk++
			passed := w.message(next.walk)
			passed.Noted = true
			waits := slices.ContainsFunc(w.recordOf(s).Owed, func(owed ExpiryCandidate) bool { return owed.AccessFacts.Equal(passed.AccessFacts) })
			if !s.read && !(w.rule.unnoted && waits) {
				w.write(next, func(e *KnownExpiry) { e.Pass(passed) })
			}
			next.walkReads, next.read = false, false
		})
	case s.walk < min(w.passable(s), n):
		step(fmt.Sprintf("the walk reads the session's floor for message %d", s.walk+1), func(next *orderState) {
			if !w.ours(s.walk + 1) {
				next.walk++
				return
			}
			next.walkReads, next.read = true, w.floorOf(s).floor > s.walk
		})
	}
	if s.live && (!s.restarting || s.same) {
		reads := []string{"the listener reads the consumer's position", "the listener reads the stream's first sequence"}
		if w.rule.frontFirst {
			slices.Reverse(reads)
		}
		switch s.judging {
		case 0:
			if w.recordOf(s).Unsettled() {
				step(reads[0], func(next *orderState) { w.readOne(next, !w.rule.frontFirst) })
			}
		case 1:
			step(reads[1], func(next *orderState) { w.readOne(next, w.rule.frontFirst) })
		case 2:
			if !w.noted {
				step("the listener writes its judgement", func(next *orderState) { w.finish(next) })
				break
			}
			step("the listener notes what the relay knows", func(next *orderState) { w.noteOne(next) })
		case 3:
			if w.sleeps == 0 {
				step("the listener writes its judgement", func(next *orderState) { w.writeOne(next) })
				break
			}
			step("the listener reads the record and then compares the clocks", func(next *orderState) { w.checkOne(next) })
		case 5:
			step("the listener writes its judgement over the record that it read", func(next *orderState) { w.writeChecked(next) })
		case 4:
			step("the listener takes back what was answered since", func(next *orderState) { w.takeBackOne(next) })
		}
		if s.slept < w.sleeps && (s.judging == 3 || s.judging == 5) {
			step("the machine sleeps for hours", func(next *orderState) { next.slept, next.stale = s.slept+1, true })
		}
		if w.twice && s.judging > 0 && s.judging < 4 && s.earlier == 0 && !s.restarting && w.recordOf(s).Unsettled() {
			step("a second judgement begins beside the first", func(next *orderState) {
				next.setAside(false)
				next.earlierSame, next.noted, next.judging = true, 0, 1
				next.position, next.first = w.floorOf(s), 0
			})
		}
	}
	switch s.earlier {
	case 1:
		step("the earlier judgement reads the stream's first sequence", func(next *orderState) { next.earlier, next.earlierFirst = 2, s.streamGone+1 })
	case 2, 3:
		name := "the earlier judgement is written"
		if s.earlier == 2 && w.noted {
			name = "the earlier judgement notes what the relay knows"
		}
		step(name, func(next *orderState) { w.finishEarlier(next) })
	case 4:
		step("the earlier judgement takes back what was answered since", func(next *orderState) { w.finishEarlier(next) })
	}
	if e := w.recordOf(s); !s.hour && slices.ContainsFunc(e.Lost, func(lost ExpiryCandidate) bool { return lost.DueAt > 0 }) {
		step("an hour passes", func(next *orderState) { next.hour = true })
	}
	switch {
	case s.restarting:
		step("the consumer answers the restart", func(next *orderState) { w.restarted(next) })
	case s.live && s.restarts < w.restarts:
		putBack := func(next *orderState) {
			next.restarts++
			next.restarting = true
			for message := uint8(1); message <= n; message++ {
				if next.open[message] > 0 {
					next.again |= orderBit(message)
				}
			}
		}
		makeAgain := func(next *orderState) {
			next.restarts++
			floor := w.floorOf(s)
			w.make(next, floor.floor)
			w.startAt(next, s.begins, orderPosition{floor: floor.floor, near: floor.near})
		}
		if w.beside {
			step("the relay restarts in the same listener", func(next *orderState) {
				next.same, next.wire, next.taken = true, [ordersMost + 1]orderDelivery{}, 0
				putBack(next)
			})
			step("the relay restarts in the same listener and makes the consumer again", func(next *orderState) {
				next.setAside(true)
				next.forget()
				next.seen = s.seen
				makeAgain(next)
			})
			break
		}
		step("the listener restarts", func(next *orderState) {
			next.end()
			next.position.near = s.near
			putBack(next)
		})
		step("the listener restarts and makes the consumer again", func(next *orderState) {
			next.end()
			makeAgain(next)
		})
	}
	switch {
	case s.creating:
		step("the create ends", func(next *orderState) { w.created(next) })
		if s.fails < w.fails {
			step("the create fails", func(next *orderState) {
				next.fails++
				next.creating = false
			})
		}
	case !s.live:
		step("the session is back", func(next *orderState) { w.back(next) })
	case !s.restarting && s.stops < w.stops:
		step("the session stops", func(next *orderState) { w.stop(next, false) })
		if s.fails < w.fails {
			step("the session stops and the write fails", func(next *orderState) { w.stop(next, true) })
		}
	}
}

// forget is what a relay that ends takes with it: the deliveries on their way, the frames that its host has not
// answered, its memory and its judgement.
func (s *orderState) forget() {
	s.wire, s.taken, s.seen = [ordersMost + 1]orderDelivery{}, 0, 0
	s.from, s.through, s.last, s.ahead, s.waits = 0, 0, 0, 0, 0
	s.judging, s.position, s.first, s.noted = 0, orderPosition{}, 0, 0
	s.written, s.stale, s.aged = false, false, false
}

// end is what a listener that ends takes with it beyond that: an earlier judgement that has not ended.
func (s *orderState) end() {
	s.forget()
	s.earlier, s.earlierAt, s.earlierFirst, s.earlierNoted, s.earlierSame, s.madeSince = 0, orderPosition{}, 0, 0, false, false
}

// setAside lets the judgement go on while the relay starts again in the same listener or its session stops. A walk
// holds one such judgement, so a second one ends here.
func (s *orderState) setAside(made bool) {
	if s.earlier == 0 && s.judging > 0 {
		s.earlier, s.earlierAt, s.earlierFirst, s.earlierNoted = s.judging, s.position, s.first, s.noted
	}
	s.earlierSame = false
	s.madeSince = s.earlier > 0 && (s.madeSince || made)
}

// finishEarlier ends a judgement whose relay has ended. What it had noted before stays true. It can take back an answer
// only where the same listener still remembers the session's answers.
func (w orderWalk) finishEarlier(s *orderState) {
	switch s.earlier {
	case 2:
		position := s.earlierAt
		if w.noted {
			s.earlierNoted = w.records.numberOf(w.note(*s, s.earlierFirst, &position, !s.earlierSame))
			s.earlier, s.earlierAt, s.earlierFirst = 3, orderPosition{}, 0
			return
		}
		w.judge(s, s.earlierFirst, &position, !s.earlierSame)
	case 3:
		note := w.records.notes[s.earlierNoted]
		if w.rule.olderForgets {
			w.write(s, func(e *KnownExpiry) { e.Judged = ExpiryKey{} })
		}
		w.writeNote(s, note, nil)
		if w.answeredSince(*s, note) != 0 {
			s.earlier = 4
			return
		}
	case 4:
		w.takeBack(s, w.records.notes[s.earlierNoted])
	}
	s.earlier, s.earlierAt, s.earlierFirst, s.earlierNoted, s.earlierSame, s.madeSince = 0, orderPosition{}, 0, 0, false, false
}

func (w orderWalk) restarted(s *orderState) {
	position := w.floorOf(*s)
	if w.rule.firstReadTime {
		position.near = s.position.near
	}
	if s.same {
		s.setAside(false)
	}
	s.restarting, s.same = false, false
	w.startAt(s, s.begins, position)
}

func (w orderWalk) readOne(s *orderState, position bool) {
	s.judging++
	if position {
		s.position = w.floorOf(*s)
	} else {
		s.first = s.streamGone + 1
	}
}

func (w orderWalk) finish(s *orderState) {
	position := s.position
	w.judge(s, s.first, &position, false)
	s.judging, s.position, s.first, s.noted = 0, orderPosition{}, 0, 0
}

func (w orderWalk) noteOne(s *orderState) {
	position := s.position
	note := w.note(*s, s.first, &position, false)
	if w.rule.noteOverrides {
		note.record = s.record
	}
	s.noted = w.records.numberOf(note)
	s.judging, s.position, s.first = 3, orderPosition{}, 0
}

func (w orderWalk) writeOne(s *orderState) {
	note := w.records.notes[s.noted]
	if w.rule.noteOverrides {
		s.record = note.record
	}
	if w.rule.noteReadsOn {
		note.proof.Through, note.unanswered = max(note.proof.Through, uint64(s.kept)), 0
	}
	w.writeNote(s, note, nil)
	if w.answeredSince(*s, note) != 0 {
		s.judging = 4
		return
	}
	s.judging, s.noted = 0, 0
}

// checkOne reads the record and then the clocks, as each try of a write does: a note from before a sleep is written
// without what ages in it.
func (w orderWalk) checkOne(s *orderState) {
	s.judging, s.written, s.aged = 5, false, s.stale && !w.rule.unchecked
}

// writeChecked writes over the revision that was read before the check, or begins again where the record was written since,
// even where it holds the same again. After a sleep the listener's copy of the walk's place is as old as the note.
func (w orderWalk) writeChecked(s *orderState) {
	if s.written {
		s.judging, s.written, s.aged = 3, false, false
		return
	}
	if s.aged {
		note := w.records.notes[s.noted]
		note.proof.CaughtUp = false
		s.noted = w.records.numberOf(note)
	}
	s.aged = false
	w.writeOne(s)
	s.written = false
	s.stale = false
}

func (w orderWalk) takeBackOne(s *orderState) {
	w.takeBack(s, w.records.notes[s.noted])
	s.judging, s.noted = 0, 0
}

func (w orderWalk) make(s *orderState, floor uint8) {
	s.begins, s.scan, s.kept, s.count = floor+1, floor, floor, 0
	s.open, s.again, s.wire = [ordersMost + 1]uint8{}, 0, [ordersMost + 1]orderDelivery{}
}

func (w orderWalk) stop(s *orderState, fails bool) {
	position := w.floorOf(*s)
	s.stops++
	if fails {
		s.fails++
	} else {
		w.judge(s, s.streamGone+1, &position, false)
		w.write(s, func(e *KnownExpiry) {
			e.KeepSettled(ExpirySettled{StreamID: ordersStream, FirstSequence: uint64(max(s.streamGone, s.walk)) + 1, Sequence: uint64(position.floor)})
			e.Stop()
		})
	}
	w.make(s, position.floor)
	if w.beside {
		s.setAside(true)
	}
	s.forget()
	s.live = false
}

func (w orderWalk) back(s *orderState) {
	s.creating, s.idle = true, false
	w.write(s, func(e *KnownExpiry) { e.Stop() })
}

func (w orderWalk) created(s *orderState) {
	s.live, s.creating = true, false
	w.startAt(s, s.begins, w.floorOf(*s))
}

// rest lets the listener do all that it does within the hour and answers whether a loss stays untold. A session that
// was told and has taken nothing since is told once it takes its next message.
func (w orderWalk) rest(s orderState) string {
	for s.streamGone < s.near {
		w.leaveStream(&s)
	}
	for s.consumerGone < s.near {
		w.leaveConsumer(&s)
	}
	if s.earlier > 0 {
		if s.earlier == 1 {
			s.earlier, s.earlierFirst = 2, s.streamGone+1
		}
		for s.earlier > 0 {
			w.finishEarlier(&s)
		}
	}
	if !s.live && !s.creating {
		w.back(&s)
	}
	if s.creating {
		w.created(&s)
	}
	if s.restarting {
		w.restarted(&s)
	}
	for s.again != 0 || s.wire[0].message > 0 {
		for message := uint8(1); message <= w.count(); message++ {
			if s.again&orderBit(message) != 0 {
				s.again &^= orderBit(message)
				s.send(message)
			}
		}
		for s.wire[0].message > 0 {
			message := s.wire[0].message
			w.take(&s)
			if s.answered&orderBit(message) != 0 {
				w.answer(&s, message, false)
			}
		}
	}
	for s.judging == 3 || s.judging == 5 {
		switch {
		case w.sleeps == 0:
			w.writeOne(&s)
		case s.judging == 3:
			w.checkOne(&s)
		default:
			w.writeChecked(&s)
		}
	}
	if s.judging == 4 {
		w.takeBackOne(&s)
	}
	for range 2 {
		for s.judging < 2 {
			w.readOne(&s, (s.judging == 0) != w.rule.frontFirst)
		}
		if s.judging == 2 {
			w.finish(&s)
		}
		s.hour = true
	}
	for range 2 {
		if fault := w.register(&s); fault != "" {
			return fault
		}
	}
	if s.untold != 0 && s.idle {
		w.write(&s, func(e *KnownExpiry) { e.Answer(ExpiryKey{StreamID: ordersStream, Sequence: uint64(w.end())}) })
		if fault := w.register(&s); fault != "" {
			return fault
		}
	}
	if s.untold != 0 {
		return fmt.Sprintf("the messages %b left the stream unread and are never told", s.untold)
	}
	return ""
}

type orderNode struct {
	parent int32
	step   uint16
}

// orderSeen holds each state that a walk has met as 128 bits of hash, since the states themselves do not fit in memory.
// Among a billion states two share their hash with a chance of about 1 in 10^21.
type orderSeen struct {
	seeds [2]maphash.Seed
	met   map[[2]uint64]struct{}
}

func (o *orderSeen) add(s orderState) (isNew bool) {
	key := [2]uint64{maphash.Comparable(o.seeds[0], s), maphash.Comparable(o.seeds[1], s)}
	if _, known := o.met[key]; known {
		return false
	}
	o.met[key] = struct{}{}
	return true
}

type orderResult struct {
	states int
	doubts int
	cut    bool
	fault  string
	order  []string
}

func (w orderWalk) all(most int) orderResult {
	record := &KnownExpiry{StreamID: ordersStream}
	if w.told || w.opened {
		record.Told = w.told
		record.Open = []ExpiryOpenSet{{StreamID: ordersStream, StoredAt: w.storedAt(0).UnixMilli(), AccessFacts: w.message(1).AccessFacts}}
	}
	if w.owes {
		record.Owed = []ExpiryCandidate{{StreamID: ordersStream, StoredAt: w.storedAt(0).UnixMilli(), AccessFacts: w.message(w.count()).AccessFacts}}
	}
	w.records = &orderRecords{numbers: map[string]int32{}, held: []*KnownExpiry{record}, noteNumbers: map[orderNote]int32{}}
	begin := orderState{live: true, begins: 1, from: 1, old: w.old, idle: w.told}
	nodes, level := []orderNode{{parent: -1}}, []orderState{begin}
	seen, doubts := orderSeen{seeds: [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()}, met: map[[2]uint64]struct{}{}}, 0
	seen.add(begin)
	var names []string
	numbers := map[string]uint16{}
	numberOf := func(name string) uint16 {
		number, known := numbers[name]
		if !known {
			number = uint16(len(names))
			numbers[name], names = number, append(names, name)
		}
		return number
	}
	fails := func(node int32, last, fault string) orderResult {
		order := []string{last}
		for at := node; nodes[at].parent >= 0; at = nodes[at].parent {
			order = append(order, names[nodes[at].step])
		}
		slices.Reverse(order)
		return orderResult{states: len(nodes), fault: fault, order: order}
	}
	for begins := int32(0); len(level) > 0; {
		var deeper []orderState
		next := begins + int32(len(level))
		for i, s := range level {
			node := begins + int32(i)
			if fault := w.rest(s); fault != "" {
				return fails(node, "(then nothing but the listener's own steps)", fault)
			}
			steps := w.steps(s)
			if told := s; s.live || s.creating {
				if fault := w.register(&told); fault != "" {
					return fails(node, "the session registers", fault)
				}
				if told.doubt {
					told.doubt = false
					doubts++
				}
				steps = append(steps, orderStep{"the session registers", told})
			}
			for _, step := range steps {
				if seen.add(step.next) {
					nodes, deeper = append(nodes, orderNode{node, numberOf(step.name)}), append(deeper, step.next)
				}
			}
			if len(nodes) > most {
				return orderResult{states: len(nodes), cut: true, fault: "the walk is cut, so it proves nothing"}
			}
		}
		level, begins = deeper, next
	}
	return orderResult{states: len(nodes), doubts: doubts}
}

var orderRows = []orderRow{
	{name: "one message at a time", mail: "aa", limit: 1},
	{name: "all messages at once", mail: "aa", limit: 3},
}

// wideOrderRows take longer than one test may in CI. A number of states in ordersStatesEnv walks them too, on one row
// at a time (-parallel 1).
var wideOrderRows = []orderRow{
	{name: "two sets of access", mail: "ab", old: 2, limit: 3},
	{name: "another session's mail between", mail: "aoa", old: 3, limit: 1},
	{name: "the listener restarts", mail: "aa", old: 2, limit: 3, restarts: 1},
	{name: "the listener restarts, one message at a time", mail: "aa", old: 2, limit: 1, restarts: 1},
	{name: "a write fails", mail: "aa", old: 2, limit: 3, fails: 1},
	{name: "the session stops", mail: "aa", old: 2, limit: 3, stops: 1},
	{name: "the session stops and a write or a create fails", mail: "aa", old: 2, limit: 1, stops: 1, fails: 1},
	{name: "three messages", mail: "aaa", old: 3, limit: 3},
	{name: "three messages, one at a time", mail: "aaa", old: 3, limit: 1},
	{name: "the listener restarts twice", mail: "aa", old: 2, limit: 1, restarts: 2},
	{name: "a write fails and the listener restarts", mail: "aa", old: 2, limit: 3, fails: 1, restarts: 1},
	{name: "a restart and a stop", mail: "aa", old: 2, limit: 1, restarts: 1, stops: 1},
	{name: "three messages after a notice, and a write fails", mail: "aaa", old: 3, limit: 1, fails: 1, told: true},
	{name: "after a notice, a write fails and the listener restarts", mail: "aa", old: 2, limit: 3, restarts: 1, fails: 1, told: true},
	{name: "the relay restarts beside its judgement", mail: "aa", old: 2, limit: 3, restarts: 1, beside: true},
	{name: "the relay restarts beside its judgement, one message at a time", mail: "aa", old: 2, limit: 1, restarts: 1, beside: true},
	{name: "the session stops beside its judgement", mail: "aa", old: 2, limit: 3, stops: 1, beside: true},
	{name: "a write fails and the relay restarts beside its judgement", mail: "aa", old: 2, limit: 1, restarts: 1, fails: 1, beside: true},
	{name: "the relay restarts and the session stops beside a judgement", mail: "aa", old: 2, limit: 1, restarts: 1, stops: 1, beside: true},
	{name: "answers beside the judgement's write", mail: "aa", old: 2, limit: 3, noted: true},
	{name: "answers beside the judgement's write, one message at a time", mail: "aa", limit: 1, noted: true},
	{name: "answers beside the judgement's write, and the listener restarts", mail: "aa", old: 2, limit: 3, restarts: 1, noted: true},
	{name: "answers beside the judgement's write, and the relay restarts beside it", mail: "aa", old: 2, limit: 1, restarts: 1, beside: true, noted: true},
	{name: "answers beside the judgement's write, and the session stops beside it", mail: "aa", old: 2, limit: 1, stops: 1, beside: true, noted: true},
	{name: "answers beside the judgement's write, behind an open set", mail: "aa", limit: 3, noted: true, opened: true},
	{name: "answers beside the judgement's write, behind an open set, one message at a time", mail: "aa", limit: 1, noted: true, opened: true},
	{name: "two judgements beside each other, behind an open set", mail: "aa", limit: 1, noted: true, twice: true, opened: true},
	{name: "the machine sleeps between a judgement's note and its write", mail: "aa", limit: 3, noted: true, opened: true, sleeps: 2},
	{name: "the machine sleeps between a judgement's note and its write, one message at a time", mail: "aa", limit: 1, noted: true, opened: true, sleeps: 2},
	{name: "the walk's clock runs ahead", mail: "aa", limit: 3, noted: true, opened: true, ahead: 1},
	{name: "the walk's clock runs ahead, one message at a time", mail: "aa", limit: 1, noted: true, opened: true, ahead: 1},
	{name: "the walk's clock runs ahead by two messages", mail: "aa", limit: 3, noted: true, opened: true, ahead: 2},
	{name: "answers beside the judgement's write, and one write fails", mail: "aa", old: 2, limit: 1, fails: 1, noted: true},
	{name: "answers beside the judgement's write, and the session stops beside it, all messages at once", mail: "aa", old: 1, limit: 3, stops: 1, beside: true, noted: true},
	{name: "three messages, with answers beside the judgement's write", mail: "aaa", old: 1, limit: 3, noted: true},
	{name: "three messages, with answers beside the judgement's write, one at a time", mail: "aaa", old: 1, limit: 1, noted: true},
	{name: "two judgements beside each other", mail: "aa", old: 1, limit: 3, noted: true, twice: true},
	{name: "two judgements beside each other, one message at a time", mail: "aa", old: 1, limit: 1, noted: true, twice: true},
	{name: "mail that the session may not read any more before its own, one message at a time", mail: "ba", limit: 1, owes: true, forbidden: "b"},
	{name: "mail that the session may not read any more before its own", mail: "ba", limit: 3, owes: true, forbidden: "b"},
}

func TestNoOrderOfEventsLeavesALossUntold(t *testing.T) {
	t.Parallel()
	rows, most := orderRows, ordersStates
	if states := os.Getenv(ordersStatesEnv); states != "" {
		var err error
		if most, err = strconv.Atoi(states); err != nil {
			t.Fatalf("%s holds %q, want a number of states", ordersStatesEnv, states)
		}
		rows = slices.Concat(orderRows, wideOrderRows)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			result := orderWalk{orderRow: row}.all(most)
			if result.fault != "" {
				t.Fatalf("after %d states, %s after:\n%s", result.states, result.fault, strings.Join(result.order, "\n"))
			}
			t.Logf("%s: WHOLE, %d states; in %d of them the session is told of a possible loss with nothing lost", row.name, result.states, result.doubts)
		})
	}
}

func TestEachPartOfTheRuleIsNeeded(t *testing.T) {
	t.Parallel()
	for _, control := range []struct {
		name string
		rule orderRule
		row  orderRow
	}{
		{"no margin between the servers", orderRule{noMargin: true}, orderRow{mail: "aa", limit: 1}},
		{"the stream's front is read before the position, with no margin", orderRule{frontFirst: true, noMargin: true}, orderRow{mail: "aa", limit: 1}},
		{"an empty memory closes a set", orderRule{countCloses: true}, orderRow{mail: "aa", limit: 1}},
		{"a set closes while an old message waits for its answer", orderRule{waitsIgnored: true}, orderRow{mail: "ba", limit: 1, owes: true, forbidden: "b"}},
		{"a set closes while one of several old messages waits for its answer", orderRule{waitsIgnored: true}, orderRow{mail: "ba", limit: 3, owes: true, forbidden: "b"}},
		{"a heartbeat that came after the question counts", orderRule{lateLook: true}, orderRow{mail: "aa", limit: 1}},
		{"the memory takes only old mail", orderRule{oldMailOnly: true}, orderRow{mail: "aa", limit: 3}},
		{"an earlier relay's open deliveries do not count", orderRule{openIgnored: true}, orderRow{mail: "aa", old: 2, limit: 3, restarts: 1}},
		{"a judgement counts for a relay that has started since", orderRule{relayIgnored: true}, orderRow{mail: "aa", old: 2, limit: 3, restarts: 1, beside: true}},
		{"a message that does not come again counts as answered", orderRule{absentRead: true}, orderRow{mail: "aa", old: 2, limit: 3, restarts: 1}},
		{"the restart's time is its first read's", orderRule{firstReadTime: true}, orderRow{mail: "aa", old: 2, limit: 3, restarts: 1}},
		{"an answer after a notice is acknowledged without its write", orderRule{failIgnored: true}, orderRow{mail: "aa", old: 2, limit: 3, fails: 1}},
		{"the floor settles what is gone", orderRule{floorSettles: true}, orderRow{mail: "aa", limit: 3}},
		{"a loss after a notice is dropped", orderRule{toldDrops: true}, orderRow{mail: "aa", limit: 3}},
		{"an answer moves a place to the front", orderRule{answerMoves: true}, orderRow{mail: "aa", limit: 1}},
		{"a judgement's write drops what was recorded since its note", orderRule{noteOverrides: true}, orderRow{mail: "aa", limit: 3, noted: true}},
		{"a judgement's note counts mail as read that came after it", orderRule{noteReadsOn: true}, orderRow{mail: "aa", limit: 3, noted: true}},
		{"a judgement is written more than an hour after its note, and the walk's place is not looked at", orderRule{lateWrite: true, earlyIgnored: true}, orderRow{mail: "aa", limit: 3, noted: true, opened: true}},
		{"a note from before a sleep is written whole", orderRule{unchecked: true}, orderRow{mail: "aa", limit: 3, noted: true, opened: true, sleeps: 1}},
		{"the older of two judgements puts back what the newer one has judged", orderRule{olderForgets: true}, orderRow{mail: "aa", old: 1, limit: 1, noted: true, twice: true}},
		{"a set closes over mail that a walk ahead of time has passed", orderRule{earlyIgnored: true}, orderRow{mail: "aa", limit: 3, noted: true, opened: true, ahead: 2}},
		{"the walk passes a message behind a noted one and does not note it", orderRule{unnoted: true}, orderRow{mail: "aa", limit: 1}},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			result := orderWalk{orderRow: control.row, rule: control.rule}.all(ordersStates)
			if result.fault == "" || result.cut {
				t.Fatalf("the walk finds no fault in %d states (cut short: %t), so it does not see this one", result.states, result.cut)
			}
			t.Logf("after %d states, %s after:\n%s", result.states, result.fault, strings.Join(result.order, "\n"))
		})
	}
}
