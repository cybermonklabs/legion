package dbgaugetest_test

import (
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge/dbgaugetest"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// defaultGuards is a start judged at the default settings: the default bar, a parallel build's
// cores (itself and its default workers), the default disk ratios, and an index of 300 GiB, with
// no pause, no relation near the freeze threshold and no other build.
func defaultGuards(statement indexupkeep.Statement, now time.Time) indexupkeep.GuardInput {
	return indexupkeep.GuardInput{
		Statement:       statement,
		OldestAge:       1_000_000,
		OldestName:      "public.t",
		FreezeThreshold: 150_000_000,
		Now:             now,
		CPUBar:          indexupkeep.DefaultCPUBar,
		StatementCores:  1 + indexupkeep.DefaultBuildWorkers,
		IndexBytes:      300 << 30,
		NewIndexRatio:   indexupkeep.DefaultNewIndexRatio,
		WALRatio:        indexupkeep.DefaultWALRatio,
		GrowthRatio:     indexupkeep.DefaultGrowthRatio,
	}
}

// TestThePassingReadingPassesEveryGuard: Admit admits each statement on PassingReading at the
// default settings. The control drops its free disk one byte below a 300 GiB rebuild's need and
// its reserve, and the rebuild is refused by disk while the cleanup vacuums, which need no disk,
// are still admitted.
func TestThePassingReadingPassesEveryGuard(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, statement := range []indexupkeep.Statement{indexupkeep.StatementRebuild, indexupkeep.StatementCleanup, indexupkeep.StatementCleanupVacuum} {
		reading := dbgaugetest.PassingReading(now)
		in := defaultGuards(statement, now)
		in.Reading = &reading
		if admission := indexupkeep.Admit(in); !admission.Admitted {
			t.Errorf("%s on the passing reading: refused by %s with %v, want admitted", statement, admission.Guard, admission.Reading)
		}
	}
	reading := dbgaugetest.PassingReading(now)
	in := defaultGuards(indexupkeep.StatementRebuild, now)
	need := int64(math.Round(float64(in.IndexBytes)*in.NewIndexRatio)) + int64(math.Round(float64(in.IndexBytes)*in.WALRatio)) +
		int64(math.Round(float64(in.IndexBytes)*in.GrowthRatio))
	reading.FreeBytes = reading.ReserveBytes + need - 1
	for _, statement := range []indexupkeep.Statement{indexupkeep.StatementRebuild, indexupkeep.StatementCleanup, indexupkeep.StatementCleanupVacuum} {
		in := defaultGuards(statement, now)
		in.Reading = &reading
		admission := indexupkeep.Admit(in)
		if statement == indexupkeep.StatementRebuild && (admission.Admitted || admission.Guard != indexupkeep.GuardDisk) {
			t.Errorf("a rebuild with free disk one byte short of its need: admitted %t, guard %q, want refused by disk", admission.Admitted, admission.Guard)
		}
		if statement != indexupkeep.StatementRebuild && !admission.Admitted {
			t.Errorf("%s with free disk short of a rebuild's need: refused by %s, want admitted (low disk refuses only a rebuild)", statement, admission.Guard)
		}
	}
}
