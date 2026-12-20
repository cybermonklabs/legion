package runner

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// BrowserRowFaults is ci-ok's browser row accounting over one run's records, as
// packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts (targetRowFaults) and
// packages/dispatch/e2e/leg-rows.ts (legRowFaults) make it: each expected browser target left
// exactly one record with the files it owes, each record is of an expected target, and each lane's
// shard targets ran each row of their selection exactly once. No fault and no expected target is
// a pass. The comparison reads both sides with it, so a row missing from either side's outputs is
// a fault on that side.
func BrowserRowFaults(expected []BrowserTarget, records []BrowserRecord) []string {
	var faults []string
	byLabel := map[string][]BrowserRecord{}
	for _, r := range records {
		byLabel[canonicalLabel(r.Label)] = append(byLabel[canonicalLabel(r.Label)], r)
	}
	expectedLabels := map[string]bool{}
	for _, t := range expected {
		expectedLabels[canonicalLabel(t.Label)] = true
	}
	var recorded []string
	for label := range byLabel {
		recorded = append(recorded, label)
	}
	slices.Sort(recorded)
	for _, label := range recorded {
		if !expectedLabels[label] {
			faults = append(faults, fmt.Sprintf("%s left a record but is no browser target this run selected", label))
		}
	}
	type tally struct {
		owed int
		legs []legRows
	}
	lanes := map[string]*tally{}
	for _, t := range expected {
		label := canonicalLabel(t.Label)
		var lane *tally
		if t.Project == "" {
			if lanes[t.Lane] == nil {
				lanes[t.Lane] = &tally{}
			}
			lane = lanes[t.Lane]
			lane.owed++
		}
		theirs := byLabel[label]
		if len(theirs) == 0 {
			faults = append(faults, fmt.Sprintf("%s left no record in any leg, so nothing shows that it ran", shownTarget(t)))
			continue
		}
		if len(theirs) > 1 {
			faults = append(faults, fmt.Sprintf("%s left %d records, so it ran in more than one leg", shownTarget(t), len(theirs)))
			continue
		}
		outputs := theirs[0].Outputs
		blob, count, seconds, leg := owedFiles(t)
		wanted := []string{blob, count}
		if leg != "" {
			wanted = append(wanted, seconds, "rows/"+leg+".selection.jsonl", "rows/"+leg+".ran.jsonl")
		}
		var absent []string
		for _, file := range wanted {
			if _, ok := outputs[file]; !ok {
				absent = append(absent, file)
			}
		}
		if len(absent) > 0 {
			faults = append(faults, fmt.Sprintf("%s owes %s in its outputs, missing", shownTarget(t), strings.Join(absent, ", ")))
			continue
		}
		if !wholeNumber.MatchString(strings.TrimSpace(outputs[count])) {
			faults = append(faults, fmt.Sprintf("%s wrote the row count %q, not a whole number", shownTarget(t), strings.TrimSpace(outputs[count])))
			continue
		}
		if leg != "" {
			if !wholeNumber.MatchString(strings.TrimSpace(outputs[seconds])) {
				faults = append(faults, fmt.Sprintf("%s wrote the seconds %q, not a whole number", shownTarget(t), strings.TrimSpace(outputs[seconds])))
				continue
			}
			lane.legs = append(lane.legs, legRows{
				leg:       leg,
				selection: lines(outputs["rows/"+leg+".selection.jsonl"]),
				ran:       lines(outputs["rows/"+leg+".ran.jsonl"]),
			})
		}
	}
	var laneNames []string
	for name := range lanes {
		laneNames = append(laneNames, name)
	}
	slices.Sort(laneNames)
	for _, name := range laneNames {
		lane := lanes[name]
		if len(lane.legs) != lane.owed {
			continue
		}
		for _, fault := range legRowFaults(lane.legs) {
			faults = append(faults, "lane "+name+": "+fault)
		}
	}
	return faults
}

var wholeNumber = regexp.MustCompile(`^[0-9]+$`)

type legRows struct {
	leg       string
	selection []string
	ran       []string
}

