package main

import (
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// writers lists each variable that one test's code writes and another's names, with the functions that
// write it and how many tests ran each.
func writers(args []string) {
	fs := flag.NewFlagSet("writers", flag.ExitOnError)
	dir := fs.String("marks", "", "the marks of a run")
	file := fs.String("analysis", "", "the analysis at that run")
	_ = fs.Parse(args)
	b, err := analysis.Read(*file)
	check(err)
	processes, err := marks.ReadDir(*dir)
	check(err)
	at := map[string]int32{}
	for i, u := range b.Uses {
		at[u.ID] = int32(i)
	}
	for _, p := range processes {
		tops := 0
		ran := map[int32]int{}
		names := map[int32]int{}
		for _, t := range p.Tests {
			if strings.Contains(t.Name, "/") {
				continue
			}
			tops++
			named := map[int32]bool{}
			for _, d := range t.Decls {
				i := at[d]
				ran[i]++
				for _, v := range b.Uses[i].Vars {
					named[v] = true
				}
			}
			for v := range named {
				names[v]++
			}
		}
		shared := map[int32]bool{}
		for _, d := range p.Shared {
			shared[at[d]] = true
		}
		var lines []string
		for i, u := range b.Uses {
			for _, v := range u.Writes {
				if n := ran[int32(i)]; n > 0 && names[v] > 1 {
					lines = append(lines, fmt.Sprintf("%-60s named by %3d of %d; written by %s, which %d tests ran%s", b.Uses[v].ID, names[v], tops, u.ID, n, map[bool]string{true: " and no test"}[shared[int32(i)]]))
				}
			}
		}
		slices.Sort(lines)
		fmt.Println(strings.Join(lines, "\n"))
	}
}
