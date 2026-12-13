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

func namespaceEvent(t *testing.T, inputs map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "event.json")
	raw, err := json.Marshal(map[string]any{"inputs": inputs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNamespacePrototypeMode(t *testing.T) {
	for _, tc := range []struct {
		name, event, ref, mode string
		input                  any
		want, refuse           bool
	}{
		{"authorized", "workflow_dispatch", namespacePrototypeRef, "true", true, true, false},
		{"string-input", "workflow_dispatch", namespacePrototypeRef, "true", "true", true, false},
		{"absent", "workflow_dispatch", namespacePrototypeRef, "", nil, false, false},
		{"false", "workflow_dispatch", namespacePrototypeRef, "false", false, false, false},
		{"ordinary-ref", "workflow_dispatch", "refs/heads/main", "false", false, false, false},
		{"wrong-ref", "workflow_dispatch", "refs/heads/main", "true", true, false, true},
		{"case-alias", "workflow_dispatch", strings.ToUpper(namespacePrototypeRef), "true", true, false, true},
		{"wrong-event", "pull_request", namespacePrototypeRef, "true", true, false, true},
		{"input-only", "workflow_dispatch", namespacePrototypeRef, "false", true, false, true},
		{"carrier-only", "workflow_dispatch", namespacePrototypeRef, "true", false, false, true},
		{"malformed", "workflow_dispatch", namespacePrototypeRef, "TRUE", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_EVENT_NAME", tc.event)
			t.Setenv("GITHUB_REF", tc.ref)
			t.Setenv("LEGION_NAMESPACE_PROTOTYPE_MODE", tc.mode)
			path := namespaceEvent(t, map[string]any{"namespace-prototype": tc.input})
			got, err := namespacePrototypeRequested(tc.event, path)
			if got != tc.want || (err != nil) != tc.refuse {
				t.Fatalf("requested=%v error=%v", got, err)
			}
			if tc.refuse {
				out := filepath.Join(t.TempDir(), "new", "configured-plan.json")
				var stdout, stderr bytes.Buffer
				status := runPlan([]string{"--configurations", "absent", "--workflow", "absent", "--base", testBase,
					"--registry-mode", "head", "--event-name", tc.event, "--event-path", path, "--out", out}, &stdout, &stderr, dependencies{})
				if status != 2 || stdout.Len() != 0 {
					t.Fatalf("refusal status=%d outputs=%q stderr=%s", status, stdout.String(), stderr.String())
				}
				if _, err := os.Stat(filepath.Dir(out)); !os.IsNotExist(err) {
					t.Fatalf("refusal wrote a plan or labels: %v", err)
				}
			}
		})
	}
}

func TestNamespacePrototypeConflictsWriteNothing(t *testing.T) {
	for _, name := range []string{"every-job", "formal-models-deep", "host-inputs-capture", "two-builds-previous", "migration-base", "formal-models-models", "round-trips", "as-pull-request-labels"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
			t.Setenv("GITHUB_REF", namespacePrototypeRef)
			t.Setenv("LEGION_NAMESPACE_PROTOTYPE_MODE", "true")
			value := any("conflict")
			if name == "every-job" || name == "formal-models-deep" || name == "host-inputs-capture" {
				value = true
			}
			inputs := map[string]any{"namespace-prototype": true, name: value}
			path := namespaceEvent(t, inputs)
			if requested, err := namespacePrototypeRequested("workflow_dispatch", path); requested || err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("conflict %s was not refused by admission: requested=%v error=%v", name, requested, err)
			}
			out := filepath.Join(t.TempDir(), "new", "configured-plan.json")
			var stdout, stderr bytes.Buffer
			status := runPlan([]string{"--configurations", "absent", "--workflow", "absent", "--base", testBase,
				"--registry-mode", "head", "--event-name", "workflow_dispatch", "--event-path", path, "--out", out}, &stdout, &stderr, dependencies{})
			if status != 2 {
				t.Fatalf("conflicting producer status=%d, want refusal status 2; stderr=%s", status, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("refusal published outputs: %s", stdout.String())
			}
			if _, err := os.Stat(filepath.Dir(out)); !os.IsNotExist(err) {
				t.Fatalf("refusal wrote a plan or labels: %v", err)
			}
		})
	}
}

