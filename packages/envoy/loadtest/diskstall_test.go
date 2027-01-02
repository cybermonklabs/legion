package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func stallWindow() (reportWindow, *cloudsqlCPUFile, *diskStallReadings) {
	ws := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	minute := func(m int) time.Time { return ws.Add(time.Duration(m) * time.Minute) }
	cpu := &cloudsqlCPUFile{Source: podCPUSource, Instance: "postgres-0", LimitCores: 32}
	r := &diskStallReadings{
		WALFsync:       walFsyncReading{Source: walFsyncSource},
		SlowStatements: pgSlowStatements{Verbs: map[string]*pgSlowCount{}},
		Postgres:       postgresDisk{Pod: "postgres-0", Node: "gke-scratch-db-7f3a", StorageClass: "premium-rwo", Volume: "6426Gi"},
	}
	for m := range 5 {
		utilization, mean, commit := 0.05, 120.0, true
		switch m {
		case 1:
			utilization = 0.60
		case 2:
			mean = 8
		case 3:
			commit = false
		}
		cpu.Points = append(cpu.Points, cloudsqlCPUPoint{At: minute(m + 1), Utilization: utilization, Cores: utilization * cpu.LimitCores})
		r.WALFsync.Minutes = append(r.WALFsync.Minutes, walFsyncMinute{From: minute(m).Add(time.Second), To: minute(m + 1).Add(time.Second), Fsyncs: 100, FsyncTimeMs: 100 * mean, MeanMs: new(mean)})
		if commit {
			r.SlowStatements.Commits.Count++
			r.SlowStatements.Commits.Minutes = append(r.SlowStatements.Commits.Minutes, minute(m))
		}
	}
	cpu.Samples = len(cpu.Points)
	return reportWindow{From: ws, To: minute(5)}, cpu, r
}

// TestStallMinutesNeedAllThreeReadings: a minute is a stall minute only when the database's CPU is
// under 20% of the pod's cores, the mean WAL fsync is above 50 ms and a COMMIT of 1 s or more ended
// in it. In a window of five minutes where the second has its CPU high, the third its fsyncs fast
// and the fourth no slow COMMIT, each alone, the first and the fifth are the stall minutes; the line
// is ungated, names the pod's node and storage class, and says the write lines may carry the stalls.
func TestStallMinutesNeedAllThreeReadings(t *testing.T) {
	t.Parallel()
	window, cpu, r := stallWindow()
	m := measureByID(t, diskStallMeasures(r, cpu, podCPUFileName, window), measureDBStallMinutes)
	if m.Value == nil || *m.Value != 2 || m.State != measurePass || m.Gated {
		t.Fatalf("%s is %+v, want 2 stall minutes, reported and ungated", measureDBStallMinutes, m)
	}
	for _, want := range []string{"stall minutes: 2026-12-01T12:00:00Z, 2026-12-01T12:04:00Z.", "under 20% of the Postgres pod's cores", "above 50 ms",
		"COMMIT of 1s or more", "node gke-scratch-db-7f3a", "storage class premium-rwo", "write lines may carry the disk's stalls"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("%s's reason lacks %q: %s", measureDBStallMinutes, want, m.Reason)
		}
	}
	walMax := measureByID(t, diskStallMeasures(r, cpu, podCPUFileName, window), measureDBWALFsyncMeanMax)
	if walMax.Value == nil || *walMax.Value != 120 || walMax.Gated {
		t.Errorf("%s is %+v, want 120 ms, ungated", measureDBWALFsyncMeanMax, walMax)
	}
}

// TestDiskStallLinesAreUnmeasuredWithoutTheirReadings: a step with no database CPU, no WAL fsync
// minutes or no postgres.log has no stall count, and a step with no postgres.log has no slow
// statement counts; each such line is unmeasured with the reason and stays ungated.
func TestDiskStallLinesAreUnmeasuredWithoutTheirReadings(t *testing.T) {
	t.Parallel()
	window, cpu, r := stallWindow()
	r.SlowStatements = pgSlowStatements{Reason: "the step holds no " + pgLogFileName}
	for _, c := range []struct {
		name string
		cpu  *cloudsqlCPUFile
		r    *diskStallReadings
		ids  []string
		why  string
	}{
		{"no CPU", nil, func() *diskStallReadings { _, _, r := stallWindow(); return r }(), []string{measureDBStallMinutes}, "no database CPU"},
		{"no postgres.log", cpu, r, []string{measureDBStallMinutes, measureDBSlowCommits, "db.slow_writes.insert", "db.slow_writes.other"}, "holds no " + pgLogFileName},
		{"no judge input", cpu, nil, []string{measureDBStallMinutes, measureDBWALFsyncMeanP95}, "holds no disk_stalls"},
	} {
		measures := diskStallMeasures(c.r, c.cpu, podCPUFileName, window)
		for _, id := range c.ids {
			m := measureByID(t, measures, id)
			if m.State != measureUnmeasured || m.Gated || !strings.Contains(m.Reason, c.why) {
				t.Errorf("%s: %s is %+v, want unmeasured, ungated, with a reason naming %q", c.name, id, m, c.why)
			}
		}
	}
}

