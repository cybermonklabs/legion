package storetest

import (
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRunReportsTheClonesItsTestsMade(t *testing.T) {
	if os.Getenv(DatabaseURLEnv) == "" {
		t.Skip(DatabaseURLEnv + " must be set to run Postgres-backed Dispatch tests")
	}
	const childEnv = "STORETEST_CLONES_CHILD"
	if os.Getenv(childEnv) != "" {
		// The child's TestMain runs Run around the two clones and their cleanup. Empty makes each
		// one, a create database like Open's with no template to migrate first, so the row stays
		// inside the 1 s leaf-test bar of go_cpu_record.py bars.
		// Send only the summary to the parent on stdout, independently of diagnostics on stderr.
		cloneSummaryOutput = os.Stdout
		Empty(t)
		Empty(t)
		return
	}

	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestRunReportsTheClonesItsTestsMade$")
	child.Env = append(os.Environ(), childEnv+"=1")
	var output, diagnostics LockedLog
	child.Stdout, child.Stderr = &output, &diagnostics
	if err := child.Run(); err != nil {
		t.Fatalf("the clone summary child exited %v:\n%s%s", err, &output, &diagnostics)
	}

	const prefix = "storetest clones: "
	line := strings.TrimSuffix(output.Lines(prefix), "\n")
	if strings.ContainsRune(line, '\n') || !strings.HasPrefix(line, prefix+"n=2 ") {
		t.Fatalf("want one clone summary with n=2, got %q; child output:\n%s", line, &output)
	}
	fields := strings.Fields(strings.TrimPrefix(line, prefix+"n=2 "))
	keys := []string{"wait_s", "wait_max_s", "create_s", "create_max_s", "open_s", "in_progress_s", "tests_s"}
	if len(fields) != len(keys) {
		t.Fatalf("want seven durations, got %q", line)
	}
	seconds := make(map[string]float64, len(keys))
	for i, key := range keys {
		raw, found := strings.CutPrefix(fields[i], key+"=")
		value, err := strconv.ParseFloat(raw, 64)
		if !found || err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			t.Fatalf("want non-negative %s, got %q in %q", key, fields[i], line)
		}
		seconds[key] = value
	}
	if seconds["in_progress_s"] > seconds["tests_s"] {
		t.Fatalf("clone wall exceeds the tests' wall: %s", line)
	}
	t.Log(line)
}
