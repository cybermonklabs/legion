package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

// The verdict holds at its boundary: a cold migration of exactly the bound's blocks passes, one
// block more fails, and the failing line names both the count and the bound, so a red step says by
// how much the migration missed without a second run.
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

// A calibration measures the figures a bound is set from, so it takes no bound: --calibrate beside
// --bound is refused, by a line of the command's own that names both flags, before anything
// connects; a run with neither flag is refused by a line that names --bound. Neither refusal
// prints the URL, which carries the server's password.
func TestACalibrationTakesNoBound(t *testing.T) {
	t.Parallel()
	const canary = "not-a-secret-calibration"
	server := "postgres://postgres:" + canary + "@127.0.0.1:1/postgres?sslmode=disable"
	for _, row := range []struct {
		name  string
		args  []string
		names []string
	}{
		{"--calibrate with --bound", []string{"--calibrate", "--bound", "900000", urlFlag, server}, []string{"--calibrate", "--bound"}},
		{"neither flag", []string{urlFlag, server}, []string{"--bound"}},
	} {
		var stdout, stderr bytes.Buffer
		code := run(row.args, &stdout, &stderr)
		if code != exitUnmeasured {
			t.Errorf("%s: run exited %d, want %d; stderr:\n%s", row.name, code, exitUnmeasured, stderr.String())
		}
		if stdout.Len() > 0 {
			t.Errorf("%s: run printed on stdout:\n%s", row.name, stdout.String())
		}
		named := false
		for line := range strings.Lines(stderr.String()) {
			if strings.HasPrefix(line, "cold migration: ") && !slices.ContainsFunc(row.names, func(name string) bool { return !strings.Contains(line, name) }) {
				named = true
			}
		}
		if !named {
			t.Errorf("%s: no line of the command's own names %q; stderr:\n%s", row.name, row.names, stderr.String())
		}
		if strings.Contains(stderr.String(), canary) {
			t.Errorf("%s: run printed the URL's password:\n%s", row.name, stderr.String())
		}
	}
}

// The figures price each block above the calibration's at the replay's dearer cost a block, the
// whole replay's or its tail's, and take B × n / T where that is lower. Each figure here is worked
// by hand, so a formula that took the cheaper cost, the average alone or a rounding up fails it.
func TestTheFiguresPriceBlocksAboveTheCalibrationAtTheReplaysCost(t *testing.T) {
	t.Parallel()
	tailDearer := calibration{T: 4 * time.Second, B: 500_000, Tr: 12 * time.Second, Br: 900_000, Tt: 6 * time.Second, Bt: 300_000}
	replayDearer := tailDearer
	replayDearer.Tt = 3 * time.Second
	averageLower := calibration{T: 4 * time.Second, B: 500_000, Tr: 2 * time.Second, Br: 4_000_000, Tt: time.Second, Bt: 1_000_000}
	for _, row := range []struct {
		name    string
		m       calibration
		c       float64
		seconds float64
		figure  int64
	}{
		// c = max(12 s / 900,000, 6 s / 300,000) = 20 µs; 500,000 + 16 s / 20 µs = 1,300,000, under
		// 500,000 × 20 / 4 = 2,500,000.
		{"the tail dearer, 20 s", tailDearer, 20e-6, 20, 1_300_000},
		// 500,000 + 8 s / 20 µs = 900,000, under 500,000 × 12 / 4 = 1,500,000.
		{"the tail dearer, 12 s", tailDearer, 20e-6, 12, 900_000},
		{"the tail dearer, a fractional block", tailDearer, 20e-6, 12.00001, 900_000},
		// c = max(12 s / 900,000, 3 s / 300,000) = 13.3 µs; 500,000 + 16 s / 13.3 µs = 1,700,000.
		{"the whole replay dearer, 20 s", replayDearer, 1.0 / 75_000, 20, 1_700_000},
		// c = max(2 s / 4,000,000, 1 s / 1,000,000) = 1 µs; 500,000 × 20 / 4 = 2,500,000, under
		// 500,000 + 16 s / 1 µs = 16,500,000.
		{"the average lower, 20 s", averageLower, 1e-6, 20, 2_500_000},
	} {
		if c := row.m.c(); c != row.c {
			t.Errorf("%s: c() = %g s a block, want %g", row.name, c, row.c)
		}
		if figure := row.m.figure(row.seconds); figure != row.figure {
			t.Errorf("%s: figure(%g) = %d blocks, want %d", row.name, row.seconds, figure, row.figure)
		}
	}
}
