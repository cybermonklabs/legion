package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

const namespacePrototypeRef = "refs/heads/scratch/infra-8856-netns-prototype-85b8b356"
const namespacePrototypeLabel = "//packages/pi-envoy:bun_test"
const namespaceHostPrefix = "refs/heads/scratch/infra-8856-own-servers-"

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
	_, host := namespaceHostSource(strings.TrimPrefix(os.Getenv("GITHUB_REF"), namespaceHostPrefix))
	if event != "workflow_dispatch" || os.Getenv("GITHUB_EVENT_NAME") != event ||
		(os.Getenv("GITHUB_REF") != namespacePrototypeRef && !(host && strings.HasPrefix(os.Getenv("GITHUB_REF"), namespaceHostPrefix))) {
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
	expected, ref := namespacePrototypeSource(), os.Getenv("GITHUB_REF")
	scope := []string{namespacePrototypeLabel}
	if strings.HasPrefix(ref, namespaceHostPrefix) {
		var ok bool
		expected, ok = namespaceHostSource(strings.TrimPrefix(ref, namespaceHostPrefix))
		if !ok {
			return fmt.Errorf("namespace prototype source is not approved")
		}
		scope = namespaceHostLabels(expected.Name)
	} else if ref == "" || ref == namespacePrototypeRef {
		ref = namespacePrototypeRef
	} else {
		return fmt.Errorf("namespace prototype ref is not approved")
	}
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
	caller, unit, _ := strings.Cut(expected.PatternSets[0].From, "/")
	chosen := -1
	for i, e := range p.Entries {
		if e.Caller != caller || e.Unit != unit {
			continue
		}
		if e.Leg < 1 || e.Leg > len(expected.Executor.Matrix) ||
			e.Entry != expected.Name+"-"+fmt.Sprint(e.Leg) ||
			e.Architecture != expected.Architecture || e.Workflow != expected.Executor.Workflow ||
			e.Job != expected.Executor.Job || e.DeadlineMinutes != expected.Executor.DeadlineMinutes ||
			e.Matrix == nil || !reflect.DeepEqual(e.Matrix, expected.Executor.Matrix[e.Leg-1]) || len(e.Groups) != 1 {
			return fmt.Errorf("namespace prototype native executor changed")
		}
		g := e.Groups[0]
		if g.Configuration != expected.Name || g.Execution != expected.Execution || g.Command != expected.Command ||
			!slices.Equal(g.StartupFlags, expected.StartupFlags) || !slices.Equal(g.Flags, expected.Flags) ||
			g.RunUnder != expected.RunUnder {
			return fmt.Errorf("namespace prototype native invocation changed")
		}
		if !slices.ContainsFunc(g.Labels, func(label string) bool { return slices.Contains(scope, label) }) {
			continue
		}
		if chosen >= 0 || !e.Selected {
			return fmt.Errorf("namespace prototype labels do not share one native entry")
		}
		for _, label := range scope {
			if !slices.Contains(g.Labels, label) {
				return fmt.Errorf("namespace prototype native label is missing")
			}
		}
		if expected.Name != "daemon-go-legs" {
			labels := slices.Clone(expected.PatternSets[0].Patterns)
			slices.Sort(labels)
			if !slices.Equal(g.Labels, labels) {
				return fmt.Errorf("namespace prototype native population changed")
			}
		}
		chosen = i
	}
	if chosen < 0 {
		return fmt.Errorf("namespace prototype native unit is missing")
	}
	original := p.Entries[chosen]
	original.Groups = slices.Clone(original.Groups)
	p.NamespacePrototype = &namespacePrototypeReceipt{PrototypeOnly: true, Ref: ref,
		Original: original, OriginalLabels: slices.Clone(original.Groups[0].Labels), Scope: slices.Clone(scope),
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
	g.Labels = slices.Clone(scope)
	g.Flags = append(slices.Clone(original.Groups[0].Flags), namespacePrototypeControls...)
	if expected.Name == "sessions-script" || expected.Name == "envoy-client" {
		g.Flags = append(g.Flags, "--test_strategy=linux-sandbox", "--spawn_strategy=linux-sandbox")
	}
	p.Outputs[callerOutput(caller)] = "true"
	p.Outputs["namespace_prototype"] = "true"
	p.Scope = "namespace-prototype"
	return p.applyPlacement()
}

func namespaceHostLabels(name string) []string {
	switch name {
	case "docs-site":
		return []string{"//docs/site:build"}
	case "envoy-go-skips":
		return []string{"//packages/envoy/scripts:database_skips_test"}
	case "envoy-go-natslive-plain":
		return []string{"//packages/envoy/scripts:callout_check_stack_test"}
	case "daemon-go-legs":
		return []string{"//scripts:stage1_skeleton_test"}
	case "sessions-script":
		return []string{"//scripts/sessions:bun_test"}
	case "envoy-client":
		return []string{"//packages/envoy-client:bun_test", "//packages/envoy-client:bun_test_long"}
	case "envoy-session-stall":
		return []string{
			"//packages/envoy-client:bun_test_ci_report", "//packages/envoy-client:bun_test_ci_result_refusal_log",
			"//packages/envoy-client:bun_test_ci_results", "//packages/envoy-client:bun_test_comment_mention",
			"//packages/envoy-client:bun_test_design_gate_advice", "//packages/envoy-client:bun_test_dispatch_keyed_resend",
			"//packages/envoy-client:bun_test_moved_approval_advice", "//packages/envoy-client:bun_test_result_role",
			"//packages/envoy-client:bun_test_retired_document_read", "//packages/envoy-client:bun_test_typed_block_insert",
		}
	case "pi-envoy":
		return []string{namespacePrototypeLabel}
	case "pi-legion":
		return []string{"//packages/pi-legion:bun_test", "//packages/pi-legion:bun_test_score"}
	case "dispatch-browser-multiprocess":
		return []string{"//packages/dispatch:e2e_multiprocess"}
	case "dispatch-browser-embedder":
		return []string{"//packages/dispatch:e2e_embedder"}
	case "dispatch-browser-pr-ask-card":
		return []string{"//packages/dispatch:e2e_ask_card"}
	}
	return nil
}

func namespaceHostSource(name string) (configurations.Configuration, bool) {
	labels := namespaceHostLabels(name)
	if labels == nil {
		return configurations.Configuration{}, false
	}
	c := configurations.Configuration{Name: name, Architecture: "arm64", Execution: "bazel", Command: "test", Flags: []string{},
		Executor: configurations.Executor{Workflow: ".github/workflows/ci-job-" + name + ".yaml", Job: name,
			Matrix: []map[string]any{{}}, DeadlineMinutes: 10, Runner: "ubuntu-24.04-arm"},
		PatternSets: []configurations.PatternSet{{From: name + "/" + name, Patterns: labels}}}
	switch name {
	case "pi-envoy":
		return namespacePrototypeSource(), true
	case "pi-legion":
		c.Architecture, c.Executor.Runner, c.Executor.DeadlineMinutes = "x86-64", "ubuntu-24.04", 40
		c.PatternSets[0].Patterns = []string{"//packages/contracts:build", "//packages/pi-legion:bun_test", "//packages/pi-legion:bun_test_score", "//.github/ci/jobs:pi-legion_steps"}
	case "docs-site":
		c.Architecture, c.Executor.Runner, c.Executor.DeadlineMinutes = "x86-64", "ubuntu-24.04", 25
		c.Executor.Workflow, c.Executor.Job, c.PatternSets[0].From = ".github/workflows/docs-site.yaml", "build", "docs/site"
		c.Flags = []string{"--test_env=HOME"}
	case "envoy-client":
		c.PatternSets[0].Patterns = []string{"//packages/contracts:build", "//packages/envoy-client:typecheck", "//packages/envoy/scripts/approve:typecheck", "//packages/envoy-client:bun_test", "//packages/envoy-client:bun_test_long", "//packages/envoy-client:build", "//.github/ci/jobs:envoy-client_steps"}
	case "sessions-script":
		c.PatternSets[0].Patterns = append(slices.Clone(labels), "//.github/ci/jobs:sessions-script_steps")
	case "envoy-go-skips", "envoy-go-natslive-plain":
		c.Executor.Workflow = ".github/workflows/ci-job-envoy-go.yaml"
		c.Flags, c.RunUnder = []string{"--test_timeout=900"}, ".github/scripts/go-cpu-exec.py"
		c.Executor.Job, c.Executor.DeadlineMinutes, c.PatternSets[0].From = "envoy-go-skips", 45, "envoy-go/skips"
		c.PatternSets[0].Patterns = []string{"//packages/envoy/cmd/cipher:cipher_backend_count_test", "//packages/envoy/internal/cipher/api:api_backend_count_test", "//packages/envoy/scripts:database_skips_test", "//packages/envoy/cmd/dispatch-route-adopt:dispatch-route-adopt_test", "//packages/envoy:go_vet_modellive_agentloop", "//packages/envoy:go_vet_moto_cipher", "//packages/envoy:go_vet_cipher_no_kubernetes", "//packages/envoy:go_vet_cipher_no_google", "//packages/envoy:go_vet_cipher_no_github"}
		if name == "envoy-go-natslive-plain" {
			c.Flags, c.Executor.Job, c.Executor.DeadlineMinutes, c.PatternSets[0].From = []string{"--test_timeout=360"}, "envoy-go-natslive", 60, "envoy-go/natslive-plain"
			c.PatternSets[0].Patterns = []string{"//packages/envoy/internal/integration:integration_test", "//packages/envoy/scripts:callout_check_stack_test"}
		}
	case "daemon-go-legs":
		c.Architecture, c.Executor.Runner, c.Executor.DeadlineMinutes = "x86-64", "ubuntu-24.04", 88
		c.Executor.Workflow, c.PatternSets[0].From = ".github/workflows/ci-job-daemon-go.yaml", "daemon-go/legs"
		c.Executor.Matrix = []map[string]any{{"leg": float64(1)}, {"leg": float64(2)}, {"leg": float64(3)}}
		c.Flags = []string{"--test_timeout=900", "--test_env=LEGION_RUN_FUZZ_ITERS", "--test_env=LEGION_E2E_PG_DSN"}
		c.PatternSets[0].Patterns = []string{"//packages/daemon/...", "//packages/envoy/scripts:forced_order_daemon_test", "//packages/envoy/scripts:forced_order_daemon_v2_15_3_test", "//scripts:stage1_skeleton_test", "-//packages/daemon/internal/admit:admit_operation_race_test", "-//packages/daemon/internal/daemon:all", "-//packages/daemon/internal/intake:all", "-//packages/daemon/internal/sessionproxy:all", "-//packages/daemon/internal/shimwire:all", "-//packages/daemon/internal/launcher:launcher_test", "-//packages/daemon/internal/textcheck:all", "-//packages/daemon/internal/supervise:supervise_table_pins_test", "-//packages/daemon/internal/api:api_census_test", "-//packages/daemon/internal/api:api_merge_order_test", "-//packages/daemon:all", "//.github/ci/jobs:daemon-go_steps"}
	case "envoy-session-stall":
		c.Flags = []string{"--test_timeout=900", "--test_env=LEGION_E2E_ENVOY_STACK", "--test_env=LEGION_E2E_DISPATCH_STACK", "--test_env=LEGION_ENVOY_STACK_BIN"}
		c.Executor.DeadlineMinutes = 20
		c.PatternSets[0].Patterns = []string{"//packages/contracts:build", "//packages/pi-envoy:smoke_role_takeover", "//packages/envoy-client:bun_test_nats_stall", "//packages/envoy-client:bun_test_session_stall", "//packages/claude-envoy:bun_test_stall", "//packages/envoy-client:bun_test_ci_results", "//packages/envoy-client:bun_test_nats_credential", "//packages/envoy-client:bun_test_ci_report", "//packages/envoy-client:bun_test_newer_subject_delivery", "//packages/pi-envoy:bun_test_stall", "//packages/envoy-client:bun_test_comment_mention", "//packages/pi-envoy:bun_test_role_topics", "//packages/envoy-client:bun_test_ci_result_refusal_log", "//packages/envoy-client:bun_test_design_gate_advice", "//packages/envoy-client:bun_test_dispatch_keyed_resend", "//packages/envoy-client:bun_test_moved_approval_advice", "//packages/envoy-client:bun_test_followers", "//packages/envoy-client:bun_test_typed_block_insert", "//packages/envoy-client:bun_test_retired_document_read", "//packages/envoy-client:bun_test_result_role", "//packages/envoy/scripts:count_filters_typecheck", "//packages/envoy/scripts:count_filters", "//.github/ci/jobs:envoy-session-stall_steps"}
	case "dispatch-browser-multiprocess", "dispatch-browser-embedder", "dispatch-browser-pr-ask-card":
		c.Architecture, c.Executor.Runner = "x86-64", "ubuntu-24.04"
		c.Executor.Workflow = ".github/workflows/dispatch-browser.yaml"
		unit, caller := strings.TrimPrefix(name, "dispatch-browser-"), "dispatch-browser"
		c.Executor.DeadlineMinutes = 19
		if name == "dispatch-browser-pr-ask-card" {
			unit, caller, c.Profile, c.Executor.DeadlineMinutes = "ask-card", "dispatch-browser-pr", "pull-request", 20
		}
		c.Executor.Job, c.PatternSets[0].From = unit, caller+"/"+unit
		c.Flags = []string{"--test_env=HOME", "--test_env=DISPATCH_E2E_PG_IMAGE", "--test_env=DISPATCH_E2E_PG_CONNECTIONS"}
		if unit == "multiprocess" {
			c.Executor.DeadlineMinutes = 33
			c.Flags = append(c.Flags, "--test_env=DISPATCH_E2E_PG_STALL_DIR", "--test_env=DISPATCH_E2E_RETENTION_BUILD")
		}
		c.Flags = append(c.Flags, "--test_env=GITHUB_WORKSPACE", "--test_env=RUNNER_TEMP", "--test_env=LC_ALL", "--test_env=LANG", "--nozip_undeclared_test_outputs", "--remote_download_outputs=all")
		if unit == "embedder" {
			c.PatternSets[0].Patterns = []string{"//.github/ci/jobs:dispatch-browser_steps", "//packages/dispatch:e2e_embedder"}
		}
	}
	return c, true
}
