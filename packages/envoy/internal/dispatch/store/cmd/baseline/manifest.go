package main

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func expectedCovers(source []pgmigrate.Migration, through int) []pgmigrate.Covered {
	older := map[int]pgmigrate.Covered{}
	for _, m := range source {
		if m.Baseline != nil {
			for _, c := range m.Baseline.Covers {
				older[c.Version] = c
			}
		}
	}
	var covers []pgmigrate.Covered
	for _, m := range source {
		if m.Baseline != nil || m.Version > through {
			continue
		}
		pinned, ok := older[m.Version]
		if !ok {
			pinned = pgmigrate.CoveredRecord(m)
		}
		covers = append(covers, pinned)
	}
	return covers
}

func checkCoverage(source []pgmigrate.Migration, baseline pgmigrate.Migration, declared []guard) []finding {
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
	held := pgmigrate.Statements(baseline.SQL)
	named := map[int]pgmigrate.Covered{}
	for _, c := range covers {
		named[c.Version] = c
	}
	want := map[int]bool{}
	for _, pinned := range expectedCovers(source, covers[len(covers)-1].Version) {
		want[pinned.Version] = true
		got, ok := named[pinned.Version]
		switch {
		case !ok:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names no version %d, a file of the source commit's set through the cut; want %s", pinned.Version, pinned.Line())})
		case got != pinned:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest pins %s; the source commit's runner records %s", got.Line(), pinned.Line())})
		}
	}
	cut := covers[len(covers)-1].Version
	repeated, err := guardStatements(source, cut, declared)
	if err != nil {
		findings = append(findings, finding{"coverage", err.Error()})
	}
	_, _, _, roles := byPlace(source, cut, declared)
	spared, err := guardStatements(source, cut, dumpedBlocks)
	if err != nil {
		findings = append(findings, finding{"coverage", err.Error()})
	}
	revokes, err := plainRevokes(source, cut, slices.Concat(repeated, spared), roles)
	if err != nil {
		findings = append(findings, finding{"coverage", err.Error()})
	}
	for _, statement := range slices.Concat(repeated, revokes) {
		if !slices.Contains(held, statement) {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the baseline does not repeat a statement whose work no dump carries: %s", statement)})
		}
	}
	for _, c := range covers {
		if !want[c.Version] {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names %s, which is no ordinary file of the source commit's set", c.Line())})
		}
	}
	return findings
}