func namespacePlan(t *testing.T) (*shardPlan, *configurations.File) {
	t.Helper()
	t.Setenv("GITHUB_SHA", testHead)
	t.Setenv("GITHUB_RUN_ID", "123")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	file := &configurations.File{Configurations: []configurations.Configuration{namespacePrototypeSource()}}
	p, err := plan(file, planOptions{head: testHead, base: testBase, event: "workflow_dispatch", mode: "head"}, dependencies{query: func(string) ([]target, error) {
		var result []target
		for _, label := range namespacePrototypeSource().PatternSets[0].Patterns {
			result = append(result, target{Label: label})
		}
		return result, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return p, file
}

func TestNamespacePrototypePreservesNativeUnit(t *testing.T) {
	p, file := namespacePlan(t)
	original := p.Entries[0]
	original.Groups = slices.Clone(original.Groups)
	if err := prepareNamespacePrototype(p, file); err != nil {
		t.Fatal(err)
	}
	r := p.NamespacePrototype
	if r == nil || !r.PrototypeOnly || r.OwnershipProven || r.Ref != namespacePrototypeRef || !reflect.DeepEqual(r.Original, original) ||
		!slices.Equal(r.OriginalLabels, original.Groups[0].Labels) || !slices.Equal(r.Scope, []string{namespacePrototypeLabel}) {
		t.Fatalf("lost original configured selection: %+v", r)
	}
	if !slices.Equal(p.Entries[0].Groups[0].Flags, namespacePrototypeControls) || !slices.Equal(p.Entries[0].Groups[0].Labels, r.Scope) ||
		p.Outputs["pi_envoy"] != "true" || p.Outputs["namespace_prototype"] != "true" || p.Scope != "namespace-prototype" {
		t.Fatal("prototype changed more than its explicit scope and four controls")
	}
	path := filepath.Join(t.TempDir(), "configured-plan.json")
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	read, err := readPlan(path)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(r)
	after, _ := json.Marshal(read.NamespacePrototype)
	if !bytes.Equal(before, after) {
		t.Fatalf("prototype authority did not survive immutable transport: %v", err)
	}
}

func TestNamespacePrototypeMasksOnlyExistingUnitOutputs(t *testing.T) {
	p, file := namespacePlan(t)
	for _, tc := range []struct {
		caller, unit, output string
	}{
		{"lint", "go-notices", "go_notices"},
		{"dispatch-two-builds", "dispatch-two-builds-go", "dispatch_two_builds_go"},
		{"other", "other-unit", ""},
	} {
		p.Entries = append(p.Entries, entry{Caller: tc.caller, Unit: tc.unit, Selected: true})
		p.Outputs[callerOutput(tc.caller)] = "true"
		if tc.output != "" {
			p.Outputs[tc.output] = "true"
		}
	}
	p.Outputs["other_unit"] = "unrelated"
	if err := prepareNamespacePrototype(p, file); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{"lint", "go_notices", "dispatch_two_builds", "dispatch_two_builds_go", "other"} {
		if p.Outputs[output] != "false" {
			t.Fatalf("prototype left %s=%q selected", output, p.Outputs[output])
		}
	}
	if p.Outputs["other_unit"] != "unrelated" {
		t.Fatal("prototype broadened its per-unit output mask")
	}
}

func TestNamespacePrototypeRefusesNativeDrift(t *testing.T) {
	for _, fault := range []string{"runner", "architecture", "deadline", "matrix", "flags", "startup", "run-under", "patterns", "case", "source", "duplicate", "population", "entry", "placement", "head", "scope", "attempt"} {
		t.Run(fault, func(t *testing.T) {
			p, file := namespacePlan(t)
			c := &file.Configurations[0]
			switch fault {
			case "runner":
				c.Executor.Runner = "ubuntu-latest"
			case "architecture":
				c.Architecture = "arm64"
			case "deadline":
				c.Executor.DeadlineMinutes++
			case "matrix":
				c.Executor.Matrix = []map[string]any{{"leg": 1}}
			case "flags":
				c.Flags = []string{"--test_filter=small"}
			case "startup":
				c.StartupFlags = []string{"--batch"}
			case "run-under":
				c.RunUnder = "probe"
			case "patterns":
				c.PatternSets[0].Patterns = []string{namespacePrototypeLabel}
			case "case":
				c.Command = "build"
			case "source":
				c.PatternSets[0].From = "other/unit"
			case "duplicate":
				file.Configurations = append(file.Configurations, *c)
			case "population":
				p.Entries[0].Groups[0].Labels = []string{namespacePrototypeLabel}
			case "entry":
				p.Entries[0].DeadlineMinutes++
			case "placement":
				p.PlacementError = "incomplete"
			case "head":
				p.Head = testBase
			case "scope":
				p.Scope = "other"
			case "attempt":
				p.Attempt = "0"
			}
			if err := prepareNamespacePrototype(p, file); err == nil {
				t.Fatal("changed native contract passed")
			}
			if p.NamespacePrototype != nil {
				t.Fatal("refused admission mutated the plan")
			}
		})
	}
}
