package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// TestTheCensusScriptSkipsTheLargestScanWhenAsked runs census.sh with a fake psql on PATH that
// records each run's arguments and answers the issues and largest parts a canned row: only
// "largest": false skips the scan of every issue, and true and an absent key run it. The issues
// part runs in each, so a script that ran nothing would fail too.
func TestTheCensusScriptSkipsTheLargestScanWhenAsked(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	fake := `#!/bin/sh
printf '%s\n' "$*" >>"$CENSUS_PSQL_CALLS"
case " $* " in
*" part=issues "*) echo '{"part":"issues","key":"PRJA-1","artifact_ids":[]}' ;;
*" part=largest "*) echo '{"part":"largest","issues":1,"last_key":"PRJA-1","documents":[{"key":"PRJA-1","count":2}]}' ;;
esac
`
	if err := testexec.WriteFile(filepath.Join(bin, "psql"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, targets string
		scans         bool
	}{
		{"false", `{"issues":["PRJA-1"],"largest":false}`, false},
		{"true", `{"issues":["PRJA-1"],"largest":true}`, true},
		{"absent", `{"issues":["PRJA-1"]}`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			targets := filepath.Join(dir, "targets.json")
			if err := os.WriteFile(targets, []byte(row.targets), 0o644); err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(dir, "psql-calls")
			cmd := exec.Command("bash", filepath.Join(issueReadsFixtures, "census.sh"), targets)
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"CENSUS_PSQL_CALLS="+calls, "CENSUS_DSN=")
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("census.sh %s: %v\n%s", row.targets, err, stderr.String())
			}
			callLog, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(callLog), " part=issues ") {
				t.Errorf("census.sh %s ran no issues part; psql ran:\n%s", row.targets, callLog)
			}
			if scanned := strings.Contains(string(callLog), " part=largest "); scanned != row.scans {
				t.Errorf("census.sh %s ran the largest scan: %t, want %t; psql ran:\n%s", row.targets, scanned, row.scans, callLog)
			}
			if totalled := strings.Contains(string(out), `"part":"largest_total"`); totalled != row.scans {
				t.Errorf("census.sh %s printed largest_total: %t, want %t; it printed:\n%s", row.targets, totalled, row.scans, out)
			}
		})
	}
}
