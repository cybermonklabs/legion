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

func TestCIRequestedAChildExitAfterOLeavesTheRunErrorsUnchanged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		end           func(started, exited time.Time) time.Time
		errors, after int
	}{
		{"an exit after O", func(started, _ time.Time) time.Time { return started }, 1, 1},
		{"an exit at O", func(_, exited time.Time) time.Time { return exited }, 2, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, err := newCrSupervisor(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now().UTC()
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
			record := crRunRecord{ObservationEnd: row.end(started, exited), Errors: []string{"a fault before O"}}
			crRecordFault(&record, f)
			if len(record.Errors) != row.errors || record.Errors[0] != "a fault before O" || len(record.ErrorsAfterEnd) != row.after {
				t.Errorf("O %s, exit %s: errors %q, after O %q; want %d errors, the first unchanged, and %d after O", record.ObservationEnd, exited, record.Errors, record.ErrorsAfterEnd, row.errors, row.after)
			}
		})
	}
}

func crRecordAtW(t *testing.T, e *crEvidence) (string, crRunRecord) {
	t.Helper()
	dir := e.write(t)
	for _, o := range []*crObserverRecord{&e.run.KVObserver, &e.run.NotificationObserver} {
		if o.LastSeq == 0 {
			o.LastSeq = e.lastWritten(o.Stream, time.Time{})
			o.EndSeq = o.LastSeq
		}
	}
	e.run.WarmObservers = e.catchUp(e.run.WarmObservers, e.run.WarmEnd)
	record := e.run
	record.Completed, record.ObservationEnd, record.Ended, record.Retained = false, time.Time{}, time.Time{}, time.Time{}
	record.WarmCensus, record.ColdPreparationStart, record.ColdObservers = crWarmCensus{}, time.Time{}, nil
	record.Cold, record.Replacement, record.NoDispatch, record.ColdTrafficEnd = crColdRecord{}, crReplacementRecord{}, crInterval{}, time.Time{}
	record.Identities.ColdPreparation, record.Identities.Cold = [2]int{}, [2]int{}
	record.Processes = slices.DeleteFunc(slices.Clone(record.Processes), func(p crProcessRecord) bool { return p.Name == crDispatchC })
	return dir, record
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
			dir, record := crRecordAtW(t, e)
			view := crWarmView(record, record.WarmEnd)
			view.RealElapsedSeconds = record.WarmEnd.Sub(record.T0).Seconds()
			if err := crFreezeWarm(dir, &record, view, func() error { return crWriteJSON(filepath.Join(dir, "run.json"), &record) }); err != nil {
				t.Fatalf("freeze the warm census: %v", err)
			}
			killed := t.TempDir()
			if err := os.CopyFS(filepath.Join(killed, crWarmDir), os.DirFS(filepath.Join(dir, crWarmDir))); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{crWarmArchive, crWarmDigest, "run.json"} {
				raw, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(killed, name), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var saved crRunRecord
			if err := readJSONFile(filepath.Join(killed, "run.json"), &saved); err != nil {
				t.Fatal(err)
			}
			if frozen, problems := crFrozenWarm(killed, &saved); frozen == nil || len(problems) != 0 {
				t.Fatalf("run.json saved before the copy records warm census sha256 %q; the frozen warm read refused the archive: %q", saved.WarmCensus.SHA256, problems)
			}
			j, err := crJudgeRun(killed)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, row.verdict)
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
	dir, record := crRecordAtW(t, e)
	beforeW := record
	beforeW.WarmEnd, beforeW.WarmObservers, beforeW.Processes = time.Time{}, nil, nil
	beforeW.KVObserver, beforeW.NotificationObserver = crObserverRecord{}, crObserverRecord{}
	path := filepath.Join(dir, "run.json")
	if err := crWriteJSON(path, beforeW); err != nil {
		t.Fatal(err)
	}
	lease := filepath.Join(dir, "lease.jsonl")
	if err := os.Rename(lease, lease+".held"); err != nil {
		t.Fatal(err)
	}
	if err := crFreezeWarm(dir, &record, crWarmView(record, record.WarmEnd), func() error { return crWriteJSON(path, &record) }); err == nil {
		t.Fatal("the cut finished without lease.jsonl; it must fail midway")
	}
	if _, err := os.Stat(filepath.Join(dir, crWarmArchive)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a cut that failed left %s (%v)", crWarmArchive, err)
	}
	if err := os.Rename(lease+".held", lease); err != nil {
		t.Fatal(err)
	}
	j, err := crJudgeRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	crRequireVerdict(t, j, "FIXED_FAIL")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
		t.Errorf("warm entry %+v; a failure that stands at W stays final when the Job is killed during the cut", entry)
	}
}

func TestCIRequestedASaveNeverRewritesTheRecordInPlace(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "run.json")
	before := crRunRecord{Version: crEvidenceVersion, Mode: "fixed", Errors: []string{"the record before the save"}}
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
	if err != nil || json.Unmarshal(raw, &kept) != nil || kept.Completed || !slices.Equal(kept.Errors, before.Errors) {
		t.Fatalf("the file run.json was before the save now reads %q (%v); a save cut short before its rename must leave that complete record", raw, err)
	}
	var saved crRunRecord
	if err := readJSONFile(path, &saved); err != nil || !saved.Completed {
		t.Fatalf("run.json after the save: %+v (%v); want the saved record", saved, err)
	}
}
