package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCIRequestedPostgresIsTheInstallationStackJSONRecords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stack, want, refusal string
	}{
		{"recorded", `{"ports":{"postgres":15432},"pg_bindir":"/usr/lib/postgresql/18/bin","postgres_version":"postgres (PostgreSQL) 18.1"}`, "/usr/lib/postgresql/18/bin", ""},
		{"none recorded", `{"ports":{"postgres":15432}}`, "", "pg_bindir"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "stack.json"), []byte(row.stack), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := crRecordedPGBin(root)
			if row.refusal == "" {
				if err != nil || got != row.want {
					t.Errorf("crRecordedPGBin = %q, %v; want %q", got, err, row.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("crRecordedPGBin = %q, %v; want a refusal naming %s", got, err, row.refusal)
			}
		})
	}
}

func TestCIRequestedAnEarlyChildExitIsAFaultAtItsExit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rows, err := crCreateJSONL(filepath.Join(dir, crFileRecord))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rows.close() })
	var clock sync.Mutex
	var stamps []time.Time
	base := time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)
	rows.now = func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		at := base.Add(time.Duration(len(stamps)) * time.Second)
		stamps = append(stamps, at)
		return at
	}
	stamped := func(at time.Time) bool {
		clock.Lock()
		defer clock.Unlock()
		return slices.ContainsFunc(stamps, at.Equal)
	}
	s, err := newCrSupervisor(dir, rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.start("early", "/bin/sh", nil, false, "-c", "exit 3"); err != nil {
		t.Fatal(err)
	}
	var f crFault
	select {
	case f = <-s.failed:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor reported no fault for a child that exited early")
	}
	exited := s.records()[0].Exited
	if !f.At.Equal(exited) || !stamped(exited) {
		t.Fatalf("the fault is stamped %s and the exit %s; want both at the time the run-record writer stamped the exit row", f.At, exited)
	}
	faults := &crFaultLog{}
	faults.attach(rows)
	faults.add(f)
	for _, row := range []struct {
		name string
		at   time.Time
		kept bool
	}{
		{"a seal at the exit holds it", exited, true},
		{"a seal before the exit does not", exited.Add(-time.Nanosecond), false},
	} {
		var held []crRecordRow
		for _, r := range crRowsIn[crRecordRow](t, filepath.Join(dir, crFileRecord)) {
			if (crCut{At: row.at}).record(r) {
				held = append(held, r)
			}
		}
		run, _ := crFoldRecord(held, nil)
		if (len(run.Errors) == 1) != row.kept || len(run.Processes) != 1 || (!run.Processes[0].Exited.IsZero()) != row.kept {
			t.Errorf("%s: errors %+v, process %+v", row.name, run.Errors, run.Processes)
		}
	}
	detected := base.Add(-time.Hour)
	faults.add(crFault{At: detected, Err: errors.New("a fault detected before its row was written")})
	var fault *crFaultRecord
	exits := 0
	for _, r := range crRowsIn[crRecordRow](t, filepath.Join(dir, crFileRecord)) {
		if r.Fault != nil && r.Fault.At.Before(base) {
			t.Errorf("a fault row stamped %s, before the writer wrote it", r.Fault.At)
		}
		if r.Fault != nil && r.Fault.Error == f.Err.Error() {
			exits++
		}
		if r.Fault != nil && r.Process == nil && r.Fault.Error != f.Err.Error() {
			fault = r.Fault
		}
	}
	if exits != 1 {
		t.Errorf("the early exit's fault is in %d rows; want one, its exit's", exits)
	}
	if fault == nil || !stamped(fault.At) {
		t.Errorf("fault row %+v; want the fault detected at %s stamped when the run-record writer wrote it", fault, detected)
	}
}

