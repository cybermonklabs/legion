package main

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Reuse the raw captures, not bundled dNNNNNN reports: the latter need their manifest.
// Their original command.txt files remain beside them under bazelci/testdata/bazel.
func TestPilotReadsCapturedRetryShardAndCache(t *testing.T) {
	for _, row := range []struct {
		shape  string
		count  int
		cached string
	}{
		{"flaky", 2, ""}, {"sharded", 2, ""}, {"remote-hit", 3, "cachedRemotely"}, {"action-cache-hit", 3, "cachedLocally"},
	} {
		t.Run(row.shape, func(t *testing.T) {
			dir := filepath.Join("..", "bazelci", "testdata", "bazel", row.shape)
			b, err := readBEP(filepath.Join(dir, "bep.json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(b.Results) != row.count || b.Command != "test" || b.UUID == "" || b.StartMillis == 0 || b.Configs != "plain" || b.LocalTestJobs != 1 {
				t.Fatalf("lost captured invocation/results: %+v", b)
			}
			for _, r := range b.Results {
				if r.CachedLocally != (row.cached == "cachedLocally") || r.Remote != (row.cached == "cachedRemotely") || r.Log == "" || r.XML == "" || r.StartMillis == 0 || r.Millis <= 0 {
					t.Errorf("lost captured result metadata: %+v", r)
				}
			}
			switch row.shape {
			case "flaky":
				a, z := b.Results[0], b.Results[1]
				if a.Status != "FAILED" || z.Status != "PASSED" || a.Attempt != 1 || z.Attempt != 2 || a.Run != z.Run || a.Shard != z.Shard {
					t.Errorf("retry attempts changed: %+v", b.Results)
				}
				if a.Log != "flaky_test/test_attempts/attempt_1.log" || a.XML != "flaky_test/test_attempts/attempt_1.xml" || z.Log != "flaky_test/test.log" ||
					outputsDir(a.Log) != "flaky_test/test_attempts/attempt_1.outputs" || outputsDir(z.Log) != "flaky_test/test.outputs" {
					t.Errorf("retry output association changed: %+v", b.Results)
				}
			case "sharded":
				shards := []int{b.Results[0].Shard, b.Results[1].Shard}
				slices.Sort(shards)
				if !slices.Equal(shards, []int{1, 2}) || b.Shards["//:sharded_test"] != 2 {
					t.Errorf("captured shards changed: %+v, summaries %v", b.Results, b.Shards)
				}
			default:
				if b.Selected["@@ext+//:ext_test"] != "x86-64" {
					t.Errorf("external label was normalized as a main label: %v", b.Selected)
				}
				wf, err := loadWorkflows("testdata/workflows")
				if err != nil {
					t.Fatal(err)
				}
				run := &runData{Ref: runRef{ID: 1}, Artifacts: []*artifact{{Name: "bazel-bep-daemon-go-legs-1", Dir: dir, Suite: "daemon-go"}}}
				rec, err := analyze([]*runData{run}, []member{{Label: "//:pass_test", Classes: []string{"postgres"}}}, wf, exceptions{})
				if err == nil || rec != nil || !strings.Contains(err.Error(), row.cached) {
					t.Errorf("a captured %s result was not refused by its flag: record %v, error %v", row.shape, rec, err)
				}
			}
		})
	}
}

func TestPilotReadsCapturedServiceWrapper(t *testing.T) {
	const dir = "testdata/captured/ci-postgres-wrapper"
	const label = "//packages/envoy/internal/dispatch/store:store_group1_test"
	b, err := readBEP(filepath.Join(dir, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	if b.UUID != "803dd9de-d539-4d3b-afdd-4df09347b5c4" || b.StartMillis != 1796721916538 || b.Configs != "race" || b.Selected[label] != "arm64" ||
		b.Kind[label] != serviceTestKind || b.Size[label] != "MEDIUM" || !slices.Equal(b.Tags[label], []string{"block-network"}) || len(b.Results) != 1 {
		t.Fatalf("captured service wrapper metadata changed: %+v", b)
	}
	r := b.Results[0]
	if r.Label != label || r.Status != "PASSED" || r.Strategy != "linux-sandbox" || r.Millis != 144648 || r.StartMillis != 1796722042298 || r.CachedLocally || r.Remote || limitSeconds(b.Size[label]) != 300 {
		t.Fatalf("captured service result or declared limit changed: %+v", r)
	}
	art := &artifact{Dir: t.TempDir()}
	writeFile(t, filepath.Join(art.Dir, "testlogs", r.Log), []byte(readFile(t, filepath.Join(dir, "test.txt"))))
	writeFile(t, filepath.Join(art.Dir, "testlogs", outputsDir(r.Log), "services-start.jsonl"), []byte(readFile(t, filepath.Join(dir, "services-start.jsonl"))))
	m := &measurement{art: art, res: r, member: member{Label: label, Classes: []string{"postgres"}}, moved: true, tags: b.Tags[label]}
	if problems := readStart(m, "captured wrapper"); len(problems) > 0 {
		t.Fatal(problems)
	}
	if !m.own() || m.start == nil || !m.start.startOf(27) || math.Abs(m.start.total()-0.620729) > 1e-12 || m.start.has("template") {
		t.Fatalf("captured Postgres phases changed: %+v", m.start)
	}
}

func TestPilotReadsActualSeaweedProducerPair(t *testing.T) {
	const dir = "testdata/captured/pod-seaweedfs-ready"
	s, found, err := readTiming(filepath.Join(dir, "services-start.jsonl"))
	if err != nil || !found || len(s.Processes) != 1 {
		t.Fatalf("actual producer timing: found %v, starts %+v, error %v", found, s.Processes, err)
	}
	var pid int
	var prepared, exec int64
	if _, err := fmt.Sscan(readFile(t, filepath.Join(dir, "seaweedfs.started")), &pid, &prepared, &exec); err != nil {
		t.Fatal(err)
	}
	p := s.Processes[0]
	if pid != 60476 || p.PID != pid || p.Service != "seaweedfs" || p.Start != 0.009639 || p.Ready != 2.069097324 || prepared != 1796740385286338 || exec != 1796740385295977 ||
		math.Abs(float64(exec-prepared)/1e6-p.Start) > 1e-12 || !s.startOf(pid) {
		t.Fatalf("producer pair/handoff changed: %+v, handoff %d %d %d", p, pid, prepared, exec)
	}
}

func TestOriginalJobRoundIdentities(t *testing.T) {
	for _, attempt := range []int{1, 2} {
		jobs, err := readJobs(fmt.Sprintf("testdata/captured/job-rounds/attempt-%d-jobs.json", attempt))
		if err != nil || len(jobs) != 22 {
			t.Fatalf("attempt %d: %d jobs, error %v", attempt, len(jobs), err)
		}
		for i := range jobs {
			got, ok := jobs[i].round()
			if !ok || got != (runRef{ID: 48011662544, Attempt: attempt}) || got.ID == jobs[i].ID {
				t.Errorf("original job %+v supplied round %+v, valid %v", jobs[i], got, ok)
			}
		}
	}
	for _, job := range []*apiJob{nil, {}, {RunID: 48011662544}, {RunAttempt: 2}} {
		if got, ok := job.round(); ok {
			t.Errorf("missing original identity %+v supplied %+v", job, got)
		}
	}
}

func TestPilotProjectionKeepsMissingTimesAndSelection(t *testing.T) {
	for _, command := range []string{"test", "coverage", "build"} {
		t.Run(command, func(t *testing.T) {
			// Synthetic events exercise metadata that can be absent from a real failed analysis.
			data := fmt.Sprintf(`{"id":{"started":{}},"started":{"command":%q}}
{"id":{"optionsParsed":{}},"optionsParsed":{"explicitCmdLine":["--config=race","--config=ci","--config=memory","--config=race"],"cmdLine":["--config=expanded-only","--local_test_jobs=3"]}}
{"id":{"configuration":{"id":"target"}},"configuration":{"cpu":"aarch64"}}
{"id":{"configuration":{"id":"tool"}},"configuration":{"cpu":"k8","isTool":true}}
{"id":{"targetConfigured":{"label":"@@//example:analysis"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}
{"id":{"targetConfigured":{"label":"@@//example:configured"}},"configured":{"targetKind":"go_test rule","testSize":"SMALL","tag":["block-network"]}}
{"id":{"targetCompleted":{"label":"@//example:completed","configuration":{"id":"target"}}},"aborted":{"reason":"BUILD_FAILURE"}}
{"id":{"testSummary":{"label":"@@//example:summary","configuration":{"id":"target"}}},"testSummary":{"shardCount":2}}
{"id":{"testResult":{"label":"@@ext+//example:result","configuration":{"id":"target"},"run":2,"shard":2,"attempt":3}},"testResult":{"status":"FAILED","testAttemptDurationMillis":"1234"}}
`, command)
			path := filepath.Join(t.TempDir(), "bep.json")
			writeFile(t, path, []byte(data))
			b, err := readBEP(path)
			if err != nil {
				t.Fatal(err)
			}
			if b.StartMillis != 0 || b.Configs != "memory+race" || b.LocalTestJobs != 3 || b.Size["//example:configured"] != "SMALL" || b.Shards["//example:summary"] != 2 || len(b.Results) != 1 {
				t.Fatalf("metadata projection changed: %+v", b)
			}
			r := b.Results[0]
			if r.StartMillis != 0 || r.Millis != 1234 || r.Run != 2 || r.Shard != 2 || r.Attempt != 3 || r.Label != "@@ext+//example:result" {
				t.Errorf("missing-time sentinel, external label or attempt identity changed: %+v", r)
			}
			if command == "build" {
				if len(b.Selected) != 0 {
					t.Errorf("a build selected tests: %v", b.Selected)
				}
				return
			}
			for _, label := range []string{"//example:analysis", "//example:configured", "//example:completed", "//example:summary", "@@ext+//example:result"} {
				if b.Selected[label] != "arm64" {
					t.Errorf("selected %s has CPU %q, want the one non-tool CPU", label, b.Selected[label])
				}
			}
		})
	}
}
