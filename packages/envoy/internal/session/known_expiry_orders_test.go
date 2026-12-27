package session

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

const ordersStream = "s"

// The messages of one order: one of set a on each of the session's two filters, one of set b on the first, and one of
// another session.
const (
	orderSetA uint8 = iota
	orderSetAOther
	orderSetB
	orderNotOurs
)

var (
	orderKindNames = [...]string{"a", "a on the other filter", "b", "of another session"}
	orderSets      = [...]int{0, 0, 1, 0}
	orderFilters   = [...]int{0, 1, 0, 0}
	orderFacts     = [...]ExpiryAccessFacts{{Projects: []string{"A"}}, {Projects: []string{"B"}}}
)

func orderSetOf(facts ExpiryAccessFacts) int { return int(facts.Projects[0][0] - 'A') }

func orderKey(sequence uint8) ExpiryKey {
	return ExpiryKey{StreamID: ordersStream, Sequence: uint64(sequence)}
}

const (
	answerNone uint8 = iota
	answerHeard
	answerAcked
)

// orderMessage is the truth of one message. has says that the host took it, answer how far the listener is with that
// answer, and heard that the listener's memory still holds it. named says that a write has named the message as owed,
// and counted that a write has met its answer. forgotten is an answer that a restart took, and missed one that the
// listener's copy of the record did not ask for. covered says that a notice which stands for the message was shown,
// told that one was since it left, and called that one named it. spare is, for each set, where the stream began as the
// answer left it open with no loss told, 0 for none: what leaves from there on can be told once as a loss that is none.
// unmet is a message that the walk has passed since the last reconciliation: a day lies between that and the message's
// end, so it cannot leave yet.
type orderMessage struct {
	kind      uint8
	answer    uint8
	spare     [2]uint8
	left      bool
	has       bool
	heard     bool
	named     bool
	counted   bool
	forgotten bool
	missed    bool
	covered   bool
	told      bool
	called    bool
	unmet     bool
}

func (m orderMessage) ours() bool { return m.kind != orderNotOurs }

func (m orderMessage) lost() bool { return m.ours() && m.left && !m.has }

// orderSetTruth is the truth of one set. open is a set whose next message is still to be found. given says that a
// notice of the set was shown since the session's last answer: it covers what the set loses until the next. An answer
// counts once the listener has recorded it. late counts the answers that came after their message had left: each of
// them can lead to one notice of no loss.
type orderSetTruth struct {
	open  bool
	given bool
	late  uint8
}

type orderSearch struct {
	try  ExpirySearch
	from uint64
	read [2]uint64
	seen uint8
}

func (s *orderSearch) whole() bool {
	enough := s.try.Enough()
	return s.read[0] >= enough && s.read[1] >= enough
}

type orderEvent uint8

const (
	eventNone orderEvent = iota
	eventWrite
	eventReadTold
	eventReadAnswer
	eventReadSearch
	eventFilter
	eventSearch
	eventReadPass
	eventPassRead
	eventReadReconcile
	eventCycle
	eventPermit
	eventReadConfirm
	eventReadRegister
	eventWalkCopy
	eventWriteUnheard
	eventReadStop
	eventForbid
	eventAnswer
	eventAnswerMissed
	eventLeave
	eventStore
	eventRestart
)

// orderMove is one event. A write is two of them, the read and the write, so that others can come between.
type orderMove struct {
	event orderEvent
	arg   uint8
}

func (m orderMove) String() string {
	switch m.event {
	case eventWrite:
		return "  and writes"
	case eventReadTold:
		return "the listener reads to record the notice as told"
	case eventReadAnswer:
		return fmt.Sprintf("the listener reads to record the answer to %d", m.arg)
	case eventReadSearch:
		return [...]string{"the search has run out of time, and the listener reads to record it", "the search has ended, and the listener reads to record it"}[m.arg]
	case eventFilter:
		return fmt.Sprintf("the search reads filter %d", m.arg+1)
	case eventSearch:
		return "a search begins"
	case eventReadPass:
		return fmt.Sprintf("the listener reads for the walk to pass %d", m.arg)
	case eventPassRead:
		return fmt.Sprintf("the walk passes %d, which the session has read", m.arg)
	case eventReadReconcile:
		return "the listener reads to reconcile"
	case eventCycle:
		return "a cycle of the walk begins"
	case eventPermit:
		return "the session may read set b again"
	case eventReadConfirm:
		return "the listener reads for a registration that confirms"
	case eventReadRegister:
		return "the listener reads for a registration"
	case eventWalkCopy:
		return "the walk's copy catches up"
	case eventWriteUnheard:
		return "  and writes, but its answer is lost"
	case eventReadStop:
		return "the session stops, and the listener reads its position"
	case eventForbid:
		return "the session may not read set b"
	case eventAnswer:
		return fmt.Sprintf("the host answers %d", m.arg)
	case eventAnswerMissed:
		return fmt.Sprintf("the host answers %d, and the listener's copy of the record is too old to say that it counts", m.arg)
	case eventLeave:
		return fmt.Sprintf("%d leaves the stream", m.arg)
	case eventStore:
		return "a message is stored: " + orderKindNames[m.arg]
	case eventRestart:
		return "the listener restarts"
	}
	return "nothing"
}

