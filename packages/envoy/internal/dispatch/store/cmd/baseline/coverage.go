package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// checkCoverage holds baseline's manifest to the pinned input prefix: source, the set of the
// commit it was cut from, with the applied texts its pinned driver reports, through
// the manifest's highest version. Each ordinary file there is named once, with what the runner
// records of it (pgmigrate.CoveredRecord), or with an older baseline's pinned record for a file
// that one names, and nothing else is; and the baseline's version is above every version of source.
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

// checkReleaseCoverage holds baseline's manifest to release, the set of the release its header
// pins, a release production runs: each file it names is an ordinary file of that set. A later
// migration may rely on what a covered file made, such as a key, which only a file every deployed
// database has run holds for sure; the source commit can hold a file no release has shipped.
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
