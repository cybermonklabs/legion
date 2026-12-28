package session

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	ordersStream = "s"
	ordersMost   = 4
	ordersEnd    = math.MaxUint8
)

const (
	orderSetA uint8 = iota
	orderSetAOther
	orderSetB
	orderSetBOther
	orderNotOurs
)

var (
	orderKindNames = [...]string{"a", "a on the other filter", "b", "b on the other filter", "of another session"}
	orderSets      = [...]int{0, 0, 1, 1, 0}
	orderFilters   = [...]int{0, 1, 0, 1, 0}
	orderFacts     = [...]ExpiryAccessFacts{{Projects: []string{"A"}}, {Projects: []string{"B"}}}
)

func orderSetOf(facts ExpiryAccessFacts) int { return int(facts.Projects[0][0] - 'A') }

func orderKey(sequence uint8) ExpiryKey {
	return ExpiryKey{StreamID: ordersStream, Sequence: uint64(sequence)}
}

var orderBuilds = [...]string{"", "the first build", "the second build"}

func orderBuildOf(build string) uint8 { return uint8(slices.Index(orderBuilds[:], build)) }

func orderCandidate(set int, sequence, by uint8) ExpiryCandidate {
	return ExpiryCandidate{StreamID: ordersStream, Sequence: uint64(sequence), AccessFacts: orderFacts[set], Build: orderBuilds[by]}
}

type orderRecord struct {
	owed    [2]uint8
	owedBy  [2]uint8
	open    [2]uint8
	openBy  [2]uint8
	told    [2]bool
	lost    [6]uint8
	by      [6]uint8
	reports uint8
	settled [2]uint8
}

const (
	orderLossSet   = 1 << 6
	orderLossAfter = 1 << 5
)

func orderLossKey(loss uint8) ExpiryKey {
	key := orderKey(loss &^ (orderLossSet | orderLossAfter))
	if loss&orderLossAfter != 0 {
		key.StreamID = AfterKeyStream(ordersStream)
	}
	return key
}

func orderReportKey(report uint8) ExpiryKey {
	return ExpiryKey{StreamID: "report", Sequence: uint64(report)}
}

func (r *orderRecord) expand() *KnownExpiry {
	e := &KnownExpiry{StreamID: ordersStream}
	for set := range r.owed {
		if r.owed[set] != 0 {
			e.Owed = append(e.Owed, orderCandidate(set, r.owed[set], r.owedBy[set]))
		}
		if r.open[set] != 0 {
			e.Open = append(e.Open, ExpiryOpenSet{
				StreamID: ordersStream, Sequence: uint64(r.open[set]) - 1, Told: r.told[set], AccessFacts: orderFacts[set], Build: orderBuilds[r.openBy[set]],
			})
		}
	}
	for report := range r.reports {
		e.Reports = append(e.Reports, ExpiryReport{Key: orderReportKey(report + 1)})
	}
	for i, loss := range r.lost {
		if loss == 0 {
			break
		}
		key := orderLossKey(loss)
		e.Lost = append(e.Lost, ExpiryCandidate{StreamID: key.StreamID, Sequence: key.Sequence, AccessFacts: orderFacts[loss/orderLossSet]})
		if by := r.by[i]; by != 0 {
			e.Reports[by-1].Losses = append(e.Reports[by-1].Losses, key)
		}
	}
	if r.settled[1] != 0 {
		e.Settled = []ExpirySettled{{StreamID: ordersStream, FirstSequence: uint64(r.settled[0]), Sequence: uint64(r.settled[1])}}
	}
	return e
}

func (w orderWalk) keep(s *orderState, e *KnownExpiry, first uint8) {
	var r orderRecord
	for _, owed := range e.Owed {
		set := orderSetOf(owed.AccessFacts)
		r.owed[set], r.owedBy[set] = uint8(owed.Sequence), orderBuildOf(owed.Build)
	}
	for _, open := range e.Open {
		set := orderSetOf(open.AccessFacts)
		r.open[set], r.openBy[set], r.told[set] = uint8(open.Sequence)+1, orderBuildOf(open.Build), open.Told
	}
	losses := slices.Clone(e.Lost)
	code := func(lost ExpiryCandidate) uint8 {
		loss := uint8(orderSetOf(lost.AccessFacts))*orderLossSet | uint8(lost.Sequence)
		if lost.StreamID != ordersStream {
			loss |= orderLossAfter
		}
		return loss
	}
	slices.SortFunc(losses, func(a, b ExpiryCandidate) int { return cmp.Compare(code(a), code(b)) })
	notice, shown := uint8(0), uint8(0)
	var keys [3]uint8
	for at, report := range e.Reports {
		number := uint8(report.Key.Sequence)
		if !w.rule.ownKeys {
			if keys[at] = s.keys[number-1]; number > s.record.reports {
				keys[at] = oldestOrderLoss(report)
			}
		}
		if number == s.notice {
			notice = uint8(at + 1)
		}
		if s.shown&(1<<number) != 0 {
			shown |= 1 << (at + 1)
		}
	}
	var causes [6]uint8
	for i, lost := range losses {
		r.lost[i] = code(lost)
		if at := slices.Index(s.record.lost[:], r.lost[i]); at >= 0 {
			causes[i] = s.causes[at]
		} else if lost.StreamID != ordersStream {
			causes[i] = w.cause(s, orderSetOf(lost.AccessFacts), first)
		}
		r.by[i] = uint8(slices.IndexFunc(e.Reports, func(report ExpiryReport) bool { return slices.Contains(report.Losses, lost.Key()) }) + 1)
	}
	r.reports = uint8(len(e.Reports))
	for _, settled := range e.Settled {
		r.settled = [2]uint8{uint8(settled.FirstSequence), uint8(settled.Sequence)}
	}
	s.record, s.causes, s.notice, s.shown, s.keys = r, causes, notice, shown, keys
}

func oldestOrderLoss(report ExpiryReport) uint8 {
	oldest := slices.MinFunc(report.Losses, func(a, b ExpiryKey) int { return cmp.Compare(a.Sequence, b.Sequence) })
	if oldest.StreamID != ordersStream {
		return uint8(oldest.Sequence) | orderLossAfter
	}
	return uint8(oldest.Sequence)
}

const (
	causeNone    = ordersMost + 1
	causeLooking = ordersMost + 2
)

func (w orderWalk) cause(s *orderState, set int, first uint8) uint8 {
	truth := &s.sets[set]
	from, may := int(truth.open)-1, truth.may
	truth.may = false
	if from < 0 || from >= int(first)-1 {
		return causeNone
	}
	late := -1
	for i := from; i < int(first)-1; i++ {
		m := s.messages[i]
		if !w.ours(i) || !w.in(s, i, set) || m.notice == noticeNone || m.taken || w.names(s, i) || slices.Contains(s.causes[:], uint8(i+1)) {
			continue
		}
		if !m.has {
			return uint8(i + 1)
		}
		late = i
	}
	switch {
	case late >= 0:
		return uint8(late + 1)
	case may:
		return causeLooking
	}
	return causeNone
}

const (
	answerNone uint8 = iota
	answerHeard
	answerAcked
)

const (
	noticeNone uint8 = iota
	noticeJoined
	noticeDue
)

type orderMessage struct {
	answer   uint8
	notice   uint8
	has      bool
	heard    bool
	taken    bool
	covered  bool
	unmet    bool
	recorded bool
	judged   uint8
}

type orderSetTruth struct {
	open  uint8
	may   bool
	given bool
}

type orderSearch struct {
	from   uint8
	front  uint8
	stored uint8
	heard  uint8
	place  [2]uint8
	by     [2]uint8
	owed   [2]uint8
	build  uint8
	beside bool
	knew   uint8
}

type orderFound struct {
	read [2]uint8
	seen uint8
}

func (f orderFound) arg() uint16 {
	through := func(read uint8) uint16 { return uint16(min(read, 7)) }
	return uint16(f.seen) | through(f.read[0])<<4 | through(f.read[1])<<7
}

func orderFoundOf(arg uint16) orderFound {
	through := func(read uint16) uint8 {
		if read == 7 {
			return ordersEnd
		}
		return uint8(read)
	}
	return orderFound{seen: uint8(arg & 15), read: [2]uint8{through(arg >> 4 & 7), through(arg >> 7 & 7)}}
}

func (w orderWalk) try(s *orderState, found orderFound) *ExpirySearch {
	var record KnownExpiry
	for set, place := range s.search.place {
		if place != 0 {
			record.Open = append(record.Open, ExpiryOpenSet{
				StreamID: ordersStream, Sequence: uint64(place) - 1, AccessFacts: orderFacts[set], Build: orderBuilds[s.search.by[set]],
			})
		}
		if owed := s.search.owed[set]; owed != 0 {
			record.Owed = append(record.Owed, orderCandidate(set, owed, 0))
		}
	}
	try := record.Search(ordersStream, orderBuilds[s.search.build+1])
	if !w.rule.marks {
		try.mixed = 0
	}
	if !w.rule.skipsOwed {
		try.owed = nil
	}
	for i := range w.layout {
		if found.seen&(1<<i) != 0 {
			try.Find(w.judged(i, s.search.build))
		}
	}
	return try
}

