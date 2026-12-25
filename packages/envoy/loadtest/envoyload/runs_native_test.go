package envoyload

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
// layout, the partition counts and the kinds, and the Batch every fanoutproto build of them sets,
// the one the inputs version records, rather than fanoutproto's default.
var (
	nativeRunSeeds         = []int{20903, 20904, 20905}
	nativeRunLayouts       = []string{NativeLayoutScan, NativeLayoutRouter}
	nativeBracketCounts    = []int{1, 2, 4, 8, 16, 32}
	nativeMostPartitions   = 32
	nativeRunPhaseDuration = "15m"
	nativeRunBatch         = 256
)

// nativeRunHead is the part every native run file opens with: its check, driver, seed and arm,
// with stopped of its replicas stopped, marked deciding, since every file of the generator is a run
// of the deciding benchmark, and its builds, fanoutproto's with its Batch, and program.
func nativeRunHead(layout string, partitions, seed, stopped int) string {
	return fmt.Sprintf(`checks: [fanout-v-bench-run]
driver: native
executor: load
seed: %d
native:
  layout: %s
  partitions: %d
  stopped_replicas: %d
  deciding: true
builds:
  - program: fanoutproto
    commit: %s
    settings:
      %s: "%d"
  - program: nats-server
programs:
  - program: fanoutproto
phases:
`, seed, layout, partitions, stopped, benchmarkCommitWord, fanoutBatchSetting, nativeRunBatch)
}

// nativeRunPhase is one phase of a native run file at scale, with its events or fault, whose steady
// window lasts nativeRunPhaseDuration (nativeRunPhaseOf).
func nativeRunPhase(name, scale, extra string) string {
	return nativeRunPhaseOf(name, scale, nativeRunPhaseDuration, extra)
}

// nativeRunPhaseOf is one phase of a native run file at scale whose steady window lasts duration,
// with its events or fault. It runs with fanoutproto's decision trace off: each such phase is
// compared across the two arms, and the trace's cost falls unequally on them.
func nativeRunPhaseOf(name, scale, duration, extra string) string {
	return fmt.Sprintf("  - name: %s\n    scale: %q\n    ramp: 2m\n    duration: %s\n    decision_trace: off\n%s", name, scale, duration, extra)
}

const nativeRunSettle = "settle:\n  bound: 2m\n"

// nativeFullStoreSeed is the seed whose load files hold the full-store phase, the first load-profile
// run at each partition count (README "The full-store phase").
const nativeFullStoreSeed = 20903

// nativeFullStorePhase is the full-store phase: one-times load with no ramp for 11 minutes, its
// fill_mailboxes event at its start holding ENVOY_MAILBOXES full for a minute, with a drain bound of
// 10, no fault, and fanoutproto's decision trace on, since no criterion reads the phase.
const nativeFullStorePhase = "  - name: full-store\n    scale: \"1\"\n    ramp: 0s\n    duration: 11m\n    decision_trace: on\n" +
	"    events:\n      - event: fill_mailboxes\n        at: 0s\n        hold: 1m\n        drain_bound: 10m\n"

// nativeMarginSeed is the seed of the margin files, the one seed the margin run reads.
const nativeMarginSeed = 20903

// nativeMarginPhase is the margin phase: ten-times load after a ramp of 2 minutes, its
// raise_partition ladder at its start climbing rungs of 3 minutes, each measured over its last 2,
// to rung 29 at the most, with a drain bound of 10 after the last, and fanoutproto's decision trace
// off, since each rung is read against the steady marks.
const nativeMarginPhase = "  - name: margin\n    scale: \"10\"\n    ramp: 2m\n    decision_trace: off\n" +
	"    events:\n      - event: raise_partition\n        at: 0s\n        rung: 3m\n        window: 2m\n        ceiling: 29\n        drain_bound: 10m\n"

