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

const NoBase = "no base: the lists are judged against the seed alone, which proves no shrink-only result"

type Report struct {
	Findings                 []string
	Notes                    []string
	Files, Sleeps            int
	HeadClasses, BaseClasses Classes
	Malformed                []string
}

type Run struct {
	Root  string
	Base  *Base
	Moves string
}

func (r Run) Judge() (Report, error) {
	var report Report
	tree, err := ReadScope(r.Root)
	if err != nil {
		return report, fmt.Errorf("cannot read the tree %s: %w", r.Root, err)
	}
	read := tree.ReadFiles()
	census, err := tree.Census(read)
	if err != nil {
		return report, fmt.Errorf("cannot read the tree %s: %w", r.Root, err)
	}
	report.count(census)
	lists, strays := tree.packageLists()
	for _, stray := range strays {
		report.Findings = append(report.Findings, strayFinding(stray, tree.packageOf(stray)))
	}
	report.Findings = append(report.Findings, centralHeld(r.Root)...)
	reading := map[string]bool{}
	for _, file := range read {
		reading[tree.packageOf(file)] = true
	}
	var kept []string
	for _, file := range lists {
		if reading[path.Dir(file)] {
			kept = append(kept, file)
		} else {
			report.Findings = append(report.Findings, noGoFinding(file))
		}
	}
	list, seed, ok := readLists(r.Root, kept, &report)
	if !ok {
		return report, nil
	}
	report.Findings = append(report.Findings, tree.placed(list)...)
	report.Findings = append(report.Findings, Check(census, list, tree.Groups(), func(file string) string { return ListOf(tree.packageOf(file)) })...)
	return report, judgeList(tree, list, seed, r.Base, r.Moves, &report)
}

func JudgeList(root string, base *Base, moves string) (Report, error) {
	var report Report
	tree, err := ReadScope(root)
	if err != nil {
		return report, fmt.Errorf("cannot read the lists' tree %s: %w", root, err)
	}
	report.Findings = append(report.Findings, centralHeld(root)...)
	lists, _ := tree.packageLists()
	list, seed, ok := readLists(root, lists, &report)
	if !ok {
		if base != nil {
			if was, err := base.lines(); err == nil {
				report.BaseClasses = classesOf(was)
			}
		}
		return report, nil
	}
	return report, judgeList(tree, list, seed, base, moves, &report)
}

func JudgePackage(root, dir, list string, strays, dirs, helpers, subpackages []string) (Report, error) {
	var report Report
	for _, stray := range strays {
		report.Findings = append(report.Findings, strayFinding(stray, dir))
	}
	tree, err := ReadScope(root)
	if err != nil {
		return report, fmt.Errorf("cannot read the package %s: %w", dir, err)
	}
	took := map[bool]string{true: "its test files and its non-test Go files", false: "its test files alone"}
	for _, each := range dirs {
		if reads, taken := tree.Helper(each), slices.Contains(helpers, each); reads != taken {
			report.Findings = append(report.Findings, fmt.Sprintf("%s: testsleep: the rule reads %s of %s, and the go_sleep_test of %s takes %s: make _HELPERS agree with HelperPackages", defsPath, took[reads], each, dir, took[taken]))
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
	var lines []Line
	if list != "" {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(list)))
		if err != nil {
			return report, fmt.Errorf("cannot read the package's list: %w", err)
		}
		parsed, err := ParseList(dir, list, string(content))
		if err != nil {
			report.Findings = append(report.Findings, rowFinding(list, err))
			return report, nil
		}
		if len(files) == 0 {
			report.Findings = append(report.Findings, noGoFinding(list))
			return report, nil
		}
		if len(parsed) == 0 {
			report.Findings = append(report.Findings, fmt.Sprintf("%s: testsleep: the list holds no line: delete the file", list))
		}
		for _, line := range parsed {
			if sub := slices.IndexFunc(subpackages, func(sub string) bool { _, below := under(line.Path, sub); return below }); sub >= 0 {
				report.Findings = append(report.Findings, fmt.Sprintf("%s: testsleep: %s is in the package %s, whose own %s lists it", line.at(), line.Path, subpackages[sub], ListOf(subpackages[sub])))
				continue
			}
			lines = append(lines, line)
		}
	}
	report.Findings = append(report.Findings, Check(census, lines, tree.Groups(), func(string) string { return ListOf(dir) })...)
	return report, nil
}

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
	report.Findings = append(report.Findings, SeedLines(list, seed, groups)...)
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
	if was, err := base.lines(); err == nil {
		report.BaseClasses = classesOf(was)
	}
	return nil
}

func readLists(root string, lists []string, report *Report) ([]Line, Seed, bool) {
	ok := true
	var all []Line
	for _, file := range lists {
		lines, err := readList(root, file, func(text string) ([]Line, error) { return ParseList(path.Dir(file), file, text) })
		switch {
		case err != nil:
			report.Findings = append(report.Findings, rowFinding(file, err))
			report.Malformed = append(report.Malformed, file)
			ok = false
		case len(lines) == 0:
			report.Findings = append(report.Findings, fmt.Sprintf("%s: testsleep: the list holds no line: delete the file", file))
		}
		all = append(all, lines...)
	}
	if twice := namedTwice(all); len(twice) > 0 {
		report.Findings = append(report.Findings, fmt.Sprintf("%s: testsleep: %s names %s too, and a file's lines are in one list, its package's", twice[1].at(), twice[0].at(), twice[0].Path))
	}
	seed, err := readList(root, SeedPath, ParseSeed)
	if err != nil {
		report.Findings = append(report.Findings, rowFinding(SeedPath, err))
		report.Malformed = append(report.Malformed, SeedPath)
		ok = false
	}
	return all, seed, ok
}

func (s Scope) placed(list []Line) []string {
	var findings []string
	for _, line := range list {
		if owner := s.packageOf(line.Path); owner != path.Dir(line.File) {
			findings = append(findings, fmt.Sprintf("%s: testsleep: %s is in the package %s, whose own %s lists it", line.at(), line.Path, owner, ListOf(owner)))
		}
	}
	return findings
}

func noGoFinding(list string) string {
	return fmt.Sprintf("%s: testsleep: the package holds no Go file the rule reads: delete this list", list)
}

func strayFinding(stray, dir string) string {
	return fmt.Sprintf("%s: testsleep: the list sits below the directory of its package %s and grants nothing: a package's list sits beside its BUILD file, so move its lines to %s and delete it", stray, dir, ListOf(dir))
}

func centralHeld(root string) []string {
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(CentralList))); err != nil {
		return nil
	}
	return []string{fmt.Sprintf("%s: testsleep: each package's %s holds its lines, beside its BUILD file: delete this list", CentralList, ListName)}
}

func (report *Report) count(census map[string][]Sleep) {
	for _, found := range census {
		report.Files++
		report.Sleeps += len(found)
	}
}

func readList[T any](root, file string, parse func(string) (T, error)) (T, error) {
	var zero T
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		return zero, err
	}
	return parse(string(content))
}
