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

func hostInputsFixture(t *testing.T) (*shardPlan, *configurations.File) {
	t.Helper()
	file := &configurations.File{}
	for _, source := range hostInputsSources {
		matrix := []map[string]any{}
		for leg := 1; leg <= source.legs; leg++ {
			coordinate := map[string]any{}
			if source.legs > 1 {
				coordinate["leg"] = leg
			}
			matrix = append(matrix, coordinate)
		}
		file.Configurations = append(file.Configurations, configurations.Configuration{
			Name: source.name, Architecture: source.architecture, Execution: "bazel", Command: "test",
			Flags: slices.Clone(source.flags), StartupFlags: []string{"--host_jvm_args=-Dnative=a b"},
			RunUnder: "//native:wrapper",
			Executor: configurations.Executor{Workflow: source.workflow, Job: source.job, Matrix: matrix,
				DeadlineMinutes: source.deadline, Runner: source.runner},
			PatternSets: []configurations.PatternSet{{From: source.caller + "/" + source.unit,
				Patterns: []string{"//" + source.name + "/..."}}},
		})
	}
	file.Configurations = append(file.Configurations, configurations.Configuration{
		Name: "other", Architecture: "arm64", Execution: "bazel", Command: "test", Flags: []string{},
		Executor: configurations.Executor{Workflow: ".github/workflows/other.yaml", Job: "other",
			Matrix: []map[string]any{{}}, DeadlineMinutes: 8, Runner: "ubuntu-24.04-arm"},
		PatternSets: []configurations.PatternSet{{From: "other/other", Patterns: []string{"//other/..."}}},
	})
	p, err := plan(file, planOptions{head: testHead, base: testBase, event: "workflow_dispatch", mode: "head", hostInputsCapture: true},
		dependencies{query: func(expression string) ([]target, error) {
			labels := []target{{Label: "//native:a_test"}, {Label: "//native:b_test"},
				{Label: "//native:c_test"}, {Label: "//native:d_test"},
				{Label: "//native:e_test"}, {Label: "//native:f_test"}}
			for _, source := range hostInputsSources {
				if strings.Contains(expression, "//"+source.name+"/") {
					labels = append(labels, target{Label: source.captureLabel})
				}
			}
			return labels, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	p.RunID, p.Attempt = "4242", "1"
	return p, file
}

func hostInputsEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv("GITHUB_REF", hostInputsRef)
	t.Setenv("LEGION_HOST_INPUTS_CAPTURE_MODE", "true")
	t.Setenv("GITHUB_SHA", testHead)
	t.Setenv("GITHUB_RUN_ID", "4242")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
}

func TestHostInputsPrewritePreservesEntireNativeUnits(t *testing.T) {
	p, file := hostInputsFixture(t)
	hostInputsEnvironment(t)
	directory := t.TempDir()
	provenance := *p
	provenance.Entries = slices.Clone(p.Entries)
	provenance.Outputs = map[string]string{}
	for key, value := range p.Outputs {
		provenance.Outputs[key] = value
	}
	for i := range provenance.Entries {
		provenance.Entries[i].Groups = slices.Clone(p.Entries[i].Groups)
		for j := range provenance.Entries[i].Groups {
			provenance.Entries[i].Groups[j].Labels = slices.Clone(p.Entries[i].Groups[j].Labels)
		}
	}
	path := filepath.Join(directory, "configured-plan", "configured-plan.json")
	if err := prepareHostInputs(p, file); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("admitted plan published before the normal writer")
	}
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	admitted, err := readPlan(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]int{"docs": {"site": {1}},
		"sessions-script": {"sessions-script": {1}}, "daemon-go": {"legs": {1, 2, 3}}}
	if !reflect.DeepEqual(admitted.Requested, want) || admitted.Scope != "host-inputs-capture" ||
		admitted.Outputs["other"] != "false" || admitted.Outputs["docs"] != "true" ||
		admitted.Outputs["sessions_script"] != "true" || admitted.Outputs["daemon_go_tests"] != "true" ||
		admitted.Outputs["host_inputs_capture"] != "true" || !admitted.HostInputsCapture ||
		admitted.Head != provenance.Head || admitted.CIBaseSHA != provenance.CIBaseSHA ||
		admitted.Event != provenance.Event || admitted.RunID != provenance.RunID || admitted.Attempt != provenance.Attempt ||
		admitted.Outputs["raw_bazel_units"] != provenance.Outputs["raw_bazel_units"] {
		t.Fatalf("wrong admission or changed native provenance: %+v", admitted)
	}
	for i, actual := range admitted.Entries {
		before := provenance.Entries[i]
		g, native := actual.Groups[0], before.Groups[0]
		if actual.Selected {
			if !slices.Equal(g.Labels, native.Labels) ||
				!slices.Equal(g.Flags, native.Flags) ||
				!slices.Equal(g.StartupFlags, native.StartupFlags) || g.RunUnder != native.RunUnder ||
				g.Configuration != native.Configuration || g.Command != native.Command || g.Execution != native.Execution {
				t.Fatalf("source unit population/invocation changed: %s", actual.Entry)
			}
		} else if len(g.Labels) != 0 {
			t.Fatalf("unselected unit retained executable labels: %s", actual.Entry)
		}
		before.Selected, before.Groups = actual.Selected, actual.Groups
		// Compare persisted semantics: catalog matrix integers become float64 after readPlan.
		// Keep every physical field, rather than replacing the matrix with the admitted one.
		beforePhysical, err := json.Marshal(before)
		if err != nil {
			t.Fatal(err)
		}
		actualPhysical, err := json.Marshal(actual)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(beforePhysical, actualPhysical) {
			t.Fatalf("physical platform/matrix/deadline changed: %s\nbefore=%s\nafter=%s",
				actual.Entry, beforePhysical, actualPhysical)
		}
	}
}

func TestHostInputsRefusesChangedNativeSources(t *testing.T) {
	for _, fault := range []string{"missing-catalog", "duplicate-catalog", "held", "flags", "runner",
		"deadline", "matrix", "capture-label", "empty-labels", "filter-in-catalog", "profile"} {
		t.Run(fault, func(t *testing.T) {
			p, file := hostInputsFixture(t)
			switch fault {
			case "missing-catalog":
				file.Configurations = file.Configurations[1:]
			case "duplicate-catalog":
				file.Configurations = append(file.Configurations, file.Configurations[0])
			case "held":
				p.Entries[0].Selected = false
			case "flags":
				p.Entries[0].Groups[0].Flags = []string{"--test_filter=one"}
			case "runner":
				file.Configurations[0].Executor.Runner = "ubuntu-24.04-arm"
			case "deadline":
				file.Configurations[0].Executor.DeadlineMinutes++
			case "matrix":
				file.Configurations[2].Executor.Matrix[1] = map[string]any{"leg": 3}
			case "capture-label":
				p.Entries[0].Groups[0].Labels = []string{"//native:a_test"}
			case "empty-labels":
				p.Entries[0].Groups[0].Labels = nil
			case "filter-in-catalog":
				file.Configurations[0].Flags = append(file.Configurations[0].Flags, "--test_filter=one")
				p.Entries[0].Groups[0].Flags = slices.Clone(file.Configurations[0].Flags)
			case "profile":
				file.Configurations[0].Profile = "pull-request"
			}
			if err := p.admitHostInputs(file); err == nil {
				t.Fatal("changed native source admitted")
			}
		})
	}
}

func TestHostInputsExactRefAndRunBoundaries(t *testing.T) {
	for _, tc := range []struct {
		event, ref, mode string
		want, refused    bool
	}{
		{"workflow_dispatch", hostInputsRef, "true", true, false},
		{"workflow_dispatch", hostInputsRef, "", false, false},
		{"workflow_dispatch", hostInputsRef, "false", false, false},
		{"workflow_dispatch", hostInputsRef + "-other", "", false, false},
		{"workflow_dispatch", hostInputsRef + "-other", "false", false, false},
		{"push", hostInputsRef, "true", false, true},
		{"pull_request", hostInputsRef, "true", false, true},
		{"schedule", hostInputsRef, "true", false, true},
		{"workflow_dispatch", hostInputsRef + "-other", "true", false, true},
		{"workflow_dispatch", strings.ToUpper(hostInputsRef), "true", false, true},
		{"workflow_dispatch", "refs/heads/main", "true", false, true},
		{"workflow_dispatch", "refs/heads/scratch/infra-8856-control-observation-9a365d08", "true", false, true},
		{"workflow_dispatch", hostInputsRef, "1", false, true},
	} {
		got, err := hostInputsRequested(tc.event, tc.ref, tc.mode)
		if got != tc.want || (err != nil) != tc.refused {
			t.Fatalf("host-input scope (%s, %s, %s)=%v, %v; want %v, refused=%v",
				tc.event, tc.ref, tc.mode, got, err, tc.want, tc.refused)
		}
	}
	for _, fault := range []string{"sha", "run", "attempt", "producer-attempt", "event", "mode", "incomplete", "placement"} {
		p, file := hostInputsFixture(t)
		hostInputsEnvironment(t)
		switch fault {
		case "sha":
			t.Setenv("GITHUB_SHA", testBase)
		case "run":
			t.Setenv("GITHUB_RUN_ID", "other")
		case "attempt":
			t.Setenv("GITHUB_RUN_ATTEMPT", "2")
		case "event":
			p.Event = "push"
		case "producer-attempt":
			p.Attempt = "0"
			t.Setenv("GITHUB_RUN_ATTEMPT", "0")
		case "mode":
			p.HostInputsCapture = false
		case "incomplete":
			p.SelectionComplete = false
		case "placement":
			p.PlacementError = "unavailable"
		}
		if err := prepareHostInputs(p, file); err == nil {
			t.Fatalf("unbound provenance admitted: %s", fault)
		}
	}
}

func TestHostInputsCLIPrewriteRefusalDoesNotPublishPlanOrLabels(t *testing.T) {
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
		{"capture-source", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true}}`, "host-input native source changed", 1},
		{"wrong-ref", hostInputsRef + "-other", "true", `{"inputs":{"host-inputs-capture":true}}`, "exact authorized scratch ref", 1},
		{"case-alias", strings.ToUpper(hostInputsRef), "true", `{"inputs":{"host-inputs-capture":true}}`, "exact authorized scratch ref", 1},
		{"exact-absent", hostInputsRef, "", `{"inputs":{}}`, "", 0},
		{"exact-false", hostInputsRef, "false", `{"inputs":{"host-inputs-capture":false}}`, "", 0},
		{"ordinary-ref", hostInputsRef + "-other", "false", `{"inputs":{"host-inputs-capture":false}}`, "", 0},
		{"every-job", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"every-job":true}}`, "refuses every-job", 2},
		{"two-builds", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"two-builds-previous":"head"}}`, "refuses two-builds-previous", 2},
		{"deep", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"formal-models-deep":true}}`, "refuses formal-models-deep", 2},
		{"migration", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"migration-base":"head"}}`, "refuses migration-base", 2},
		{"models", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"formal-models-models":"model"}}`, "refuses formal-models-models", 2},
		{"round-trips", hostInputsRef, "true", `{"inputs":{"host-inputs-capture":true,"round-trips":"plain"}}`, "refuses round-trips", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostInputsEnvironment(t)
			t.Setenv("GITHUB_SHA", head)
			t.Setenv("GITHUB_REF", tc.ref)
			t.Setenv("LEGION_HOST_INPUTS_CAPTURE_MODE", tc.mode)
			directory := t.TempDir()
			files := map[string]string{
				"configurations.json":         string(raw),
				".github/workflows/ci.yaml":   "jobs:\n  caller:\n    uses: ./.github/workflows/work.yaml\n",
				".github/workflows/work.yaml": "jobs:\n  producer:\n    runs-on: ubuntu-24.04-arm\n    timeout-minutes: 5\n    strategy:\n      matrix:\n        leg: [1, 2, 3]\n    env:\n      CONFIGURED_GROUP: caller/unit\n",
				"event.json":                  tc.body,
				"bazel":                       "#!/bin/sh\nexit 0\n",
			}
			for name, body := range files {
				path := filepath.Join(directory, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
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
				"--bazel", filepath.Join(directory, "bazel"),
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
					t.Fatalf("scratch CLI did not refuse before publication: stdout=%s stderr=%s", stdout.String(), stderr.String())
				}
				if _, err := os.Stat(filepath.Dir(out)); !os.IsNotExist(err) {
					t.Fatal("refused scratch CLI published a plan or label directory")
				}
			} else {
				ordinary, err := readPlan(out)
				if err != nil {
					t.Fatal(err)
				}
				if ordinary.HostInputsCapture || ordinary.Scope != "" || ordinary.Outputs["host_inputs_capture"] == "true" {
					t.Fatal("absent/false mode changed ordinary planning")
				}
			}
		})
	}
}
