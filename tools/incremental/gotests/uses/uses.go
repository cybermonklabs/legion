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
// on, by their place in the analysis. Tests are its top-level tests, and Subtests those below them, each
// with what the tests above it ran themselves.
type Process struct {
	Shared   []int32
	Tests    []Test
	Subtests []Test
}

// Test is one test of a process.
//
// Own are the declarations that ran while it held the record, and Left those that it depends on because
// of what another test left in a variable; Left holds nothing that Own or Shared holds. From names the
// top-level tests that can have left it: what they looked at outside the process is behind it as well.
// Shares says, where it is not empty, through which variable another test can have handed this one a value
// that no declaration explains. Unknown names a declaration that ran and that the analysis does not hold,
// and then nothing says what the test used.
type Test struct {
	Name    string
	Own     []int32
	Left    []int32
	From    []string
	Shares  string
	Unknown string
}

// Of says what each test of one process depends on.
//
// A test depends on what ran while it held the record, on what ran while no test did, and on what
// every process runs before its first test. It depends on more: a variable that its code reads can
// hold what an earlier test put there, such as a server that the first test to ask for it starts and
// the others are given. The marks of the later tests do not show that code. So for each variable that
// a test's code names, and each function of the process that ran and writes that variable, the test
// also depends on whatever that function reaches and this process ran. A function that no process ran
// wrote nothing.
//
// A variable whose first value a call makes can hold a function that keeps something for its next caller,
// as sync.OnceValue(load) does, and no code writes the variable then. So such a variable counts as a
// function that writes it.
//
// A test can hand such a function a value of its own, and then no declaration says what the variable
// holds. The same variable can lead to something outside the process that both tests change, such as a
// server. Shares names such a variable. It is empty where no other test ran a function that writes one
// that this test's code names and that its caller hands a value.
//
// A write through a second name for a variable is not seen.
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
			if u.Var {
				writers[int32(i)] = append(writers[int32(i)], int32(i))
			}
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
	// writtenIn counts the top-level tests that ran a function, and byTest says which of them did.
	writtenIn := map[int32]int{}
	byTest := map[string]map[int32]bool{}
	for k, t := range p.Tests {
		if strings.Contains(t.Name, "/") {
			continue
		}
		byTest[t.Name] = map[int32]bool{}
		for _, i := range own[k] {
			byTest[t.Name][i] = true
			writtenIn[i]++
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
	// leavers are the top-level tests that ran w, or, where w is a variable, that ran anything it reaches.
	left := map[int32][]string{}
	leavers := func(w int32) []string {
		if out, ok := left[w]; ok {
			return out
		}
		among := []int32{w}
		if b.Uses[w].Var {
			among = behind(w)
		}
		out := []string{}
		for name, did := range byTest {
			if slices.ContainsFunc(among, func(i int32) bool { return did[i] }) {
				out = append(out, name)
			}
		}
		left[w] = out
		return out
	}
	out := Process{Shared: unique(shared)}
	for k, t := range p.Tests {
		top, _, below := strings.Cut(t.Name, "/")
		held, from := map[int32]bool{}, map[string]bool{}
		shares := ""
		queue := slices.Concat(out.Shared, own[k])
		for at := 0; at < len(queue); at++ {
			i := queue[at]
			if held[i] {
				continue
			}
			held[i] = true
			for _, v := range b.Uses[i].Vars {
				for _, w := range writers[v] {
					if !ran[w] {
						continue
					}
					queue = append(queue, behind(w)...)
					for _, name := range leavers(w) {
						from[name] = true
					}
					others := writtenIn[w]
					if byTest[top][w] {
						others--
					}
					if shares == "" && b.Uses[w].Takes && others > 0 {
						shares = b.Uses[v].ID + ", which " + b.Uses[w].ID + " writes with a value that its caller hands it"
					}
				}
			}
		}
		for _, i := range slices.Concat(out.Shared, own[k]) {
			delete(held, i)
		}
		delete(from, top)
		test := Test{Name: t.Name, Own: unique(own[k]), Left: slices.Sorted(maps.Keys(held)), From: slices.Sorted(maps.Keys(from)), Shares: shares, Unknown: unknown[k]}
		if below {
			out.Subtests = append(out.Subtests, test)
		} else {
			out.Tests = append(out.Tests, test)
		}
	}
	return out
}

func unique(list []int32) []int32 {
	return slices.Compact(slices.Sorted(slices.Values(list)))
}
