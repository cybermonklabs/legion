package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// The witness is a Windows-only test file, so a genuine Windows ordinary build still cannot
// cover it. A type error makes the real vet invocation prove whether it actually compiles that
// file. One canonical package mutation must change both that verdict and inventory coverage.
func TestCanonicalWindowsMutationChangesInvocationAndCoverage(t *testing.T) {
	witness := "packages/envoy/windows/compile_windows_test.go"
	root := fixtureRepo(t, map[string]string{
		"packages/envoy/windows/base.go": "package windows\n",
		witness:                          "//go:build windows\n\npackage windows\n\nvar _ = removedFromWindowsCompilation\n",
		"packages/envoy/kept/base.go":    "package kept\n",
	})
	run := configurationRun{GOOS: "linux", GOARCH: "arm64"}
	canonical := hostCommand{Directory: "packages/envoy", Argv: []string{"vet", "./kept/", "./windows/"}, Env: []string{"GOOS=windows", "GOARCH=amd64"}}
	ordinary := canonical
	ordinary.Argv = []string{"build", "./windows/"}
	otherFiles, _, err := goListFiles(root, ordinary, nil, run)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(otherFiles, filepath.Join(root, witness)) {
		t.Fatal("ordinary cross build credited a test file")
	}
	for _, removed := range []bool{false, true} {
		command := canonical
		if removed {
			command.Argv = command.Argv[:2]
		}
		// This is a real vet, not an echo or a stand-in. Before the mutation it must diagnose
		// the witness's planted type error; after removing its package it must succeed.
		_, compileErr := commandOutput(root, command.Directory, append([]string{"go"}, command.Argv...), append(commandEnvironment(command, nil, run), "CGO_ENABLED=0"))
		if !removed && (compileErr == nil || !strings.Contains(compileErr.Error(), "removedFromWindowsCompilation")) {
			t.Fatalf("original invocation did not diagnose witness: %v", compileErr)
		}
		if removed && compileErr != nil {
			t.Fatalf("mutated invocation still compiles witness: %v", compileErr)
		}
		listed, _, err := goListFiles(root, command, nil, run)
		if err != nil {
			t.Fatal(err)
		}
		allRoutes := append(slices.Clone(otherFiles), listed...)
		if covered := slices.Contains(allRoutes, filepath.Join(root, witness)); covered == removed {
			t.Fatalf("removed=%t, witness covered=%t after every genuine route", removed, covered)
		}
	}
}

