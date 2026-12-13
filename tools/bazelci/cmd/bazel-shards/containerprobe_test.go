package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func containerProbeFixture(t *testing.T) *shardPlan {
	t.Helper()
	for name, value := range map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": containerProbeRef,
		"GITHUB_SHA": testHead, "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "1", "LEGION_BROWSER_CONTAINER_PROBE_MODE": "true"} {
		t.Setenv(name, value)
	}
	p, _ := planFixture(t, "workflow_dispatch")
	p.RunID, p.Attempt = "123", "1"
	p.Outputs["held_back"] = "{}"
	p.Outputs["planner_failed"] = "false"
	p.Entries = append(p.Entries, entry{Entry: "dispatch-browser-alone-1", Caller: "dispatch-browser", Unit: "alone", Leg: 1,
		Architecture: "x86-64", Workflow: ".github/workflows/dispatch-browser.yaml", Job: "alone",
		Matrix: map[string]any{"project": "chromium-alone"}, DeadlineMinutes: 18, Selected: true,
		Groups: []group{{Configuration: "dispatch-browser-alone", Execution: "bazel", Command: "test", Flags: []string{"--test_env=LC_ALL"},
			Labels: []string{"//packages/dispatch:e2e_chromium_alone"}, Count: 1}}})
	return p
}

func TestContainerProbeKeepsOriginalLegAndInvocation(t *testing.T) {
	p := containerProbeFixture(t)
	before, err := json.Marshal(p.Entries[len(p.Entries)-1])
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareContainerProbe(p); err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(p.Entries[len(p.Entries)-1])
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("probe changed the original native executor: %s -> %s (%v)", before, after, err)
	}
	selected := 0
	for _, e := range p.Entries {
		if e.Selected {
			selected++
			if e.Caller != "dispatch-browser" || e.Unit != "alone" || e.Leg != 1 {
				t.Fatalf("probe admitted another executor: %+v", e)
			}
		}
	}
	if selected != 1 || p.Outputs["caller"] == "true" || len(p.Requested) != 1 || len(p.Requested["dispatch-browser"]["alone"]) != 1 || p.Requested["dispatch-browser"]["alone"][0] != 1 {
		t.Fatalf("probe did not preserve one physical leg: %+v", p.Requested)
	}
}

func TestContainerProbeRefusesChangedExecutorOrIncompletePlan(t *testing.T) {
	for name, mutate := range map[string]func(*shardPlan){
		"architecture": func(p *shardPlan) { p.Entries[len(p.Entries)-1].Architecture = "arm64" },
		"matrix":       func(p *shardPlan) { p.Entries[len(p.Entries)-1].Matrix["project"] = "firefox-alone" },
		"deadline":     func(p *shardPlan) { p.Entries[len(p.Entries)-1].DeadlineMinutes++ },
		"population": func(p *shardPlan) {
			p.Entries[len(p.Entries)-1].Groups[0].Labels = []string{"//packages/dispatch:e2e_chromium_bus"}
		},
		"placement": func(p *shardPlan) { p.PlacementError = "incomplete" },
		"head":      func(p *shardPlan) { p.Head = testBase },
		"attempt":   func(p *shardPlan) { p.Attempt = "2" },
		"duplicate": func(p *shardPlan) { p.Entries = append(p.Entries, p.Entries[len(p.Entries)-1]) },
	} {
		t.Run(name, func(t *testing.T) {
			p := containerProbeFixture(t)
			mutate(p)
			if err := prepareContainerProbe(p); err == nil {
				t.Fatal("changed probe executor or source identity was admitted")
			}
		})
	}
}

func TestContainerProbeAdmissionBindsRefTransportAndConflictingInputs(t *testing.T) {
	for _, fault := range []string{"", "ref", "transport", "every-job", "two-builds-previous", "round-trips", "formal-models-deep"} {
		t.Run(fault, func(t *testing.T) {
			containerProbeFixture(t)
			inputs := map[string]any{"browser-container-probe": true, "round-trips": "default"}
			switch fault {
			case "ref":
				t.Setenv("GITHUB_REF", "refs/heads/main")
			case "transport":
				t.Setenv("LEGION_BROWSER_CONTAINER_PROBE_MODE", "false")
			case "every-job", "formal-models-deep":
				inputs[fault] = true
			case "two-builds-previous", "round-trips":
				inputs[fault] = "other"
			}
			raw, err := json.Marshal(map[string]any{"inputs": inputs})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "event.json")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			requested, err := containerProbeRequested("workflow_dispatch", path)
			if fault == "" {
				if err != nil || !requested {
					t.Fatalf("valid probe refused: %v", err)
				}
			} else if err == nil || requested {
				t.Fatalf("%s admitted an unsupported probe", fault)
			}
		})
	}
}
