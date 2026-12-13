package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// Scratch-only admission, before writePlan creates either a manifest or label files.
const namespacePrototypeRef = "refs/heads/scratch/infra-8856-netns-prototype-85b8b356"
const namespacePrototypeLabel = "//packages/pi-envoy:bun_test"

var namespacePrototypeControls = []string{
	"--nocache_test_results", "--noremote_accept_cached",
	"--noremote_upload_local_results", "--remote_download_outputs=all",
}

type namespacePrototypeReceipt struct {
	PrototypeOnly     bool     `json:"prototype_only"`
	OwnershipProven   bool     `json:"ownership_proven"`
	Ref               string   `json:"ref"`
	Original          entry    `json:"original_configured_unit"`
	OriginalLabels    []string `json:"original_labels"`
	Scope             []string `json:"prototype_labels"`
	ExecutionControls []string `json:"execution_controls"`
}

func namespacePrototypeRequested(event, path string) (bool, error) {
	mode := os.Getenv("LEGION_NAMESPACE_PROTOTYPE_MODE")
	if mode != "" && mode != "false" && mode != "true" {
		return false, fmt.Errorf("namespace-prototype must be boolean")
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
	switch payload.Inputs["namespace-prototype"] {
	case true, "true":
		requested = true
	case nil, false, "false", "":
	default:
		return false, fmt.Errorf("namespace-prototype must be boolean")
	}
	if requested != (mode == "true") {
		return false, fmt.Errorf("namespace-prototype input and producer transport disagree")
	}
	if !requested {
		return false, nil
	}
	if event != "workflow_dispatch" || os.Getenv("GITHUB_EVENT_NAME") != event || os.Getenv("GITHUB_REF") != namespacePrototypeRef {
		return false, fmt.Errorf("namespace prototype requires the exact authorized workflow_dispatch ref")
	}
	for _, name := range []string{"every-job", "formal-models-deep", "host-inputs-capture"} {
		switch payload.Inputs[name] {
		case nil, false, "false", "":
		default:
			return false, fmt.Errorf("namespace prototype refuses %s", name)
		}
	}
	for _, name := range []string{"two-builds-previous", "migration-base", "formal-models-models", "as-pull-request-labels"} {
		if value := payload.Inputs[name]; value != nil && value != "" {
			return false, fmt.Errorf("namespace prototype refuses %s", name)
		}
	}
	switch payload.Inputs["round-trips"] {
	case nil, "", "default":
	default:
		return false, fmt.Errorf("namespace prototype refuses round-trips")
	}
	return true, nil
}

func namespacePrototypeSource() configurations.Configuration {
	return configurations.Configuration{
		Name: "pi-envoy", Architecture: "x86-64", Execution: "bazel", Command: "test", Flags: []string{},
		Executor: configurations.Executor{Workflow: ".github/workflows/ci-job-pi-envoy.yaml", Job: "pi-envoy",
			Matrix: []map[string]any{{}}, DeadlineMinutes: 15, Runner: "ubuntu-24.04"},
		PatternSets: []configurations.PatternSet{{From: "pi-envoy/pi-envoy", Patterns: []string{
			"//packages/contracts:build", "//packages/pi-envoy:typecheck", namespacePrototypeLabel,
			"//packages/pi-envoy:pack", "//.github/ci/jobs:pi-envoy_steps",
		}}},
	}
}

func prepareNamespacePrototype(p *shardPlan, file *configurations.File) error {
	if !p.SelectionComplete || p.PlacementError != "" || p.Outputs["planner_failed"] != "false" ||
		p.Event != "workflow_dispatch" || p.Profile != "full" || p.Scope != "" || p.RegistryMode != "head" ||
		p.Comparison != nil || p.Head != os.Getenv("GITHUB_SHA") || p.RunID == "" ||
		p.RunID != os.Getenv("GITHUB_RUN_ID") || p.Attempt != os.Getenv("GITHUB_RUN_ATTEMPT") {
		return fmt.Errorf("namespace prototype requires complete same-run native planning")
	}
	if _, ok := parseAttempt(p.Attempt); !ok {
		return fmt.Errorf("namespace prototype requires a valid attempt")
	}
	expected := namespacePrototypeSource()
	found := 0
	for _, c := range file.Configurations {
		if c.Name == expected.Name {
			found++
			if !reflect.DeepEqual(c, expected) {
				return fmt.Errorf("namespace prototype native configuration changed")
			}
		}
	}
	if found != 1 {
		return fmt.Errorf("namespace prototype requires exactly one native configuration")
	}
	labels := slices.Clone(expected.PatternSets[0].Patterns)
	slices.Sort(labels)
	chosen := -1
	for i, e := range p.Entries {
		if e.Caller != "pi-envoy" {
			continue
		}
		if chosen >= 0 || e.Entry != "pi-envoy-1" || e.Unit != "pi-envoy" || e.Leg != 1 || !e.Selected ||
			e.Architecture != expected.Architecture || e.Workflow != expected.Executor.Workflow ||
			e.Job != expected.Executor.Job || e.DeadlineMinutes != expected.Executor.DeadlineMinutes ||
			e.Matrix == nil || len(e.Matrix) != 0 || len(e.Groups) != 1 {
			return fmt.Errorf("namespace prototype native executor changed")
		}
		g := e.Groups[0]
		if g.Configuration != expected.Name || g.Execution != expected.Execution || g.Command != expected.Command ||
			len(g.StartupFlags) != 0 || len(g.Flags) != 0 || g.RunUnder != "" || !slices.Equal(g.Labels, labels) {
			return fmt.Errorf("namespace prototype native invocation or population changed")
		}
		chosen = i
	}
	if chosen < 0 {
		return fmt.Errorf("namespace prototype native unit is missing")
	}
	original := p.Entries[chosen]
	original.Groups = slices.Clone(original.Groups)
	p.NamespacePrototype = &namespacePrototypeReceipt{PrototypeOnly: true, Ref: namespacePrototypeRef,
		Original: original, OriginalLabels: labels, Scope: []string{namespacePrototypeLabel},
		ExecutionControls: slices.Clone(namespacePrototypeControls)}
	for i := range p.Entries {
		e := &p.Entries[i]
		e.Selected = i == chosen
		p.Outputs[callerOutput(e.Caller)] = "false"
		if output := unitOutput(e.Unit); output != "" {
			p.Outputs[output] = "false"
		}
		for j := range e.Groups {
			e.Groups[j].Labels = []string{}
		}
	}
	g := &p.Entries[chosen].Groups[0]
	g.Labels = []string{namespacePrototypeLabel}
	g.Flags = slices.Clone(namespacePrototypeControls)
	p.Outputs["pi_envoy"] = "true"
	p.Outputs["namespace_prototype"] = "true"
	p.Scope = "namespace-prototype"
	return p.applyPlacement()
}
