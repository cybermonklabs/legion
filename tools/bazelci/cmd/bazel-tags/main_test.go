package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/fetch"
)

const neverBuilt = "//go:build cachedrillneverbuilt && !cachedrillneverbuilt\n\npackage runnerlog\n"
const plainTag = "//go:build cachedrillneverbuilt\n\npackage runnerlog\n"
const drill = "packages/envoy/internal/runnerlog/drill_neverbuilt.go"
const vetDarwin = "//packages/envoy:go_vet_darwin"
const fixtureConfigurations = `{
  "configurations": [
    {"name": "x86-64-runnerlog", "architecture": "x86-64", "job": "shard", "command": "test", "flags": ["--test_timeout=900"],
     "pattern_sets": [{"from": "runnerlog", "patterns": ["//packages/envoy/internal/runnerlog:runnerlog_test"]}]},
    {"name": "x86-64-vet", "architecture": "x86-64", "job": "shard", "command": "test", "flags": ["--test_timeout=900"],
     "pattern_sets": [{"from": "vet-darwin", "patterns": ["//packages/envoy:go_vet_darwin"]}]}
  ]
}`
const raceConfigurations = `{
  "configurations": [
    {"name": "arm64-race-e2e", "architecture": "arm64", "job": "shard", "command": "test",
     "flags": ["--config=race", "--config=e2e", "--test_timeout=900"],
     "pattern_sets": [{"from": "race-e2e", "patterns": ["//packages/envoy/internal/runnerlog:runnerlog_test"]}]}
  ]
}`
const fixtureWorkflow = "jobs:\n  shard:\n    timeout-minutes: 60\n"

var darwinVet = hostCommand{Directory: "packages/envoy", Argv: []string{"vet", "-tags=cachedrillneverbuilt", "./..."}, Env: []string{"GOOS=darwin", "GOARCH=arm64"}}

func fixtureRepo(t *testing.T, extra map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.work":               "go 1.27.3\n\nuse ./packages/envoy\n",
		"packages/envoy/go.mod": "module github.com/sjawhar/envoy\n\ngo 1.27.3\n",
		"packages/envoy/internal/runnerlog/runnerlog.go":         "package runnerlog\n",
		"packages/envoy/internal/runnerlog/runnerlog_test.go":    "package runnerlog\n",
		"packages/envoy/internal/runnerlog/testdata/fixture.go":  "package fixture\n",
		"packages/envoy/internal/runnerlog/_scratch/notbuilt.go": "package scratch\n",
	}
	for name, body := range extra {
		files[name] = body
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func writeFixtureWorkflow(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, ".github", "workflows", "ci.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fixtureWorkflow), 0o644); err != nil {
		t.Fatal(err)
	}
}

// addHostCommand models the configured attribute and edge produced by the execution macro.
// The native graph remains captured Bazel data, not a separate hand-maintained target census.
func addHostCommand(out *cqueryOutput, target string, command hostCommand, closure bool) {
	raw, err := json.Marshal(command)
	if err != nil {
		panic(err)
	}
	for i := range out.Results {
		if out.Results[i].Target.Rule.Name != target {
			continue
		}
		holder := &out.Results[i]
		input := holder.Target.Rule.ConfiguredRuleInput[0]
		input.Label = target + "_host_go"
		input.ConfigurationChecksum = holder.Configuration.Checksum
		holder.Target.Rule.ConfiguredRuleInput = append(holder.Target.Rule.ConfiguredRuleInput, input)
		input.Label = "@cache_fetch_drill//:" + fetch.MarkerName(target)
		input.ConfigurationChecksum = ""
		holder.Target.Rule.ConfiguredRuleInput = append(holder.Target.Rule.ConfiguredRuleInput, input)
		if closure {
			description := *holder
			description.Target.Rule.Name = target + "_host_go"
			description.Target.Rule.RuleClass = "_host_go_compile"
			attr := description.Target.Rule.Attribute[0]
			attr.Name, attr.StringValue, attr.StringListValue = "host_go", string(raw), nil
			description.Target.Rule.Attribute = append(description.Target.Rule.Attribute[:0:0], attr)
			description.Target.Rule.ConfiguredRuleInput = nil
			out.Results = append(out.Results, description)
		}
		return
	}
}

func fixtureSources(t *testing.T, root, configs string, cqueries map[string]string, wantFlags []string) sources {
	t.Helper()
	writeFixtureWorkflow(t, root)
	configPath := filepath.Join(root, ".github", "ci", "configurations.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(configs), 0o644); err != nil {
		t.Fatal(err)
	}
	return sources{
		modules: func() ([]string, error) { return []string{"packages/envoy"}, nil },
		cquery: func(startupFlags, flags []string, expr string) (*cqueryOutput, error) {
			if len(startupFlags) != 0 {
				t.Errorf("unexpected startup flags %q", startupFlags)
			}
			if !slices.Equal(flags, wantFlags) {
				t.Errorf("cquery flags %q, want %q", flags, wantFlags)
			}
			name, ok := cqueries[expr]
			if !ok {
				t.Fatalf("no fixture holds cquery %s", expr)
			}
			out := capturedQuery(t, name)
			addHostCommand(out, vetDarwin, darwinVet, strings.HasPrefix(expr, `kind("rule",`))
			return out, nil
		},
	}
}

