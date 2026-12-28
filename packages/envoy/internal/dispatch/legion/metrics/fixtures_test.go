package metrics

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

var base = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func hour(after float64) time.Time {
	return base.Add(time.Duration(after * float64(time.Hour)))
}

func newIssue(key string) *Issue {
	return &Issue{Key: key, FirstRoleEvent: map[string]time.Time{}, Observed: map[string][]Mark{}}
}

func (i *Issue) under(parent string) *Issue {
	i.Parent = parent
	return i
}

func (i *Issue) openedAt(at time.Time) *Issue {
	i.CreatedAt = at
	return i
}

func (i *Issue) closedAt(at time.Time) *Issue {
	i.ClosedAt = &at
	return i
}

func (i *Issue) worked(role string, at time.Time) *Issue {
	i.FirstRoleEvent[role] = at
	return i
}

func (i *Issue) handedOff(word string, at time.Time) *Issue {
	i.Handoffs = append(i.Handoffs, Handoff{Phase: word, Version: len(i.Handoffs) + 1, At: at})
	return i
}

func (i *Issue) ran(made time.Time, steps ...string) *Issue {
	i.Plans = append(i.Plans, RunPlan{Made: made, Steps: steps})
	return i
}

func (i *Issue) statusAt(at time.Time, status string) *Issue {
	i.StatusMarks = append(i.StatusMarks, Mark{At: at, Value: status})
	return i
}

func (i *Issue) stepRan(role string, start, end time.Time, returned bool) *Issue {
	i.Runs = append(i.Runs, StepRun{Role: role, Start: start, End: &end, Returned: returned})
	return i
}

func (i *Issue) observe(field string, at time.Time, value string) *Issue {
	i.Observed[field] = append(i.Observed[field], Mark{At: at, Value: value})
	return i
}

func (i *Issue) observeString(field string, at time.Time, value string) *Issue {
	return i.observe(field, at, fmt.Sprintf("%q", value))
}

func (i *Issue) asked(from, to time.Time) *Issue {
	i.AskTurns = append(i.AskTurns, Span{From: from, To: to})
	return i
}

func fixture(from, to time.Time, issues ...*Issue) *Population {
	population := &Population{
		Project: "INFRA", From: from, To: to, Issues: map[string]*Issue{},
		reported: map[string]string{}, phaseWork: map[string]struct{}{},
	}
	for _, issue := range issues {
		population.Issues[issue.Key] = issue
		population.Keys = append(population.Keys, issue.Key)
		if len(issue.Observed) > 0 {
			population.reported[issue.Key] = issue.Tree
		}
		if len(issue.FirstRoleEvent) > 0 || len(issue.Handoffs) > 0 {
			population.phaseWork[issue.Key] = struct{}{}
		}
	}
	slices.Sort(population.Keys)
	population.linkTrees()
	return population
}

func factsAt(population *Population, wanted map[string]bool) map[string]IssueFacts {
	c := newComputation(population)
	facts := map[string]IssueFacts{}
	for issue := range population.factsIssues(wanted) {
		facts[issue.Key] = c.factsOf(issue)
	}
	return facts
}

type window struct {
	cut      Scope
	finished []string
	facts    map[string]IssueFacts
	filed    []IssueFiling

	workTimeParts, phaseTimeParts, reworkParts, splittingParts []measures.DayPart
}

func windowOf(population *Population, cut Scope) window {
	w := window{cut: cut, facts: map[string]IssueFacts{}}
	dayOf := func(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }
	closedOn := map[time.Time][]IssueFacts{}
	filedOn := map[time.Time][]IssueFiling{}
	facts := factsAt(population, nil)
	for _, key := range population.Keys {
		issue, held := facts[key]
		if !held || issue.ClosedAt == nil || issue.ClosedAt.Before(population.From) || !issue.ClosedAt.Before(population.To) {
			continue
		}
		w.facts[key] = issue
		closedOn[dayOf(*issue.ClosedAt)] = append(closedOn[dayOf(*issue.ClosedAt)], issue)
		if InCut(cut, issue.Root) {
			w.finished = append(w.finished, key)
		}
	}
	for _, filing := range ProjectFilings(population) {
		filedOn[dayOf(filing.At)] = append(filedOn[dayOf(filing.At)], filing)
		if InCut(cut, filing.Root == filing.Key) {
			w.filed = append(w.filed, filing)
		}
	}
	days := slices.Collect(maps.Keys(closedOn))
	for day := range filedOn {
		if _, closed := closedOn[day]; !closed {
			days = append(days, day)
		}
	}
	slices.SortFunc(days, func(a, b time.Time) int { return a.Compare(b) })
	for _, day := range days {
		if finished := closedOn[day]; len(finished) > 0 {
			w.workTimeParts = append(w.workTimeParts, WorkTimeDay(day, finished)...)
			w.phaseTimeParts = append(w.phaseTimeParts, PhaseTimeDay(day, finished)...)
			w.reworkParts = append(w.reworkParts, ReworkDay(day, finished)...)
		}
		w.splittingParts = append(w.splittingParts, SplittingDay(day, closedOn[day], filedOn[day])...)
	}
	return w
}

