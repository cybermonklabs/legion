package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
)

// runRecord is one command the Job ran, as job.sh appends it to runs.jsonl when the command ends.
// Trees names every tree the command runs in, so a head-only command and a two-tree one tell
// apart; JSON names the command's `go test -json` file under the same directory. Diagnostic marks
// a benchmark run the bench mode prints apart and reads for no bound.
type runRecord struct {
	Mode       string `json:"mode"`
	Tree       string `json:"tree"`
	Name       string `json:"name"`
	Pkg        string `json:"pkg"`
	Run        string `json:"run"`
	Bench      string `json:"bench"`
	Trees      string `json:"trees"`
	JSON       string `json:"json"`
	Exit       int    `json:"exit"`
	Diagnostic bool   `json:"diagnostic"`
}

func (r runRecord) trees() []string { return strings.Split(r.Trees, ",") }

// twoTree answers whether the command runs in the base as well as the head.
func (r runRecord) twoTree() bool { return slices.Contains(r.trees(), "base") }

// ranIn is one name a command of the Job ran: the test or the benchmark, the tree the command
// ran in, and the package the command named. A row of the table is held to the trees and the
// package its own row names, so the same name run in another package, or in one tree alone, does
// not answer for it.
type ranIn struct{ Name, Tree, Pkg string }

// missingRuns names each row of the table that no command of the Job ran where its row holds it:
// in each tree the row runs in - the head alone for a head-only test, every tree for each other
// row - and in the package the row names. A baseline run holds no head-only command, so those
// rows are left out of it. A required row is never waived because its source file is absent.
func missingRuns(mode string, trees []string, ran map[ranIn]bool) []string {
	var missing []string
	for _, test := range plannedTests {
		if mode == "baseline" && test.Kind == headOnly {
			continue
		}
		for _, tree := range trees {
			if test.Kind == headOnly && tree != "head" {
				continue
			}
			if !ran[ranIn{Name: test.Name, Tree: tree, Pkg: test.Pkg}] {
				missing = append(missing, fmt.Sprintf("%s (%s, %s) is in no command the Job ran in the %s tree", test.Name, test.Pkg, test.Kind, tree))
			}
		}
	}
	return missing
}

// event is one line of Go's own structured test stream (go doc cmd/test2json). The verdict reads
// the Action of each test and the lines of its output events, never the -v text.
type event struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// marker is the line a test of new behaviour prints before the row it fails on at the base.
const marker = "EDITCOST-EXPECTED"

// outcome keeps one test or subtest's own final action, marker and panic.
// Parent and child events stay separate so an expected child failure cannot hide another's.
type outcome struct {
	Name     string
	Action   string
	Marker   string
	Panicked bool
}

// reading is one `go test -json` file: the tests it ran, the package's own final action, and a
// panic the package carried outside any test.
type reading struct {
	Tests    map[string]*outcome
	Action   string
	Panicked bool
}

// panicLine answers whether output is the first line of a panic or of a runtime's fatal error.
// The testing package indents everything a test logs, and a panic's own lines start at the line's
// first column, so a test that logs the word panic is not one.
func panicLine(output string) bool {
	return strings.HasPrefix(output, "panic:") || strings.HasPrefix(output, "fatal error:")
}