// orderWrite is what a write has read, while it has not written yet.
type orderWrite struct {
	orderMove
	first   uint8
	floor   uint8
	place   uint8
	missing uint8
	heard   uint8
}

func (w orderWrite) registers() bool {
	return w.event == eventReadConfirm || w.event == eventReadRegister
}

func (w orderWrite) read() ExpiryRead {
	holds := func(mask uint8) func(uint64) bool {
		return func(sequence uint64) bool { return mask&(1<<(sequence-1)) != 0 }
	}
	return ExpiryRead{StreamID: ordersStream, First: uint64(w.first), Floor: uint64(w.floor), Missing: holds(w.missing), Answered: holds(w.heard)}
}

// orderCopy is what a listener's copy of the record says of the sets: the sequence that each is owed, and whether one
// is open with a loss told.
type orderCopy struct {
	owed [2]uint8
	told bool
}

func copyOrderRecord(record *KnownExpiry) orderCopy {
	var seen orderCopy
	for _, owed := range record.Owed {
		seen.owed[orderSetOf(owed.AccessFacts)] = uint8(owed.Sequence)
	}
	seen.told = slices.ContainsFunc(record.Open, func(open ExpiryOpenSet) bool { return open.Told })
	return seen
}

type orderState struct {
	messages  []orderMessage
	front     uint8
	place     uint8
	cycle     uint8
	restarts  uint8
	stops     uint8
	forbids   uint8
	stopFloor uint8
	reports   uint8
	stopped   bool
	forbidden bool
	untold    bool
	repeats   bool
	searching bool
	walked    [2]uint8
	answering orderCopy
	sets      [2]orderSetTruth
	search    orderSearch
	write     orderWrite
	notice    ExpiryKey
	shown     []ExpiryKey
	record    KnownExpiry
}

func (s *orderState) clone() *orderState {
	next := *s
	next.messages = slices.Clone(s.messages)
	next.shown = slices.Clone(s.shown)
	next.record.Owed = slices.Clone(s.record.Owed)
	next.record.Lost = slices.Clone(s.record.Lost)
	next.record.Open = slices.Clone(s.record.Open)
	next.record.Settled = slices.Clone(s.record.Settled)
	next.record.Confirmed = slices.Clone(s.record.Confirmed)
	next.record.Reports = slices.Clone(s.record.Reports)
	for i := range next.record.Reports {
		next.record.Reports[i].Losses = slices.Clone(next.record.Reports[i].Losses)
	}
	next.search.try.next = slices.Clone(s.search.try.next)
	return &next
}

func appendOrderFlags(at []byte, values ...bool) []byte {
	for first := 0; first < len(values); first += 8 {
		var bits byte
		for i, value := range values[first:min(len(values), first+8)] {
			if value {
				bits |= 1 << i
			}
		}
		at = append(at, bits)
	}
	return at
}

func appendOrderKey(at []byte, key ExpiryKey) []byte {
	return append(at, byte(len(key.StreamID)<<5)|byte(key.Sequence))
}

