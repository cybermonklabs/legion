package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// measureStandInFormat is the line of one stand-in the run started, by its key in stand-ins.json:
// standin.chat.served.
const measureStandInFormat = "standin.%s.served"

// standInMeasures is one gated line for each stand-in stand-ins.json names, in the order of their
// keys: none for a step that holds no stand-ins.json, whose stand_ins part says so where the run
// ran it (unwrittenPartLines).
func standInMeasures(in judgeInput) []measure {
	if in.StandIns == nil {
		return nil
	}
	var out []measure
	for _, key := range slices.Sorted(maps.Keys(*in.StandIns)) {
		s := (*in.StandIns)[key]
		if s == nil {
			out = append(out, measure{ID: fmt.Sprintf(measureStandInFormat, key), Unit: unitCount, Gated: true,
				State: measureUnmeasured, Reason: "stand-ins.json holds no readable record for this stand-in"})
			continue
		}
		out = append(out, standInMeasure(key, *s, in))
	}
	return out
}

// A quiet window gives no evidence of how the replacement service answered, even if production's
// day called it rarely, so zero answered calls cannot pass this gate.
func standInMeasure(key string, s standIn, in judgeInput) measure {
	m := measure{ID: fmt.Sprintf(measureStandInFormat, key), Unit: unitCount, Gated: true, State: measureUnmeasured}
	if why := s.refusal(); why != "" {
		m.Reason = "stand-ins.json: " + why
		return m
	}
	if why := standInDayRefusal(s, in.MixDay); why != "" {
		m.Reason = why
		return m
	}
	served := s.Served
	switch {
	case served == nil:
		m.Reason = "the step read nothing it served"
		return m
	case !served.Alive:
		m.Reason = "it did not answer at the window's start or end"
		return m
	}
	var lost []string
	for _, c := range []struct {
		n    int64
		what string
	}{
		{served.Refused, "requests it refused"},
		{served.Abandoned, "calls whose caller left before an answer was written"},
		{served.FailedPublishes, "messages it failed to publish"},
	} {
		if c.n > 0 {
			lost = append(lost, fmt.Sprintf("%d %s", c.n, c.what))
		}
	}
	if len(lost) > 0 {
		m.Reason = fmt.Sprintf("%s, beside %d answers", strings.Join(lost, ", "), served.Answered)
		return m
	}
	if served.Answered == 0 {
		m.Reason = "it served nothing in the window, so no answered call measured the replacement service"
		return m
	}
	answered := float64(served.Answered)
	m.Value, m.State = &answered, measurePass
	m.Reason = fmt.Sprintf("%d answers, no refusal, abandoned call or failed publish", served.Answered)
	return m
}

// standInDayRefusal is why the answer time of a sampled stand-in s is not of the day of the mix the
// run drove, mixDay: its sample's window, or the UTC date of its day where it states none, is
// another; "" where it is that day, and for a fallback, which stands where no record holds the day.
func standInDayRefusal(s standIn, mixDay *reportWindow) string {
	if s.AnswerTime != standInSample {
		return ""
	}
	if mixDay == nil {
		return fmt.Sprintf("the mix the run drove names no day, so its sample of %s is held to none", s.Day)
	}
	from, to, err := standInSampleWindow(s)
	if err != nil {
		return err.Error()
	}
	if from.Equal(mixDay.From) && to.Equal(mixDay.To) {
		return ""
	}
	return fmt.Sprintf("its sample is of %s to %s, not of the mix's day, %s to %s", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339),
		mixDay.From.UTC().Format(time.RFC3339), mixDay.To.UTC().Format(time.RFC3339))
}

// standInSampleWindow is the window of the day a sampled stand-in's answer times come from: the one
// its sample states, else the UTC date of its day.
func standInSampleWindow(s standIn) (time.Time, time.Time, error) {
	if s.From == "" && s.To == "" {
		day, err := time.Parse(time.DateOnly, s.Day)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("its sample's day %q is no date", s.Day)
		}
		return day, day.Add(24 * time.Hour), nil
	}
	from, fromErr := time.Parse(time.RFC3339, s.From)
	to, toErr := time.Parse(time.RFC3339, s.To)
	if fromErr != nil || toErr != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("its sample's window, from %q to %q, is not two RFC 3339 times", s.From, s.To)
	}
	return from, to, nil
}

// fileStoreStandInNote is what a time line over a route that calls the file store says where the
// run's file store is the stand-in: that the time holds the stand-in's answer, with that answer's
// source and time; "" for a run whose stand-ins.json names no file store.
func fileStoreStandInNote(standIns *stepStandIns) string {
	if standIns == nil {
		return ""
	}
	s, ok := (*standIns)[stubFileStoreKey]
	switch {
	case !ok:
		return ""
	case s == nil || s.refusal() != "":
		return "its time includes the file-store stand-in's answer, whose answer time stand-ins.json does not state readably"
	case s.AnswerTime == standInSample:
		return fmt.Sprintf("its time includes the file-store stand-in's answer, drawn from a sample of %d answers of production's on %s (%s), p95 %gs",
			s.Answers, s.Day, s.Source, s.P95Seconds)
	}
	return fmt.Sprintf("its time includes the file-store stand-in's answer, the stated fallback of %s (%s)", s.Latency, s.Why)
}

// withFileStoreStandIn is measures with each time line of a route that calls the file store
// (stubFileStoreDispatchRoutes), and of a family and kind that holds one, saying its time includes
// the stand-in's answer (fileStoreStandInNote), after any reason the line gave. A count or a 5xx
// line holds no time, and a run whose file store is no stand-in has no note.
func withFileStoreStandIn(measures []measure, standIns *stepStandIns) []measure {
	note := fileStoreStandInNote(standIns)
	if note == "" {
		return measures
	}
	for i, m := range measures {
		if m.Unit != unitSeconds || !strings.HasPrefix(m.ID, "route.") && !strings.HasPrefix(m.ID, "family.") {
			continue
		}
		if keep := lineSeriesOf(m.ID); keep != nil && callsFileStore(keep) {
			measures[i].Reason = joinReasons(m.Reason, note)
		}
	}
	return measures
}

// callsFileStore is whether keep, the filter of a line's series, accepts a route that calls the
// file store.
func callsFileStore(keep func(map[string]string) bool) bool {
	for route := range stubFileStoreDispatchRoutes {
		method, pattern, _ := strings.Cut(route, " ")
		if keep(map[string]string{"method": method, "route": pattern}) {
			return true
		}
	}
	return false
}
