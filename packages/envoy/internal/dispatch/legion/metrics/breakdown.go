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

type IssueFiling struct {
	FiledIssue
	Root string
}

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
