package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// The pilot projects the shared newline-delimited BEP reader into its analysis model.
// ReadFile needs only the captured BEP, not a collector manifest or compact execution log.

// bepFile is what the reader takes from one BEP file.
type bepFile struct {
	Command string // the command of its started event (test, build, …); "" when it names none
	// UUID is the Bazel invocation's id and StartMillis its start (ms since the epoch), both from
	// the started event: the identity of each test attempt the file holds, wherever a copy of the
	// file is read, and the moment that ties it to the job that ran it. 0 when the event names none.
	UUID          string
	StartMillis   int64
	Configs       string              // the --config values after ci, joined by "+", or "plain"
	LocalTestJobs int                 // --local_test_jobs, 0 when the command set none
	CPU           map[string]string   // a configuration's id → its CPU (x86-64, arm64)
	Kind          map[string]string   // a label → its targetKind
	Size          map[string]string   // a label → its testSize
	Tags          map[string][]string // a label → its tags, as its targetConfigured gives them
	Shards        map[string]int      // a label → its shard count, from its testSummary
	// Selected gives each target a test command selected, with the CPU of its configuration,
	// whether or not an attempt of it ran: each target it configured (one whose analysis failed
	// among them), completed (one whose build failed among them), summed up or has a result of.
	// A build command selects no test, so its Selected is empty.
	Selected map[string]string
	Results  []bepResult
}

// bepResult is one TestResult: one attempt of one test action.
type bepResult struct {
	Label                 string
	Run, Shard, Attempt   int
	ConfigID              string
	Status                string
	Millis, StartMillis   int64
	CachedLocally, Remote bool
	Strategy              string
	Log, XML              string // the file's path under testlogs/, "" when the event names none
}

// testCommands are the commands whose BEP selects the tests they run.
var testCommands = []string{"test", "coverage"}

func readBEP(path string) (*bepFile, error) {
	stream, err := bep.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b := &bepFile{Configs: "plain", CPU: map[string]string{}, Kind: map[string]string{}, Size: map[string]string{}, Tags: map[string][]string{}, Shards: map[string]int{}, Selected: map[string]string{}}
	if started := stream.Started; started != nil {
		b.Command, b.UUID = started.Command, started.UUID
		if !started.Start.IsZero() {
			b.StartMillis = started.Start.UnixMilli()
		}
	}
	for _, options := range stream.OptionsParsed {
		// The job's own --config values are explicit; .bazelrc's expansions are shared.
		var configs []string
		for _, arg := range options.ExplicitCmdLine {
			if c, ok := strings.CutPrefix(arg, "--config="); ok && c != "ci" && !slices.Contains(configs, c) {
				configs = append(configs, c)
			}
		}
		if len(configs) > 0 {
			slices.Sort(configs)
			b.Configs = strings.Join(configs, "+")
		}
		for _, arg := range options.CmdLine {
			if n, ok := strings.CutPrefix(arg, "--local_test_jobs="); ok {
				_, _ = fmt.Sscan(n, &b.LocalTestJobs)
			}
		}
	}
	var targetCPUs []string
	for _, config := range stream.Configurations {
		b.CPU[config.ID] = cpuName(config.CPU)
		if !config.IsTool {
			addOnce(&targetCPUs, cpuName(config.CPU))
		}
	}
	selected := map[string]string{}
	selects := func(label, config string) {
		label = normalizeLabel(label)
		if selected[label] == "" {
			selected[label] = config
		}
	}
	for _, target := range stream.Configured {
		// Aborted analysis still selects the target even without a configured payload.
		label := normalizeLabel(target.Label)
		selects(label, "")
		b.Kind[label], b.Size[label], b.Tags[label] = target.TargetKind, target.TestSize, target.Tags
	}
	for _, target := range stream.Completed {
		selects(target.Label, target.Configuration)
	}
	for _, summary := range stream.TestSummaries {
		selects(summary.Label, summary.Configuration)
		b.Shards[normalizeLabel(summary.Label)] = int(summary.ShardCount)
	}
	for _, result := range stream.TestResults {
		id := result.ID
		selects(id.Label, id.Configuration)
		r := bepResult{
			Label: normalizeLabel(id.Label), Run: max(int(id.Run), 1), Shard: max(int(id.Shard), 1), Attempt: max(int(id.Attempt), 1),
			ConfigID: id.Configuration, Status: result.Status, Millis: result.Duration.Milliseconds(),
			CachedLocally: result.CachedLocally, Remote: result.ExecutionInfo.CachedRemotely, Strategy: result.ExecutionInfo.Strategy,
		}
		if !result.Start.IsZero() {
			r.StartMillis = result.Start.UnixMilli()
		}
		for _, out := range result.Outputs {
			switch out.Name {
			case "test.log":
				r.Log = testlogsPath(out.URI)
			case "test.xml":
				r.XML = testlogsPath(out.URI)
			}
		}
		b.Results = append(b.Results, r)
	}
	if !slices.Contains(testCommands, b.Command) {
		return b, nil
	}
	for label, config := range selected {
		switch {
		case config != "":
			b.Selected[label] = cpuOf(b, config)
		case len(targetCPUs) == 1:
			b.Selected[label] = targetCPUs[0]
		default:
			b.Selected[label] = "unknown-cpu"
		}
	}
	return b, nil
}

// moments are the times the file shows its command running, in ms since the epoch: its start,
// and the start and the end of each test attempt that names its start.
func (b *bepFile) moments() []int64 {
	moments := []int64{b.StartMillis}
	for _, r := range b.Results {
		if r.StartMillis > 0 {
			moments = append(moments, r.StartMillis, r.StartMillis+r.Millis)
		}
	}
	return moments
}

// cpuName is a configuration's CPU as the record names it.
func cpuName(cpu string) string {
	switch cpu {
	case "k8", "x86_64", "amd64":
		return "x86-64"
	case "aarch64", "arm64":
		return "arm64"
	case "":
		return "unknown-cpu"
	}
	return cpu
}

// normalizeLabel writes a label of the main repository as //package:name, however Bazel wrote it
// (@@//package:name under Bzlmod).
func normalizeLabel(label string) string {
	for _, prefix := range []string{"@@//", "@//"} {
		if rest, ok := strings.CutPrefix(label, prefix); ok {
			return "//" + rest
		}
	}
	return label
}

// testlogsPath is a test output's path under the testlogs directory, which is where the bazel-test
// action copies it in the artifact (the part of the path after the first /testlogs/, as the
// action's own `${dir#*/testlogs/}` takes it).
func testlogsPath(uri string) string {
	_, rest, ok := strings.Cut(strings.TrimPrefix(uri, "file://"), "/testlogs/")
	if !ok {
		return ""
	}
	return rest
}

// executed is true for a result whose test ran: a pass, a failure or a timeout. A target that
// failed to build or never started has no attempt to time.
func executed(status string) bool {
	switch status {
	case "PASSED", "FAILED", "FLAKY", "TIMEOUT":
		return true
	}
	return false
}

// limitSeconds uses the declared size, not a job's --test_timeout override. The pilot accepts only
// small and medium targets. A target without a declared size is medium.
func limitSeconds(size string) float64 {
	if strings.EqualFold(size, "SMALL") {
		return 60
	}
	return 300
}
