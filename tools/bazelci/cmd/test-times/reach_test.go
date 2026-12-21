package main

import (
	"bytes"
	"strings"
	"testing"
)

// reachTimes is a test-times.json with two measured targets.
const reachTimes = `{
  "head": "2222222222222222222222222222222222222222",
  "runs": {"pack": ["1"], "ordinary": [], "pair": []},
  "targets": {
    "//a:a_test": {"uncached_seconds": 12.5, "uncached_runs": ["1"]},
    "//b:b_test": {"uncached_seconds": 30.25, "uncached_runs": ["1"]}
  },
  "limits": {}
}
`

// reach runs test-times reach over the fixture's labels.txt and times.json.
func (f *fixture) reach() (int, string, string) {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	status := run([]string{"reach", "--labels", f.dir + "/labels.txt", "--times", f.dir + "/times.json"}, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func TestReachSumsMeasuredTargets(t *testing.T) {
	f := newFixture(t)
	f.write("times.json", reachTimes)
	f.write("labels.txt", "//a:a_test\n//b:b_test\n//c:c_test\n")
	status, stdout, stderr := f.reach()
	if status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	if first, _, _ := strings.Cut(stdout, "\n"); first != "targets=3 measured=2 seconds=42.8" {
		t.Fatalf("first line %q, want targets=3 measured=2 seconds=42.8", first)
	}
}

func TestReachNamesUnmeasuredTargets(t *testing.T) {
	f := newFixture(t)
	f.write("times.json", reachTimes)
	f.write("labels.txt", "//d:d_test\n//a:a_test\n//c:c_test\n")
	status, stdout, stderr := f.reach()
	if status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	want := "targets=3 measured=1 seconds=12.5\nUNMEASURED //c:c_test\nUNMEASURED //d:d_test\n"
	if stdout != want {
		t.Fatalf("stdout %q, want %q", stdout, want)
	}
}

func TestReachSaysUnknownForNoLabels(t *testing.T) {
	f := newFixture(t)
	f.write("times.json", reachTimes)
	f.write("labels.txt", "\n")
	status, stdout, stderr := f.reach()
	if status != 2 {
		t.Fatalf("status %d, want 2", status)
	}
	if want := "UNKNOWN: no labels read from " + f.dir + "/labels.txt\n"; stdout != want || stderr != "" {
		t.Fatalf("stdout %q, stderr %q: want stdout %q and nothing on stderr", stdout, stderr, want)
	}
}

func TestReachRefusesAMissingTimesFile(t *testing.T) {
	f := newFixture(t)
	f.write("labels.txt", "//a:a_test\n")
	status, stdout, stderr := f.reach()
	if status != 2 || stdout != "" || !strings.Contains(stderr, "times.json") {
		t.Fatalf("status %d, stdout %q, stderr %q: want 2, nothing on stdout, and an error that names times.json", status, stdout, stderr)
	}
}
