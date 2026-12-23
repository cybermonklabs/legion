package independent

import (
	"slices"
	"time"
)

// The six measures, by the slugs the eval routes name them by.
const (
	SlugWorkTime  = "legion-work-time"
	SlugPhaseTime = "legion-phase-time"
	SlugIdleTime  = "legion-idle-time"
	SlugSlotWait  = "legion-slot-wait"
	SlugRework    = "legion-rework"
	SlugSplitting = "legion-splitting"
)

// Slugs is the six measures in the order a reading states them.
var Slugs = []string{SlugWorkTime, SlugPhaseTime, SlugIdleTime, SlugSlotWait, SlugRework, SlugSplitting}

// The three cuts of every measure: every finished issue, the issues that are their own tree's
// root, and the rest.
const (
	CutAll      = "all"
	CutRoots    = "roots"
	CutChildren = "children"
)

// Cuts is the three cuts in the order a reading states them.
var Cuts = []string{CutAll, CutRoots, CutChildren}

// SeriesName is a series of a measure in one cut, as the eval routes name it: the series itself
// for the all cut, `<series>:roots` and `<series>:children` for the other two.
func SeriesName(series, cut string) string {
	if cut == CutAll {
		return series
	}
	return series + ":" + cut
}

func inCut(cut string, root bool) bool {
	switch cut {
	case CutRoots:
		return root
	case CutChildren:
		return !root
	}
	return true
}

// Statistics is one series' figures over the window, by the names the eval routes give them; a
// figure with no value is nil, which the routes answer as null.
type Statistics map[string]*float64

// CutValues is one measure in one cut: how many finished issues of the window the cut holds, each
// series of the measure in the cut by its name (SeriesName), and the series of the cut no day can
// hold input of (Unheld), which read no data and name no first day.
type CutValues struct {
	Cut    string                `json:"cut"`
	Issues int                   `json:"issues"`
	Series map[string]Statistics `json:"series"`
	Unheld []string              `json:"unheld"`
}

// Measure is one measure over the window: its first input day (DataSince, a UTC date, nil where it
// has none), whether it reads "no data" over the window, and its three cuts.
type Measure struct {
	Slug      string      `json:"slug"`
	DataSince *string     `json:"data_since"`
	NoData    bool        `json:"no_data"`
	Cuts      []CutValues `json:"cuts"`
}

var rootFigures = []string{"roots", "hours_with_children", "hours_without_children"}

func sampleStatistics(samples []float64, sumName string) Statistics {
	stats := Statistics{"n": figure(float64(len(samples))), "median": nil, "p90": nil}
	if sumName != "" {
		sum := 0.0
		for _, value := range samples {
			sum += value
		}
		stats[sumName] = figure(sum)
	}
	if len(samples) > 0 {
		sorted := slices.Sorted(slices.Values(samples))
		stats["median"], stats["p90"] = figure(quantile(sorted, 0.5)), figure(quantile(sorted, 0.9))
	}
	return stats
}

func quantile(sorted []float64, q float64) float64 {
	rank := float64(float64(len(sorted)-1) * q)
	below := int(rank)
	if below+1 >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	return sorted[below] + float64((sorted[below+1]-sorted[below])*(rank-float64(below)))
}

func figure(value float64) *float64 {
	held := rounded(value)
	return &held
}

func share(numerator, denominator float64) *float64 {
	if denominator == 0 {
		return nil
	}
	return figure(numerator / denominator)
}

type measuring struct {
	window      Window
	finished    []values
	filed       []classified
	closes      []time.Time
	firstFiling *time.Time
	firstClaim  *time.Time
	firstSlot   *time.Time
}

type classified struct {
	class string
	root  bool
}

func (m measuring) measures() []Measure {
	answer := make([]Measure, 0, len(Slugs))
	for _, slug := range Slugs {
		measure := Measure{Slug: slug}
		since := m.dataSince(slug)
		if since != nil {
			measure.DataSince = new(since.Format(time.DateOnly))
		}
		measure.NoData = since == nil || m.window.From.Before(*since)
		for _, cut := range Cuts {
			stated := CutValues{Cut: cut, Series: map[string]Statistics{}}
			var finished []values
			for _, one := range m.finished {
				if inCut(cut, one.root) {
					finished = append(finished, one)
				}
			}
			stated.Issues = len(finished)
			for series, stats := range m.series(slug, cut, finished) {
				if measure.NoData {
					for name := range stats {
						stats[name] = nil
					}
				}
				stated.Series[SeriesName(series, cut)] = stats
			}
			if slug == SlugSplitting && cut == CutChildren {
				for _, figure := range rootFigures {
					stated.Unheld = append(stated.Unheld, SeriesName(figure, cut))
				}
			}
			measure.Cuts = append(measure.Cuts, stated)
		}
		answer = append(answer, measure)
	}
	return answer
}

