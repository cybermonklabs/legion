package storetest

import (
	"bytes"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestRunReportsTheClonesItsTestsMade(t *testing.T) {
	started := time.Now()
	ready(t)

	var stats cloneStats
	for range 2 {
		name := randomName(t, "dispatch_test_")
		var timing cloneTiming
		if err := timedAdminExec(t, cloneStatement(name, "template1"), &timing); err != nil {
			t.Fatalf("create empty database: %v", err)
		}
		testcleanup.Add(t, func() { dropDatabase(name) })
		if err := timedAdminExec(t, testdb.WithoutJIT(name), &timing); err != nil {
			t.Fatalf("turn JIT off on %s: %v", name, err)
		}
		stats.record(&timing)
	}

	var output bytes.Buffer
	stats.print(&output, time.Since(started))

	const prefix = "storetest clones: "
	line := strings.TrimSuffix(output.String(), "\n")
	if strings.ContainsRune(line, '\n') || !strings.HasPrefix(line, prefix+"n=2 ") {
		t.Fatalf("want one clone summary with n=2, got %q", line)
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
