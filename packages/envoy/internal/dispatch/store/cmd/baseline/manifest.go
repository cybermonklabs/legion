package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// expectedCovers is the manifest of a baseline of source, the set of the commit it is cut from,
// through the version through: each ordinary file of source at most through, in version order,
// with an older baseline's pinned record where one covers it, and with what the runner records of
// it (pgmigrate.CoveredRecord) otherwise.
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

// checkCoverage holds baseline's manifest to the pinned input prefix: expectedCovers of source, the
// set of the commit it was cut from with the applied texts its pinned driver reports, through the
// manifest's highest version. The manifest names each of those once, as expectedCovers pins it,
// and nothing else; and the baseline's version is above every version of source.
func checkCoverage(source []pgmigrate.Migration, baseline pgmigrate.Migration) []finding {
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
	for _, c := range covers {
		if !want[c.Version] {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names %s, which is no ordinary file of the source commit's set", c.Line())})
		}
	}
	return findings
}