var runnerlogQueries = map[string]string{
	`tests("//packages/envoy/internal/runnerlog:runnerlog_test")`:                                    "runnerlog-top.json",
	`kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))`: "runnerlog-closure.json",
	`tests("//packages/envoy:go_vet_darwin")`:                                                        "vet-top.json",
	`kind("rule", filter("^//", deps(tests("//packages/envoy:go_vet_darwin"))))`:                     "vet-top.json",
}
var raceQueries = map[string]string{
	`tests("//packages/envoy/internal/runnerlog:runnerlog_test")`:                                    "runnerlog-race-e2e-top.json",
	`kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))`: "runnerlog-race-e2e-closure.json",
}

func runTags(t *testing.T, src sources, args ...string) (string, int) {
	t.Helper()
	var out, errs bytes.Buffer
	code := runWith(args, &out, &errs, src)
	t.Logf("stderr:\n%s", errs.String())
	return out.String(), code
}

func TestTagsPrintsAFileNoTargetCompiles(t *testing.T) {
	root := fixtureRepo(t, map[string]string{drill: neverBuilt})
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	out, code := runTags(t, src, "-root", root)
	if want := drill + "\tcachedrillneverbuilt && !cachedrillneverbuilt\n"; out != want || code != 1 {
		t.Fatalf("printed %q, exit %d; want %q, 1", out, code, want)
	}
}

func TestTagsPrintsNothingWhenEveryFileCompiles(t *testing.T) {
	root := fixtureRepo(t, nil)
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	if out, code := runTags(t, src, "-root", root); out != "" || code != 0 {
		t.Fatalf("printed %q, exit %d; want nothing, 0", out, code)
	}
}

func TestTagsCountsTheDarwinVetAndLeavesOutANamedEntry(t *testing.T) {
	root := fixtureRepo(t, map[string]string{drill: plainTag})
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	if out, code := runTags(t, src, "-root", root); out != "" || code != 0 {
		t.Fatalf("with Darwin vet: %q, exit %d", out, code)
	}
	if out, code := runTags(t, src, "-root", root, "-without", vetDarwin); out != drill+"\tcachedrillneverbuilt\n" || code != 1 {
		t.Fatalf("without Darwin vet: %q, exit %d", out, code)
	}
}

func TestTagsReadsTheTagsAndRaceOfAConfiguration(t *testing.T) {
	root := fixtureRepo(t, map[string]string{runnerlogSource: "//go:build e2e && race\n\npackage runnerlog\n", runnerlogTestSource: "//go:build !race\n\npackage runnerlog\n"})
	src := fixtureSources(t, root, raceConfigurations, raceQueries, []string{"--config=ci", "--config=race", "--config=e2e", "--test_timeout=900"})
	listed := filepath.Join(t.TempDir(), "inventory.tsv")
	out, code := runTags(t, src, "-root", root, "-list", listed)
	if out != runnerlogTestSource+"\t!race\n" || code != 1 {
		t.Fatalf("printed %q, exit %d", out, code)
	}
	raw, err := os.ReadFile(listed)
	if err != nil {
		t.Fatal(err)
	}
	line := runnerlogSource + "\te2e && race\tarm64-race-e2e\t//packages/envoy/internal/runnerlog:runnerlog\tlinux/arm64 tags=e2e race (--config=ci --config=race --config=e2e --test_timeout=900)\n"
	if !strings.Contains(string(raw), line) {
		t.Fatalf("missing %q:\n%s", line, raw)
	}
}

func TestTagsRefusesAHostGoEntryNoConfigurationRequests(t *testing.T) {
	root := fixtureRepo(t, nil)
	src := fixtureSources(t, root, fixtureConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	if out, code := runTags(t, src, "-root", root, "-without", "//packages/envoy:go_vet_nowhere"); code != 2 || out != "" {
		t.Fatalf("printed %q, exit %d; want nothing, 2", out, code)
	}
}

const twoPlatformConfigurations = `{"configurations":[
{"name":"a-arm","architecture":"arm64","job":"shard","command":"test","flags":["--test_timeout=900"],"pattern_sets":[{"from":"arm","patterns":["//packages/envoy:go_vet_darwin"]}]},
{"name":"b-amd64","architecture":"x86-64","job":"shard","command":"test","flags":["--test_timeout=900"],"pattern_sets":[{"from":"amd","patterns":["//packages/envoy:go_vet_darwin"]}]}]}`

func TestTagsTakesAnEntrysPlatformsInSortedOrder(t *testing.T) {
	root := fixtureRepo(t, map[string]string{drill: plainTag})
	src := fixtureSources(t, root, twoPlatformConfigurations, runnerlogQueries, []string{"--config=ci", "--test_timeout=900"})
	listed := filepath.Join(t.TempDir(), "inventory.tsv")
	var platforms []string
	src.hostFiles = func(h hostCompile) ([]string, string, error) {
		platforms = append(platforms, h.Run.GOARCH)
		return []string{filepath.Join(root, drill), filepath.Join(root, runnerlogSource), filepath.Join(root, runnerlogTestSource)}, "host go " + h.Run.GOARCH, nil
	}
	wantLine := drill + "\tcachedrillneverbuilt\tb-amd64\t" + vetDarwin + "\thost go amd64\n"
	for range 20 {
		platforms = nil
		if out, code := runTags(t, src, "-root", root, "-list", listed); code != 0 || out != "" {
			t.Fatalf("printed %q, exit %d", out, code)
		}
		if !slices.Equal(platforms, []string{"amd64", "arm64"}) {
			t.Fatalf("platform order %q", platforms)
		}
		inventory, err := os.ReadFile(listed)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(inventory), wantLine) {
			t.Fatalf("the inventory holds no line %q:\n%s", wantLine, inventory)
		}
	}
}
