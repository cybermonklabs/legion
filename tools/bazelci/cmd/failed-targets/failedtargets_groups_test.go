package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

func TestFailedInputsRequiresTheOrdinaryRunsStatus(t *testing.T) {
	for _, tc := range []struct{ name, value, reason string }{
		{"missing", "", "status"},
		{"not a number", "broken\n", "status"},
		{"different exit", "0\n", "BuildFinished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			path := filepath.Join(f.leg, "ordinary", "status")
			if tc.value == "" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else {
				fixtureWrite(t, path, []byte(tc.value))
			}
			got := f.requireRun(t)
			if got.Complete || !strings.Contains(got.Reason, tc.reason) || len(got.Targets) != 1 || got.Targets[0].Label != "//:fail_test" {
				t.Fatalf("bad status: %+v", got)
			}
		})
	}
}

func TestFailedInputsKeepsANonZeroRunWithNoFailedTargetUnexplained(t *testing.T) {
	f := newWriterFixture(t, "cold", "//:pass_test\n")
	fixtureWrite(t, filepath.Join(f.leg, "ordinary", "status"), []byte("3\n"))
	got := f.requireRun(t)
	if got.Complete || len(got.Targets) != 0 || !strings.Contains(got.Reason, "nonzero with no failed target") {
		t.Fatalf("unexplained nonzero run: %+v", got)
	}
}

func setCanonicalStatusCommand(t *testing.T, f writerFixture, command string) {
	t.Helper()
	path := filepath.Join(f.leg, "ordinary", "bep.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	changed := false
	for i, line := range lines {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		payload, ok := event["structuredCommandLine"].(map[string]any)
		if !ok || payload["commandLineLabel"] != "canonical" {
			continue
		}
		for _, section := range payload["sections"].([]any) {
			s := section.(map[string]any)
			if s["sectionLabel"] != "command options" {
				continue
			}
			list := s["optionList"].(map[string]any)
			var options []any
			for _, value := range list["option"].([]any) {
				if value.(map[string]any)["optionName"] != "workspace_status_command" {
					options = append(options, value)
				}
			}
			options = append(options, map[string]any{"optionName": "workspace_status_command", "optionValue": command, "combinedForm": "--workspace_status_command=" + command})
			list["option"] = options
			changed = true
		}
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		lines[i] = string(encoded)
	}
	if !changed {
		t.Fatal("capture has no canonical command options")
	}
	fixtureWrite(t, path, []byte(strings.Join(lines, "\n")+"\n"))
}

func writerGraph(t *testing.T, f writerFixture, lines ...string) {
	t.Helper()
	path := filepath.Join(filepath.Dir(f.bazel), "graph.json")
	fixtureWrite(t, path, []byte(strings.Join(lines, "\n")+"\n"))
	fixtureWrite(t, f.bazel, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+f.calls+"'\ncase \"$*\" in\n*buildfiles*) printf '%s\\n' '{\"type\":\"SOURCE_FILE\",\"sourceFile\":{\"name\":\"//:BUILD.bazel\"}}';;\n*) cat '"+path+"';;\nesac\n"))
	if err := os.Chmod(f.bazel, 0755); err != nil {
		t.Fatal(err)
	}
}

func statusGraph(t *testing.T, f writerFixture) {
	t.Helper()
	writerGraph(t, f,
		`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:fail_test.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//:status.sh.inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:2:1","ruleInput":["//:status.sh","//:helper.sh"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:status.sh"}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:helper.sh"}}`)
}