func (w orderWalk) enough(s *orderState, found orderFound) uint8 {
	enough := uint8(0)
	for set, place := range s.search.place {
		if place != 0 {
			enough = max(enough, w.next(s, found, set))
		}
	}
	return enough
}

func (w orderWalk) next(s *orderState, found orderFound, set int) uint8 {
	for i := int(s.search.place[set]) - 1; i < int(s.stored); i++ {
		if found.seen&(1<<i) != 0 && w.setBy(i, s.search.build) == set && !w.skips(s, i) {
			return uint8(i + 1)
		}
	}
	return ordersEnd
}

type orderEvent uint8

const (
	eventNone orderEvent = iota
	eventWrite
	eventReadTold
	eventReadAnswer
	eventReadSearch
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
	eventFrame
	eventReadStop
	eventForbid
	eventAnswer
	eventAnswerMissed
	eventLeave
	eventStore
	eventRestart
	eventOtherBuild
)

type orderMove struct {
	event   orderEvent
	arg     uint16
	then    orderEvent
	thenArg uint8
}

func (w orderWalk) describe(m orderMove) string {
	what := w.name(m.event, m.arg)
	switch {
	case m.then == eventWriteUnheard:
		return what + ", but its answer is lost"
	case m.then != eventNone:
		return what + ". Before it writes, " + w.name(m.then, uint16(m.thenArg))
	}
	return what
}

func (w orderWalk) name(event orderEvent, arg uint16) string {
	switch event {
	case eventWrite:
		return "  the listener writes what it had read"
	case eventReadTold:
		return "the listener records the notice as told"
	case eventReadAnswer:
		return fmt.Sprintf("the listener records the answer to %d", arg)
	case eventReadSearch:
		found := orderFoundOf(arg)
		return fmt.Sprintf("the listener records the search, which has read the filters through %d (%d is the end) and found the messages %03b", found.read, ordersEnd, found.seen)
	case eventSearch:
		return "a search begins"
	case eventReadPass:
		return fmt.Sprintf("the walk records and passes %d", arg)
	case eventPassRead:
		return fmt.Sprintf("the walk passes %d, which the session has read", arg)
	case eventReadReconcile:
		return "the listener reconciles"
	case eventCycle:
		return "a cycle of the walk begins"
	case eventPermit:
		return fmt.Sprintf("the session may read set %c again", 'a'+arg)
	case eventReadConfirm:
		return "the session registers and confirms"
	case eventReadRegister:
		return "the session registers"
	case eventWalkCopy:
		return "the walk's copy catches up"
	case eventWriteUnheard:
		return "  the listener writes what it had read, but its answer is lost"
	case eventFrame:
		return fmt.Sprintf("a frame carries the report %d", arg)
	case eventReadStop:
		return "the session stops, and the listener saves its position"
	case eventForbid:
		return fmt.Sprintf("the session may not read set %c", 'a'+arg)
	case eventAnswer:
		return fmt.Sprintf("the host answers %d", arg)
	case eventAnswerMissed:
		return fmt.Sprintf("the host answers %d, and the listener's copy of the record is too old to say that it counts", arg)
	case eventLeave:
		return fmt.Sprintf("%d leaves the stream", arg)
	case eventStore:
		return "a message is stored: " + w.kind(int(arg)-1)
	case eventRestart:
		return "the listener restarts"
	case eventOtherBuild:
		return "a listener of another build takes over" + [...]string{"", ", and the search of the one before goes on"}[arg]
	}
	return "nothing"
}

type orderWrite struct {
	event orderEvent
	arg   uint16
	first uint8
	floor uint8
	place uint8
	heard uint8
}

func (w orderWrite) missing(i int) bool { return i+1 < int(w.first) }

func (w orderWrite) answered(i int) bool { return w.heard&(1<<i) != 0 }

func (w orderWrite) read() ExpiryRead {
	at := func(holds func(int) bool) func(uint64) bool {
		return func(sequence uint64) bool { return holds(int(sequence) - 1) }
	}
	return ExpiryRead{StreamID: ordersStream, First: uint64(w.first), Floor: uint64(w.floor), Missing: at(w.missing), Answered: at(w.answered)}
}

type orderCopy struct {
	owed [2]uint8
	told bool
}

func (r *orderRecord) copy() orderCopy {
	return orderCopy{owed: r.owed, told: r.told[0] || r.told[1]}
}

type orderState struct {
	messages  [ordersMost]orderMessage
	sets      [2]orderSetTruth
	record    orderRecord
	causes    [6]uint8
	search    orderSearch
	write     orderWrite
	walked    [2]uint8
	walkedBy  [2]uint8
	answering orderCopy
	stored    uint8
	unused    uint8
	front     uint8
	place     uint8
	cycle     uint8
	restarts  uint8
	stops     uint8
	forbids   uint8
	builds    uint8
	build     uint8
	stopFloor uint8
	notice    uint8
	shown     uint8
	named     uint64
	keys      [3]uint8
	forbidden uint8
	stopped   bool
	untold    bool
	repeats   bool
	again     uint8
	searching bool
}

func (s *orderState) left(i int) bool { return i < int(s.front)-1 }

func (s *orderState) walkable() uint8 {
	if s.searching {
		return s.search.stored
	}
	return s.stored
}

func (s *orderState) permits(facts ExpiryAccessFacts) bool {
	return s.forbidden == 0 || orderSetOf(facts) != int(s.forbidden)-1
}

func (s *orderState) searchHears(i int) bool {
	if s.search.beside {
		return s.search.knew&(1<<i) != 0
	}
	return s.messages[i].heard
}

type orderRule struct {
	pass         func(e *KnownExpiry, next ExpiryCandidate)
	reconcile    func(e *KnownExpiry, read ExpiryRead)
	answer       func(e *KnownExpiry, key ExpiryKey, streamID string, first uint64)
	through      func(first, second uint64) uint64
	endSearch    func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool
	report       func(e *KnownExpiry, permits func(ExpiryAccessFacts) bool, key ExpiryKey) (*ExpiryReport, bool)
	carries      func(e *KnownExpiry, key ExpiryKey, permits func(ExpiryAccessFacts) bool) bool
	ownKeys      bool
	tellingReads bool
	marks        bool
	skipsOwed    bool
}

func orderRules() orderRule {
	return orderRule{
		pass:         (*KnownExpiry).Pass,
		reconcile:    (*KnownExpiry).Reconcile,
		answer:       (*KnownExpiry).Answer,
		through:      func(first, second uint64) uint64 { return min(first, second) },
		endSearch:    (*KnownExpiry).EndSearch,
		report:       (*KnownExpiry).Report,
		carries:      (*KnownExpiry).Carries,
		ownKeys:      true,
		tellingReads: true,
		marks:        true,
		skipsOwed:    true,
	}
}

type orderBounds struct {
	restarts, stops, forbids, builds uint8
}

func (b orderBounds) String() string {
	var may []string
	for _, event := range []struct {
		count uint8
		name  string
	}{{b.restarts, "a restart"}, {b.stops, "a stop"}, {b.forbids, "a lost access"}, {min(b.builds, 1), "another build"}, {b.builds / 2, "the first build again"}} {
		if event.count > 0 {
			may = append(may, event.name)
		}
	}
	return cmp.Or(strings.Join(may, " and "), "no fault")
}

