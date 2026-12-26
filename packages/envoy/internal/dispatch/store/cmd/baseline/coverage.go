package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func checkCoverage(source []pgmigrate.Migration, baseline pgmigrate.Migration) []finding {
	covers := baseline.Baseline.Covers
	if len(covers) == 0 {
		return []finding{{"coverage", fmt.Sprintf("the baseline %s names no file", baseline.Name)}}
	}
	highest := covers[len(covers)-1].Version
	older := map[int]pgmigrate.Covered{}
	for _, m := range source {
		if m.Baseline != nil {
			for _, c := range m.Baseline.Covers {
				older[c.Version] = c
			}
		}
	}
	named := map[int]pgmigrate.Covered{}
	for _, c := range covers {
		named[c.Version] = c
	}
	var findings []finding
	want := map[int]bool{}
	for _, m := range source {
		if m.Version >= baseline.Version {
			findings = append(findings, finding{"coverage", fmt.Sprintf("version %d of the source commit's set (%s) is not below the baseline's version %d", m.Version, m.Name, baseline.Version)})
		}
		if m.Baseline != nil || m.Version > highest {
			continue
		}
		want[m.Version] = true
		pinned, ok := older[m.Version]
		if !ok {
			pinned = pgmigrate.CoveredRecord(m)
		}
		got, ok := named[m.Version]
		switch {
		case !ok:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names no %s, a file of the source commit's set through the cut; want %s", m.Name, pinned.Line())})
		case got != pinned:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest pins %s; the source commit's runner records %s", got.Line(), pinned.Line())})
		}
	}
	for _, c := range covers {
		if !want[c.Version] {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names %s, which is no ordinary file of the source commit's set", c.Line())})
		}
	}
	return findings
}

func checkReleaseCoverage(release []pgmigrate.Migration, baseline pgmigrate.Migration) []finding {
	held := make(map[int]bool, len(release))
	for _, m := range release {
		if m.Baseline == nil {
			held[m.Version] = true
		}
	}
	var findings []finding
	for _, c := range baseline.Baseline.Covers {
		if !held[c.Version] {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names %s, which is no file of the set of its release %s; a baseline covers only files its release holds", c.Line(), baseline.Baseline.Release)})
		}
	}
	return findings
}