func (s *orderState) key(at []byte) []byte {
	at = append(at, s.front, s.place, s.cycle, s.restarts<<6|s.stops<<4|s.forbids, s.stopFloor, byte(len(s.messages)), byte(len(s.shown))<<4|s.reports)
	at = appendOrderFlags(at, s.stopped, s.forbidden, s.untold, s.repeats, s.searching, s.answering.told, s.notice != ExpiryKey{})
	at = append(at, s.walked[0]<<4|s.walked[1], s.answering.owed[0]<<4|s.answering.owed[1])
	for _, m := range s.messages {
		at = append(at, m.kind<<4|m.answer, m.spare[0]<<4|m.spare[1])
		at = appendOrderFlags(at, m.left, m.has, m.heard, m.named, m.counted, m.forgotten, m.covered, m.unmet, m.missed, m.told, m.called)
	}
	for _, truth := range s.sets {
		at = append(appendOrderFlags(at, truth.open, truth.given), truth.late)
	}
	for _, key := range s.shown {
		at = appendOrderKey(at, key)
	}
	at = append(at, byte(len(s.record.Owed)<<4|len(s.record.Lost)), byte(len(s.record.Open)<<4|len(s.record.Confirmed)), byte(len(s.record.Reports)<<4|len(s.record.Settled)))
	for _, owed := range s.record.Owed {
		at = append(at, byte(orderSetOf(owed.AccessFacts))<<4|byte(owed.Sequence))
	}
	for _, lost := range s.record.Lost {
		at = appendOrderKey(append(at, byte(orderSetOf(lost.AccessFacts))), lost.Key())
	}
	for _, open := range s.record.Open {
		at = appendOrderFlags(append(at, byte(orderSetOf(open.AccessFacts))<<4|byte(open.Sequence)), open.Told)
	}
	for _, settled := range s.record.Settled {
		at = append(at, byte(settled.FirstSequence)<<4|byte(settled.Sequence))
	}
	for _, confirmed := range s.record.Confirmed {
		at = appendOrderKey(at, confirmed)
	}
	for _, report := range s.record.Reports {
		at = append(appendOrderKey(at, report.Key), byte(len(report.Losses)))
		for _, lost := range report.Losses {
			at = appendOrderKey(at, lost)
		}
	}
	if s.searching {
		at = append(at, byte(s.search.from), byte(s.search.read[0]), byte(s.search.read[1]), s.search.seen)
		for i, set := range s.search.try.sets {
			at = append(at, byte(orderSetOf(set.AccessFacts))<<4|byte(set.Sequence), byte(s.search.try.next[i].Sequence))
		}
	}
	return appendOrderKey(append(at, byte(s.write.event), s.write.arg, s.write.first<<4|s.write.floor, s.write.place, s.write.missing, s.write.heard), s.notice)
}

// floor is the consumer's: it passes what was acknowledged and what has left the stream. A stopped session has only
// the one that its stop saved.
func (s *orderState) floor() uint8 {
	if s.stopped {
		return s.stopFloor
	}
	for i, m := range s.messages {
		if m.ours() && !m.left && m.answer != answerAcked {
			return uint8(i)
		}
	}
	return uint8(len(s.messages))
}

func (s *orderState) candidate(sequence uint8) ExpiryCandidate {
	return ExpiryCandidate{StreamID: ordersStream, Sequence: uint64(sequence), AccessFacts: orderFacts[orderSets[s.messages[sequence-1].kind]]}
}

func (s *orderState) permits(facts ExpiryAccessFacts) bool {
	return !s.forbidden || orderSetOf(facts) != 1
}

// orderRule is the rule under test, each part one that a control can exchange. tellingReads says that an answer after
// a notice reads a copy at least as new as the write that told it.
type orderRule struct {
	reconcile    func(e *KnownExpiry, read ExpiryRead)
	answer       func(e *KnownExpiry, key ExpiryKey, first uint64)
	through      func(first, second uint64) uint64
	endSearch    func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool
	report       func(e *KnownExpiry, permits func(ExpiryAccessFacts) bool, key ExpiryKey) (*ExpiryReport, bool)
	counts       func(seen orderCopy, set int, sequence uint8) bool
	tellingReads bool
}

func orderRules() orderRule {
	return orderRule{
		reconcile:    (*KnownExpiry).Reconcile,
		answer:       (*KnownExpiry).Answer,
		through:      func(first, second uint64) uint64 { return min(first, second) },
		endSearch:    (*KnownExpiry).EndSearch,
		report:       (*KnownExpiry).Report,
		counts:       func(seen orderCopy, set int, sequence uint8) bool { return seen.owed[set] == sequence || seen.told },
		tellingReads: true,
	}
}

type orderBounds struct {
	messages                 int
	restarts, stops, forbids uint8
}

