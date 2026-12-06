package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

// The BEP file of one bazel test command (--build_event_json_file): one JSON object for each build
// event, in proto3's JSON form, where an int64 is a string. The CI cache work's planned
// tools/bazelci/bep is not in this tree, so the reader decodes the events it needs itself.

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

type bepEvent struct {
	ID struct {
		Started    *struct{} `json:"started"`
		TestResult *struct {
			Label         string `json:"label"`
			Run           int    `json:"run"`
			Shard         int    `json:"shard"`
			Attempt       int    `json:"attempt"`
			Configuration struct {
				ID string `json:"id"`
			} `json:"configuration"`
		} `json:"testResult"`
		TestSummary *struct {
			Label         string `json:"label"`
			Configuration struct {
				ID string `json:"id"`
			} `json:"configuration"`
		} `json:"testSummary"`
		TargetConfigured *struct {
			Label string `json:"label"`
		} `json:"targetConfigured"`
		TargetCompleted *struct {
			Label         string `json:"label"`
			Configuration struct {
				ID string `json:"id"`
			} `json:"configuration"`
		} `json:"targetCompleted"`
		Configuration *struct {
			ID string `json:"id"`
		} `json:"configuration"`
		OptionsParsed *struct{} `json:"optionsParsed"`
	} `json:"id"`
	Started *struct {
		Command         string      `json:"command"`
		UUID            string      `json:"uuid"`
		StartTimeMillis json.Number `json:"startTimeMillis"`
		StartTime       string      `json:"startTime"`
	} `json:"started"`
	TestResult *struct {
		TestActionOutput []struct {
			Name string `json:"name"`
			URI  string `json:"uri"`
		} `json:"testActionOutput"`
		Millis        json.Number `json:"testAttemptDurationMillis"`
		StartMillis   json.Number `json:"testAttemptStartMillisEpoch"`
		Status        string      `json:"status"`
		CachedLocally bool        `json:"cachedLocally"`
		ExecutionInfo struct {
			Strategy       string `json:"strategy"`
			CachedRemotely bool   `json:"cachedRemotely"`
		} `json:"executionInfo"`
	} `json:"testResult"`
	TestSummary *struct {
		ShardCount int `json:"shardCount"`
	} `json:"testSummary"`
	Configured *struct {
		TargetKind string   `json:"targetKind"`
		TestSize   string   `json:"testSize"`
		Tag        []string `json:"tag"`
	} `json:"configured"`
	Configuration *struct {
		CPU    string `json:"cpu"`
		IsTool bool   `json:"isTool"`
	} `json:"configuration"`
	OptionsParsed *struct {
		ExplicitCmdLine []string `json:"explicitCmdLine"`
		CmdLine         []string `json:"cmdLine"`
	} `json:"optionsParsed"`
}

// testCommands are the commands whose BEP selects the tests they run.
var testCommands = []string{"test", "coverage"}

