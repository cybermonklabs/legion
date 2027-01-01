package main

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func coversVersion(baseline pgmigrate.Migration, version int) bool {
	if baseline.Baseline == nil {
		return false
	}
	_, covered := slices.BinarySearchFunc(baseline.Baseline.Covers, version, func(c pgmigrate.Covered, version int) int { return cmp.Compare(c.Version, version) })
	return covered
}

func coveredVersions(baseline pgmigrate.Migration) []int {
	versions := make([]int, len(baseline.Baseline.Covers))
	for i, c := range baseline.Baseline.Covers {
		versions[i] = c.Version
	}
	return versions
}

func versionOf(file string) (int, bool) {
	number, _, _ := strings.Cut(file, "_")
	version, err := strconv.Atoi(number)
	return version, err == nil
}
