package envoyload

import (
	"encoding/base64"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The driver sets every setting cmd/fanoutproto's settings table requires always on each replica,
// each to a value, and the settings it sets are fanoutDriverSettings, which a fanoutproto build
// may not set; each setting that names a file names one the replica can read.
func TestTheNativeDriverSetsEverySettingFanoutprotoRequires(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broker := filepath.Join(dir, "broker-bearer")
	if err := os.WriteFile(broker, []byte("bearer"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &loadWorkload{
		oc: &ObserverContext{WorkDir: dir}, apiToken: "bearer", brokerURL: "http://127.0.0.1:1", brokerFile: broker,
		native: &nativeWorkload{
			run:    &EffectiveNative{Setup: NativeSetup{Layout: NativeLayoutScan, Partitions: 4}, Settings: NativeSettings{ContextCap: 4}},
			fanout: nkeyUser{seed: "SUSEED"},
		},
	}
	env, err := w.nativeFanoutEnv(fanoutInstanceID(0))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"ENVOY_FANOUT_LAYOUT", "ENVOY_FANOUT_NATS_URLS", "ENVOY_FANOUT_CREDENTIALS_FILE", "ENVOY_FANOUT_HOLDER",
		"ENVOY_FANOUT_PARTITIONS", "ENVOY_FANOUT_CONTEXT_CAP", "ENVOY_FANOUT_PROJECTS", "ENVOY_FANOUT_CIPHER_URL",
		"ENVOY_FANOUT_CIPHER_TOKEN_FILE", "ENVOY_FANOUT_DISPATCH_URL", "ENVOY_FANOUT_DISPATCH_TOKEN_FILE",
	} {
		if _, set := env[name]; !set {
			t.Errorf("the driver sets no %s, which fanoutproto requires", name)
		}
	}
	if got, want := slices.Sorted(maps.Keys(env)), slices.Sorted(slices.Values(fanoutDriverSettings)); !slices.Equal(got, want) {
		t.Errorf("the driver sets %v, want fanoutDriverSettings %v", got, want)
	}
	for _, name := range []string{"ENVOY_FANOUT_CREDENTIALS_FILE", "ENVOY_FANOUT_CIPHER_TOKEN_FILE", "ENVOY_FANOUT_DISPATCH_TOKEN_FILE"} {
		if _, err := os.ReadFile(env[name]); err != nil {
			t.Errorf("%s names %q, which the replica cannot read: %v", name, env[name], err)
		}
	}
}

// Generate with:
// go test -run '^TestWriteNativeRunFiles$' ./loadtest/envoyload -args -write-native-runs
var writeNativeRuns = flag.Bool("write-native-runs", false, "write runs/native/ from nativeRunFiles")

// The native benchmark's run files (README "The native run files"): the engineering seeds, each
// layout, the partition counts and the kinds.
var (
	nativeRunSeeds         = []int{20903, 20904, 20905}
	nativeRunLayouts       = []string{NativeLayoutScan, NativeLayoutRouter}
	nativeBracketCounts    = []int{1, 2, 4, 8, 16, 32}
	nativeMostPartitions   = 32
	nativeRunPhaseDuration = "15m"
)

// nativeRunHead is the part every native run file opens with: its check, driver, seed and arm,
// with stopped of its replicas stopped, and its builds and program.
func nativeRunHead(layout string, partitions, seed, stopped int) string {
	return fmt.Sprintf(`checks: [fanout-v-bench-run]
driver: native
executor: load
seed: %d
native:
  layout: %s
  partitions: %d
  stopped_replicas: %d
builds:
  - program: fanoutproto
    commit: %s
  - program: nats-server
programs:
  - program: fanoutproto
phases:
`, seed, layout, partitions, stopped, benchmarkCommitWord)
}

// nativeRunPhase is one phase of a native run file at scale, with its events or fault.
func nativeRunPhase(name, scale, extra string) string {
	return fmt.Sprintf("  - name: %s\n    scale: %q\n    ramp: 2m\n    duration: %s\n%s", name, scale, nativeRunPhaseDuration, extra)
}

const nativeRunSettle = "settle:\n  bound: 2m\n"

// nativeRunKind is a stress profile or planted fault of one phase, with the replicas its file stops.
type nativeRunKind struct {
	name, phase string
	stopped     int
}

// nativeRunKinds are the stress profiles and planted faults that a native run file of the bracket
// counts holds; nativeRouterKinds are the read-once arm's alone: its second named kill, of the
// holder of owner.router. Each kind stops one replica, as a load file does, but a kill or a pause
// of a replica stops none: of two replicas with one stopped, the kill would leave no survivor to
// deliver next and the pause no replica to take the paused one's partitions over, so the fault
// starts with both serving and the survivor serves alone after it.
var (
	nativeRunKinds = []nativeRunKind{
		{"broad-follow", nativeRunPhase("broad-follow", "fanout", ""), 1},
		{"reconnect-all", nativeRunPhase("reconnect-all", "1", "    events:\n      - event: reconnect_all\n        at: 9m\n"), 1},
		{"kill-delivering-replica", nativeRunPhase("kill-delivering-replica", "1", "    events:\n      - event: kill_delivering_replica\n        at: 9m\n        messages_after_move: 200\n"), 0},
		{"kill-nats-server", nativeRunPhase("kill-nats-server", "1", "    events:\n      - event: kill_nats_server\n        at: 9m\n        server: nats-2\n        down_for: 1m\n"), 1},
		{"paused-former-holder", nativeRunPhase("paused-former-holder", "1", "    fault:\n      fault: paused_former_holder\n"), 0},
	}
	nativeRouterKinds = []nativeRunKind{
		{"kill-router-owner", nativeRunPhase("kill-router-owner", "1", "    events:\n      - event: kill_delivering_replica\n        at: 9m\n        owner: router\n        messages_after_move: 200\n"), 0},
	}
)

// nativeRunFiles is every native run file by its path under the package: for each layout and
// seed, the one-times and ten-times loads at every partition count from 1 to 32, and each kind
// at each bracket count, the read-once arm's own kinds among them on that arm.
func nativeRunFiles() map[string]string {
	files := map[string]string{}
	for _, layout := range nativeRunLayouts {
		kinds := nativeRunKinds
		if layout == NativeLayoutRouter {
			kinds = append(slices.Clone(kinds), nativeRouterKinds...)
		}
		for _, seed := range nativeRunSeeds {
			for partitions := 1; partitions <= nativeMostPartitions; partitions++ {
				files[fmt.Sprintf("runs/native/%s/load-p%d-s%d.yaml", layout, partitions, seed)] = nativeRunHead(layout, partitions, seed, 1) +
					nativeRunPhase("one-times", "1", "") + nativeRunPhase("ten-times", "10", "") + nativeRunSettle
			}
			for _, partitions := range nativeBracketCounts {
				for _, kind := range kinds {
					files[fmt.Sprintf("runs/native/%s/%s-p%d-s%d.yaml", layout, kind.name, partitions, seed)] = nativeRunHead(layout, partitions, seed, kind.stopped) + kind.phase + nativeRunSettle
				}
			}
		}
	}
	return files
}

// TestWriteNativeRunFiles is the generator's command: with -write-native-runs it writes
// runs/native/ from nativeRunFiles, and without it does nothing.
func TestWriteNativeRunFiles(t *testing.T) {
	if !*writeNativeRuns {
		t.Skip("writes runs/native/ only with -args -write-native-runs")
	}
	files := nativeRunFiles()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(files[name]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A committed native run file of each arm and kind renders, with its measured inputs, into the
// run the driver executes: its arm, partition count and seed, its stopped replicas (one, but none
// in a file that kills or pauses a replica), the benchmark commit's fanoutproto, and the phases,
// scales, events and fault the file names, the read-once arm's kill of the router's owner among
// them.
func TestTheNativeRunFilesRenderIntoTheirArmsAndFaults(t *testing.T) {
	t.Parallel()
	type phase struct {
		scale, event, owner, fault string
	}
	cases := []struct {
		file       string
		layout     string
		partitions uint32
		seed       int64
		stopped    int
		phases     []phase
	}{
		{"runs/native/scan/load-p3-s20904.yaml", NativeLayoutScan, 3, 20904, 1, []phase{{scale: "1"}, {scale: "10"}}},
		{"runs/native/router/load-p32-s20905.yaml", NativeLayoutRouter, 32, 20905, 1, []phase{{scale: "1"}, {scale: "10"}}},
		{"runs/native/scan/broad-follow-p8-s20903.yaml", NativeLayoutScan, 8, 20903, 1, []phase{{scale: "fanout"}}},
		{"runs/native/router/reconnect-all-p2-s20904.yaml", NativeLayoutRouter, 2, 20904, 1, []phase{{scale: "1", event: "reconnect_all"}}},
		{"runs/native/scan/kill-delivering-replica-p4-s20903.yaml", NativeLayoutScan, 4, 20903, 0, []phase{{scale: "1", event: "kill_delivering_replica"}}},
		{"runs/native/router/kill-delivering-replica-p8-s20904.yaml", NativeLayoutRouter, 8, 20904, 0, []phase{{scale: "1", event: "kill_delivering_replica"}}},
		{"runs/native/router/kill-router-owner-p16-s20905.yaml", NativeLayoutRouter, 16, 20905, 0, []phase{{scale: "1", event: "kill_delivering_replica", owner: killOwnerRouter}}},
		{"runs/native/router/kill-nats-server-p1-s20903.yaml", NativeLayoutRouter, 1, 20903, 1, []phase{{scale: "1", event: "kill_nats_server"}}},
		{"runs/native/scan/paused-former-holder-p32-s20904.yaml", NativeLayoutScan, 32, 20904, 0, []phase{{scale: "1", fault: "paused_former_holder"}}},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			t.Parallel()
			job := renderJobForTest(t, nativeTestOptions(t, c.file))
			staged, err := base64.StdEncoding.DecodeString(driverEnv(t, job)["RUN_FILE_B64"].(string))
			if err != nil {
				t.Fatal(err)
			}
			rf, err := ParseRunFile(staged)
			if err != nil {
				t.Fatal(err)
			}
			rf.Harness.Commit = testHarnessCommit
			eff, err := ValidateRunFile(rf, nil)
			if err != nil {
				t.Fatalf("the rendered run does not validate: %v", err)
			}
			if eff.Run.Seed != c.seed || eff.Native == nil || eff.Native.Setup.Layout != c.layout || eff.Native.Setup.Partitions != c.partitions || eff.Native.StoppedReplicas != c.stopped {
				t.Errorf("the rendered run is seed %d, native %+v; want seed %d, layout %s, %d partitions, %d replicas stopped", eff.Run.Seed, eff.Native, c.seed, c.layout, c.partitions, c.stopped)
			}
			for _, b := range eff.Builds {
				if b.Program == programFanout && b.Commit != nativeTestBenchmarkCommit {
					t.Errorf("fanoutproto builds from %q, want the benchmark commit", b.Commit)
				}
			}
			if len(eff.Phases) != len(c.phases) {
				t.Fatalf("the rendered run has %d phases, want %d", len(eff.Phases), len(c.phases))
			}
			for i, want := range c.phases {
				got := eff.Phases[i]
				if len(got.Profiles) != 1 || got.Profiles[0].Scale != want.scale {
					t.Errorf("phase %s runs %+v, want scale %s", got.Name, got.Profiles, want.scale)
				}
				var event, owner, fault string
				if len(got.Events) > 0 {
					event = got.Events[0].Name
					owner, _ = got.Events[0].Params["owner"].(string)
				}
				if got.Fault != nil {
					fault = got.Fault.Name
				}
				if len(got.Events) > 1 || event != want.event || owner != want.owner || fault != want.fault {
					t.Errorf("phase %s has events %+v and fault %+v, want event %q (owner %q) and fault %q", got.Name, got.Events, got.Fault, want.event, want.owner, want.fault)
				}
			}
		})
	}
}