func orderLayouts(count int) [][]uint8 {
	layouts := [][]uint8{nil}
	for range count {
		var next [][]uint8
		for _, layout := range layouts {
			first := slices.IndexFunc(layout, func(kind uint8) bool { return kind != orderNotOurs })
			kinds := []uint8{orderSetA, orderNotOurs}
			if first >= 0 {
				kinds = []uint8{orderSetA, orderSetB, orderNotOurs}
			}
			if first >= 0 && slices.ContainsFunc(layout[first+1:], func(kind uint8) bool { return kind != orderNotOurs }) {
				kinds = append(kinds, orderSetAOther, orderSetBOther)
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
	apart    uint8
	begun    []orderMove
	confirms bool
}

func (w orderWalk) ours(i int) bool { return w.layout[i] != orderNotOurs }

func (w orderWalk) setBy(i int, build uint8) int {
	set := orderSets[w.layout[i]]
	if build != 0 && w.apart&(1<<i) != 0 {
		return 1 - set
	}
	return set
}

func (w orderWalk) in(s *orderState, i, set int) bool {
	if w.apart&(1<<i) == 0 {
		return w.setBy(i, 0) == set
	}
	judged := s.messages[i].judged
	return judged&1 != 0 && w.setBy(i, 0) == set || judged&2 != 0 && w.setBy(i, 1) == set
}

func (w orderWalk) judge(s *orderState, i int, build uint8) {
	if w.ours(i) && w.apart&(1<<i) != 0 {
		s.messages[i].judged |= 1 << build
	}
}

func (w orderWalk) canBeIn(i, set int) bool { return w.setBy(i, 0) == set || w.setBy(i, 1) == set }

func (w orderWalk) judged(i int, build uint8) ExpiryCandidate {
	return orderCandidate(w.setBy(i, build), uint8(i+1), build+1)
}

func (w orderWalk) kind(i int) string {
	name := orderKindNames[w.layout[i]]
	if w.apart&(1<<i) != 0 {
		name += fmt.Sprintf(" (%c to the other build)", 'a'+w.setBy(i, 1))
	}
	return name
}

func orderOwes(owed [2]uint8, i int) bool { return slices.Contains(owed[:], uint8(i+1)) }

func (w orderWalk) lost(s *orderState, i int) bool {
	return w.ours(i) && s.left(i) && !s.messages[i].has
}

func (w orderWalk) floor(s *orderState) uint8 {
	if s.stopped {
		return s.stopFloor
	}
	for i := range int(s.stored) {
		if w.ours(i) && !s.left(i) && s.messages[i].answer != answerAcked {
			return uint8(i)
		}
	}
	return s.stored
}

func (w orderWalk) counts(seen orderCopy, i int) bool {
	return seen.told || orderOwes(seen.owed, i)
}

func (w orderWalk) moves(s *orderState, moves []orderMove) []orderMove {
	moves = w.overtaking(s, moves)
	overtaking := len(moves)
	add := func(event orderEvent, arg uint16) { moves = append(moves, orderMove{event: event, arg: arg}) }
	if s.write.event != eventNone {
		moves = slices.DeleteFunc(moves, func(then orderMove) bool { return !w.ages(s, s.write.event, s.write.arg, then) })
		add(eventWrite, 0)
		if s.write.event == eventReadConfirm || s.write.event == eventReadRegister {
			add(eventWriteUnheard, 0)
		}
		return moves
	}
	write := func(event orderEvent, arg uint16) {
		add(event, arg)
		for _, then := range moves[:overtaking] {
			if w.ages(s, event, arg, then) {
				moves = append(moves, orderMove{event: event, arg: arg, then: then.event, thenArg: uint8(then.arg)})
			}
		}
	}
	if s.restarts < w.bounds.restarts {
		add(eventRestart, 0)
	}
	if s.builds < w.bounds.builds {
		add(eventOtherBuild, 0)
		if s.searching {
			add(eventOtherBuild, 1)
		}
	}
	if s.untold {
		add(eventReadTold, 0)
	}
	unmet := false
	for i, m := range s.messages[:s.stored] {
		unmet = unmet || m.unmet
		if m.answer == answerHeard {
			write(eventReadAnswer, uint16(i+1))
		}
	}
	if s.searching {
		w.eachFound(s, func(found orderFound) { write(eventReadSearch, found.arg()) })
	} else if s.record.open != [2]uint8{} {
		add(eventSearch, 0)
	}
	if s.place < s.cycle {
		if w.floor(s) > s.place {
			add(eventPassRead, uint16(s.place+1))
		} else {
			add(eventReadPass, uint16(s.place+1))
		}
		for set := range s.walked {
			if w.passes(s, set) && (s.walked[set] != s.record.owed[set] || s.walkedBy[set] != s.record.owedBy[set]) {
				add(eventWalkCopy, 0)
				break
			}
		}
	}
	if walkable := s.walkable(); s.place < walkable && s.cycle < walkable {
		add(eventCycle, 0)
	}
	ended := w.owesEnded(s)
	if ended || unmet {
		write(eventReadReconcile, 0)
	}
	if !s.untold {
		if s.notice != 0 && w.confirms {
			write(eventReadConfirm, 0)
			moves = append(moves, orderMove{event: eventReadConfirm, then: eventWriteUnheard})
		}
		if ended || s.record.lost[0] != 0 || s.stopped {
			write(eventReadRegister, 0)
			moves = append(moves, orderMove{event: eventReadRegister, then: eventWriteUnheard})
		}
		if !s.stopped && s.record.reports > 0 {
			expiry := s.record.expand()
			for report := range s.record.reports {
				if number := report + 1; (number != s.notice || s.shown&(1<<number) == 0) && w.rule.carries(expiry, orderReportKey(number), s.permits) {
					add(eventFrame, uint16(number))
				}
			}
		}
	}
	if !s.stopped && s.stops < w.bounds.stops && s.place > 0 {
		write(eventReadStop, 0)
	}
	if int(s.stored) < len(w.layout) {
		add(eventStore, uint16(s.stored+1))
	}
	if s.forbidden != 0 {
		add(eventPermit, uint16(s.forbidden-1))
	} else if s.forbids < w.bounds.forbids {
		for set := range s.sets {
			if slices.Contains(w.judgements(), set) {
				add(eventForbid, uint16(set))
			}
		}
	}
	if s.unused == 0 {
		return moves
	}
	return slices.DeleteFunc(moves, func(move orderMove) bool {
		switch move.event {
		case eventStore, eventCycle, eventSearch, eventReadSearch, eventReadStop:
			return false
		case eventAnswer:
			return move.arg <= uint16(s.stored-s.unused)
		}
		return true
	})
}

func (w orderWalk) ages(s *orderState, event orderEvent, arg uint16, then orderMove) bool {
	i := int(then.arg) - 1
	owed := orderOwes(s.record.owed, i)
	leaves := then.event == eventLeave
	switch event {
	case eventReadAnswer:
		return leaves && (s.record.told[0] || s.record.told[1])
	case eventReadSearch:
		return leaves || orderFoundOf(arg).seen&(1<<i) != 0
	case eventReadReconcile, eventReadConfirm, eventReadRegister:
		return owed || leaves && slices.ContainsFunc(s.record.owed[:], func(owed uint8) bool { return owed != 0 && s.left(int(owed)-1) })
	}
	return true
}

func (w orderWalk) overtaking(s *orderState, moves []orderMove) []orderMove {
	add := func(event orderEvent, arg int) { moves = append(moves, orderMove{event: event, arg: uint16(arg)}) }
	if !s.stopped {
		current := s.record.copy()
		for i := range int(s.stored) {
			if !w.ours(i) || s.messages[i].answer != answerNone || s.left(i) && s.messages[i].has {
				continue
			}
			add(eventAnswer, i+1)
			if w.counts(current, i) && !w.counts(s.answering, i) {
				add(eventAnswerMissed, i+1)
			}
		}
	}
	if s.front <= s.place && !s.messages[s.front-1].unmet {
		add(eventLeave, int(s.front))
	}
	return moves
}

func (w orderWalk) eachFound(s *orderState, visit func(found orderFound)) {
	type part struct{ before, read, seen uint8 }
	var parts [2][]part
	for filter := range parts {
		var follow func(i int, before, read, seen uint8)
		follow = func(i int, before, read, seen uint8) {
			for i < int(s.stored) && (!w.ours(i) || orderFilters[w.layout[i]] != filter || i+1 < int(s.search.front)) {
				i++
			}
			if i >= int(s.stored) || i >= int(s.search.stored) {
				parts[filter] = append(parts[filter], part{read, ordersEnd, seen})
			}
			if i >= int(s.stored) {
				return
			}
			sequence, was := uint8(i+1), uint8(1)<<i
			if s.left(i) {
				follow(i+1, before, read, seen)
			}
			settled := sequence >= s.record.settled[0] && sequence <= s.record.settled[1]
			early, now := s.search.heard&was != 0, s.searchHears(i)
			if now || early || settled {
				parts[filter] = append(parts[filter], part{read, sequence, seen})
				follow(i+1, read, sequence, seen)
			}
			if (!now || !early) && !settled {
				parts[filter] = append(parts[filter], part{read, sequence, seen | was})
				follow(i+1, read, sequence, seen|was)
			}
		}
		parts[filter] = append(parts[filter], part{0, s.search.from, 0})
		follow(int(s.search.from), 0, s.search.from, 0)
	}
	for _, first := range parts[0] {
		for _, second := range parts[1] {
			found := orderFound{read: [2]uint8{first.read, second.read}, seen: first.seen | second.seen}
			if max(first.before, second.before) < w.enough(s, found) {
				visit(found)
			}
		}
	}
}

func (w orderWalk) step(s *orderState) orderFound {
	found := orderFound{read: [2]uint8{ordersEnd, ordersEnd}}
	for filter := range found.read {
		for i := int(max(s.search.from, s.front-1)); i < int(s.stored); i++ {
			if w.ours(i) && orderFilters[w.layout[i]] == filter {
				found.read[filter] = uint8(i + 1)
				if !s.searchHears(i) && (uint8(i+1) < s.record.settled[0] || uint8(i+1) > s.record.settled[1]) {
					found.seen |= 1 << i
				}
				break
			}
		}
	}
	return found
}

func (w orderWalk) owesEnded(s *orderState) bool {
	return slices.ContainsFunc(s.record.owed[:], func(owed uint8) bool {
		return owed != 0 && (s.left(int(owed)-1) || s.messages[owed-1].heard || w.floor(s) >= owed)
	})
}

type orderExcuse int

const (
	excusedLate orderExcuse = iota
	excusedLooking
	excusedForgotten
	excusedRepeated
	excusedAgain
	excusedUnwritten
	orderExcuses
)

func (e orderExcuse) String() string {
	return [...]string{
		"whose last answer came only after the message expired",
		"for whose unread mail the listener is still looking",
		"whose last answer was lost",
		"told again after a restart, since its host does not confirm",
		"told a second time, since its confirmation was lost and its access went and came back",
		"with a second loss right at an answer, untold",
	}[e]
}

func (w orderWalk) apply(s *orderState, move orderMove) (excused [orderExcuses]bool, fault string) {
	if move.event != eventStore {
		s.unused = 0
	}
	switch move.event {
	case eventWrite, eventWriteUnheard:
		excused, fault = w.commit(s, move.event == eventWrite)
	case eventReadTold, eventReadAnswer, eventReadSearch, eventReadPass, eventReadReconcile, eventReadConfirm, eventReadRegister, eventReadStop:
		s.write = w.reads(s, move)
		if move.then == eventNone || move.then == eventWriteUnheard {
			excused, fault = w.commit(s, move.then == eventNone)
		} else {
			return w.apply(s, orderMove{event: move.then, arg: uint16(move.thenArg)})
		}
	case eventSearch:
		from := max(uint8(s.record.expand().Search(ordersStream, orderBuilds[s.build+1]).From()), w.floor(s))
		s.searching = true
		s.search = orderSearch{from: from, front: max(s.front, from+1), stored: s.stored, place: s.record.open, by: s.record.openBy, build: s.build}
		for set, by := range s.record.owedBy {
			if by != s.build+1 {
				s.search.owed[set] = s.record.owed[set]
			}
		}
		for i, m := range s.messages {
			if m.heard {
				s.search.heard |= 1 << i
			}
		}
	case eventPassRead:
		w.judge(s, int(s.place), s.build)
		s.place++
		w.passCovered(s)
	case eventCycle:
		s.cycle, s.walked, s.walkedBy = s.walkable(), s.record.owed, s.record.owedBy
		w.passCovered(s)
	case eventWalkCopy:
		s.walked, s.walkedBy = s.record.owed, s.record.owedBy
		w.passCovered(s)
	case eventForbid:
		s.forbidden = uint8(move.arg) + 1
		s.forbids++
	case eventPermit:
		s.forbidden = 0
	case eventAnswer:
		w.hear(s, int(move.arg)-1, w.counts(s.record.copy(), int(move.arg)-1))
	case eventAnswerMissed:
		w.hear(s, int(move.arg)-1, false)
	case eventLeave:
		excused[excusedUnwritten] = w.leave(s)
	case eventStore:
		s.stored++
		s.unused++
	case eventRestart, eventOtherBuild:
		s.repeats = s.repeats || s.untold
		s.write, s.untold = orderWrite{}, false
		s.cycle, s.walked, s.walkedBy = 0, [2]uint8{}, [2]uint8{}
		if move.arg == 0 {
			s.searching, s.search = false, orderSearch{}
		} else if !s.search.beside {
			for i := range s.messages {
				if s.searchHears(i) {
					s.search.knew |= 1 << i
				}
			}
			s.search.beside = true
		}
		w.forget(s)
		if move.event == eventRestart {
			s.restarts++
		} else {
			s.builds, s.build = s.builds+1, 1-s.build
		}
	case eventFrame:
		s.answering = s.record.copy()
		expiry := s.record.expand()
		excused, fault = w.tell(s, &expiry.Reports[move.arg-1])
	}
	w.normal(s)
	return excused, fault
}

func (w orderWalk) reads(s *orderState, move orderMove) orderWrite {
	write := orderWrite{event: move.event, arg: move.arg}
	switch move.event {
	case eventReadTold, eventReadPass:
		return write
	}
	write.first = s.front
	switch move.event {
	case eventReadReconcile, eventReadConfirm, eventReadRegister:
		write.floor, write.place = w.floor(s), s.place
	case eventReadStop:
		write.floor = w.floor(s)
		return write
	case eventReadAnswer:
		return write
	}
	for i, m := range s.messages {
		if move.event == eventReadSearch && s.searchHears(i) || move.event != eventReadSearch && m.heard {
			write.heard |= 1 << i
		}
	}
	return write
}

func (w orderWalk) normal(s *orderState) {
	pending := s.write.event != eventNone
	if s.place >= s.cycle {
		s.cycle = 0
	}
	for set := range s.walked {
		if !w.passes(s, set) {
			s.walked[set], s.walkedBy[set] = 0, 0
		}
	}
	floor := w.floor(s)
	for i := range w.layout {
		m := &s.messages[i]
		if !w.ours(i) {
			*m = orderMessage{}
			continue
		}
		m.recorded = m.recorded && s.builds == 0
		if !s.left(i) {
			owed := orderOwes(s.record.owed, i)
			m.recorded = m.recorded || s.builds == 0 && m.has && !owed && s.place > uint8(i) && s.record.open[w.setBy(i, 0)] > uint8(i+1)
			if m.answer == answerAcked && i < int(floor) && !owed && !s.searching && !pending {
				m.heard = false
			}
			continue
		}
		m.unmet = false
		if m.answer == answerAcked {
			m.answer = answerNone
		}
		found := w.canName(s, i)
		m.heard = m.heard && found
		if m.has {
			m.covered = false
			if !found && !w.names(s, i) && !w.follows(s, i) {
				m.notice, m.taken, m.recorded, m.judged = noticeNone, false, false, 0
			}
		} else if m.covered && !found && !w.names(s, i) && !w.follows(s, i) {
			m.notice, m.judged = noticeNone, 0
		}
	}
	for set := range s.sets {
		truth := &s.sets[set]
		if truth.open != 0 && !truth.may && !pending {
			truth.open = max(truth.open, s.front)
		}
		ahead := false
		for i := int(s.front) - 1; i < len(w.layout); i++ {
			ahead = ahead || w.ours(i) && w.canBeIn(i, set)
		}
		truth.given = truth.given && ahead
	}
	if s.again != 0 && !slices.ContainsFunc(s.record.lost[:], func(loss uint8) bool { return loss != 0 && loss/orderLossSet == s.again-1 }) {
		s.again = 0
	}
	s.repeats = s.repeats && s.shown != 0
	if s.stopped {
		s.stopFloor = max(s.stopFloor, s.front-1)
	}
	if s.record.settled[1] < s.front-1 && !pending {
		s.record.settled = [2]uint8{}
	}
	if !s.searching {
		return
	}
	for int(s.search.front) < int(s.front) && !w.finds(s, int(s.search.front)-1) {
		s.search.front++
	}
	s.search.from = max(s.search.from, s.search.front-1)
	for int(s.search.stored) < int(s.stored) && !w.ours(int(s.search.stored)) {
		s.search.stored++
	}
	for i := range w.layout {
		if !w.finds(s, i) || i+1 < int(s.search.front) {
			s.search.heard &^= 1 << i
			s.search.knew &^= 1 << i
		}
	}
	for set, owed := range s.search.owed {
		if owed < s.search.front && !pending {
			s.search.owed[set] = 0
		}
	}
}

func (w orderWalk) passes(s *orderState, set int) bool {
	for i := int(s.place); i < int(s.cycle); i++ {
		if w.ours(i) && w.setBy(i, s.build) == set {
			return true
		}
	}
	return false
}

func (w orderWalk) mixed(search *orderSearch) uint8 {
	lowest := uint8(0)
	for set, place := range search.place {
		if place != 0 && (!w.rule.marks || search.by[set] != search.build+1) && (lowest == 0 || place < lowest) {
			lowest = place
		}
	}
	return lowest
}

func (w orderWalk) skips(s *orderState, i int) bool {
	return w.rule.skipsOwed && s.search.owed[1-w.setBy(i, s.search.build)] == uint8(i+1)
}

func (w orderWalk) finds(s *orderState, i int) bool {
	if !s.searching || !w.ours(i) || w.skips(s, i) {
		return false
	}
	place, mixed := s.search.place[w.setBy(i, s.search.build)], w.mixed(&s.search)
	return place != 0 && int(place) <= i+1 || mixed != 0 && int(mixed) <= i+1
}

func (w orderWalk) canName(s *orderState, i int) bool {
	return w.finds(s, i) || orderOwes(s.record.owed, i)
}

func (w orderWalk) forgotten(s *orderState, i int) bool {
	return w.finds(s, i) && !s.searchHears(i) || orderOwes(s.record.owed, i) && !s.messages[i].heard
}

func (w orderWalk) names(s *orderState, i int) bool {
	return slices.Contains(s.record.lost[:], uint8(i+1)) || slices.Contains(s.record.lost[:], orderLossSet|uint8(i+1))
}

func (w orderWalk) follows(s *orderState, i int) bool {
	for set, open := range s.record.open {
		owed := s.record.owed[set]
		if w.canBeIn(i, set) && (open != 0 && int(open) <= i+1 || owed != 0 && int(owed) <= i) {
			return true
		}
	}
	return slices.Contains(s.causes[:], uint8(i+1))
}

func (w orderWalk) forget(s *orderState) {
	for i := range w.layout {
		m := &s.messages[i]
		heard := m.heard
		m.heard = false
		if w.ours(i) && s.left(i) && m.has && heard && w.forgotten(s, i) {
			m.notice, m.taken = noticeDue, true
		}
		if m.answer == answerHeard {
			m.answer = answerNone
		}
	}
}

func (s *orderState) ageCopy() {
	current := s.record.copy()
	s.answering.told = s.answering.told && current.told
	for set, owed := range current.owed {
		if s.answering.owed[set] != owed {
			s.answering.owed[set] = 0
		}
	}
}

func (w orderWalk) hear(s *orderState, i int, counts bool) {
	m := &s.messages[i]
	m.has, m.heard, m.answer = true, true, answerAcked
	if counts {
		m.answer = answerHeard
		return
	}
	s.sets[0].given, s.sets[1].given = false, false
}

func (w orderWalk) leave(s *orderState) (untold bool) {
	i := int(s.front) - 1
	s.front++
	m := &s.messages[i]
	switch {
	case w.lost(s, i):
		m.notice, m.covered = noticeDue, s.sets[0].given && w.in(s, i, 0) || s.sets[1].given && w.in(s, i, 1)
		return m.covered && slices.ContainsFunc(s.messages[:], func(m orderMessage) bool { return m.answer == answerHeard })
	case w.ours(i) && w.forgotten(s, i):
		m.notice, m.taken = noticeDue, true
	}
	return false
}

func (w orderWalk) passCovered(s *orderState) {
	for s.place < s.cycle {
		i := int(s.place)
		if w.ours(i) {
			set := w.setBy(i, s.build)
			if older, by := s.walked[set], s.walkedBy[set]; older == 0 || older > s.place+1 || by != 0 && by != s.build+1 {
				return
			}
			s.messages[i].unmet = true
			w.judge(s, i, s.build)
		}
		s.place++
	}
}

func (w orderWalk) commit(s *orderState, reaches bool) (excused [orderExcuses]bool, fault string) {
	before := *s
	excused, fault = w.write(s, reaches)
	if fault == "" {
		fault = w.placeFault(&before, s)
	}
	return excused, fault
}

func (w orderWalk) placeFault(before, s *orderState) string {
	apart := before.write.event == eventReadSearch && w.mixed(&before.search) != 0
	for set, place := range s.record.open {
		if place != 0 && place < before.record.open[set] && (!apart || place < before.write.first) {
			return fmt.Sprintf("the place of the open set %c went back from %d to %d", 'a'+set, before.record.open[set]-1, place-1)
		}
	}
	if before.write.event != eventReadSearch {
		return ""
	}
	found, stays, searched := orderFoundOf(before.write.arg), uint8(ordersEnd), uint8(ordersEnd)
	for set, place := range before.search.place {
		if place == 0 || place != before.record.open[set] || before.search.by[set] != before.record.openBy[set] {
			return ""
		}
		searched = min(searched, place)
		if s.record.open[set] != 0 {
			stays = min(stays, s.record.open[set])
		}
	}
	if min(found.read[0], found.read[1]) > searched-1 && stays <= searched {
		return fmt.Sprintf("a try read each filter through %d and left the lowest place of an open set at %d, so no number of tries ends", found.read, stays-1)
	}
	return ""
}

func (w orderWalk) write(s *orderState, reaches bool) (excused [orderExcuses]bool, fault string) {
	defer s.ageCopy()
	write := s.write
	s.write = orderWrite{}
	i, sequence := int(write.arg)-1, uint8(write.arg)
	expiry := s.record.expand()
	switch write.event {
	case eventReadPass:
		s.messages[i].unmet = true
		w.judge(s, i, s.build)
		w.rule.pass(expiry, w.judged(i, s.build))
		s.place = sequence
		defer w.passCovered(s)
	case eventReadReconcile:
		w.reconcile(s, expiry, write)
	case eventReadAnswer:
		s.messages[i].answer = answerAcked
		for set := range s.sets {
			truth := &s.sets[set]
			truth.given = false
			if truth.open != 0 && !truth.may {
				truth.open, truth.may = max(truth.open, write.first), true
			}
		}
		w.ends(s, i, write.first, false)
		w.rule.answer(expiry, orderKey(sequence), ordersStream, uint64(write.first))
	case eventReadSearch:
		found, before := orderFoundOf(write.arg), *s
		for i := range w.layout {
			if found.seen&(1<<i) != 0 {
				w.judge(s, i, s.search.build)
			}
		}
		try := w.try(s, found)
		try.Through = w.rule.through(orderThrough(found.read[0]), orderThrough(found.read[1]))
		w.rule.endSearch(expiry, try, write.read())
		w.keep(s, expiry, write.first)
		w.toldBeside(s, &before)
		w.searched(s, &before, write, found)
		s.searching, s.search = false, orderSearch{}
		return excused, ""
	case eventReadTold:
		expiry.Confirm(orderReportKey(s.notice))
		s.untold, s.notice = false, 0
	case eventReadStop:
		s.stops++
		s.stopped, s.stopFloor = true, write.floor
		for owed := range write.floor {
			w.ends(s, int(owed), write.first, false)
		}
		expiry.KeepSettled(ExpirySettled{StreamID: ordersStream, FirstSequence: uint64(write.first), Sequence: uint64(write.floor)})
		w.forget(s)
		for i := int(write.floor); i < len(s.messages); i++ {
			s.messages[i].answer = answerNone
		}
	case eventReadConfirm, eventReadRegister:
		return w.register(s, expiry, write, reaches)
	}
	w.keep(s, expiry, write.first)
	return excused, ""
}

func orderThrough(read uint8) uint64 {
	if read == ordersEnd {
		return math.MaxUint64
	}
	return uint64(read)
}

func (w orderWalk) ends(s *orderState, i int, first uint8, lost bool) {
	for set, owed := range s.record.owed {
		if !w.ours(i) || owed != uint8(i+1) {
			continue
		}
		truth := &s.sets[set]
		switch after := uint8(i + 2); {
		case lost:
			truth.open, truth.may = max(truth.open, first), false
		case truth.open == 0:
			truth.open, truth.may = after, true
		}
	}
}

func (w orderWalk) reconcile(s *orderState, expiry *KnownExpiry, write orderWrite) {
	for i := range w.layout {
		m := &s.messages[i]
		m.unmet = m.unmet && i >= int(write.place)
		switch {
		case write.answered(i), !write.missing(i) && int(write.floor) > i:
			w.ends(s, i, write.first, false)
		case write.missing(i):
			w.ends(s, i, write.first, true)
		}
	}
	w.rule.reconcile(expiry, write.read())
}

func (w orderWalk) searched(s, before *orderState, write orderWrite, found orderFound) {
	read := min(found.read[0], found.read[1])
	for set := range s.sets {
		truth := &s.sets[set]
		if truth.open == 0 || before.search.place[set] == 0 || before.search.place[set] != before.record.open[set] ||
			before.search.by[set] != before.record.openBy[set] {
			continue
		}
		next := w.next(before, found, set)
		whole := read == ordersEnd || next <= read
		if next != ordersEnd && !write.answered(int(next)-1) && write.missing(int(next)-1) {
			truth.may = false
		} else if whole && (next == ordersEnd || !write.answered(int(next)-1)) {
			truth.open, truth.may = 0, false
			continue
		}
		through := read
		if whole {
			through = next
		}
		truth.open = max(truth.open, through+1, write.first)
	}
	if w.mixed(&before.search) == 0 {
		return
	}
	for set, open := range s.record.open {
		if truth := &s.sets[set]; open != 0 && (truth.open == 0 || open < truth.open) {
			truth.open, truth.may = open, truth.may || truth.open == 0
		}
	}
}

func (w orderWalk) toldBeside(s, before *orderState) {
	for at, loss := range s.record.lost {
		i := int(loss%orderLossAfter) - 1
		if loss == 0 || loss&orderLossAfter != 0 || slices.Contains(before.record.lost[:], loss) {
			continue
		}
		if before.search.beside && w.apart&(1<<i) != 0 && s.messages[i].notice == noticeNone {
			s.causes[at] = causeLooking
		}
	}
}

func (w orderWalk) register(s *orderState, expiry *KnownExpiry, write orderWrite, reaches bool) (excused [orderExcuses]bool, fault string) {
	confirmed := uint8(0)
	if write.event == eventReadConfirm {
		expiry.Confirm(orderReportKey(s.notice))
		if reaches {
			confirmed = s.notice
		}
	}
	s.stopped, s.stopFloor = false, 0
	w.reconcile(s, expiry, write)
	before := map[ExpiryKey]int{}
	for _, report := range expiry.Reports {
		before[report.Key] = len(report.Losses)
	}
	report, _ := w.rule.report(expiry, s.permits, orderReportKey(s.record.reports+1))
	for _, held := range expiry.Reports {
		if len(held.Losses) < before[held.Key] && s.shown&(1<<held.Key.Sequence) != 0 {
			s.again = s.forbidden
		}
	}
	if confirmed != 0 {
		s.notice = 0
	}
	if report == nil || !reaches {
		if report == nil && reaches {
			s.notice = 0
		}
		w.keep(s, expiry, write.first)
		return excused, ""
	}
	key := report.Key
	w.keep(s, expiry, write.first)
	if w.rule.tellingReads {
		s.answering = s.record.copy()
	}
	kept := s.record.expand()
	return w.tell(s, &kept.Reports[slices.IndexFunc(expiry.Reports, func(held ExpiryReport) bool { return held.Key == key })])
}

func (w orderWalk) tell(s *orderState, report *ExpiryReport) (excused [orderExcuses]bool, fault string) {
	s.notice, s.untold = uint8(report.Key.Sequence), !w.confirms
	again := s.shown&(1<<s.notice) != 0
	if w.confirms {
		if !w.rule.ownKeys {
			key := s.keys[s.notice-1]
			known := s.named&(1<<key) != 0
			s.named |= 1 << key
			if known && !again {
				return excused, ""
			}
		}
		if again {
			return excused, ""
		}
	}
	s.shown |= 1 << s.notice
	return w.show(s, report, again && !w.confirms)
}

func (w orderWalk) show(s *orderState, report *ExpiryReport, again bool) (excused [orderExcuses]bool, fault string) {
	var told [2]bool
	due := false
	for at, loss := range s.record.lost {
		if loss == 0 || !slices.Contains(report.Losses, orderLossKey(loss)) || !s.permits(orderFacts[loss/orderLossSet]) {
			continue
		}
		told[loss/orderLossSet] = true
		names := loss % orderLossAfter
		if loss&orderLossAfter != 0 || s.causes[at] == causeLooking {
			names = s.causes[at]
		}
		if names > ordersMost {
			excused[excusedLooking] = excused[excusedLooking] || names == causeLooking
			continue
		}
		switch m := &s.messages[names-1]; {
		case m.notice == noticeNone && loss&orderLossAfter != 0 && m.judged == 3:
			excused[excusedLooking] = true
		case m.notice == noticeNone, m.recorded:
		case !m.has:
			due = true
		case m.taken:
			excused[excusedForgotten] = true
		default:
			excused[excusedLate] = true
		}
		s.messages[names-1].notice = noticeNone
	}
	for i := range int(s.front) - 1 {
		m := &s.messages[i]
		if !w.lost(s, i) || !(told[0] && w.in(s, i, 0) || told[1] && w.in(s, i, 1)) {
			continue
		}
		due = due || m.notice == noticeDue
		m.covered, m.notice = true, min(m.notice, noticeJoined)
	}
	returned := s.again != 0 && told[s.again-1]
	if returned {
		s.again = 0
	}
	if again && s.repeats {
		clear(excused[:])
		s.repeats, excused[excusedRepeated] = false, true
	} else if due {
		clear(excused[:])
	} else if excused == [orderExcuses]bool{} {
		if !returned {
			return excused, fmt.Sprintf("the host shows a notice for the losses %v, and nothing was lost that it had not been told", report.Losses)
		}
		excused[excusedAgain] = true
	}
	for set, told := range told {
		s.sets[set].given = s.sets[set].given || told
	}
	return excused, ""
}

func (w orderWalk) settling(s *orderState, moves []orderMove) orderMove {
	var step uint16
	if s.searching {
		step = w.step(s).arg()
	}
	best := orderMove{}
	for _, move := range moves {
		if move.then != eventNone || move.event >= eventWalkCopy || best.event != eventNone && best.event <= move.event {
			continue
		}
		switch move.event {
		case eventReadSearch:
			if move.arg != step {
				continue
			}
		case eventReadReconcile:
			if !w.owesEnded(s) {
				continue
			}
		case eventReadRegister:
			if s.record.lost[0] == 0 && !s.stopped {
				continue
			}
		}
		best = move
	}
	return best
}

func (w orderWalk) restFault(s *orderState) string {
	expiry := s.record.expand()
	if len(expiry.Open) > 0 {
		return fmt.Sprintf("nothing is left to do, and the record holds the open sets %+v", expiry.Open)
	}
	for i := range int(s.stored) {
		if !w.ours(i) || s.messages[i].has {
			continue
		}
		if s.left(i) && !s.messages[i].covered {
			return fmt.Sprintf("the message at %d left the stream unread, and no notice that the host shows tells of it", i+1)
		}
		if !s.left(i) && s.place > uint8(i) && !w.standsFor(s, expiry, i) {
			return fmt.Sprintf("the message at %d is stored unread, and the record names nothing for it", i+1)
		}
	}
	return ""
}

func (w orderWalk) standsFor(s *orderState, expiry *KnownExpiry, i int) bool {
	return expiry.Covers(w.judged(i, s.build)) || slices.ContainsFunc(expiry.Owed, func(owed ExpiryCandidate) bool {
		return owed.Sequence <= uint64(i+1) && owed.Build != orderBuilds[s.build+1]
	})
}

type orderPath [2*ordersMost + 2]orderMove

type orderNode struct {
	parent  int32
	settles int32
	path    orderPath
}

type orderResult struct {
	states  int
	excused [orderExcuses]int
	fault   string
	order   []string
	cut     bool
}

func (w orderWalk) all(most int) orderResult {
	seed := maphash.MakeSeed()
	first := orderState{front: 1}
	for _, move := range w.begun {
		if !slices.Contains(w.moves(&first, nil), move) {
			return orderResult{cut: true, fault: "UNKNOWN: no order begins so: " + w.describe(move)}
		}
		w.apply(&first, move)
	}
	seen := map[uint64]int32{maphash.Comparable(seed, first): 0}
	nodes := []orderNode{{parent: -1, settles: -1}}
	var result orderResult
	fails := func(node int32, fault string, last orderPath) orderResult {
		paths := []orderPath{last}
		for ; nodes[node].parent >= 0; node = nodes[node].parent {
			paths = append(paths, nodes[node].path)
		}
		for _, move := range w.begun {
			result.order = append(result.order, w.describe(move))
		}
		for _, path := range slices.Backward(paths) {
			for _, move := range path {
				if move.event != eventNone {
					result.order = append(result.order, w.describe(move))
				}
			}
		}
		result.fault, result.states = fault, len(nodes)
		return result
	}
	var follow func(node int32, from *orderState, path orderPath, at int, before [orderExcuses]bool, settling orderMove) string
	var deeper []orderState
	var failed orderPath
	buffers := make([][]orderMove, len(orderPath{}))
	follow = func(node int32, from *orderState, path orderPath, at int, before [orderExcuses]bool, settling orderMove) string {
		for _, move := range buffers[at] {
			after := *from
			path[at] = move
			excused, fault := w.apply(&after, move)
			if fault != "" {
				failed = path
				return fault
			}
			for i := range excused {
				excused[i] = excused[i] || before[i]
			}
			if after.write.event != eventNone {
				buffers[at+1] = w.moves(&after, buffers[at+1][:0])
				if fault := follow(node, &after, path, at+1, excused, orderMove{}); fault != "" {
					return fault
				}
				path[at+1] = orderMove{}
				continue
			}
			for i, excused := range excused {
				if excused {
					result.excused[i]++
				}
			}
			key := maphash.Comparable(seed, after)
			to, known := seen[key]
			if !known {
				if len(nodes) >= most {
					result.cut = true
					continue
				}
				to = int32(len(nodes))
				seen[key] = to
				nodes, deeper = append(nodes, orderNode{parent: node, settles: -1, path: path}), append(deeper, after)
			}
			if at == 0 && move == settling {
				nodes[node].settles = to
			}
		}
		return ""
	}
	level, begins := []orderState{first}, int32(0)
	for len(level) > 0 {
		deeper = nil
		next := int32(len(nodes))
		for i := range level {
			node, s := begins+int32(i), &level[i]
			buffers[0] = w.moves(s, buffers[0][:0])
			settling := w.settling(s, buffers[0])
			if settling.event == eventNone {
				nodes[node].settles = node
				if fault := w.restFault(s); fault != "" {
					return fails(node, fault, orderPath{})
				}
			}
			if fault := follow(node, s, orderPath{}, 0, [orderExcuses]bool{}, settling); fault != "" {
				return fails(node, fault, failed)
			}
		}
		level, begins = deeper, next
	}
	result.states = len(nodes)
	if node := unsettledOrder(nodes); node >= 0 {
		return fails(node, "the record never comes to rest", orderPath{})
	}
	return result
}

func unsettledOrder(nodes []orderNode) int32 {
	followed := make([]int32, len(nodes))
	for node := range nodes {
		from, at := int32(node)+1, int32(node)
		for at >= 0 && followed[at] == 0 && nodes[at].settles != at {
			at, followed[at] = nodes[at].settles, from
		}
		if at >= 0 && followed[at] == from {
			return int32(node)
		}
	}
	return -1
}

const (
	orderMessagesEnv = "ENVOY_EXPIRY_ORDER_MESSAGES"
	orderStatesEnv   = "ENVOY_EXPIRY_ORDER_STATES"
	orderStates      = 200_000
)

func orderNumber(t *testing.T, env string, committed int) (number int, asked bool) {
	t.Helper()
	value := os.Getenv(env)
	if value == "" {
		return committed, false
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		t.Fatalf("%s=%q: %v", env, value, err)
	}
	return number, true
}

func (w orderWalk) messages() string {
	names := make([]string, len(w.layout))
	for i := range w.layout {
		names[i] = w.kind(i)
	}
	return strings.Join(names, ", ")
}

func (r orderResult) counts() string {
	counts := make([]string, orderExcuses)
	for excuse, count := range r.excused {
		counts[excuse] = fmt.Sprintf("%d %s", count, orderExcuse(excuse))
	}
	return strings.Join(counts, ", ")
}

func (w orderWalk) judgements() (sets []int) {
	for i := range w.layout {
		if w.ours(i) {
			sets = append(sets, w.setBy(i, 0), w.setBy(i, 1))
		}
	}
	return sets
}

func orderWalks(bounds orderBounds, messages int, confirms bool) []orderWalk {
	var walks []orderWalk
	for _, layout := range orderLayouts(messages) {
		walk := orderWalk{rule: orderRules(), bounds: bounds, layout: layout, confirms: confirms}
		judged := uint8(0)
		for i := range layout {
			if bounds.builds > 0 && walk.ours(i) {
				judged |= 1 << i
			}
		}
		for apart := range judged + 1 {
			if apart&^judged == 0 {
				walk.apart = apart
				walks = append(walks, walk)
			}
		}
	}
	return walks
}

func TestNoOrderOfEventsLosesALossOrTellsOneTwice(t *testing.T) {
	t.Parallel()
	messages, _ := orderNumber(t, orderMessagesEnv, 2)
	most, bounded := orderNumber(t, orderStatesEnv, orderStates)
	rows := []struct {
		bounds orderBounds
		occur  []orderExcuse
	}{
		{orderBounds{restarts: 1}, []orderExcuse{excusedLate, excusedLooking, excusedForgotten, excusedUnwritten}},
		{orderBounds{stops: 1}, []orderExcuse{excusedLate, excusedLooking, excusedForgotten, excusedUnwritten}},
		{orderBounds{forbids: 1}, []orderExcuse{excusedLate, excusedLooking, excusedUnwritten}},
		{orderBounds{builds: 1}, []orderExcuse{excusedLate, excusedLooking, excusedForgotten, excusedUnwritten}},
	}
	if bounded {
		for _, bounds := range []orderBounds{{builds: 1, restarts: 1}, {builds: 1, stops: 1}, {builds: 1, forbids: 1}, {builds: 2}} {
			rows = append(rows, rows[len(rows)-1])
			rows[len(rows)-1].bounds = bounds
		}
	}
	for _, row := range rows {
		for _, confirms := range []bool{true, false} {
			t.Run(fmt.Sprintf("with %s, a host that confirms: %t", row.bounds, confirms), func(t *testing.T) {
				t.Parallel()
				walks := orderWalks(row.bounds, messages, confirms)
				results := make([]orderResult, len(walks))
				t.Run("messages", func(t *testing.T) {
					for i, walk := range walks {
						t.Run(walk.messages(), func(t *testing.T) {
							t.Parallel()
							result := walk.all(most)
							results[i] = result
							switch {
							case result.fault != "":
								t.Errorf("after %d states, %s after:\n%s", result.states, result.fault, strings.Join(result.order, "\n"))
							case result.cut && !bounded:
								t.Errorf("the walk is cut at %d states, so it proves nothing for these messages", result.states)
							case result.cut:
								t.Logf("CUT at %d states: %s", result.states, result.counts())
							default:
								t.Logf("WHOLE, %d states: %s", result.states, result.counts())
							}
						})
					}
				})
				var all orderResult
				for _, result := range results {
					all.states += result.states
					for excuse, count := range result.excused {
						all.excused[excuse] += count
					}
				}
				t.Logf("%d states; sessions told of no new loss, by the kind that the spec allows, and losses untold: %s", all.states, all.counts())
				for _, excuse := range row.occur {
					if all.excused[excuse] == 0 {
						t.Errorf("no order led to a session %q, so what allows it is not tested", excuse)
					}
				}
			})
		}
	}
}

var orderBothLeave = []orderMove{
	{event: eventStore, arg: 1}, {event: eventStore, arg: 2}, {event: eventCycle}, {event: eventReadPass, arg: 1}, {event: eventReadPass, arg: 2},
	{event: eventReadReconcile}, {event: eventLeave, arg: 1}, {event: eventLeave, arg: 2},
}

var orderReadAhead = []orderMove{
	{event: eventStore, arg: 1}, {event: eventStore, arg: 2}, {event: eventStore, arg: 3}, {event: eventCycle}, {event: eventReadPass, arg: 1},
	{event: eventAnswer, arg: 1}, {event: eventReadReconcile}, {event: eventSearch}, {event: eventAnswer, arg: 2}, {event: eventAnswer, arg: 3},
}

var orderControls = []struct {
	name    string
	bounds  orderBounds
	layout  []uint8
	begun   []orderMove
	without func(rule *orderRule)
}{
	{"a recorded loss does not say that its open set is told", orderBounds{}, nil, nil, func(rule *orderRule) {
		untold := func(e *KnownExpiry) {
			for i := range e.Open {
				e.Open[i].Told = false
			}
		}
		rule.reconcile = func(e *KnownExpiry, read ExpiryRead) {
			e.Reconcile(read)
			untold(e)
		}
		rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
			defer untold(e)
			return e.EndSearch(search, read)
		}
	}},
	{"a late answer takes the loss of its message away", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.answer = func(e *KnownExpiry, key ExpiryKey, streamID string, first uint64) {
			dropOrderLoss(e, key)
			e.Answer(key, streamID, first)
		}
	}},
	{"a late answer judges the front from its message", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.answer = func(e *KnownExpiry, key ExpiryKey, streamID string, first uint64) {
			if lost := dropOrderLoss(e, key); lost != nil && first > key.Sequence+1 {
				e.LoseAfter(ExpiryOpenSet{StreamID: streamID, Sequence: key.Sequence, AccessFacts: lost.AccessFacts})
			}
			e.Answer(key, streamID, first)
		}
	}},
	{"an answer takes the place of an open set back to the front", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.answer = func(e *KnownExpiry, key ExpiryKey, streamID string, first uint64) {
			for i, open := range e.Open {
				if open.Told {
					e.Open[i].Sequence, e.Open[i].Told = first-1, false
				}
			}
			e.Withhold(key)
		}
	}},
	{"a loss takes the place of an open set back to the front", orderBounds{restarts: 1}, []uint8{orderSetA, orderSetA, orderSetA}, orderReadAhead, func(rule *orderRule) {
		rule.reconcile = func(e *KnownExpiry, read ExpiryRead) {
			ended := slices.DeleteFunc(slices.Clone(e.Owed), func(owed ExpiryCandidate) bool { return read.Answered(owed.Sequence) || !read.ended(owed) })
			e.Reconcile(read)
			for i := range e.Open {
				if slices.ContainsFunc(ended, func(owed ExpiryCandidate) bool { return owed.AccessFacts.Equal(e.Open[i].AccessFacts) }) {
					e.Open[i].Sequence = read.First - 1
				}
			}
		}
	}},
	{"an owed message that was read takes the place of an open set back to it", orderBounds{}, []uint8{orderSetA, orderSetA, orderSetA}, orderReadAhead, func(rule *orderRule) {
		rule.reconcile = func(e *KnownExpiry, read ExpiryRead) {
			taken := slices.DeleteFunc(slices.Clone(e.Owed), func(owed ExpiryCandidate) bool {
				return !read.Answered(owed.Sequence) && (read.ended(owed) || read.Floor < owed.Sequence)
			})
			e.Reconcile(read)
			for i := range e.Open {
				for _, owed := range taken {
					if owed.AccessFacts.Equal(e.Open[i].AccessFacts) {
						e.Open[i].Sequence = min(e.Open[i].Sequence, owed.Sequence)
					}
				}
			}
		}
	}},
	{"an answer ends told for no set", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.answer = func(e *KnownExpiry, key ExpiryKey, _ string, _ uint64) { e.Withhold(key) }
	}},
	{"only the answer to an owed message ends told", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.answer = func(e *KnownExpiry, key ExpiryKey, streamID string, first uint64) {
			if e.Owes(key) {
				e.Answer(key, streamID, first)
			}
		}
	}},
	{"a search that runs out of time begins again where it began", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
			before := slices.Clone(e.Open)
			defer func() {
				for i, open := range e.Open {
					for _, set := range before {
						if set.AccessFacts.Equal(open.AccessFacts) && set.Told == open.Told {
							e.Open[i].Sequence = set.Sequence
						}
					}
				}
			}()
			return e.EndSearch(search, read)
		}
	}},
	{"a search moves its place before it judges the front", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
			for i := range e.Open {
				for at := range search.sets {
					if search.sets[at].AccessFacts.Equal(e.Open[i].AccessFacts) && search.sets[at].Sequence == e.Open[i].Sequence {
						place := max(e.Open[i].Sequence, read.First-1)
						e.Open[i].Sequence, search.sets[at].Sequence = place, place
					}
				}
			}
			return e.EndSearch(search, read)
		}
	}},
	{"a search goes on behind the filter that is read furthest", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.through = func(first, second uint64) uint64 { return max(first, second) }
	}},
	{"a search does not look again at what it found", orderBounds{}, nil, nil, func(rule *orderRule) {
		rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
			read.Answered = func(uint64) bool { return false }
			return e.EndSearch(search, read)
		}
	}},
	{"an answer after a notice reads an older copy", orderBounds{}, nil, nil, func(rule *orderRule) { rule.tellingReads = false }},
	{"a report has the key of its oldest loss", orderBounds{forbids: 1}, []uint8{orderSetA, orderSetB}, orderBothLeave, func(rule *orderRule) { rule.ownKeys = false }},
	{"a report that is told again keeps what its session may not read", orderBounds{forbids: 1}, []uint8{orderSetA, orderSetB}, orderBothLeave, func(rule *orderRule) {
		rule.report = func(e *KnownExpiry, permits func(ExpiryAccessFacts) bool, key ExpiryKey) (*ExpiryReport, bool) {
			for i, held := range slices.Backward(e.Reports) {
				if e.stands(held, permits) {
					e.Reports = append(slices.Delete(e.Reports, i, i+1), held)
					return &held, false
				}
			}
			return e.Report(permits, key)
		}
	}},
	{"a frame carries a report while its session may read one loss of it", orderBounds{forbids: 1}, []uint8{orderSetA, orderSetB}, orderBothLeave, func(rule *orderRule) {
		rule.carries = func(e *KnownExpiry, key ExpiryKey, permits func(ExpiryAccessFacts) bool) bool {
			return slices.ContainsFunc(e.Reports, func(report ExpiryReport) bool { return report.Key == key && e.stands(report, permits) })
		}
	}},
}