func TestFailedInputsReadsWorkspaceStatusCommandInputs(t *testing.T) {
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	fixtureWrite(t, filepath.Join(f.root, "status.sh"), nil)
	fixtureWrite(t, filepath.Join(f.root, "helper.sh"), nil)
	setCanonicalStatusCommand(t, f, "status.sh")
	statusGraph(t, f)
	got := f.requireRun(t)
	target := requireFailure(t, got, "//:fail_test", "FAILED")
	if !got.Complete || !slices.Equal(target.Inputs, []string{".github/workflows/ci.yaml", "BUILD.bazel", "fail_test.sh", "helper.sh", "status.sh"}) {
		t.Fatalf("status closure: %+v", got)
	}
	calls, err := os.ReadFile(f.calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range strings.Split(string(calls), "\n") {
		if strings.Contains(query, "deps(set(") && strings.Contains(query, "//:fail_test") && strings.Contains(query, "//:status.sh.inputs") {
			return
		}
	}
	t.Fatalf("no dependency query names both the failed target and status closure: %s", calls)
}

func TestFailedInputsRefusesUnmodelledStatusCommands(t *testing.T) {
	for _, command := range []string{"status.sh", "bash status.sh"} {
		t.Run(command, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, filepath.Join(f.root, "status.sh"), nil)
			setCanonicalStatusCommand(t, f, command)
			got := f.requireRun(t)
			if got.Complete || !strings.Contains(strings.ToLower(got.Reason), "status") || len(got.Targets) != 0 {
				t.Fatalf("unmodelled command %q: %+v", command, got)
			}
		})
	}
}

