package metrics

import (
	"encoding/json"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// Segment names one way an hour of a phase was spent.
type Segment string

const (
	SegmentWaitingOnPerson Segment = "waiting_on_person"
	SegmentInATurn         Segment = "in_a_turn"
	// SegmentCIWait has no rule in the precedence, since segment 3 is not measured, and holds no
	// hour: it names the CIWait field in its place, which ByName lists among the five.
	SegmentCIWait            Segment = "ci_wait"
	SegmentWaitingOnChildren Segment = "waiting_on_children"
	SegmentIdle              Segment = "idle"
)

// segmentRule is one row of the precedence: a segment and every span of the issue's life in which
// it holds.
type segmentRule struct {
	Segment Segment
	Spans   func(view *issueView) []Span
}

// precedence is the order the split walks, and the only place it is written (the spec's "Rule
// details — Precedence": "The order the phase-time section gives is exact: waiting on a person, in
// a turn, CI wait, waiting on children, idle. Each hour goes to the first that holds."). Each rule
// is one function below; idle is no rule, it is what no rule claimed.
//
// Segment 3, CI wait, keeps its place in that order and has no rule: it is not measured since
// cybermonklabs/legion#2539 took the CI verdict and the required-check mark out of the daemon's
// state, so no source says when a pull request waits on CI (the spec's phase time, segment 3). An
// hour it would have held goes to the next segment that holds — waiting on children, for a root
// while a child works, else idle.
var precedence = []segmentRule{
	{SegmentWaitingOnPerson, waitingOnPersonSpans},
	{SegmentInATurn, inATurnSpans},
	{SegmentWaitingOnChildren, waitingOnChildrenSpans},
}

// Segments is one bar's hours, one field per segment, in the spec's order. CIWait is 0 on every
// bar: segment 3 is not measured (precedence), and the bar keeps the field so its five segments
// keep their places.
type Segments struct {
	WaitingOnPerson   float64 `json:"waiting_on_person"`
	InATurn           float64 `json:"in_a_turn"`
	CIWait            float64 `json:"ci_wait"`
	WaitingOnChildren float64 `json:"waiting_on_children"`
	Idle              float64 `json:"idle"`
}

// segmentsInOrder is the five segments in the spec's order, idle last.
var segmentsInOrder = [...]Segment{SegmentWaitingOnPerson, SegmentInATurn, SegmentCIWait, SegmentWaitingOnChildren, SegmentIdle}

// hoursOf is the field of s that holds segment's hours, nil for a name that is no segment: the one
// table from a segment's name to its field.
func (s *Segments) hoursOf(segment Segment) *float64 {
	switch segment {
	case SegmentWaitingOnPerson:
		return &s.WaitingOnPerson
	case SegmentInATurn:
		return &s.InATurn
	case SegmentCIWait:
		return &s.CIWait
	case SegmentWaitingOnChildren:
		return &s.WaitingOnChildren
	case SegmentIdle:
		return &s.Idle
	}
	return nil
}

// ByName is each of the bar's five segments and its hours, in the spec's order with idle last:
// the names a bar's day part counts its segments under (barCounts), and an items row's
// columns and a phase-time eval's statistics name them by.
func (s Segments) ByName() iter.Seq2[Segment, float64] {
	return func(yield func(Segment, float64) bool) {
		for _, segment := range segmentsInOrder {
			if !yield(segment, *s.hoursOf(segment)) {
				return
			}
		}
	}
}

// add books a segment's time onto the bar.
func (s *Segments) add(segment Segment, spent time.Duration) {
	if field := s.hoursOf(segment); field != nil {
		*field += hours(spent)
	}
}

// total is every segment's hours.
func (s Segments) total() float64 {
	return s.WaitingOnPerson + s.InATurn + s.CIWait + s.WaitingOnChildren + s.Idle
}

// addSegments adds every segment of other.
func (s *Segments) addSegments(other Segments) {
	s.WaitingOnPerson += other.WaitingOnPerson
	s.InATurn += other.InATurn
	s.CIWait += other.CIWait
	s.WaitingOnChildren += other.WaitingOnChildren
	s.Idle += other.Idle
}

// issueView is one issue with everything its segments read: its tree's root and children, its own
// phase timeline and theirs, and the spans each rule claims, computed once.
type issueView struct {
	population *Population
	issue      *Issue
	root       *Issue
	children   []*Issue
	timeline   []PhaseSpan
	childPhase map[string][]PhaseSpan
	// childWorked is each child's own work time, the very spans that child's bars are shared
	// out over, which is all of its timeline the waiting-on-children rule reads.
	childWorked map[string][]Span
	end         time.Time

	claimed []([]Span)
}

// split shares a phase's spans between the segments, each span's time going to the first rule of
// the precedence that holds through it and the rest to idle.
func (v *issueView) split(spans []Span) Segments {
	var segments Segments
	rest := normalize(spans)
	for index, rule := range precedence {
		if len(rest) == 0 {
			break
		}
		taken := intersect(rest, v.claims(index))
		segments.add(rule.Segment, totalOf(taken))
		rest = subtract(rest, taken)
	}
	segments.add(SegmentIdle, totalOf(rest))
	return segments
}

// claims is the spans the rule at index holds through, computed once per issue: a bar asks for
// them once per phase stretch, and a rule that reads the whole tree is not worth recomputing.
func (v *issueView) claims(index int) []Span {
	if v.claimed == nil {
		v.claimed = make([]([]Span), len(precedence))
	}
	if v.claimed[index] == nil {
		v.claimed[index] = normalize(precedence[index].Spans(v))
		if v.claimed[index] == nil {
			v.claimed[index] = []Span{}
		}
	}
	return v.claimed[index]
}

// waitingOnPersonSpans is segment 1: "the daemon recorded the root in `awaiting_person`, or an ask
// a session of the tree opened was on the person's turn (`ask.opened` or `ask.handed_back`, until
// `ask.answered`, `ask.resolved`, or `waitingOn.answeredAt`)".
//
// The recorded half reads the root's phase marks as its timeline does (phaseStretches): a `null`
// phase mark ends no wait, so a root recorded in `awaiting_person` waits on a person on to the
// next mark that carries a phase, or to its end where none follows. A `null` claim mark is another
// field's, and it does end a turn (inATurnSpans).
//
// The ask half is the issue's own `AskTurns` and no other issue's: the spec's "Whose ask counts
// as waiting on a person" is two conditions, "opened **on that issue** by any Legion session of
// the issue's tree", and `keepTreeAsks` has already applied the tree test and attached each turn
// it kept to the issue the ask was opened on. Reading the tree again here would count one child's
// ask for its root and for every sibling. An ask nobody answered stands on the person's turn to
// the issue's end, which its turn's zero To says (Issue.AskTurns).
func waitingOnPersonSpans(view *issueView) []Span {
	var spans []Span
	for stretch := range view.population.phaseStretches(view.root) {
		if stretch.Phase == legion.PhaseAwaitingPerson {
			spans = append(spans, stretch.Span)
		}
	}
	answered := answeredAts(view.root)
	for _, turn := range view.issue.AskTurns {
		if turn.To.IsZero() {
			turn.To = view.end
		}
		if at, found := answeredWithin(answered, turn); found {
			turn.To = at
		}
		spans = append(spans, turn)
	}
	return spans
}

// answeredWithin is the first of answered strictly inside turn, which is where that turn ends.
func answeredWithin(answered []time.Time, turn Span) (time.Time, bool) {
	for _, at := range answered {
		if at.After(turn.From) && at.Before(turn.To) {
			return at, true
		}
	}
	return time.Time{}, false
}

// inATurnSpans is segment 2: "a role of the issue had claim state `working`", which from the daemon
// API's claim-words entry the role's in_turn says in place of its claim state, each role's
// observation holding from its mark to its next (turnReading).
func inATurnSpans(view *issueView) []Span {
	var spans []Span
	for field, marks := range view.issue.Observed {
		if reads := turnReading(field); reads != nil {
			spans = append(spans, markSpans(marks, view.end, reads)...)
		}
	}
	return spans
}

// turnReading is the reading of field by which a mark of it says its role is in a turn, and nil for
// a field that says nothing of a turn: an `in_turn.<role>` mark that reads true, which a daemon at
// or above the API's claim-words entry serves, and a `claim.<role>` mark that reads `working`,
// which a daemon before that entry serves in place of an inTurn (legion.InTurnObserved,
// legion.WorkingObserved). It is the one reading of those fields, which the in-a-turn segment and
// the idle hours by role (idleByRole) both take.
func turnReading(field string) func(value string) bool {
	switch {
	case strings.HasPrefix(field, legion.InTurnFieldPrefix):
		return func(value string) bool { return legion.InTurnObserved([]byte(value)) }
	case strings.HasPrefix(field, legion.ClaimFieldPrefix):
		return func(value string) bool { return legion.WorkingObserved([]byte(value)) }
	}
	return nil
}

// waitingOnChildrenSpans is segment 4: "the issue is a root with a child in a phase from planning
// to awaiting merge", each child counted "only during its own work time, as work time to merge
// defines it: not while it is parked, back in the queue, or before its first worker event" (the
// spec's "Rule details — When a child makes its root wait on children"). The work time is the
// child's own bar spans, so a root waits on children through exactly the hours its children's
// bars hold and this package keeps one definition of an issue's work time.
func waitingOnChildrenSpans(view *issueView) []Span {
	if view.root.Key != view.issue.Key {
		return nil
	}
	var spans []Span
	for _, child := range view.children {
		inPhase := phaseSpansOf(view.childPhase[child.Key], childWorkingPhases...)
		spans = append(spans, intersect(inPhase, view.childWorked[child.Key])...)
	}
	return spans
}

// answeredAts are the moments a root's recorded wait named as answered, from the `waitingOn` the
// daemon sent, read for that one field and no other.
func answeredAts(root *Issue) []time.Time {
	var answered []time.Time
	for _, mark := range root.Observed[legion.FieldWaitingOn] {
		var wait struct {
			AnsweredAt string `json:"answeredAt"`
		}
		if err := json.Unmarshal([]byte(mark.Value), &wait); err != nil || wait.AnsweredAt == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, wait.AnsweredAt)
		if err != nil {
			continue
		}
		answered = append(answered, at)
	}
	slices.SortFunc(answered, func(a, b time.Time) int { return a.Compare(b) })
	return answered
}
