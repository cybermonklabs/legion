package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// ciYAML works from the package directory under go test and in Bazel's runfiles, where the test's
// data holds //:.github/workflows/ci.yaml.
const ciYAML = "../../../../../../.github/workflows/ci.yaml"

// inventoryProblems names each group-route step of the workflow with no RequiredChecks entry, each
// entry that names no step of a group-route job, each entry that is not one of a runner equivalent
// or a reason, and each entry that says a step fails the group although the step continues on
// error on the group route.
func inventoryProblems(t *testing.T, workflowText []byte) []string {
	t.Helper()
	workflow, err := ParseWorkflow(workflowText)
	if err != nil {
		t.Fatal(err)
	}
	jobs := workflow.GroupJobs()
	if len(jobs) == 0 {
		t.Fatal("the workflow has no job the group route admits, so the inventory read nothing")
	}
	singleJob := len(workflow.Jobs) == 1 && workflow.Job("ci") != nil
	var checks []Check
	for _, check := range RequiredChecks {
		if (check.Job == "ci") == singleJob {
			checks = append(checks, check)
		}
	}
	entries := map[string]bool{}
	var problems []string
	for _, check := range checks {
		key := check.Job + "\x00" + check.Step
		if entries[key] {
			problems = append(problems, fmt.Sprintf("%s: step %q has two RequiredChecks entries", check.Job, check.Step))
		}
		entries[key] = true
		if (check.Runner == nil) == (check.NotNeeded == "") {
			problems = append(problems, fmt.Sprintf("%s: step %q's entry %s needs exactly one of Runner and NotNeeded", check.Job, check.Step, check.ID))
		}
	}
	steps := map[string]WorkflowStep{}
	for _, job := range jobs {
		for _, step := range job.Steps {
			key := job.Key + "\x00" + step.Label
			steps[key] = step
			if !step.ContinueOnError && !entries[key] {
				problems = append(problems, fmt.Sprintf("%s: step %q has no RequiredChecks entry", job.Key, step.Label))
			}
		}
	}
	for _, check := range checks {
		step, ok := steps[check.Job+"\x00"+check.Step]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: RequiredChecks entry %s names step %q, which no group-route job of ci.yaml has", check.Job, check.ID, check.Step))
			continue
		}
		if step.ContinueOnError && check.FailsGroup {
			problems = append(problems, fmt.Sprintf("%s: step %q continues on error on the group route, yet its RequiredChecks entry %s says it fails the group", check.Job, check.Step, check.ID))
		}
	}
	return problems
}

// Every step of each job ci.yaml's group route can run has an entry, and every entry names such a
// step.
func TestRequiredChecksCoverEveryGroupRouteStep(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	if problems := inventoryProblems(t, text); len(problems) > 0 {
		t.Fatalf("RequiredChecks and ci.yaml disagree:\n%s", strings.Join(problems, "\n"))
	}
	workflow, err := ParseWorkflow(text)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, job := range workflow.GroupJobs() {
		keys = append(keys, job.Key)
	}
	want := []string{"targets", "pr-title", "private-names", "test-arm64", "test-x86_64", "test-browser", "ci-ok"}
	if len(workflow.Jobs) == 1 && workflow.Job("ci") != nil {
		want = []string{"ci"}
	}
	if !slices.Equal(keys, want) {
		t.Fatalf("group-route jobs %v, want %v", keys, want)
	}
}

func TestRequiredChecksCoverCapturedSingleJobCI(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("testdata", "native", "50944622511", "ci.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if problems := inventoryProblems(t, text); len(problems) > 0 {
		t.Fatalf("inventory for the captured workflow:\n%s", strings.Join(problems, "\n"))
	}
	changed := strings.Replace(string(text), "name: Build and test", "name: Replacement build", 1)
	if changed == string(text) {
		t.Fatal("the control did not rename the Bazel step")
	}
	problems := inventoryProblems(t, []byte(changed))
	if !slices.Contains(problems, `ci: step "Replacement build" has no RequiredChecks entry`) ||
		!slices.Contains(problems, `ci: RequiredChecks entry build-and-test names step "Build and test", which no group-route job of ci.yaml has`) {
		t.Fatalf("the renamed step was not rejected: %v", problems)
	}
}

func TestPrivateNamesIsNotNeededForTheLegacyComparison(t *testing.T) {
	found := 0
	for _, check := range RequiredChecks {
		if check.Job != "private-names" {
			continue
		}
		found++
		if check.Runner != nil || check.NotNeeded == "" {
			t.Errorf("private-names step %q: want NotNeeded with a reason, got %+v", check.Step, check)
		}
	}
	if found == 0 {
		t.Fatal("the legacy workflow has private-names but the inventory does not")
	}
}

func inventoryHostJob(jobs *yaml.Node) string {
	if mappingValue(jobs, "ci") != nil && len(jobs.Content) == 2 {
		return "ci"
	}
	return "test-arm64"
}

func TestInventoryNamesAnAddedStep(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		t.Fatal(err)
	}
	jobs := mappingValue(doc.Content[0], "jobs")
	job := inventoryHostJob(jobs)
	steps := mappingValue(mappingValue(jobs, job), "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatalf("ci.yaml's %s has no steps list to add to", job)
	}
	steps.Content = append(steps.Content, &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "name"}, {Kind: yaml.ScalarNode, Value: "Check something new"},
		{Kind: yaml.ScalarNode, Value: "run"}, {Kind: yaml.ScalarNode, Value: "true"},
	}})
	mutated, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}
	problems := inventoryProblems(t, mutated)
	want := fmt.Sprintf(`%s: step "Check something new" has no RequiredChecks entry`, job)
	if !slices.Contains(problems, want) {
		t.Fatalf("the added step was not named; problems:\n%s", strings.Join(problems, "\n"))
	}
	if len(problems) != 1 {
		t.Fatalf("the copy differs from ci.yaml only by the added step, yet the inventory names more:\n%s", strings.Join(problems, "\n"))
	}
}

