package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// cases compares, case by case, the Playwright reports of the two runs a test leg's evidence
// artifact keeps (.github/scripts/leg-evidence.sh): the ordinary run, which reads the cache, and
// the daily step's run from nothing. daily compares the targets' native statuses alone, and a
// browser target reads PASSED where a case passed only on its retry (playwrightReport), or where a
// case ran on one side and was skipped or absent on the other: only the report shows those.

const (
	cachedSide = iota
	freshSide
)

// casesSides holds, for each side, the directory of the artifact that keeps its run and the word
// a difference names the side by.
var casesSides = [2]struct{ dir, name string }{
	cachedSide: {"ordinary", "cached"},
	freshSide:  {"fresh", "fresh"},
}

func newCases(stdout io.Writer) *cobra.Command {
	var targets []string
	cmd := &cobra.Command{
		Use:   "cases [--target LABEL ...] DIR...",
		Short: "Compare the Playwright cases of a leg's cached run and its run from nothing",
		Long: "Each DIR is one test leg's downloaded bazel-bep-<job>-<leg> artifact from a run that owes the daily pair: ordinary/ holds the leg's ordinary run, which reads the cache, and fresh/ the daily step's run from nothing. " +
			"A target's report is testlogs/<package>/<target>/test.outputs/playwright-report.json under either run; a target's two reports must be in one DIR. " +
			"Without --target, compare each target that has a report on either side; with repeatable --target, an explicit //package:target label, compare those targets alone, and a named target with no report on a side differs. " +
			"A case is a project's spec, named by its file, its describe titles, its title and its repetition under --repeat-each; its outcome is the status of its last try, or skipped where it has none. " +
			"A target differs where it has a report on one side only, a report holds a top-level error, neither report holds a case, a case is on one side only, a case's outcome differs between the sides, or a case on either side has a try that neither passed nor was skipped. " +
			"Print each target in label order: same with its count of cases, or differs and an indented line for each difference.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(_ *cobra.Command, dirs []string) error {
			var want map[string]bool
			if len(targets) > 0 {
				want = make(map[string]bool, len(targets))
				for _, label := range targets {
					if _, err := dailyTargetPath(label); err != nil {
						return usageError{err}
					}
					if want[label] {
						return usageError{fmt.Errorf("duplicate --target %q", label)}
					}
					want[label] = true
				}
			}
			reports, err := casesReports(dirs, want)
			if err != nil {
				return err
			}
			return compareCases(stdout, reports)
		},
	}
	cmd.Flags().StringArrayVar(&targets, "target", nil, "an explicit //package:target label to compare (repeat for each)")
	return cmd
}

