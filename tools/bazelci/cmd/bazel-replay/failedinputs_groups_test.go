package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFailedInputsRequiresTheGroupExecutionResult(t *testing.T) {
	for _, tc := range []struct {
		name, result, reason string
	}{
		{"missing", "", "result"},
		{"collection failed", `{"exit_code":3,"bundle_ok":false}`, "collection"},
		{"exit differs", `{"exit_code":0,"bundle_ok":true}`, "exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
			o := jobOptions(t, root, "", testGroup{configuration: "failed", events: capturedFile("failure", "bep.json")})
			if tc.result != "" {
				writeFile(t, filepath.Join(o.keep, "failed-0000", "result.json"), tc.result)
			} else if err := os.Remove(filepath.Join(o.keep, "failed-0000", "result.json")); err != nil {
				t.Fatal(err)
			}
			groups, err := planGroups(o.plan, o.job, o.entry)
			if err != nil {
				t.Fatal(err)
			}
			got := jobFailedTargets(root, o.keep, groups, nil, func([]string, []string) (*Graph, error) { return capturedGraph(t), nil })
			if got.Complete || !strings.Contains(got.Reason, tc.reason) || len(got.Targets) != 1 {
				t.Errorf("got %+v, want an incomplete file naming %s and retaining the failure", got, tc.reason)
			}
		})
	}
}