// nativeShortSeed, nativeShortPartitions and nativeShortDuration are the short file's: of each arm,
// a deciding run at 2 partitions whose one-times phase of 5 minutes, its decision trace off, leads
// to the full-store phase, which turns the trace on, so that one short Job of each arm rehearses
// the deciding mark, the launcher's refusals and the full-store phase before the deciding runs.
const (
	nativeShortSeed       = 20903
	nativeShortPartitions = 2
	nativeShortDuration   = "5m"
)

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
		{"kill-delivering-replica", nativeRunPhase("kill-delivering-replica", "10", "    events:\n      - event: kill_delivering_replica\n        at: 9m\n        messages_after_move: 200\n"), 0},
		{"kill-nats-server", nativeRunPhase("kill-nats-server", "1", "    events:\n      - event: kill_nats_server\n        at: 9m\n        server: nats-2\n        down_for: 1m\n"), 1},
		{"paused-former-holder", nativeRunPhase("paused-former-holder", "1", "    fault:\n      fault: paused_former_holder\n"), 0},
	}
	nativeRouterKinds = []nativeRunKind{
		{"kill-router-owner", nativeRunPhase("kill-router-owner", "10", "    events:\n      - event: kill_delivering_replica\n        at: 9m\n        owner: router\n        messages_after_move: 200\n"), 0},
	}
)

