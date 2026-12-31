package keys

import (
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/summary"
)

// Group is top-level tests of one binary that share state: each reaches a package-level variable
// of the repository's own modules that the code of some top-level test writes directly (Vars,
// summary.Decl's Writes). The code a test runs is what the walk reaches from the test's own
// function, without what only the initializer of a variable runs. Groups are a report only and
// change no key: the tests of one binary run one after another in one process, so a test can leave
// state that changes another's result, and the full run of main after a merge, which runs all tests
// together, is where that shows.
type Group struct {
	Tests []string `json:"tests"`
	Vars  []Join   `json:"vars"`
}

// Join is a variable that put tests in a group, with the number of top-level tests that reach it.
type Join struct {
	ID    string `json:"id"`
	Tests int    `json:"tests"`
}

// writeThroughMethods adds to the writes of each declaration the variables that its method calls
// write: a call writes the variable it is made on when the method writes through its receiver, or
// calls a method on it that does. A method of code that testkeys does not read writes it unless
// the method leaves it as it found it.
func (g *Graph) writeThroughMethods() {
	mutating := map[string]bool{}
	var callers []*summary.Decl
	for _, d := range g.decls {
		if d.Mutates {
			mutating[d.ID] = true
		} else if len(d.Calls) > 0 {
			callers = append(callers, d)
		}
	}
	for again := true; again; {
		again = false
		for _, d := range callers {
			if mutating[d.ID] {
				continue
			}
			for _, id := range d.Calls {
				if g.methodWrites(mutating, id) {
					mutating[d.ID], again = true, true
					break
				}
			}
		}
	}
	for i, d := range g.decls {
		for _, c := range d.Through {
			if j, ok := g.byID[c.Var]; ok && g.methodWrites(mutating, c.Method) && !slices.Contains(g.writes[i], j) {
				g.writes[i] = append(g.writes[i], j)
			}
		}
	}
}

func (g *Graph) methodWrites(mutating map[string]bool, id string) bool {
	if _, own := g.byID[id]; own {
		return mutating[id]
	}
	return !leavesAsFound(id)
}

// leavesAsFound reports whether a method of code that testkeys does not read leaves the variable
// it is called on as it found it, so that a call of it joins no tests: the locking of a mutex and
// the reading of an atomic. Every other such method is taken to write what it is called on.
func leavesAsFound(method string) bool {
	switch method {
	case "sync.(Mutex).Lock", "sync.(Mutex).Unlock", "sync.(Mutex).TryLock",
		"sync.(RWMutex).Lock", "sync.(RWMutex).Unlock", "sync.(RWMutex).RLock", "sync.(RWMutex).RUnlock",
		"sync.(RWMutex).TryLock", "sync.(RWMutex).TryRLock", "sync.(RWMutex).RLocker":
		return true
	}
	return strings.HasPrefix(method, "sync/atomic.(") && strings.HasSuffix(method, ").Load")
}

// Groups returns the groups of the binary's tests, each with two tests or more.
func (g *Graph) Groups() []Group {
	edges := slices.Clone(g.refs)
	for i, d := range g.decls {
		if d.Kind == "var" && d.Runs {
			edges[i] = nil
		}
	}
	reached := make([]bitset, len(g.tests))
	g.forTests(func(k int) {
		reached[k] = g.newSet()
		g.walk(reached[k], edges, g.tests[k].roots...)
	})
	written := g.newSet()
	for _, r := range reached {
		r.each(func(d int32) {
			for _, v := range g.writes[d] {
				written.add(v)
			}
		})
	}
	byVar := map[int32][]int{}
	written.each(func(v int32) {
		for k := range g.tests {
			if reached[k].has(v) {
				byVar[v] = append(byVar[v], k)
			}
		}
	})
	parent := make([]int, len(g.tests))
	for k := range parent {
		parent[k] = k
	}
	find := func(k int) int {
		for parent[k] != k {
			parent[k] = parent[parent[k]]
			k = parent[k]
		}
		return k
	}
	for _, ks := range byVar {
		for _, k := range ks[1:] {
			parent[find(ks[0])] = find(k)
		}
	}
	members := map[int][]string{}
	for k, t := range g.tests {
		members[find(k)] = append(members[find(k)], t.name)
	}
	var out []Group
	for root, names := range members {
		if len(names) < 2 {
			continue
		}
		grp := Group{Tests: names}
		for v, ks := range byVar {
			if len(ks) > 1 && find(ks[0]) == root {
				grp.Vars = append(grp.Vars, Join{ID: g.decls[v].ID, Tests: len(ks)})
			}
		}
		sort.Strings(grp.Tests)
		sort.Slice(grp.Vars, func(i, j int) bool {
			if grp.Vars[i].Tests != grp.Vars[j].Tests {
				return grp.Vars[i].Tests > grp.Vars[j].Tests
			}
			return grp.Vars[i].ID < grp.Vars[j].ID
		})
		out = append(out, grp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tests[0] < out[j].Tests[0] })
	return out
}
