package main

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// This observation-only ref must never become the implementation handoff head.
const hostInputsRef = "refs/heads/scratch/infra-8856-browser-inputs-963f662b"
const hostInputsWorkflow = ".github/workflows/dispatch-browser.yaml"
const hostInputsAskCardSource = "dispatch-browser-pr-ask-card"

func hostInputsRequested(event, ref, mode string) (bool, error) {
	switch mode {
	case "", "false":
		return false, nil
	case "true":
		if event != "workflow_dispatch" || ref != hostInputsRef {
			return false, fmt.Errorf("host-input capture requires workflow_dispatch on the exact authorized scratch ref")
		}
		return true, nil
	default:
		return false, fmt.Errorf("host-inputs-capture must be boolean")
	}
}

func validateHostInputsInputs(inputs map[string]any) error {
	switch inputs["host-inputs-capture"] {
	case true, "true":
	default:
		return fmt.Errorf("host-input capture requires the actual workflow input")
	}
	for _, name := range [...]string{"every-job", "formal-models-deep"} {
		switch inputs[name] {
		case nil, false, "false", "":
		default:
			return fmt.Errorf("host-input capture refuses %s", name)
		}
	}
	for _, name := range [...]string{"two-builds-previous", "migration-base", "formal-models-models"} {
		if value := inputs[name]; value != nil && value != "" {
			return fmt.Errorf("host-input capture refuses %s", name)
		}
	}
	switch inputs["round-trips"] {
	case nil, "", "default":
		return nil
	default:
		return fmt.Errorf("host-input capture refuses round-trips")
	}
}

type hostInputsSource struct {
	name, caller, unit, job, profile string
	deadline                         int
	flags, labels                    []string
	matrix                           []map[string]any
	censusOnly                       bool
}

var hostInputsHostFlags = []string{
	"--test_env=HOME", "--test_env=DISPATCH_E2E_PG_IMAGE", "--test_env=DISPATCH_E2E_PG_CONNECTIONS",
	"--test_env=GITHUB_WORKSPACE", "--test_env=RUNNER_TEMP", "--test_env=LC_ALL", "--test_env=LANG",
	"--nozip_undeclared_test_outputs", "--remote_download_outputs=all",
}

var hostInputsSources = []hostInputsSource{
	{name: "dispatch-browser-alone", caller: "dispatch-browser", unit: "alone", job: "alone", deadline: 18,
		flags: []string{"--test_env=DISPATCH_E2E_PG_CONNECTIONS", "--test_env=GITHUB_WORKSPACE", "--test_env=RUNNER_TEMP",
			"--test_env=PLAYWRIGHT_BROWSERS_PATH", "--test_env=LC_ALL", "--test_env=LANG",
			"--nozip_undeclared_test_outputs", "--remote_download_outputs=all"},
		matrix: []map[string]any{{"project": "chromium-alone"}, {"project": "chromium-bus"}, {"project": "firefox-alone"}, {"project": "webkit-alone"}},
		labels: []string{"//packages/dispatch:e2e_chromium_alone", "//packages/dispatch:e2e_chromium_bus",
			"//packages/dispatch:e2e_firefox_alone", "//packages/dispatch:e2e_webkit_alone"}},
	{name: "dispatch-browser-embedder", caller: "dispatch-browser", unit: "embedder", job: "embedder", deadline: 19,
		flags: hostInputsHostFlags, matrix: []map[string]any{{}},
		labels: []string{"//.github/ci/jobs:dispatch-browser_steps", "//packages/dispatch:e2e_embedder"}},
	{name: "dispatch-browser-multiprocess", caller: "dispatch-browser", unit: "multiprocess", job: "multiprocess", deadline: 33,
		flags: []string{"--test_env=HOME", "--test_env=DISPATCH_E2E_PG_IMAGE", "--test_env=DISPATCH_E2E_PG_CONNECTIONS",
			"--test_env=DISPATCH_E2E_PG_STALL_DIR", "--test_env=DISPATCH_E2E_RETENTION_BUILD", "--test_env=GITHUB_WORKSPACE",
			"--test_env=RUNNER_TEMP", "--test_env=LC_ALL", "--test_env=LANG", "--nozip_undeclared_test_outputs", "--remote_download_outputs=all"},
		matrix: []map[string]any{{}}, labels: []string{"//packages/dispatch:e2e_multiprocess"}},
	{name: hostInputsAskCardSource, caller: "dispatch-browser-pr", unit: "ask-card", job: "ask-card", profile: "pull-request", deadline: 20,
		flags: hostInputsHostFlags, matrix: []map[string]any{{}}, labels: []string{"//packages/dispatch:e2e_ask_card"}},
	// The PR embedder route stays ineligible on this dispatch; its native source must still agree.
	{name: "dispatch-browser-pr-embedder", caller: "dispatch-browser-pr", unit: "embedder", job: "embedder", profile: "pull-request", deadline: 19,
		flags: hostInputsHostFlags, matrix: []map[string]any{{}}, censusOnly: true,
		labels: []string{"//.github/ci/jobs:dispatch-browser-pr_steps", "//packages/dispatch:e2e_embedder"}},
}

