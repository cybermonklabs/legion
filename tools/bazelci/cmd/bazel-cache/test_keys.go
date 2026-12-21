package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

type testKeysReport struct {
	Targets []testKeysTarget `json:"targets"`
}

// testKeysTarget is one test target's keys: the distinct input keys of its own test spawns in the
// log, and whether every test result of it has a spawn there. A result Bazel's persistent action
// cache served (cachedLocally) has none, so its key is in an earlier run's log.
type testKeysTarget struct {
	Label  string   `json:"label"`
	Keys   []string `json:"keys"`
	Logged bool     `json:"logged"`
}

func newTestKeys(stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "test-keys DIR",
		Short: "Print the input keys of each test target of one invocation",
		Long: "DIR is one invocation's directory, a results directory or the invocation's bep.json and execution-log.binpb.zst as Bazel left them on the runner.\n" +
			"Print one JSON object: for each test target the build events report a test result for, sorted by label, the sorted distinct input keys of its own test spawns in the compact log, and logged, true when each of its test results has a spawn in the log.\n" +
			"A compact log cut short, or a spawn whose key cannot be computed, exits 1 with no keys.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(_ *cobra.Command, args []string) error {
			report, err := readTestKeys(args[0])
			if err != nil {
				return err
			}
			return json.NewEncoder(stdout).Encode(report)
		},
	}
}

func readTestKeys(dir string) (testKeysReport, error) {
	a, err := bep.ReadInvocation(dir)
	if err != nil {
		return testKeysReport{}, fmt.Errorf("%s: %w", dir, err)
	}
	results := map[resultKey]int{}
	keys := map[string]map[string]bool{}
	for _, r := range a.Stream.TestResults {
		results[resultKey{r.ID.Label, r.ID.Run, r.ID.Shard, r.ID.Attempt}]++
		keys[r.ID.Label] = map[string]bool{}
	}
	spawns := map[resultKey]int{}
	attempts := map[string]int32{}
	for i := range a.Log.Spawns {
		s := &a.Log.Spawns[i]
		if keys[s.TargetLabel] == nil || s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
			continue
		}
		key, err := spawnKey(a.Log, s)
		if err != nil {
			return testKeysReport{}, fmt.Errorf("%s: %w", dir, err)
		}
		keys[s.TargetLabel][key] = true
		testDir := testDir(s)
		where := s.TargetLabel + "\x00" + testDir
		attempts[where]++
		run, shard := coordinates(testDir)
		spawns[resultKey{s.TargetLabel, run, shard, attempts[where]}]++
	}
	logged := map[string]bool{}
	for label := range keys {
		logged[label] = true
	}
	for k, n := range results {
		if spawns[k] < n {
			logged[k.label] = false
		}
	}
	report := testKeysReport{Targets: []testKeysTarget{}}
	for _, label := range slices.Sorted(maps.Keys(keys)) {
		report.Targets = append(report.Targets, testKeysTarget{
			Label:  label,
			Keys:   append([]string{}, slices.Sorted(maps.Keys(keys[label]))...),
			Logged: logged[label] && len(keys[label]) > 0,
		})
	}
	return report, nil
}
