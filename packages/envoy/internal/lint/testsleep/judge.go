package testsleep

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
)

// NoBase is the note of a run with no base: what it judged in place of the list at the base.
const NoBase = "no base: the list is judged against the seed alone, which proves no shrink-only result"

// Report is what a judgment found: each finding, one line in the form
// "<file>[:<line>[:<column>]]: testsleep: <detail>"; the notes, what it did not judge and why; the
// census, the files the rule read that hold a real-clock sleep and their sleeps; and, of a judgment
// of the list, its lines and sleeps per category at the head and at the base, nil at the base
// where the run has no base or the base's list is #6934's, which has no categories.
type Report struct {
	Findings                 []string
	Notes                    []string
	Files, Sleeps            int
	HeadClasses, BaseClasses Classes
}

// Run is a judgment of a whole tree, a checkout, by the rule: what each directory's sleep test
// (JudgePackage) and the list's test (JudgeList) judge, in one run.
type Run struct {
	// Root is the checkout's root.
	Root string
	// Base is the list and the seed at the change's base, nil for a run with no base.
	Base *Base
	// Moves is the maps since the base in the order they apply (Scope.WithMoves), "" for none.
	Moves string
}

// Judge reads the tree at Root (ReadScope), the list and the seed there, and judges each file
// against its lines (Check) and the list as JudgeList does. A list or seed it cannot parse is a
// finding. A tree, a map or a base list or seed it cannot read is an error.
func (r Run) Judge() (Report, error) {
	var report Report
	tree, err := ReadScope(r.Root)
	if err != nil {
		return report, fmt.Errorf("cannot read the tree %s: %w", r.Root, err)
	}
	census, err := tree.Census(tree.ReadFiles())
	if err != nil {
		return report, fmt.Errorf("cannot read the tree %s: %w", r.Root, err)
	}
	report.count(census)
	list, seed, ok := readLists(tree, r.Root, &report)
	if !ok {
		return report, nil
	}
	report.Findings = Check(census, list, tree.Groups())
	return report, judgeList(tree, list, seed, r.Base, r.Moves, &report)
}

// JudgeList judges the list and the seed alone, as the files at root hold them: their form
// (ParseList, ParseSeed), the list's Pending and Convertible lines against the seed (SeedLines),
// and the list and the seed against those at base (Compare), following moves, the maps since the
// base in the order they apply (Scope.WithMoves), or, with no base, the list against the seed alone
// (SeedBound). A list or seed it cannot parse is a finding; a map or a base list or seed it cannot
// read is an error.
func JudgeList(root string, base *Base, moves string) (Report, error) {
	var report Report
	tree, err := ReadScope(root)
	if err != nil {
		return report, fmt.Errorf("cannot read the list's tree %s: %w", root, err)
	}
	list, seed, ok := readLists(tree, root, &report)
	if !ok {
		return report, nil
	}
	return report, judgeList(tree, list, seed, base, moves, &report)
}

// JudgePackage judges the files of one Bazel package that the rule reads, against rows, the list's
// lines for that package (Rows): each sleep past its file's allowance and each allowance above its
// file's sleeps (Check), so a line whose file the package no longer holds, or holds where the rule
// does not read it, fails. root is the repository's root or the directory of a Bazel test's data,
// dir the package's directory, which findings name, and dirs the directories of the package's Go
// files, the package's own and those of its subdirectories that no package of their own holds.
// helpers are the directories of dirs whose non-test Go files the test took, and each directory of
// dirs is one exactly where the rule reads its non-test Go files (Scope.Helper). Rows it cannot
// parse are a finding; a file it cannot read is an error.
func JudgePackage(root, dir, rows string, dirs, helpers []string) (Report, error) {
	var report Report
	tree, err := ReadScope(root)
	if err != nil {
		return report, fmt.Errorf("cannot read the package %s: %w", dir, err)
	}
	took := map[bool]string{true: "its test files and its non-test Go files", false: "its test files alone"}
	for _, each := range dirs {
		if reads, taken := tree.Helper(each), slices.Contains(helpers, each); reads != taken {
			report.Findings = append(report.Findings, fmt.Sprintf("%s/defs.bzl: testsleep: the rule reads %s of %s, and the go_sleep_test of %s takes %s: make _HELPERS agree with HelperPackages", path.Dir(ListPath), took[reads], each, dir, took[taken]))
		}
	}
	var files []string
	for _, file := range tree.ReadFiles() {
		if slices.Contains(dirs, path.Dir(file)) {
			files = append(files, file)
		}
	}
	census, err := tree.Census(files)
	if err != nil {
		return report, err
	}
	report.count(census)
	list, err := tree.ParseList(rows)
	if err != nil {
		report.Findings = append(report.Findings, fmt.Sprintf("%s: testsleep: the lines of %s: %v", ListPath, dir, err))
		return report, nil
	}
	report.Findings = append(report.Findings, Check(census, list, tree.Groups())...)
	return report, nil
}

// judgeList judges list and seed by their form and against base (JudgeList), into report. The tree
// it follows moves through holds the files the list and the seed name.
func judgeList(tree Scope, list []Line, seed Seed, base *Base, moves string, report *Report) error {
	named := map[string]bool{}
	for _, line := range list {
		named[line.Path] = true
	}
	for file := range seed {
		named[file] = true
	}
	tree, err := tree.naming(slices.Collect(maps.Keys(named))).WithMoves(cmp.Or(moves, "[]"))
	if err != nil {
		return err
	}
	groups := tree.Groups()
	report.HeadClasses = classesOf(list)
	report.Findings = append(report.Findings, SeedLines(list, seed)...)
	if base == nil {
		report.Notes = append(report.Notes, NoBase)
		if seed != nil {
			report.Findings = append(report.Findings, SeedBound(list, seed, groups)...)
		}
		return nil
	}
	compared, note, err := Compare(list, seed, *base, groups)
	if err != nil {
		return err
	}
	report.Findings = append(report.Findings, compared...)
	if note != "" {
		report.Notes = append(report.Notes, note)
	}
	if baseList, err := tree.ParseList(base.List); err == nil {
		report.BaseClasses = classesOf(baseList)
	}
	return nil
}

// readLists reads and parses the list and the seed at root; where either does not parse, it puts the
// reason in report's findings and answers false.
func readLists(tree Scope, root string, report *Report) ([]Line, Seed, bool) {
	list, listErr := readList(root, ListPath, tree.ParseList)
	seed, seedErr := readList(root, SeedPath, tree.ParseSeed)
	for _, each := range []struct {
		file string
		err  error
	}{{ListPath, listErr}, {SeedPath, seedErr}} {
		if each.err != nil {
			report.Findings = append(report.Findings, fmt.Sprintf("%s: testsleep: %v", each.file, each.err))
		}
	}
	return list, seed, listErr == nil && seedErr == nil
}

// count puts the census's files and sleeps in the report.
func (report *Report) count(census map[string][]Sleep) {
	for _, found := range census {
		report.Files++
		report.Sleeps += len(found)
	}
}

// readList reads and parses the file at file, relative to root. A missing file is an error, so a
// judgment whose tree lacks the list or the seed fails rather than judge an empty one.
func readList[T any](root, file string, parse func(string) (T, error)) (T, error) {
	var zero T
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		return zero, err
	}
	return parse(string(content))
}
