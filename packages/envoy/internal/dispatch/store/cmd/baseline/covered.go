package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func coversVersion(baseline pgmigrate.Migration, version int) bool {
	return slices.Contains(coveredVersions(baseline), version)
}

func coveredVersions(baseline pgmigrate.Migration) []int {
	if baseline.Baseline == nil {
		return nil
	}
	versions := make([]int, len(baseline.Baseline.Covers))
	for i, c := range baseline.Baseline.Covers {
		versions[i] = c.Version
	}
	return versions
}
