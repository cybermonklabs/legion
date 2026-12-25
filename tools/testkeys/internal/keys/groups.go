package keys

import (
	"runtime"
	"sort"
	"strings"
	"sync"
)

// Group is top-level tests of one binary that share state: each reaches a package-level variable
// of the repository's own modules that the code of some top-level test writes directly (Vars,
// summary.Decl's Writes). The code a test runs is what the walk reaches from the test's own
// declaration, without what the binary's init code reaches; the walk starts with the types that
// init code put in interfaces, so the test's dynamic calls reach their methods. Groups are a
// report only and change no key: the tests of one binary run
// one after another in one process, so a test can leave state that changes another's result, and
// the full run of main after a merge, which runs all tests together, is where that shows.
type Group struct {
	Tests []string `json:"tests"`
	Vars  []Join   `json:"vars"`
}

// Join is a variable that put tests in a group, with the number of top-level tests that reach it.
type Join struct {
	ID    string `json:"id"`
	Tests int    `json:"tests"`
}

func (g *Graph) ownWalk(node testNode) *walk {
	w := g.newWalk()
	copy(w.types, g.baseWalk().types)
	for _, r := range node.roots {
		w.reach(r)
	}
	w.run()
	return w
}

// Groups returns the groups of the binary's top-level tests, each with two tests or more.
func (g *Graph) Groups() []Group {
	var tops []testNode
	for _, t := range g.tests {
		if !strings.Contains(t.name, "/") {
			tops = append(tops, t)
		}
	}
	type reached struct{ vars, writes []int32 }
	states := make([]reached, len(tops))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for k := range next {
				st := &states[k]
				each(g.ownWalk(tops[k]).reached, func(d int32) {
					if g.own[d] && g.decls[d].Kind == "var" {
						st.vars = append(st.vars, d)
					}
					for _, v := range g.writes[d] {
						if g.own[v] {
							st.writes = append(st.writes, v)
						}
					}
				})
			}
		})
	}
	for k := range tops {
		next <- k
	}
	close(next)
	wg.Wait()

	written := map[int32]bool{}
	for _, st := range states {
		for _, v := range st.writes {
			written[v] = true
		}
	}
	byVar := map[int32][]int{}
	for k, st := range states {
		for _, v := range st.vars {
			if written[v] {
				byVar[v] = append(byVar[v], k)
			}
		}
	}
	parent := make([]int, len(tops))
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
	for k, t := range tops {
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
