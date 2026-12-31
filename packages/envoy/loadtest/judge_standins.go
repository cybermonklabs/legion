package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const measureStandInFormat = "standin.%s.served"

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
	case !served.Alive && served.FromBeforeWarmup != nil:
		all := served.FromBeforeWarmup
		m.Reason = fmt.Sprintf("its count as the window opened is missing; from before the warm-up to the replay's end, the warm-up's calls among them, it holds %d answers, %d requests it refused, %d calls whose caller left before an answer was written and %d messages it failed to publish",
			all.Answered, all.Refused, all.Abandoned, all.FailedPublishes)
		return m
	case !served.Alive:
		m.Reason = "it did not answer at the window's start or end"
		return m
	}
	failedPublishes, fewFailed := served.FailedPublishes, served.fewFailedPublishes()
	if fewFailed {
		failedPublishes = 0
	}
	abandoned := served.Abandoned
	if s.AnswerTime == standInListener {
		abandoned = 0
	}
	var lost []string
	for _, c := range []struct {
		n    int64
		what string
	}{
		{served.Refused, "requests it refused"},
		{abandoned, "calls whose caller left before an answer was written"},
		{failedPublishes, "messages it failed to publish"},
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
		if key == stubChatKey || key == stubGatewayKey {
			m.Gated = false
			m.Reason = "no call reached it in the window, and it answered at both ends, so no reading holds a time or an error of it"
		}
		return m
	}
	answered := float64(served.Answered)
	m.Value, m.State = &answered, measurePass
	m.Reason = fmt.Sprintf("%d answers, no refusal, abandoned call or failed publish", served.Answered)
	if s.AnswerTime == standInListener {
		m.Reason = fmt.Sprintf("%d answers, no refusal; %d callers left while the listener worked", served.Answered, served.Abandoned)
	}
	if fewFailed {
		m.Reason = fmt.Sprintf("%d answers, no refusal or abandoned call; the bus took %d of the %d messages it published, at least %.0f%% of them",
			served.Answered, served.Published, served.Published+served.FailedPublishes, mixUnmeasuredBelow*100)
	}
	return m
}

func (s standInServed) fewFailedPublishes() bool {
	return s.FailedPublishes > 0 && float64(s.Published) >= mixUnmeasuredBelow*float64(s.Published+s.FailedPublishes)
}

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

type answerTimedStandIn struct {
	key, name string
	routes    map[string]string
}

var answerTimedStandIns = []answerTimedStandIn{
	{key: stubFileStoreKey, name: "file-store", routes: stubFileStoreDispatchRoutes},
	{key: stubBrokerKey, name: "secrets-broker", routes: stubBrokerDispatchRoutes},
}

func (s answerTimedStandIn) note(standIns *stepStandIns) string {
	if standIns == nil {
		return ""
	}
	in, ok := (*standIns)[s.key]
	switch {
	case !ok:
		return ""
	case in == nil || in.refusal() != "":
		return fmt.Sprintf("its time includes the %s stand-in's answer, whose answer time stand-ins.json does not state readably", s.name)
	case in.AnswerTime == standInSample:
		return fmt.Sprintf("its time includes the %s stand-in's answer, drawn from a sample of %d answers of production's on %s (%s), p95 %gs",
			s.name, in.Answers, in.Day, in.Source, in.P95Seconds)
	}
	return fmt.Sprintf("its time includes the %s stand-in's answer, the stated fallback of %s (%s)", s.name, in.Latency, in.Why)
}

func (s answerTimedStandIn) calledBy(keep func(map[string]string) bool) bool {
	for route := range s.routes {
		method, pattern, _ := strings.Cut(route, " ")
		if keep(map[string]string{"method": method, "route": pattern}) {
			return true
		}
	}
	return false
}

const standInFallbackFails = "; the fallback alone is at the limit or over it for more of the line's requests than the limit lets pass it, so this failure is not laid to the server"

func (s answerTimedStandIn) fallbackFails(in judgeInput, m measure, keep func(map[string]string) bool) bool {
	quantile := 0.99
	if strings.HasSuffix(m.ID, ".p95") {
		quantile = 0.95
	}
	record := (*in.StandIns)[s.key]
	if !m.Gated || m.State != measureFail || m.Limit == nil || record == nil || record.AnswerTime != standInFallback || record.Served == nil {
		return false
	}
	latency, err := time.ParseDuration(record.Latency)
	if err != nil || latency.Seconds() < *m.Limit {
		return false
	}
	callers := func(ofLine bool) float64 {
		return aggregateHistogram(in.Window.Delta, httpDurationMetric, func(labels map[string]string) bool {
			_, calls := s.routes[labels["method"]+" "+labels["route"]]
			return calls && keep(labels) == ofLine
		}).Count
	}
	all := aggregateHistogram(in.Window.Delta, httpDurationMetric, keep).Count
	return min(callers(true), float64(record.Served.Answered)-callers(false)) > (1-quantile)*all
}

func withStandInAnswers(measures []measure, in judgeInput) []measure {
	for _, s := range answerTimedStandIns {
		note := s.note(in.StandIns)
		if note == "" {
			continue
		}
		for i, m := range measures {
			if m.Unit != unitSeconds || !strings.HasPrefix(m.ID, "route.") && !strings.HasPrefix(m.ID, "family.") {
				continue
			}
			keep := lineSeriesOf(m.ID)
			if keep == nil || !s.calledBy(keep) {
				continue
			}
			measures[i].Reason = joinReasons(m.Reason, note)
			if s.fallbackFails(in, m, keep) {
				measures[i].Gated = false
				measures[i].Reason += standInFallbackFails
			}
		}
	}
	return measures
}
