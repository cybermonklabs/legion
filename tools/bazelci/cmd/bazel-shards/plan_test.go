package main

import (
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
	path, _ := savedPlan(t)
	if _, err := readPlan(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"", "{", `{"schema":1}`, `{"schema":1} {}`} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readPlan(path); err == nil {
			t.Fatalf("incomplete plan passed: %q", body)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := readPlan(path); err == nil {
		t.Fatal("missing plan passed")
	}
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
