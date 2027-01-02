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
		exit   int
		lines  [2]string
	}{
		{"at the bound", bound, exitWithin, [2]string{
			"cold migration: 412 migrations of Dispatch's set hit or read 900000 blocks on an empty database; a new baseline is due at 700000, the 24 s figure, and the bound is 900000",
			"cold migration: ok",
		}},
		{"a block above it", bound + 1, exitOver, [2]string{
			"cold migration: 412 migrations of Dispatch's set hit or read 900001 blocks on an empty database; a new baseline is due at 700000, the 24 s figure, and the bound is 900000",
			"cold migration: OVER THE BOUND: 900001 blocks is above 900000. A new baseline makes room: " + calibration.HowToCut,
		}},
	} {
		exit, lines := verdict(412, row.blocks, 700_000, bound)
		if exit != row.exit || lines != row.lines {
			t.Errorf("%s: verdict(412, %d, 700000, %d) = %d, %q; want %d, %q", row.name, row.blocks, bound, exit, lines, row.exit, row.lines)
		}
	}
}

func TestTheProcessorAndTheLoadAreReadFromTheTextsOfLinux(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ cpus, load, processor, lastMinute string }{
		{"processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel\t\t: 17\nmodel name\t: AMD EPYC 9V74 80-Core Processor\nmodel name\t: another\n", "3.41 2.07 0.98 5/512 4021\n", "AMD EPYC 9V74 80-Core Processor", "3.41"},
		{"processor\t: 0\nCPU implementer\t: 0x41\n", "", "unknown", "unknown"},
	} {
		var record calibration.Record
		if describeMachine(&record, row.cpus, row.load); record.Processor != row.processor || record.Load != row.lastMinute {
			t.Errorf("a record of %q and %q names %q and %q; want %q and %q", row.cpus, row.load, record.Processor, record.Load, row.processor, row.lastMinute)
		}
	}
}

func TestACalibrationNeedsEachFileThatTheNewestBaselineCovers(t *testing.T) {
	t.Parallel()
	covered := func(names ...string) (covers []pgmigrate.Covered) {
		for i, name := range names {
			covers = append(covers, pgmigrate.Covered{Version: i + 1, Identity: pgmigrate.Identity{Name: name}})
		}
		return covers
	}
	older := pgmigrate.Migration{Version: 10, Name: "0010_baseline.up.sql", Baseline: &pgmigrate.Baseline{Covers: covered("0001_a.up.sql")}}
	newest := pgmigrate.Migration{Version: 20, Name: "0020_baseline.up.sql", Baseline: &pgmigrate.Baseline{Covers: covered("0001_a.up.sql", "0002_b.up.sql", "0003_c.up.sql")}}
	a, b, c := pgmigrate.Migration{Version: 1}, pgmigrate.Migration{Version: 2}, pgmigrate.Migration{Version: 3}
	if baseline, err := baselineToMeasure([]pgmigrate.Migration{a, b, c, older, newest}); err != nil || baseline.Name != newest.Name {
		t.Errorf("a set with each covered file gives the baseline %q, %v; want %s", baseline.Name, err, newest.Name)
	}
	for _, row := range []struct {
		name string
		set  []pgmigrate.Migration
		says []string
	}{
		{"without two covered files", []pgmigrate.Migration{a, older, newest}, []string{"lacks 2 of the 3 files", newest.Name, "the first of them 0002_b.up.sql", calibration.CutCommand + " --calibrate"}},
		{"with no baseline", []pgmigrate.Migration{a, b, c}, []string{"no baseline"}},
	} {
		baseline, err := baselineToMeasure(row.set)
		if err == nil {
			t.Errorf("a set %s gives the baseline %q; want a refusal", row.name, baseline.Name)
			continue
		}
		for _, word := range row.says {
			if !strings.Contains(err.Error(), word) {
				t.Errorf("the refusal of a set %s is %q, and it does not hold %q", row.name, err, word)
			}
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