// readReading reads one `go test -json` file.
func readReading(path string) (*reading, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	read := &reading{Tests: map[string]*outcome{}}
	lines := bufio.NewScanner(file)
	// A panic prints a goroutine dump, whose lines are long; a test's own output can be longer.
	lines.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for lines.Scan() {
		line := lines.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev event
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if ev.Test == "" {
			switch ev.Action {
			case "pass", "fail", "skip":
				read.Action = ev.Action
			case "output":
				if panicLine(ev.Output) {
					read.Panicked = true
				}
			}
			continue
		}
		name := ev.Test
		test := read.Tests[name]
		if test == nil {
			test = &outcome{Name: name}
			read.Tests[name] = test
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			test.Action = ev.Action
		case "output":
			if at := strings.Index(ev.Output, marker); at >= 0 && test.Marker == "" {
				test.Marker = strings.TrimSpace(ev.Output[at:])
			}
			if panicLine(ev.Output) {
				test.Panicked = true
			}
		}
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return read, nil
}

// markerMatches holds the emitted row, excluding any failure detail after ": ", to Row.
// Row may omit the check's prefix, but must name the whole row, not a different row's substring.
// A row's own name can hold ": ", so each ": " boundary, and the line's end, is tried as the end
// of the emitted row; what stands before the row is the check's prefix alone, which holds no ": ".
func markerMatches(line, row string) bool {
	payload, found := strings.CutPrefix(line, marker+" ")
	if !found || row == "" {
		return false
	}
	for end := 0; ; {
		cut := strings.Index(payload[end:], ": ")
		emitted := payload
		if cut >= 0 {
			emitted = payload[:end+cut]
		}
		check, named := strings.CutSuffix(emitted, row)
		if named && (check == "" || strings.HasSuffix(check, " ") && !strings.Contains(check, ": ")) {
			return true
		}
		if cut < 0 {
			return false
		}
		end += cut + 2
	}
}

// judge holds the parent and every observed subtest to their expected outcomes.
// Subtests names the only children allowed to fail, with their original, unsanitized row names.
func judge(read *reading, name string, want expectation) string {
	if read.Panicked {
		return "the package panicked outside any test"
	}
	test := read.Tests[name]
	if test == nil {
		return "the run holds no event of it: the command ran nothing by that name"
	}
	expected := make(map[string]string, len(want.Subtests))
	for _, row := range want.Subtests {
		expected[name+"/"+strings.ReplaceAll(row, " ", "_")] = name + "/" + row
	}
	heldMarker := test.Marker
	for _, childName := range slices.Sorted(maps.Keys(read.Tests)) {
		if !strings.HasPrefix(childName, name+"/") {
			continue
		}
		child := read.Tests[childName]
		row, failing := expected[childName]
		switch {
		case want.Pass || len(want.Subtests) > 0:
			childWant := expectation{Pass: want.Pass || !failing, Row: row}
			if problem := judgeOutcome(child, childWant); problem != "" {
				return childName + ": " + problem
			}
		default:
			// Other new-behaviour tests may print their named row in a subtest.
			// Preserve each child's panic, skip and incomplete outcome even where the
			// table names only the parent's first failing row.
			if child.Panicked || child.Action != "pass" && child.Action != "fail" {
				return childName + ": " + judgeOutcome(child, expectation{Pass: true})
			}
			if child.Action == "fail" && markerMatches(child.Marker, want.Row) {
				heldMarker = child.Marker
			}
		}
		delete(expected, childName)
	}
	if len(expected) > 0 {
		return "the run holds no event of expected subtest " + slices.Sorted(maps.Keys(expected))[0]
	}
	if !want.Pass && len(want.Subtests) > 0 {
		// The expected failures are the children's; the parent must fail without a
		// panic, but need not repeat one of their markers.
		if test.Panicked {
			return "it panicked"
		}
		if test.Action != "fail" {
			return fmt.Sprintf("its action is %q, want fail after its expected subtests", test.Action)
		}
		return ""
	}
	parent := *test
	parent.Marker = heldMarker
	return judgeOutcome(&parent, want)
}

func judgeOutcome(test *outcome, want expectation) string {
	if test.Panicked {
		return "it panicked"
	}
	switch test.Action {
	case "":
		return "its events name no pass, fail or skip of it"
	case "skip":
		return "it skipped"
	case "pass":
		if want.Pass {
			return ""
		}
		return fmt.Sprintf("it passed, where this tree holds its failure on %s", want.Row)
	case "fail":
		if want.Pass {
			return "it failed"
		}
		if test.Marker == "" {
			return fmt.Sprintf("it failed without the %s marker, so it is not the expected failure on %s", marker, want.Row)
		}
		if !markerMatches(test.Marker, want.Row) {
			return fmt.Sprintf("its marker %q does not name the expected row %q", test.Marker, want.Row)
		}
		return ""
	}
	return "its last action is " + test.Action
}

// testNames is the regular expression a package's test and benchmark declarations match.
var testNames = regexp.MustCompile(`(?m)^func ((?:Test|Benchmark)[A-Za-z0-9_]*)\(`)

// declared lists the tests and benchmarks the _test.go files of dir declare.
func declared(dir string) (map[string]bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		source, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		for _, match := range testNames.FindAllSubmatch(source, -1) {
			names[string(match[1])] = true
		}
	}
	return names, nil
}