// orderLayouts are the kinds that count messages can have, one after another. Which set and which filter come first is
// only a name, and a layout with no message of the session says nothing.
func orderLayouts(count int) [][]uint8 {
	layouts := [][]uint8{nil}
	for range count {
		var next [][]uint8
		for _, layout := range layouts {
			kinds := []uint8{orderSetA, orderNotOurs}
			if slices.ContainsFunc(layout, func(kind uint8) bool { return kind != orderNotOurs }) {
				kinds = []uint8{orderSetA, orderSetAOther, orderSetB, orderNotOurs}
			}
			for _, kind := range kinds {
				next = append(next, append(slices.Clone(layout), kind))
			}
		}
		layouts = next
	}
	return slices.DeleteFunc(layouts, func(layout []uint8) bool {
		return !slices.ContainsFunc(layout, func(kind uint8) bool { return kind != orderNotOurs })
	})
}

type orderWalk struct {
	rule     orderRule
	bounds   orderBounds
	layout   []uint8
	confirms bool
}

func (w orderWalk) moves(s *orderState, moves []orderMove) []orderMove {
	add := func(event orderEvent, arg uint8) { moves = append(moves, orderMove{event, arg}) }
	stored := uint8(len(s.messages))
	if s.write.event != eventNone {
		add(eventWrite, 0)
		if s.write.registers() {
			add(eventWriteUnheard, 0)
		}
	} else {
		if s.untold {
			add(eventReadTold, 0)
		}
		for i, m := range s.messages {
			if m.answer == answerHeard {
				add(eventReadAnswer, uint8(i+1))
			}
		}
		if s.searching {
			add(eventReadSearch, map[bool]uint8{true: 1}[s.search.whole()])
		}
		if s.place < s.cycle {
			if s.floor() > s.place {
				add(eventPassRead, s.place+1)
			} else {
				add(eventReadPass, s.place+1)
			}
		}
		if s.owesEnded() || slices.ContainsFunc(s.messages, func(m orderMessage) bool { return m.unmet }) {
			add(eventReadReconcile, 0)
		}
		if !s.untold {
			if s.notice != (ExpiryKey{}) && w.confirms {
				add(eventReadConfirm, 0)
			}
			if s.owesEnded() || len(s.record.Lost) > 0 || s.notice != (ExpiryKey{}) || s.stopped {
				add(eventReadRegister, 0)
			}
		}
		if !s.stopped && s.stops < w.bounds.stops && s.place > 0 {
			add(eventReadStop, 0)
		}
	}
	if s.searching && s.write.event != eventReadSearch {
		for filter := range s.search.read {
			if s.search.read[filter] < s.search.try.Enough() {
				add(eventFilter, uint8(filter))
			}
		}
	}
	if !s.searching && len(s.record.Open) > 0 {
		add(eventSearch, 0)
	}
	if s.place < stored && s.cycle < stored {
		add(eventCycle, 0)
	}
	current := copyOrderRecord(&s.record)
	if s.place < s.cycle && s.walked != current.owed {
		add(eventWalkCopy, 0)
	}
	if !s.stopped {
		for i, m := range s.messages {
			if !m.ours() || m.answer != answerNone || m.left && m.has {
				continue
			}
			add(eventAnswer, uint8(i+1))
			if set := orderSets[m.kind]; w.rule.counts(current, set, uint8(i+1)) && !w.rule.counts(s.answering, set, uint8(i+1)) {
				add(eventAnswerMissed, uint8(i+1))
			}
		}
	}
	if s.front <= s.place && s.front <= stored && !s.messages[s.front-1].unmet {
		add(eventLeave, s.front)
	}
	if len(s.messages) < len(w.layout) {
		add(eventStore, w.layout[len(s.messages)])
	}
	if s.forbidden {
		add(eventPermit, 0)
	} else if s.forbids < w.bounds.forbids {
		add(eventForbid, 0)
	}
	if s.restarts < w.bounds.restarts {
		add(eventRestart, 0)
	}
	return moves
}

type orderExcuse int

const (
	excusedLate orderExcuse = iota
	excusedUnfinished
	excusedMissed
	excusedForgotten
	excusedRepeated
	orderExcuses
)

func (e orderExcuse) String() string {
	return [...]string{
		"an answer came after its message had left", "a search was not finished", "the copy missed an answer",
		"a restart took an answer", "a restart took the record of a notice",
	}[e]
}

