package main

import (
	"testing"
	"time"
)

// The verdict holds at its boundary: a cold migration that uses exactly the bound of CPU time
// passes, one a nanosecond more fails, and the failing line names both the time and the bound, so
// a red step says by how much the migration missed without a second run.
func TestAColdMigrationAboveTheBoundFailsNamingTheTimeAndTheBound(t *testing.T) {
	t.Parallel()
	const bound = 20 * time.Second
	measured := "cold migration: 412 migrations of Dispatch's set in 20 s of CPU time on an empty database; the bound is 20s"
	for _, row := range []struct {
		name   string
		took   time.Duration
		within bool
		lines  [2]string
	}{
		{"at the bound", bound, true, [2]string{measured, "cold migration: ok"}},
		{"a nanosecond above it", bound + time.Nanosecond, false, [2]string{
			"cold migration: 412 migrations of Dispatch's set in 20.000000001 s of CPU time on an empty database; the bound is 20s",
			"cold migration: OVER THE BOUND: 20.000000001 s of CPU time is above 20s",
		}},
	} {
		within, lines := verdict(412, row.took, bound)
		if within != row.within || lines != row.lines {
			t.Errorf("%s: verdict(412, %s, %s) = %t, %q; want %t, %q", row.name, row.took, bound, within, lines, row.within, row.lines)
		}
	}
}