// missingAtBase lists missing existing-test files, or file:TestName observations that were
// removed from a file the base still holds.
const missingAtBase = "missing-at-base.txt"

// absentAtBase reads explicitly listed observations that have no base-side test. Required
// two-tree rows and the corpus read check must remain executable and cannot be waived here.
func absentAtBase(out string, trees map[string]string) (map[string]string, error) {
	listed, err := os.ReadFile(filepath.Join(out, missingAtBase))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	absent := map[string]string{}
	for _, entry := range strings.Fields(string(listed)) {
		path, selected, one := strings.Cut(entry, ":")
		if !one {
			if _, err := os.Stat(filepath.Join(trees["base"], path)); err == nil {
				return nil, fmt.Errorf("%s names %s, which the base tree holds", missingAtBase, path)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("read the base tree's %s: %w", path, err)
			}
		}
		source, err := os.ReadFile(filepath.Join(trees["head"], path))
		if err != nil {
			return nil, fmt.Errorf("%s names %s, which the head tree does not hold: %w", missingAtBase, path, err)
		}
		baseNames, err := declared(filepath.Join(trees["base"], filepath.Dir(path)))
		if err != nil {
			return nil, err
		}
		found := false
		for _, match := range testNames.FindAllSubmatch(source, -1) {
			test := string(match[1])
			if one && test != selected {
				continue
			}
			found = true
			if baseNames[test] {
				return nil, fmt.Errorf("%s names %s, which the base tree declares", missingAtBase, test)
			}
			if row, known := planned[test]; known && row.Kind != headOnly || test == "TestWriteCorpusReadsOnce" {
				return nil, fmt.Errorf("%s cannot waive required base-side test %s", missingAtBase, test)
			}
			absent[test] = path
		}
		if !found {
			return nil, fmt.Errorf("%s names %s, which declares no selected test", missingAtBase, entry)
		}
	}
	return absent, nil
}

// name is one name of an anchored alternation.
var name = regexp.MustCompile(`^(?:Test|Benchmark)[A-Za-z0-9_]*$`)

// patternNames lists the names an anchored -run or -bench alternation holds: ^Name$, ^(A|B)$ and
// ^(A|B) alike. A -bench pattern that selects rows of a benchmark (^Name$/^size=1MiB$/^warm$)
// holds the names of its first level, which are the package's own; the levels after it name rows.
// ^$, which matches no test, holds none. A pattern that is not such an alternation is refused,
// since the verdict could not then tell which names the command meant to run.
func patternNames(pattern string) ([]string, error) {
	pattern, _, _ = strings.Cut(pattern, "/")
	if pattern == "" || pattern == "^$" {
		return nil, nil
	}
	body, found := strings.CutPrefix(pattern, "^")
	if !found {
		return nil, fmt.Errorf("%q is not anchored at its start", pattern)
	}
	body = strings.TrimSuffix(body, "$")
	if inner, found := strings.CutPrefix(body, "("); found {
		closed, found := strings.CutSuffix(inner, ")")
		if !found {
			return nil, fmt.Errorf("%q opens a group it does not close", pattern)
		}
		body = closed
	}
	names := strings.Split(body, "|")
	for _, each := range names {
		if !name.MatchString(each) {
			return nil, fmt.Errorf("%q holds %q, which is no test or benchmark name", pattern, each)
		}
	}
	return names, nil
}

