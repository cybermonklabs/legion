// Package uses says which declarations each test of a recorded run depends on.
package uses

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// Process is one process of a recorded run. Shared are the declarations that every test of it depends
// on, by their place in the analysis.
type Process struct {
	Shared []int32
	Tests  []Test
}

// Test is one top-level test of a process.
//
// Own are the declarations that ran while it held the record, and Left those that it depends on because
// of what another test left in a variable; Left holds nothing that Own or Shared holds. Unknown names a
// declaration that ran and that the analysis does not hold, and then nothing says what the test used.
type Test struct {
	Name    string
	Own     []int32
	Left    []int32
	Unknown string
}

// Of says what each top-level test of one process depends on.
//
// A test depends on what ran while it held the record, on what ran while no test did, and on what
// every process runs before its first test. It depends on more: a variable that its code reads can
// hold what an earlier test put there, such as a server that the first test to ask for it starts and
// the others are given. The marks of the later tests do not show that code. So for each variable that
// a test's code names, and each function of the process that ran and writes that variable, the test
// also depends on whatever that function reaches and this process ran. A function that no process ran
// wrote nothing.
//
// This does not see a value that a test hands to such a function, nor a write through a second name
// for the variable, nor what a test leaves outside the process's variables, such as a row in a server
// that both use. Tests that change each other in those ways are not independent of their order, and
// no record of one run can say so.
func Of(p marks.Process, b *analysis.Binary) Process {
	at := make(map[string]int32, len(b.Uses))
	writers := map[int32][]int32{}
	var always []int32
	for i, u := range b.Uses {
		at[u.ID] = int32(i)
		for _, v := range u.Writes {
			writers[v] = append(writers[v], int32(i))
		}
		if u.Runs {
			always = append(always, int32(i))
		}
	}
	missing := ""
	places := func(names []string) []int32 {
		out := make([]int32, 0, len(names))
		for _, name := range names {
			i, ok := at[name]
			if !ok {
				missing = name
				continue
			}
			out = append(out, i)
		}
		return out
	}
	shared := append(places(p.Shared), always...)
	sharedMissing := missing
	ran := map[int32]bool{}
	for _, i := range shared {
		ran[i] = true
	}
	own := make([][]int32, len(p.Tests))
	unknown := make([]string, len(p.Tests))
	for k, t := range p.Tests {
		missing = sharedMissing
		own[k] = places(t.Decls)
		unknown[k] = missing
		for _, i := range own[k] {
			ran[i] = true
		}
	}
	reached := map[int32][]int32{}
	behind := func(w int32) []int32 {
		if out, ok := reached[w]; ok {
			return out
		}
		out := slices.DeleteFunc(analysis.Closure(b.Uses, w), func(i int32) bool { return !ran[i] })
		reached[w] = out
		return out
	}
	out := Process{Shared: unique(shared)}
	for k, t := range p.Tests {
		if strings.Contains(t.Name, "/") {
			continue
		}
		held := map[int32]bool{}
		queue := slices.Concat(out.Shared, own[k])
		for at := 0; at < len(queue); at++ {
			i := queue[at]
			if held[i] {
				continue
			}
			held[i] = true
			for _, v := range b.Uses[i].Vars {
				for _, w := range writers[v] {
					if ran[w] {
						queue = append(queue, behind(w)...)
					}
				}
			}
		}
		for _, i := range slices.Concat(out.Shared, own[k]) {
			delete(held, i)
		}
		out.Tests = append(out.Tests, Test{Name: t.Name, Own: unique(own[k]), Left: slices.Sorted(maps.Keys(held)), Unknown: unknown[k]})
	}
	return out
}

func unique(list []int32) []int32 {
	return slices.Compact(slices.Sorted(slices.Values(list)))
}
