// Package uses says which declarations each test of a recorded run depends on.
package uses

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// Process is one process of a recorded run. Shared are the declarations that every test of it depends
// on, by their place in the analysis. Tests are its top-level tests, each with what its subtests ran.
type Process struct {
	Shared []int32
	Tests  []Test
}

// Test is one test of a process.
//
// Own are the declarations that ran while it held the record, and Left those that it depends on because
// of what another test left in a variable; Left holds nothing that Own or Shared holds.
// Unknown names a declaration that ran and that the analysis does not hold, and then nothing says what the
// test used.
type Test struct {
	Name    string
	Own     []int32
	Left    []int32
	Unknown string
}

// Of says what each test of one process depends on.
//
// A test depends on what ran while it held the record, on what ran while no test did, on what every
// process runs before its first test, and on each function that runs without a mark, because nothing says
// which test ran it.
//
// Where tests share a process, a test depends on more: a variable that its code reads can hold what an
// earlier test put there, such as a server that the first test to ask for it starts and the others are
// given. The marks of the later tests do not show that code. So for each variable that a test's code names,
// and each function of the process that ran and writes that variable, the test also depends on whatever
// that function reaches and this process ran. A function that no process ran wrote nothing.
//
// A value can also change where no code writes the variable: a method makes something once behind a pointer, or a
// function that a call made keeps something for its next caller, as sync.OnceValue(load) does. So the test also depends on
// whatever the variable itself reaches, by its first value and by the methods of its type, and this process ran.
//
// That finds what is the same for each test that is given it, and no more. It does not find a value that a
// test chose for others: one that it puts behind a pointer, into the environment, the standard library or a
// file. So it is enough only where somebody has shown that no test of the process changes the result of
// another one.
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
	shared := unique(slices.Concat(places(p.Shared), places(b.Unmarked), always))
	sharedMissing := missing
	ran := map[int32]bool{}
	for _, i := range shared {
		ran[i] = true
	}
	own := make([][]int32, len(p.Tests))
	unknown := make([]string, len(p.Tests))
	tests := 0
	for k, t := range p.Tests {
		missing = sharedMissing
		own[k] = places(t.Decls)
		unknown[k] = missing
		for _, i := range own[k] {
			ran[i] = true
		}
		if !strings.Contains(t.Name, "/") {
			tests++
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
	out := Process{Shared: shared}
	for k, t := range p.Tests {
		if strings.Contains(t.Name, "/") {
			continue
		}
		test := Test{Name: t.Name, Own: unique(own[k]), Unknown: unknown[k]}
		if tests > 1 {
			held := map[int32]bool{}
			queue := slices.Concat(shared, own[k])
			for at := 0; at < len(queue); at++ {
				i := queue[at]
				if held[i] {
					continue
				}
				held[i] = true
				for _, v := range b.Uses[i].Vars {
					queue = append(queue, behind(v)...)
					for _, w := range writers[v] {
						if !ran[w] {
							continue
						}
						queue = append(queue, behind(w)...)
					}
				}
			}
			for _, i := range slices.Concat(shared, own[k]) {
				delete(held, i)
			}
			test.Left = slices.Sorted(maps.Keys(held))
		}
		out.Tests = append(out.Tests, test)
	}
	return out
}

func unique(list []int32) []int32 {
	return slices.Compact(slices.Sorted(slices.Values(list)))
}