// readRuns reads the Job's runs.jsonl.
func readRuns(dir string) ([]runRecord, error) {
	file, err := os.Open(filepath.Join(dir, "runs.jsonl"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	var runs []runRecord
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		if len(lines.Bytes()) == 0 {
			continue
		}
		var run runRecord
		if err := json.Unmarshal(lines.Bytes(), &run); err != nil {
			return nil, fmt.Errorf("runs.jsonl: %w", err)
		}
		runs = append(runs, run)
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, fmt.Errorf("runs.jsonl names no command: the Job ran nothing")
	}
	return runs, nil
}

func outcomesMain(args []string) error {
	var mode, out, baseDir, headDir string
	set, err := flagsOf("outcomes", args, func(set *flag.FlagSet) {
		set.StringVar(&mode, "mode", "", "the Job's mode: baseline or acceptance")
		set.StringVar(&out, "out", "", "the directory holding runs.jsonl and each run's JSON")
		set.StringVar(&baseDir, "base-dir", "", "the base tree's packages/envoy directory")
		set.StringVar(&headDir, "head-dir", "", "the head tree's packages/envoy directory")
	})
	if err != nil {
		return err
	}
	if mode != "baseline" && mode != "acceptance" {
		return fmt.Errorf("%w: --mode is baseline or acceptance, not %q", errUsage, mode)
	}
	if out == "" || baseDir == "" || headDir == "" {
		return fmt.Errorf("%w: --out, --base-dir and --head-dir are required", errUsage)
	}
	if set.NArg() != 0 {
		return fmt.Errorf("%w: this mode takes no argument, and got %q", errUsage, set.Arg(0))
	}
	return outcomes(os.Stdout, mode, out, map[string]string{"base": baseDir, "head": headDir})
}

// outcomes judges every run of the Job and prints the table it judged.
func outcomes(w io.Writer, mode, out string, trees map[string]string) error {
	runs, err := readRuns(out)
	if err != nil {
		return err
	}
	var problems []string
	note := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	absent, err := absentAtBase(out, trees)
	if err != nil {
		note("%v", err)
	}
	declaredIn := map[string]map[string]bool{}
	ran := map[ranIn]bool{}
	table := tabwriter.NewWriter(w, 2, 8, 2, ' ', 0)
	if _, err := fmt.Fprintf(table, "tree\trun\ttest\tkind\twanted\tgot\n"); err != nil {
		return err
	}
	for _, run := range runs {
		if run.Mode != mode {
			note("run %s of %s was made in the %s mode, and this verdict is the %s mode's", run.Name, run.Tree, run.Mode, mode)
			continue
		}
		wanted, err := patternNames(run.Run)
		if err != nil {
			note("run %s of %s: -run %v", run.Name, run.Tree, err)
			continue
		}
		benched, err := patternNames(run.Bench)
		if err != nil {
			note("run %s of %s: -bench %v", run.Name, run.Tree, err)
			continue
		}
		// Every name of every anchored alternation is a test or a benchmark of its package, in
		// each tree the command runs in.
		for _, tree := range run.trees() {
			dir, known := trees[tree]
			if !known {
				note("run %s names the tree %s, which is neither base nor head", run.Name, tree)
				continue
			}
			key := tree + " " + run.Pkg
			if declaredIn[key] == nil {
				found, err := declared(filepath.Join(dir, run.Pkg))
				if err != nil {
					note("run %s: read %s of the %s tree: %v", run.Name, run.Pkg, tree, err)
					continue
				}
				declaredIn[key] = found
			}
			for _, each := range slices.Concat(wanted, benched) {
				if !declaredIn[key][each] && (tree != "base" || absent[each] == "") {
					note("run %s: %s declares no %s in the %s tree", run.Name, run.Pkg, each, tree)
				}
			}
		}
		for _, each := range slices.Concat(wanted, benched) {
			ran[ranIn{Name: each, Tree: run.Tree, Pkg: run.Pkg}] = true
			if test, known := planned[each]; known && test.Kind == headOnly && run.twoTree() {
				note("run %s runs in %s, and %s is head only", run.Name, run.Trees, each)
			}
		}
		read, err := readReading(filepath.Join(out, run.JSON))
		if err != nil {
			note("run %s of %s: %v", run.Name, run.Tree, err)
			continue
		}
		// A benchmark command runs no test, so its package's own pass is what holds it.
		if len(benched) > 0 && read.Action != "pass" {
			note("run %s of %s: the benchmark package ended %q, and its rows are no measurement", run.Name, run.Tree, read.Action)
		}
		judged, everyPass := 0, true
		for _, each := range wanted {
			kind := "existing"
			if test, known := planned[each]; known {
				kind = test.Kind.String()
			}
			file := absent[each]
			if run.Tree == "base" && file != "" {
				// The head's run of the same command names it in the table as absent here.
				continue
			}
			want := expect(each, run.Tree, mode)
			wantedWord := "a pass"
			if test, known := planned[each]; known && test.Kind == measuredReference {
				if run.Tree == "base" {
					wantedWord = "measured whole-production reference; no incremental parity credit"
				} else {
					wantedWord = "incremental + own-whole assertions; cross-tree equality required"
				}
			}
			if !want.Pass {
				wantedWord = "the failure on " + want.Row
				everyPass = false
			}
			judged++
			got := judge(read, each, want)
			if got == "" {
				got = "as wanted"
			} else {
				note("run %s of %s: %s: %s", run.Name, run.Tree, each, got)
			}
			if _, err := fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", run.Tree, run.Name, each, kind, wantedWord, got); err != nil {
				return err
			}
			if run.Tree == "head" && run.twoTree() && file != "" {
				if _, err := fmt.Fprintf(table, "base\t%s\t%s\t%s\tnothing\tabsent: the base declares no test from %s\n", run.Name, each, kind, file); err != nil {
					return err
				}
			}
		}
		// A package can fail after every named test passed, as a TestMain that reports leaked
		// services or undeclared writes does; where each name must pass, so must the package.
		if judged > 0 && everyPass && len(benched) == 0 && (read.Action != "pass" || run.Exit != 0) {
			note("run %s of %s: each named test must pass here, and the package ended %q with exit %d", run.Name, run.Tree, read.Action, run.Exit)
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if len(absent) > 0 {
		if _, err := fmt.Fprintf(w, "\nabsent observations at the base (%s): neither a base failure nor a parity pass\n", missingAtBase); err != nil {
			return err
		}
		for _, each := range slices.Sorted(maps.Keys(absent)) {
			if _, err := fmt.Fprintf(w, "  %s (%s)\n", each, absent[each]); err != nil {
				return err
			}
		}
	}
	// Every row of the table ran where its row holds it: in each tree it runs in and in the
	// package it names.
	for _, missing := range missingRuns(mode, slices.Sorted(maps.Keys(trees)), ran) {
		note("%s", missing)
	}
	needsEquality := false
	for key := range ran {
		needsEquality = needsEquality || planned[key.Name].Kind == measuredReference
	}
	if needsEquality {
		baseSource, baseErr := os.ReadFile(filepath.Join(out, "equality-base-source.txt"))
		headSource, headErr := os.ReadFile(filepath.Join(out, "equality-head-source.txt"))
		if baseErr != nil || headErr != nil {
			note("equality source provenance: base %v; head %v", baseErr, headErr)
		} else if err := equalityCompare(w, filepath.Join(out, "equality-inputs.jsonl"), filepath.Join(out, "equality-base.jsonl"), filepath.Join(out, "equality-head.jsonl"), strings.TrimSpace(string(baseSource)), strings.TrimSpace(string(headSource))); err != nil {
			note("required cross-tree equality: %v", err)
		}
	}
	if len(problems) == 0 {
		counted := map[string]bool{}
		for key := range ran {
			counted[key.Name] = true
		}
		_, err := fmt.Fprintf(w, "\noutcomes: %d runs, %d tests and benchmarks, %d of them absent at the base, every outcome as the table holds it\n", len(runs), len(counted), len(absent))
		return err
	}
	slices.Sort(problems)
	return fmt.Errorf("%d outcomes are not what the table holds:\n  %s", len(problems), strings.Join(problems, "\n  "))
}