// TestStallMinutesLeaveTheRunsExitAsItIs: the judge reports the stall minutes beside the write lines
// and gates nothing on them, so a run whose window holds stall minutes exits with the same code, and
// names the same gated lines, as the same run with no disk readings at all.
func TestStallMinutesLeaveTheRunsExitAsItIs(t *testing.T) {
	t.Parallel()
	window, cpu, r := stallWindow()
	in := judgeInput{Window: windowSeries{Delta: map[string]float64{}}, CPU: cpu, CPUFile: podCPUFileName, CPUMinutesExpected: 5, Measured: window}
	without := runJudgeMeasures(in)
	in.DiskStalls = r
	with := runJudgeMeasures(in)
	if m := measureByID(t, with, measureDBStallMinutes); m.Value == nil || *m.Value != 2 {
		t.Fatalf("%s is %+v, want 2 stall minutes", measureDBStallMinutes, m)
	}
	gated := func(ms []measure) []string {
		var out []string
		for _, m := range ms {
			if m.Gated {
				out = append(out, m.ID+" "+string(m.State))
			}
		}
		return out
	}
	codeWith, namedWith := reportExit(with)
	codeWithout, namedWithout := reportExit(without)
	if codeWith != codeWithout || !slices.Equal(namedWith, namedWithout) || !slices.Equal(gated(with), gated(without)) {
		t.Errorf("with stall minutes the run exits %d naming %v, gating %v; without them %d naming %v, gating %v",
			codeWith, namedWith, gated(with), codeWithout, namedWithout, gated(without))
	}
}

// TestJudgeInputCarriesTheStepsDiskReadings: judge-input reads the step's pg-statements.json WAL
// fsyncs, its postgres.log and its copy's Postgres pod (node, storage class and claim) into
// judge-input.json, and the judge reads them with db-cpu.json into the stall and slow statement
// lines: of the three minutes of a slow COMMIT, the two among five of slow fsyncs and idle CPU.
func TestJudgeInputCarriesTheStepsDiskReadings(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	meta, err := readStepMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta.Copy = json.RawMessage(`{"postgres": {"volume": "6426Gi", "storage_class": "premium-rwo"}, "pods": [
		{"pod": "dispatch-a", "node": "gke-api-1", "containers": [{"name": "envoy-dispatch"}]},
		{"pod": "postgres-0", "node": "gke-db-1", "containers": [{"name": "extensions"}, {"name": "postgres"}]}]}`)
	writeJudgeStepJSON(t, dir, "meta.json", meta)
	minute := func(m int) time.Time { return winStart.Add(time.Duration(m) * time.Minute) }
	stats := pgStatementsOut{Statements: []rankedStatement{}, LockWaits: []pgLockWaitGroup{}, WALFsync: walFsyncReading{Source: walFsyncSource}}
	for m := range 5 {
		stats.WALFsync.Minutes = append(stats.WALFsync.Minutes, walFsyncMinute{From: minute(m), To: minute(m + 1), Fsyncs: 10, FsyncTimeMs: 1200, MeanMs: new(120.0)})
	}
	writeJudgeStepJSON(t, dir, pgStatementsFileName, stats)
	if err := os.WriteFile(filepath.Join(dir, pgLogFileName), []byte(pgLogFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	cpu := podCPUFile{cloudsqlCPUFile: cloudsqlCPUFile{Source: podCPUSource, Instance: "postgres-0", LimitCores: 32, Samples: 30}}
	for m := range 30 {
		cpu.Points = append(cpu.Points, cloudsqlCPUPoint{At: minute(m + 1), Utilization: 0.05, Cores: 1.6})
	}
	writeJudgeStepJSON(t, dir, podCPUFileName, cpu)

	j := readAssembledInput(t, dir)
	if d := j.DiskStalls; d == nil || len(d.WALFsync.Minutes) != 5 || d.SlowStatements.Commits.Count != 3 || d.Postgres.Node != "gke-db-1" || d.Postgres.StorageClass != "premium-rwo" {
		t.Fatalf("judge-input.json's disk_stalls is %+v, want 5 WAL minutes, 3 slow COMMITs and postgres-0 on gke-db-1, premium-rwo", d)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	for _, c := range []struct {
		id    string
		value float64
		in    string
	}{
		{measureDBStallMinutes, 2, "stall minutes: 2026-12-01T12:00:00Z, 2026-12-01T12:02:00Z."},
		{measureDBSlowCommits, 3, "the highest 9.000 s"},
		{"db.slow_writes.insert", 2, "in the minutes starting 2026-12-01T12:01:00Z"},
		{measureDBWALFsyncMeanP95, 120, "5 of the window's 30 whole minutes"},
	} {
		m := measureByID(t, ms, c.id)
		if m.Value == nil || *m.Value != c.value || m.Gated || !strings.Contains(m.Reason, c.in) {
			t.Errorf("%s is %+v, want %g, ungated, with a reason holding %q", c.id, m, c.value, c.in)
		}
	}
}