func TestHostGoPreservesCompileFlagsAndRemovesOutputPair(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"packages/envoy/internal/runnerlog/flagged.go": "//go:build canonicalflag\n\npackage runnerlog\n",
	})
	command := hostCommand{Directory: "packages/envoy", Argv: []string{"build", "-buildvcs=false", "-o", filepath.Join(t.TempDir(), "unused"), "-tags", "canonicalflag", "./internal/runnerlog"}, Env: []string{"CGO_ENABLED=0"}}
	files, _, err := goListFiles(root, command, nil, configurationRun{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(files, filepath.Join(root, "packages/envoy/internal/runnerlog/flagged.go")) {
		t.Fatal("compile-affecting tag lost in output projection")
	}
	if slices.Contains(files, filepath.Join(root, runnerlogTestSource)) {
		t.Fatal("build projection credited test files")
	}
}

func TestHostGoNativeCgoRequiresIdenticalCompleteFileSets(t *testing.T) {
	root := fixtureRepo(t, map[string]string{"packages/envoy/internal/runnerlog/cgo.go": "//go:build cgo\n\npackage runnerlog\n"})
	command := hostCommand{Directory: "packages/envoy", Argv: []string{"vet", "./internal/runnerlog"}}
	if _, _, err := goListFiles(root, command, nil, configurationRun{GOOS: "linux", GOARCH: "amd64"}); err == nil {
		t.Fatalf("native cgo difference became coverage: %v", err)
	}
	command.Env = []string{"CGO_ENABLED=1"}
	files, _, err := goListFiles(root, command, nil, configurationRun{GOOS: "linux", GOARCH: "amd64"})
	if err != nil || !slices.Contains(files, filepath.Join(root, "packages/envoy/internal/runnerlog/cgo.go")) {
		t.Fatalf("explicit actual cgo context: files=%q, err=%v", files, err)
	}
}

func TestHostGoSelectionUsesPartsTagFiltersAndOwnerIdentity(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		runnerlogTestSource: "package runnerlog\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n",
		"packages/envoy/internal/runnerlog/tagged_test.go": "//go:build multiprocess\n\npackage runnerlog\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {}\n",
	})
	h := hostCompile{Target: runnerlogTarget, Config: buildConfig{Tags: []string{"multiprocess"}}, Run: configurationRun{GOOS: "linux", GOARCH: "arm64", Configuration: configurations.Configuration{
		Name: "tagged", Command: "test", Tag: "multiprocess", PatternSets: []configurations.PatternSet{{From: "tag", Patterns: []string{runnerlogTarget}}},
	}}}
	for _, row := range []struct {
		name     string
		args     []string
		owner    string
		selected bool
		fails    bool
	}{
		{"tagged", nil, "TestTagged", true, false},
		{"not tagged", nil, "TestPlain", false, false},
		{"part overrides filter", []string{"-test.run", "^(TestPlain)$$"}, "TestPlain", true, false},
		{"part with parallel flag", []string{"-test.run", "^(TestPlain)$$", "-test.parallel", "1"}, "TestPlain", true, false},
		{"base skips part", []string{"-test.skip=^(TestTagged)$$"}, "TestTagged", false, false},
		{"renamed", nil, "TestRemoved", false, true},
		{"subtest", []string{"-test.run=TestTagged/only"}, "TestTagged", false, true},
		{"invalid regexp", []string{"-test.run=["}, "TestTagged", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.Args = row.args
			selected, err := selectedOwner(root, h, row.owner)
			if row.fails {
				if err == nil {
					t.Fatalf("got %t,nil; want an unresolved-selection error", selected)
				}
				return
			}
			if err != nil || selected != row.selected {
				t.Fatalf("got %t,%v; want %t", selected, err, row.selected)
			}
		})
	}
}

func TestTagsBuildOnlyHolderGetsNoNestedExecutionCredit(t *testing.T) {
	root := fixtureRepo(t, map[string]string{drill: plainTag})
	configs := strings.ReplaceAll(fixtureConfigurations, `"command": "test"`, `"command": "build"`)
	// Build expressions differ from tests() only at the outer expression and deps operand.
	queries := map[string]string{
		`"//packages/envoy/internal/runnerlog:runnerlog_test"`:                                    "runnerlog-top.json",
		`kind("rule", filter("^//", deps("//packages/envoy/internal/runnerlog:runnerlog_test")))`: "runnerlog-closure.json",
		`"//packages/envoy:go_vet_darwin"`:                                                        "vet-top.json",
		`kind("rule", filter("^//", deps("//packages/envoy:go_vet_darwin")))`:                     "vet-top.json",
	}
	src := fixtureSources(t, root, configs, queries, []string{"--config=ci", "--test_timeout=900"})
	src.hostFiles = func(h hostCompile) ([]string, string, error) {
		t.Fatal("a build-only holder invoked nested metadata")
		return nil, "", nil
	}
	out, code := runTags(t, src, "-root", root)
	if code != 1 || !strings.Contains(out, drill+"\t") {
		t.Fatalf("build-only holder credited tagged source: exit=%d output=%q", code, out)
	}
}

func TestTagsSourceOnlyProviderDoesNotCompile(t *testing.T) {
	root := fixtureRepo(t, nil)
	src := fixtureSources(t, root, raceConfigurations, raceQueries, []string{"--config=ci", "--config=race", "--config=e2e", "--test_timeout=900"})
	original := src.cquery
	src.cquery = func(startup, flags []string, expr string) (*cqueryOutput, error) {
		out, err := original(startup, flags, expr)
		if err != nil {
			return nil, err
		}
		for i := range out.Results {
			if out.Results[i].Target.Rule.RuleClass == "go_library" || out.Results[i].Target.Rule.RuleClass == "go_test" {
				out.Results[i].Target.Rule.RuleClass = "go_source"
			}
		}
		return out, nil
	}
	if out, code := runTags(t, src, "-root", root); code != 1 || !strings.Contains(out, runnerlogSource+"\t") {
		t.Fatalf("source-only provider credited compilation: %d,%q", code, out)
	}
}

