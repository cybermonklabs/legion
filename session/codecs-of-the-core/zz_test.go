package sessionmailruns_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
)

func TestZZOne(t *testing.T) {
	all := shared(t)
	for _, want := range strings.Split(os.Getenv("ONE"), ";") {
		name, at, _ := strings.Cut(want, "/")
		for _, s := range all.Scripts {
			if s.Name != name {
				continue
			}
			run := runs.Run{Script: s}
			if call, fault, ok := strings.Cut(at, ", "); ok {
				run.Faults = []runs.At{{Call: call, Fault: runs.Fault{Name: fault}}}
			}
			all.Form = (&sample{flaw: os.Getenv("FLAW")}).form()
			out := runs.Play(t, all, run, 20*time.Second, bentBy(os.Getenv("FLAW")))
			t.Logf("%s\n%s\n%v", run, strings.Join(out.Log, "\n"), out.Broken)
		}
	}
}

func TestZZShare(t *testing.T) {
	var share, of int
	if _, err := fmt.Sscanf(os.Getenv("SHARE"), "%d/%d", &share, &of); err != nil {
		t.Skip("no share")
	}
	all := shared(t)
	if only := os.Getenv("ONLY"); only != "" {
		names := strings.Split(only, ";")
		all.Scripts = slices.DeleteFunc(all.Scripts, func(s runs.Script) bool { return !slices.Contains(names, s.Name) })
	}
	single := all.Single(func(s runs.Script) runs.Outcome { return play(t, all, runs.Run{Script: s}) })
	missed := 0
	from := 0
	fmt.Sscan(os.Getenv("FROM"), &from)
	for i, run := range single {
		if i%of != share || i < from {
			continue
		}
		begun := time.Now()
		dog := time.AfterFunc(12*time.Second, func() {
			fmt.Printf("HANGS %d %s\n", i, run)
			os.Exit(3)
		})
		out := play(t, all, run)
		dog.Stop()
		if took := time.Since(begun); took > 4*time.Second {
			fmt.Printf("SLOW %s took %s\n", run, took)
		}
		if out.Missed {
			missed++
		}
		if len(out.Broken) > 0 {
			fmt.Printf("BROKEN %s: %s\n", run, out.Broken[0])
		}
	}
	fmt.Printf("SHARE %d of %d runs, %d missed their fault\n", share, len(single), missed)
}

func TestZZFind(t *testing.T) {
	all := shared(t)
	single := all.Single(func(s runs.Script) runs.Outcome { return play(t, all, runs.Run{Script: s}) })
	slices.SortStableFunc(single, func(a, b runs.Run) int { return len(a.Faults) - len(b.Faults) })
	for _, f := range flaws {
		if only := os.Getenv("ONLY"); only != "" && !slices.ContainsFunc(strings.Split(only, ","), func(x string) bool { return strings.Contains(f.name, x) }) {
			continue
		}
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			seen := map[string]string{}
			for _, run := range single {
				if len(run.Faults) > 0 && f.call == "" {
					break
				}
				for _, broken := range playBent(t, all, run, f).Broken {
					statement, text, _ := strings.Cut(broken, ": ")
					if seen[statement] == "" {
						seen[statement] = run.String() + " | " + text
					}
				}
				if seen[f.statement] != "" {
					break
				}
			}
			if seen[f.statement] == "" {
				fmt.Printf("MISSED | %s | %s | %v\n", f.name, f.statement, seen)
				return
			}
			fmt.Printf("FOUND | %s | %s | %s\n", f.name, f.statement, seen[f.statement])
		})
	}
}

func TestZZCount(t *testing.T) {
	all := shared(t)
	n := map[string]int{}
	for _, run := range all.Single(func(s runs.Script) runs.Outcome { return play(t, all, runs.Run{Script: s}) }) {
		n[run.Script.Name]++
	}
	for name, count := range n {
		fmt.Printf("COUNT %d %s\n", count, name)
	}
}