func (w orderWalk) apply(s *orderState, move orderMove) (excused [orderExcuses]bool, fault string) {
	switch move.event {
	case eventWrite, eventWriteUnheard:
		return w.commit(s, move.event == eventWrite)
	case eventReadTold, eventReadAnswer, eventReadSearch, eventReadPass, eventReadReconcile, eventReadConfirm, eventReadRegister, eventReadStop:
		s.write = orderWrite{orderMove: move, first: s.front, floor: s.floor(), place: s.place}
		for i, m := range s.messages {
			if m.left {
				s.write.missing |= 1 << i
			}
			if m.heard {
				s.write.heard |= 1 << i
			}
		}
	case eventFilter:
		s.readFilter(int(move.arg))
	case eventSearch:
		s.searching = true
		s.search = orderSearch{try: *s.record.Search(ordersStream)}
		s.search.from = max(s.search.try.From(), uint64(s.floor()))
		s.search.read = [2]uint64{s.search.from, s.search.from}
	case eventPassRead:
		s.place++
		s.passCovered()
	case eventCycle:
		s.cycle, s.walked = uint8(len(s.messages)), copyOrderRecord(&s.record).owed
		s.passCovered()
	case eventWalkCopy:
		s.walked = copyOrderRecord(&s.record).owed
		s.passCovered()
	case eventForbid:
		s.forbidden, s.sets[1].given = true, false
		s.forbids++
	case eventPermit:
		s.forbidden = false
	case eventAnswer:
		m := s.messages[move.arg-1]
		s.hear(move.arg, w.rule.counts(copyOrderRecord(&s.record), orderSets[m.kind], move.arg))
	case eventAnswerMissed:
		s.hear(move.arg, false)
	case eventLeave:
		s.leave()
	case eventStore:
		s.messages = append(s.messages, orderMessage{kind: move.arg})
	case eventRestart:
		s.restarts++
		s.repeats = s.repeats || s.untold
		s.searching, s.search, s.write, s.untold, s.cycle, s.walked = false, orderSearch{}, orderWrite{}, false, 0, [2]uint8{}
		s.forget()
	}
	return excused, ""
}

// forget takes away what only the listener's memory held.
func (s *orderState) forget() {
	for i := range s.messages {
		m := &s.messages[i]
		m.forgotten = m.forgotten || m.heard && !m.counted
		m.heard = false
		if m.answer == answerHeard {
			m.answer = answerNone
		}
	}
}

func (s *orderState) hear(sequence uint8, counts bool) {
	m := &s.messages[sequence-1]
	if m.left {
		s.sets[orderSets[m.kind]].late++
	}
	m.has, m.heard, m.forgotten, m.answer = true, true, false, answerAcked
	if counts {
		m.answer = answerHeard
		return
	}
	m.missed = m.named && !m.counted
	s.sets[0].given, s.sets[1].given = false, false
}

func (s *orderState) leave() {
	left := &s.messages[s.front-1]
	left.left = true
	s.front++
	if left.lost() {
		left.covered = s.sets[orderSets[left.kind]].given
	}
}

// passCovered passes what the walk's own copy of the record leaves to an older message of the set.
func (s *orderState) passCovered() {
	for s.place < s.cycle {
		m := &s.messages[s.place]
		if older := s.walked[orderSets[m.kind]]; m.ours() && (older == 0 || older > s.place+1) {
			return
		}
		m.unmet = m.ours()
		s.place++
	}
}

// ageCopy leaves in the copy that an answer reads only what each version of the record since the last notice says: that
// is the oldest that it can be.
func (s *orderState) ageCopy() {
	current := copyOrderRecord(&s.record)
	s.answering.told = s.answering.told && current.told
	for set, owed := range current.owed {
		if s.answering.owed[set] != owed {
			s.answering.owed[set] = 0
		}
	}
}

func (s *orderState) readFilter(filter int) {
	for i := int(s.search.read[filter]); i < len(s.messages); i++ {
		m := s.messages[i]
		if m.left || !m.ours() || orderFilters[m.kind] != filter {
			continue
		}
		s.search.read[filter] = uint64(i + 1)
		if !m.heard && !s.record.Settles(ordersStream, uint64(i+1), uint64(i+1)) {
			s.search.seen |= 1 << i
			s.search.try.Find(s.candidate(uint8(i + 1)))
		}
		return
	}
	s.search.read[filter] = math.MaxUint64
}

