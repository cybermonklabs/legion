package envoyload

import (
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeNativeRuns has TestTheNativeRunFilesAreTheGeneratorsOutput write runs/native/ from the
// generator, removing each file there it does not make:
// go test -run '^TestTheNativeRunFilesAreTheGeneratorsOutput$' ./loadtest/envoyload -args -write-native-runs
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
// with one replica stopped, and its builds and program.
func nativeRunHead(layout string, partitions, seed int) string {
	return fmt.Sprintf(`checks: [fanout-v-bench-run]
driver: native
executor: load
seed: %d
native:
  layout: %s
  partitions: %d
  stopped_replicas: 1
builds:
  - program: fanoutproto
    commit: %s
  - program: nats-server
programs:
  - program: fanoutproto
phases:
`, seed, layout, partitions, benchmarkCommitWord)
}

// nativeRunPhase is one phase of a native run file at scale, with its events or fault.
func nativeRunPhase(name, scale, extra string) string {
	return fmt.Sprintf("  - name: %s\n    scale: %q\n    ramp: 2m\n    duration: %s\n%s", name, scale, nativeRunPhaseDuration, extra)
}

const nativeRunSettle = "settle:\n  bound: 2m\n"

// nativeRunKinds are the stress profiles and planted faults, each one phase, that a native run
// file of the bracket counts holds.
var nativeRunKinds = []struct{ name, phase string }{
	{"broad-follow", nativeRunPhase("broad-follow", "fanout", "")},
	{"reconnect-all", nativeRunPhase("reconnect-all", "1", "    events:\n      - event: reconnect_all\n        at: 9m\n")},
	{"kill-delivering-replica", nativeRunPhase("kill-delivering-replica", "1", "    events:\n      - event: kill_delivering_replica\n        at: 9m\n        messages_after_move: 200\n")},
	{"kill-nats-server", nativeRunPhase("kill-nats-server", "1", "    events:\n      - event: kill_nats_server\n        at: 9m\n        server: nats-2\n        down_for: 1m\n")},
	{"paused-former-holder", nativeRunPhase("paused-former-holder", "1", "    fault:\n      fault: paused_former_holder\n")},
}

// nativeRunFiles is every native run file by its path under the package: for each layout and
// seed, the one-times and ten-times loads at every partition count from 1 to 32, and each kind
// at each bracket count.
func nativeRunFiles() map[string]string {
	files := map[string]string{}
	for _, layout := range nativeRunLayouts {
		for _, seed := range nativeRunSeeds {
			for partitions := 1; partitions <= nativeMostPartitions; partitions++ {
				files[fmt.Sprintf("runs/native/%s/load-p%d-s%d.yaml", layout, partitions, seed)] = nativeRunHead(layout, partitions, seed) +
					nativeRunPhase("one-times", "1", "") + nativeRunPhase("ten-times", "10", "") + nativeRunSettle
			}
			for _, partitions := range nativeBracketCounts {
				for _, kind := range nativeRunKinds {
					files[fmt.Sprintf("runs/native/%s/%s-p%d-s%d.yaml", layout, kind.name, partitions, seed)] = nativeRunHead(layout, partitions, seed) + kind.phase + nativeRunSettle
				}
			}
		}
	}
	return files
}

// Every file under runs/native/ is the generator's, byte for byte, and the generator makes no file
// that is not there; each renders with synthetic measured inputs into a native run of its arm.
func TestTheNativeRunFilesAreTheGeneratorsOutput(t *testing.T) {
	want := nativeRunFiles()
	if *writeNativeRuns {
		if err := os.RemoveAll("runs/native"); err != nil {
			t.Fatal(err)
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte(want[name]), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := map[string]string{}
	err := filepath.WalkDir("runs/native", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		got[filepath.ToSlash(path)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			t.Errorf("%s is no file of the generator", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != want[name] {
			t.Errorf("%s differs from the generator's output; write the files again with -args -write-native-runs", name)
		}
	}
	if t.Failed() {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		opts := nativeTestOptions(t, name)
		staged, err := stageNativeInputs([]byte(want[name]), opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rf, err := ParseRunFile(staged)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rf.Harness.Commit = testHarnessCommit
		eff, err := ValidateRunFile(rf, nil)
		if err != nil {
			t.Errorf("%s does not validate with its inputs: %v", name, err)
			continue
		}
		if layout := strings.Split(name, "/")[2]; eff.Native == nil || eff.Native.Setup.Layout != layout || eff.Native.StoppedReplicas != 1 {
			t.Errorf("%s is the native run %+v, want layout %s with one replica stopped", name, eff.Native, layout)
		}
	}
}