func (m measuring) dataSince(slug string) *time.Time {
	var begins *time.Time
	switch slug {
	case SlugIdleTime:
		if m.firstClaim == nil {
			return nil
		}
		begins = new(nextMidnight(*m.firstClaim))
	case SlugSlotWait:
		if m.firstSlot == nil {
			return nil
		}
		begins = new(nextMidnight(*m.firstSlot))
	}
	var first *time.Time
	for _, closed := range m.closes {
		if begins == nil || !closed.Before(*begins) {
			first = new(dayOf(closed))
			break
		}
	}
	if slug == SlugSplitting && m.firstFiling != nil {
		if day := dayOf(*m.firstFiling); first == nil || day.Before(*first) {
			first = &day
		}
	}
	return first
}

func (m measuring) series(slug, cut string, finished []values) map[string]Statistics {
	switch slug {
	case SlugWorkTime:
		var hours []float64
		for _, one := range finished {
			if one.started {
				hours = append(hours, one.workHours)
			}
		}
		return map[string]Statistics{"hours": sampleStatistics(hours, "")}
	case SlugPhaseTime:
		return phaseTime(finished)
	case SlugIdleTime:
		answer := map[string]Statistics{}
		for _, one := range bars {
			if one.role == noRole {
				continue
			}
			hours := make([]float64, 0, len(finished))
			for _, issue := range finished {
				hours = append(hours, issue.idle[one.role])
			}
			answer[one.role] = sampleStatistics(hours, "hours")
		}
		return answer
	case SlugSlotWait:
		hours := make([]float64, 0, len(finished))
		for _, one := range finished {
			hours = append(hours, one.slotWait)
		}
		return map[string]Statistics{"hours": sampleStatistics(hours, "hours")}
	case SlugRework:
		rounds := make([]float64, 0, len(finished))
		after := make([]float64, 0, len(finished))
		sent := 0.0
		for _, one := range finished {
			rounds = append(rounds, float64(one.reviewRounds))
			after = append(after, one.afterFirstReview)
			if one.sentBack {
				sent++
			}
		}
		issues := float64(len(finished))
		return map[string]Statistics{
			"review_rounds":            sampleStatistics(rounds, ""),
			"sent_back":                {"sent_back": figure(sent), "n": figure(issues), "share": share(sent, issues)},
			"hours_after_first_review": sampleStatistics(after, "hours"),
		}
	case SlugSplitting:
		return m.splitting(cut, finished)
	}
	return nil
}

func phaseTime(finished []values) map[string]Statistics {
	answer := map[string]Statistics{}
	whole, idle := 0.0, 0.0
	for _, one := range bars {
		perIssue := make([]float64, 0, len(finished))
		var segments [segmentCount]float64
		holding := 0
		for _, issue := range finished {
			part := issue.bars[one.role]
			perIssue = append(perIssue, part.hours())
			if !part.holds {
				continue
			}
			holding++
			for segment, hours := range part.segments {
				segments[segment] += hours
			}
		}
		stats := sampleStatistics(perIssue, "")
		stats["median_per_issue"] = stats["median"]
		delete(stats, "median")
		delete(stats, "p90")
		stats["issues"] = figure(float64(holding))
		total := 0.0
		for segment, hours := range segments {
			stats[segmentNames[segment]] = figure(hours)
			total += rounded(hours)
		}
		stats["hours"] = figure(total)
		whole += rounded(total)
		idle += rounded(segments[segmentIdle])
		answer[one.role] = stats
	}
	idleShare := share(idle, whole)
	for _, stats := range answer {
		stats["idle_share"] = idleShare
	}
	return answer
}

func (m measuring) splitting(cut string, finished []values) map[string]Statistics {
	answer := map[string]Statistics{}
	for _, class := range classes {
		count := 0.0
		for _, one := range m.filed {
			if one.class == class && inCut(cut, one.root) {
				count++
			}
		}
		answer["filed:"+class] = Statistics{"issues": figure(count)}
	}
	answer["finished"] = Statistics{"issues": figure(float64(len(finished)))}
	if cut == CutChildren {
		answer["roots"] = Statistics{"issues": nil, "children": nil, "children_per_root": nil}
		answer["hours_with_children"] = Statistics{"n": nil, "median": nil, "p90": nil}
		answer["hours_without_children"] = Statistics{"n": nil, "median": nil, "p90": nil}
		return answer
	}
	roots, children := 0.0, 0.0
	var with, without []float64
	for _, one := range m.finished {
		if !one.root {
			continue
		}
		roots++
		children += float64(one.children)
		if !one.started {
			continue
		}
		if one.children > 0 {
			with = append(with, one.workHours)
		} else {
			without = append(without, one.workHours)
		}
	}
	answer["roots"] = Statistics{"issues": figure(roots), "children": figure(children), "children_per_root": share(children, roots)}
	answer["hours_with_children"] = sampleStatistics(with, "")
	answer["hours_without_children"] = sampleStatistics(without, "")
	return answer
}

func dayOf(at time.Time) time.Time {
	at = at.UTC()
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
}

func nextMidnight(at time.Time) time.Time {
	day := dayOf(at)
	if day.Before(at) {
		day = day.AddDate(0, 0, 1)
	}
	return day
}