func repositoryGraph(t *testing.T, f writerFixture, dependency, name, file string, mapped bool) {
	t.Helper()
	inputs := `[]`
	if dependency != "" {
		raw, err := json.Marshal([]string{"//:fail_test.sh", dependency})
		if err != nil {
			t.Fatal(err)
		}
		inputs = string(raw)
	} else {
		inputs = `["//:fail_test.sh"]`
	}
	lines := []string{
		`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":` + inputs + `}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
		`{"type":"RULE","rule":{"name":"//:repository_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:2:1","ruleInput":["//:fixture_inputs"],"attribute":[{"name":"tags","stringListValue":["repository-inputs"]}]}}`,
	}
	if mapped {
		tags := []string{"repository-inputs=" + name}
		if name == "postgresql" {
			tags = append(tags, "repository-inputs=+_repo_rules6+postgresql")
		}
		tagJSON, err := json.Marshal(tags)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, `{"type":"RULE","rule":{"name":"//:fixture_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:3:1","ruleInput":[`+jsonString(file)+`],"attribute":[{"name":"tags","stringListValue":`+string(tagJSON)+`}]}}`, `{"type":"SOURCE_FILE","sourceFile":{"name":`+jsonString(file)+`}}`)
	} else {
		fixtureWrite(t, filepath.Join(f.root, "fixture.lock"), nil)
		lines = append(lines, `{"type":"RULE","rule":{"name":"//:fixture_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:3:1","ruleInput":["//:fixture.lock"],"attribute":[{"name":"tags","stringListValue":["repository-inputs=unrelated"]}]}}`, `{"type":"SOURCE_FILE","sourceFile":{"name":"//:fixture.lock"}}`)
	}
	if dependency != "" {
		lines = append(lines, `{"type":"RULE","rule":{"name":`+jsonString(dependency)+`,"ruleClass":"filegroup"}}`)
	}
	writerGraph(t, f, lines...)
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestFailedInputsScopesRepositoryLocksToReachedRepositories(t *testing.T) {
	for _, dep := range []string{"", "@postgresql//:psql", "@@+_repo_rules6+postgresql//:psql"} {
		t.Run(dep, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, filepath.Join(f.root, "bazel/deb/packages.lock.json"), nil)
			repositoryGraph(t, f, dep, "postgresql", "//bazel/deb:packages.lock.json", true)
			got := f.requireRun(t, "--also=//:repository_inputs")
			target := requireFailure(t, got, "//:fail_test", "FAILED")
			if !got.Complete || slices.Contains(target.Inputs, "bazel/deb/packages.lock.json") != (dep != "") {
				t.Fatalf("dependency %q: %+v", dep, got)
			}
		})
	}
}

func TestFailedInputsRefusesARepositoryRuleRepositoryNoCarrierMaps(t *testing.T) {
	for _, tc := range []struct {
		dep, module, want string
		complete          bool
	}{
		{"@@+_repo_rules7+unmapped//:x", "r = use_repo_rule(\"//:defs.bzl\", \"r\")\nr(name = \"unmapped\")", "+_repo_rules7+unmapped", false},
		{"@bun_deps//:x", "r = use_repo_rule(\"//:defs.bzl\", \"r\")\nr(name = \"bun_deps\")", "bun_deps", false},
		{"@@+_repo_rules+bun_deps//:x", "r = use_repo_rule(\"//:defs.bzl\", \"r\")\nr(name = \"bun_deps\")", "bun_deps", false},
		{"@@rules_go+//go:def.bzl", "", "", true},
	} {
		t.Run(tc.dep, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, filepath.Join(f.root, "MODULE.bazel"), []byte(tc.module+"\n"))
			repositoryGraph(t, f, tc.dep, "", "", false)
			got := f.requireRun(t, "--also=//:repository_inputs")
			if got.Complete != tc.complete || (!tc.complete && (!strings.Contains(got.Reason, tc.want) || len(got.Targets) != 0)) {
				t.Fatalf("dependency %s: %+v", tc.dep, got)
			}
			if tc.complete {
				requireFailure(t, got, "//:fail_test", "FAILED")
			}
		})
	}
}

func TestFailedInputsRefusesAToolWhosePackageTheTreeLacks(t *testing.T) {
	for _, present := range []bool{true, false} {
		name := "missing"
		if present {
			name = "present"
		}
		t.Run(name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, filepath.Join(f.root, ".github/workflows/ci.yaml"), []byte("jobs:\n  test:\n    steps:\n      - run: .github/scripts/tool.sh\n"))
			fixtureWrite(t, filepath.Join(f.root, ".github/scripts/tool.sh"), []byte("#!/bin/sh\nbazel run //tools/missing:tool\n"))
			if present {
				fixtureWrite(t, filepath.Join(f.root, "tools/missing/BUILD.bazel"), nil)
				fixtureWrite(t, filepath.Join(f.root, "tools/missing/tool.go"), nil)
			}
			writerGraph(t, f,
				`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:fail_test.sh"]}}`,
				`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`,
				`{"type":"RULE","rule":{"name":"//tools/missing:tool","ruleClass":"go_binary","location":"/ws/tools/missing/BUILD.bazel:1:1","ruleInput":["//tools/missing:tool.go"]}}`,
				`{"type":"SOURCE_FILE","sourceFile":{"name":"//tools/missing:tool.go"}}`)
			if !present {
				graph := filepath.Join(filepath.Dir(f.bazel), "graph.json")
				fixtureWrite(t, f.bazel, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+f.calls+"'\ncase \"$*\" in\n*//tools/missing:tool*) echo 'no such package tools/missing for //tools/missing:tool' >&2; exit 1;;\n*) cat '"+graph+"';;\nesac\n"))
			}
			got := f.requireRun(t)
			if present {
				target := requireFailure(t, got, "//:fail_test", "FAILED")
				if !got.Complete || !slices.Contains(target.Inputs, "tools/missing/tool.go") {
					t.Fatalf("present tool: %+v", got)
				}
			} else if got.Complete || !strings.Contains(got.Reason, "//tools/missing:tool") || len(got.Targets) != 0 {
				t.Fatalf("missing tool: %+v", got)
			}
		})
	}
}

func overrideFixture(t *testing.T, mapped bool) cievidence.FailedTargetsFile {
	t.Helper()
	f := newWriterFixture(t, "failure", "//:fail_test\n")
	fixtureWrite(t, filepath.Join(f.root, "MODULE.bazel"), []byte("go_deps = use_extension(\"@gazelle//:extensions.bzl\", \"go_deps\")\ngo_deps.module_override(path = \"github.com/pganalyze/pg_query_go/v6\", patches = [\"//patches:pg_query_go-parser-headers.patch\"])\n"))
	fixtureWrite(t, filepath.Join(f.root, "patches", "pg_query_go-parser-headers.patch"), nil)
	repositoryGraph(t, f, "@com_github_pganalyze_pg_query_go_v6//parser:parser", "com_github_pganalyze_pg_query_go_v6", "//patches:pg_query_go-parser-headers.patch", mapped)
	return f.requireRun(t, "--also=//:repository_inputs")
}

