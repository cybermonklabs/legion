package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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
			"cold migration: 412 migrations of Dispatch's set hit or read 900000 blocks on an empty database; a new baseline is due at 700000, the 12 s figure, and the bound is 900000",
			"cold migration: ok",
		}},
		{"a block above it", bound + 1, false, [2]string{
			"cold migration: 412 migrations of Dispatch's set hit or read 900001 blocks on an empty database; a new baseline is due at 700000, the 12 s figure, and the bound is 900000",
			"cold migration: OVER THE BOUND: 900001 blocks is above 900000. A new baseline lowers the count: from the root of a checkout, run `" + calibration.CutCommand + "`, and do what it prints",
		}},
	} {
		within, lines := verdict(412, row.blocks, 700_000, bound)
		if within != row.within || lines != row.lines {
			t.Errorf("%s: verdict(412, %d, 700000, %d) = %t, %q; want %t, %q", row.name, row.blocks, bound, within, lines, row.within, row.lines)
		}
	}
}

func TestACalibrationNamesWhatItsRecordNeeds(t *testing.T) {
	t.Parallel()
	const canary = "not-a-secret-calibration"
	server := "postgres://postgres:" + canary + "@127.0.0.1:1/postgres?sslmode=disable"
	commit, job := strings.Repeat("a", 40), "https://github.com/example/repository/actions/runs/1/job/2"
	for _, row := range []struct {
		name  string
		args  []string
		names string
	}{
		{"no commit", []string{"--calibrate", "record.json", "--job", job, "--runner", "arm", urlFlag, server}, "--commit"},
		{"no job", []string{"--calibrate", "record.json", "--commit", commit, "--runner", "arm", urlFlag, server}, "--job"},
		{"no runner class", []string{"--calibrate", "record.json", "--commit", commit, "--job", job, urlFlag, server}, "--runner"},
		{"a commit and no record", []string{"--commit", commit, urlFlag, server}, "--calibrate"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(row.args, &stdout, &stderr)
		if code != exitUnmeasured {
			t.Errorf("%s: run exited %d, want %d; stderr:\n%s", row.name, code, exitUnmeasured, stderr.String())
		}
		if stdout.Len() > 0 {
			t.Errorf("%s: run printed on stdout:\n%s", row.name, stdout.String())
		}
		if !strings.HasPrefix(stderr.String(), "cold migration: ") || !strings.Contains(stderr.String(), row.names) {
			t.Errorf("%s: no line of the command's own names %s; stderr:\n%s", row.name, row.names, stderr.String())
		}
		if strings.Contains(stderr.String(), canary) {
			t.Errorf("%s: run printed the URL's password:\n%s", row.name, stderr.String())
		}
	}
}

func TestOnlyACalibrationOfTheNewestBaselineCounts(t *testing.T) {
	t.Parallel()
	record := calibration.Record{
		Baseline: "0002_baseline.up.sql",
	}
	older := pgmigrate.Migration{Version: 2, Name: "0002_baseline.up.sql", Baseline: &pgmigrate.Baseline{}}
	newer := pgmigrate.Migration{Version: 4, Name: "0004_baseline.up.sql", Baseline: &pgmigrate.Baseline{}}
	ordinary := pgmigrate.Migration{Version: 5, Name: "0005_a.up.sql"}

	if err := calibrated(record, []pgmigrate.Migration{older, ordinary}); err != nil {
		t.Errorf("the calibration of the newest baseline is refused: %v", err)
	}
	err := calibrated(record, []pgmigrate.Migration{older, newer, ordinary})
	if err == nil {
		t.Fatal("a newer baseline passes with the calibration of an older one")
	}
	for _, name := range []string{older.Name, newer.Name, calibration.CutCommand} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal %q does not name %s", err, name)
		}
	}
	if err := calibrated(record, []pgmigrate.Migration{ordinary}); err == nil {
		t.Error("a set with no baseline passes with a calibration")
	}
}
