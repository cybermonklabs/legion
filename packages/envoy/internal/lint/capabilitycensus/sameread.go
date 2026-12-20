package capabilitycensus

import (
	"maps"
	"slices"
	"strings"
)

// staleSameRead is the fault of each same-read stop whose later statement's hash is no longer its
// function's, or one of whose earlier reads no longer runs the statement the stop names for it
// (a constant's hash, or the built-statement hash of one built at run time) or is gone, at the
// function: the stop holds only the statements whose reading its reason gives.
func (c *checker) staleSameRead(sameRead map[string]map[string]SameReadStop) []finding {
	var faults []finding
	var code *builtCode
	for _, name := range slices.Sorted(maps.Keys(sameRead)) {
		held, _ := c.rowPins(name)
		fault := func(message string) {
			if named := c.named[name]; len(named) > 0 {
				faults = append(faults, c.findingAt(named[0], checkStop, message))
				return
			}
			faults = append(faults, c.staleAt(name, checkStop, message))
		}
		for _, hash := range slices.Sorted(maps.Keys(sameRead[name])) {
			if !slices.Contains(held, hash) {
				fault("its same-read stop pins the statement " + hash + ", which no read of one row in it runs; its statements hash to " + orNone(held) +
					": read the statement again and pin its hash (capabilitycensus.Stops) where the stop's reason holds for it, or take the stop off")
			}
			for _, earlier := range slices.Sorted(maps.Keys(sameRead[name][hash].Earlier)) {
				statement := sameRead[name][hash].Earlier[earlier]
				if len(c.named[earlier]) == 0 {
					fault("its same-read stop of the statement " + hash + " leans on " + earlier + ", which is gone: name the read the judge now makes first, or take the stop off")
					continue
				}
				if statement == "" {
					continue
				}
				if code == nil {
					code = newBuiltCode(c.prog)
				}
				statements, _ := c.rowPins(earlier)
				for _, n := range c.named[earlier] {
					built, others := code.statements(n)
					for index, each := range built {
						if len(others[index]) == 0 {
							statements = append(statements, each)
						}
					}
				}
				if !slices.Contains(statements, statement) {
					fault("its same-read stop of the statement " + hash + " leans on " + earlier + "'s statement " + statement + ", which " + earlier +
						" no longer runs; its statements hash to " + orNone(statements) +
						": read both statements again and pin the earlier one's hash where the stop's reason holds for it, or take the stop off")
				}
			}
		}
	}
	return faults
}

// sameReadFaults is the fault of each same-read stop whose held read's not-found would reach a
// writer on a route (reader.sameReadBy: the walk runs the function that hands the writer the
// error, and no route stop of the route holds it) while the route's judge reaches none of the
// earlier reads the stop leans on, at the function, once for each route.
func (r *run) sameReadFaults(sameRead map[string]map[string]SameReadStop, reaches map[string]reach) []finding {
	var faults []finding
	for _, route := range slices.Sorted(maps.Keys(r.walks)) {
		reached, judged := reaches[route]
		if !judged {
			continue
		}
		w := r.walks[route]
		for _, n := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
			if len(sameRead[n.name]) == 0 || !slices.ContainsFunc(r.c.sameReadBy[n], func(read answeredRead) bool {
				return (w.visited[read.by] || w.dropped[read.by]) && !slices.Contains(read.cut, route)
			}) {
				continue
			}
			for _, hash := range slices.Sorted(maps.Keys(sameRead[n.name])) {
				earlier := slices.Sorted(maps.Keys(sameRead[n.name][hash].Earlier))
				if slices.ContainsFunc(earlier, func(name string) bool { return reached.judge[name] }) {
					continue
				}
				faults = append(faults, r.c.findingAt(n, checkStop, route+": its same-read stop of the statement "+hash+" leans on "+strings.Join(earlier, " or ")+
					", which the route's judge does not reach: call the earlier read from the judge (declareCapabilityJudge) before the point where "+
					"the handler reads the row again, or take the stop off"))
			}
		}
	}
	return faults
}

// orNone is each of hashes, comma-joined, or "none".
func orNone(hashes []string) string {
	if len(hashes) == 0 {
		return "none"
	}
	return strings.Join(hashes, ", ")
}