func TestTagsCreditsEmbeddedGoSourceToItsRealCompiler(t *testing.T) {
	root := fixtureRepo(t, nil)
	src := fixtureSources(t, root, raceConfigurations, raceQueries, []string{"--config=ci", "--config=race", "--config=e2e", "--test_timeout=900"})
	original := src.cquery
	src.cquery = func(startup, flags []string, expr string) (*cqueryOutput, error) {
		out, err := original(startup, flags, expr)
		if err != nil {
			return nil, err
		}
		for i := range out.Results {
			rule := &out.Results[i].Target.Rule
			if rule.RuleClass == "go_library" {
				rule.RuleClass = "go_source"
			}
			if rule.RuleClass == "go_test" {
				attr := rule.Attribute[0]
				attr.Name, attr.StringValue, attr.StringListValue = "embed", "", []string{"//packages/envoy/internal/runnerlog:runnerlog"}
				rule.Attribute = append(rule.Attribute, attr)
			}
		}
		return out, nil
	}
	listed := filepath.Join(t.TempDir(), "inventory.tsv")
	if out, code := runTags(t, src, "-root", root, "-list", listed); code != 0 || out != "" {
		t.Fatalf("embedded go_source was not credited to real compiler: %d,%q", code, out)
	}
	raw, err := os.ReadFile(listed)
	if err != nil {
		t.Fatal(err)
	}
	want := runnerlogSource + "\t-\tarm64-race-e2e\t" + runnerlogTarget + "\t"
	if !strings.Contains(string(raw), want) {
		t.Fatalf("embedded go_source not credited to %s:\n%s", runnerlogTarget, raw)
	}
}

func TestHostGoInventoryEnvironmentDoesNotLeakCompilerSettings(t *testing.T) {
	for _, name := range []string{"GOFLAGS", "CGO_ENABLED", "GOOS", "GOARCH", "GOWORK", "ENVOY_TEST_GO_OVERLAY"} {
		t.Setenv(name, "inventory-leak")
	}
	env := inventoryEnvironment()
	for _, name := range []string{"GOFLAGS", "CGO_ENABLED", "GOOS", "GOARCH", "GOWORK", "ENVOY_TEST_GO_OVERLAY"} {
		if value, ok := envValue(env, name); ok {
			t.Fatalf("%s=%q leaked into real-test context", name, value)
		}
	}
	if value, _ := envValue(env, "GOENV"); value != "off" {
		t.Fatalf("user Go environment file still active: %q", value)
	}
}

func TestHostGoFetchCandidateNeedsItsOwnMarker(t *testing.T) {
	top := capturedQuery(t, "vet-top.json")
	closure := capturedQuery(t, "vet-top.json")
	addHostCommand(top, vetDarwin, darwinVet, false)
	addHostCommand(closure, vetDarwin, darwinVet, true)
	top.Results[0].Target.Rule.ConfiguredRuleInput = slices.DeleteFunc(top.Results[0].Target.Rule.ConfiguredRuleInput, func(input struct {
		Label                 string `json:"label"`
		ConfigurationChecksum string `json:"configurationChecksum"`
	}) bool {
		return strings.Contains(input.Label, "cache_fetch_drill")
	})
	_, err := configuredHostCompiles(configurationRun{Configuration: configurations.Configuration{Name: "required", Command: "test"}}, top, closure)
	if err == nil {
		t.Fatalf("omitted fetch candidate passed: %v", err)
	}
}

func TestHostGoPreparedListerFailureEarnsNoCoverage(t *testing.T) {
	root := fixtureRepo(t, nil)
	h := hostCompile{
		Target:    "//packages/envoy/scripts:forced_order_linked_test",
		Run:       configurationRun{GOOS: "linux", GOARCH: "arm64", Configuration: configurations.Configuration{Name: "arm64-forced-order", Command: "test"}},
		OwnMarker: true,
		Command: hostCommand{
			Directory:   ".",
			ListCommand: []string{"bash", "-c", "echo 'preparation failed' >&2; exit 1"},
		},
	}
	if files, _, err := hostFiles(root, h); err == nil || len(files) != 0 {
		t.Fatalf("failed preparation earned coverage: files=%q err=%v", files, err)
	}
}
