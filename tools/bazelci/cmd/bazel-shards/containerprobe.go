package main

import (
	"encoding/json"
	"fmt"
	"os"
)

const containerProbeRef = "refs/heads/scratch/infra-8856-browser-container-probe-2RnRMp"

func containerProbeRequested(event, path string) (bool, error) {
	mode := os.Getenv("LEGION_BROWSER_CONTAINER_PROBE_MODE")
	if mode != "" && mode != "false" && mode != "true" {
		return false, fmt.Errorf("browser-container-probe must be boolean")
	}
	if mode != "true" && event != "workflow_dispatch" {
		return false, nil
	}
	var payload struct {
		Inputs map[string]any `json:"inputs"`
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false, err
	}
	requested := false
	switch payload.Inputs["browser-container-probe"] {
	case true, "true":
		requested = true
	case nil, false, "false", "":
	default:
		return false, fmt.Errorf("browser-container-probe must be boolean")
	}
	if requested != (mode == "true") {
		return false, fmt.Errorf("browser container probe input and producer transport disagree")
	}
	if !requested {
		return false, nil
	}
	if event != "workflow_dispatch" || os.Getenv("GITHUB_EVENT_NAME") != event || os.Getenv("GITHUB_REF") != containerProbeRef {
		return false, fmt.Errorf("browser container probe requires its exact scratch workflow_dispatch ref")
	}
	for name, value := range payload.Inputs {
		switch name {
		case "browser-container-probe":
		case "round-trips":
			if value != nil && value != "" && value != "default" {
				return false, fmt.Errorf("browser container probe refuses %s", name)
			}
		default:
			if value != nil && value != false && value != "" && value != "false" {
				return false, fmt.Errorf("browser container probe refuses %s", name)
			}
		}
	}
	return true, nil
}

func prepareContainerProbe(p *shardPlan) error {
	if !p.SelectionComplete || p.PlacementError != "" || p.Outputs["planner_failed"] != "false" ||
		p.Event != "workflow_dispatch" || p.Profile != "full" || p.Scope != "" || p.RegistryMode != "head" ||
		p.Comparison != nil || !fullCommit.MatchString(p.Head) || p.Head != os.Getenv("GITHUB_SHA") || p.RunID == "" ||
		p.RunID != os.Getenv("GITHUB_RUN_ID") || p.Attempt != os.Getenv("GITHUB_RUN_ATTEMPT") {
		return fmt.Errorf("browser container probe requires complete same-run native planning")
	}
	if _, ok := parseAttempt(p.Attempt); !ok {
		return fmt.Errorf("browser container probe requires a valid attempt")
	}
	chosen := -1
	for i, e := range p.Entries {
		if e.Caller != "dispatch-browser" || e.Unit != "alone" || e.Leg != 1 {
			continue
		}
		if chosen >= 0 || !e.Selected || e.Architecture != "x86-64" ||
			e.Workflow != ".github/workflows/dispatch-browser.yaml" || e.Job != "alone" ||
			e.DeadlineMinutes != 18 || len(e.Matrix) != 1 || e.Matrix["project"] != "chromium-alone" || len(e.Groups) != 1 ||
			e.Groups[0].Configuration != "dispatch-browser-alone" || e.Groups[0].Execution != "bazel" ||
			e.Groups[0].Command != "test" || len(e.Groups[0].Labels) != 1 ||
			e.Groups[0].Labels[0] != "//packages/dispatch:e2e_chromium_alone" {
			return fmt.Errorf("browser container probe native executor changed")
		}
		chosen = i
	}
	if chosen < 0 {
		return fmt.Errorf("browser container probe native unit is missing")
	}
	for i := range p.Entries {
		e := &p.Entries[i]
		e.Selected = i == chosen
		p.Outputs[callerOutput(e.Caller)] = "false"
	}
	p.Outputs["go_notices"] = "false"
	p.Outputs["dispatch_two_builds_go"] = "false"
	p.Outputs["dispatch_browser"] = "true"
	p.Outputs["browser_container_probe"] = "true"
	p.Scope = "browser-container-probe"
	return p.applyPlacement()
}
