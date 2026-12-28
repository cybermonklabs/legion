package independent

import (
	"slices"
	"sort"
	"strings"
	"time"
)

type sighting struct {
	phase   string
	holds   bool
	parked  bool
	working map[string]bool
}

func (i *issue) sightingAt(at time.Time) sighting {
	seen := sighting{
		phase:   phaseAt(i.observed[fieldPhase], at),
		holds:   holdsSlotAt(i.observed[fieldPhase], i.observed[fieldSlot], at, true),
		working: map[string]bool{},
	}
	if newest, held := newestAt(i.statusMarks, at); held {
		seen.parked = slices.Contains(parkedStatuses, newest.value)
	}
	for field, marks := range i.observed {
		inTurn := turnMark(field)
		if inTurn == nil {
			continue
		}
		role := strings.TrimPrefix(strings.TrimPrefix(field, fieldClaimPrefix), fieldInTurnPrefix)
		if newest, held := newestAt(marks, at); held && inTurn(newest.value) {
			seen.working[role] = true
		}
	}
	return seen
}

func phaseAt(phases []mark, at time.Time) string {
	seen := recordedBy(phases, at, true)
	for index := len(seen) - 1; index >= 0; index-- {
		if phase := jsonString(seen[index].value); phase != "" {
			return phase
		}
	}
	return ""
}

func holdsSlotAt(phases, slots []mark, at time.Time, through bool) bool {
	phases, slots = recordedBy(phases, at, through), recordedBy(slots, at, through)
	drop := len(phases) - 1
	for drop >= 0 && jsonString(phases[drop].value) != "" {
		drop--
	}
	if drop < 0 {
		return len(slots) > 0 && namesSlot(slots[len(slots)-1].value)
	}
	if drop == len(phases)-1 {
		return holdsSlotAt(phases, slots, phases[drop].at, false)
	}
	back := phases[drop+1].at
	since := slots[sort.Search(len(slots), func(index int) bool { return !slots[index].at.Before(back) }):]
	return len(since) > 0 && namesSlot(since[len(since)-1].value)
}

func namesSlot(value string) bool {
	return value != "" && value != "null"
}

func newestAt(marks []mark, at time.Time) (mark, bool) {
	seen := recordedBy(marks, at, true)
	if len(seen) == 0 {
		return mark{}, false
	}
	return seen[len(seen)-1], true
}

func recordedBy(marks []mark, at time.Time, through bool) []mark {
	return marks[:sort.Search(len(marks), func(index int) bool {
		if through {
			return marks[index].at.After(at)
		}
		return !marks[index].at.Before(at)
	})]
}

func (i *issue) cuts() []time.Time {
	var moments []time.Time
	for field, marks := range i.observed {
		if field != fieldPhase && field != fieldSlot && turnMark(field) == nil {
			continue
		}
		for _, recorded := range marks {
			moments = append(moments, recorded.at)
		}
	}
	for _, recorded := range i.statusMarks {
		moments = append(moments, recorded.at)
	}
	return moments
}

func pieces(from, to time.Time, moments []time.Time) []span {
	if !to.After(from) {
		return nil
	}
	starts := []time.Time{from}
	for _, at := range moments {
		if at.After(from) && at.Before(to) {
			starts = append(starts, at)
		}
	}
	slices.SortFunc(starts, time.Time.Compare)
	starts = slices.CompactFunc(starts, time.Time.Equal)
	cut := make([]span, len(starts))
	for index, start := range starts {
		cut[index] = span{from: start, to: to}
		if index+1 < len(starts) {
			cut[index].to = starts[index+1]
		}
	}
	return cut
}

func (r *reading) slotWait(key string) float64 {
	held := r.population.issues[key]
	var waited time.Duration
	for _, piece := range pieces(held.created, r.population.end(key), held.cuts()) {
		if seen := held.sightingAt(piece.from); seen.phase == phaseAdmitted && !seen.holds && !seen.parked {
			waited += piece.length()
		}
	}
	return waited.Hours()
}

func (r *reading) idleByRole(key string, worked []span) map[string]float64 {
	held := r.population.issues[key]
	moments := held.cuts()
	idle := map[string]time.Duration{}
	for _, stretch := range worked {
		for _, piece := range pieces(stretch.from, stretch.to, moments) {
			seen := held.sightingAt(piece.from)
			if !seen.holds {
				continue
			}
			phase := seen.phase
			if phase == phaseAdmitted {
				phase = phaseDesign
			}
			for _, one := range bars {
				if one.role != noRole && slices.Contains(one.phases, phase) && !seen.working[one.role] {
					idle[one.role] += piece.length()
				}
			}
		}
	}
	hours := make(map[string]float64, len(bars)-1)
	for _, one := range bars {
		if one.role != noRole {
			hours[one.role] = rounded(idle[one.role].Hours())
		}
	}
	return hours
}
