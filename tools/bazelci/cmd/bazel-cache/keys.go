package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

func newKeys(stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "keys EXEC_LOG",
		Short: "Print each test target's input key from a compact execution log",
		Long: "Read one compact execution log (--execution_log_compact_file) and print one JSON object: each test target's label and the input key of its test spawns, " +
			"the lower-case hex SHA-256 of the spawn's arguments, environment, platform and typed inputs (the key `ran --diff` compares). " +
			"A target whose test ran as several spawns (shards, runs or attempts) with different keys has them joined by commas, sorted. " +
			"A log whose entries the reader does not know gives no key and fails; a log cut short gives the keys of its whole entries.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(_ *cobra.Command, args []string) error {
			log, err := execlog.ReadFile(args[0])
			if err != nil {
				return err
			}
			keys, err := testKeys(log)
			if err != nil {
				return err
			}
			data, err := json.Marshal(keys)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "%s\n", data)
			return err
		},
	}
}

// testKeys is each test target's input key, from its test spawns, leaving out the spawns that
// generate test.xml.
func testKeys(log *execlog.Log) (map[string]string, error) {
	byLabel := map[string][]string{}
	for i := range log.Spawns {
		s := &log.Spawns[i]
		if s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
			continue
		}
		key, err := log.InputKey(s)
		if err != nil {
			return nil, fmt.Errorf("target %q entry %d: %w", s.TargetLabel, s.Entry, err)
		}
		if !slices.Contains(byLabel[s.TargetLabel], key) {
			byLabel[s.TargetLabel] = append(byLabel[s.TargetLabel], key)
		}
	}
	keys := make(map[string]string, len(byLabel))
	for label, list := range byLabel {
		slices.Sort(list)
		keys[label] = strings.Join(list, ",")
	}
	return keys, nil
}