func TestFailedInputsReadsAModuleOverridesPatch(t *testing.T) {
	got := overrideFixture(t, true)
	target := requireFailure(t, got, "//:fail_test", "FAILED")
	if !got.Complete || !slices.Contains(target.Inputs, "patches/pg_query_go-parser-headers.patch") {
		t.Fatalf("override input: %+v", got)
	}
}

func TestFailedInputsRefusesAnOverriddenRepositoryNoCarrierMaps(t *testing.T) {
	got := overrideFixture(t, false)
	if got.Complete || !strings.Contains(got.Reason, "com_github_pganalyze_pg_query_go_v6") || len(got.Targets) != 0 {
		t.Fatalf("unmapped override: %+v", got)
	}
}

// A module's own repository is named <module>+ in the graph ("rules_go+"), so a patch MODULE.bazel
// applies to it reaches each failed target that holds a file of the repository.
func TestFailedInputsReadsAModuleVersionOverridesPatch(t *testing.T) {
	for _, mapped := range []bool{true, false} {
		t.Run(strconv.FormatBool(mapped), func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, filepath.Join(f.root, "MODULE.bazel"), []byte("bazel_dep(name = \"rules_go\", version = \"0.65.0\")\nsingle_version_override(module_name = \"rules_go\", patches = [\"//patches:rules_go.patch\"])\n"))
			fixtureWrite(t, filepath.Join(f.root, "patches", "rules_go.patch"), nil)
			repositoryGraph(t, f, "@@rules_go+//go:def.bzl", "rules_go", "//patches:rules_go.patch", mapped)
			got := f.requireRun(t, "--also=//:repository_inputs")
			if mapped {
				target := requireFailure(t, got, "//:fail_test", "FAILED")
				if !got.Complete || !slices.Contains(target.Inputs, "patches/rules_go.patch") {
					t.Fatalf("mapped patch: %+v", got)
				}
			} else if got.Complete || !strings.Contains(got.Reason, "rules_go+") || len(got.Targets) != 0 {
				t.Fatalf("unmapped patch: %+v", got)
			}
		})
	}
}

func TestFailedInputsRefusesAnUnmappedRepositoryReachedOnlyByBuildfiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reached  bool
		mapped   bool
		complete bool
	}{
		{"reached and unmapped", true, false, false},
		{"not reached", false, false, true},
		{"reached and mapped", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, filepath.Join(f.root, "MODULE.bazel"), []byte("r = use_repo_rule(\"//:defs.bzl\", \"r\")\nr(name = \"load_repo\")\n"))
			fixtureWrite(t, filepath.Join(f.root, "defs.bzl"), nil)
			fixtureWrite(t, filepath.Join(f.root, "fixture.lock"), nil)
			repositoryGraph(t, f, "", "load_repo", "//:fixture.lock", tc.mapped)

			buildFile := `{"type":"SOURCE_FILE","sourceFile":{"name":"//:BUILD.bazel"}}`
			if tc.reached {
				buildFile = `{"type":"SOURCE_FILE","sourceFile":{"name":"@@+_repo_rules7+load_repo//:defs.bzl"}}`
			}
			graph := filepath.Join(filepath.Dir(f.bazel), "graph.json")
			fixtureWrite(t, f.bazel, []byte("#!/bin/sh\ncase \"$*\" in\n*buildfiles*) printf '%s\\n' '"+buildFile+"';;\n*) cat '"+graph+"';;\nesac\n"))
			if err := os.Chmod(f.bazel, 0755); err != nil {
				t.Fatal(err)
			}

			got := f.requireRun(t, "--also=//:repository_inputs")
			if got.Complete != tc.complete {
				t.Fatalf("complete = %t, want %t; evidence: %+v", got.Complete, tc.complete, got)
			}
			if !tc.complete {
				if !strings.Contains(got.Reason, "+_repo_rules7+load_repo") || len(got.Targets) != 0 {
					t.Fatalf("incomplete evidence holds a target or does not name the repository: %+v", got)
				}
				return
			}
			target := requireFailure(t, got, "//:fail_test", "FAILED")
			if slices.Contains(target.Inputs, "fixture.lock") != (tc.reached && tc.mapped) {
				t.Fatalf("repository lock reach: %+v", got)
			}
		})
	}
}