func TestInventoryNamesAStaleEntry(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	job, step, id := "ci-ok", "Judge every job of this run", "judge"
	workflow, err := ParseWorkflow(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(workflow.Jobs) == 1 && workflow.Job("ci") != nil {
		job, step, id = "ci", "Build and test", "build-and-test"
	}
	replacement := step + " again"
	renamed := strings.Replace(string(text), "name: "+step, "name: "+replacement, 1)
	if renamed == string(text) {
		t.Fatalf("ci.yaml has no step %q to rename", step)
	}
	problems := inventoryProblems(t, []byte(renamed))
	for _, want := range []string{
		fmt.Sprintf(`%s: step %q has no RequiredChecks entry`, job, replacement),
		fmt.Sprintf(`%s: RequiredChecks entry %s names step %q, which no group-route job of ci.yaml has`, job, id, step),
	} {
		if !slices.Contains(problems, want) {
			t.Errorf("missing %q; problems:\n%s", want, strings.Join(problems, "\n"))
		}
	}
}

func TestInventoryNamesAnEntryThatFailsTheGroupOnAStepThatContinues(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		t.Fatal(err)
	}
	job := inventoryHostJob(mappingValue(doc.Content[0], "jobs"))
	rows := []struct{ label, id string }{
		{"Set up Bazel for the graph checks", "setup"},
		{"Check the graph, its inputs, the image triggers and the Go test name lists", "graph-checks"},
	}
	if job == "ci" {
		rows[0] = struct{ label, id string }{"Select affected targets with bazel-diff", "selection"}
		rows[1] = struct{ label, id string }{"Build and test", "build-and-test"}
	}
	for _, row := range rows {
		t.Run(row.id, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal(text, &doc); err != nil {
				t.Fatal(err)
			}
			steps := mappingValue(mappingValue(mappingValue(doc.Content[0], "jobs"), job), "steps")
			if steps == nil || steps.Kind != yaml.SequenceNode {
				t.Fatalf("%s has no steps list", job)
			}
			i := slices.IndexFunc(steps.Content, func(step *yaml.Node) bool {
				name := mappingValue(step, "name")
				return name != nil && name.Value == row.label
			})
			if i < 0 {
				t.Fatalf("%s has no step %q", job, row.label)
			}
			if mappingValue(steps.Content[i], "continue-on-error") != nil {
				t.Fatalf("%s's step %q already has continue-on-error", job, row.label)
			}
			steps.Content[i].Content = append(steps.Content[i].Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "continue-on-error"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
			mutated, err := yaml.Marshal(&doc)
			if err != nil {
				t.Fatal(err)
			}
			problems := inventoryProblems(t, mutated)
			want := fmt.Sprintf("%s: step %q continues on error on the group route, yet its RequiredChecks entry %s says it fails the group", job, row.label, row.id)
			if !slices.Equal(problems, []string{want}) {
				t.Fatalf("want only %q; problems:\n%s", want, strings.Join(problems, "\n"))
			}
		})
	}
}

// The if: reading leaves a job out only where its if: is false on both group events.
func TestAdmitsEvent(t *testing.T) {
	for _, row := range []struct {
		expr  string
		event string
		want  bool
	}{
		{"github.event_name == 'pull_request' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "push", false},
		{"github.event_name == 'pull_request' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "merge_group", false},
		{"github.event_name != 'workflow_dispatch' && github.event_name != 'push' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "push", false},
		{"github.event_name != 'workflow_dispatch' && github.event_name != 'push' && !(github.event.label.name && github.event.label.name != 'merge-window:held')", "merge_group", true},
		{"${{ !cancelled() && (github.event_name == 'schedule' && github.ref == 'refs/heads/main' || inputs.daily-comparison == true) }}", "push", false},
		{"${{ !cancelled() && needs.targets.result == 'success' && (github.event_name != 'workflow_dispatch' || inputs.job == 'test-arm64') }}", "push", true},
		{"((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'", "push", true},
		{"github.event_name == 'workflow_dispatch' && startsWith(github.ref, 'refs/heads/force-march/')", "merge_group", false},
		{"", "push", true},
		{"a expression this reader cannot read <", "push", true},
		// GitHub's || yields an operand, not a boolean: each of these holds on a push.
		{"(inputs.job || 'all') == 'all'", "push", true},
		{"(github.event_name == 'push' && 'group' || 'other') == 'group'", "push", true},
		{"(github.event_name || 'none') == 'push'", "push", true},
		// And && yields its left operand when that is falsy.
		{"(github.event_name == 'merge_group' && 'group' || 'other') == 'group'", "push", false},
		// A string with no closing quote cannot be read, so it admits the job.
		{"github.event_name == 'pull_request", "push", true},
		{"'", "push", true},
		{"false && 'unclosed", "push", true},
	} {
		if got := AdmitsEvent(row.expr, row.event); got != row.want {
			t.Errorf("AdmitsEvent(%q, %s) = %v, want %v", row.expr, row.event, got, row.want)
		}
	}
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}
