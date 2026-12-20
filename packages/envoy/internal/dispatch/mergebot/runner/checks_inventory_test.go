package runner

import (
	"fmt"
	"os"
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
	entries := map[string]bool{}
	var problems []string
	for _, check := range RequiredChecks {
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
	for _, check := range RequiredChecks {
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
	// gate is pull-request only and daily-report runs on the schedule alone, so the group route
	// admits neither; every other job is in the table.
	if want := []string{"targets", "pr-title", "private-names", "test-arm64", "test-x86_64", "test-browser", "ci-ok"}; !slices.Equal(keys, want) {
		t.Fatalf("group-route jobs %v, want %v", keys, want)
	}
}

// The whole-repository private-names job is held NotNeeded with R8's reason until its deletion
// lands on main.
func TestPrivateNamesIsNotNeededUntilItsDeletionLands(t *testing.T) {
	found := 0
	for _, check := range RequiredChecks {
		if check.Job != "private-names" {
			continue
		}
		found++
		if check.Runner != nil || !strings.Contains(check.NotNeeded, "R8") {
			t.Errorf("private-names step %q: want NotNeeded with R8's reason, got %+v", check.Step, check)
		}
	}
	if found == 0 {
		t.Fatal("no private-names entry: the job is in ci.yaml until R8's deletion lands, and needs its NotNeeded entries")
	}
}

// downloaderProblems names each group-route step that uses setup-bazel whose entry is not the
// runner's `downloader` check, and each `downloader` entry on a step that does not use it.
func downloaderProblems(t *testing.T, workflowText []byte) []string {
	t.Helper()
	workflow, err := ParseWorkflow(workflowText)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]Check{}
	for _, check := range RequiredChecks {
		entries[check.Job+"\x00"+check.Step] = check
	}
	var problems []string
	uses := 0
	for _, job := range workflow.GroupJobs() {
		for _, step := range job.Steps {
			entry := entries[job.Key+"\x00"+step.Label]
			switch {
			case step.Uses == SetupBazel && (entry.ID != "downloader" || entry.Runner == nil):
				problems = append(problems, fmt.Sprintf("%s: step %q uses %s, and its entry is %q, not the runner's downloader check", job.Key, step.Label, SetupBazel, entry.ID))
			case step.Uses != SetupBazel && entry.ID == "downloader":
				problems = append(problems, fmt.Sprintf("%s: step %q is a downloader entry and uses %q, not %s", job.Key, step.Label, step.Uses, SetupBazel))
			}
			if step.Uses == SetupBazel {
				uses++
			}
		}
	}
	if uses == 0 {
		problems = append(problems, "no group-route step uses "+SetupBazel+", so this check read nothing")
	}
	return problems
}

// Each group-route step that uses setup-bazel, whose home-rc.sh writes the downloader config every
// later Bazel fetch of its job obeys, is owed as the runner's `downloader` check.
func TestEverySetupBazelStepOwesTheDownloaderConfig(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	if problems := downloaderProblems(t, text); len(problems) > 0 {
		t.Fatalf("the downloader entries and ci.yaml disagree:\n%s", strings.Join(problems, "\n"))
	}
}

// Control: a step renamed in a copy of ci.yaml that still uses setup-bazel has no downloader
// entry, and is named.
func TestASetupBazelStepWithoutTheDownloaderEntryIsNamed(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	renamed := strings.Replace(string(text), "name: Set up Bazel for the graph checks", "name: Set up Bazel for the graph checks again", 1)
	if renamed == string(text) {
		t.Fatal(`ci.yaml has no step "Set up Bazel for the graph checks" to rename`)
	}
	want := `test-arm64: step "Set up Bazel for the graph checks again" uses ./.github/actions/setup-bazel, and its entry is "", not the runner's downloader check`
	if problems := downloaderProblems(t, []byte(renamed)); !slices.Contains(problems, want) {
		t.Fatalf("missing %q; problems:\n%s", want, strings.Join(problems, "\n"))
	}
}

// Control: a copy of ci.yaml with a new step "Check something new" in test-arm64 fails the
// inventory, naming the job and the step.
func TestInventoryNamesAnAddedStep(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		t.Fatal(err)
	}
	steps := mappingValue(mappingValue(mappingValue(doc.Content[0], "jobs"), "test-arm64"), "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatal("ci.yaml's test-arm64 has no steps list to add to")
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
	want := `test-arm64: step "Check something new" has no RequiredChecks entry`
	if !slices.Contains(problems, want) {
		t.Fatalf("the added step was not named; problems:\n%s", strings.Join(problems, "\n"))
	}
	if len(problems) != 1 {
		t.Fatalf("the copy differs from ci.yaml only by the added step, yet the inventory names more:\n%s", strings.Join(problems, "\n"))
	}
}

// Control: an entry whose step ci.yaml no longer has fails the inventory, naming it.
func TestInventoryNamesAStaleEntry(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	renamed := strings.Replace(string(text), "name: Judge every job of this run", "name: Judge every job of this run again", 1)
	if renamed == string(text) {
		t.Fatal("ci.yaml has no step \"Judge every job of this run\" to rename")
	}
	problems := inventoryProblems(t, []byte(renamed))
	for _, want := range []string{
		`ci-ok: step "Judge every job of this run again" has no RequiredChecks entry`,
		`ci-ok: RequiredChecks entry judge names step "Judge every job of this run", which no group-route job of ci.yaml has`,
	} {
		if !slices.Contains(problems, want) {
			t.Errorf("missing %q; problems:\n%s", want, strings.Join(problems, "\n"))
		}
	}
}

// Control: a step that continues on error on the group route cannot fail the group, so a copy of
// ci.yaml where one test-arm64 step gains continue-on-error: true fails the inventory, naming the
// entry that still says the step fails the group: a setup entry (NotNeeded) and an owed one.
func TestInventoryNamesAnEntryThatFailsTheGroupOnAStepThatContinues(t *testing.T) {
	text, err := os.ReadFile(ciYAML)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ label, id string }{
		{"Pull the test container images", "setup"},
		{"Check the graph, its inputs, the image triggers and the Go test name lists", "graph-checks"},
	} {
		t.Run(row.id, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal(text, &doc); err != nil {
				t.Fatal(err)
			}
			steps := mappingValue(mappingValue(mappingValue(doc.Content[0], "jobs"), "test-arm64"), "steps")
			if steps == nil || steps.Kind != yaml.SequenceNode {
				t.Fatal("ci.yaml's test-arm64 has no steps list")
			}
			i := slices.IndexFunc(steps.Content, func(step *yaml.Node) bool {
				name := mappingValue(step, "name")
				return name != nil && name.Value == row.label
			})
			if i < 0 {
				t.Fatalf("ci.yaml's test-arm64 has no step %q", row.label)
			}
			if mappingValue(steps.Content[i], "continue-on-error") != nil {
				t.Fatalf("test-arm64's step %q already has continue-on-error", row.label)
			}
			steps.Content[i].Content = append(steps.Content[i].Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "continue-on-error"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
			mutated, err := yaml.Marshal(&doc)
			if err != nil {
				t.Fatal(err)
			}
			problems := inventoryProblems(t, mutated)
			want := fmt.Sprintf("test-arm64: step %q continues on error on the group route, yet its RequiredChecks entry %s says it fails the group", row.label, row.id)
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
