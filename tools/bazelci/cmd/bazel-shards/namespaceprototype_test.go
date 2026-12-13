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
	t.Setenv("GITHUB_REF", namespacePrototypeRef)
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

func TestHostNamespacePreservesConfiguredInvocation(t *testing.T) {
	for _, name := range []string{"docs-site", "envoy-go-skips", "envoy-go-natslive-plain", "daemon-go-legs", "sessions-script", "envoy-client", "envoy-session-stall", "pi-envoy", "pi-legion", "dispatch-browser-multiprocess", "dispatch-browser-embedder", "dispatch-browser-pr-ask-card"} {
		t.Run(name, func(t *testing.T) {
			source, ok := namespaceHostSource(name)
			if !ok {
				t.Fatal("missing host source")
			}
			t.Setenv("GITHUB_REF", namespaceHostPrefix+name)
			t.Setenv("GITHUB_SHA", testHead)
			t.Setenv("GITHUB_RUN_ID", "123")
			t.Setenv("GITHUB_RUN_ATTEMPT", "1")
			file := &configurations.File{Configurations: []configurations.Configuration{source}}
			p, err := plan(file, planOptions{head: testHead, base: testBase, event: "workflow_dispatch", mode: "head", prototype: true}, dependencies{query: func(string) ([]target, error) {
				var labels []target
				for _, label := range source.PatternSets[0].Patterns {
					if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "/...") {
						continue
					}
					labels = append(labels, target{Label: label})
				}
				return labels, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			var original entry
			for _, e := range p.Entries {
				if e.Selected {
					original = e
				}
			}
			original.Groups = slices.Clone(original.Groups)
			if err := prepareNamespacePrototype(p, file); err != nil {
				t.Fatal(err)
			}
			r := p.NamespacePrototype
			if r.Ref != namespaceHostPrefix+name || !reflect.DeepEqual(r.Original, original) {
				t.Fatal("lost configured source executor")
			}
			e, ok := p.entry(original.Entry)
			if !ok || e.Workflow != source.Executor.Workflow || e.Job != source.Executor.Job || e.DeadlineMinutes != source.Executor.DeadlineMinutes || !reflect.DeepEqual(e.Matrix, original.Matrix) {
				t.Fatal("changed source executor")
			}
			want := append(slices.Clone(source.Flags), namespacePrototypeControls...)
			if name == "sessions-script" || name == "envoy-client" {
				want = append(want, "--test_strategy=linux-sandbox", "--spawn_strategy=linux-sandbox")
			}
			if !slices.Equal(e.Groups[0].Flags, want) || e.Groups[0].RunUnder != source.RunUnder {
				t.Fatalf("changed invocation: %+v", e.Groups[0])
			}
			if p.Outputs[callerOutput(original.Caller)] != "true" || len(p.Requested) != 1 {
				t.Fatal("selected another caller")
			}
		})
	}
}

func TestHostNamespaceStallRetainsNative23AndSelectsOnlyTenListTargets(t *testing.T) {
	source, ok := namespaceHostSource("envoy-session-stall")
	if !ok {
		t.Fatal("missing stall source")
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".github", "ci", "configurations.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog configurations.File
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	var native configurations.Configuration
	for _, c := range catalog.Configurations {
		if c.Name == source.Name {
			native = c
		}
	}
	if !reflect.DeepEqual(source, native) || len(native.PatternSets[0].Patterns) != 23 {
		t.Fatal("prototype no longer preserves the current full native stall configuration")
	}
	t.Setenv("GITHUB_REF", namespaceHostPrefix+source.Name)
	t.Setenv("GITHUB_SHA", testHead)
	t.Setenv("GITHUB_RUN_ID", "123")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	file := &configurations.File{Configurations: []configurations.Configuration{native}}
	p, err := plan(file, planOptions{head: testHead, base: testBase, event: "workflow_dispatch", mode: "head"}, dependencies{query: func(string) ([]target, error) {
		var labels []target
		for _, label := range native.PatternSets[0].Patterns {
			labels = append(labels, target{Label: label})
		}
		return labels, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareNamespacePrototype(p, file); err != nil {
		t.Fatal(err)
	}
	if len(p.NamespacePrototype.OriginalLabels) != 23 || len(p.Entries[0].Groups[0].Labels) != 10 {
		t.Fatal("lost native population or changed the ten-label ownership scope")
	}
	for _, label := range []string{"//packages/envoy/scripts:count_filters", "//packages/envoy/scripts:count_filters_typecheck"} {
		if !slices.Contains(p.NamespacePrototype.OriginalLabels, label) || slices.Contains(p.Entries[0].Groups[0].Labels, label) {
			t.Fatalf("outside-LIST label was lost or migrated: %s", label)
		}
	}
}

func TestHostNamespaceRefusesUnknownSourceAndExecutorDrift(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv("LEGION_NAMESPACE_PROTOTYPE_MODE", "true")
	for _, ref := range []string{namespaceHostPrefix + "dispatch-browser-alone", namespaceHostPrefix + "sessions-script-extra", namespaceHostPrefix + "Sessions-script"} {
		t.Setenv("GITHUB_REF", ref)
		if requested, err := namespacePrototypeRequested("workflow_dispatch", namespaceEvent(t, map[string]any{"namespace-prototype": true})); requested || err == nil {
			t.Fatal("admitted an unapproved source")
		}
	}
}
