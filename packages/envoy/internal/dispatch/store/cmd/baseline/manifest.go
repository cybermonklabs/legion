package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func expectedCovers(source []pgmigrate.Migration, through int) []pgmigrate.Covered {
	var covers []pgmigrate.Covered
	newest, ok := pgmigrate.NewestBaseline(source)
	if ok {
		covers = slices.Clone(newest.Baseline.Covers)
	}
	for _, m := range source {
		if m.Baseline == nil && m.Version <= through && !coversVersion(newest, m.Version) {
			covers = append(covers, pgmigrate.CoveredRecord(m))
		}
	}
	slices.SortFunc(covers, func(a, b pgmigrate.Covered) int { return cmp.Compare(a.Version, b.Version) })
	return covers
}

func checkCoverage(log io.Writer, source []pgmigrate.Migration, baseline pgmigrate.Migration, lists declarations) []finding {
	covers := baseline.Baseline.Covers
	if len(covers) == 0 {
		return []finding{{"coverage", fmt.Sprintf("the baseline %s names no file", baseline.Name)}}
	}
	var findings []finding
	for _, m := range source {
		if m.Version >= baseline.Version {
			findings = append(findings, finding{"coverage", fmt.Sprintf("version %d of the source commit's set (%s) is not below the baseline's version %d", m.Version, m.Name, baseline.Version)})
		}
	}
	named := map[int]pgmigrate.Covered{}
	for _, c := range covers {
		named[c.Version] = c
	}
	cut := covers[len(covers)-1].Version
	want := map[int]bool{}
	for _, pinned := range expectedCovers(source, cut) {
		want[pinned.Version] = true
		got, ok := named[pinned.Version]
		switch {
		case !ok:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names no version %d, a file of the source commit's set through the cut; want %s", pinned.Version, pinned.Line())})
		case got != pinned:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest pins %s; the source commit's runner records %s", got.Line(), pinned.Line())})
		}
	}
	findings = append(findings, checkDeclared(source, baseline, cut, lists)...)
	findings = append(findings, checkRepeats(log, source, baseline, lists)...)
	for _, c := range covers {
		if !want[c.Version] {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names %s, which is no ordinary file of the source commit's set, and the newest baseline there does not name it", c.Line())})
		}
	}
	return findings
}

func checkDeclared(source []pgmigrate.Migration, baseline pgmigrate.Migration, cut int, lists declarations) []finding {
	var newer []pgmigrate.Migration
	if older, ok := pgmigrate.NewestBaseline(source); ok {
		newer = filesBetween(source, older, baseline)
	}
	roles, held := rolesMadeBy(baseline, lists.guards), pgmigrate.Statements(baseline.SQL)
	asked := func(files []pgmigrate.Migration) (declared, revokes []string, problems []error) {
		declared, err := guardStatements(files, cut, lists.guards)
		if err != nil {
			problems = append(problems, err)
		}
		if revokes, err = plainRevokes(files, cut, lists.all(), roles); err != nil {
			problems = append(problems, err)
		}
		return declared, revokes, problems
	}
	maker := func(statement string) string {
		for _, m := range source {
			if declared, revokes, _ := asked([]pgmigrate.Migration{m}); slices.Contains(declared, statement) || slices.Contains(revokes, statement) {
				return m.Name
			}
		}
		return "the source commit"
	}
	var findings []finding
	reported := map[string]bool{}
	report := func(what, text string) {
		if !reported[what] {
			reported[what] = true
			findings = append(findings, finding{"coverage", text})
		}
	}
	for _, files := range [][]pgmigrate.Migration{newer, source} {
		declared, revokes, problems := asked(files)
		for _, problem := range problems {
			report(problem.Error(), problem.Error())
		}
		for _, statement := range slices.Concat(declared, revokes) {
			if slices.Contains(held, statement) || reported[statement] {
				continue
			}
			file := maker(statement)
			text := fmt.Sprintf("the baseline does not repeat a statement of %s whose work no dump carries: %s", file, statement)
			if slices.ContainsFunc(newer, func(m pgmigrate.Migration) bool { return m.Name == file }) && !slices.Contains(declared, statement) {
				text += fmt.Sprintf("\nA file with a higher number can take the object away. The newest baseline covers that file, so a new database runs %s after it. "+
					"Add the statement to the list guards of %s. In the test TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt, add the file to the list files, and after roles in the call of declaredForNothing", file, choicesPath)
			}
			report(statement, text)
		}
	}
	return findings
}