func readBEP(path string) (*bepFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b := &bepFile{Configs: "plain", CPU: map[string]string{}, Kind: map[string]string{}, Size: map[string]string{}, Tags: map[string][]string{}, Shards: map[string]int{}, Selected: map[string]string{}}
	// selected gives each target the id of its configuration, "" while no event of it names one
	// (a targetConfigured names none); targetCPUs are the CPUs of the configurations that are not
	// the tools'.
	selected := map[string]string{}
	var targetCPUs []string
	selects := func(label, config string) {
		label = normalizeLabel(label)
		if selected[label] == "" {
			selected[label] = config
		}
	}
	dec := json.NewDecoder(bufio.NewReader(f))
	for {
		var e bepEvent
		if err := dec.Decode(&e); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		switch {
		case e.ID.Started != nil && e.Started != nil:
			b.Command, b.UUID = e.Started.Command, e.Started.UUID
			switch {
			case e.Started.StartTimeMillis != "":
				if b.StartMillis, err = e.Started.StartTimeMillis.Int64(); err != nil {
					return nil, fmt.Errorf("%s: startTimeMillis %q: %w", path, e.Started.StartTimeMillis, err)
				}
			case e.Started.StartTime != "":
				start, err := time.Parse(time.RFC3339Nano, e.Started.StartTime)
				if err != nil {
					return nil, fmt.Errorf("%s: startTime %q: %w", path, e.Started.StartTime, err)
				}
				b.StartMillis = start.UnixMilli()
			}
		case e.ID.OptionsParsed != nil && e.OptionsParsed != nil:
			// The job's own --config values are the explicit ones: the bazel-test action passes
			// --config=ci and the unit's flags, and .bazelrc's expansion of them is the same for all.
			var configs []string
			for _, arg := range e.OptionsParsed.ExplicitCmdLine {
				if c, ok := strings.CutPrefix(arg, "--config="); ok && c != "ci" && !slices.Contains(configs, c) {
					configs = append(configs, c)
				}
			}
			if len(configs) > 0 {
				slices.Sort(configs)
				b.Configs = strings.Join(configs, "+")
			}
			for _, arg := range e.OptionsParsed.CmdLine {
				if n, ok := strings.CutPrefix(arg, "--local_test_jobs="); ok {
					_, _ = fmt.Sscan(n, &b.LocalTestJobs)
				}
			}
		case e.ID.Configuration != nil && e.Configuration != nil:
			b.CPU[e.ID.Configuration.ID] = cpuName(e.Configuration.CPU)
			if !e.Configuration.IsTool {
				addOnce(&targetCPUs, cpuName(e.Configuration.CPU))
			}
		case e.ID.TargetConfigured != nil:
			// An aborted payload (its analysis failed) selects the target all the same.
			selects(e.ID.TargetConfigured.Label, "")
			if e.Configured != nil {
				label := normalizeLabel(e.ID.TargetConfigured.Label)
				b.Kind[label] = e.Configured.TargetKind
				b.Size[label] = e.Configured.TestSize
				b.Tags[label] = e.Configured.Tag
			}
		case e.ID.TargetCompleted != nil:
			selects(e.ID.TargetCompleted.Label, e.ID.TargetCompleted.Configuration.ID)
		case e.ID.TestSummary != nil:
			selects(e.ID.TestSummary.Label, e.ID.TestSummary.Configuration.ID)
			if e.TestSummary != nil {
				b.Shards[normalizeLabel(e.ID.TestSummary.Label)] = e.TestSummary.ShardCount
			}
		case e.ID.TestResult != nil && e.TestResult != nil:
			id, t := e.ID.TestResult, e.TestResult
			selects(id.Label, id.Configuration.ID)
			r := bepResult{
				Label: normalizeLabel(id.Label), Run: max(id.Run, 1), Shard: max(id.Shard, 1), Attempt: max(id.Attempt, 1),
				ConfigID: id.Configuration.ID, Status: t.Status,
				CachedLocally: t.CachedLocally, Remote: t.ExecutionInfo.CachedRemotely, Strategy: t.ExecutionInfo.Strategy,
			}
			if t.Millis != "" {
				if r.Millis, err = t.Millis.Int64(); err != nil {
					return nil, fmt.Errorf("%s: %s: testAttemptDurationMillis %q: %w", path, r.Label, t.Millis, err)
				}
			}
			if t.StartMillis != "" {
				if r.StartMillis, err = t.StartMillis.Int64(); err != nil {
					return nil, fmt.Errorf("%s: %s: testAttemptStartMillisEpoch %q: %w", path, r.Label, t.StartMillis, err)
				}
			}
			for _, out := range t.TestActionOutput {
				switch out.Name {
				case "test.log":
					r.Log = testlogsPath(out.URI)
				case "test.xml":
					r.XML = testlogsPath(out.URI)
				}
			}
			b.Results = append(b.Results, r)
		}
	}
	if !slices.Contains(testCommands, b.Command) {
		return b, nil
	}
	for label, config := range selected {
		switch {
		case config != "":
			b.Selected[label] = cpuOf(b, config)
		case len(targetCPUs) == 1:
			// No event of it names its configuration (its analysis failed): the file's one.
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
