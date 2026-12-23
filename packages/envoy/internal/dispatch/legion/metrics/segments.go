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

type segmentRule struct {
	Segment Segment
	Spans   func(view *issueView) []Span
}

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

var segmentsInOrder = [...]Segment{SegmentWaitingOnPerson, SegmentInATurn, SegmentCIWait, SegmentWaitingOnChildren, SegmentIdle}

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

func (s *Segments) add(segment Segment, spent time.Duration) {
	if field := s.hoursOf(segment); field != nil {
		*field += hours(spent)
	}
}

func (s Segments) total() float64 {
	return s.WaitingOnPerson + s.InATurn + s.CIWait + s.WaitingOnChildren + s.Idle
}

func (s *Segments) addSegments(other Segments) {
	s.WaitingOnPerson += other.WaitingOnPerson
	s.InATurn += other.InATurn
	s.CIWait += other.CIWait
	s.WaitingOnChildren += other.WaitingOnChildren
	s.Idle += other.Idle
}

type issueView struct {
	population  *Population
	issue       *Issue
	root        *Issue
	children    []*Issue
	timeline    []PhaseSpan
	childPhase  map[string][]PhaseSpan
	childWorked map[string][]Span
	end         time.Time

	claimed []([]Span)
}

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

func answeredWithin(answered []time.Time, turn Span) (time.Time, bool) {
	for _, at := range answered {
		if at.After(turn.From) && at.Before(turn.To) {
			return at, true
		}
	}
	return time.Time{}, false
}

func inATurnSpans(view *issueView) []Span {
	var spans []Span
	for field, marks := range view.issue.Observed {
		if !strings.HasPrefix(field, legion.ClaimFieldPrefix) {
			continue
		}
		spans = append(spans, markSpans(marks, view.end, claimWorking)...)
	}
	return spans
}

func claimWorking(value string) bool {
	return legion.JSONString([]byte(value)) == "working"
}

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
