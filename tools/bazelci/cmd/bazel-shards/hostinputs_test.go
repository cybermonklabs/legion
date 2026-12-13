package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func browserHostInputsFixture(t *testing.T, capture bool) (*shardPlan, *configurations.File) {
	t.Helper()
	file := &configurations.File{}
	for _, source := range hostInputsSources {
		matrix := make([]map[string]any, len(source.matrix))
		for i, coordinate := range source.matrix {
			matrix[i] = map[string]any{}
			for name, value := range coordinate {
				matrix[i][name] = value
			}
		}
		file.Configurations = append(file.Configurations, configurations.Configuration{
			Name: source.name, Architecture: "x86-64", Execution: "bazel", Command: "test",
			Profile: source.profile, Flags: slices.Clone(source.flags),
			Executor: configurations.Executor{Workflow: hostInputsWorkflow, Job: source.job,
				Matrix: matrix, DeadlineMinutes: source.deadline, Runner: "ubuntu-24.04"},
			PatternSets: []configurations.PatternSet{{From: source.caller + "/" + source.unit,
				Patterns: slices.Clone(source.labels)}},
		})
	}
	file.Configurations = append(file.Configurations, configurations.Configuration{
		Name: "other", Architecture: "arm64", Execution: "bazel", Command: "test",
		Executor: configurations.Executor{Workflow: ".github/workflows/other.yaml", Job: "other",
			Matrix: []map[string]any{{}}, DeadlineMinutes: 8, Runner: "ubuntu-24.04-arm"},
		PatternSets: []configurations.PatternSet{{From: "other/other", Patterns: []string{"//other:test"}}},
	})
	p, err := plan(file, planOptions{head: testHead, base: testBase, event: "workflow_dispatch", mode: "head", hostInputsCapture: capture},
		dependencies{query: func(expression string) ([]target, error) {
			var result []target
			for _, c := range file.Configurations {
				if c.Expression() == expression {
					for _, label := range c.PatternSets[0].Patterns {
						result = append(result, target{Label: label})
					}
					break
				}
			}
			return result, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	p.RunID, p.Attempt = "4242", "1"
	return p, file
}

func browserHostInputsEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv("GITHUB_REF", hostInputsRef)
	t.Setenv("LEGION_HOST_INPUTS_CAPTURE_MODE", "true")
	t.Setenv("GITHUB_SHA", testHead)
	t.Setenv("GITHUB_RUN_ID", "4242")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
}

func TestBrowserHostInputsPreservesNativeUnitsAndProjectCoordinates(t *testing.T) {
	browserHostInputsEnvironment(t)
	p, catalog := browserHostInputsFixture(t, true)
	before := selectedPopulation(p)
	if err := prepareHostInputs(p, catalog); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]int{
		"dispatch-browser":    {"alone": {1, 2, 3, 4}, "embedder": {1}, "multiprocess": {1}},
		"dispatch-browser-pr": {"ask-card": {1}},
	}
	if !reflect.DeepEqual(p.Requested, want) || p.Profile != "full" || p.Event != "workflow_dispatch" ||
		p.Outputs["other"] != "false" || p.Outputs["host_inputs_capture"] != "true" {
		t.Fatalf("wrong native admission: %+v", p)
	}
	for _, e := range p.Entries {
		if e.Selected && !slices.Equal(e.Groups[0].Labels, before[e.Entry]) {
			t.Fatalf("native selection changed: %s", e.Entry)
		}
		if !e.Selected && len(e.Groups[0].Labels) != 0 {
			t.Fatalf("unselected source retained executable labels: %s", e.Entry)
		}
	}
	path := filepath.Join(t.TempDir(), "configured-plan.json")
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	actual, err := readPlan(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual.Requested, want) || actual.Head != testHead || actual.CIBaseSHA != testBase ||
		actual.RunID != "4242" || actual.Attempt != "1" || !actual.HostInputsCapture {
		t.Fatalf("lost source/run identity: %+v", actual)
	}
}

func TestBrowserHostInputsDefaultOffKeepsNativeProfile(t *testing.T) {
	p, _ := browserHostInputsFixture(t, false)
	if p.HostInputsCapture || p.Scope != "" || p.Outputs["other"] != "true" {
		t.Fatalf("capture-off changed ordinary planning: %+v", p)
	}
	for _, e := range p.Entries {
		if e.Caller == "dispatch-browser-pr" && e.Selected {
			t.Fatalf("ordinary workflow_dispatch admitted PR-only source: %s", e.Entry)
		}
	}
	t.Setenv("LEGION_HOST_INPUTS_CAPTURE", "1")
	if slices.Contains(commandEnvironment(p), "LEGION_HOST_INPUTS_CAPTURE=1") {
		t.Fatal("unadmitted environment enabled capture")
	}
}

func TestBrowserHostInputsRefusesChangedSourcesAndSelections(t *testing.T) {
	for _, fault := range []string{"missing", "duplicate", "runner", "deadline", "profile", "matrix", "project-label", "flags", "patterns", "startup", "run-under", "tag", "held", "entry-matrix", "extra-label", "missing-entry", "pr-embedder-route"} {
		t.Run(fault, func(t *testing.T) {
			p, catalog := browserHostInputsFixture(t, true)
			switch fault {
			case "missing":
				catalog.Configurations = catalog.Configurations[1:]
			case "duplicate":
				catalog.Configurations = append(catalog.Configurations, catalog.Configurations[0])
			case "runner":
				catalog.Configurations[0].Executor.Runner = "ubuntu-24.04-arm"
			case "deadline":
				catalog.Configurations[0].Executor.DeadlineMinutes++
			case "profile":
				catalog.Configurations[3].Profile = ""
			case "matrix":
				catalog.Configurations[0].Executor.Matrix[0]["project"] = "firefox-alone"
			case "project-label":
				p.Entries[0].Groups[0].Labels = []string{"//packages/dispatch:e2e_firefox_alone"}
			case "flags":
				p.Entries[0].Groups[0].Flags = []string{"--test_filter=one"}
			case "patterns":
				catalog.Configurations[0].PatternSets[0].Patterns = []string{"//packages/dispatch/..."}
			case "startup":
				catalog.Configurations[0].StartupFlags = []string{"--batch"}
			case "run-under":
				catalog.Configurations[0].RunUnder = "//other:wrapper"
			case "tag":
				catalog.Configurations[0].PatternSets[0].TargetTag = "one"
			case "held":
				p.Entries[0].Selected = false
			case "entry-matrix":
				p.Entries[0].Matrix = map[string]any{"project": "webkit-alone"}
			case "extra-label":
				p.Entries[0].Groups[0].Labels = append(p.Entries[0].Groups[0].Labels, "//other:test")
			case "missing-entry":
				p.Entries = p.Entries[1:]
			case "pr-embedder-route":
				catalog.Configurations[4].PatternSets[0].From = "dispatch-browser/embedder"
			}
			if err := p.admitHostInputs(catalog); err == nil {
				t.Fatal("changed native source admitted")
			}
		})
	}
}

func TestBrowserHostInputsExactRefAndRunBoundaries(t *testing.T) {
	for _, tc := range []struct {
		event, ref, mode string
		want, refused    bool
	}{
		{"workflow_dispatch", hostInputsRef, "true", true, false},
		{"workflow_dispatch", hostInputsRef, "", false, false},
		{"workflow_dispatch", hostInputsRef, "false", false, false},
		{"workflow_dispatch", hostInputsRef + "-other", "false", false, false},
		{"workflow_dispatch", hostInputsRef + "-other", "true", false, true},
		{"workflow_dispatch", strings.ToUpper(hostInputsRef), "true", false, true},
		{"merge_group", hostInputsRef, "true", false, true},
		{"pull_request", hostInputsRef, "true", false, true},
		{"schedule", hostInputsRef, "true", false, true},
		{"workflow_dispatch", hostInputsRef, "1", false, true},
	} {
		got, err := hostInputsRequested(tc.event, tc.ref, tc.mode)
		if got != tc.want || (err != nil) != tc.refused {
			t.Fatalf("scope (%s, %s, %s) = %v, %v", tc.event, tc.ref, tc.mode, got, err)
		}
	}
	for _, fault := range []string{"sha", "run", "attempt", "event", "mode", "incomplete", "placement"} {
		t.Run(fault, func(t *testing.T) {
			browserHostInputsEnvironment(t)
			p, catalog := browserHostInputsFixture(t, true)
			switch fault {
			case "sha":
				t.Setenv("GITHUB_SHA", testBase)
			case "run":
				t.Setenv("GITHUB_RUN_ID", "other")
			case "attempt":
				t.Setenv("GITHUB_RUN_ATTEMPT", "2")
			case "event":
				p.Event = "merge_group"
			case "mode":
				p.HostInputsCapture = false
			case "incomplete":
				p.SelectionComplete = false
			case "placement":
				p.PlacementError = "unavailable"
			}
			if err := prepareHostInputs(p, catalog); err == nil {
				t.Fatal("unbound capture admitted")
			}
		})
	}
}

func TestBrowserHostInputsRequiresActualDispatchInput(t *testing.T) {
	for _, body := range []string{`{}`, `{"host-inputs-capture":false}`, `{"host-inputs-capture":"1"}`, `{"host-inputs-capture":true,"every-job":true}`, `{"host-inputs-capture":true,"round-trips":"plain"}`, `{"host-inputs-capture":true,"migration-base":"head"}`} {
		var inputs map[string]any
		if err := json.Unmarshal([]byte(body), &inputs); err != nil {
			t.Fatal(err)
		}
		if err := validateHostInputsInputs(inputs); err == nil {
			t.Fatalf("invalid dispatch admitted: %s", body)
		}
	}
	if err := validateHostInputsInputs(map[string]any{"host-inputs-capture": true}); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserHostInputsExecutionRequiresSameScratchAttempt(t *testing.T) {
	browserHostInputsEnvironment(t)
	p, catalog := browserHostInputsFixture(t, true)
	if err := prepareHostInputs(p, catalog); err != nil {
		t.Fatal(err)
	}
	if err := p.checkIdentity(testHead, "4242", "1"); err != nil {
		t.Fatal(err)
	}
	if err := p.checkIdentity(testHead, "4242", "2"); err == nil {
		t.Fatal("capture accepted a previous attempt's plan")
	}
	t.Setenv("GITHUB_REF", hostInputsRef+"-other")
	if err := p.checkIdentity(testHead, "4242", "1"); err == nil {
		t.Fatal("capture accepted another ref")
	}
}

func TestBrowserHostInputsCLIPrewritesNothingOnRefusal(t *testing.T) {
	root, base, head := plannedRepository(t,
		map[string]string{"BUILD.bazel": "# base\n"},
		map[string]string{"BUILD.bazel": "# head\n"})
	_, catalog := planFixture(t, "workflow_dispatch")
	raw, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, ref, mode, body, refusal string
		code                           int
	}{
		{"source", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true}}`, "host-input native source changed", 1},
		{"wrong-ref", hostInputsRef + "-other", "true", `{"inputs":{"host-inputs-capture":true}}`, "exact authorized scratch ref", 1},
		{"missing-input", hostInputsRef, "true", `{"inputs":{}}`, "actual workflow input", 2},
		{"false-input", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":false}}`, "actual workflow input", 2},
		{"every-job", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"every-job":true}}`, "refuses every-job", 2},
		{"two-builds", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"two-builds-previous":"head"}}`, "refuses two-builds-previous", 2},
		{"deep", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"formal-models-deep":true}}`, "refuses formal-models-deep", 2},
		{"models", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"formal-models-models":"one"}}`, "refuses formal-models-models", 2},
		{"round-trips", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"round-trips":"plain"}}`, "refuses round-trips", 2},
		{"off", hostInputsRef, "false", `{"inputs":{"host-inputs-capture":false}}`, "", 0},
		{"absent", hostInputsRef, "", `{"inputs":{}}`, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			browserHostInputsEnvironment(t)
			t.Setenv("GITHUB_SHA", head)
			t.Setenv("GITHUB_REF", tc.ref)
			t.Setenv("LEGION_HOST_INPUTS_CAPTURE_MODE", tc.mode)
			directory := t.TempDir()
			files := map[string]string{
				"configurations.json":         string(raw),
				".github/workflows/ci.yaml":   "jobs:\n  caller:\n    uses: ./.github/workflows/work.yaml\n",
				".github/workflows/work.yaml": "jobs:\n  producer:\n    runs-on: ubuntu-24.04-arm\n    timeout-minutes: 5\n    strategy:\n      matrix:\n        leg: [1, 2, 3]\n    env:\n      CONFIGURED_GROUP: caller/unit\n",
				"event.json":                  tc.body,
			}
			for name, body := range files {
				path := filepath.Join(directory, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(directory, "plan", "configured-plan.json")
			var stdout, stderr bytes.Buffer
			code := runPlan([]string{
				"--configurations", filepath.Join(directory, "configurations.json"),
				"--workflow", filepath.Join(directory, ".github/workflows/ci.yaml"),
				"--out", out, "--root", root, "--registry-mode", "head", "--base", base,
				"--event-name", "workflow_dispatch", "--event-path", filepath.Join(directory, "event.json"),
			}, &stdout, &stderr, dependencies{
				query: func(string) ([]target, error) {
					return []target{{Label: "//p:a_test"}, {Label: "//p:b_test"}, {Label: "//p:c_test"}}, nil
				},
				placement: func(outputs map[string]string) (map[string]string, error) { return outputs, nil },
			})
			if code != tc.code {
				t.Fatalf("CLI code=%d, want %d: %s", code, tc.code, stderr.String())
			}
			if tc.refusal != "" {
				if !strings.Contains(stderr.String(), tc.refusal) || stdout.Len() != 0 {
					t.Fatalf("CLI did not refuse before publication: stdout=%s stderr=%s", stdout.String(), stderr.String())
				}
				if _, err := os.Stat(filepath.Dir(out)); !os.IsNotExist(err) {
					t.Fatal("refused CLI published a plan or labels")
				}
			} else {
				ordinary, err := readPlan(out)
				if err != nil {
					t.Fatal(err)
				}
				if ordinary.HostInputsCapture || ordinary.Scope != "" || ordinary.Outputs["host_inputs_capture"] == "true" {
					t.Fatal("capture-off changed ordinary planning")
				}
			}
		})
	}
}
