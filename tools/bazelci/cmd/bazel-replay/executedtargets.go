package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

func keptExecutionLog(keep, configuration string) *execlog.Log {
	log, _ := execlog.ReadFile(filepath.Join(keep, configuration+"-0000", "execution-log.binpb.zst"))
	return log
}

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

func jobExecutedTargets(keep string, groups []planGroup) executedTargetsFile {
	file := executedTargetsFile{Version: 1, Complete: len(groups) > 0, Targets: []executedTarget{}}
	for _, group := range groups {
		dir := filepath.Join(keep, group.Configuration+"-0000")
		stream, err := bep.ReadFile(filepath.Join(dir, "bep.json"))
		if err != nil {
			file.Complete = false
			continue
		}
		log := keptExecutionLog(keep, group.Configuration)
		targets, complete := executedTargets(stream, log)
		file.Complete = file.Complete && complete
		file.Targets = append(file.Targets, targets...)
	}
	return file
}

func newExecutedTargets(stdout io.Writer) *cobra.Command {
	var plan, job, entry, keep, out string
	cmd := &cobra.Command{
		Use:   "executed-targets",
		Short: "Write each staging entry's test spawns and their input keys, retaining cache-hit markers",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if plan == "" || job == "" || entry == "" || keep == "" || out == "" {
				return usageError{errors.New("--plan, --job, --entry, --keep and --out are needed")}
			}
			groups, err := planGroups(fromWorkingDirectory(plan), job, entry)
			file := executedTargetsFile{Version: 1, Targets: []executedTarget{}}
			if err == nil {
				file = jobExecutedTargets(fromWorkingDirectory(keep), groups)
			}
			data, err := json.Marshal(file)
			if err != nil {
				return err
			}
			out = fromWorkingDirectory(out)
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "executed-targets: %d target(s), complete=%t; wrote %s\n", len(file.Targets), file.Complete, out)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&plan, "plan", "", "the shard plan the changes job wrote")
	f.StringVar(&job, "job", "", "shard, browser or lint")
	f.StringVar(&entry, "entry", "", "the entry's name in the plan")
	f.StringVar(&keep, "keep", "", "the directory holding each group's kept build events and execution log")
	f.StringVar(&out, "out", "", "the executed-target file to write")
	return cmd
}