func TestCIRequestedAJobKilledDuringTheCopyKeepsTheFrozenWarmVerdict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		evidence func(mode string) *crEvidence
		plant    func(e *crEvidence)
		verdict  string
		warm     string
	}{
		{"with a frozen warm failure", crSmallEvidence, func(e *crEvidence) {
			late := e.run.T0.Add(30 * time.Minute)
			e.answer(1_000_033, e.request(1_000_033, late), late.Add(11*time.Minute))
		}, "FIXED_FAIL", "FAIL"},
		{"with a passing warm census", crValidEvidence, func(*crEvidence) {}, "INVALID", "PASS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := row.evidence("fixed")
			row.plant(e)
			e.until = e.run.WarmCensus.Retain.Started.Add(time.Second)
			e.run.Completed, e.run.ObservationEnd = false, time.Time{}
			dir := e.sealed(t)
			if retain, _ := crSealOf(t, dir, crSealKindRetain); retain.Archive == "" || !retain.At.Before(e.run.WarmCensus.Retain.Ended) {
				t.Fatalf("seal %+v; want the archive's digest sealed before the copy ends", retain)
			}
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, row.verdict, "no O seal")
			crRequirePhase(t, j.Warm, row.warm)
			crRequirePhase(t, j.Cold, "INVALID")
		})
	}
}

func TestCIRequestedAJobKilledDuringTheCutKeepsAWarmFailureThatStands(t *testing.T) {
	t.Parallel()
	e := crSmallEvidence("fixed")
	const head = 1_000_034
	late := e.run.T0.Add(30 * time.Minute)
	e.answer(head, e.request(head, late), late.Add(11*time.Minute))
	e.until = e.run.WarmEnd.Add(-time.Second)
	dir := e.sealed(t)
	e.appendRecord(func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }, e.recordRows(), e.run.WarmEnd, e.run.WarmEnd)
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := crSealAt(sealer, crSealKindWarm, e.run.WarmEnd, e.catchUp(dir, e.warmObservers, e.run.WarmEnd), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, crWarmDir, crFileLease), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := crSealWarm(dir, w); err == nil {
		t.Fatal("the cut finished over a directory where it writes warm/lease.jsonl; it must fail midway")
	}
	if _, err := os.Stat(filepath.Join(dir, crWarmArchive)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a cut that failed left %s (%v)", crWarmArchive, err)
	}
	j, err := crJudgeRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	crRequireVerdict(t, j, "FIXED_FAIL", "no O seal", "the warm phase is judged from the seals up to seal 1 (warm")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
		t.Errorf("warm entry %+v; a failure that stands at W stays final when the Job is killed during the cut", entry)
	}
}

func TestCIRequestedASaveNeverRewritesTheRecordInPlace(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "run.json")
	before := crRunRecord{Version: crEvidenceVersion, Mode: "fixed", Errors: []crFaultRecord{{At: time.Now().UTC(), Error: "the record before the save"}}}
	if err := crWriteJSON(path, before); err != nil {
		t.Fatal(err)
	}
	opened, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	if err := crWriteJSON(path, crRunRecord{Version: crEvidenceVersion, Mode: "fixed", Completed: true}); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(opened)
	var kept crRunRecord
	if err != nil || json.Unmarshal(raw, &kept) != nil || kept.Completed || len(kept.Errors) != 1 || kept.Errors[0].Error != before.Errors[0].Error {
		t.Fatalf("the file run.json was before the save now reads %q (%v); a save cut short before its rename must leave that complete record", raw, err)
	}
	var saved crRunRecord
	if err := readJSONFile(path, &saved); err != nil || !saved.Completed {
		t.Fatalf("run.json after the save: %+v (%v); want the saved record", saved, err)
	}
}

func TestCIRequestedAVersion1RecordsErrorsAreBareStrings(t *testing.T) {
	t.Parallel()
	var run crRunRecord
	if err := json.Unmarshal([]byte(`{"version":1,"errors":["context canceled"],"kv_observer":{"errors":["2026-12-06T12:00:00Z consume: gone"]}}`), &run); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(crFaultTexts(run.Errors), []string{"context canceled"}) || len(run.KVObserver.Errors) != 1 || !strings.HasSuffix(run.KVObserver.Errors[0].Error, "consume: gone") {
		t.Errorf("a version 1 record reads as errors %+v and observer errors %+v", run.Errors, run.KVObserver.Errors)
	}
}
