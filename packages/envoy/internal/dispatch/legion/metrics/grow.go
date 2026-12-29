package metrics

import (
	"maps"
	"strings"
	"time"
)

type Growth map[string]float64

const (
	growthWorkHours      = "work_hours"
	growthSlotHours      = "slot_hours"
	growthParkedHours    = "backlog_or_icebox_hours"
	growthQueuedHours    = "queued_hours"
	growthSlotWaitHours  = "slot_wait_hours"
	growthImplementing   = "implementing_hours_after_first_review"
	growthTesting        = "testing_hours_after_first_review"
	growthWorkFirstAt    = "work_first_at"
	growthWorkLastAt     = "work_last_at"
	growthPhasePrefix    = "phase_hours."
	growthBarPrefix      = "bars."
	growthBarHours       = "hours"
	growthSegmentsPrefix = "segments."
	growthIdlePrefix     = "idle_by_role."
)

type GrowthRates struct {
	HoursByPhase map[string]float64
	WorkHours    float64
	SlotHours    float64
	WorkLastAt   float64
}

func (r GrowthRates) Grows() bool {
	return r.WorkHours != 0 || r.SlotHours != 0 || r.WorkLastAt != 0 || len(r.HoursByPhase) != 0
}

func (g Growth) Rates() GrowthRates {
	var rates GrowthRates
	for name, rate := range g {
		if rate == 0 {
			continue
		}
		switch name {
		case growthWorkHours:
			rates.WorkHours = rate
		case growthSlotHours:
			rates.SlotHours = rate
		case growthWorkLastAt:
			rates.WorkLastAt = rate
		default:
			if column, phase := strings.CutPrefix(name, growthPhasePrefix); phase {
				if rates.HoursByPhase == nil {
					rates.HoursByPhase = map[string]float64{}
				}
				rates.HoursByPhase[column] = rate
			}
		}
	}
	return rates
}

type namedHours struct {
	name  string
	field *float64
}

func (f *IssueFacts) scalarHours() [7]namedHours {
	return [7]namedHours{
		{growthWorkHours, &f.WorkHours},
		{growthSlotHours, &f.SlotHours},
		{growthParkedHours, &f.ParkedHours},
		{growthQueuedHours, &f.QueuedHours},
		{growthSlotWaitHours, &f.SlotWaitHours},
		{growthImplementing, &f.ImplementingHoursAfterFirstReview},
		{growthTesting, &f.TestingHoursAfterFirstReview},
	}
}

func (f IssueFacts) hoursFacts() map[string]float64 {
	facts := map[string]float64{}
	for _, scalar := range f.scalarHours() {
		facts[scalar.name] = *scalar.field
	}
	for id, hours := range f.PhaseHours {
		facts[growthPhasePrefix+id] = hours
	}
	for role, bar := range f.Bars {
		facts[growthBarPrefix+role+"."+growthBarHours] = bar.Hours
		for segment, hours := range bar.Segments.ByName() {
			facts[growthBarPrefix+role+"."+growthSegmentsPrefix+string(segment)] = hours
		}
	}
	for role, hours := range f.IdleByRole {
		facts[growthIdlePrefix+role] = hours
	}
	return facts
}

func (f *IssueFacts) workMoment(name string) **time.Time {
	switch name {
	case growthWorkFirstAt:
		return &f.WorkFirstAt
	case growthWorkLastAt:
		return &f.WorkLastAt
	}
	return nil
}

func (f IssueFacts) Grown(growth Growth, elapsed time.Duration) IssueFacts {
	if len(growth) == 0 || elapsed == 0 {
		return f
	}
	hours := elapsed.Hours()
	grown := f
	grown.PhaseHours = maps.Clone(f.PhaseHours)
	grown.Bars = maps.Clone(f.Bars)
	grown.IdleByRole = maps.Clone(f.IdleByRole)
	for name, rate := range growth {
		if at := grown.workMoment(name); at != nil {
			if *at != nil {
				moved := (*at).Add(time.Duration(rate * float64(elapsed)))
				*at = &moved
			}
			continue
		}
		grown.addHours(name, rate*hours)
	}
	return grown
}

func grownValue(value float64) float64 {
	value = round(value)
	if value == 0 {
		return 0
	}
	return value
}

func (f *IssueFacts) addHours(name string, delta float64) {
	for _, scalar := range f.scalarHours() {
		if scalar.name == name {
			*scalar.field = grownValue(*scalar.field + delta)
			return
		}
	}
	if id, phase := strings.CutPrefix(name, growthPhasePrefix); phase {
		if f.PhaseHours == nil {
			return
		}
		if value := grownValue(f.PhaseHours[id] + delta); value > 0 {
			f.PhaseHours[id] = value
		} else {
			delete(f.PhaseHours, id)
		}
		return
	}
	if role, idle := strings.CutPrefix(name, growthIdlePrefix); idle {
		if f.IdleByRole != nil {
			f.IdleByRole[role] = grownValue(f.IdleByRole[role] + delta)
		}
		return
	}
	rest, bar := strings.CutPrefix(name, growthBarPrefix)
	if !bar || f.Bars == nil {
		return
	}
	role, part, _ := strings.Cut(rest, ".")
	held := f.Bars[role]
	field := &held.Hours
	if segment, named := strings.CutPrefix(part, growthSegmentsPrefix); named {
		field = held.Segments.hoursOf(Segment(segment))
	} else if part != growthBarHours {
		field = nil
	}
	if field == nil {
		return
	}
	*field = grownValue(*field + delta)
	f.Bars[role] = held
}
