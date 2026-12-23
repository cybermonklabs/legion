package metrics

import (
	"iter"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

const (
	breakdownPerson = legion.ColumnAwaiting
	breakdownOther  = "other"
)

type breakdownPart struct {
	id     string
	phases []string
}

var breakdownParts = partsOf(legion.Columns)

func partsOf(columns []legion.Column) []breakdownPart {
	parts := make([]breakdownPart, 0, len(columns))
	for _, column := range columns {
		if len(column.Phases) == 0 {
			continue
		}
		phases := make([]string, 0, len(column.Phases))
		for _, phase := range column.Phases {
			if phase == legion.PhaseAdmitted {
				phase = phaseDesign
			}
			phases = append(phases, phase)
		}
		parts = append(parts, breakdownPart{id: column.ID, phases: phases})
	}
	return parts
}

var (
	personClaim   = precedenceIndex(SegmentWaitingOnPerson)
	childrenClaim = precedenceIndex(SegmentWaitingOnChildren)
)

func precedenceIndex(segment Segment) int {
	return slices.IndexFunc(precedence, func(rule segmentRule) bool { return rule.Segment == segment })
}

func (c *computation) issueParts(issue *Issue) map[string]time.Duration {
	view := c.viewOf(issue)
	rest := normalize(c.barSpansOf(issue))
	spent := map[string]time.Duration{}
	take := func(id string, claim []Span) {
		taken := intersect(rest, claim)
		spent[id] += totalOf(taken)
		rest = subtract(rest, taken)
	}
	take(breakdownPerson, view.claims(personClaim))
	rest = subtract(rest, view.claims(childrenClaim))
	for _, part := range breakdownParts {
		take(part.id, phaseSpansOf(view.timeline, part.phases...))
	}
	spent[breakdownOther] += totalOf(rest)
	return spent
}

// IssueFacts is one issue's Legion facts: when it opened and closed, the hours by breakdown part
// (the board's column ids), the work time those hours are shared out of, the review rounds,
// whether the issue is its tree's root, which tree it is in and how deep in it, how long it held
// an admission slot, and the first and last moment of its measured work. Beside them are the
// per-issue parts every Legion measure folds (dispatch://INFRA-2916, R17): the work time with what
// it took out (workedOf), the issue's part of each bar (barPartsOf), its rework (reworkOf), the
// children metric 4 counts for a root, and the two rules of D3 (slotWaitHours and idleByRole).
// One issue with Legion phase work, open or closed, has one of these, whatever its hours are.
type IssueFacts struct {
	OpenedAt time.Time
	ClosedAt *time.Time

	PhaseHours   map[string]float64
	WorkHours    float64
	ReviewRounds int
	Root         bool
	Tree         string

	TreeDepth int

	SlotHours float64

	WorkFirstAt *time.Time
	WorkLastAt  *time.Time

	ParkedHours float64
	QueuedHours float64
	StartedAt   *time.Time
	MergedAt    *time.Time

	Bars map[string]BarPart

	SentBack                          bool
	ImplementingHoursAfterFirstReview float64
	TestingHoursAfterFirstReview      float64

	Children int

	SlotWaitHours float64
	IdleByRole    map[string]float64
}

func (p *Population) factsIssues(wanted map[string]bool) iter.Seq[*Issue] {
	return func(yield func(*Issue) bool) {
		for _, key := range p.Keys {
			if wanted != nil && !wanted[key] {
				continue
			}
			issue := p.Issues[key]
			if issue == nil || !p.hasPhaseWork(issue) {
				continue
			}
			if !yield(issue) {
				return
			}
		}
	}
}

func (c *computation) factsOf(issue *Issue) IssueFacts {
	population, key := c.population, issue.Key
	spent := c.issueParts(issue)
	parts := map[string]float64{}
	for id, here := range spent {
		if hours(here) > 0 {
			parts[id] = hours(here)
		}
	}
	work := c.workedOf(issue)
	rework := c.reworkOf(issue)
	sampled := population.sampledPhases(issue)
	facts := IssueFacts{
		OpenedAt:                          issue.CreatedAt,
		ClosedAt:                          issue.ClosedAt,
		PhaseHours:                        parts,
		WorkHours:                         work.hours,
		ReviewRounds:                      rework.reviewRounds,
		Root:                              c.isRoot(key),
		Tree:                              c.treeRoot(key),
		TreeDepth:                         c.treeDepth(key),
		SlotHours:                         hours(totalOf(population.slotSpans(issue, population.To))),
		ParkedHours:                       work.parked,
		QueuedHours:                       work.queued,
		Bars:                              c.barPartsOf(issue),
		SentBack:                          rework.sentBack,
		ImplementingHoursAfterFirstReview: rework.implementingAfterFirst,
		TestingHoursAfterFirstReview:      rework.testingAfterFirst,
		Children:                          len(issue.Children),
		SlotWaitHours:                     c.slotWaitHours(issue, sampled),
		IdleByRole:                        c.idleByRole(issue, sampled),
	}
	if work.ok {
		started := work.started
		facts.StartedAt, facts.MergedAt = &started, issue.MergedAt
	}
	if bars := normalize(c.barSpansOf(issue)); len(bars) > 0 {
		first, last := bars[0].From, bars[len(bars)-1].To
		facts.WorkFirstAt, facts.WorkLastAt = &first, &last
	}
	return facts
}

// IssueFiling is one issue a Legion session of the population's project filed, as the stored
// filings hold it (dispatch://INFRA-2916, R17): the filing as metric 4 classes it (classify) and
// the filed issue's tree root as it stands now, which is what the roots and children cuts read a
// filing by (InCut). A filed issue the project does not hold is the root of a tree of its own
// here, as metric 4 counts it.
type IssueFiling struct {
	FiledIssue
	Root string
}

// ProjectFilings is every filing the population read (Population.Filed), each classified by the
// rule metric 4 classifies it by, one per filed issue, as the filing rows dispatch://INFRA-5577
// stores hold one per filed issue: a filed issue that somehow carries two `issue.created` events
// by Legion sessions keeps the first, in the order the population read them, so a second row of
// one key in one write cannot fail the whole write. The class and the filer's phase read the
// filer's own issue, so the population must hold that issue's timeline: ReadProject and
// ReadIssues both read the filers of the filings they read.
func ProjectFilings(population *Population) []IssueFiling {
	c := newComputation(population)
	filings := make([]IssueFiling, 0, len(population.Filed))
	seen := make(map[string]bool, len(population.Filed))
	for _, filed := range population.Filed {
		if seen[filed.Key] {
			continue
		}
		seen[filed.Key] = true
		filings = append(filings, IssueFiling{FiledIssue: c.classify(filed), Root: c.treeRoot(filed.Key)})
	}
	return filings
}