func TestFailedInputsReadsWorkspaceStatusCommandInputs(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel", "fail_test.sh", "status.sh", "helper.sh")
	graph, err := ReadGraph(strings.NewReader(strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:fail_test.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//:status.sh.inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:2:1","ruleInput":["//:status.sh","//:helper.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:status.sh"}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:helper.sh"}}`,
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ startup, flags []string }{
		{[]string{"--workspace_status_command=status.sh"}, nil},
		{nil, []string{"--workspace_status_command", "status.sh"}},
		{[]string{"--workspace_status_command=unused.sh"}, []string{"--workspace_status_command=status.sh"}},
	} {
		o := jobOptions(t, root, "", testGroup{configuration: "failed", events: capturedFile("failure", "bep.json")})
		groups, err := planGroups(o.plan, o.job, o.entry)
		if err != nil {
			t.Fatal(err)
		}
		groups[0].StartupFlags, groups[0].Flags = tc.startup, tc.flags
		got := jobFailedTargets(root, o.keep, groups, nil, func(_ []string, labels []string) (*Graph, error) {
			if !slices.Equal(labels, []string{"//:fail_test", "//:status.sh.inputs"}) {
				t.Errorf("query %q, want the failed target and the status command's declared inputs", labels)
			}
			return graph, nil
		})
		if !got.Complete || len(got.Targets) != 1 || !slices.Equal(got.Targets[0].Inputs, []string{"BUILD.bazel", "fail_test.sh", "helper.sh", "status.sh"}) {
			t.Errorf("got %+v, want the command and the script it runs among the failed target's inputs", got)
		}
	}
}

func TestFailedInputsKeepsAPassedGroupsCollectionFailureUnexplained(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel", "fail_test.sh")
	o := jobOptions(t, root, "",
		testGroup{configuration: "failed", events: capturedFile("failure", "bep.json")},
		testGroup{configuration: "passed", events: capturedFile("cold", "bep.json")})
	writeFile(t, filepath.Join(o.keep, "passed-0000", "result.json"), `{"exit_code":0,"bundle_ok":false}`)
	groups, err := planGroups(o.plan, o.job, o.entry)
	if err != nil {
		t.Fatal(err)
	}
	got := jobFailedTargets(root, o.keep, groups, nil, func([]string, []string) (*Graph, error) { return capturedGraph(t), nil })
	if got.Complete || !strings.Contains(got.Reason, "group passed: invocation collection failed") || len(got.Targets) != 1 {
		t.Errorf("got %+v, want the passed group's collection failure to keep the whole file incomplete", got)
	}
}

func TestFailedInputsRefusesUnmodelledStatusCommands(t *testing.T) {
	for _, command := range []string{"status.sh", "bash status.sh"} {
		root := workspaceOf(t, "BUILD.bazel", "fail_test.sh", "status.sh")
		o := jobOptions(t, root, "", testGroup{configuration: "failed", events: capturedFile("failure", "bep.json")})
		groups, err := planGroups(o.plan, o.job, o.entry)
		if err != nil {
			t.Fatal(err)
		}
		groups[0].Flags = []string{"--workspace_status_command=" + command}
		got := jobFailedTargets(root, o.keep, groups, nil, func([]string, []string) (*Graph, error) { return capturedGraph(t), nil })
		if got.Complete || !strings.Contains(got.Reason, "status") || len(got.Targets) != 1 {
			t.Errorf("%s: got %+v, want an incomplete file for a command with no declared input closure", command, got)
		}
	}
}

func canonicalWorkspaceStatusEvents(t *testing.T, command *string) string {
	t.Helper()
	data, err := os.ReadFile(capturedFile("failure", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	changed := false
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if payload, ok := event["structuredCommandLine"].(map[string]any); ok && payload["commandLineLabel"] == "canonical" {
			for _, section := range payload["sections"].([]any) {
				s := section.(map[string]any)
				if s["sectionLabel"] != "command options" {
					continue
				}
				list := s["optionList"].(map[string]any)
				changed = true
				var options []any
				for _, value := range list["option"].([]any) {
					option := value.(map[string]any)
					if option["optionName"] == "workspace_status_command" {
						continue
					}
					options = append(options, option)
				}
				if command != nil {
					options = append(options, map[string]any{"optionName": "workspace_status_command", "optionValue": *command, "combinedForm": "--workspace_status_command=" + *command})
				}
				list["option"] = options
			}
		}
		lines = append(lines, mustJSON(t, event))
	}
	if !changed {
		t.Fatal("the recorded canonical options hold no command-options section")
	}
	out := filepath.Join(t.TempDir(), "bep.json")
	writeFile(t, out, strings.Join(lines, "\n")+"\n")
	return out
}

func TestFailedInputsReadsCanonicalWorkspaceStatusCommand(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel", "fail_test.sh", "status.sh", "helper.sh")
	command := "status.sh"
	o := jobOptions(t, root, "", testGroup{configuration: "failed", events: canonicalWorkspaceStatusEvents(t, &command)})
	groups, err := planGroups(o.plan, o.job, o.entry)
	if err != nil {
		t.Fatal(err)
	}
	groups[0].Flags = []string{"--config=recorded-status"}
	graph, err := ReadGraph(strings.NewReader(strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:fail_test.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//:status.sh.inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:2:1","ruleInput":["//:status.sh","//:helper.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:status.sh"}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:helper.sh"}}`,
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	got := jobFailedTargets(root, o.keep, groups, nil, func(_ []string, labels []string) (*Graph, error) {
		if !slices.Equal(labels, []string{"//:fail_test", "//:status.sh.inputs"}) {
			t.Errorf("query %q omits the canonical status command", labels)
		}
		return graph, nil
	})
	if !got.Complete || len(got.Targets) != 1 || !slices.Equal(got.Targets[0].Inputs, []string{"BUILD.bazel", "fail_test.sh", "helper.sh", "status.sh"}) {
		t.Errorf("got %+v, want the status command and its helper from canonical options", got)
	}
}

func TestFailedInputsScopesRepositoryLocksToReachedRepositories(t *testing.T) {
	for _, dependency := range []string{"", "@postgresql//:psql", "@@+_repo_rules6+postgresql//:psql"} {
		t.Run(dependency, func(t *testing.T) {
			inputs := []string{"//:fail_test.sh"}
			if dependency != "" {
				inputs = append(inputs, dependency)
			}
			dump := []string{
				`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":` + mustJSON(t, inputs) + `}}`,
				`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
				`{"type":"RULE","rule":{"name":"//:repository_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:2:1","ruleInput":["//:postgresql_inputs"],"attribute":[{"name":"tags","stringListValue":["repository-inputs"]}]}}`,
				`{"type":"RULE","rule":{"name":"//:postgresql_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:3:1","ruleInput":["//bazel/deb:packages.lock.json"],"attribute":[{"name":"tags","stringListValue":["repository-inputs=postgresql","repository-inputs=+_repo_rules6+postgresql"]}]}}`,
				`{"type":"SOURCE_FILE","sourceFile":{"name":"//bazel/deb:packages.lock.json"}}`,
			}
			if dependency != "" {
				dump = append(dump, `{"type":"RULE","rule":{"name":`+mustJSON(t, dependency)+`,"ruleClass":"filegroup"}}`)
			}
			graph, err := ReadGraph(strings.NewReader(strings.Join(dump, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			targets, reason := failedTargets(capturedStream(t, "failure"), []string{"//:repository_inputs"}, func([]string) (*Graph, error) { return graph, nil })
			if reason != "" || len(targets) != 1 {
				t.Fatalf("targets %+v (%s)", targets, reason)
			}
			hasLock := slices.Contains(targets[0].Inputs, "bazel/deb/packages.lock.json")
			if hasLock != (dependency != "") {
				t.Errorf("%s reads %q; the lock must be present only for a dependency on postgresql", dependency, targets[0].Inputs)
			}
		})
	}
}

func TestFailedInputsIncludesLoadOnlyRepositoryInputs(t *testing.T) {
	work := t.TempDir()
	deps := filepath.Join(work, "deps.json")
	writeFile(t, deps, strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//bazel/bun:tool_row_test","ruleClass":"test","location":"/ws/bazel/bun/BUILD.bazel:1:1"}}`,
		`{"type":"RULE","rule":{"name":"//plain:test","ruleClass":"test","location":"/ws/plain/BUILD.bazel:1:1"}}`,
		`{"type":"RULE","rule":{"name":"//:repository_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:fixture_inputs"],"attribute":[{"name":"tags","stringListValue":["repository-inputs"]}]}}`,
		`{"type":"RULE","rule":{"name":"//:fixture_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:2:1","ruleInput":["//tools/bazelci/pins:testdata/rows.yaml","//tools/bazelci/pins:testdata/rows.golden.json"],"attribute":[{"name":"tags","stringListValue":["repository-inputs=tool_row_fixture"]}]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//tools/bazelci/pins:testdata/rows.yaml"}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//tools/bazelci/pins:testdata/rows.golden.json"}}`,
	}, "\n"))
	loads := filepath.Join(work, "loads.json")
	writeFile(t, loads, `{"type":"SOURCE_FILE","sourceFile":{"name":"@tool_row_fixture//:rows.bzl"}}`+"\n")
	t.Setenv("QUERY_DEPS", deps)
	t.Setenv("QUERY_LOADS", loads)
	bazel := filepath.Join(work, "bazel")
	writeFile(t, bazel, "#!/bin/sh\ncase \"$*\" in\n*buildfiles*//bazel/bun:tool_row_test*) cat \"$QUERY_LOADS\";;\n*buildfiles*) printf '%s\\n' '{\"type\":\"SOURCE_FILE\",\"sourceFile\":{\"name\":\"//plain:BUILD.bazel\"}}';;\n*) cat \"$QUERY_DEPS\";;\nesac\n")
	if err := os.Chmod(bazel, 0o755); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	graph, err := queryGraph(t.Context(), bazel, nil, nil, work, []string{"//bazel/bun:tool_row_test", "//plain:test", "//:repository_inputs"}, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	repositories, carrier, err := graph.repositoryInputs("//:repository_inputs")
	if err != nil || !carrier {
		t.Fatalf("repository model: %v; carrier %t", err, carrier)
	}
	for _, target := range []string{"//bazel/bun:tool_row_test", "//plain:test"} {
		files, err := graph.files(target, repositories)
		if err != nil {
			t.Fatal(err)
		}
		for _, input := range []string{"tools/bazelci/pins/testdata/rows.yaml", "tools/bazelci/pins/testdata/rows.golden.json"} {
			if got, want := slices.Contains(files, input), target == "//bazel/bun:tool_row_test"; got != want {
				t.Errorf("%s reads %q, want %s present=%t", target, files, input, want)
			}
		}
	}
}
