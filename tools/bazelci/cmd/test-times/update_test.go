package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// group writes a merge-group run as run writes a dispatch, with the conclusion the run's API
// object gives.
func (f *fixture) group(id int, head, conclusion string, streams map[string][]result) {
	f.t.Helper()
	f.run(id, head, streams)
	meta, _ := json.Marshal(map[string]any{"id": id, "event": "merge_group", "head_sha": head, "path": workflowPath, "conclusion": conclusion})
	f.write(fmt.Sprintf("%d/run.json", id), string(meta))
}

// update runs test-times update over the fixture's runs with table.json as the table it refreshes,
// and returns the table it wrote.
func (f *fixture) update(args ...string) (string, int, string, string) {
	f.t.Helper()
	in := filepath.Join(f.dir, "table.json")
	out := filepath.Join(f.dir, "updated.json")
	var stdout, stderr bytes.Buffer
	status := run(append([]string{"update", "--artifacts", f.dir, "--table", in, "--out", out}, args...), &stdout, &stderr)
	if status != 0 {
		return "", status, stdout.String(), stderr.String()
	}
	data, err := os.ReadFile(out)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data), status, stdout.String(), stderr.String()
}

const existing = `{
  "head": "2222222222222222222222222222222222222222",
  "runs": {
    "pack": ["100"],
    "ordinary": [],
    "pair": []
  },
  "supplemental_heads": {
    "150": "4444444444444444444444444444444444444444"
  },
  "targets": {
    "//:close": {
      "uncached_seconds": 100,
      "uncached_runs": ["100"]
    },
    "//:fast": {
      "uncached_seconds": 200,
      "uncached_runs": ["100"],
      "cores": 1.5
    },
    "//:gone": {
      "uncached_seconds": 5,
      "uncached_runs": ["150"]
    },
    "//:stale": {
      "uncached_seconds": 29.1,
      "uncached_runs": ["100"],
      "cores": 2
    }
  },
  "limits": {
    "test-arm64": {
      "ordinary_minutes": null,
      "pair_minutes": 180,
      "setup_minutes": null
    }
  }
}
`

// A row whose seconds the runs' 90th percentile leaves within a quarter stays, byte for byte; one
// beyond it, above or below, takes the percentile and the runs that measured it, keeping its cores
// where no run sampled any; a target with no row gets one; a row no run measured stays; and each
// run a new row names joins supplemental_heads with its head.
func TestUpdateRewritesRowsBeyondTheToleranceAndAddsMissingOnes(t *testing.T) {
	f := newFixture(t)
	f.write("table.json", existing)
	f.group(200, strings.Repeat("5", 40), "success", map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:close", seconds: 120}, {label: "//:stale", seconds: 60}, {label: "//:fast", seconds: 90},
		{label: "//:new_test", seconds: 40}, {label: "//:new_test", shard: 2, seconds: 35},
	}})
	f.group(201, strings.Repeat("6", 40), "success", map[string][]result{"bazel-bep-test-browser-1": {
		{label: "//:stale", seconds: 133}, {label: "//:close", seconds: 99, remote: true},
	}})
	got, status, stdout, stderr := f.update("--runs", "200,201")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	want := `{
  "head": "2222222222222222222222222222222222222222",
  "runs": {
    "pack": ["100"],
    "ordinary": [],
    "pair": []
  },
  "supplemental_heads": {
    "150": "4444444444444444444444444444444444444444",
    "200": "5555555555555555555555555555555555555555",
    "201": "6666666666666666666666666666666666666666"
  },
  "targets": {
    "//:close": {
      "uncached_seconds": 100,
      "uncached_runs": ["100"]
    },
    "//:fast": {
      "uncached_seconds": 90,
      "uncached_runs": ["200"],
      "cores": 1.5
    },
    "//:gone": {
      "uncached_seconds": 5,
      "uncached_runs": ["150"]
    },
    "//:new_test": {
      "uncached_seconds": 75,
      "uncached_runs": ["200"]
    },
    "//:stale": {
      "uncached_seconds": 133,
      "uncached_runs": ["200", "201"],
      "cores": 2
    }
  },
  "limits": {
    "test-arm64": {
      "ordinary_minutes": null,
      "pair_minutes": 180,
      "setup_minutes": null
    }
  }
}
`
	if got != want {
		t.Fatalf("updated table:\n%s\nwant:\n%s", got, want)
	}
	for _, line := range []string{
		"test-times: //:fast: 200 s -> 90 s (1 runs)",
		"test-times: //:new_test: added at 75 s (1 runs)",
		"test-times: //:stale: 29.1 s -> 133 s (2 runs)",
		"test-times: 2 rows rewritten and 1 added from 2 runs",
	} {
		if !strings.Contains(stdout, line) {
			t.Errorf("report lacks %q:\n%s", line, stdout)
		}
	}
	if strings.Contains(stdout, "//:close") {
		t.Errorf("report names //:close, which stayed:\n%s", stdout)
	}
}

// With no row beyond the tolerance and no new target, the table is written back unchanged.
func TestUpdateWithinTheToleranceWritesTheTableBackUnchanged(t *testing.T) {
	f := newFixture(t)
	f.write("table.json", existing)
	f.group(200, strings.Repeat("5", 40), "success", map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:close", seconds: 125}, {label: "//:fast", seconds: 150},
	}})
	got, status, _, stderr := f.update("--runs", "200")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if got != existing {
		t.Fatalf("updated table:\n%s\nwant it unchanged:\n%s", got, existing)
	}
}