// timed is the finished issues of the cut that have a work time, the ones legion-work-time
// counts: an issue with no first worker event has none.
func (w window) timed() []string {
	return slices.DeleteFunc(slices.Clone(w.finished), func(key string) bool { return w.facts[key].StartedAt == nil })
}

func (w window) fact(t *testing.T, key string) IssueFacts {
	t.Helper()
	facts, held := w.facts[key]
	if !held {
		t.Fatalf("no issue %s finished in the window; it finished %v", key, w.finished)
	}
	return facts
}

func (w window) workTime() SampleFold {
	if fold := FoldWorkTime(w.workTimeParts, w.cut); fold != nil {
		return *fold
	}
	return SampleFold{}
}

func (w window) phaseTime(t *testing.T) PhaseTimeFold {
	t.Helper()
	fold := FoldPhaseTime(w.phaseTimeParts, w.cut)
	if fold == nil {
		t.Fatalf("legion-phase-time over the window, cut %s, holds no bar: %d issues finished", w.cut, len(w.finished))
	}
	return *fold
}

func (w window) hoursPerBar(t *testing.T) (map[string]float64, float64) {
	t.Helper()
	hours, whole := map[string]float64{}, 0.0
	for role, bar := range w.phaseTime(t).Bars {
		hours[role] = bar.Hours
		whole += bar.Hours
	}
	return hours, whole
}

func barOf(t *testing.T, w window, role string) BarFold {
	t.Helper()
	bars := w.phaseTime(t).Bars
	bar, held := bars[role]
	if !held {
		t.Fatalf("legion-phase-time has no %s bar: %+v", role, bars)
	}
	return bar
}

func (w window) rework(t *testing.T) ReworkFold {
	t.Helper()
	fold := FoldRework(w.reworkParts, w.cut)
	if fold == nil || fold.ReviewRounds == nil || fold.SentBack == nil {
		t.Fatalf("legion-rework over the window, cut %s, holds no value: %d issues finished", w.cut, len(w.finished))
	}
	return *fold
}

func (w window) splitting(t *testing.T) SplittingFold {
	t.Helper()
	fold := FoldSplitting(w.splittingParts, w.cut)
	if fold == nil {
		t.Fatalf("legion-splitting over the window, cut %s, holds no value", w.cut)
	}
	return *fold
}

type splitWeek struct {
	start time.Time
	fold  SplittingFold
}

func (w window) weeks() []splitWeek {
	return splittingWeeks(w.splittingParts, w.cut)
}

func splittingWeeks(parts []measures.DayPart, cut Scope) []splitWeek {
	byWeek := map[time.Time][]measures.DayPart{}
	for _, part := range parts {
		byWeek[mondayOf(part.Day)] = append(byWeek[mondayOf(part.Day)], part)
	}
	var weeks []splitWeek
	for _, start := range slices.SortedFunc(maps.Keys(byWeek), time.Time.Compare) {
		fold := FoldSplitting(byWeek[start], cut)
		if fold == nil {
			continue
		}
		counted := fold.Finished
		for _, filed := range fold.Filed {
			counted += filed
		}
		if counted > 0 {
			weeks = append(weeks, splitWeek{start: start, fold: *fold})
		}
	}
	return weeks
}

func mondayOf(at time.Time) time.Time {
	day := at.UTC().Truncate(24 * time.Hour)
	return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
}

func (w window) roots(t *testing.T) RootsFold {
	t.Helper()
	fold := FoldSplitting(w.splittingParts, ScopeAll)
	if fold == nil || fold.Roots == nil {
		t.Fatalf("legion-splitting over the window holds no root figures")
	}
	return *fold.Roots
}

func keysOf(filings []IssueFiling) []string {
	keys := make([]string, 0, len(filings))
	for _, filing := range filings {
		keys = append(keys, filing.Key)
	}
	return keys
}

func valueOf(value *float64) float64 {
	if value == nil {
		return -1
	}
	return *value
}

func medianOf(fold *SampleFold) float64 {
	if fold == nil {
		return -1
	}
	return valueOf(fold.Median)
}

func timelineOf(population *Population, issue *Issue) []string {
	spans, _ := population.Phases(issue)
	written := make([]string, 0, len(spans))
	for _, span := range spans {
		phase := span.Phase
		if span.Role != "" {
			phase += ":" + span.Role
		}
		written = append(written, fmt.Sprintf("%s %g-%g",
			phase, span.Span.From.Sub(base).Hours(), span.Span.To.Sub(base).Hours()))
	}
	return written
}