func (w orderWalk) commit(s *orderState, reaches bool) (excused [orderExcuses]bool, fault string) {
	defer s.ageCopy()
	write := s.write
	s.write = orderWrite{}
	switch write.event {
	case eventReadPass:
		m := &s.messages[write.arg-1]
		m.named, m.unmet = true, true
		s.record.Pass(s.candidate(write.arg))
		s.place = write.arg
		s.passCovered()
	case eventReadReconcile:
		s.reconcile(w.rule, write)
	case eventReadAnswer:
		m := &s.messages[write.arg-1]
		s.sets[0].given, s.sets[1].given = false, false
		if m.named && !m.counted {
			s.takes(m, write.arg)
		}
		for set := range s.sets {
			if s.sets[set].open && m.spare[set] == 0 {
				m.spare[set] = write.first
			}
		}
		w.rule.answer(&s.record, orderKey(write.arg), uint64(write.first))
		m.answer, m.counted = answerAcked, true
	case eventReadSearch:
		s.searched(write)
		s.search.try.Through = w.rule.through(s.search.read[0], s.search.read[1])
		w.rule.endSearch(&s.record, &s.search.try, write.read())
		s.searching, s.search = false, orderSearch{}
	case eventReadTold:
		s.record.Confirm(s.notice)
		s.untold, s.notice = false, ExpiryKey{}
	case eventReadStop:
		s.stops++
		s.stopped, s.stopFloor = true, write.floor
		s.record.KeepSettled(ExpirySettled{StreamID: ordersStream, FirstSequence: uint64(write.first), Sequence: uint64(write.floor)})
		s.forget()
		for i := int(write.floor); i < len(s.messages); i++ {
			s.messages[i].answer = answerNone
		}
	case eventReadConfirm, eventReadRegister:
		return w.register(s, write, reaches)
	}
	return excused, ""
}

// takes opens the set of m, which the record owes and the session has read, with no loss told.
func (s *orderState) takes(m *orderMessage, sequence uint8) {
	set := orderSets[m.kind]
	s.sets[set].open, m.spare[set] = true, sequence+1
}

// loses opens set with a loss told, which ends what its earlier openings and answers can still lead to.
func (s *orderState) loses(set int) {
	s.sets[set].open = true
	s.spend(set)
}

func (s *orderState) spend(set int) {
	for i := range s.messages {
		if spare := &s.messages[i].spare[set]; !s.moved(set, *spare) {
			*spare = 0
		}
	}
}

// moved says whether anything has left the stream since it began at front, other than a loss of set that no notice was
// shown for.
func (s *orderState) moved(set int, front uint8) bool {
	return front != 0 && front < s.front && slices.ContainsFunc(s.messages[front-1:s.front-1], func(m orderMessage) bool {
		return !m.lost() || m.told || orderSets[m.kind] != set
	})
}

// reconcile takes what a reconciliation meets into the truth. A message that was named and is answered opens its set,
// and one that has left the stream unread opens it with a loss.
func (s *orderState) reconcile(rule orderRule, write orderWrite) {
	for i := range s.messages[:s.place] {
		m := &s.messages[i]
		m.unmet = m.unmet && i >= int(write.place)
		if !m.named || m.counted {
			continue
		}
		set := orderSets[m.kind]
		switch {
		case write.heard&(1<<i) != 0, write.missing&(1<<i) == 0 && int(write.floor) > i:
			m.counted, m.forgotten, m.missed = true, false, false
			s.takes(m, uint8(i+1))
		case write.missing&(1<<i) != 0:
			m.counted = true
			s.loses(set)
		}
	}
	rule.reconcile(&s.record, write.read())
}

// searches says whether the search looks for the next message of set from the place that the record still has.
func (s *orderState) searches(set int) bool {
	of := func(open ExpiryOpenSet) bool { return orderSetOf(open.AccessFacts) == set }
	read, held := slices.IndexFunc(s.search.try.sets, of), slices.IndexFunc(s.record.Open, of)
	return read >= 0 && held >= 0 && s.search.try.sets[read].Sequence == s.record.Open[held].Sequence
}

func (s *orderState) searched(write orderWrite) {
	for set := range s.sets {
		truth := &s.sets[set]
		first := slices.IndexFunc(s.messages, func(m orderMessage) bool { return m.ours() && orderSets[m.kind] == set })
		for first >= 0 && first < len(s.messages) && (s.search.seen&(1<<first) == 0 || orderSets[s.messages[first].kind] != set) {
			first++
		}
		if first >= len(s.messages) {
			first = -1
		}
		switch {
		case !truth.open || !s.searches(set):
		case first >= 0 && write.heard&(1<<first) != 0:
		case first >= 0 && write.missing&(1<<first) != 0:
			s.messages[first].named, s.messages[first].counted = true, true
			s.loses(set)
		default:
			if first >= 0 {
				s.messages[first].named = true
			}
			if write.arg == 1 {
				truth.open = false
				s.spend(set)
			}
		}
	}
}

