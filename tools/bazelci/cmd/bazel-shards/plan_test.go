package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

const testHead = "1111111111111111111111111111111111111111"
const testBase = "2222222222222222222222222222222222222222"

func planFixture(t *testing.T, event string) (*shardPlan, *configurations.File) {
	t.Helper()
	catalog := &configurations.File{Configurations: []configurations.Configuration{{Name: "example", Architecture: "arm64", Execution: "bazel", Command: "test", Flags: []string{"--test_timeout=60"},
		Executor:    configurations.Executor{Workflow: ".github/workflows/work.yaml", Job: "producer", Matrix: []map[string]any{{"leg": 1}, {"leg": 2}, {"leg": 3}}, DeadlineMinutes: 5, Runner: "ubuntu-24.04-arm"},
		PatternSets: []configurations.PatternSet{{From: "caller/unit", Patterns: []string{"//p/..."}}}}}}
	p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: event, mode: "head"}, dependencies{query: func(string) ([]target, error) {
		return []target{{Label: "//p:c_test"}, {Label: "//p:a_test"}, {Label: "//p:b_test"}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return p, catalog
}

func TestPlanListsEveryLabelOnce(t *testing.T) {
	p, _ := planFixture(t, "merge_group")
	var labels []string
	for _, e := range p.Entries {
		for _, g := range e.Groups {
			labels = append(labels, g.Labels...)
		}
	}
	slices.Sort(labels)
	if !reflect.DeepEqual(labels, []string{"//p:a_test", "//p:b_test", "//p:c_test"}) {
		t.Fatalf("population lost or duplicated: %v", labels)
	}
}

func TestPlanDedicatedShardEntries(t *testing.T) {
	p, _ := planFixture(t, "merge_group")
	for i, e := range p.Entries {
		if e.Leg != i+1 || e.Job != "producer" || e.Groups[0].Count != 1 || e.Matrix["leg"] != i+1 {
			t.Fatalf("source identity changed: %+v", e)
		}
	}
	p.Event = "pull_request"
	p.Profile = "pull-request"
	p.Outputs["held_back"] = `{"caller":{"producer":[1,3]}}`
	if err := p.applyPlacement(); err != nil {
		t.Fatal(err)
	}
	if p.Entries[0].Selected || !p.Entries[1].Selected || p.Entries[2].Selected {
		t.Fatal("held physical legs were admitted")
	}
	if got := p.Entries[1].Groups[0].Labels; !reflect.DeepEqual(got, []string{"//p:b_test"}) {
		t.Fatalf("held labels moved into fast sibling: %v", got)
	}
}

func TestPlanQualityRefusesCatalogWithoutMarks(t *testing.T) {
	_, catalog := planFixture(t, "")
	_, err := plan(catalog, planOptions{head: testHead, noBase: true, quality: true, mode: "head"}, dependencies{query: func(string) ([]target, error) { return []target{{Label: "//p:behavior_test"}}, nil }})
	if err == nil {
		t.Fatal("missing actual quality classification passed")
	}
}

func TestPlanWithNoBaseMarksEveryBaseReadingConfiguration(t *testing.T) {
	_, catalog := planFixture(t, "")
	catalog.Configurations[0].Flags = []string{baseFlag}
	p, err := plan(catalog, planOptions{head: testHead, noBase: true, mode: "head"}, dependencies{query: func(string) ([]target, error) {
		return []target{{Label: "//p:a_test"}, {Label: "//p:b_test"}, {Label: "//p:c_test"}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Comparison == nil || p.Comparison.Kind != "none" || p.CIBaseSHA != "" {
		t.Fatal("no-base fact was replaced with a commit")
	}
	for _, e := range p.Entries {
		if !slices.Contains(e.Groups[0].Flags, noBaseFlag) || slices.Contains(e.Groups[0].Flags, baseFlag) {
			t.Fatal("group lost explicit no-base fact")
		}
	}
}

func savedPlan(t *testing.T) (string, *shardPlan) {
	t.Helper()
	p, _ := planFixture(t, "merge_group")
	path := filepath.Join(t.TempDir(), "configured-plan.json")
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	return path, p
}

func TestPlanRefusesMissingMalformedAndTruncatedPlan(t *testing.T) {
	t.Setenv("GITHUB_RUN_ID", "42")
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	root, base, head := plannedRepository(t, map[string]string{"input": "base"}, map[string]string{"input": "head"})
	_, catalog := planFixture(t, "workflow_dispatch")
	catalog.Configurations[0].Scopes = []string{"formal-models-deep"}
	p, err := plan(catalog, planOptions{head: head, event: "workflow_dispatch", mode: "head", deep: true}, dependencies{query: func(string) ([]target, error) {
		return []target{{Label: "//p:a_test"}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "configured-plan.json")
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	args := []string{"--plan", path, "--root", root, "--workflow", ".github/workflows/work.yaml", "--source", "caller/unit", "--leg", "2"}
	keep := filepath.Join(t.TempDir(), "evidence")
	runArgs := append(slices.Clone(args), "--keep", keep, "--bazel", filepath.Join(keep, "absent-bazel"), "--verdict-reader", filepath.Join(keep, "absent-reader"))
	assertRefused := func(t *testing.T) {
		t.Helper()
		if _, err := readPlan(path); err == nil {
			t.Error("invalid plan passed the reader")
		}
		var out, diagnostics bytes.Buffer
		if code := runList(args, &out, &diagnostics); code != 1 || out.Len() != 0 {
			t.Errorf("invalid plan list returned %d with output %q: %s", code, out.String(), diagnostics.String())
		}
		out.Reset()
		diagnostics.Reset()
		if code := runRun(runArgs, &out, &diagnostics); code != statusIncomplete {
			t.Errorf("invalid plan run returned %d: %s", code, diagnostics.String())
		}
		if _, err := os.Stat(keep); !os.IsNotExist(err) {
			t.Errorf("invalid plan started execution: %v", err)
		}
	}
	if _, err := readPlan(path); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	if code := runList(args, &out, &diagnostics); code != 0 {
		t.Fatalf("valid unselected leg list returned %d: %s", code, diagnostics.String())
	}
	var listed struct {
		Selected  bool     `json:"selected"`
		Labels    []string `json:"labels"`
		Selection string   `json:"selection"`
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Selected || len(listed.Labels) != 0 || len(listed.Selection) != 64 {
		t.Fatalf("valid unselected leg list = %+v", listed)
	}
	if code := runRun(runArgs, &out, &diagnostics); code != 0 {
		t.Fatalf("valid unselected leg run returned %d: %s", code, diagnostics.String())
	}
	if _, err := os.Stat(keep); !os.IsNotExist(err) {
		t.Fatalf("valid unselected leg started execution: %v", err)
	}
	baseline, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []struct {
		name   string
		mutate func(*shardPlan)
	}{
		{"empty entries", func(p *shardPlan) {
			p.Entries = []entry{}
			p.Requested = map[string]map[string][]int{}
			p.Outputs["bazel_units"], p.Outputs["raw_bazel_units"] = "{}", "{}"
			p.Outputs["caller"] = "false"
		}},
		{"wrong no-history scope", func(p *shardPlan) { p.Scope = "dispatch-two-builds" }},
		{"wrong no-history event", func(p *shardPlan) { p.Event, p.Profile = "pull_request", "pull-request" }},
		{"unexpected comparison base", func(p *shardPlan) { p.CIBaseSHA = base }},
		{"unexpected comparison commit", func(p *shardPlan) { p.Comparison.Commit = &base }},
	} {
		t.Run(fault.name, func(t *testing.T) {
			var broken shardPlan
			if err := json.Unmarshal(baseline, &broken); err != nil {
				t.Fatal(err)
			}
			fault.mutate(&broken)
			body, err := json.Marshal(broken)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, body, 0o644); err != nil {
				t.Fatal(err)
			}
			assertRefused(t)
		})
	}
	for _, fault := range []struct{ name, body string }{
		{"empty JSON", ""},
		{"truncated JSON", "{"},
		{"incomplete JSON", `{"schema":1}`},
		{"trailing JSON", `{"schema":1} {}`},
	} {
		t.Run(fault.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(fault.body), 0o644); err != nil {
				t.Fatal(err)
			}
			assertRefused(t)
		})
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	assertRefused(t)
}

func TestPlanRefusesMissingGroupAndChangedLabels(t *testing.T) {
	for _, fault := range []string{"group", "labels"} {
		t.Run(fault, func(t *testing.T) {
			path, p := savedPlan(t)
			if fault == "group" {
				p.Entries = p.Entries[1:]
				raw, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				labels := filepath.Join(filepath.Dir(path), p.Entries[0].Groups[0].LabelsFile)
				if err := os.Chmod(labels, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(labels, []byte("//p:different_test\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := readPlan(path); err == nil {
				t.Fatal("missing group or changed requested labels passed")
			}
		})
	}
}

func TestPlanImmutableLabelFiles(t *testing.T) {
	path, p := savedPlan(t)
	if err := writePlan(path, p); err == nil {
		t.Fatal("existing plan was overwritten")
	}
	for _, e := range p.Entries {
		for _, g := range e.Groups {
			if strings.Contains(g.LabelsFile, "..") || g.LabelsSHA256 == "" {
				t.Fatal("labels are not bound to the plan")
			}
		}
	}
}

func TestPlanOutputNamesMatchRouterCallers(t *testing.T) {
	if got := callerOutput("daemon-go"); got != "daemon_go_tests" {
		t.Fatalf("daemon-go output=%q", got)
	}
	if got := callerOutput("tool-fallback-arm"); got != "tool_fallback" {
		t.Fatalf("tool-fallback-arm output=%q", got)
	}
	if got := callerOutput("envoy-client"); got != "envoy_client" {
		t.Fatalf("envoy-client output=%q", got)
	}
}

func TestPlanAdmitsPullRequestProfileOnScheduleOnly(t *testing.T) {
	catalog := &configurations.File{Configurations: []configurations.Configuration{{
		Name: "dispatch-browser-pr-shard", Architecture: "x86-64", Execution: "bazel", Command: "test",
		Profile: "pull-request",
		Executor: configurations.Executor{
			Workflow: ".github/workflows/dispatch-browser.yaml", Job: "shard",
			Matrix: []map[string]any{{"shard": 1}}, DeadlineMinutes: 56, Runner: "ubuntu-24.04",
		},
		PatternSets: []configurations.PatternSet{{From: "dispatch-browser-pr/shard", Patterns: []string{"//p:pr_test"}}},
	}}}
	query := func(string) ([]target, error) { return []target{{Label: "//p:pr_test"}}, nil }
	for _, tc := range []struct {
		event string
		want  string
	}{
		{event: "pull_request", want: "true"},
		{event: "schedule", want: "true"},
		{event: "merge_group", want: "false"},
		{event: "workflow_dispatch", want: "false"},
	} {
		p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: tc.event, mode: "head"}, dependencies{query: query})
		if err != nil {
			t.Fatalf("%s: %v", tc.event, err)
		}
		if got := p.Outputs["dispatch_browser_pr"]; got != tc.want {
			t.Fatalf("%s: dispatch_browser_pr=%q, want %q", tc.event, got, tc.want)
		}
		if got, want := p.Entries[0].Selected, tc.want == "true"; got != want {
			t.Fatalf("%s: entry selected=%v, want %v", tc.event, got, want)
		}
	}
}

func TestPlanPlacementFailurePublishesValidFullManifestAndFailsVerdict(t *testing.T) {
	p, _ := planFixture(t, "merge_group")
	p.PlacementError = "malformed policy"
	p.Outputs["planner_failed"] = "true"
	p.Outputs["held_back"] = ""
	p.Outputs["pull_request_legs"] = ""
	path := filepath.Join(t.TempDir(), "configured-plan.json")
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	loaded, err := readPlan(path)
	if err != nil {
		t.Fatalf("valid full manifest with placement error was rejected: %v", err)
	}
	if !loaded.SelectionComplete || loaded.Outputs["planner_failed"] != "true" || loaded.PlacementError == "" {
		t.Fatalf("placement failure metadata lost: %+v", loaded)
	}
	loaded.Outputs["planner_failed"] = "false"
	raw, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readPlan(path); err == nil {
		t.Fatal("inconsistent planner_failed=false with placement_error passed")
	}
}

func TestChangedWorkflowsUsesOnlyReusableJobCalls(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"child":        "jobs:\n  tests:\n    steps:\n      - run: echo child\n",
		"caller":       "jobs:\n  call:\n    uses: './.github/workflows/child.yaml'\n",
		"transitive":   "jobs:\n  call: {uses: ./.github/workflows/caller.yaml}\n",
		"comment-only": "jobs:\n  tests:\n    # uses: ./.github/workflows/child.yaml\n    steps:\n      - run: 'echo uses: ./.github/workflows/child.yaml'\n",
		"unrelated":    "jobs:\n  tests:\n    steps:\n      - run: echo unrelated\n",
		"ci":           "jobs:\n  caller:\n    uses: ./.github/workflows/transitive.yaml\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, name+".yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n[ \"$1\" = -C ] && [ \"$3\" = diff ] || exit 2\nprintf '%s\\n' \"$CHANGED_WORKFLOW\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, catalog := planFixture(t, "pull_request")
	configuration := catalog.Configurations[0]
	catalog.Configurations = nil
	for _, name := range []string{"child", "caller", "transitive", "comment-only", "unrelated"} {
		c := configuration
		c.Name = name
		c.Executor.Workflow = ".github/workflows/" + name + ".yaml"
		c.PatternSets = []configurations.PatternSet{{From: name + "/unit", Patterns: []string{"//p/..."}}}
		catalog.Configurations = append(catalog.Configurations, c)
	}
	for _, tc := range []struct {
		name, path string
		want       map[string]bool
	}{
		{"reusable", ".github/workflows/child.yaml", map[string]bool{
			".github/workflows/child.yaml":      true,
			".github/workflows/caller.yaml":     true,
			".github/workflows/transitive.yaml": true,
		}},
		{"router", ".github/workflows/ci.yaml", map[string]bool{".github/workflows/ci.yaml": true}},
		{"unchanged", "", map[string]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CHANGED_WORKFLOW", tc.path)
			changed, err := changedWorkflows(root, testBase, testHead)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(changed, tc.want) {
				t.Fatalf("workflow caller closure = %v, want %v", changed, tc.want)
			}
			p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "pull_request", mode: "head", reached: map[string]bool{}, changedWorkflows: changed}, dependencies{
				query: func(string) ([]target, error) {
					return []target{{Label: "//p:a_test"}, {Label: "//p:b_test"}, {Label: "//p:c_test"}}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range p.Entries {
				want := changed[".github/workflows/ci.yaml"] || changed[e.Workflow]
				if e.Selected != want {
					t.Fatalf("%s selected = %v, want %v", e.Entry, e.Selected, want)
				}
			}
		})
	}
}

func TestImpactedTargetsExpungesOnlyOwnedBaseWorktree(t *testing.T) {
	for _, fail := range []string{"false", "true"} {
		t.Run("diff-failure="+fail, func(t *testing.T) {
			root, scratch := t.TempDir(), t.TempDir()
			worktree := filepath.Join(scratch, "base")
			if err := os.Mkdir(worktree, 0o755); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(root, "bin")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{
				"git": `#!/bin/sh
[ "$1" = -C ] || exit 2
shift 2
case "$1 $2" in
  "rev-parse --verify") printf '%s\n' "$PLANNED_HEAD" ;;
  "worktree add") ;;
  "worktree remove") printf 'remove\t%s\n' "$4" >> "$COMMAND_LOG" ;;
  *) exit 2 ;;
esac
`,
				"bazel": "#!/bin/sh\nprintf 'bazel\\t%s\\t%s\\n' \"$PWD\" \"$*\" >> \"$COMMAND_LOG\"\n",
				"bazel-diff": `#!/bin/sh
[ "$DIFF_FAIL" != true ] || exit 1
case "$1" in
  generate-hashes) ;;
  get-impacted-targets)
    while [ "$1" != --output ]; do shift; done
    printf '%s\n' '//p:a_test' > "$2"
    ;;
  *) exit 2 ;;
esac
`,
			} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			trace := filepath.Join(scratch, "commands")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("BAZEL_DIFF", filepath.Join(bin, "bazel-diff"))
			t.Setenv("PLANNED_HEAD", testHead)
			t.Setenv("DIFF_FAIL", fail)
			t.Setenv("COMMAND_LOG", trace)
			labels, err := impactedTargets(root, filepath.Join(bin, "bazel"), scratch, testBase, testHead, io.Discard)
			if (err != nil) != (fail == "true") {
				t.Fatalf("impactedTargets error = %v", err)
			}
			if fail == "false" && !reflect.DeepEqual(labels, map[string]bool{"//p:a_test": true}) {
				t.Fatalf("impacted targets = %v", labels)
			}
			body, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			want := "bazel\t" + worktree + "\tclean --expunge\nremove\t" + worktree + "\n"
			if string(body) != want {
				t.Fatalf("owned-base cleanup = %q, want %q", body, want)
			}
		})
	}
}

func TestPlanPositivePRReachPreservesSourceLegsAndOutputs(t *testing.T) {
	_, fixture := planFixture(t, "pull_request")
	source := fixture.Configurations[0]
	source.Name = "suite"
	source.PatternSets = []configurations.PatternSet{{From: "shared/suite", Patterns: []string{"//p/..."}}}
	sibling := source
	sibling.Name = "sibling"
	sibling.Executor.Matrix = []map[string]any{{"leg": 1}}
	sibling.PatternSets = []configurations.PatternSet{{From: "shared/sibling", Patterns: []string{"//sibling/..."}}}
	other := sibling
	other.Name = "other"
	other.PatternSets = []configurations.PatternSet{{From: "other/other", Patterns: []string{"//other/..."}}}
	build := sibling
	build.Name = "binary"
	build.Command = "build"
	build.PatternSets = []configurations.PatternSet{{From: "builds/binary", Patterns: []string{"//bin:app"}}}
	catalog := &configurations.File{Configurations: []configurations.Configuration{source, sibling, other, build}}
	query := func(expression string) ([]target, error) {
		switch expression {
		case source.Expression():
			return []target{{Label: "//p:f_test"}, {Label: "//p:b_test"}, {Label: "//p:a_test"},
				{Label: "//p:e_test"}, {Label: "//p:c_test"}, {Label: "//p:b_test"}, {Label: "//p:d_test"}}, nil
		case sibling.Expression():
			return []target{{Label: "//sibling:a_test"}}, nil
		case other.Expression():
			return []target{{Label: "//other:a_test"}}, nil
		case build.Expression():
			return []target{{Label: "//bin:app"}}, nil
		default:
			t.Fatalf("unexpected catalog expression %s", expression)
			return nil, nil
		}
	}
	for _, tc := range []struct {
		name       string
		reached    []string
		held       string
		population map[string][]string
		outputs    [3]string
	}{
		{
			name:       "positive leaf stays on its original third leg",
			reached:    []string{"//p:e_test"},
			population: map[string][]string{"suite-3": {"//p:e_test"}},
			outputs:    [3]string{"true", "false", "false"},
		},
		{
			name:       "test and build reach admit only their own units",
			reached:    []string{"//p:b_test", "//bin:app"},
			population: map[string][]string{"suite-1": {"//p:b_test"}, "binary-1": {"//bin:app"}},
			outputs:    [3]string{"true", "false", "true"},
		},
		{
			name:    "unit steps invalidate the whole unit but not its sibling",
			reached: []string{"//.github/ci/jobs:suite_steps"},
			population: map[string][]string{
				"suite-1": {"//p:a_test", "//p:b_test"},
				"suite-2": {"//p:c_test", "//p:d_test"},
				"suite-3": {"//p:e_test", "//p:f_test"},
			},
			outputs: [3]string{"true", "false", "false"},
		},
		{
			name:    "caller steps invalidate all its units but not another caller",
			reached: []string{"//.github/ci/jobs:shared_steps"},
			population: map[string][]string{
				"suite-1":   {"//p:a_test", "//p:b_test"},
				"suite-2":   {"//p:c_test", "//p:d_test"},
				"suite-3":   {"//p:e_test", "//p:f_test"},
				"sibling-1": {"//sibling:a_test"},
			},
			outputs: [3]string{"true", "false", "false"},
		},
		{
			name:       "withheld reached labels never move into the fast second leg",
			reached:    []string{"//p:b_test", "//p:c_test", "//p:f_test"},
			held:       `{"shared":{"producer":[1,3]}}`,
			population: map[string][]string{"suite-2": {"//p:c_test"}},
			outputs:    [3]string{"true", "false", "false"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reached := map[string]bool{}
			for _, label := range tc.reached {
				reached[label] = true
			}
			p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "pull_request", mode: "head", reached: reached}, dependencies{query: query})
			if err != nil {
				t.Fatal(err)
			}
			if tc.held != "" {
				p.Outputs["held_back"] = tc.held
				if err := p.applyPlacement(); err != nil {
					t.Fatal(err)
				}
			}
			population := map[string][]string{}
			for _, e := range p.Entries {
				if e.Selected {
					population[e.Entry] = e.Groups[0].Labels
				}
			}
			if !reflect.DeepEqual(population, tc.population) {
				t.Fatalf("selected population = %v, want %v", population, tc.population)
			}
			if got := [3]string{p.Outputs["shared"], p.Outputs["other"], p.Outputs["builds"]}; got != tc.outputs {
				t.Fatalf("caller outputs = %v, want %v", got, tc.outputs)
			}
			var units map[string]map[string][]int
			if err := json.Unmarshal([]byte(p.Outputs["bazel_units"]), &units); err != nil {
				t.Fatal(err)
			}
			_, wantSibling := tc.population["sibling-1"]
			if _, admitted := units["shared"]["sibling"]; admitted != wantSibling {
				t.Fatalf("unreached sibling admission changed: %v", units)
			}
			if _, admitted := units["other"]; admitted {
				t.Fatalf("unreached caller was admitted: %v", units)
			}
		})
	}
}

func TestDispatchScopeAndNativeDeepPlan(t *testing.T) {
	for _, tc := range []struct {
		name, event, payload, only string
		deep, refused              bool
	}{
		{"ordinary branch", "workflow_dispatch", `{"inputs":{}}`, "", false, false},
		{"two builds", "workflow_dispatch", `{"inputs":{"two-builds-previous":"v1"}}`, "dispatch-two-builds", false, false},
		{"empty previous", "workflow_dispatch", `{"inputs":{"two-builds-previous":""}}`, "", false, false},
		{"deep boolean", "workflow_dispatch", `{"inputs":{"formal-models-deep":true}}`, "", true, false},
		{"deep string", "workflow_dispatch", `{"inputs":{"formal-models-deep":"true"}}`, "", true, false},
		{"not deep", "workflow_dispatch", `{"inputs":{"formal-models-deep":false}}`, "", false, false},
		{"mutually exclusive", "workflow_dispatch", `{"inputs":{"formal-models-deep":true,"two-builds-previous":"v1"}}`, "", false, true},
		{"invalid deep", "workflow_dispatch", `{"inputs":{"formal-models-deep":"yes"}}`, "", false, true},
		{"retired label mode", "workflow_dispatch", `{"inputs":{"as-pull-request-labels":"[]"}}`, "", false, true},
		{"malformed payload", "workflow_dispatch", `{`, "", false, true},
		{"schedule has no dispatch scope", "schedule", `{`, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := filepath.Join(t.TempDir(), "event.json")
			if err := os.WriteFile(payload, []byte(tc.payload), 0o644); err != nil {
				t.Fatal(err)
			}
			only, deep, err := eventScope(tc.event, payload)
			if (err != nil) != tc.refused {
				t.Fatalf("eventScope error = %v, refused=%v", err, tc.refused)
			}
			if tc.refused {
				return
			}
			if only != tc.only || deep != tc.deep {
				t.Fatalf("scope = %q/%v, want %q/%v", only, deep, tc.only, tc.deep)
			}
			_, catalog := planFixture(t, "merge_group")
			two := catalog.Configurations[0]
			two.Name = "two-builds"
			two.PatternSets = []configurations.PatternSet{{From: "dispatch-two-builds/dispatch-two-builds-go", Patterns: []string{"//two:test"}}}
			catalog.Configurations = append(catalog.Configurations, two)
			for _, prerequisite := range []struct {
				name, source string
				scopes       []string
			}{
				{"lint", "lint/lint-checks", []string{"dispatch-two-builds", "formal-models-deep"}},
				{"public-names", "lint/private-names", []string{"dispatch-two-builds", "formal-models-deep"}},
				{"manifest", "formal-models/validate-manifest", []string{"formal-models-deep"}},
			} {
				c := two
				c.Name = prerequisite.name
				c.Required = prerequisite.name != "manifest"
				c.Scopes = prerequisite.scopes
				c.Executor.Matrix = []map[string]any{{}}
				c.PatternSets = []configurations.PatternSet{{From: prerequisite.source, Patterns: []string{"//" + c.Name + ":test"}}}
				catalog.Configurations = append(catalog.Configurations, c)
			}
			base := testBase
			if deep {
				base = ""
			}
			p, err := plan(catalog, planOptions{head: testHead, base: base, event: tc.event, mode: "head", only: only, deep: deep}, dependencies{query: func(string) ([]target, error) {
				return []target{{Label: "//p:test"}}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			if deep {
				want := map[string][]string{"lint-1": {"//p:test"}, "public-names-1": {"//p:test"}, "manifest-1": {"//p:test"}}
				if !reflect.DeepEqual(selectedPopulation(p), want) || p.Comparison == nil || p.Comparison.Kind != "not-required" || p.Scope != "formal-models-deep" {
					t.Fatalf("deep dispatch lost prerequisites or acquired filtered workloads: %+v", p)
				}
			} else if only != "" {
				if len(p.Requested) != 2 || len(p.Requested["dispatch-two-builds"]) != 1 || len(p.Requested["lint"]) != 2 || p.Outputs["caller"] != "false" || p.Outputs["dispatch_two_builds_go"] != "true" {
					t.Fatalf("two-build-only scope leaked another caller: %+v", p)
				}
			} else if p.Outputs["caller"] != "true" || p.Outputs["dispatch_two_builds_go"] != "true" {
				t.Fatalf("ordinary full dispatch lost eligible populations: %+v", p)
			}
		})
	}
}

func TestPlanNativeBrowserAndImageReachIsolation(t *testing.T) {
	_, fixture := planFixture(t, "pull_request")
	catalog := &configurations.File{}
	populations := map[string]string{
		"dispatch-browser-pr":       "//packages/dispatch:e2e_ask_card",
		"browser-image":             "//:browser_image",
		"pgvector-textsearch-image": "//:pgvector_textsearch_image",
	}
	for _, caller := range []string{"dispatch-browser-pr", "browser-image", "pgvector-textsearch-image"} {
		c := fixture.Configurations[0]
		c.Name = caller
		c.Execution = "native"
		c.Executor.Matrix = []map[string]any{{}}
		unit := caller
		if caller == "dispatch-browser-pr" {
			unit, c.Profile = "ask-card", "pull-request"
		}
		c.PatternSets = []configurations.PatternSet{{From: caller + "/" + unit, Patterns: []string{populations[caller], "//.github/ci/jobs:" + caller + "_steps"}}}
		catalog.Configurations = append(catalog.Configurations, c)
	}
	query := func(expression string) ([]target, error) {
		for _, c := range catalog.Configurations {
			if expression == c.Expression() {
				return []target{{Label: populations[c.Name]}, {Label: "//.github/ci/jobs:" + c.Name + "_steps"}}, nil
			}
		}
		t.Fatalf("unexpected image/browser query %s", expression)
		return nil, nil
	}
	for _, tc := range []struct {
		name    string
		reached []string
		want    []string
	}{
		{"unrelated PR", nil, nil},
		{"ask card leaf", []string{"//packages/dispatch:e2e_ask_card"}, []string{"dispatch-browser-pr"}},
		{"browser image leaf", []string{"//:browser_image"}, []string{"browser-image"}},
		{"pgvector image leaf", []string{"//:pgvector_textsearch_image"}, []string{"pgvector-textsearch-image"}},
		{"preview steps", []string{"//.github/ci/jobs:dispatch-browser-pr_steps"}, []string{"dispatch-browser-pr"}},
		{"browser steps", []string{"//.github/ci/jobs:browser-image_steps"}, []string{"browser-image"}},
		{"pgvector steps", []string{"//.github/ci/jobs:pgvector-textsearch-image_steps"}, []string{"pgvector-textsearch-image"}},
		{"shared image setup", []string{"//.github/ci/jobs:browser-image_steps", "//.github/ci/jobs:pgvector-textsearch-image_steps"}, []string{"browser-image", "pgvector-textsearch-image"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reached := map[string]bool{}
			for _, label := range tc.reached {
				reached[label] = true
			}
			p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "pull_request", mode: "head", reached: reached}, dependencies{query: query})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range p.Entries {
				want := slices.Contains(tc.want, e.Caller)
				wantOutput := "false"
				if want {
					wantOutput = "true"
				}
				if e.Selected != want || p.Outputs[callerOutput(e.Caller)] != wantOutput {
					t.Fatalf("%s: selected=%v outputs=%v, wanted callers %v", e.Entry, e.Selected, p.Outputs, tc.want)
				}
				if want {
					wantLabels := []string{populations[e.Caller]}
					if reached["//.github/ci/jobs:"+e.Caller+"_steps"] {
						wantLabels = []string{"//.github/ci/jobs:" + e.Caller + "_steps", populations[e.Caller]}
						slices.Sort(wantLabels)
					}
					if !reflect.DeepEqual(e.Groups[0].Labels, wantLabels) {
						t.Fatalf("%s: selected labels %v, want %v", e.Entry, e.Groups[0].Labels, wantLabels)
					}
				}
			}
		})
	}
}

// plannedRepository commits base, then head over it, in a new git repository and returns its root
// and both commits.
func plannedRepository(t *testing.T, base, head map[string]string) (string, string, string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	if _, err := gitOutput(root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	var commits []string
	for _, files := range []map[string]string{base, head} {
		for name, body := range files {
			path := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := gitOutput(root, "add", "-A"); err != nil {
			t.Fatal(err)
		}
		if _, err := gitOutput(root, "-c", "user.name=planner", "-c", "user.email=planner@example.invalid", "commit", "-q", "-m", "commit"); err != nil {
			t.Fatal(err)
		}
		commit, err := gitOutput(root, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		commits = append(commits, commit)
	}
	return root, commits[0], commits[1]
}

// runPlanFor runs the plan command on planFixture's catalog, with the ci.yaml and executor
// workflow it names, for event at root's HEAD against base, and returns the saved plan. Bazel is
// a no-op executable; d's unset query and placement return the fixture's labels and keep the
// plan's own admission.
func runPlanFor(t *testing.T, root, base, event string, d dependencies) *shardPlan {
	t.Helper()
	_, catalog := planFixture(t, "merge_group")
	raw, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]string{
		"configurations.json":         string(raw),
		".github/workflows/ci.yaml":   "jobs:\n  caller:\n    uses: ./.github/workflows/work.yaml\n",
		".github/workflows/work.yaml": "jobs:\n  producer:\n    runs-on: ubuntu-24.04-arm\n    timeout-minutes: 5\n    strategy:\n      matrix:\n        leg: [1, 2, 3]\n    env:\n      CONFIGURED_GROUP: caller/unit\n",
		"event.json":                  `{"inputs":{}}`,
		"bazel":                       "#!/bin/sh\nexit 0\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if d.query == nil {
		d.query = func(string) ([]target, error) {
			return []target{{Label: "//p:c_test"}, {Label: "//p:a_test"}, {Label: "//p:b_test"}}, nil
		}
	}
	if d.placement == nil {
		d.placement = func(outputs map[string]string) (map[string]string, error) { return outputs, nil }
	}
	out := filepath.Join(dir, "plan", "configured-plan.json")
	var stdout, stderr bytes.Buffer
	if code := runPlan([]string{
		"--configurations", filepath.Join(dir, "configurations.json"), "--workflow", filepath.Join(dir, ".github/workflows/ci.yaml"),
		"--out", out, "--root", root, "--registry-mode", "head", "--base", base,
		"--event-name", event, "--event-path", filepath.Join(dir, "event.json"), "--bazel", filepath.Join(dir, "bazel"),
	}, &stdout, &stderr, d); code != 0 {
		t.Fatalf("plan exited %d: %s", code, stderr.String())
	}
	p, err := readPlan(out)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func selectedPopulation(p *shardPlan) map[string][]string {
	population := map[string][]string{}
	for _, e := range p.Entries {
		if e.Selected {
			population[e.Entry] = e.Groups[0].Labels
		}
	}
	return population
}

var fullPopulation = map[string][]string{"example-1": {"//p:a_test"}, "example-2": {"//p:b_test"}, "example-3": {"//p:c_test"}}

func TestRunPlanReachesOnlyOnPullRequests(t *testing.T) {
	root, base, head := plannedRepository(t,
		map[string]string{"MODULE.bazel": "module(name = \"planned\")\n", ".bazelversion": "8.0.0\n"},
		map[string]string{"p/BUILD.bazel": "\n"})
	for _, event := range []string{"pull_request", "merge_group", "schedule", "workflow_dispatch"} {
		t.Run(event, func(t *testing.T) {
			var calls [][2]string
			p := runPlanFor(t, root, base, event, dependencies{reach: func(base, head string) (map[string]bool, error) {
				calls = append(calls, [2]string{base, head})
				return map[string]bool{"//p:b_test": true}, nil
			}})
			wantCalls, wantPopulation := [][2]string(nil), fullPopulation
			if event == "pull_request" {
				wantCalls, wantPopulation = [][2]string{{base, head}}, map[string][]string{"example-2": {"//p:b_test"}}
			}
			if !reflect.DeepEqual(calls, wantCalls) {
				t.Fatalf("reach calls = %v, want %v", calls, wantCalls)
			}
			if got := selectedPopulation(p); !reflect.DeepEqual(got, wantPopulation) {
				t.Fatalf("selected population = %v, want %v", got, wantPopulation)
			}
		})
	}
}

func TestRunPlanSkipsBazelDiffForAnIncompatibleBase(t *testing.T) {
	module := "module(name = \"planned\")\n"
	for _, tc := range []struct {
		name       string
		base, head map[string]string
		diff       bool
	}{
		{"base without MODULE.bazel", map[string]string{".bazelversion": "8.0.0\n"}, map[string]string{"MODULE.bazel": module}, false},
		{"base with another Bazel version", map[string]string{"MODULE.bazel": module, ".bazelversion": "7.4.0\n"}, map[string]string{".bazelversion": "8.0.0\n"}, false},
		{"compatible base", map[string]string{"MODULE.bazel": module, ".bazelversion": "8.0.0\n"}, map[string]string{"p/BUILD.bazel": "\n"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base, _ := plannedRepository(t, tc.base, tc.head)
			dir := t.TempDir()
			calls, diff := filepath.Join(dir, "bazel-diff-calls"), filepath.Join(dir, "bazel-diff")
			body := `#!/bin/sh
printf '%s\n' "$1" >> "$DIFF_CALLS"
if [ "$1" = get-impacted-targets ]; then
  while [ "$1" != --output ]; do shift; done
  printf '%s\n' '//p:a_test' > "$2"
fi
`
			if err := os.WriteFile(diff, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BAZEL_DIFF", diff)
			t.Setenv("DIFF_CALLS", calls)
			p := runPlanFor(t, root, base, "pull_request", dependencies{})
			_, err := os.Stat(calls)
			if invoked := err == nil; invoked != tc.diff {
				t.Fatalf("bazel-diff invoked = %v, want %v", invoked, tc.diff)
			}
			want := fullPopulation
			if tc.diff {
				want = map[string][]string{"example-1": {"//p:a_test"}}
			}
			if got := selectedPopulation(p); !reflect.DeepEqual(got, want) {
				t.Fatalf("selected population = %v, want %v", got, want)
			}
		})
	}
}

func prerequisiteCatalog(t *testing.T) (*configurations.File, dependencies) {
	t.Helper()
	root := "../../../.."
	catalog, err := configurations.Read(filepath.Join(root, ".github/ci/configurations.json"), filepath.Join(root, ".github/workflows/ci.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"lint-checks", "lint-private-names", "formal-models", "formal-models-validate-manifest", "test-go-work-sum", "dispatch-two-builds-browser"}
	catalog.Configurations = slices.DeleteFunc(catalog.Configurations, func(c configurations.Configuration) bool { return !slices.Contains(names, c.Name) })
	if len(catalog.Configurations) != len(names) {
		t.Fatal("required catalog fixture population is missing")
	}
	return catalog, dependencies{query: func(expression string) ([]target, error) {
		for _, c := range catalog.Configurations {
			if expression != c.Expression() {
				continue
			}
			if c.Name == "lint-checks" {
				return []target{{Label: "//.github/scripts:check_bun_version", Quality: true}}, nil
			}
			var targets []target
			for _, set := range c.PatternSets {
				for _, label := range set.Patterns {
					targets = append(targets, target{Label: label, Quality: true})
				}
			}
			return targets, nil
		}
		t.Fatalf("query outside the catalog: %s", expression)
		return nil, nil
	}}
}

func applyCatalogPlacement(t *testing.T, p *shardPlan) {
	t.Helper()
	raw, err := os.ReadFile("../../../../.github/ci/pull-request-held-back.json")
	if err != nil {
		t.Fatal(err)
	}
	p.Outputs["held_back"] = string(raw)
	if err := p.applyPlacement(); err != nil {
		t.Fatal(err)
	}
}

func TestPlanCatalogRequiredPrerequisites(t *testing.T) {
	t.Setenv("GITHUB_RUN_ID", "")
	t.Setenv("GITHUB_RUN_ATTEMPT", "")
	catalog, d := prerequisiteCatalog(t)
	for _, tc := range []struct {
		name, event, only, base string
		deep, quality           bool
		reached                 map[string]bool
		want                    map[string][]string
	}{
		{
			name: "deep", event: "workflow_dispatch", deep: true,
			want: map[string][]string{
				"lint-checks-1":                     {"//.github/scripts:check_bun_version"},
				"lint-private-names-1":              {"//.github/scripts:check_private_names_public"},
				"formal-models-validate-manifest-1": {"//tools/models/cmd/models:validate_manifest"},
			},
		},
		{
			name: "deep with an actual supplied base", event: "workflow_dispatch", deep: true, base: testBase,
			want: map[string][]string{
				"lint-checks-1":                     {"//.github/scripts:check_bun_version"},
				"lint-private-names-1":              {"//.github/scripts:check_private_names_public"},
				"formal-models-validate-manifest-1": {"//tools/models/cmd/models:validate_manifest"},
			},
		},
		{
			name: "two builds", event: "workflow_dispatch", only: "dispatch-two-builds", base: testBase,
			want: map[string][]string{
				"lint-checks-1":                 {"//.github/scripts:check_bun_version"},
				"lint-private-names-1":          {"//.github/scripts:check_private_names_public"},
				"dispatch-two-builds-browser-1": {"//packages/dispatch:e2e_cross_build_first_rollout", "//packages/dispatch:e2e_cross_build_previous"},
			},
		},
		{
			name: "unrelated PR reach", event: "pull_request", base: testBase, reached: map[string]bool{"//unrelated:target": true},
			want: map[string][]string{
				"lint-private-names-1": {"//.github/scripts:check_private_names_public"},
				"test-go-work-sum-1":   {"//.github/scripts:check_go_work_sum"},
			},
		},
		{
			name: "local required prerequisites retain PR reach", quality: true, base: testBase, reached: map[string]bool{"//unrelated:target": true},
			want: map[string][]string{
				"lint-private-names-1": {"//.github/scripts:check_private_names_public"},
				"test-go-work-sum-1":   {"//.github/scripts:check_go_work_sum"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := plan(catalog, planOptions{head: testHead, base: tc.base, event: tc.event, mode: "head", only: tc.only, deep: tc.deep, quality: tc.quality, reached: tc.reached}, d)
			if err != nil {
				t.Fatal(err)
			}
			if tc.event == "pull_request" || tc.quality {
				applyCatalogPlacement(t, p)
			}
			if got := selectedPopulation(p); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("selected labels = %v, want %v", got, tc.want)
			}
			path := filepath.Join(t.TempDir(), "configured-plan.json")
			if err := writePlan(path, p); err != nil {
				t.Fatal(err)
			}
			loaded, err := readPlan(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := selectedPopulation(loaded); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("digest-bound labels = %v, want %v", got, tc.want)
			}
			if loaded.CIBaseSHA != tc.base || loaded.Event != tc.event || loaded.RegistryMode != "head" {
				t.Fatalf("comparison provenance changed: %+v", loaded)
			}
		})
	}
}

func TestRunPlanRequiredQueryFailurePublishesNoUsablePlan(t *testing.T) {
	root, base, _ := plannedRepository(t, map[string]string{"input": "base"}, map[string]string{"input": "head"})
	directory := t.TempDir()
	event := filepath.Join(directory, "event.json")
	if err := os.WriteFile(event, []byte(`{"inputs":{"formal-models-deep":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "configured-plan.json")
	checkout := "../../../.."
	var stdout, stderr bytes.Buffer
	code := runPlan([]string{
		"--root", root, "--base", base, "--registry-mode", "head", "--event-name", "workflow_dispatch", "--event-path", event,
		"--configurations", filepath.Join(checkout, ".github/ci/configurations.json"),
		"--workflow", filepath.Join(checkout, ".github/workflows/ci.yaml"), "--out", path,
	}, &stdout, &stderr, dependencies{query: func(string) ([]target, error) { return nil, io.ErrUnexpectedEOF }})
	if code != 1 {
		t.Fatalf("failed required enumeration exited %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("failed enumeration published a usable plan: %v", err)
	}
	if _, err := readPlan(path); err == nil {
		t.Fatal("failed planning became an empty successful manifest")
	}
}

func TestPlanGraphAuditsRemainWholeBeforePlacement(t *testing.T) {
	_, catalog := planFixture(t, "")
	c := &catalog.Configurations[0]
	c.Required = true
	c.GraphAudit = &configurations.GraphAudit{Checker: "test_inventory", TimeoutSeconds: 120}
	c.Executor.Matrix = []map[string]any{{}}
	c.PatternSets = []configurations.PatternSet{{From: "lint/test-inventory", Patterns: []string{"//bazel:test_inventory"}}}
	p, err := plan(catalog, planOptions{head: testHead, base: testBase, event: "pull_request", mode: "head", reached: map[string]bool{"//unrelated:test": true}}, dependencies{query: func(string) ([]target, error) {
		return []target{{Label: "//bazel:test_inventory", Quality: true}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) != 1 || !p.Entries[0].Selected || !slices.Equal(p.Entries[0].Groups[0].Labels, []string{"//bazel:test_inventory"}) {
		t.Fatalf("unrelated reach dropped the required graph invocation: %+v", p.Entries)
	}
	path := filepath.Join(t.TempDir(), "configured-plan.json")
	if err := writePlan(path, p); err != nil {
		t.Fatal(err)
	}
	loaded, err := readPlan(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Entries[0].Groups[0].GraphAudit; got == nil || got.Checker != "test_inventory" || got.TimeoutSeconds != 120 {
		t.Fatalf("immutable invocation lost its preparation/bound: %+v", got)
	}
	p.Outputs["held_back"] = `{"lint":{"producer":null}}`
	if err := p.applyPlacement(); err != nil {
		t.Fatal(err)
	}
	if p.Entries[0].Selected || len(p.Requested) != 0 {
		t.Fatal("required graph membership bypassed the existing job hold")
	}
	if !slices.Equal(p.Entries[0].Groups[0].Labels, []string{"//bazel:test_inventory"}) {
		t.Fatal("placement rewrote the immutable graph population")
	}
}

func TestPlanGraphPreparationRefusesADifferentResolvedTarget(t *testing.T) {
	_, catalog := planFixture(t, "")
	c := &catalog.Configurations[0]
	c.Required = true
	c.GraphAudit = &configurations.GraphAudit{Checker: "test_inventory", TimeoutSeconds: 120}
	c.Executor.Matrix = []map[string]any{{}}
	c.PatternSets = []configurations.PatternSet{{From: "lint/test-inventory", Patterns: []string{"//bazel:test_inventory"}}}
	_, err := plan(catalog, planOptions{head: testHead, base: testBase, mode: "head"}, dependencies{query: func(string) ([]target, error) {
		return []target{{Label: "//bazel:other_test", Quality: true}}, nil
	}})
	if err == nil {
		t.Fatal("graph preparation was bound to a different native target")
	}
}
