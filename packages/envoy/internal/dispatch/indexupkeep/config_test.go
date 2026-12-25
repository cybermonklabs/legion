package indexupkeep

import (
	"strings"
	"testing"
	"time"
)

// TestTheDefaultsAreTheSpecsMeasuredValues: the defaults the server's settings print and New
// fills are spec v14's: R8's bar 0.6, the build of 44 GiB with 4 workers ("The build setting is
// 44 GiB with 4 workers"), a disk need of 2.0 times the index, the 3 h restart window ("The restart
// window is 3 h"), the 20 h cycle deadline (R4) and the 1 h telemetry age (R11).
func TestTheDefaultsAreTheSpecsMeasuredValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		got, want any
	}{
		{"DefaultCPUBar", DefaultCPUBar, 0.6},
		{"DefaultBuildWorkers", DefaultBuildWorkers, 4},
		{"DefaultBuildMemory", DefaultBuildMemory, "44GB"},
		{"DefaultDiskFactor", DefaultDiskFactor, 2.0},
		{"DefaultRestartWindow", DefaultRestartWindow, 3 * time.Hour},
		{"DefaultCycleDeadline", DefaultCycleDeadline, 20 * time.Hour},
		{"DefaultFailingAge", DefaultFailingAge, time.Hour},
	} {
		if row.got != row.want {
			t.Errorf("%s = %v, want spec v14's %v", row.name, row.got, row.want)
		}
	}
	if err := ValidateBuildMemory(mustParseMemory(t, DefaultBuildMemory), DefaultBuildWorkers); err != nil {
		t.Errorf("the default build memory at the default workers is refused: %v", err)
	}
}

func mustParseMemory(t *testing.T, raw string) int64 {
	t.Helper()
	bytes, err := ParseMemory(raw)
	if err != nil {
		t.Fatal(err)
	}
	return bytes
}

// TestParseMemoryReadsPostgresUnits: a build memory is written as PostgreSQL writes
// maintenance_work_mem, a whole number and one of kB, MB, GB and TB, each 1024 of the one below;
// PostgreSQL's own largest value, 2147483647kB, is taken, and anything larger, a number with no
// unit, a unit PostgreSQL does not spell so, a fraction and a negative are refused, each naming
// what it was given.
func TestParseMemoryReadsPostgresUnits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw  string
		want int64
	}{
		{"44GB", 47244640256},
		{"2GB", 2147483648},
		{"512MB", 536870912},
		{"1024kB", 1048576},
		{"1TB", 1 << 40},
		{"2147483647kB", 2147483647 * 1024},
	} {
		if got, err := ParseMemory(row.raw); err != nil || got != row.want {
			t.Errorf("ParseMemory(%q) = %d, %v, want %d", row.raw, got, err, row.want)
		}
	}
	for _, raw := range []string{"2147483648kB", "2097152MB", "2049GB", "3TB", "44", "44gb", "44 GB", "1.5GB", "-1GB", "", "GB", "44GiB"} {
		if got, err := ParseMemory(raw); err == nil || !strings.Contains(err.Error(), "\""+raw+"\"") {
			t.Errorf("ParseMemory(%q) = %d, %v, want a refusal naming %q", raw, got, err, raw)
		}
	}
}

// TestBuildMemoryAboveFortyFourGiBIsRefusedWhileBuildsHaveWorkers: with 2 or 4 build workers,
// configuration takes a build memory up to 44 GiB and refuses one byte more, naming what the probe
// measured on the production tier: 47 GiB allocated at 2 and 4 workers and 47.25 GiB refused. With
// no workers a build takes no shared-memory segment, so 44 GiB and one byte, and PostgreSQL's own
// largest maintenance_work_mem, are taken, and one kB more than that is refused. A memory that is
// not positive is refused at any worker count.
func TestBuildMemoryAboveFortyFourGiBIsRefusedWhileBuildsHaveWorkers(t *testing.T) {
	t.Parallel()
	if BuildMemoryCeiling != 47244640256 {
		t.Fatalf("BuildMemoryCeiling = %d, want 44 GiB, 47244640256", BuildMemoryCeiling)
	}
	for _, workers := range []int{2, 4} {
		for _, bytes := range []int64{47244640256, 1 << 30} {
			if err := ValidateBuildMemory(bytes, workers); err != nil {
				t.Errorf("ValidateBuildMemory(%d, %d workers) = %v, want nil", bytes, workers, err)
			}
		}
		err := ValidateBuildMemory(47244640257, workers)
		if err == nil {
			t.Fatalf("ValidateBuildMemory(44 GiB + 1 byte, %d workers) = nil, want a refusal", workers)
		}
		for _, phrase := range []string{"47 GiB", "47.25 GiB", "44 GiB"} {
			if !strings.Contains(err.Error(), phrase) {
				t.Errorf("the refusal %q does not name %s", err, phrase)
			}
		}
	}
	for _, bytes := range []int64{47244640257, 2147483647 << 10} {
		if err := ValidateBuildMemory(bytes, 0); err != nil {
			t.Errorf("ValidateBuildMemory(%d, no workers) = %v, want nil: a build with no workers takes no shared-memory segment", bytes, err)
		}
	}
	if err := ValidateBuildMemory(2147483648<<10, 0); err == nil || !strings.Contains(err.Error(), "2147483647kB") {
		t.Errorf("ValidateBuildMemory(2147483648kB, no workers) = %v, want a refusal naming PostgreSQL's largest, 2147483647kB", err)
	}
	for _, workers := range []int{0, 2} {
		if err := ValidateBuildMemory(0, workers); err == nil {
			t.Errorf("ValidateBuildMemory(0, %d workers) = nil, want a refusal", workers)
		}
	}
}
