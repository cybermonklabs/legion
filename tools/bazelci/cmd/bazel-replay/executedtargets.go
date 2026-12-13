package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

type executedTargetsFile struct {
	Version  int              `json:"version"`
	Complete bool             `json:"complete"`
	Targets  []executedTarget `json:"targets"`
}

type executedTarget struct {
	Label  string          `json:"label"`
	Status string          `json:"status"`
	Spawns []executedSpawn `json:"spawns"`
}

type executedSpawn struct {
	Key      string `json:"key"`
	CacheHit bool   `json:"cache_hit"`
}

// usableExecutionLog refuses partial logs and pairs from different Bazel invocations before a
// key is read. A missing key must never become evidence for a retry at identical inputs.
func usableExecutionLog(s *bep.Stream, log *execlog.Log) bool {
	return s != nil && s.Started != nil && log != nil && log.Cut == nil && log.KeyError() == nil &&
		log.Invocation.ID != "" && log.Invocation.ID == s.Started.UUID
}

// resultSpawn binds a result to its test's output directory and attempt, not just its label.
// Bazel lists test.outputs, not test.log, as a TestRunner output. It moves a failed attempt's
// test.log to test_attempts/attempt_N.log when retrying; the spawn still names the same output
// directory. Counting that directory's TestRunner spawns (without XML generation) preserves the
// attempt identity, including independent shard/run directories.
func resultSpawn(r bep.TestResult, spawns []*execlog.Spawn) *execlog.Spawn {
	var logPath string
	for _, ref := range r.Outputs {
		if ref.Name == "test.log" && ref.Kind == bep.FileURI {
			u, err := url.Parse(ref.URI)
			if err == nil && u.Scheme == "file" && u.Host == "" {
				logPath = u.Path
			}
		}
	}
	if logPath == "" {
		return nil
	}
	attempts := map[string]int32{}
	for _, spawn := range spawns {
		for _, output := range spawn.Outputs {
			if !strings.HasSuffix(output, "/test.outputs") {
				continue
			}
			dir := strings.TrimSuffix(output, "/test.outputs")
			attempts[dir]++
			if attempts[dir] != r.ID.Attempt {
				continue
			}
			if !strings.HasSuffix(logPath, "/"+dir+"/test.log") &&
				!strings.HasSuffix(logPath, fmt.Sprintf("/%s/test_attempts/attempt_%d.log", dir, r.ID.Attempt)) {
				continue
			}
			failed := spawn.ExitCode != 0 || spawn.Status != ""
			if (r.Status != "PASSED") != failed {
				return nil
			}
			return spawn
		}
	}
	return nil
}

func failedInputKeys(s *bep.Stream, log *execlog.Log, label string) []string {
	if !usableExecutionLog(s, log) {
		return nil
	}
	spawns := log.TestSpawns(label)
	var keys []string
	for _, r := range s.TestResults {
		if mainLabel(r.ID.Label) != label || r.Status == "PASSED" {
			continue
		}
		spawn := resultSpawn(r, spawns)
		if spawn == nil {
			return nil
		}
		key, err := log.InputKey(spawn)
		if err != nil {
			return nil
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func executedTargets(s *bep.Stream, log *execlog.Log) ([]executedTarget, bool) {
	if s == nil {
		return nil, false
	}
	usable := usableExecutionLog(s, log)
	complete := usable && s.LastMessage && s.Finished != nil
	targets := make([]executedTarget, 0, len(s.TestSummaries))
	for _, summary := range s.TestSummaries {
		target := executedTarget{Label: mainLabel(summary.Label), Status: summary.OverallStatus, Spawns: []executedSpawn{}}
		if usable {
			spawns := log.TestSpawns(target.Label)
			matched := map[*execlog.Spawn]bool{}
			for _, result := range s.TestResults {
				if result.ID.Label != summary.Label || result.ID.Configuration != summary.Configuration {
					continue
				}
				spawn := resultSpawn(result, spawns)
				if spawn == nil {
					if !result.CachedLocally && !result.ExecutionInfo.CachedRemotely {
						complete = false
					}
					continue
				}
				matched[spawn] = true
			}
			for _, spawn := range spawns {
				if !matched[spawn] {
					complete = false
					continue
				}
				key, err := log.InputKey(spawn)
				if err != nil {
					complete = false
					continue
				}
				target.Spawns = append(target.Spawns, executedSpawn{Key: key, CacheHit: spawn.CacheHit})
			}
		}
		targets = append(targets, target)
	}
	return targets, complete
}

func newExecutedTargets(stdout io.Writer) *cobra.Command {
	var leg, part, out string
	cmd := &cobra.Command{
		Use:   "executed-targets",
		Short: "Write a staging leg's test spawns and their input keys",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if leg == "" || part == "" || out == "" {
				return usageError{errors.New("--leg, --part and --out are needed")}
			}
			file := executedTargetsFile{Version: 1, Targets: []executedTarget{}}
			labels, partErr := readPart(fromWorkingDirectory(part))
			dir := filepath.Join(fromWorkingDirectory(leg), "ordinary")
			stream, streamErr := bep.ReadFile(filepath.Join(dir, "bep.json"))
			log, _ := execlog.ReadFile(filepath.Join(dir, "execution-log.binpb.zst"))
			if partErr == nil && streamErr == nil {
				file.Targets, file.Complete = executedTargets(streamForPart(stream, labels), log)
				found := make(map[string]bool, len(file.Targets))
				for _, target := range file.Targets {
					found[wholeLabel(target.Label)] = true
				}
				for _, label := range labels {
					if !found[label] {
						file.Complete = false
					}
				}
			}
			out = fromWorkingDirectory(out)
			if err := writeEvidence(out, file); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "executed-targets: %d target(s), complete=%t; wrote %s\n", len(file.Targets), file.Complete, out)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&leg, "leg", "", "the leg's evidence directory")
	f.StringVar(&part, "part", "", "the leg's target labels")
	f.StringVar(&out, "out", "", "the executed-target file to write")
	return cmd
}
