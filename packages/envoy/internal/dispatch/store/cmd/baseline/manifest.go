package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"

	"github.com/sjawhar/envoy/internal/pgmigrate"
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
	older, isLater := pgmigrate.NewestBaseline(source)
	var newer []pgmigrate.Migration
	holdsCovered := true
	if isLater {
		newer = filesBetween(source, older, baseline)
		holdsCovered = !slices.ContainsFunc(older.Baseline.Covers, func(c pgmigrate.Covered) bool { return !holdsVersion(source, c.Version) })
	}
	roles, held := rolesMadeBy(baseline, lists.guards), pgmigrate.Statements(baseline.SQL)
	var findings []finding
	reported := map[string]bool{}
	report := func(what, text string) {
		if !reported[what] {
			reported[what] = true
			findings = append(findings, finding{"coverage", text})
		}
	}
	lacks := func(r repeat, advice string) {
		if !slices.Contains(held, r.statement) {
			report(r.statement, fmt.Sprintf("the baseline does not repeat a statement of %s whose work no dump carries: %s%s", r.file, r.statement, advice))
		}
	}
	judge := func(files []pgmigrate.Migration, takesRights bool, advice func(file string) string) {
		for _, g := range lists.guards {
			declared, err := guardStatements(files, cut, []guard{g})
			if err != nil {
				report(err.Error(), err.Error())
			}
			for _, statement := range declared {
				lacks(repeat{g.file, statement}, "")
			}
		}
		if !takesRights {
			return
		}
		revokes, err := plainRevokes(files, cut, lists.all(), roles)
		if err != nil {
			report(err.Error(), err.Error())
		}
		for _, r := range revokes {
			lacks(r, advice(r.file))
		}
	}
	judge(newer, true, func(file string) string {
		return fmt.Sprintf("\nA file with a higher number can take the object away. The newest baseline covers that file, so a new database runs %s after it. "+
			"Add the statement to the list guards of %s. In the test TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt, add the file to the list files, and after roles in the call of declaredForNothing", file, choicesPath)
	})
	judge(source, holdsCovered, func(string) string { return "" })
	return findings
}