func owedFiles(t BrowserTarget) (blob, count, seconds, leg string) {
	if t.Project != "" {
		return "blob-report/report-alone-" + t.Project + ".zip", "rows/alone-" + t.Project + ".txt", "", ""
	}
	leg = fmt.Sprintf("%s-shard-%d", t.Lane, t.Shard)
	return "blob-report/report-" + leg + ".zip", "rows/" + leg + ".txt", "rows/" + leg + ".seconds", leg
}

func shownTarget(t BrowserTarget) string {
	if t.Project != "" {
		return fmt.Sprintf("%s (project %s)", canonicalLabel(t.Label), t.Project)
	}
	return fmt.Sprintf("%s (lane %s, shard %d)", canonicalLabel(t.Label), t.Lane, t.Shard)
}

func lines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// legRowFaults is leg-rows.ts's legRowFaults: legs whose selections share a row are one group,
// and in each group every leg read the same selection and each of its rows ran on exactly one leg.
func legRowFaults(legs []legRows) []string {
	if len(legs) == 0 {
		return []string{"no shard leg's row lists were read, so no row can be said to have run"}
	}
	parent := make([]int, len(legs))
	for i := range parent {
		parent[i] = i
	}
	root := func(i int) int {
		for parent[i] != i {
			i = parent[i]
		}
		return i
	}
	firstLeg := map[string]int{}
	for i, leg := range legs {
		for _, row := range leg.selection {
			if earlier, ok := firstLeg[row]; ok {
				parent[root(i)] = root(earlier)
			} else {
				firstLeg[row] = i
			}
		}
	}
	var order []int
	groups := map[int][]legRows{}
	for i, leg := range legs {
		key := root(i)
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], leg)
	}
	var faults []string
	for _, key := range order {
		faults = append(faults, groupFaults(groups[key])...)
	}
	return faults
}

func groupFaults(legs []legRows) []string {
	var faults []string
	selection := map[string]bool{}
	for _, row := range legs[0].selection {
		selection[row] = true
	}
	for _, leg := range legs[1:] {
		theirs := map[string]bool{}
		for _, row := range leg.selection {
			theirs[row] = true
		}
		var onlyTheirs, onlyFirst []string
		for row := range theirs {
			if !selection[row] {
				onlyTheirs = append(onlyTheirs, row)
			}
		}
		for row := range selection {
			if !theirs[row] {
				onlyFirst = append(onlyFirst, row)
			}
		}
		if len(onlyTheirs) > 0 || len(onlyFirst) > 0 {
			slices.Sort(onlyTheirs)
			slices.Sort(onlyFirst)
			faults = append(faults, fmt.Sprintf("%s and %s placed different selections: only %s's holds %v, only %s's holds %v",
				leg.leg, legs[0].leg, leg.leg, onlyTheirs, legs[0].leg, onlyFirst))
		}
	}
	ranOn := map[string][]string{}
	for _, leg := range legs {
		for _, row := range leg.ran {
			ranOn[row] = append(ranOn[row], leg.leg)
		}
	}
	var onNoLeg, repeated, outside []string
	for row := range selection {
		if _, ok := ranOn[row]; !ok {
			onNoLeg = append(onNoLeg, row)
		}
	}
	for row, on := range ranOn {
		if len(on) > 1 {
			repeated = append(repeated, fmt.Sprintf("%s (on %s)", row, strings.Join(on, ", ")))
		}
		if !selection[row] {
			outside = append(outside, row)
		}
	}
	slices.Sort(onNoLeg)
	slices.Sort(repeated)
	slices.Sort(outside)
	if len(onNoLeg) > 0 {
		faults = append(faults, fmt.Sprintf("%d rows of the selection ran on no leg: %s", len(onNoLeg), strings.Join(onNoLeg, "; ")))
	}
	if len(repeated) > 0 {
		faults = append(faults, fmt.Sprintf("%d rows ran more than once: %s", len(repeated), strings.Join(repeated, "; ")))
	}
	if len(outside) > 0 {
		faults = append(faults, fmt.Sprintf("%d rows ran that the selection does not hold: %s", len(outside), strings.Join(outside, "; ")))
	}
	return faults
}
