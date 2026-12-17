package indexupkeep

import (
	"strings"
	"testing"
)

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

// TestBuildMemoryAboveFortyFourGiBIsRefused: configuration takes a build memory up to 44 GiB and
// refuses one byte more, naming what the probe measured on the production tier: 47 GiB allocated
// at 2 and 4 workers and 47.25 GiB refused.
func TestBuildMemoryAboveFortyFourGiBIsRefused(t *testing.T) {
	t.Parallel()
	if BuildMemoryCeiling != 47244640256 {
		t.Fatalf("BuildMemoryCeiling = %d, want 44 GiB, 47244640256", BuildMemoryCeiling)
	}
	if err := ValidateBuildMemory(47244640256); err != nil {
		t.Errorf("ValidateBuildMemory(44 GiB) = %v, want nil", err)
	}
	if err := ValidateBuildMemory(1 << 30); err != nil {
		t.Errorf("ValidateBuildMemory(1 GiB) = %v, want nil", err)
	}
	err := ValidateBuildMemory(47244640257)
	if err == nil {
		t.Fatal("ValidateBuildMemory(44 GiB + 1 byte) = nil, want a refusal")
	}
	for _, phrase := range []string{"47 GiB", "47.25 GiB", "44 GiB"} {
		if !strings.Contains(err.Error(), phrase) {
			t.Errorf("the refusal %q does not name %s", err, phrase)
		}
	}
	if err := ValidateBuildMemory(0); err == nil {
		t.Error("ValidateBuildMemory(0) = nil, want a refusal")
	}
}
