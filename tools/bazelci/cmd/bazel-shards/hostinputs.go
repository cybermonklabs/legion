package main

import (
	"fmt"
	"os"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// This scratch-only mode admits whole original units of three existing executor families.
// Admission requires the actual workflow input and exact ref, before any labels are published.
const hostInputsRef = "refs/heads/scratch/infra-8856-host-inputs-corrected-61cd7f76"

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
	name, caller, unit, workflow, job, architecture, runner, captureLabel string
	legs, deadline                                                        int
	flags                                                                 []string
}

var hostInputsSources = []hostInputsSource{
	{name: "docs-site", caller: "docs", unit: "site", workflow: ".github/workflows/docs-site.yaml",
		job: "build", architecture: "x86-64", runner: "ubuntu-24.04", legs: 1, deadline: 25,
		flags: []string{"--test_env=HOME", "--test_env=DATABASE_URL"}, captureLabel: "//docs/site:build"},
	{name: "sessions-script", caller: "sessions-script", unit: "sessions-script",
		workflow: ".github/workflows/ci-job-sessions-script.yaml", job: "sessions-script",
		architecture: "arm64", runner: "ubuntu-24.04-arm", legs: 1, deadline: 10,
		flags: []string{}, captureLabel: "//scripts/sessions:bun_test"},
	{name: "daemon-go-legs", caller: "daemon-go", unit: "legs",
		workflow: ".github/workflows/ci-job-daemon-go.yaml", job: "daemon-go-legs",
		architecture: "x86-64", runner: "ubuntu-24.04", legs: 3, deadline: 88,
		flags:        []string{"--test_timeout=900", "--test_env=LEGION_RUN_FUZZ_ITERS", "--test_env=LEGION_E2E_PG_DSN"},
		captureLabel: "//scripts:stage1_skeleton_test"},
}

func prepareHostInputs(p *shardPlan, file *configurations.File) error {
	// runPlan owns mode/ref validation. The receipt retains this instrumentation input.
	if !p.HostInputsCapture || !p.SelectionComplete || p.PlacementError != "" || p.Outputs["planner_failed"] != "false" ||
		p.Event != "workflow_dispatch" || p.Profile != "full" || p.Scope != "" ||
		p.Head != os.Getenv("GITHUB_SHA") || p.RunID == "" || p.RunID != os.Getenv("GITHUB_RUN_ID") ||
		p.Attempt != os.Getenv("GITHUB_RUN_ATTEMPT") {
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
		// Pin the catalog once. plan() derives entry invocation and platform fields from it.
		if config == nil || config.Architecture != source.architecture ||
			config.Executor.Runner != source.runner || config.Executor.Workflow != source.workflow ||
			config.Executor.Job != source.job || config.Executor.DeadlineMinutes != source.deadline ||
			len(config.Executor.Matrix) != source.legs || len(config.PatternSets) != 1 ||
			config.PatternSets[0].From != source.caller+"/"+source.unit || config.Profile != "" ||
			config.Tag != "" || config.Execution != "bazel" || config.Command != "test" ||
			!slices.Equal(config.Flags, source.flags) {
			return fmt.Errorf("host-input native source changed: %s", source.name)
		}
		for i, matrix := range config.Executor.Matrix {
			if matrix == nil || (source.legs == 1 && len(matrix) != 0) ||
				(source.legs > 1 && (len(matrix) != 1 || fmt.Sprint(matrix["leg"]) != strconv.Itoa(i+1))) {
				return fmt.Errorf("host-input native matrix changed: %s", source.name)
			}
		}
		captureLabels := 0
		for _, e := range p.Entries {
			if e.Caller != source.caller || e.Unit != source.unit {
				continue
			}
			if !e.Selected || len(e.Groups) != 1 || !slices.Equal(e.Groups[0].Flags, config.Flags) || len(e.Groups[0].Labels) == 0 {
				return fmt.Errorf("host-input native selection/invocation changed: %s", e.Entry)
			}
			if slices.Contains(e.Groups[0].Labels, source.captureLabel) {
				captureLabels++
			}
			admitted[e.Entry] = true
		}
		if captureLabels != 1 {
			return fmt.Errorf("host-input source lacks its one native capture target: %s", source.name)
		}
	}
	for i := range p.Entries {
		e := &p.Entries[i]
		e.Selected = admitted[e.Entry]
		callerKey, unitKey := unitOutputs(e.Caller, e.Unit)
		p.Outputs[callerKey] = "false"
		if unitKey != "" {
			p.Outputs[unitKey] = "false"
		}
		if !e.Selected {
			for j := range e.Groups {
				e.Groups[j].Labels = []string{}
			}
		}
	}
	for _, e := range p.Entries {
		if e.Selected {
			callerKey, unitKey := unitOutputs(e.Caller, e.Unit)
			p.Outputs[callerKey] = "true"
			if unitKey != "" {
				p.Outputs[unitKey] = "true"
			}
		}
	}
	p.Outputs["host_inputs_capture"] = "true"
	p.Scope = "host-inputs-capture"
	return p.applyPlacement()
}
