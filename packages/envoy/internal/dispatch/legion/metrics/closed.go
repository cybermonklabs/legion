package metrics

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

const growthSpan = time.Hour

type ClosedFacts struct {
	IssueFacts
	AsOf   time.Time
	Growth Growth
}

func (c ClosedFacts) FactsAt(moment time.Time) IssueFacts {
	return c.Grown(c.Growth, moment.Sub(c.AsOf))
}

func ProjectFactsClosed(population *Population, wanted map[string]bool) map[string]ClosedFacts {
	base := newComputation(population)
	asOf := map[string]time.Time{}
	byMoment := map[time.Time][]*Issue{}
	for issue := range population.factsIssues(wanted) {
		newest := base.newestInput(issue)
		asOf[issue.Key] = newest
		at := closingMoment(newest)
		byMoment[at] = append(byMoment[at], issue)
	}
	closed := make(map[string]ClosedFacts, len(asOf))
	for at, issues := range byMoment {
		first := newComputation(population.at(at))
		later := newComputation(population.at(at.Add(growthSpan)))
		first.roots, later.roots = base.roots, base.roots
		for _, issue := range issues {
			facts := first.factsOf(issue)
			growth := growthBetween(facts, later.factsOf(issue))
			closed[issue.Key] = ClosedFacts{
				IssueFacts: facts.Grown(growth, asOf[issue.Key].Sub(at)),
				AsOf:       asOf[issue.Key],
				Growth:     growth,
			}
		}
	}
	return closed
}

func closingMoment(asOf time.Time) time.Time {
	return measures.Midnight(asOf).AddDate(0, 0, 1)
}

func growthBetween(first, later IssueFacts) Growth {
	growth := Growth{}
	before, after := first.hoursFacts(), later.hoursFacts()
	for name, value := range after {
		if rate := round((value - before[name]) / growthSpan.Hours()); rate != 0 {
			growth[name] = rate
		}
	}
	for name, value := range before {
		if _, kept := after[name]; !kept && value != 0 {
			growth[name] = round(-value / growthSpan.Hours())
		}
	}
	for _, name := range []string{growthWorkFirstAt, growthWorkLastAt} {
		from, to := *first.workMoment(name), *later.workMoment(name)
		if from == nil || to == nil {
			continue
		}
		if rate := to.Sub(*from).Hours() / growthSpan.Hours(); rate != 0 {
			growth[name] = rate
		}
	}
	return growth
}

func (c *computation) newestInput(issue *Issue) time.Time {
	population := c.population
	end := population.issueEnd(issue)
	var newest time.Time
	take := func(at time.Time) {
		if at.After(newest) {
			newest = at
		}
	}
	read := func(at time.Time) {
		if !at.After(end) {
			take(at)
		}
	}
	take(issue.CreatedAt)
	for _, at := range []*time.Time{issue.ClosedAt, issue.MergedAt} {
		if at != nil {
			take(*at)
		}
	}
	takeWork(issue, take)
	for _, marks := range issue.Observed {
		for _, mark := range marks {
			take(mark.At)
		}
	}
	for _, turn := range issue.AskTurns {
		take(turn.From)
		take(turn.To)
	}
	root := c.rootOf(issue)
	answered := answeredAts(root)
	for _, turn := range issue.AskTurns {
		if turn.To.IsZero() {
			turn.To = end
		}
		if at, found := answeredWithin(answered, turn); found {
			read(at)
		}
	}
	if root.Key == issue.Key {
		for _, key := range issue.Children {
			child := population.Issues[key]
			if child == nil {
				continue
			}
			takeWork(child, read)
			for _, field := range []string{legion.FieldPhase, legion.FieldSlot} {
				for _, mark := range child.Observed[field] {
					read(mark.At)
				}
			}
			if child.ClosedAt != nil {
				read(*child.ClosedAt)
			}
		}
	} else {
		awaiting := false
		for _, mark := range root.Observed[legion.FieldPhase] {
			phase := markedPhase(mark)
			if phase == "" {
				continue
			}
			now := phase == legion.PhaseAwaitingPerson
			if now || awaiting {
				read(mark.At)
			}
			awaiting = now
		}
		if awaiting && root.ClosedAt != nil {
			read(*root.ClosedAt)
		}
	}
	if newest.After(population.To) {
		return population.To
	}
	return newest
}

func takeWork(issue *Issue, take func(time.Time)) {
	for _, at := range issue.FirstRoleEvent {
		take(at)
	}
	for _, handoff := range issue.Handoffs {
		take(handoff.At)
	}
	for _, mark := range issue.StatusMarks {
		take(mark.At)
	}
	for _, run := range issue.Runs {
		take(run.Start)
		if run.End != nil {
			take(*run.End)
		}
	}
}