func dropOrderLoss(e *KnownExpiry, key ExpiryKey) *ExpiryCandidate {
	at := slices.IndexFunc(e.Lost, func(lost ExpiryCandidate) bool { return lost.Key() == key })
	if at < 0 {
		return nil
	}
	lost := e.Lost[at]
	e.Lost = slices.Delete(e.Lost, at, at+1)
	for i := range e.Reports {
		e.Reports[i].Losses = slices.DeleteFunc(e.Reports[i].Losses, func(loss ExpiryKey) bool { return loss == key })
	}
	e.Reports = slices.DeleteFunc(e.Reports, func(report ExpiryReport) bool { return len(report.Losses)+len(report.Notices) == 0 })
	return &lost
}

func TestTheWalkThroughAllOrdersNamesOneForEachPartOfTheRuleTakenOut(t *testing.T) {
	t.Parallel()
	for _, control := range orderControls {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			layouts := orderLayouts(2)
			if control.layout != nil {
				layouts = [][]uint8{control.layout}
			}
			states := 0
			for _, layout := range layouts {
				walk := orderWalk{rule: orderRules(), bounds: control.bounds, layout: layout, begun: control.begun, confirms: true}
				control.without(&walk.rule)
				result := walk.all(orderStates)
				states += result.states
				if strings.HasPrefix(result.fault, "UNKNOWN") {
					t.Fatal(result.fault)
				}
				if result.fault != "" {
					t.Logf("with the messages %s, after %d states, %s after:\n%s", walk.messages(), result.states, result.fault, strings.Join(result.order, "\n"))
					return
				}
			}
			t.Fatalf("the walk through %d states names no order for it", states)
		})
	}
}

