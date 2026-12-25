package envoyload

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// loadShortfall is how far below its schedule an axis may be sent and still be that load: the
// share by which h-v-profiles lets an offered axis differ from its profile.
const loadShortfall = 0.2

// An axisLoad is what one action adds to an axis of the profile: one registration and the topics
// it names, or one message of its family and its recipients of each kind.
type axisLoad struct {
	axis string
	n    float64
}

func registrationLoad(registration ProfileRegistration) []axisLoad {
	return []axisLoad{{"registrations_per_s", 1}, {"topics_per_session", float64(registration.Topics)}}
}

func messageLoad(message ProfileMessage) []axisLoad {
	load := []axisLoad{{"stored_per_s_by_family/" + message.Family, 1}, {"burst", 1}}
	for _, group := range message.Recipients {
		if len(group.IDs) == 0 {
			continue
		}
		load = append(load, axisLoad{"recipients_per_message_by_kind/" + group.Kind, float64(len(group.IDs))})
		if group.Kind == RecipientRole || group.Kind == "role_holder" {
			load = append(load, axisLoad{"role_sends_per_s", float64(len(group.IDs))})
		}
	}
	return load
}

// LoadCounts is what a step's schedule planned for an axis over the steady window and what the
// harness sent in it, each a total: actions, topics, recipients, sessions or roles.
type LoadCounts struct {
	Planned float64 `json:"planned"`
	Sent    float64 `json:"sent"`
}

func (c LoadCounts) short() bool { return c.Sent < c.Planned*(1-loadShortfall) }

// StepLoad is how a step kept its schedule. Steady holds each axis over the schedule's steady
// window, from the ramp's end to the schedule's, and each service durable's fetches beside them
// (fetches/<durable>). Lag is how late each kind of action began, over the whole schedule, each
// durable's fetches a kind of their own; Waited counts the actions that waited for a free slot
// (bound) and for their turn (turn); NotStarted counts those the schedule ended before. A step with
// an axis in Short sent less of it than its schedule planned by more than loadShortfall, so it is
// no load point: what it measured is not that load's.
type StepLoad struct {
	LoadPoint  bool                      `json:"load_point"`
	Short      []string                  `json:"short"`
	Steady     map[string]LoadCounts     `json:"steady"`
	Lag        map[string]LatencySummary `json:"lag"`
	Waited     map[string]int            `json:"waited"`
	NotStarted int                       `json:"not_started"`
}

const (
	waitedForBound = "bound"
	waitedForTurn  = "turn"
)

// stepLoad sums how a step's load kept its schedule, whose steady window is [ramp, end) from its
// start. gauges holds the axes a step keeps rather than sends, its live sessions and held roles.
func stepLoad(kept ScheduleKept, ramp, end time.Duration, gauges map[string]LoadCounts) StepLoad {
	load := StepLoad{Short: []string{}, Steady: maps.Clone(gauges), Lag: map[string]LatencySummary{},
		Waited: map[string]int{waitedForBound: 0, waitedForTurn: 0}}
	if load.Steady == nil {
		load.Steady = map[string]LoadCounts{}
	}
	steady := func(offset time.Duration) bool { return offset >= ramp && offset < end }
	plannedMinutes, sentMinutes := map[time.Duration]float64{}, map[time.Duration]float64{}
	lags := map[string][]float64{}
	for i, action := range kept.actions {
		timing := kept.timings[i]
		sentAt := timing.startedAt.Sub(kept.start)
		sent := !timing.startedAt.IsZero()
		for _, axis := range action.axes {
			if axis.axis == "burst" {
				if steady(action.at) {
					plannedMinutes[(action.at-ramp)/time.Minute] += axis.n
				}
				if sent && steady(sentAt) {
					sentMinutes[(sentAt-ramp)/time.Minute] += axis.n
				}
				continue
			}
			counts := load.Steady[axis.axis]
			if steady(action.at) {
				counts.Planned += axis.n
			}
			if sent && steady(sentAt) {
				counts.Sent += axis.n
			}
			if counts != (LoadCounts{}) {
				load.Steady[axis.axis] = counts
			}
		}
		if !sent {
			load.NotStarted++
			continue
		}
		lags[action.kind] = append(lags[action.kind], float64(timing.lag)/float64(time.Millisecond))
		if timing.waited != "" {
			load.Waited[timing.waited]++
		}
	}
	if len(plannedMinutes) > 0 {
		busiest := LoadCounts{Planned: slices.Max(slices.Collect(maps.Values(plannedMinutes)))}
		if len(sentMinutes) > 0 {
			busiest.Sent = slices.Max(slices.Collect(maps.Values(sentMinutes)))
		}
		load.Steady["burst"] = busiest
	}
	for kind, ms := range lags {
		load.Lag[kind] = latencySummary(ms)
	}
	load.Short = append(load.Short, load.shortAxes()...)
	load.LoadPoint = len(load.Short) == 0
	return load
}

func (l StepLoad) shortAxes() []string {
	var short []string
	for _, axis := range slices.Sorted(maps.Keys(l.Steady)) {
		if l.Steady[axis].short() {
			short = append(short, axis)
		}
	}
	return short
}

// shortfall says how far below its schedule a step's load is, "" for a load point.
func (l StepLoad) shortfall() string {
	short := l.shortAxes()
	said := make([]string, len(short))
	for i, axis := range short {
		said[i] = fmt.Sprintf("%s %g of %g planned", axis, l.Steady[axis].Sent, l.Steady[axis].Planned)
	}
	return strings.Join(said, ", ")
}