func (w orderWalk) register(s *orderState, write orderWrite, reaches bool) (excused [orderExcuses]bool, fault string) {
	if write.event == eventReadConfirm {
		s.record.Confirm(s.notice)
		if reaches {
			s.notice = ExpiryKey{}
		}
	}
	s.stopped = false
	s.reconcile(w.rule, write)
	report, fresh := w.rule.report(&s.record, s.permits, ExpiryKey{StreamID: "report", Sequence: uint64(s.reports) + 1})
	if fresh {
		s.reports++
	}
	if report == nil || !reaches {
		if report == nil && reaches {
			s.notice = ExpiryKey{}
		}
		return excused, ""
	}
	if w.rule.tellingReads {
		s.answering = copyOrderRecord(&s.record)
	}
	s.notice, s.untold = report.Key, !w.confirms
	if w.confirms {
		if slices.Contains(s.shown, report.Key) {
			return excused, ""
		}
		s.shown = append(s.shown, report.Key)
	}
	return s.show(report, w.confirms)
}

// show judges a notice that the host shows. It is right where it names a lost message for the first time, or where one
// was lost since the last notice.
func (s *orderState) show(report *ExpiryReport, confirms bool) (excused [orderExcuses]bool, fault string) {
	var told [2]bool
	for _, lost := range s.record.Lost {
		if slices.Contains(report.Losses, lost.Key()) && s.permits(lost.AccessFacts) {
			told[orderSetOf(lost.AccessFacts)] = true
		}
	}
	right := false
	unrecorded := -1
	for i := range s.messages {
		m := &s.messages[i]
		if !m.ours() || !m.left || !told[orderSets[m.kind]] {
			continue
		}
		if m.lost() {
			calls := slices.Contains(report.Losses, orderKey(uint8(i+1)))
			right = right || !m.told || calls && !m.called
			m.covered, m.told, m.called = true, true, m.called || calls
		} else if (m.forgotten || m.missed) && !m.told && unrecorded < 0 {
			unrecorded = i
		}
	}
	late := slices.IndexFunc(s.sets[:], func(truth orderSetTruth) bool { return truth.late > 0 })
	if late == 0 && !told[0] {
		late = 1
	}
	var spare *uint8
	for i := range s.messages {
		for set := range told {
			if told[set] && s.moved(set, s.messages[i].spare[set]) {
				spare = &s.messages[i].spare[set]
			}
		}
	}
	switch {
	case right:
	case late >= 0 && told[late] && s.sets[late].late > 0:
		s.sets[late].late--
		excused[excusedLate] = true
	case spare != nil:
		*spare = 0
		excused[excusedUnfinished] = true
	case unrecorded >= 0:
		m := &s.messages[unrecorded]
		m.told = true
		excused[excusedMissed], excused[excusedForgotten] = m.missed, !m.missed
	case s.repeats && !confirms:
		s.repeats = false
		excused[excusedRepeated] = true
	default:
		return excused, fmt.Sprintf("the host shows a notice for the losses %v, and nothing was lost that it had not been told", report.Losses)
	}
	for set, told := range told {
		s.sets[set].given = s.sets[set].given || told
	}
	return excused, ""
}

func (s *orderState) owesEnded() bool {
	return slices.ContainsFunc(s.record.Owed, func(owed ExpiryCandidate) bool {
		m := s.messages[owed.Sequence-1]
		return m.left || m.heard || uint64(s.floor()) >= owed.Sequence
	})
}

// settling is the event that brings what has begun nearer to its end, eventNone where nothing is left to do. A search
// then reads each filter once and runs out of time, so only a place that moves on brings it to its end.
func (w orderWalk) settling(s *orderState, moves []orderMove) orderMove {
	best := orderMove{}
	for _, move := range moves {
		switch move.event {
		case eventFilter:
			if s.search.read[move.arg] > s.search.from {
				continue
			}
		case eventReadSearch:
			if move.arg == 0 && slices.ContainsFunc(s.search.read[:], func(read uint64) bool { return read == s.search.from && read < s.search.try.Enough() }) {
				continue
			}
		case eventReadReconcile:
			if !s.owesEnded() {
				continue
			}
		case eventReadRegister:
			if len(s.record.Lost) == 0 && s.notice == (ExpiryKey{}) && !s.stopped {
				continue
			}
		}
		if move.event < eventWalkCopy && (best.event == eventNone || move.event < best.event) {
			best = move
		}
	}
	return best
}