// casesReports answers, for each target with a report in dirs, or for each target of want where
// want is not nil, the path of its report on each side, "" where that side has none.
func casesReports(dirs []string, want map[string]bool) (map[string][2]string, error) {
	reports := make(map[string][2]string, len(want))
	for label := range want {
		reports[label] = [2]string{}
	}
	from := map[string]int{}
	for i, dir := range dirs {
		held := false
		for side, s := range casesSides {
			run := filepath.Join(dir, s.dir)
			if _, err := os.Stat(run); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
			held = true
			// leg-evidence.sh makes testlogs only when it keeps a test's logs.
			testlogs := filepath.Join(run, "testlogs")
			if _, err := os.Stat(testlogs); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			err := filepath.WalkDir(testlogs, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, err := filepath.Rel(testlogs, path)
				if err != nil {
					return err
				}
				target, ok := strings.CutSuffix(filepath.ToSlash(rel), "/"+playwrightReport)
				if !ok {
					return nil
				}
				pkg, name := "", target
				if slash := strings.LastIndexByte(target, '/'); slash >= 0 {
					pkg, name = target[:slash], target[slash+1:]
				}
				label := "//" + pkg + ":" + name
				if want != nil && !want[label] {
					return nil
				}
				if j, ok := from[label]; ok && j != i {
					return fmt.Errorf("%s has a Playwright report in both %s and %s", label, dirs[j], dir)
				}
				from[label] = i
				paths := reports[label]
				paths[side] = path
				reports[label] = paths
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
		if !held {
			return nil, fmt.Errorf("%s holds neither ordinary/ nor fresh/, so it is no leg's evidence artifact", dir)
		}
	}
	return reports, nil
}

// compareCases reads every report, then prints each target's comparison in label order, and
// fails where one differs.
func compareCases(out io.Writer, reports map[string][2]string) error {
	if len(reports) == 0 {
		return errors.New("no DIR holds a Playwright report, so no case was compared")
	}
	labels := slices.Sorted(maps.Keys(reports))
	differences := make([][]string, len(labels))
	counts := make([]int, len(labels))
	for i, label := range labels {
		var err error
		if differences[i], counts[i], err = compareTarget(reports[label]); err != nil {
			return err
		}
	}
	differ := 0
	for i, label := range labels {
		if len(differences[i]) == 0 {
			fmt.Fprintf(out, "%s same (%d cases)\n", plain(label), counts[i])
			continue
		}
		differ++
		fmt.Fprintf(out, "%s differs\n", plain(label))
		for _, d := range differences[i] {
			fmt.Fprintf(out, "  %s\n", plain(d))
		}
	}
	if differ > 0 {
		return fmt.Errorf("the Playwright cases of %d of %d targets differ between the cached run and the run from nothing", differ, len(labels))
	}
	return nil
}

// compareTarget reads a target's two reports and answers each difference between them and the
// number of cases they hold. A side whose report holds a top-level error differs, and so does a
// target whose reports hold no case on either side: neither is a run of the target's cases.
func compareTarget(paths [2]string) ([]string, int, error) {
	var differences []string
	var sides [2]map[string]pwCase
	for side, path := range paths {
		if path == "" {
			differences = append(differences, fmt.Sprintf("no Playwright report on the %s side", casesSides[side].name))
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, 0, err
		}
		read, err := playwrightCases(data)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", path, err)
		}
		switch len(read.errors) {
		case 0:
		case 1:
			differences = append(differences, fmt.Sprintf("a top-level error on the %s side: %s", casesSides[side].name, read.errors[0]))
		default:
			differences = append(differences, fmt.Sprintf("%d top-level errors on the %s side, the first: %s", len(read.errors), casesSides[side].name, read.errors[0]))
		}
		sides[side] = make(map[string]pwCase, len(read.cases))
		for _, c := range read.cases {
			sides[side][c.key()] = c
		}
	}
	if sides[cachedSide] == nil || sides[freshSide] == nil {
		return differences, 0, nil
	}
	all := maps.Clone(sides[cachedSide])
	maps.Copy(all, sides[freshSide])
	if len(all) == 0 {
		differences = append(differences, "no case on either side")
	}
	for _, key := range slices.Sorted(maps.Keys(all)) {
		name := all[key].name()
		cached, onCached := sides[cachedSide][key]
		fresh, onFresh := sides[freshSide][key]
		switch {
		case !onFresh:
			differences = append(differences, name+": absent on the fresh side")
		case !onCached:
			differences = append(differences, name+": absent on the cached side")
		case cached.outcome() != fresh.outcome():
			differences = append(differences, fmt.Sprintf("%s: %s on the cached side, %s on the fresh side", name, cached.outcome(), fresh.outcome()))
		}
		for side, s := range casesSides {
			if c, ok := sides[side][key]; ok {
				if try := c.retried(); try != "" {
					differences = append(differences, fmt.Sprintf("%s: %s on the %s side", name, try, s.name))
				}
			}
		}
	}
	return differences, len(all), nil
}

// key is the case's identity on either side: its project, its spec's file, its titles and its
// repetition, each quoted, so no title can run into the next.
func (c pwCase) key() string {
	return fmt.Sprintf("%q %d", append([]string{c.project, c.file}, c.titles...), c.repeat)
}

// name is the case as a difference names it: its project, then its titles as retriedRows joins
// them, its file's suite first, and a repetition after the first by its index.
func (c pwCase) name() string {
	name := "[" + c.project + "] " + strings.Join(c.titles, " > ")
	if c.repeat > 0 {
		name += fmt.Sprintf(" (repeat %d)", c.repeat)
	}
	return name
}

// outcome is the status of the case's last try, or skipped where it has none, as a case the run
// never reached.
func (c pwCase) outcome() string {
	if len(c.results) == 0 {
		return "skipped"
	}
	return c.results[len(c.results)-1].Status
}
