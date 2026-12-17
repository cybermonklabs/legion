package indexupkeep

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

const gigabyte = int64(1_000_000_000)

// admittingInput is a rebuild's input that every guard admits: unpaused, the oldest relation below
// the freeze threshold, no other build, a fresh reading with room on disk and under the CPU bar.
func admittingInput(now time.Time) GuardInput {
	return GuardInput{
		Statement:       StatementRebuild,
		OldestAge:       100_000_000,
		OldestName:      "public.t",
		FreezeThreshold: 150_000_000,
		Reading: &dbgauge.Reading{
			ProvisionedBytes: 864 * gigabyte, FreeBytes: 500 * gigabyte, ReserveBytes: 25 * gigabyte,
			GrowableBytes: 1000 * gigabyte, CurrentCores: 16, BusyCores: 2, NewestSample: now.Add(-time.Minute), ReadAt: now,
		},
		Now:            now,
		CPUBar:         0.6,
		StatementCores: 3,
		IndexBytes:     50 * gigabyte,
		DiskFactor:     2.0,
	}
}

// TestTheGuardsRefuseInOrderAndNameTheirReading holds Admit to the rows of cf-rebuild's case d. A
// rebuild needs free disk, less the reserve, for its need, the index's present size times the disk
// factor, and room automatic storage increase could add later counts for nothing: 90 GB free
// against a need of 100 GB (50 GB × 2.0) with 1 TB growable is refused by disk, with the size, the
// factor and the need in the reading. Load refuses busy cores plus the statement's at or past the
// bar times the current cores (9.0 + 1 against 0.6 × 16 = 9.6), and a newest sample more than 6
// minutes old. A failed or missing reading is refused by gauge, a relation past the freeze
// threshold by freezing, another build in this database by other_builds, and the pause by pause;
// the guards refuse in that order. The cycle's cleanup and a cleanup_vacuum call take the pause
// alone: with every other guard failing they are admitted, their reading the pause's.
func TestTheGuardsRefuseInOrderAndNameTheirReading(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 5, 0, 0, 0, time.UTC)
	admitted := Admit(admittingInput(now))
	if !admitted.Admitted || admitted.Guard != "" {
		t.Fatalf("the admitting input = %+v, want admitted", admitted)
	}
	for _, key := range []string{"free_bytes", "reserve_bytes", "growable_bytes", "index_bytes", "disk_factor", "need_bytes",
		"busy_cores", "statement_cores", "current_cores", "bar", "newest_sample", "oldest_relation", "oldest_age"} {
		if _, ok := admitted.Reading[key]; !ok {
			t.Errorf("an admitted rebuild's reading has no %s: %v", key, admitted.Reading)
		}
	}

	type row struct {
		name    string
		edit    func(*GuardInput)
		guard   Guard
		reading map[string]any
	}
	for _, r := range []row{
		{"disk: 90 GB free against 100 GB needed, 1 TB growable", func(in *GuardInput) {
			in.Reading.FreeBytes, in.Reading.ReserveBytes, in.Reading.GrowableBytes = 90*gigabyte, 0, 1000*gigabyte
		}, GuardDisk, map[string]any{"free_bytes": 90 * gigabyte, "growable_bytes": 1000 * gigabyte,
			"index_bytes": 50 * gigabyte, "disk_factor": 2.0, "need_bytes": 100 * gigabyte}},
		{"disk: the reserve is not free disk", func(in *GuardInput) {
			in.Reading.FreeBytes, in.Reading.ReserveBytes = 120*gigabyte, 25*gigabyte
		}, GuardDisk, map[string]any{"free_bytes": 120 * gigabyte, "reserve_bytes": 25 * gigabyte}},
		{"disk: exactly the need is room", func(in *GuardInput) {
			in.Reading.FreeBytes, in.Reading.ReserveBytes = 125*gigabyte, 25*gigabyte
		}, "", nil},
		{"load: 9.0 busy and 1 more at a bar of 0.6 × 16", func(in *GuardInput) {
			in.Reading.BusyCores, in.StatementCores = 9.0, 1
		}, GuardLoad, map[string]any{"busy_cores": 9.0, "statement_cores": 1.0, "current_cores": 16.0, "bar": 0.6}},
		{"load: 8.5 busy and 1 more fits under 9.6", func(in *GuardInput) {
			in.Reading.BusyCores, in.StatementCores = 8.5, 1
		}, "", nil},
		{"load: a newest sample 7 minutes old", func(in *GuardInput) {
			in.Reading.NewestSample = now.Add(-7 * time.Minute)
		}, GuardLoad, map[string]any{"newest_sample": now.Add(-7 * time.Minute)}},
		{"load: a newest sample 6 minutes old is fresh", func(in *GuardInput) {
			in.Reading.NewestSample = now.Add(-6 * time.Minute)
		}, "", nil},
		{"gauge: a failed reading", func(in *GuardInput) {
			in.Reading, in.GaugeErr = nil, errors.New("timeSeries.list answered 403")
		}, GuardGauge, map[string]any{"error": "timeSeries.list answered 403"}},
		{"gauge: no reading at all", func(in *GuardInput) { in.Reading = nil }, GuardGauge, nil},
		{"freezing: a relation past the threshold", func(in *GuardInput) {
			in.OldestAge = in.FreezeThreshold + 1
		}, GuardFreezing, map[string]any{"oldest_relation": "public.t", "oldest_age": int64(150_000_001), "freeze_threshold": int64(150_000_000)}},
		{"freezing: a relation at the threshold has not passed it", func(in *GuardInput) {
			in.OldestAge = in.FreezeThreshold
		}, "", nil},
		{"other_builds: one other build in this database", func(in *GuardInput) { in.OtherBuilds = 1 }, GuardOtherBuilds, map[string]any{"other_builds": 1}},
		{"pause", func(in *GuardInput) { in.Paused = true }, GuardPause, map[string]any{"paused": true}},
		{"order: every guard failing is refused by pause", func(in *GuardInput) {
			in.Paused, in.OldestAge, in.OtherBuilds, in.Reading.FreeBytes, in.Reading.BusyCores = true, in.FreezeThreshold+1, 1, 0, 100
		}, GuardPause, nil},
		{"order: with no pause, by freezing", func(in *GuardInput) {
			in.OldestAge, in.OtherBuilds, in.Reading.FreeBytes, in.Reading.BusyCores = in.FreezeThreshold+1, 1, 0, 100
		}, GuardFreezing, nil},
		{"order: then other_builds", func(in *GuardInput) {
			in.OtherBuilds, in.Reading.FreeBytes, in.Reading.BusyCores = 1, 0, 100
		}, GuardOtherBuilds, nil},
		{"order: then gauge", func(in *GuardInput) {
			in.Reading, in.GaugeErr = nil, errors.New("no gauge")
		}, GuardGauge, nil},
		{"order: then load", func(in *GuardInput) {
			in.Reading.FreeBytes, in.Reading.BusyCores = 0, 100
		}, GuardLoad, nil},
		{"the cycle's cleanup with every guard but the pause failing", func(in *GuardInput) {
			in.Statement, in.StatementCores, in.OldestAge, in.OtherBuilds = StatementCleanup, 1, in.FreezeThreshold+1, 1
			in.Reading, in.GaugeErr = nil, errors.New("timeSeries.list answered 403")
		}, "", map[string]any{"paused": false}},
		{"the cycle's cleanup with no disk free and the instance past its bar", func(in *GuardInput) {
			in.Statement, in.StatementCores, in.Reading.FreeBytes, in.Reading.BusyCores = StatementCleanup, 1, 0, 100
			in.Reading.NewestSample = now.Add(-time.Hour)
		}, "", map[string]any{"paused": false}},
		{"the cycle's cleanup paused", func(in *GuardInput) {
			in.Statement, in.StatementCores, in.Paused = StatementCleanup, 1, true
		}, GuardPause, map[string]any{"paused": true}},
		{"cleanup_vacuum with every guard but the pause failing", func(in *GuardInput) {
			in.Statement, in.StatementCores, in.OldestAge, in.OtherBuilds = StatementCleanupVacuum, 1, in.FreezeThreshold+1, 1
			in.Reading, in.GaugeErr = nil, errors.New("timeSeries.list answered 403")
		}, "", map[string]any{"paused": false}},
		{"cleanup_vacuum with no disk free and the instance past its bar", func(in *GuardInput) {
			in.Statement, in.StatementCores, in.Reading.FreeBytes, in.Reading.BusyCores = StatementCleanupVacuum, 1, 0, 100
			in.Reading.NewestSample = now.Add(-time.Hour)
		}, "", map[string]any{"paused": false}},
		{"cleanup_vacuum paused", func(in *GuardInput) {
			in.Statement, in.StatementCores, in.Paused = StatementCleanupVacuum, 1, true
		}, GuardPause, map[string]any{"paused": true}},
	} {
		t.Run(r.name, func(t *testing.T) {
			in := admittingInput(now)
			reading := *in.Reading
			in.Reading = &reading
			r.edit(&in)
			got := Admit(in)
			if got.Admitted != (r.guard == "") || got.Guard != r.guard {
				t.Fatalf("Admit = %+v, want guard %q (admitted %t)", got, r.guard, r.guard == "")
			}
			for key, want := range r.reading {
				if value, ok := got.Reading[key]; !ok || !sameReading(value, want) {
					t.Errorf("the reading's %s = %v (%T), want %v (%T); the reading: %v", key, value, value, want, want, got.Reading)
				}
			}
			if !got.Admitted && !strings.HasPrefix(describe(got), string(r.guard)+":") {
				t.Errorf("describe = %q, want it to start with %q", describe(got), string(r.guard)+":")
			}
		})
	}
}

// sameReading compares a reading's value with a row's, whatever integer or float type each holds.
func sameReading(got, want any) bool {
	number := func(v any) (float64, bool) {
		switch n := v.(type) {
		case int:
			return float64(n), true
		case int64:
			return float64(n), true
		case float64:
			return n, true
		}
		return 0, false
	}
	if g, ok := number(got); ok {
		w, ok := number(want)
		return ok && g == w
	}
	if g, ok := got.(time.Time); ok {
		w, ok := want.(time.Time)
		return ok && g.Equal(w)
	}
	return got == want
}