func (s *orderState) restFault() string {
	if len(s.record.Open) > 0 {
		return fmt.Sprintf("nothing is left to do, and the record holds the open sets %+v", s.record.Open)
	}
	for i, m := range s.messages {
		if !m.ours() || m.has {
			continue
		}
		if m.left && !m.covered {
			return fmt.Sprintf("the message at %d left the stream unread, and no notice that the host shows tells of it", i+1)
		}
		if !m.left && !s.record.Covers(s.candidate(uint8(i+1))) {
			return fmt.Sprintf("the message at %d is stored unread, and the record names nothing for it", i+1)
		}
	}
	return ""
}

type orderNode struct {
	parent int32
	move   orderMove
}

type orderResult struct {
	states  int
	excused [orderExcuses]int
	fault   string
	order   []string
	cut     bool
}

func (w orderWalk) all(most int) orderResult {
	first := &orderState{front: 1, record: KnownExpiry{StreamID: ordersStream}}
	at := first.key(nil)
	seen := map[string]int32{string(at): 0}
	nodes := []orderNode{{parent: -1}}
	queue := []*orderState{first}
	rests := []bool{false}
	var result orderResult
	fails := func(node int32, fault string, last ...orderMove) orderResult {
		slices.Reverse(last)
		for ; nodes[node].parent >= 0; node = nodes[node].parent {
			last = append(last, nodes[node].move)
		}
		slices.Reverse(last)
		for _, move := range last {
			result.order = append(result.order, move.String())
		}
		result.fault, result.states = fault, len(nodes)
		return result
	}
	var moves []orderMove
	for node := int32(0); int(node) < len(queue); node++ {
		if most > 0 && len(nodes) >= most {
			result.cut = true
			break
		}
		s := queue[node]
		queue[node] = nil
		if fault, order := w.comesToRest(s, node, seen, rests); fault != "" {
			return fails(node, fault, order...)
		}
		moves = w.moves(s, moves[:0])
		for _, move := range moves {
			next := s.clone()
			excused, fault := w.apply(next, move)
			if fault != "" {
				return fails(node, fault, move)
			}
			at = next.key(at[:0])
			if _, known := seen[string(at)]; known {
				continue
			}
			for i, excused := range excused {
				if excused {
					result.excused[i]++
				}
			}
			seen[string(at)] = int32(len(nodes))
			nodes = append(nodes, orderNode{parent: node, move: move})
			rests = append(rests, false)
			queue = append(queue, next)
		}
	}
	result.states = len(nodes)
	return result
}

// comesToRest finishes what has begun in s, until a state that is known to end at rest.
func (w orderWalk) comesToRest(s *orderState, node int32, seen map[string]int32, rests []bool) (string, []orderMove) {
	if rests[node] {
		return "", nil
	}
	var order []orderMove
	passed := []int32{node}
	var at []byte
	var moves []orderMove
	s = s.clone()
	for range 100 {
		moves = w.moves(s, moves[:0])
		move := w.settling(s, moves)
		if move.event == eventNone {
			if fault := s.restFault(); fault != "" {
				return fault, order
			}
			for _, node := range passed {
				rests[node] = true
			}
			return "", nil
		}
		order = append(order, move)
		if _, fault := w.apply(s, move); fault != "" {
			return fault, order
		}
		at = s.key(at[:0])
		if node, known := seen[string(at)]; known {
			if rests[node] {
				for _, node := range passed {
					rests[node] = true
				}
				return "", nil
			}
			passed = append(passed, node)
		}
	}
	return fmt.Sprintf("the record never comes to rest: it holds the open sets %+v, the losses %+v and owes %+v", s.record.Open, s.record.Lost, s.record.Owed), order
}

func TestNoOrderOfEventsLosesALossOrTellsOneTwice(t *testing.T) {
	t.Parallel()
	for _, bounds := range []orderBounds{{messages: 3}} {
		for _, confirms := range []bool{true, false} {
			for _, layout := range orderLayouts(bounds.messages) {
				t.Run(fmt.Sprintf("%+v, layout %v, a host that confirms: %t", bounds, layout, confirms), func(t *testing.T) {
					t.Parallel()
					result := orderWalk{rule: orderRules(), bounds: bounds, layout: layout, confirms: confirms}.all(3_000_000)
					t.Logf("walked %d states, cut: %t; notices of no loss: %v", result.states, result.cut, result.excused)
					if result.fault != "" {
						t.Fatalf("%s\nafter:\n%s", result.fault, strings.Join(result.order, "\n"))
					}
				})
			}
		}
	}
}
