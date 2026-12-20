package capabilitycensus

import (
	"maps"
	"slices"
	"strings"
)

// staleSameRead is the fault of each same-read stop whose later statement's hash (a constant's,
// or the built-statement hash of one built at run time) is no longer its function's, or one of
// whose earlier reads no longer runs the statement the stop names for it or is gone, at the
// function: the stop holds only the statements whose reading its reason gives. A later statement
// built at run time is held only by the same read function, or by an earlier read whose statement
// the same code builds, since two builders can answer two texts.
func (c *checker) staleSameRead(sameRead map[string]map[string]SameReadStop) []finding {
	var faults []finding
	var code *builtCode
	statementsOf := func(name string) (constant, built, unpinnable []string) {
		if code == nil {
			code = newBuiltCode(c.prog)
		}
		constant = pinHashes(c.rowPins(name))
		for _, n := range c.named[name] {
			hashes, others := code.statements(n)
			for index, each := range hashes {
				if len(others[index]) > 0 {
					unpinnable = append(unpinnable, others[index]...)
					continue
				}
				built = append(built, each)
			}
		}
		return constant, built, unpinnable
	}
	for _, name := range slices.Sorted(maps.Keys(sameRead)) {
		constant, built, unpinnable := statementsOf(name)
		held := append(slices.Clone(constant), built...)
		fault := func(message string) {
			if named := c.named[name]; len(named) > 0 {
				faults = append(faults, c.findingAt(named[0], checkStop, message))
				return
			}
			faults = append(faults, c.staleAt(name, checkStop, message))
		}
		for _, hash := range slices.Sorted(maps.Keys(sameRead[name])) {
			switch {
			case slices.Contains(held, hash):
			case len(unpinnable) > 0:
				fault("its same-read stop " + hash + " cannot pin a statement it builds at run time, whose text takes " + strings.Join(unpinnable, "; ") +
					", which no hash of code holds, and its other statements hash to " + orNone(held) + ": build the text from constants, package-level " +
					"declarations and functions of the module alone, or answer the read from the judge")
			default:
				fault("its same-read stop pins the statement " + hash + ", which no read of one row in it runs; its statements hash to " + orNone(held) +
					": read the statement again and pin its hash (capabilitycensus.Stops) where the stop's reason holds for it, or take the stop off")
			}
			later := slices.Contains(built, hash)
			for _, earlier := range slices.Sorted(maps.Keys(sameRead[name][hash].Earlier)) {
				statement := sameRead[name][hash].Earlier[earlier]
				if len(c.named[earlier]) == 0 {
					fault("its same-read stop of the statement " + hash + " leans on " + earlier + ", which is gone: name the read the judge now makes first, or take the stop off")
					continue
				}
				if later && earlier != name && statement != hash {
					fault("its same-read stop of the statement built at run time as " + hash + " leans on " + earlier + ", which is neither the same read " +
						"function nor a read whose statement the same code builds: name " + name + " itself, or the earlier read's statement by the hash " + hash +
						", where the judge runs it, or take the stop off")
					continue
				}
				if statement == "" {
					continue
				}
				ran, builds, _ := statementsOf(earlier)
				if statements := append(ran, builds...); !slices.Contains(statements, statement) {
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
// error, and no route stop of the route holds it) while none of the earlier reads the stop leans
// on is reached there, at the function, once for each route. An earlier read is reached where the
// route's judge reaches it, or where judgeStep, which runs on every step before the judge (its
// readStepTargets), reaches it and it is the write's own read again: the later read's function
// itself, or a read the stop pins to the later read's statement.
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
				stop := sameRead[n.name][hash]
				earlier := slices.Sorted(maps.Keys(stop.Earlier))
				if slices.ContainsFunc(earlier, func(name string) bool {
					return reached.judge[name] || reached.layers[name] && (name == n.name || stop.Earlier[name] == hash)
				}) {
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
