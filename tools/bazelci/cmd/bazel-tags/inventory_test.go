package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

const runnerlogTarget = "//packages/envoy/internal/runnerlog:runnerlog_test"
const runnerlogSource = "packages/envoy/internal/runnerlog/runnerlog.go"
const runnerlogTestSource = "packages/envoy/internal/runnerlog/runnerlog_test.go"

func capturedQuery(t *testing.T, name string) *cqueryOutput {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "cquery", name))
	if err != nil {
		t.Fatal(err)
	}
	out, err := decodeCquery(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func writeConfigurations(t *testing.T, root string, file configurations.File) {
	t.Helper()
	writeFixtureWorkflow(t, root)
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".github", "ci", "configurations.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The same wildcard query finds both targets. CI does not request the manual one unless a
// pattern names it. Its Go sources and its host-Go command must then prove no coverage.
func TestTagsManualTargetsNeedANamedPattern(t *testing.T) {
	for _, command := range []string{"test", "build"} {
		for _, named := range []bool{false, true} {
			t.Run(command+"/named="+map[bool]string{false: "no", true: "yes"}[named], func(t *testing.T) {
				root := fixtureRepo(t, nil)
				sets := []configurations.PatternSet{{From: "wildcard", Patterns: []string{"//packages/envoy/..."}}}
				if named {
					sets = append(sets, configurations.PatternSet{From: "compile-only", Patterns: []string{runnerlogTarget}})
				}
				writeConfigurations(t, root, configurations.File{Configurations: []configurations.Configuration{{
					Name: "required", Architecture: "x86-64", Job: "shard", Command: command, Flags: []string{"--test_timeout=900"}, PatternSets: sets,
				}}})
				src := manualSources(t, runnerlogTarget)
				out, code := runTags(t, src, "-root", root)
				if named {
					if code != 0 || out != "" {
						t.Fatalf("named manual target: exit %d, uncovered files %q", code, out)
					}
				} else {
					want := runnerlogSource + "\t-\n" + runnerlogTestSource + "\t-\n"
					if code != 1 || out != want {
						t.Fatalf("wildcard-only manual target: exit %d, uncovered files %q, want %q", code, out, want)
					}
				}
			})
		}
	}
	for _, named := range []bool{false, true} {
		t.Run("host-go/named="+map[bool]string{false: "no", true: "yes"}[named], func(t *testing.T) {
			root := fixtureRepo(t, map[string]string{drill: plainTag})
			patterns := []string{"//packages/envoy/..."}
			if named {
				patterns = append(patterns, vetDarwin)
			}
			writeConfigurations(t, root, configurations.File{Configurations: []configurations.Configuration{{
				Name: "required", Architecture: "arm64", Job: "lint", Command: "test",
				PatternSets: []configurations.PatternSet{{From: "host-go", Patterns: patterns}},
			}}})
			src := manualSources(t, vetDarwin)
			out, code := runTags(t, src, "-root", root)
			if named && (code != 0 || out != "") {
				t.Fatalf("requested host-Go target: exit %d, uncovered files %q", code, out)
			}
			if !named && (code != 1 || out != drill+"\tcachedrillneverbuilt\n") {
				t.Fatalf("unrequested host-Go target: exit %d, output %q", code, out)
			}
		})
	}
}

// manualSources marks one captured target manual. All other captured edges and configurations
// remain unchanged. The nonmanual target keeps the wildcard configuration nonempty.
func manualSources(t *testing.T, manualTarget string) sources {
	t.Helper()
	return sources{
		modules: func() ([]string, error) { return []string{"packages/envoy"}, nil },
		cquery: func(_, _ []string, expr string) (*cqueryOutput, error) {
			name := "runnerlog-top.json"
			if strings.HasPrefix(expr, `kind("rule",`) {
				name = "runnerlog-closure.json"
			}
			out := capturedQuery(t, name)
			out.Results = append(out.Results, capturedQuery(t, "vet-top.json").Results...)
			if manualTarget == vetDarwin {
				addHostCommand(out, vetDarwin, darwinVet, strings.HasPrefix(expr, `kind("rule",`))
			}
			for i := range out.Results {
				rule := &out.Results[i].Target.Rule
				if rule.Name == manualTarget {
					attr := rule.Attribute[0]
					attr.Name, attr.StringListValue = "tags", []string{"manual"}
					rule.Attribute = append(rule.Attribute, attr)
				}
			}
			return out, nil
		},
	}
}

// The build's dependency has race and e2e through a configured edge, not invocation flags.
// Its parent configuration is plain. Losing that transition leaves runnerlog.go uncompiled.
func TestTagsFollowsTransitionsFromANamedManualBuild(t *testing.T) {
	root := fixtureRepo(t, map[string]string{runnerlogSource: "//go:build e2e && race\n\npackage runnerlog\n"})
	writeConfigurations(t, root, configurations.File{Configurations: []configurations.Configuration{{
		Name: "compile-only", Architecture: "arm64", Job: "shard", Command: "build", Flags: []string{"--test_timeout=900"},
		PatternSets: []configurations.PatternSet{{From: "compile-only", Patterns: []string{runnerlogTarget}}},
	}}})
	src := manualSources(t, runnerlogTarget)
	src.cquery = func(_, _ []string, expr string) (*cqueryOutput, error) {
		name := "runnerlog-race-e2e-top.json"
		if strings.HasPrefix(expr, `kind("rule",`) {
			name = "runnerlog-race-e2e-closure.json"
		}
		out := capturedQuery(t, name)
		topChecksum := out.Results[0].Configuration.Checksum
		for i := range out.Configurations {
			config := &out.Configurations[i]
			if config.Checksum != topChecksum {
				continue
			}
			for j := range config.FragmentOptions {
				fragment := &config.FragmentOptions[j]
				if fragment.Name == "user-defined" {
					fragment.Options = nil
				}
			}
		}
		rule := &out.Results[0].Target.Rule
		attr := rule.Attribute[0]
		attr.Name, attr.StringListValue = "tags", []string{"manual"}
		rule.Attribute = append(rule.Attribute, attr)
		return out, nil
	}
	list := filepath.Join(t.TempDir(), "inventory.tsv")
	if out, code := runTags(t, src, "-root", root, "-list", list); code != 0 || out != "" {
		t.Fatalf("compile-only transition: exit %d, uncovered files %q", code, out)
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Split(line, "\t")
		if fields[0] == runnerlogSource && (len(fields) != 5 || fields[2] != "compile-only" || !strings.Contains(fields[4], "linux/arm64 tags=e2e race")) {
			t.Fatalf("wrong transition coverage: %q", line)
		}
	}
}

// A rule transition, as rules_go's gotags attribute makes one, sets the tags as a Starlark list,
// and Bazel prints its strings quoted: ["e2e"], where a flag prints [e2e]. The quotes are no part
// of the tag: a tag read with them leaves the test file that needs it uncompiled.
func TestTagsReadsTheQuotedTagsARuleTransitionSets(t *testing.T) {
	root := fixtureRepo(t, map[string]string{runnerlogTestSource: "//go:build e2e\n\npackage runnerlog\n"})
	writeConfigurations(t, root, configurations.File{Configurations: []configurations.Configuration{{
		Name: "compile-only", Architecture: "arm64", Job: "shard", Command: "build", Flags: []string{"--test_timeout=900"},
		PatternSets: []configurations.PatternSet{{From: "compile-only", Patterns: []string{runnerlogTarget}}},
	}}})
	src := sources{
		modules: func() ([]string, error) { return []string{"packages/envoy"}, nil },
		cquery: func(_, _ []string, expr string) (*cqueryOutput, error) {
			name := "runnerlog-race-e2e-top.json"
			if strings.HasPrefix(expr, `kind("rule",`) {
				name = "runnerlog-race-e2e-closure.json"
			}
			out := capturedQuery(t, name)
			quoted := 0
			for i := range out.Configurations {
				for j := range out.Configurations[i].FragmentOptions {
					fragment := &out.Configurations[i].FragmentOptions[j]
					for k := range fragment.Options {
						if option := &fragment.Options[k]; fragment.Name == "user-defined" && option.Name == "@@rules_go+//go/config:tags" {
							option.Value = `["e2e"]`
							quoted++
						}
					}
				}
			}
			if quoted == 0 {
				t.Fatal("the capture holds no configuration that sets rules_go's tags")
			}
			return out, nil
		},
	}
	list := filepath.Join(t.TempDir(), "inventory.tsv")
	if out, code := runTags(t, src, "-root", root, "-list", list); code != 0 || out != "" {
		t.Fatalf("quoted transition tags: exit %d, uncovered files %q", code, out)
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	want := runnerlogTestSource + "\te2e\tcompile-only\t" + runnerlogTarget + "\tlinux/arm64 tags=e2e race (--config=ci --test_timeout=900)"
	if !slices.Contains(strings.Split(string(raw), "\n"), want) {
		t.Fatalf("inventory = %q; want the line %q", raw, want)
	}
}

// Source-only rules expose configured Go dependencies without compiling them. An independently
// requested binary still compiles its own sources in the dependency's transitioned configuration.
func TestTagsSourceOnlyRulesDoNotCompileDependencies(t *testing.T) {
	for _, ruleClass := range []string{"go_srcs", "go_srcs_for_platform"} {
		for _, required := range []bool{false, true} {
			t.Run(ruleClass+"/required="+map[bool]string{false: "no", true: "yes"}[required], func(t *testing.T) {
				root := fixtureRepo(t, map[string]string{
					runnerlogSource:     "//go:build e2e && race\n\npackage main\n",
					runnerlogTestSource: "//go:build ignore\n\npackage main\n",
				})
				const sourceTarget = "//packages/envoy/internal/runnerlog:notice_srcs"
				binaryTarget := strings.TrimSuffix(runnerlogTarget, "_test")
				patterns := []string{sourceTarget}
				if required {
					patterns = append(patterns, binaryTarget)
				}
				writeConfigurations(t, root, configurations.File{Configurations: []configurations.Configuration{{
					Name: "required", Architecture: "arm64", Job: "shard", Command: "build", Flags: []string{"--test_timeout=900"},
					PatternSets: []configurations.PatternSet{{From: "release/notices", Patterns: patterns}},
				}}})
				src := sources{
					modules: func() ([]string, error) { return []string{"packages/envoy"}, nil },
					cquery: func(_, _ []string, expr string) (*cqueryOutput, error) {
						out := capturedQuery(t, "runnerlog-race-e2e-closure.json")
						out.Results[0].Target.Rule.Name = sourceTarget
						out.Results[0].Target.Rule.RuleClass = ruleClass
						binary := -1
						for i, r := range out.Results {
							if r.Target.Rule.Name == binaryTarget {
								binary = i
								break
							}
						}
						if binary < 0 {
							t.Fatal("the captured closure holds no binary dependency")
						}
						out.Results[binary].Target.Rule.RuleClass = "go_binary"
						if !strings.HasPrefix(expr, `kind("rule",`) {
							binaryResult := out.Results[binary]
							out.Results = out.Results[:1]
							if required {
								out.Results = append(out.Results, binaryResult)
							}
						}
						return out, nil
					},
				}
				list := filepath.Join(t.TempDir(), "inventory.tsv")
				out, code := runTags(t, src, "-root", root, "-list", list)
				if required {
					if code != 0 || out != "" {
						t.Fatalf("independently requested binary: exit %d, uncovered files %q", code, out)
					}
				} else if want := runnerlogSource + "\te2e && race\n"; code != 1 || out != want {
					t.Fatalf("source-only dependency: exit %d, uncovered files %q, want %q", code, out, want)
				}
				raw, err := os.ReadFile(list)
				if err != nil {
					t.Fatal(err)
				}
				want := runnerlogSource + "\te2e && race\tNONE\n"
				if required {
					want = runnerlogSource + "\te2e && race\trequired\t" + binaryTarget + "\tlinux/arm64 tags=e2e race (--config=ci --test_timeout=900)\n"
				}
				if string(raw) != want {
					t.Fatalf("inventory = %q; want %q", raw, want)
				}
			})
		}
	}
}

// Full required membership does not depend on the PR's held-back-suite metadata or job type.
// Independent sets subtract locally: the second set restores the explicitly named test.
func TestTagsIncludesFullConfigurationsAcrossJobs(t *testing.T) {
	for _, job := range []string{"shard", "browser", "lint"} {
		t.Run(job, func(t *testing.T) {
			root := fixtureRepo(t, map[string]string{
				runnerlogSource: "//go:build arm64 && e2e && race\n\npackage runnerlog\n",
			})
			c := configurations.Configuration{
				Name: "held-back", Architecture: "arm64", Job: job, Command: "test",
				StartupFlags: []string{"--host_jvm_args=-Xmx1g"},
				Flags:        []string{"--config=race", "--config=e2e", "--define=required=yes", "--test_timeout=900"},
				PatternSets: []configurations.PatternSet{
					{From: "ordinary", Patterns: []string{"//packages/envoy/...", "-" + runnerlogTarget}},
					{From: "envoy-go/slow-suite", Patterns: []string{runnerlogTarget}},
				},
			}
			if job == "browser" {
				c.BrowserJob = "alone"
			}
			writeConfigurations(t, root, configurations.File{
				HeldBackSuites: map[string]string{"envoy-go": "envoy_go"}, Configurations: []configurations.Configuration{c},
			})
			src := sources{
				modules: func() ([]string, error) { return []string{"packages/envoy"}, nil },
				cquery: func(startupFlags, flags []string, expr string) (*cqueryOutput, error) {
					// A different compile configuration gets the plain capture and cannot compile
					// the arm64/e2e/race file. Startup flags are read at the real CLI boundary too.
					name := "runnerlog-top.json"
					if slices.Contains(flags, "--config=race") && slices.Contains(flags, "--config=e2e") {
						name = "runnerlog-race-e2e-top.json"
					}
					if strings.HasPrefix(expr, `kind("rule",`) {
						name = strings.Replace(name, "-top.json", "-closure.json", 1)
					}
					return capturedQuery(t, name), nil
				},
			}
			if out, code := runTags(t, src, "-root", root); code != 0 || out != "" {
				t.Fatalf("full %s configuration: exit %d, uncovered files %q", job, code, out)
			}
		})
	}
}
