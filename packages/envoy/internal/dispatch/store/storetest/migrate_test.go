package storetest

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestAVersionLeftOutTakesTheBaselinesThatCoverItAlong(t *testing.T) {
	t.Parallel()
	baseline := func(version int, covers ...int) pgmigrate.Migration {
		m := pgmigrate.Migration{Version: version, Name: fmt.Sprintf("%d_baseline", version), Baseline: &pgmigrate.Baseline{}}
		for _, covered := range covers {
			m.Baseline.Covers = append(m.Baseline.Covers, pgmigrate.Covered{Version: covered})
		}
		return m
	}
	set := []pgmigrate.Migration{{Version: 1}, {Version: 2}, {Version: 3}, baseline(10, 1), baseline(20, 1, 2, 3), {Version: 30}}
	for _, row := range []struct {
		name        string
		lacks, want []int
	}{
		{"no version", nil, []int{1, 2, 3, 10, 20, 30}},
		{"a version that both baselines cover", []int{1}, []int{2, 3, 30}},
		{"a version that the newer baseline alone covers", []int{2}, []int{1, 3, 10, 30}},
		{"a version that no baseline covers", []int{30}, []int{1, 2, 3, 10, 20}},
		{"two versions", []int{3, 30}, []int{1, 2, 10}},
	} {
		if got := VersionsWithout(set, row.lacks...); !slices.Equal(got, row.want) {
			t.Errorf("without %s, a database can record %v; want %v", row.name, got, row.want)
		}
	}
}
