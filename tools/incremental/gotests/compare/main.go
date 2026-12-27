// Command compare says which tests of a recorded run would run again after an edit, beside what testkeys
// says of the same edit.
//
//	compare analyse -tree <checkout> -package <pattern> -store <dir> -out <file>
//	compare verdicts -marks <dir> -before <file> -after <file> [-fresh <dir>] [-v]
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/incremental/gotests/uses"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

func main() {
	if len(os.Args) < 2 {
		check(fmt.Errorf("name a command: analyse or verdicts"))
	}
	switch os.Args[1] {
	case "analyse":
		analyse(os.Args[2:])
	case "verdicts":
		verdicts(os.Args[2:])
	default:
		check(fmt.Errorf("unknown command %q", os.Args[1]))
	}
}

func analyse(args []string) {
	fs := flag.NewFlagSet("analyse", flag.ExitOnError)
	tree := fs.String("tree", ".", "the checkout")
	pkg := fs.String("package", "", "the package under test")
	store := fs.String("store", "", "where the analysis of each package is kept")
	out := fs.String("out", "", "the file to write")
	_ = fs.Parse(args)
	b, err := analysis.Load(context.Background(), *tree, *pkg, analysis.Options{Store: *store})
	check(err)
	check(b.Write(*out))
	fmt.Printf("%s: %d tests, %d declarations, %d packages of its own, %.1f s\n", b.Path, len(b.Tests), len(b.Uses), b.Stats.Own, b.Stats.Seconds)
}

func verdicts(args []string) {
	fs := flag.NewFlagSet("verdicts", flag.ExitOnError)
	dir := fs.String("marks", "", "the marks of the run that is kept")
	before := fs.String("before", "", "the analysis at that run")
	after := fs.String("after", "", "the analysis after the edit")
	fresh := fs.String("fresh", "", "the marks of a run after the edit")
	verbose := fs.Bool("v", false, "name each test and what moved")
	_ = fs.Parse(args)
	was, err := analysis.Read(*before)
	check(err)
	now, err := analysis.Read(*after)
	check(err)
	today := map[string]string{}
	for _, u := range now.Uses {
		today[u.ID] = u.Code
	}
	results := map[string]string{}
	if *fresh != "" {
		ps, err := marks.ReadDir(*fresh)
		check(err)
		for _, p := range ps {
			for _, t := range p.Tests {
				results[t.Name] = t.Result
			}
		}
	}
	processes, err := marks.ReadDir(*dir)
	check(err)
	count := map[string]int{}
	causes := map[string]int{}
	whole := ""
	switch {
	case was.Unknown != "" || now.Unknown != "":
		whole = "unknown " + cmp.Or(was.Unknown, now.Unknown)
	case was.Build != now.Build:
		whole = "the build"
	case was.Order != now.Order:
		whole = "the order of start-up"
	}
	for _, p := range processes {
		if p.Why != "" {
			fmt.Println("incomplete:", p.Why)
		}
		run := uses.Of(p, was)
		stale := func(list []int32) (out []string) {
			for _, i := range list {
				if u := was.Uses[i]; today[u.ID] != u.Code {
					out = append(out, u.ID)
				}
			}
			return out
		}
		shared := stale(run.Shared)
		for _, m := range shared[:min(3, len(shared))] {
			fmt.Println("shared by all:", m)
		}
		var everything []int32
		lefts := 0
		for _, t := range run.Tests {
			everything = append(everything, t.Own...)
			lefts += len(t.Left)
		}
		wholeProcess := len(stale(everything)) > 0 || len(shared) > 0
		if len(run.Tests) > 0 {
			fmt.Printf("process: %d shared declarations, %d tests, on average %d own and %d left by others\n", len(run.Shared), len(run.Tests), len(everything)/len(run.Tests), lefts/len(run.Tests))
		}
		for _, t := range run.Tests {
			count["tests"]++
			own, left := stale(t.Own), stale(t.Left)
			switch {
			case len(own) > 0:
				count["stale by its own marks"]++
			case len(left) > 0:
				count["stale only by what another test left"]++
			case len(shared) > 0:
				count["stale only by the process's shared marks"]++
			}
			moved := slices.Concat(own, left, shared)
			if whole == "" && len(own) == 0 && len(shared) == 0 && t.Unknown == "" {
				count["would keep without what others left"]++
			}
			if whole == "" && !wholeProcess {
				count["would keep with the whole process as one unit"]++
			}
			if t.Unknown != "" {
				count["incomplete: a mark the analysis does not hold"]++
			}
			if t.Unknown != "" {
				moved = append(moved, "unknown "+t.Unknown)
			}
			if len(moved) > 0 {
				count["run by its declarations"]++
				for _, m := range moved {
					causes[m]++
				}
			}
			runs := whole != "" || len(moved) > 0
			static := was.Keys[t.Name] == "" || was.Keys[t.Name] != now.Keys[t.Name]
			_, exists := now.Keys[t.Name]
			count[fmt.Sprintf("engine %s, testkeys %s", verdict(runs), verdict(static))]++
			if !exists {
				count["gone after the edit"]++
			}
			if r := results[t.Name]; r != "" && r != "pass" && !runs {
				count["WRONG KEEP"]++
				fmt.Println("wrong keep:", t.Name, r)
			}
			if *verbose && runs != static {
				fmt.Printf("%s: engine %s, testkeys %s; %s\n", t.Name, verdict(runs), verdict(static), strings.Join(moved[:min(4, len(moved))], ", "))
			}
		}
	}
	if whole != "" {
		fmt.Println("every test runs:", whole)
		show(was.Settings, now.Settings)
		show(was.Inits, now.Inits)
	}
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Printf("%6d %s\n", count[k], k)
	}
	names := make([]string, 0, len(causes))
	for k := range causes {
		names = append(names, k)
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(causes[b]-causes[a], strings.Compare(a, b)) })
	for _, k := range names[:min(12, len(names))] {
		fmt.Printf("       %d tests: %s\n", causes[k], k)
	}
}

func show(before, after []string) {
	for _, l := range before {
		if !slices.Contains(after, l) {
			fmt.Println("  -", l)
		}
	}
	for _, l := range after {
		if !slices.Contains(before, l) {
			fmt.Println("  +", l)
		}
	}
}

func verdict(run bool) string {
	if run {
		return "runs"
	}
	return "keeps"
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(1)
	}
}
