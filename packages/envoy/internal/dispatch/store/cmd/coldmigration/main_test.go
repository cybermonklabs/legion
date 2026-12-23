package main

import "testing"

func TestAColdMigrationAboveTheBoundFailsNamingTheBlocksAndTheBound(t *testing.T) {
	t.Parallel()
	const bound = 900_000
	for _, row := range []struct {
		name   string
		blocks int64
		within bool
		lines  [2]string
	}{
		{"at the bound", bound, true, [2]string{
			"cold migration: 412 migrations of Dispatch's set hit or read 900000 blocks on an empty database; the bound is 900000",
			"cold migration: ok",
		}},
		{"a block above it", bound + 1, false, [2]string{
			"cold migration: 412 migrations of Dispatch's set hit or read 900001 blocks on an empty database; the bound is 900000",
			"cold migration: OVER THE BOUND: 900001 blocks is above 900000",
		}},
	} {
		within, lines := verdict(412, row.blocks, bound)
		if within != row.within || lines != row.lines {
			t.Errorf("%s: verdict(412, %d, %d) = %t, %q; want %t, %q", row.name, row.blocks, bound, within, lines, row.within, row.lines)
		}
	}
}