func TestFailedInputsIncludesLoadOnlyRepositoryInputs(t *testing.T) {
	work := t.TempDir()
	deps := filepath.Join(work, "deps.json")
	fixtureWrite(t, deps, []byte(strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//bazel/bun:tool_row_test","ruleClass":"test","location":"/ws/bazel/bun/BUILD.bazel:1:1"}}`,
		`{"type":"RULE","rule":{"name":"//plain:test","ruleClass":"test","location":"/ws/plain/BUILD.bazel:1:1"}}`,
		`{"type":"RULE","rule":{"name":"//:repository_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:fixture_inputs"],"attribute":[{"name":"tags","stringListValue":["repository-inputs"]}]}}`,
		`{"type":"RULE","rule":{"name":"//:fixture_inputs","ruleClass":"filegroup","location":"/ws/BUILD.bazel:2:1","ruleInput":["//tools/bazelci/pins:testdata/rows.yaml","//tools/bazelci/pins:testdata/rows.golden.json"],"attribute":[{"name":"tags","stringListValue":["repository-inputs=tool_row_fixture"]}]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//tools/bazelci/pins:testdata/rows.yaml"}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//tools/bazelci/pins:testdata/rows.golden.json"}}`,
	}, "\n")))
	loads := filepath.Join(work, "loads.json")
	fixtureWrite(t, loads, []byte(`{"type":"SOURCE_FILE","sourceFile":{"name":"@tool_row_fixture//:rows.bzl"}}`+"\n"))
	t.Setenv("QUERY_DEPS", deps)
	t.Setenv("QUERY_LOADS", loads)
	bazel := filepath.Join(work, "bazel")
	fixtureWrite(t, bazel, []byte("#!/bin/sh\ncase \"$*\" in\n*buildfiles*//bazel/bun:tool_row_test*) cat \"$QUERY_LOADS\";;\n*buildfiles*) printf '%s\\n' '{\"type\":\"SOURCE_FILE\",\"sourceFile\":{\"name\":\"//plain:BUILD.bazel\"}}';;\n*) cat \"$QUERY_DEPS\";;\nesac\n"))
	if err := os.Chmod(bazel, 0755); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	graph, err := queryGraph(t.Context(), bazel, nil, nil, work, []string{"//bazel/bun:tool_row_test", "//plain:test", "//:repository_inputs"}, &stderr, time.Hour)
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
			if slices.Contains(files, input) != (target == "//bazel/bun:tool_row_test") {
				t.Errorf("%s reads %q", target, files)
			}
		}
	}
}