// A row takes the nearest-rank 90th percentile of its per-run samples, not their median or their
// largest: of ten runs at 1 to 10 s, the ninth.
func TestUpdateTakesTheNearestRankPercentileOfTheRuns(t *testing.T) {
	f := newFixture(t)
	f.write("table.json", existing)
	var ids []string
	for n := 1; n <= 10; n++ {
		f.group(200+n, strings.Repeat("5", 40), "success", map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:spread", seconds: float64(n)}}})
		ids = append(ids, fmt.Sprint(200+n))
	}
	got, status, _, stderr := f.update("--runs", strings.Join(ids, ","))
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	var updated table
	if err := json.Unmarshal([]byte(got), &updated); err != nil {
		t.Fatal(err)
	}
	if row := updated.Targets["//:spread"]; row == nil || row.UncachedSeconds != 9 || len(row.UncachedRuns) != 10 {
		t.Fatalf("//:spread: want 9 s from 10 runs: %+v", row)
	}
	got, status, _, stderr = f.update("--runs", strings.Join(ids, ","), "--percentile", "50")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if err := json.Unmarshal([]byte(got), &updated); err != nil {
		t.Fatal(err)
	}
	if row := updated.Targets["//:spread"]; row == nil || row.UncachedSeconds != 5 {
		t.Fatalf("//:spread at --percentile 50: want 5 s: %+v", row)
	}
}

func TestUpdateRefusesRunsThatAreNoPassedMergeGroup(t *testing.T) {
	for name, c := range map[string]struct {
		write func(f *fixture)
		want  string
	}{
		"a dispatch": {func(f *fixture) {
			f.run(200, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
		}, "run 200: a workflow_dispatch run, where this list takes merge_group runs"},
		"a failed group": {func(f *fixture) {
			f.group(200, candidate, "failure", map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 900}}})
		}, `run 200 concluded "failure": only a passed run refreshes rows`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.write("table.json", existing)
			c.write(f)
			if _, status, _, stderr := f.update("--runs", "200"); status != 1 || !strings.Contains(stderr, c.want) {
				t.Fatalf("status %d: %s", status, stderr)
			}
		})
	}
}

// A key the table type does not hold would be dropped on the write back, so it is refused.
func TestUpdateRefusesATableKeyItWouldDrop(t *testing.T) {
	f := newFixture(t)
	f.write("table.json", strings.Replace(existing, `"cores": 2`, `"cores": 2, "owner": "x"`, 1))
	f.group(200, candidate, "success", map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	if _, status, _, stderr := f.update("--runs", "200"); status != 1 || !strings.Contains(stderr, `unknown field "owner"`) {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

// A target no run executed takes its row from the stored executions the runs read from the cache,
// each counted once however many runs read it: three runs that read one 50 s execution and one
// that read a 30 s execution give two samples, so their median is 30 s, where counting each read
// would give 50 s. The row says it came from the cache.
func TestUpdateCountsEachStoredExecutionOnce(t *testing.T) {
	f := newFixture(t)
	f.write("table.json", existing)
	for id, seconds := range map[int]float64{200: 50, 201: 50, 202: 50, 203: 30} {
		f.group(id, strings.Repeat("5", 40), "success", map[string][]result{"bazel-bep-test-arm64-1": {
			{label: "//:cached_only", seconds: seconds, remote: true},
		}})
	}
	got, status, stdout, stderr := f.update("--runs", "200,201,202,203", "--percentile", "50")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	var updated table
	if err := json.Unmarshal([]byte(got), &updated); err != nil {
		t.Fatal(err)
	}
	row := updated.Targets["//:cached_only"]
	if row == nil || row.UncachedSeconds != 30 || !row.FromCache || strings.Join(row.UncachedRuns, ",") != "200,203" {
		t.Fatalf("//:cached_only: want 30 s from the cache, read first by runs 200 and 203: %+v", row)
	}
	if !strings.Contains(got, `"from_cache": true`) {
		t.Fatalf("the row does not say it came from the cache:\n%s", got)
	}
	if want := "test-times: //:cached_only: added at 30 s (2 stored executions the runs took from the cache)"; !strings.Contains(stdout, want) {
		t.Fatalf("report lacks %q:\n%s", want, stdout)
	}
}

// Executed attempts outrank the cache: a target a run executed is measured by them alone, even
// where another run took it from the cache; they replace a row the cache gave, even within the
// tolerance; and a row measured from executions stays where the runs only took the test from the
// cache.
func TestUpdateKeepsExecutedTimesOverStoredOnes(t *testing.T) {
	f := newFixture(t)
	f.write("table.json", strings.Replace(existing, `    "//:gone": {`, `    "//:from_cache": {
      "uncached_seconds": 40,
      "uncached_runs": ["150"],
      "from_cache": true
    },
    "//:gone": {`, 1))
	f.group(200, strings.Repeat("5", 40), "success", map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:mixed", seconds: 10}, {label: "//:close", seconds: 300, remote: true}, {label: "//:from_cache", seconds: 41},
	}})
	f.group(201, strings.Repeat("6", 40), "success", map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:mixed", seconds: 99, remote: true},
	}})
	got, status, _, stderr := f.update("--runs", "200,201")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	var updated table
	if err := json.Unmarshal([]byte(got), &updated); err != nil {
		t.Fatal(err)
	}
	if row := updated.Targets["//:mixed"]; row == nil || row.UncachedSeconds != 10 || row.FromCache {
		t.Errorf("//:mixed: want its executed 10 s, not the cache's 99 s: %+v", row)
	}
	if row := updated.Targets["//:close"]; row == nil || row.UncachedSeconds != 100 || row.FromCache {
		t.Errorf("//:close: want its executed row of 100 s kept: %+v", row)
	}
	if row := updated.Targets["//:from_cache"]; row == nil || row.UncachedSeconds != 41 || row.FromCache {
		t.Errorf("//:from_cache: want the executed 41 s in place of the cache's 40 s: %+v", row)
	}
}