func prepareHostInputs(p *shardPlan, file *configurations.File) error {
	if !p.HostInputsCapture || !p.SelectionComplete || p.PlacementError != "" || p.Outputs["planner_failed"] != "false" ||
		p.Event != "workflow_dispatch" || p.Profile != "full" || p.Scope != "" ||
		!fullCommit.MatchString(p.Head) || p.Head != os.Getenv("GITHUB_SHA") ||
		p.RunID == "" || p.RunID != os.Getenv("GITHUB_RUN_ID") || p.Attempt != os.Getenv("GITHUB_RUN_ATTEMPT") {
		return fmt.Errorf("host-input capture requires complete same-run native planning")
	}
	if _, ok := parseAttempt(p.Attempt); !ok {
		return fmt.Errorf("host-input capture requires a valid producer attempt")
	}
	return p.admitHostInputs(file)
}

func (p *shardPlan) admitHostInputs(file *configurations.File) error {
	admitted := map[string]bool{}
	for _, source := range hostInputsSources {
		var config *configurations.Configuration
		for i := range file.Configurations {
			c := &file.Configurations[i]
			if c.Name == source.name {
				if config != nil {
					return fmt.Errorf("duplicate host-input source %s", source.name)
				}
				config = c
			}
		}
		if config == nil || config.Architecture != "x86-64" || config.Executor.Runner != "ubuntu-24.04" ||
			config.Executor.Workflow != hostInputsWorkflow || config.Executor.Job != source.job ||
			config.Executor.DeadlineMinutes != source.deadline || !reflect.DeepEqual(config.Executor.Matrix, source.matrix) ||
			len(config.PatternSets) != 1 || config.PatternSets[0].From != source.caller+"/"+source.unit ||
			!slices.Equal(config.PatternSets[0].Patterns, source.labels) || config.PatternSets[0].TargetTag != "" ||
			config.Profile != source.profile || config.Tag != "" || config.Execution != "bazel" || config.Command != "test" ||
			len(config.StartupFlags) != 0 || config.RunUnder != "" || !slices.Equal(config.Flags, source.flags) {
			return fmt.Errorf("host-input native source changed: %s", source.name)
		}
		seen := map[int]bool{}
		for _, e := range p.Entries {
			if e.Caller != source.caller || e.Unit != source.unit {
				continue
			}
			if e.Leg < 1 || e.Leg > len(source.matrix) || seen[e.Leg] || e.Entry != source.name+"-"+strconv.Itoa(e.Leg) ||
				e.Architecture != config.Architecture || e.Workflow != config.Executor.Workflow || e.Job != source.job ||
				e.DeadlineMinutes != source.deadline || !reflect.DeepEqual(e.Matrix, source.matrix[e.Leg-1]) || len(e.Groups) != 1 {
				return fmt.Errorf("host-input native entry changed: %s", e.Entry)
			}
			seen[e.Leg] = true
			g := e.Groups[0]
			labels := share(source.labels, len(source.matrix), e.Leg)
			if source.censusOnly {
				labels = []string{}
			}
			if e.Selected == source.censusOnly || g.Configuration != source.name || g.Execution != config.Execution ||
				g.Command != config.Command || !slices.Equal(g.Flags, source.flags) || len(g.StartupFlags) != 0 ||
				g.RunUnder != "" || !slices.Equal(g.Labels, labels) {
				return fmt.Errorf("host-input native selection/invocation changed: %s", e.Entry)
			}
			if !source.censusOnly {
				admitted[e.Entry] = true
			}
		}
		if len(seen) != len(source.matrix) {
			return fmt.Errorf("host-input source lacks its native entries: %s", source.name)
		}
	}
	for i := range p.Entries {
		e := &p.Entries[i]
		e.Selected = admitted[e.Entry]
		p.Outputs[callerOutput(e.Caller)] = "false"
		if e.Unit == "go-notices" || e.Unit == "dispatch-two-builds-go" {
			p.Outputs[callerOutput(e.Unit)] = "false"
		}
		if !e.Selected {
			for j := range e.Groups {
				e.Groups[j].Labels = []string{}
			}
		}
	}
	for _, e := range p.Entries {
		if e.Selected {
			p.Outputs[callerOutput(e.Caller)] = "true"
		}
	}
	p.Outputs["host_inputs_capture"] = "true"
	p.Scope = "host-inputs-capture"
	return p.applyPlacement()
}
