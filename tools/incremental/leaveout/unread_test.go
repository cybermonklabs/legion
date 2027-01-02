package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func decideFiles(t *testing.T, built string) (list, report string, err error) {
	t.Helper()
	dir := t.TempDir()
	at := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	f := files{
		list:    at("list", one+"\n"+two+"\n"),
		targets: at("targets", `{"`+one+`": {"tests": ["app TestA"], "built": "b"}, "`+two+`": {"tests": ["app TestB"], "built": "b"}}`),
		built:   at("built", built),
		status:  []string{at("status", "holds app TestA: as it was\nholds app TestB: as it was\n")},
		says:    []string{at("says", `{"app TestA": {"tests": ["TestA"], "commit": "c1"}, "app TestB": {"tests": ["TestB"], "commit": "c1"}}`)},
		report:  at("report", ""),
	}
	err = run(f)
	text, readErr := os.ReadFile(f.list)
	told, _ := os.ReadFile(f.report)
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(text), string(told), err
}

// Half a file of the ways, or one of an older form, counts as empty: the step goes on, leaves nothing out, and says why.
func TestAFileOfWaysThatCannotBeReadLeavesNothingOut(t *testing.T) {
	for name, built := range map[string]string{
		"half a file":   `{"` + one + `": {"built": "b", "status": "PAS`,
		"an older form": `{"` + one + `": "b", "` + two + `": "b"}`,
	} {
		list, report, err := decideFiles(t, built)
		if err != nil || list != one+"\n"+two+"\n" || !strings.Contains(report, "cannot be read, so it counts as empty") {
			t.Errorf("with %s the error is %v, the list\n%s\nand the report\n%s", name, err, list, report)
		}
	}
}

// A target that Bazel's last run of it did not pass runs, though a record of each of its tests holds.
func TestATargetThatBazelSawFailLastRuns(t *testing.T) {
	list, report, err := decideFiles(t, `{"`+one+`": {"built": "b", "status": "PASSED", "at": 1}, "`+two+`": {"status": "FAILED", "at": 2}}`)
	if err != nil || list != two+"\n" || !strings.Contains(report, "runs      "+two+": Bazel's last run of it ended FAILED") {
		t.Errorf("the error is %v, the list\n%s\nand the report\n%s", err, list, report)
	}
}