// familyLayout is a stand-in Bazel over the layout of the split .github/scripts package: its BUILD
// file loads each families/*.bzl, which load bazel/sh/defs.bzl, and a test of another package,
// //tools/x:x_test, loads bazel/go/defs.bzl alone. `buildfiles(deps(...))` answers, for each
// label it is asked about, that package's files; asked about both, the union. Each call is logged.
func familyLayout(t *testing.T) (bazel, calls string) {
	t.Helper()
	work := t.TempDir()
	deps := filepath.Join(work, "deps.json")
	fixtureWrite(t, deps, []byte(strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//.github/scripts:github_test","ruleClass":"sh_test","location":"/ws/.github/scripts/BUILD.bazel:1:1"}}`,
		`{"type":"RULE","rule":{"name":"//tools/x:x_test","ruleClass":"go_test","location":"/ws/tools/x/BUILD.bazel:1:1"}}`,
	}, "\n")+"\n"))
	source := func(labels ...string) string {
		var lines []string
		for _, l := range labels {
			lines = append(lines, `{"type":"SOURCE_FILE","sourceFile":{"name":"`+l+`"}}`)
		}
		return strings.Join(lines, "\n") + "\n"
	}
	scripts := source("//.github/scripts:BUILD.bazel", "//.github/scripts:families/github.bzl", "//.github/scripts:families/images.bzl", "//bazel/sh:BUILD.bazel", "//bazel/sh:defs.bzl")
	tools := source("//tools/x:BUILD.bazel", "//bazel/go:BUILD.bazel", "//bazel/go:defs.bzl")
	fixtureWrite(t, filepath.Join(work, "scripts.json"), []byte(scripts))
	fixtureWrite(t, filepath.Join(work, "tools.json"), []byte(tools))
	fixtureWrite(t, filepath.Join(work, "both.json"), []byte(scripts+tools))
	calls = filepath.Join(work, "calls")
	bazel = filepath.Join(work, "bazel")
	fixtureWrite(t, bazel, []byte("#!/bin/sh\nprintf '%s\\n' \"$3\" >> '"+calls+"'\ncase \"$*\" in\n"+
		"*buildfiles*github_test*x_test*) cat '"+work+"/both.json';;\n"+
		"*buildfiles*github_test*) cat '"+work+"/scripts.json';;\n"+
		"*buildfiles*x_test*) cat '"+work+"/tools.json';;\n"+
		"*) cat '"+deps+"';;\nesac\n"))
	if err := os.Chmod(bazel, 0755); err != nil {
		t.Fatal(err)
	}
	return bazel, calls
}

// Each failed target's inputs hold the Starlark files its own packages load, and no other
// package's: an edit to one of the split package's families reaches that package's targets, not
// a test of another package.
func TestEachTargetReadsTheStarlarkItsOwnPackagesLoad(t *testing.T) {
	bazel, calls := familyLayout(t)
	var stderr bytes.Buffer
	graph, err := queryGraph(t.Context(), bazel, nil, nil, t.TempDir(), []string{"//.github/scripts:github_test", "//tools/x:x_test"}, &stderr, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	scripts, err := graph.files("//.github/scripts:github_test", nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := graph.files("//tools/x:x_test", nil)
	if err != nil {
		t.Fatal(err)
	}
	family := ".github/scripts/families/images.bzl"
	if !slices.Contains(scripts, family) || !slices.Contains(scripts, "bazel/sh/defs.bzl") || slices.Contains(scripts, "bazel/go/defs.bzl") {
		t.Errorf("the split package's test reads %q", scripts)
	}
	if slices.Contains(tools, family) || !slices.Contains(tools, "bazel/go/defs.bzl") {
		t.Errorf("the other package's test reads %q", tools)
	}
	logged, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "deps(set(\"//.github/scripts:github_test\" \"//tools/x:x_test\"))\nbuildfiles(deps(set(\"//.github/scripts:github_test\")))\nbuildfiles(deps(set(\"//tools/x:x_test\")))\n"; string(logged) != want {
		t.Errorf("queries %q, want one deps query and one buildfiles query for each target", logged)
	}
}

// Past its budget, the writer asks for the loads of the targets left in one query, and each takes
// the union: never fewer files than its own, so no target loses a file its packages load.
func TestTargetsPastTheLoadBudgetShareOneQuery(t *testing.T) {
	bazel, calls := familyLayout(t)
	var stderr bytes.Buffer
	graph, err := queryGraph(t.Context(), bazel, nil, nil, t.TempDir(), []string{"//.github/scripts:github_test", "//tools/x:x_test"}, &stderr, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"//.github/scripts:github_test", "//tools/x:x_test"} {
		files, err := graph.files(target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(files, ".github/scripts/families/images.bzl") || !slices.Contains(files, "bazel/go/defs.bzl") {
			t.Errorf("%s reads %q, want the union", target, files)
		}
	}
	logged, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "deps(set(\"//.github/scripts:github_test\" \"//tools/x:x_test\"))\nbuildfiles(deps(set(\"//.github/scripts:github_test\" \"//tools/x:x_test\")))\n"; string(logged) != want {
		t.Errorf("queries %q, want one deps query and one buildfiles query for both", logged)
	}
}