func bentBy(name string) runs.Start {
	for _, f := range flaws {
		if f.name == name {
			return newSample(f.name, f.bend)
		}
	}
	return newSample(name, bend{})
}

func TestZZSays(t *testing.T) {
	all := shared(t)
	for _, f := range flaws {
		run := runs.Run{Script: script(t, all, f.script)}
		if f.call != "" {
			run.Faults = []runs.At{{Call: f.call, Fault: runs.Fault{Name: f.fault}}}
		}
		for _, broken := range playBent(t, all, run, f).Broken {
			fmt.Printf("SAYS | %s | %s | %s\n", f.name, f.statement, broken)
		}
	}
}

func playBent(t *testing.T, all *runs.Runs, run runs.Run, f flaw) runs.Outcome {
	as := *all
	as.Form = (&sample{flaw: f.name}).form()
	return runs.Play(t, &as, run, 20*time.Second, newSample(f.name, f.bend))
}

// TestZZMatrix plays each named run with each planted client and prints what finds it.
func TestZZMatrix(t *testing.T) {
	all := shared(t)
	for _, line := range strings.Split(os.Getenv("RUNS"), "\n") {
		name, at, _ := strings.Cut(line, "/")
		if name == "" {
			continue
		}
		run := runs.Run{Script: script(t, all, name)}
		if call, fault, ok := strings.Cut(at, ", "); ok {
			run.Faults = []runs.At{{Call: call, Fault: runs.Fault{Name: fault}}}
		}
		names := strings.Split(os.Getenv("FLAWS"), "\n")
		if names[0] == "" {
			names = nil
			for _, f := range flaws {
				names = append(names, f.name)
			}
		}
		for _, name := range names {
			f := flaw{name: name}
			out := playAs(t, all, run, f.name)
			if len(out.Broken) > 0 {
				fmt.Printf("MATRIX %s | %s | %.230q\n", line, f.name, out.Broken)
			}
		}
	}
}

// TestZZWay names the scripts in which a form of the client differs from the right one.
func TestZZWay(t *testing.T) {
	way := os.Getenv("DIFF")
	if way == "" {
		t.Skip()
	}
	all := shared(t)
	n := map[string]int{}
	bad := 0
	for i, run := range all.Single(func(s runs.Script) runs.Outcome { return play(t, all, runs.Run{Script: s}) }) {
		if i%23 != 0 {
			continue
		}
		a, b := play(t, all, run), playAs(t, all, run, way)
		if strings.Join(a.Log, "\n") != strings.Join(b.Log, "\n") {
			n[run.Script.Name]++
			if len(b.Broken) > 0 && bad < 10 {
				bad++
				fmt.Printf("WAYBROKEN %s: %q\n", run, b.Broken)
			}
		}
	}
	for name, count := range n {
		fmt.Printf("WAY %d %s\n", count, name)
	}
}

// TestZZFault plays each planted client of ONLY on every run with its own fault, and says once for each statement what finds it.
func TestZZFault(t *testing.T) {
	only := strings.Split(os.Getenv("FAULTY"), ",")
	if only[0] == "" {
		t.Skip()
	}
	all := shared(t)
	single := all.Single(func(s runs.Script) runs.Outcome { return play(t, all, runs.Run{Script: s}) })
	for _, f := range flaws {
		if !slices.ContainsFunc(only, func(x string) bool { return strings.Contains(f.name, x) }) {
			continue
		}
		seen := map[string]int{}
		for _, run := range single {
			if len(run.Faults) == 0 || run.Faults[0].Fault.Name != f.fault {
				continue
			}
			for _, broken := range playBent(t, all, run, f).Broken {
				statement, text, _ := strings.Cut(broken, ": ")
				if seen[statement]++; seen[statement] < 4 {
					fmt.Printf("FAULT | %s | %s | %s | %s\n", f.name, statement, run, text)
				}
			}
		}
	}
}
