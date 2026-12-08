package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompleteProfilePreservesCensoredStatusAndEvidence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		censored    bool
		checkerExit int
		wantStatus  int
	}{
		{"ceiling", true, 143, 124},
		{"ordinary failure", false, 123, 123},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := []fileRecord{{Path: "missing.sh"}, {Path: "censored.sh"}}
			if err := writeJSON(filepath.Join(dir, "manifest.json"), manifest{Case: "full", Files: files}); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(dir, "effective-files.json"), files); err != nil {
				t.Fatal(err)
			}
			rows := filepath.Join(dir, "rows")
			if err := os.Mkdir(rows, 0o700); err != nil {
				t.Fatal(err)
			}
			start := recorded("censored.sh", 10, 0)
			start.Exit = nil
			if err := writeJSON(filepath.Join(rows, "censored.start.json"), start); err != nil {
				t.Fatal(err)
			}
			checkerRow := processRow{Exit: &tc.checkerExit}
			checkerPath := filepath.Join(dir, "checker.end.json")
			if err := writeJSON(checkerPath, checkerRow); err != nil {
				t.Fatal(err)
			}
			recordErr := errors.New("recording interrupted")
			status, err := completeProfile(dir, checkerRow, tc.censored, recordErr)
			if status != tc.wantStatus || !errors.Is(err, recordErr) || !strings.Contains(err.Error(), "profile is incomplete") {
				t.Fatalf("status=%d err=%v; want status=%d with retained recording and summary errors", status, err, tc.wantStatus)
			}
			if tc.censored && !strings.Contains(err.Error(), "diagnostic ceiling reached") {
				t.Fatalf("lost diagnostic ceiling reason: %v", err)
			}
			var retained summary
			if err := readJSON(filepath.Join(dir, "summary.json"), &retained); err != nil {
				t.Fatal(err)
			}
			if retained.Complete || retained.Completed != 0 || len(retained.Missing) != 1 || retained.Missing[0] != "missing.sh" || len(retained.Censored) != 1 || retained.Censored[0] != "censored.sh" {
				t.Fatalf("lost incomplete population evidence: %+v", retained)
			}
			var retainedChecker processRow
			if err := readJSON(checkerPath, &retainedChecker); err != nil {
				t.Fatal(err)
			}
			if retainedChecker.Exit == nil || *retainedChecker.Exit != tc.checkerExit {
				t.Fatalf("replaced checker status with diagnostic status: %+v", retainedChecker)
			}
		})
	}
}
