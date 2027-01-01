// Package groups decides which small processes of a Go test program have to run again. Neighbouring tests share a process. Its record
// is what the process ran, as the program's own functions said it (package flags), and it holds for all of its tests together.
//
// A process is left out only where a run of it was recorded, where the program is built the same way and starts the same way, and
// where everything that ran is the code it was. What the analysis of the source says is used for one thing: to tell what a
// declaration is made of. It never says that something did not run.
package groups

import (
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// Rule is what may differ between two readings of one record.
type Rule struct {
	// StartByUse lets a start-up variable whose first value does nothing else count only for a process in which something
	// that ran uses it. Without it every start-up variable counts for every process.
	StartByUse bool
}

// Program is what a decision needs to know of a test program.
type Program struct {
	// Unknown says why nothing about the program can be trusted.
	Unknown string
	// Build covers the toolchain, its settings and the version of each module.
	Build string
	// Start covers what runs before the first test, in its order, and StartByUse the same without the variables that only
	// their users can see. Of such a variable it has the place alone, where its value can depend on what ran before it.
	Start, StartByUse string
	// Code says of each declaration what it is to a process that ran it.
	Code map[string]string
	// Tests are the functions that run for the name of a test. More than one package of a program can have a test of one name.
	Tests map[string][]string
}

// Record is what one process ran.
type Record struct {
	Tests      map[string][]string `json:"tests"`
	Build      string              `json:"build"`
	Start      string              `json:"start"`
	StartByUse string              `json:"start_by_use"`
	Ran        map[string]string   `json:"ran"`
}

// Of makes a Program of the analysis of its source.
func Of(b *analysis.Binary) (*Program, error) {
	p := &Program{Unknown: b.Unknown, Build: b.Build, Code: make(map[string]string, len(b.Uses)), Tests: map[string][]string{}}
	runs, at := map[string]bool{}, make(map[string]int32, len(b.Uses))
	for i, u := range b.Uses {
		p.Code[u.ID], at[u.ID] = u.Code, int32(i)
		if u.Runs {
			runs[u.ID] = true
		}
	}
	packages := []string{b.Path, b.Path + "_test"}
	for _, test := range b.Tests {
		for _, path := range packages {
			if _, ok := p.Code[path+"."+test]; ok {
				p.Tests[test] = append(p.Tests[test], path+"."+test)
			}
		}
		if len(p.Tests[test]) == 0 {
			return nil, fmt.Errorf("no declaration holds the test %s of %s", test, b.Path)
		}
	}
	order, err := startOrder(b.Starts)
	if err != nil {
		return nil, err
	}
	// A package from outside is in the order by its name alone: what it runs is fixed by its version, which Build covers.
	every, used := []string{"go-start/v1"}, []string{"go-start-by-use/v2"}
	before := reach{b.Uses, map[int32]bool{}}
	for _, s := range order {
		if !s.Own {
			every, used = append(every, s.ID), append(used, s.ID)
			continue
		}
		for _, id := range s.Decls {
			if !runs[id] {
				continue
			}
			delete(runs, id)
			every = append(every, id, p.Code[id])
			switch u := b.Uses[at[id]]; {
			case !u.Quiet:
				used = append(used, id, p.Code[id])
				before.add(at[id])
			case u.Reads || before.seen[at[id]]:
				used = append(used, id)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(runs)) {
		every = append(every, id, p.Code[id])
		if !b.Uses[at[id]].Quiet {
			used = append(used, id, p.Code[id])
		}
	}
	for _, path := range packages {
		if code, ok := p.Code[path+".TestMain"]; ok {
			every, used = append(every, path+".TestMain", code), append(used, path+".TestMain", code)
		}
	}
	p.Start, p.StartByUse = hash(every), hash(used)
	return p, nil
}

// reach holds what start-up code can have used so far. Go gives a variable its value before the code that names it runs, and not before
// code that gets to it through an interface: that finds the variable without its value, or writes it, and its value comes after.
type reach struct {
	uses []analysis.Use
	seen map[int32]bool
}

func (r reach) add(i int32) {
	if r.seen[i] {
		return
	}
	r.seen[i] = true
	for todo := []int32{i}; len(todo) > 0; {
		last := len(todo) - 1
		next := r.uses[todo[last]].Refs
		todo = todo[:last]
		for _, j := range next {
			if !r.seen[j] {
				r.seen[j] = true
				todo = append(todo, j)
			}
		}
	}
}

// Record makes the record of a process that ran these tests, and in which the declarations ran were executed. rests are the
// records of processes that made something which this one used, such as a database that it copied: what they ran counts here too.
func (p *Program) Record(tests, ran []string, rests ...*Record) (*Record, error) {
	if p.Unknown != "" {
		return nil, fmt.Errorf("a run of this program gives no record: %s", p.Unknown)
	}
	r := &Record{Tests: map[string][]string{}, Build: p.Build, Start: p.Start, StartByUse: p.StartByUse, Ran: map[string]string{}}
	for _, other := range rests {
		if other.Build != r.Build || other.Start != r.Start {
			return nil, fmt.Errorf("the record that this one rests on is of another program")
		}
		maps.Copy(r.Ran, other.Ran)
	}
	for _, id := range ran {
		code, ok := p.Code[id]
		if !ok {
			return nil, fmt.Errorf("%s ran, and the analysis of the program does not know it", id)
		}
		r.Ran[id] = code
	}
	for _, test := range tests {
		roots := p.Tests[test]
		if len(roots) == 0 {
			return nil, fmt.Errorf("the program has no test %s", test)
		}
		r.Tests[test] = roots
		for _, id := range roots {
			if _, ok := r.Ran[id]; !ok {
				return nil, fmt.Errorf("the process does not say that it ran %s, so what it says cannot be all of what it ran", id)
			}
		}
	}
	return r, nil
}

// Holds says whether the recorded process need not run again for the program as it is now, and if it has to, why.
func (r *Record) Holds(now *Program, rule Rule) (bool, string) {
	switch {
	case now.Unknown != "":
		return false, "nothing is known of the program: " + now.Unknown
	case r.Build != now.Build:
		return false, "the program is built in another way"
	case !rule.StartByUse && r.Start != now.Start, r.StartByUse != now.StartByUse:
		return false, "what runs before the first test is another code"
	}
	for _, test := range slices.Sorted(maps.Keys(r.Tests)) {
		if !slices.Equal(r.Tests[test], now.Tests[test]) {
			return false, "the program runs other functions for " + test
		}
	}
	for _, id := range slices.Sorted(maps.Keys(r.Ran)) {
		if code, ok := now.Code[id]; !ok {
			return false, id + " ran, and it is gone"
		} else if code != r.Ran[id] {
			return false, id + " ran, and it is another code"
		}
	}
	return true, ""
}

func hash(parts []string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// startOrder puts the packages into the order in which Go's linker starts them: at each step, of the packages whose imports have all
// started, the one whose name sorts first (cmd/link/internal/ld/inittask.go). The linker leaves out a package that has nothing to
// start, which for a package from outside only the built program says. So two programs with one order here have one order there only
// where they import the same, and a caller that wants more has to read the program.
func startOrder(all []analysis.Start) ([]analysis.Start, error) {
	at := make(map[string]int, len(all))
	for i, s := range all {
		at[s.ID] = i
	}
	left, users := make([]int, len(all)), make([][]int, len(all))
	ready := &byName{all: all}
	for i, s := range all {
		seen := map[int]bool{}
		for _, id := range s.Imports {
			if j, ok := at[id]; ok && j != i && !seen[j] {
				seen[j] = true
				left[i]++
				users[j] = append(users[j], i)
			}
		}
		if left[i] == 0 {
			ready.next = append(ready.next, i)
		}
	}
	heap.Init(ready)
	var out []analysis.Start
	for ready.Len() > 0 {
		i := heap.Pop(ready).(int)
		out = append(out, all[i])
		for _, j := range users[i] {
			if left[j]--; left[j] == 0 {
				heap.Push(ready, j)
			}
		}
	}
	if len(out) != len(all) {
		return nil, fmt.Errorf("%d of %d packages of the program can start: some import each other in a circle", len(out), len(all))
	}
	return out, nil
}

// byName is a heap of packages by the names of their start-up tasks.
type byName struct {
	all  []analysis.Start
	next []int
}

func (h *byName) Len() int { return len(h.next) }
func (h *byName) Less(i, j int) bool {
	return strings.Compare(h.all[h.next[i]].ID, h.all[h.next[j]].ID) < 0
}
func (h *byName) Swap(i, j int) { h.next[i], h.next[j] = h.next[j], h.next[i] }
func (h *byName) Push(x any)    { h.next = append(h.next, x.(int)) }
func (h *byName) Pop() any {
	x := h.next[len(h.next)-1]
	h.next = h.next[:len(h.next)-1]
	return x
}

// Cut puts neighbouring tests into groups of about size. tests are in the order of the source.
//
// A group begins at each test whose name has a hash that size divides, so nobody has to remember the groups of before. A test that
// comes, goes or gets another name changes its own group, and the groups after it up to the next such name, where the count of
// 2*size had to part a long stretch without one.
func Cut(tests []string, size int) (out [][]string) {
	from := 0
	for i, test := range tests {
		h := fnv.New32a()
		_, _ = h.Write([]byte(test))
		if i > from && (h.Sum32()%uint32(size) == 0 || i-from == 2*size) {
			out, from = append(out, tests[from:i]), i
		}
	}
	if from < len(tests) {
		out = append(out, tests[from:])
	}
	return out
}

// InOrder puts tests into the order of the source.
func InOrder(b *analysis.Binary, tests []string) []string {
	type place struct {
		file string
		line int
	}
	at := map[string]place{}
	for _, u := range b.Uses {
		if u.Place != nil {
			at[u.ID] = place{u.Place.File, u.Place.From}
		}
	}
	of := func(test string) place {
		if p, ok := at[b.Path+"."+test]; ok {
			return p
		}
		return at[b.Path+"_test."+test]
	}
	return slices.SortedFunc(slices.Values(tests), func(x, y string) int {
		a, b := of(x), of(y)
		if c := strings.Compare(a.file, b.file); c != 0 {
			return c
		}
		if a.line != b.line {
			return a.line - b.line
		}
		return strings.Compare(x, y)
	})
}
