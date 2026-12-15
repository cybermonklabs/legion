package results_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

// The keys of execlog's TestInputKeyGolden, which these rows must carry.
const (
	passKey   = "4c61ed773506cf981b7a22d2be97be76dafed1bd13c0e6fc747cc80df79f31ba"
	failKey   = "869d302189cca94bcc86fdff996cda67892c41be43472481f93599d1946f008c"
	timeKey   = "205851dd2dd83f5b049aefa68278fb93089aad811fbcc271d96f686e1e844d1a"
	shard0Key = "ccdd1dbb0870713e0e251f21931bfc46b6ec03aa3d6954a2619ac720c7447985"
	shard1Key = "f89960390a0d730506e1a2012a6c083483b01b1f131c7ee71ac0eb0ed8c23bed"
	flakyKey  = "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"
)

// streams reads a captured shape's build events and compact log with bep.ReadNative.
func streams(t *testing.T, shape string) (*bep.Stream, *execlog.Log) {
	t.Helper()
	dir := filepath.Join("..", "testdata", "bazel", shape)
	events, err := os.Open(filepath.Join(dir, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	compact, err := os.Open(filepath.Join(dir, "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	defer compact.Close()
	s, log, err := bep.ReadNative(events, compact)
	if err != nil {
		t.Fatal(err)
	}
	return s, log
}

func read(t *testing.T, shape string) *results.Invocation {
	t.Helper()
	dir := filepath.Join("..", "testdata", "bazel", shape)
	events, err := os.Open(filepath.Join(dir, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	compact, err := os.Open(filepath.Join(dir, "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	defer compact.Close()
	inv, err := results.Read(events, compact)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func row(t *testing.T, inv *results.Invocation, label string, shard, attempt int32) results.Row {
	t.Helper()
	for _, r := range inv.Rows {
		if r.Result.Label == label && r.Result.Shard == shard && r.Result.Attempt == attempt {
			return r
		}
	}
	t.Fatalf("no row of %s shard %d attempt %d among %d", label, shard, attempt, len(inv.Rows))
	return results.Row{}
}

func TestAFlakyTestsFailedAndPassedAttemptsCarryOneKey(t *testing.T) {
	t.Parallel()
	inv := read(t, "flaky")
	failed, passed := row(t, inv, "//:flaky_test", 1, 1), row(t, inv, "//:flaky_test", 1, 2)
	if !failed.Failed() || !failed.Executed() || failed.Status != "FAILED" || failed.ExitCode != 1 {
		t.Errorf("attempt 1: %+v, want an executed FAILED with exit code 1", failed)
	}
	if !passed.Passed() || !passed.Executed() {
		t.Errorf("attempt 2: %+v, want an executed PASSED", passed)
	}
	for _, r := range []results.Row{failed, passed} {
		if r.Key != flakyKey || r.KeyReason != "" || len(r.Candidates) != 2 || r.OutputDirectory != "k8-fastbuild" {
			t.Errorf("attempt %d: key %q (%s), candidates %v, output directory %q; want %s from both attempts' spawns under k8-fastbuild",
				r.Result.Attempt, r.Key, r.KeyReason, r.Candidates, r.OutputDirectory, flakyKey)
		}
	}
	if inv.Executed != 2 || inv.Failed != 1 || !inv.Whole || inv.UUID == "" {
		t.Errorf("invocation: %d executed, %d failed, whole %v, uuid %q; want 2, 1, true and a uuid", inv.Executed, inv.Failed, inv.Whole, inv.UUID)
	}
	if !failed.End().After(failed.Start) || !passed.Start.After(failed.Start) {
		t.Errorf("attempt times: %v+%dms and %v", failed.Start, failed.DurationMillis, passed.Start)
	}
}

func TestFailuresAndTimeoutsAreFailuresWithTheirKeys(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		shape, label, status, key string
	}{
		{"failure", "//:fail_test", "FAILED", failKey},
		{"timeout", "//:timeout_test", "TIMEOUT", timeKey},
	} {
		r := row(t, read(t, c.shape), c.label, 1, 1)
		if r.Status != c.status || !r.Failed() || !r.Executed() || r.Key != c.key {
			t.Errorf("%s: %+v, want an executed %s at %s", c.shape, r, c.status, c.key)
		}
	}
}

func TestEachShardTakesTheKeyOfItsOwnSpawn(t *testing.T) {
	t.Parallel()
	inv := read(t, "sharded")
	if a, b := row(t, inv, "//:sharded_test", 1, 1).Key, row(t, inv, "//:sharded_test", 2, 1).Key; a != shard0Key || b != shard1Key {
		t.Fatalf("shard keys %s and %s, want %s and %s", a, b, shard0Key, shard1Key)
	}
	// A reader that matched results to spawns by their place in the log would swap the two keys
	// when the log lists the shards the other way round.
	s, log := streams(t, "sharded")
	slices.Reverse(log.Spawns)
	reversed := results.FromStreams(s, log)
	if a, b := row(t, reversed, "//:sharded_test", 1, 1).Key, row(t, reversed, "//:sharded_test", 2, 1).Key; a != shard0Key || b != shard1Key {
		t.Errorf("with the log's spawns reversed, shard keys %s and %s, want %s and %s", a, b, shard0Key, shard1Key)
	}
}

func TestServedResults(t *testing.T) {
	t.Parallel()
	remote := row(t, read(t, "remote-hit"), "//:pass_test", 1, 1)
	if remote.Source != results.SourceRemoteCache || remote.Executed() || remote.Key != passKey {
		t.Errorf("remote hit: %+v, want a remote-cache row at the cold run's key %s", remote, passKey)
	}
	inv := read(t, "action-cache-hit")
	local := row(t, inv, "//:pass_test", 1, 1)
	if local.Source != results.SourceLocalCache || local.Key != "" || local.KeyReason == "" || len(local.Candidates) != 0 {
		t.Errorf("action-cache hit: %+v, want a local-cache row with no key and its reason", local)
	}
	if inv.Executed != 0 || inv.Failed != 0 {
		t.Errorf("action-cache hit: %d executed and %d failed, want none", inv.Executed, inv.Failed)
	}
}

func TestAResultWithNoSingleKeyIsUnknownWithItsReason(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, shape string
		change      func(*bep.Stream, *execlog.Log)
		reason      string
	}{
		{"no configuration event", "flaky", func(s *bep.Stream, _ *execlog.Log) { s.Configurations = nil }, "no output directory"},
		{"another output directory", "flaky", func(s *bep.Stream, _ *execlog.Log) { s.Configurations[0].Mnemonic = "aarch64-fastbuild" }, "no test spawn"},
		{"no spawn of the label", "flaky", func(_ *bep.Stream, log *execlog.Log) {
			for i := range log.Spawns {
				log.Spawns[i].TargetLabel = "//:other_test"
			}
		}, "no test spawn"},
		{"candidates disagree", "flaky", func(_ *bep.Stream, log *execlog.Log) {
			for i := range log.Spawns {
				if s := &log.Spawns[i]; s.Mnemonic == execlog.TestRunnerMnemonic && !s.IsTestXMLGeneration() {
					s.Args = append(slices.Clone(s.Args), "--changed")
					break
				}
			}
		}, "different keys"},
		// Each shard's spawn names another shard in TEST_SHARD_INDEX than its directory does.
		{"a shard index of another shard", "sharded", func(_ *bep.Stream, log *execlog.Log) {
			for i := range log.Spawns {
				for j := range log.Spawns[i].Env {
					if log.Spawns[i].Env[j].Name == "TEST_SHARD_INDEX" {
						log.Spawns[i].Env[j].Value = "5"
					}
				}
			}
		}, "no test spawn"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, log := streams(t, c.shape)
			c.change(s, log)
			for _, r := range results.FromStreams(s, log).Rows {
				if r.Key != results.KeyUnknown || !strings.Contains(r.KeyReason, c.reason) {
					t.Errorf("shard %d attempt %d: key %q (%s), want unknown because %s", r.Result.Shard, r.Result.Attempt, r.Key, r.KeyReason, c.reason)
				}
			}
		})
	}
}

func TestTestDirectoryReadsShardAndRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		out        string
		run, shard int32
		ok         bool
	}{
		{"bazel-out/k8-fastbuild/testlogs/pkg/x_test/test.outputs", 1, 1, true},
		{"bazel-out/k8-fastbuild/testlogs/pkg/x_test/shard_2_of_3/test.outputs", 1, 2, true},
		{"bazel-out/k8-opt/testlogs/pkg/x_test/run_3_of_4/test.outputs", 3, 1, true},
		{"bazel-out/aarch64-fastbuild/testlogs/pkg/x_test/shard_2_of_3_run_3_of_4/test.outputs", 3, 2, true},
		{"bazel-out/k8-fastbuild/testlogs/pkg/x_test/test.xml", 0, 0, false},
	} {
		dir, run, shard, ok := results.TestDirectory(&execlog.Spawn{Outputs: []string{c.out}})
		want := strings.Split(strings.TrimPrefix(c.out, "bazel-out/"), "/")[0]
		if ok != c.ok || ok && (dir != want || run != c.run || shard != c.shard) {
			t.Errorf("%s: %q run %d shard %d ok %v, want %q run %d shard %d ok %v", c.out, dir, run, shard, ok, want, c.run, c.shard, c.ok)
		}
	}
}