// nativeRunFiles is every native run file by its path under the package: for each layout and
// seed, the one-times and ten-times loads at every partition count from 1 to 32, with seed 20903's
// repeat file at each count, its load without the full-store phase, and each kind at each bracket
// count, the read-once arm's own kinds among them on that arm; for each layout at each bracket
// count, the margin file of seed 20903, which stops one replica as a load file does; and for each
// layout the short file, which stops one replica too.
func nativeRunFiles() map[string]string {
	files := map[string]string{}
	for _, layout := range nativeRunLayouts {
		files[fmt.Sprintf("runs/native/%s/short-p%d-s%d.yaml", layout, nativeShortPartitions, nativeShortSeed)] = nativeRunHead(layout, nativeShortPartitions, nativeShortSeed, 1) +
			nativeRunPhaseOf("one-times", "1", nativeShortDuration, "") + nativeFullStorePhase + nativeRunSettle
		kinds := nativeRunKinds
		if layout == NativeLayoutRouter {
			kinds = append(slices.Clone(kinds), nativeRouterKinds...)
		}
		for _, seed := range nativeRunSeeds {
			for partitions := 1; partitions <= nativeMostPartitions; partitions++ {
				head := nativeRunHead(layout, partitions, seed, 1)
				phases := nativeRunPhase("one-times", "1", "") + nativeRunPhase("ten-times", "10", "")
				if seed == nativeFullStoreSeed {
					files[fmt.Sprintf("runs/native/%s/load-p%d-s%d-repeat.yaml", layout, partitions, seed)] = head + phases + nativeRunSettle
					phases += nativeFullStorePhase
				}
				files[fmt.Sprintf("runs/native/%s/load-p%d-s%d.yaml", layout, partitions, seed)] = head + phases + nativeRunSettle
			}
			for _, partitions := range nativeBracketCounts {
				for _, kind := range kinds {
					files[fmt.Sprintf("runs/native/%s/%s-p%d-s%d.yaml", layout, kind.name, partitions, seed)] = nativeRunHead(layout, partitions, seed, kind.stopped) + kind.phase + nativeRunSettle
				}
				if seed == nativeMarginSeed {
					files[fmt.Sprintf("runs/native/%s/margin-p%d-s%d.yaml", layout, partitions, seed)] = nativeRunHead(layout, partitions, seed, 1) + nativeMarginPhase + nativeRunSettle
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
// deciding run the driver executes, each file being the generator's: its arm, partition count and
// seed, its stopped replicas (one, but none in a file that kills or pauses a replica), the
// benchmark commit's fanoutproto with ENVOY_FANOUT_BATCH set to nativeRunBatch, and the phases,
// scales, events and fault the file names, the read-once arm's kill of the router's owner among
// them. The first load file of seed 20903 at each count holds, after its ten-times phase, the
// full-store phase: one-times load with no ramp for 11 minutes, its fill_mailboxes event at its
// start holding the store full for a minute with a drain
// bound of 10, and no fault; so does each arm's short file, of seed 20903 at 2 partitions, after a
// one-times phase of 5 minutes, its trace off; the count's repeat file, of seed 20903 too, is that
// load file without it, and no other file holds one. The margin file of each
// arm at each bracket count, of seed 20903 alone, holds one phase, margin, at ten times after a
// ramp of 2 minutes, its raise_partition event at its start climbing rungs of 3 minutes measured
// over their last 2, to rung 29, with a drain bound of 10: one step, 90 minutes of rungs at the
// most, its one read of the stored kinds in the run's duration; no other file holds the event.
// Fan-out's decision trace is off in every measured phase, the load files' one-times and ten-times
// phases, the margin phase and each stress profile's and fault's phase, and on in the full-store
// phase. Each replica's proxy file the driver writes for the run adds no delay between fan-out and
// any server, and each server's route proxy file adds production's reading of its link alone; the
// driver writes both from the run alone, so every phase runs through the same proxies.
func TestTheNativeRunFilesRenderIntoTheirArmsAndFaults(t *testing.T) {
	t.Parallel()
	type phase struct {
		scale, event, owner, fault string
		trace                      bool
		duration                   time.Duration
	}
	cases := []struct {
		file       string
		layout     string
		partitions uint32
		seed       int64
		stopped    int
		phases     []phase
	}{
		{"runs/native/scan/load-p3-s20903.yaml", NativeLayoutScan, 3, 20903, 1, []phase{{scale: "1"}, {scale: "10"}, {scale: "1", event: "fill_mailboxes", trace: true}}},
		{"runs/native/scan/load-p3-s20904.yaml", NativeLayoutScan, 3, 20904, 1, []phase{{scale: "1"}, {scale: "10"}}},
		{"runs/native/router/load-p32-s20903.yaml", NativeLayoutRouter, 32, 20903, 1, []phase{{scale: "1"}, {scale: "10"}, {scale: "1", event: "fill_mailboxes", trace: true}}},
		{"runs/native/scan/load-p3-s20903-repeat.yaml", NativeLayoutScan, 3, 20903, 1, []phase{{scale: "1"}, {scale: "10"}}},
		{"runs/native/router/load-p32-s20903-repeat.yaml", NativeLayoutRouter, 32, 20903, 1, []phase{{scale: "1"}, {scale: "10"}}},
		{"runs/native/router/load-p32-s20905.yaml", NativeLayoutRouter, 32, 20905, 1, []phase{{scale: "1"}, {scale: "10"}}},
		{"runs/native/scan/broad-follow-p8-s20903.yaml", NativeLayoutScan, 8, 20903, 1, []phase{{scale: "fanout"}}},
		{"runs/native/router/reconnect-all-p2-s20904.yaml", NativeLayoutRouter, 2, 20904, 1, []phase{{scale: "1", event: "reconnect_all"}}},
		{"runs/native/scan/kill-delivering-replica-p4-s20903.yaml", NativeLayoutScan, 4, 20903, 0, []phase{{scale: "10", event: "kill_delivering_replica"}}},
		{"runs/native/router/kill-delivering-replica-p8-s20904.yaml", NativeLayoutRouter, 8, 20904, 0, []phase{{scale: "10", event: "kill_delivering_replica"}}},
		{"runs/native/router/kill-router-owner-p16-s20905.yaml", NativeLayoutRouter, 16, 20905, 0, []phase{{scale: "10", event: "kill_delivering_replica", owner: killOwnerRouter}}},
		{"runs/native/router/kill-nats-server-p1-s20903.yaml", NativeLayoutRouter, 1, 20903, 1, []phase{{scale: "1", event: "kill_nats_server"}}},
		{"runs/native/scan/paused-former-holder-p32-s20904.yaml", NativeLayoutScan, 32, 20904, 0, []phase{{scale: "1", fault: "paused_former_holder"}}},
		{"runs/native/router/margin-p8-s20903.yaml", NativeLayoutRouter, 8, 20903, 1, []phase{{scale: "10", event: raisePartition}}},
		{"runs/native/scan/margin-p1-s20903.yaml", NativeLayoutScan, 1, 20903, 1, []phase{{scale: "10", event: raisePartition}}},
		{"runs/native/scan/short-p2-s20903.yaml", NativeLayoutScan, 2, 20903, 1, []phase{{scale: "1", duration: 5 * time.Minute}, {scale: "1", event: "fill_mailboxes", trace: true}}},
		{"runs/native/router/short-p2-s20903.yaml", NativeLayoutRouter, 2, 20903, 1, []phase{{scale: "1", duration: 5 * time.Minute}, {scale: "1", event: "fill_mailboxes", trace: true}}},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			t.Parallel()
			eff := renderedNativeRun(t, nativeTestOptions(t, c.file))
			if eff.Run.Seed != c.seed || eff.Native == nil || eff.Native.Setup.Layout != c.layout || eff.Native.Setup.Partitions != c.partitions || eff.Native.StoppedReplicas != c.stopped || !eff.Native.Deciding {
				t.Errorf("the rendered run is seed %d, native %+v; want seed %d, layout %s, %d partitions, %d replicas stopped, deciding", eff.Run.Seed, eff.Native, c.seed, c.layout, c.partitions, c.stopped)
			}
			for _, b := range eff.Builds {
				if b.Program == programFanout && (b.Commit != nativeTestBenchmarkCommit || b.Settings[fanoutBatchSetting] != fmt.Sprint(nativeRunBatch)) {
					t.Errorf("fanoutproto builds from %q with %s %q, want the benchmark commit with %d", b.Commit, fanoutBatchSetting, b.Settings[fanoutBatchSetting], nativeRunBatch)
				}
			}
			if batch, err := fanoutBatch(eff.Builds); err != nil || batch != nativeRunBatch {
				t.Errorf("the run's Batch is %d (%v), want %d", batch, err, nativeRunBatch)
			}
			w := clusterTestWorkload(t, t.TempDir(), eff.Native.RouteRTT)
			w.native.run = eff.Native
			if eff.Native.Settings.Replicas < 1 {
				t.Fatalf("the rendered run has %d replicas", eff.Native.Settings.Replicas)
			}
			for i := range eff.Native.Settings.Replicas {
				proxies, _ := w.replicaProxies(i)
				for _, route := range proxies.Routes {
					if delay := proxies.roundTrip(route); delay != 0 || !proxies.Record {
						t.Errorf("replica %d's proxy to %s adds %s and records %t, want no delay and every request kept", i, route.Server, delay, proxies.Record)
					}
				}
			}
			for _, server := range w.opts.Servers {
				proxies := w.routeProxyConfig(server)
				for _, route := range proxies.Routes {
					link, _ := eff.Native.RouteRTT.link(route.From, route.Server)
					if want := time.Duration(link.RoundTripMS * float64(time.Millisecond)); proxies.roundTrip(route) != want {
						t.Errorf("%s's route proxy for %s adds %s, want production's reading of the link, %s", server.Name, route.From, proxies.roundTrip(route), want)
					}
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
				if event == "fill_mailboxes" && (got.Name != "full-store" || got.Ramp != 0 || got.Duration != 11*time.Minute || got.Events[0].At != 0 ||
					got.Events[0].Params["hold"] != "1m" || got.Events[0].Params["drain_bound"] != "10m" || i != len(c.phases)-1) {
					t.Errorf("the full-store phase is %s at %d, ramp %s, duration %s, its event %+v; want full-store last, no ramp, 11m, fill_mailboxes at 0 with hold 1m and drain_bound 10m",
						got.Name, i, got.Ramp, got.Duration, got.Events[0])
				}
				if want.duration != 0 && got.Duration != want.duration {
					t.Errorf("phase %s runs for %s, want %s", got.Name, got.Duration, want.duration)
				}
				if event == raisePartition && (got.Name != "margin" || got.Ramp != 2*time.Minute || got.Events[0].At != 0 || i != 0 ||
					got.Margin == nil || *got.Margin != (marginSpec{Rung: 3 * time.Minute, Window: 2 * time.Minute, DrainBound: 10 * time.Minute, Ceiling: 29}) ||
					got.Duration != 30*3*time.Minute || got.Length != 2*time.Minute+30*3*time.Minute+10*time.Minute) {
					t.Errorf("the margin phase is %s at %d, ramp %s, ladder %+v, duration %s, length %s, its event %+v; want margin alone, a ramp of 2m, rungs of 3m measured over 2m to rung 29 in 90m with a drain bound of 10m, 102m long, raise_partition at 0",
						got.Name, i, got.Ramp, got.Margin, got.Duration, got.Length, got.Events[0])
				}
				if got.DecisionTrace != want.trace {
					t.Errorf("phase %s runs with fan-out's decision trace %t, want %t", got.Name, got.DecisionTrace, want.trace)
				}
			}
			// Each phase starts warm where its population differs from the phase before's: the
			// first, and each of another scale. Each step's read of the stored kinds is part of the
			// run, so its bound is in the run's duration beside the build allowance, the settle
			// bound and each phase, and before each step's clock a warm step's restore and
			// fan-out's start and any other step's starts and catch-up.
			want := DefaultLoadBuildAllowance + eff.Settle + time.Duration(len(c.phases))*storedKindsReadBound
			for i, p := range eff.Phases {
				want += p.Length
				warm := i == 0 || c.phases[i].scale != c.phases[i-1].scale
				if eff.Native.Warm[i] != warm {
					t.Errorf("phase %s starts warm %t, want %t", p.Name, eff.Native.Warm[i], warm)
				}
				live, absent := scheduleSessions(&p.Profiles[0].Axes)
				if warm {
					want += time.Duration(math.Ceil(float64(nativeTestSnapshotBytes)/nativeRestoreBytesPerSecond))*time.Second +
						time.Duration(math.Ceil(float64(live)/nativeStartsPerSecond))*time.Second + nativeWarmStartBound
				} else {
					want += time.Duration(math.Ceil(float64(live+absent)/nativeStartsPerSecond))*time.Second + catchUpBound
				}
			}
			if eff.Duration != want {
				t.Errorf("the run's duration is %s, want %s: its build allowance, settle bound, phases, each warm step's restore, each other step's starts and each step's read of the stored kinds", eff.Duration, want)
			}
		})
	}
	files := nativeRunFiles()
	for name, content := range files {
		if committed, err := os.ReadFile(name); err != nil || string(committed) != content {
			t.Errorf("%s is not the generator's file (%v); write runs/native/ again", name, err)
		}
		var partitions, seed int
		_, err := fmt.Sscanf(filepath.Base(name), "load-p%d-s%d.yaml", &partitions, &seed)
		full := err == nil && seed == nativeFullStoreSeed || strings.HasPrefix(filepath.Base(name), "short-")
		if holds := strings.Contains(content, "fill_mailboxes"); holds != full {
			t.Errorf("%s holds the full-store phase %t, want %t: only each load-p<n>-s20903.yaml and each short file does", name, holds, full)
		}
		_, err = fmt.Sscanf(filepath.Base(name), "margin-p%d-s%d.yaml", &partitions, &seed)
		margin := err == nil && seed == nativeMarginSeed && slices.Contains(nativeBracketCounts, partitions)
		if holds := strings.Contains(content, raisePartition); holds != margin {
			t.Errorf("%s holds the margin phase %t, want %t: only each margin-p<n>-s20903.yaml of a bracket count does", name, holds, margin)
		}
	}
	for _, layout := range nativeRunLayouts {
		for partitions := 1; partitions <= nativeMostPartitions; partitions++ {
			first := fmt.Sprintf("runs/native/%s/load-p%d-s%d.yaml", layout, partitions, nativeFullStoreSeed)
			repeat := strings.TrimSuffix(first, ".yaml") + "-repeat.yaml"
			if want := strings.Replace(files[first], nativeFullStorePhase, "", 1); want == files[first] || files[repeat] != want {
				t.Errorf("%s is %q, want %s without its full-store phase", repeat, files[repeat], first)
			}
		}
	}
	// Each kill file, of either kind, runs its kill at ten times, where R2 and R5 time a takeover.
	kills, err := filepath.Glob("runs/native/*/kill-delivering-replica-*.yaml")
	if err != nil || len(kills) == 0 {
		t.Fatalf("no committed kill-delivering-replica file (%v)", err)
	}
	routerKills, err := filepath.Glob("runs/native/router/kill-router-owner-*.yaml")
	if err != nil || len(routerKills) == 0 {
		t.Fatalf("no committed kill-router-owner file (%v)", err)
	}
	kills = append(kills, routerKills...)
	for _, name := range kills {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		rf, err := ParseRunFile(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, p := range rf.Phases {
			if p.Scale != "10" {
				t.Errorf("%s runs its phase %s at scale %q, want its kill at ten times", name, p.Name, p.Scale)
			}
		}
	}
}

// warmStartControls are the control runs of a native phase's warm start on each arm (README "Warm
// starts").
var warmStartControls = map[string]string{
	NativeLayoutScan:   "runs/native/controls/warm-start-p1-s20903.yaml",
	NativeLayoutRouter: "runs/native/controls/warm-start-router-p1-s20903.yaml",
}

// The warm start's control of each arm renders, from the measured profiles file, one fanout step
// of that arm on one partition, 21,690 scheduled and 79,390 absent sessions, which starts warm from
// its staged snapshot: its deadline holds, beside its build allowance, settle bound, phase and read
// of the stored kinds, only its snapshot's restore at nativeRestoreBytesPerSecond, its 21,690 live
// sessions' live subjects at nativeStartsPerSecond and fan-out's start, and no session start or
// catch-up. The same file rendered with -snapshot-build is the build of that snapshot, whose
// deadline holds its 101,080 starts and its 909,720 registration sources at
// nativeBuildSourcesPerSecond with the build's tail. The warm render refuses a snapshot no build
// made, naming the build to render, and the build's render refuses a snapshot that exists. Its
// control, a run_native.go that keeps a warm step's starts and catch-up, fails it.
func TestTheWarmStartControlRestoresItsFanoutStepInItsDeadline(t *testing.T) {
	t.Parallel()
	measured, err := os.ReadFile("profiles-measured-2026-12-24.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for layout, file := range warmStartControls {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, file)
			opts.ProfilesFile, opts.Profiles = "profiles-measured-2026-12-24.yaml", measured
			eff := renderedNativeRun(t, opts)
			if eff.Native == nil || eff.Native.Setup.Layout != layout || eff.Native.Setup.Partitions != 1 || !eff.Native.Deciding ||
				len(eff.Phases) != 1 || len(eff.Phases[0].Profiles) != 1 || eff.Phases[0].Profiles[0].Scale != "fanout" {
				t.Fatalf("the control renders %+v with phases %+v, want one fanout step of the %s arm on one partition", eff.Native, eff.Phases, layout)
			}
			live, absent := scheduleSessions(&eff.Phases[0].Profiles[0].Axes)
			if live != 21690 || absent != 79390 {
				t.Errorf("the step holds %d scheduled and %d absent sessions, want 21,690 and 79,390", live, absent)
			}
			if !slices.Equal(eff.Native.Warm, []bool{true}) || eff.Native.Snapshots["warm-start"].Bytes != nativeTestSnapshotBytes {
				t.Fatalf("the control starts warm %v from %+v, want its one phase warm from its staged snapshot", eff.Native.Warm, eff.Native.Snapshots)
			}
			restore := time.Duration(math.Ceil(float64(nativeTestSnapshotBytes)/nativeRestoreBytesPerSecond))*time.Second +
				time.Duration(math.Ceil(21690.0/nativeStartsPerSecond))*time.Second + nativeWarmStartBound
			if want := DefaultLoadBuildAllowance + eff.Settle + eff.Phases[0].Length + storedKindsReadBound + restore; eff.Duration != want {
				t.Errorf("the control's duration is %s, want %s, with %s for its restore and fan-out's start", eff.Duration, want, restore)
			}

			build := opts
			build.SnapshotBuild = "warm-start"
			build.SnapshotIndex = func(context.Context, string) (*SnapshotIndex, error) { return nil, nil }
			built := renderedNativeRun(t, build)
			if built.Native.SnapshotBuild != "warm-start" || len(built.Phases) != 1 || slices.Contains(built.Native.Warm, true) {
				t.Fatalf("the build renders %+v, want the build of phase warm-start alone, starting nothing warm", built.Native)
			}
			starts := time.Duration(math.Ceil(101080.0/nativeStartsPerSecond)) * time.Second
			takes := time.Duration(math.Ceil(909720.0/nativeBuildSourcesPerSecond)) * time.Second
			if want := DefaultLoadBuildAllowance + starts + takes + snapshotBuildTail; built.Duration != want {
				t.Errorf("the build's duration is %s, want %s, with %s of starts and %s for fan-out to take their sources", built.Duration, want, starts, takes)
			}
			build.SnapshotIndex = nativeTestSnapshotIndex
			if _, err := RenderJobManifest(build); err == nil || !strings.Contains(err.Error(), "exists") {
				t.Errorf("the build of a snapshot that exists renders (%v), want a refusal", err)
			}
			missing := opts
			missing.SnapshotIndex = func(context.Context, string) (*SnapshotIndex, error) { return nil, nil }
			if _, err := RenderJobManifest(missing); err == nil || !strings.Contains(err.Error(), "-snapshot-build warm-start") {
				t.Errorf("a warm phase with no snapshot renders (%v), want a refusal naming its build", err)
			}
		})
	}
}

// A run file's fill_mailboxes is refused, naming why: on a run on the listener, with a hold or a
// drain_bound that is no positive duration, with at, hold and drain_bound past its phase's end, and
// beside another event or a planted fault in its phase. The committed full-store phase renders.
func TestAFillMailboxesEventIsRefusedOutsideItsPhaseAndBounds(t *testing.T) {
	t.Parallel()
	const event = "        drain_bound: 10m\n"
	for _, row := range []struct {
		name, from, to, refusal string
		listener                bool
	}{
		{"on the listener", "    duration: 10m\n", "    duration: 10m\n    events:\n      - event: fill_mailboxes\n        at: 0s\n        hold: 1m\n        drain_bound: 5m\n",
			"fill_mailboxes is a native run's event", true},
		{"a hold of 0", "hold: 1m", "hold: 0s", "hold 0s is not a positive duration", false},
		{"a negative drain_bound", "drain_bound: 10m", "drain_bound: -1m", "drain_bound -1m is not a positive duration", false},
		{"past the phase's end", "drain_bound: 10m", "drain_bound: 10m1s", "pass the phase's end at 11m0s", false},
		{"beside another event", event, event + "      - event: reconnect_all\n        at: 5m\n", "fill_mailboxes is the one event of its phase", false},
		{"beside a fault", event, event + "    fault:\n      fault: paused_former_holder\n", "fill_mailboxes is the one event of its phase", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, nativeTestRunFiles[0])
			if row.listener {
				opts = jobTestOptions(jobTestLoadRun)
			}
			if _, err := RenderJobManifest(opts); err != nil {
				t.Fatalf("the run file renders unchanged with %v", err)
			}
			changed := strings.Replace(string(opts.RunFileData), row.from, row.to, 1)
			if changed == string(opts.RunFileData) {
				t.Fatalf("the run file holds no %q", row.from)
			}
			opts.RunFileData = []byte(changed)
			if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("the run file renders: %v, want a refusal naming %q", err, row.refusal)
			}
		})
	}
}