func orderPassed(messages uint16, then ...orderMove) []orderMove {
	var moves []orderMove
	for sequence := range messages {
		moves = append(moves, orderMove{event: eventStore, arg: sequence + 1})
	}
	return append(append(moves, orderMove{event: eventCycle}, orderMove{event: eventReadPass, arg: 1}), then...)
}

var orderBuildControls = []struct {
	name    string
	bounds  orderBounds
	layout  []uint8
	apart   uint8
	begun   []orderMove
	without func(rule *orderRule)
}{
	{"a search finds only the next message of each set", orderBounds{builds: 1}, []uint8{orderSetA, orderSetA}, 0b10, nil, func(rule *orderRule) {
		rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
			search.others = nil
			return e.EndSearch(search, read)
		}
	}},
	{"a search drops what lies before the place of its set", orderBounds{builds: 1}, []uint8{orderSetA, orderSetA, orderSetA}, 0b110,
		orderPassed(2, orderMove{event: eventWalkCopy}, orderMove{event: eventAnswer, arg: 1}, orderMove{event: eventReadAnswer, arg: 1},
			orderMove{event: eventOtherBuild}, orderMove{event: eventStore, arg: 3}, orderMove{event: eventCycle}, orderMove{event: eventReadPass, arg: 3}),
		func(rule *orderRule) {
			rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
				search.others = slices.DeleteFunc(search.others, func(other ExpiryCandidate) bool {
					return slices.ContainsFunc(search.sets, func(set ExpiryOpenSet) bool { return set.AccessFacts.Equal(other.AccessFacts) })
				})
				return e.EndSearch(search, read)
			}
		}},
	{"the place of an open set does not move back to what another build had covered", orderBounds{builds: 1},
		[]uint8{orderSetA, orderSetA, orderSetA, orderSetA}, 0b1110,
		orderPassed(3, orderMove{event: eventWalkCopy}, orderMove{event: eventAnswer, arg: 1}, orderMove{event: eventReadAnswer, arg: 1},
			orderMove{event: eventOtherBuild}, orderMove{event: eventStore, arg: 4}, orderMove{event: eventCycle}, orderMove{event: eventReadPass, arg: 4},
			orderMove{event: eventAnswer, arg: 4}, orderMove{event: eventReadAnswer, arg: 4}),
		func(rule *orderRule) {
			rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
				before := slices.Clone(e.Open)
				again := e.EndSearch(search, read)
				for i, open := range e.Open {
					for _, set := range before {
						if set.AccessFacts.Equal(open.AccessFacts) {
							e.Open[i].Sequence = max(open.Sequence, set.Sequence)
						}
					}
				}
				return again
			}
		}},
	{"the next message of another build's set counts as this build's", orderBounds{builds: 1}, []uint8{orderSetA, orderSetA, orderSetA}, 0b100,
		orderPassed(3, orderMove{event: eventWalkCopy}, orderMove{event: eventOtherBuild}, orderMove{event: eventAnswer, arg: 1}, orderMove{event: eventReadAnswer, arg: 1}),
		func(rule *orderRule) {
			rule.endSearch = func(e *KnownExpiry, search *ExpirySearch, read ExpiryRead) bool {
				again := e.EndSearch(search, read)
				for i, owed := range e.Owed {
					for _, next := range search.next {
						if next.Key() == owed.Key() {
							e.Owed[i].Build = next.Build
						}
					}
				}
				return again
			}
		}},
	{"an owed message that a second build covers with stays the first build's", orderBounds{builds: 2}, []uint8{orderSetA, orderSetA, orderSetB}, 0b100,
		orderPassed(1, orderMove{event: eventOtherBuild}, orderMove{event: eventStore, arg: 2}, orderMove{event: eventStore, arg: 3}, orderMove{event: eventCycle},
			orderMove{event: eventReadPass, arg: 2}, orderMove{event: eventReadPass, arg: 3}, orderMove{event: eventOtherBuild}),
		func(rule *orderRule) {
			rule.pass = func(e *KnownExpiry, next ExpiryCandidate) {
				before := slices.Clone(e.Owed)
				e.Pass(next)
				for i, owed := range e.Owed {
					for _, held := range before {
						if held.Key() == owed.Key() {
							e.Owed[i].Build = held.Build
						}
					}
				}
			}
		}},
	{"a search finds what another build has recorded as owed", orderBounds{builds: 1}, []uint8{orderSetA, orderSetB}, 0b10, nil,
		func(rule *orderRule) { rule.skipsOwed = false }},
	{"a search looks behind each place, whichever build opened it", orderBounds{restarts: 1, stops: 1}, []uint8{orderSetA, orderSetB}, 0,
		orderPassed(2, orderMove{event: eventReadPass, arg: 2}, orderMove{event: eventAnswer, arg: 2}, orderMove{event: eventReadAnswer, arg: 2}),
		func(rule *orderRule) { rule.marks = false }},
}

func TestTheWalkAcrossBuildsNamesOneForEachPartOfTheRuleTakenOut(t *testing.T) {
	t.Parallel()
	for _, control := range orderBuildControls {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			whole := orderWalk{rule: orderRules(), bounds: control.bounds, layout: control.layout, apart: control.apart, begun: control.begun, confirms: true}
			walk := whole
			control.without(&walk.rule)
			result := walk.all(orderStates)
			if result.fault == "" || strings.HasPrefix(result.fault, "UNKNOWN") {
				t.Fatalf("the walk through %d states names no order for it: %s", result.states, result.fault)
			}
			t.Logf("with the messages %s, after %d states, %s after:\n%s", walk.messages(), result.states, result.fault, strings.Join(result.order, "\n"))
			if kept := whole.all(max(2*result.states, 1000)); kept.fault != "" {
				t.Fatalf("UNKNOWN: the whole rule fails too: after %d states, %s after:\n%s", kept.states, kept.fault, strings.Join(kept.order, "\n"))
			}
		})
	}
}
