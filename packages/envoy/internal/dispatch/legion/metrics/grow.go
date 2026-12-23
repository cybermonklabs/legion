package metrics

import (
	"maps"
	"strings"
	"time"
)

// Growth is how fast each of an issue's facts grows after the moment its facts are closed at, in
// hours an hour, by the fact's name: its IssueFacts field's name in snake case, and for an entry
// of a map the entry's key after a dot (`work_hours`, `phase_hours.implementing`,
// `bars.implementer.hours`, `bars.implementer.segments.idle`, `idle_by_role.reviewer`), the
// constants below, which the stored rows' growth column holds as its keys. The two moments of
// measured work are named `work_first_at` and `work_last_at`, and an entry of 1 for the last is a
// bar still open, whose end runs with the clock. A fact that stands still has no entry, so the
// growth of a closed issue is empty but for a slot it never gave up (SlotHours runs to the
// population's end, not the issue's).
//
// A rate is a whole number wherever the computation measured it: each hours fact is the measure
// of a set of spans or a sum of such measures, and a span still open grows one hour an hour.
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

// GrowthRates is how fast the facts a Legion board entry carries grow after the moment they are
// closed at (the board of a later slice, dispatch://INFRA-5577, answers this type with JSON
// names, converted from it, so the two keep one field list): each column's hours, the work time
// and the slot hours in hours an hour, and how fast the last moment of measured work moves with
// the clock, 1 while a bar is still open and 0 where it stands. HoursByPhase holds a column only
// where its hours grow, and is nil where no column's do.
type GrowthRates struct {
	HoursByPhase map[string]float64
	WorkHours    float64
	SlotHours    float64
	WorkLastAt   float64
}

// Grows is whether any rate of r is not 0: whether any fact a board entry carries moves after the
// moment it is closed at.
func (r GrowthRates) Grows() bool {
	return r.WorkHours != 0 || r.SlotHours != 0 || r.WorkLastAt != 0 || len(r.HoursByPhase) != 0
}

// Rates is g's rates of the facts a Legion board entry carries (GrowthRates). g's other names are
// facts the entry does not carry - the bars, the idle hours by role, the parked, queued and
// slot-wait hours, the hours after the first review - and are left out, as is work_first_at: past
// the moment a row is closed at, the end of a bar still open is the one moment that moves
// (closed.go), so the computation gives the first moment of work no rate. A rate of 0 is left out
// too, as a fact that stands still is, which has no entry in g.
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

// Grown is f elapsed after the moment it was closed at: each fact that grows grown by its rate
// times the hours elapsed, rounded as every number of the computation is, and a bar still open
// ending elapsed later. Every other fact - the counts, the tree, the moments that do not move -
// is f's own. A negative elapsed is a moment before the one f was closed at, which is how the
// computation closes facts it measured later at the moment of the issue's newest input
// (ProjectFactsClosed).
//
// It writes nothing of f: each map it grows is a copy. A map f does not hold (a reader that read
// no bars) stays absent. An hours entry by phase that grows from nothing is added and one that
// falls to nothing is left out, since PhaseHours holds no part without hours; a bar and a role
// hold an entry wherever the computation answered the map at all.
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