// A native phase's decision_trace is on or off, and on where the run file leaves it out, as a smoke
// run's own file does; each replica starts with the first phase's state in
// ENVOY_FANOUT_DECISION_TRACE. decision_trace is refused on a run on the listener and as any other
// value, and so is a fanoutproto build that sets ENVOY_FANOUT_DECISION_TRACE, which the driver sets.
func TestAPhasesDecisionTraceDefaultsOnAndTheFirstPhaseStartsEachReplica(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		edit   func(string) string
		traces []bool
		env    string
	}{
		{"as generated", func(s string) string { return s }, []bool{false, false, true}, "off"},
		{"left out", strings.NewReplacer("    decision_trace: off\n", "", "    decision_trace: on\n", "").Replace, []bool{true, true, true}, "on"},
		{"on in the first phase", func(s string) string { return strings.Replace(s, "decision_trace: off", "decision_trace: on", 1) }, []bool{true, false, true}, "on"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, nativeTestRunFiles[0])
			opts.RunFileData = []byte(row.edit(string(opts.RunFileData)))
			eff := renderedNativeRun(t, opts)
			var traces []bool
			for _, phase := range eff.Phases {
				traces = append(traces, phase.DecisionTrace)
			}
			if !slices.Equal(traces, row.traces) {
				t.Errorf("the phases run with fan-out's decision trace %v, want %v", traces, row.traces)
			}
			w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: newNativeWorkload(eff)}
			env, err := w.nativeFanoutEnv(fanoutInstanceID(0))
			if err != nil {
				t.Fatal(err)
			}
			if got := env["ENVOY_FANOUT_DECISION_TRACE"]; got != row.env {
				t.Errorf("a replica starts with ENVOY_FANOUT_DECISION_TRACE %q, want %q", got, row.env)
			}
		})
	}
	for _, row := range []struct {
		name, from, to, refusal string
		listener                bool
	}{
		{"on the listener", "    duration: 10m\n", "    duration: 10m\n    decision_trace: on\n", "decision_trace is refused on a run on the listener", true},
		{"neither on nor off", "decision_trace: off", "decision_trace: yes", `decision_trace "yes" is not on or off`, false},
		{"a build setting", "    settings:\n", "    settings:\n      ENVOY_FANOUT_DECISION_TRACE: \"on\"\n",
			"setting ENVOY_FANOUT_DECISION_TRACE", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, nativeTestRunFiles[0])
			if row.listener {
				opts = jobTestOptions(jobTestLoadRun)
			}
			changed := strings.Replace(string(opts.RunFileData), row.from, row.to, 1)
			if changed == string(opts.RunFileData) {
				t.Fatalf("the run file holds no %q", row.from)
			}
			opts.RunFileData = []byte(changed)
			if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("the run file renders: %v, want a refusal naming %q", err, row.refusal)
			}
		})
	}
}

// renderedNativeRun is the run the driver executes from the Job opts renders: the run file it
// stages, validated as the driver validates it.
func renderedNativeRun(t *testing.T, opts JobRenderOptions) *EffectiveRun {
	t.Helper()
	job := renderJobForTest(t, opts)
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
	return eff
}
