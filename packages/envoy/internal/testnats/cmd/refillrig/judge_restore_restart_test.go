package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeJudgeLog(t *testing.T, dir, name string, records []resumeLogRecord) {
	t.Helper()
	var lines strings.Builder
	for _, record := range records {
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(data)
		lines.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRestoreJudgeEvidence(t *testing.T, control bool) string {
	t.Helper()
	dir := t.TempDir()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	at := func(seconds int) int64 { return base.Add(time.Duration(seconds) * time.Second).UnixNano() }
	controlName := ""
	if control {
		controlName = "keep-old-process"
	}
	writeJudgeJSON(t, dir, "trial.json", map[string]any{"seeded": at(0), "control": controlName, "count": 7})
	old, caught := make(map[string]streamEvidence), make(map[string]streamEvidence)
	for _, kind := range []string{"sessions", "interests"} {
		archive := filepath.Join(dir, "snapshots", kind)
		if err := os.MkdirAll(archive, 0o700); err != nil {
			t.Fatal(err)
		}
		data := []byte("controlled archive bytes for the evidence judge")
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		for name, body := range map[string][]byte{
			"config.json": []byte(`{"name":"KV_envoy_` + kind + `"}`),
			"state.json":  []byte(`{"messages":2,"last_seq":2}`),
			"chunks.json": []byte(fmt.Sprintf("[%d]", len(data))),
			"archive.s2":  data,
			"SHA256":      []byte(digest + "\n"),
		} {
			if err := os.WriteFile(filepath.Join(archive, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		original := makeStreamEvidence(base, 2, 1, 2, 1, "")
		original.Info.Created = base.Add(-time.Minute)
		capture := snapshotEvidence{Version: "2.14.10", Command: []string{"refillrig", "stream-snapshot"}, SHA256: digest, Original: original}
		writeJudgeJSON(t, archive, "capture.json", capture)
		for _, round := range []struct {
			name         string
			start, ended int
		}{{"first", 1, 2}, {"second", 8, 9}} {
			state := original
			state.At = at(round.ended)
			writeJudgeJSON(t, dir, round.name+"-"+kind+".json", restoreEvidence{Started: at(round.start), Confirmed: at(round.ended), SHA256: digest, State: state})
		}
		old[kind] = makeStreamEvidence(base.Add(6*time.Second), 4, 1, 6, 1, "")
		caught[kind] = makeStreamEvidence(base.Add(10*time.Second), 9, 1, 9, 1, "")
		oldState, caughtState := old[kind], caught[kind]
		oldState.Info.Created, caughtState.Info.Created = original.Info.Created, original.Info.Created
		old[kind], caught[kind] = oldState, caughtState
	}
	writeJudgeJSON(t, dir, "old-state.json", old)
	writeJudgeJSON(t, dir, "caught-state.json", caught)
	makeFrame := func(after bool) surfaceFrame {
		second, rows := 5, 4
		sets := map[string]string{"restored": "2:2", "surplus": "2:2", "catchup": ".:7"}
		if after {
			second, rows = 13, 9
			sets = map[string]string{"restored": "1:2", "surplus": ".:2", "catchup": "1:7"}
		}
		return surfaceFrame{
			Sessions:  observation{List: "sessions", Start: at(second), End: at(second), Status: 200, Rows: rows, Sets: sets},
			Interests: observation{List: "interests", Start: at(second), End: at(second), Status: 200, Rows: rows, Sets: sets},
		}
	}
	var events strings.Builder
	for i, side := range []string{"a", "b"} {
		pid := 4242 + i
		fmt.Fprintf(&events, "%d\tstart\told-%s\t%d\t-\n", at(3), side, pid)
		warm := []resumeLogRecord{
			{Time: base.Add(4 * time.Second).Format(time.RFC3339Nano), Msg: "session registry cache warm-up", Outcome: "completed", Entries: 2},
			{Time: base.Add(4 * time.Second).Format(time.RFC3339Nano), Msg: "interest registry cache warm-up", Outcome: "completed", Entries: 2},
		}
		writeJudgeJSON(t, dir, "old-"+side+"-before.jsonl", makeFrame(false))
		if control && side == "a" {
			fmt.Fprintf(&events, "%d\tpause\told-a\t%d\t-\n%d\tdisconnected\told-a\t%d\t-\n%d\tcontinue\told-a\t%d\t-\n", at(7), pid, at(10), pid, at(11), pid)
			for name, state := range map[string]string{"old-a.proc-start": "S", "old-a-pause.proc-stat": "T", "old-a-continue.proc-stat": "S"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(makeProcStat(pid, state, 998877)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writeJudgeJSON(t, dir, "connections-old-a-0.json", map[string]any{"now": base.Add(9500 * time.Millisecond), "connections": []map[string]string{}})
			warm = append(warm,
				resumeLogRecord{Time: base.Add(12 * time.Second).Format(time.RFC3339Nano), Msg: "session registry cache warm-up", Outcome: "resumed", From: 7},
				resumeLogRecord{Time: base.Add(12 * time.Second).Format(time.RFC3339Nano), Msg: "interest registry cache warm-up", Outcome: "resumed", From: 7},
			)
			frame := makeFrame(true)
			frame.Sessions.Sets = map[string]string{"restored": "2:2", "surplus": "2:2", "catchup": "1:7"}
			frame.Interests.Sets = frame.Sessions.Sets
			frame.Sessions.Rows, frame.Interests.Rows = 11, 11
			writeJudgeJSON(t, dir, "old-a-after.jsonl", frame)
		} else {
			fmt.Fprintf(&events, "%d\texit\told-%s\t%d\t0\n%d\tstart\tnew-%s\t%d\t-\n", at(7), side, pid, at(11), side, pid+100)
			writeJudgeJSON(t, dir, "new-"+side+"-after.jsonl", makeFrame(true))
			writeJudgeLog(t, dir, "new-"+side+".log", []resumeLogRecord{
				{Time: base.Add(12 * time.Second).Format(time.RFC3339Nano), Msg: "session registry cache warm-up", Outcome: "completed", Entries: 9},
				{Time: base.Add(12 * time.Second).Format(time.RFC3339Nano), Msg: "interest registry cache warm-up", Outcome: "completed", Entries: 9},
			})
		}
		writeJudgeLog(t, dir, "old-"+side+".log", warm)
	}
	if err := os.WriteFile(filepath.Join(dir, "process.tsv"), []byte(events.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestJudgeRestoreRestartKeepsFailuresBeforeInvalidEvidence(t *testing.T) {
	for _, row := range []struct {
		name, invalid string
		mutate        func(*testing.T, string)
	}{
		{"later expired observation", "expired before final", func(t *testing.T, dir string) {
			var frame surfaceFrame
			if err := readJSON(filepath.Join(dir, "new-b-after.jsonl"), &frame); err != nil {
				t.Fatal(err)
			}
			frame.Sessions.End += int64(24 * time.Hour)
			writeJudgeJSON(t, dir, "new-b-after.jsonl", frame)
		}},
		{"later missing warm-up", "no first post-restore warm-up", func(t *testing.T, dir string) {
			writeJudgeLog(t, dir, "new-b.log", nil)
		}},
		{"later premature HTTP observation", "preceded first warm-up", func(t *testing.T, dir string) {
			var frame surfaceFrame
			if err := readJSON(filepath.Join(dir, "new-b-after.jsonl"), &frame); err != nil {
				t.Fatal(err)
			}
			frame.Sessions.Start -= int64(2 * time.Second)
			writeJudgeJSON(t, dir, "new-b-after.jsonl", frame)
		}},
		{"later unreadable observation", "new-b-after.jsonl", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "new-b-after.jsonl")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := writeRestoreJudgeEvidence(t, false)
			var frame surfaceFrame
			if err := readJSON(filepath.Join(dir, "new-a-after.jsonl"), &frame); err != nil {
				t.Fatal(err)
			}
			frame.Sessions.Sets["restored"] = "2:2"
			writeJudgeJSON(t, dir, "new-a-after.jsonl", frame)
			row.mutate(t, dir)
			v, err := judgeRestoreRestart([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if len(v.problems) == 0 || !strings.Contains(v.invalid, row.invalid) {
				t.Fatalf("problems=%v invalid=%q, want the first listener's FAIL preserved with later invalid %q", v.problems, v.invalid, row.invalid)
			}
			if !strings.Contains(v.problems[0], "new-a restored-state HTTP assertion") {
				t.Fatalf("problems=%v, want the first listener's failure first", v.problems)
			}
			if line := v.line(); !strings.HasPrefix(line, "FAIL ") || !strings.Contains(line, row.invalid) {
				t.Fatalf("printed %q, want the FAIL to name the invalid evidence %q", line, row.invalid)
			}
		})
	}
}

// A negative control proves something only in a run that observed its window: the kept process's
// FAIL does not count once the control's fresh listener misses its own assertion.
func TestJudgeRestoreRestartControlIsInvalidWhenItsFreshListenerFails(t *testing.T) {
	dir := writeRestoreJudgeEvidence(t, true)
	var frame surfaceFrame
	if err := readJSON(filepath.Join(dir, "new-b-after.jsonl"), &frame); err != nil {
		t.Fatal(err)
	}
	frame.Interests.Rows++
	writeJudgeJSON(t, dir, "new-b-after.jsonl", frame)
	v, err := judgeRestoreRestart([]string{"-dir", dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.problems) != 0 || !strings.Contains(v.invalid, "fresh listener failed") || !strings.Contains(v.invalid, "kept old process serves stale") {
		t.Fatalf("problems=%v invalid=%q, want INVALID naming the fresh listener's failure and the discarded FAIL", v.problems, v.invalid)
	}
	if line := v.line(); !strings.HasPrefix(line, "INVALID ") {
		t.Fatalf("printed %q, want INVALID", line)
	}
}

func TestJudgeRestoreRestartDistinguishesFreshProcessesFromTheKeptProcess(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprint(control), func(t *testing.T) {
			dir := writeRestoreJudgeEvidence(t, control)
			v, err := judgeRestoreRestart([]string{"-dir", dir})
			if err != nil {
				t.Fatal(err)
			}
			if v.invalid != "" || (len(v.problems) > 0) != control {
				t.Fatalf("control=%t problems=%v invalid=%q", control, v.problems, v.invalid)
			}
		})
	}
}
