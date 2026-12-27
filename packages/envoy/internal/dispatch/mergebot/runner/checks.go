package runner

import (
	"fmt"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"gopkg.in/yaml.v3"
)

type Check struct {
	ID         string
	Job        string
	Step       string
	FailsGroup bool
	Runner     func(RunnerEvidence) Outcome
	NotNeeded  string
}

const DockerCanary = "//packages/envoy/internal/dockercanary:dockercanary_test"

const PostgresContract = "//bazel/remote:postgres_contract_test"

const (
	setupReason = "Not needed as a check: the runner's image and warm checkout hold what this step " +
		"installs or keeps, and a failure of the runner's own setup is `unavailable`, never green."
	previousReleaseReason = "Not needed as a check: the step is setup that resolves the previous " +
		"release, the input //packages/envoy:edited_migrations reads as LEGION_PREVIOUS_RELEASE_SHA, " +
		"and that target's own row judges a run without it."
	heldReason = "Not needed: the bot cancels its own staging's runner run (Cancel), so no runner " +
		"run outlives the queue's hold."
	rerunReason        = "Not needed: a runner run has one attempt, and the bot reads only it."
	privateNamesReason = "The runner does not run private-names; the legacy GitHub verdict still reads it."
	prTitleReason      = "Not needed: pr-title's if: refuses the merge bot's staging push, so the " +
		"GitHub group run the runner replaces never runs it; the queue's merge_group run keeps it."
	dispatchOnlyReason = "Not needed: its if: admits only a workflow_dispatch of a force-march " +
		"branch, never a group run."
	pullRequestOnlyReason = "Not needed: its if: admits only a pull request, and it has " +
		"continue-on-error, so no group run owes it."
	pullRequestLintReason = "Not needed: its if: admits only a pull request that is not a draft, " +
		"so no group run runs it; a group runs the same check as its Bazel target."
	otherRouteGraphReason = "Not needed: its if: admits only the release and named routes; on " +
		"the group route test-arm64 leg 1 runs the graph checks (the graph-checks entry)."
	dailyReason              = "Not needed: it runs only on the schedule and a daily-comparison dispatch, never on a group run."
	singleJobReason          = "Only the overall job verdict is comparable: the runner does not record this workflow's individual steps."
	singleJobPullSetupReason = "This step runs only on pull requests, not on staging pushes."
)

func recorded(id string) func(RunnerEvidence) Outcome {
	return func(r RunnerEvidence) Outcome {
		if outcome, ok := r.Checks[id]; ok {
			return outcome
		}
		return Missing
	}
}

func setup(job, step string) Check {
	return Check{ID: "setup", Job: job, Step: step, FailsGroup: true, NotNeeded: setupReason}
}

func notNeeded(id, job, step, reason string, failsGroup bool) Check {
	return Check{ID: id, Job: job, Step: step, FailsGroup: failsGroup, NotNeeded: reason}
}

func owed(id, job, step string, failsGroup bool, runner func(RunnerEvidence) Outcome) Check {
	return Check{ID: id, Job: job, Step: step, FailsGroup: failsGroup, Runner: runner}
}

func legChecks(job string, host bool) []Check {
	checks := []Check{
		setup(job, "Read whether this leg runs a test that reads the build graph"),
		owed("prepare", job, "Write the build graph for this leg's tests that read it", true, runnerPrepare),
	}
	if host {
		checks = append(checks,
			owed("ci-step", job, "Check the test Docker's contract", true, runnerCIStep),
			owed("service-settings", job, "Read the service's settings back", true, runnerServiceSettings),
			owed("service-settings", job, "Check the service allows the tests' Dispatch processes", true, runnerServiceSettings))
	}
	checks = append(checks,
		owed("validate", job, "Validate this leg's selection", true, recorded("validate")),
		owed("prepare", job, "Prepare this leg's tests", true, runnerPrepare),
		owed("service", job, "Write and freeze this leg's runtime.bazelrc", true, recorded("service")),
		notNeeded("held", job, "Start no tests for a group the queue no longer holds", heldReason, true),
		owed("tests", job, "Run this leg's ordinary bazel test", true, runnerTests),
		owed("evidence", job, "Keep the ordinary run's evidence", true, recorded("evidence")),
		notNeeded("daily", job, "Run the daily pair from nothing and compare it", dailyReason, true))
	upload := setup(job, "Keep this leg's evidence")
	upload.FailsGroup = !host
	checks = append(checks, upload)
	if host {
		checks = append(checks, setup(job, "Warn that this leg's evidence was not kept"))
	}
	return append(checks,
		owed("verdict", job, "Judge this leg", true, runnerVerdict),
		owed("failed-targets", job, "Keep the failed targets", false, recorded("failed-targets")))
}

func legSetup(job string) []Check {
	return []Check{
		setup(job, "uses actions/checkout"),
		notNeeded("held", job, "Stop when the queue no longer holds this run's group", heldReason, true),
		setup(job, "Fetch HEAD's and main's history, without their files"),
		setup(job, "Download this run's selection"),
		setup(job, "Read what this leg's part needs"),
		setup(job, "Give Bazel the staged change base"),
	}
}

func commonSingleJobChecks() []Check {
	commonSingleJobOnce.Do(func() {
		commonSingleJob = []Check{
			notNeeded("setup", contracts.CIJob, "uses actions/checkout", singleJobReason, true),
			notNeeded("base", contracts.CIJob, "Find the comparison base", singleJobReason, true),
			notNeeded("setup", contracts.CIJob, "uses ./.github/actions/setup-bazel", singleJobReason, true),
			notNeeded("selection", contracts.CIJob, "Select affected targets with bazel-diff", singleJobReason, true),
			notNeeded("build-and-test", contracts.CIJob, BazelBuildStep, singleJobReason, true),
			notNeeded("evidence", contracts.CIJob, "uses actions/upload-artifact", singleJobReason, true),
		}
	})
	return commonSingleJob
}

var (
	commonSingleJobOnce sync.Once
	commonSingleJob     []Check
)

// RequiredChecks is each check the runner's workflow must hold, built on first use. Its callers
// read it; none writes it.
func RequiredChecks() []Check {
	requiredChecksOnce.Do(func() { requiredChecks = buildRequiredChecks() })
	return requiredChecks
}

var (
	requiredChecksOnce sync.Once
	requiredChecks     []Check
)

func buildRequiredChecks() []Check {
	checks := []Check{
		setup("targets", "uses actions/checkout"),
		owed("route", "targets", "Refuse a run no route admits", true, recorded("route")),
		setup("targets", "Fetch HEAD's and main's history, without their files"),
		notNeeded("setup", "targets", "Record dispatch inputs", dispatchOnlyReason, true),
		notNeeded("setup", "targets", "Keep dispatch inputs", dispatchOnlyReason, true),
		notNeeded("held", "targets", "Stop when the queue no longer holds this run's group", heldReason, true),
		owed("base", "targets", "Find the commit this run's change is measured against", true, recorded("base")),
		notNeeded("previous-release", "targets", "Resolve the previous release the release-order check reads", previousReleaseReason, true),
		notNeeded("changelog", "targets", "Warn about added changelog fragments", pullRequestOnlyReason, false),
		setup("targets", "Set up Bazel"),
		owed("selection", "targets", "Select each leg's tests from the graph", true, recorded("selection")),
		setup("targets", "Stage the base files used by sandboxed tests"),
		setup("targets", "Keep the selection for the legs and ci-ok"),
		notNeeded("graph-checks", "targets", "Check the graph, its inputs, the image triggers and the Go test name lists", otherRouteGraphReason, false),

		notNeeded("setup", "pr-title", "uses actions/checkout", prTitleReason, true),
		notNeeded("held", "pr-title", "Stop when the queue no longer holds this run's group", prTitleReason, true),
		notNeeded("setup", "pr-title", "Fetch HEAD's and main's history, without their files", prTitleReason, true),
		notNeeded("pr-title", "pr-title", "Check the pull request's title, body, branch name, commits, comments and reviews", prTitleReason, true),
		notNeeded("lint", "pr-title", "Check the whole tree with Biome", pullRequestLintReason, false),

		notNeeded("private-names", "private-names", "uses actions/checkout", privateNamesReason, true),
		notNeeded("private-names", "private-names", "Stop when the queue no longer holds this run's group", privateNamesReason, true),
		notNeeded("private-names", "private-names", "Check no file names the private deployment repository, company or internal host", privateNamesReason, true),
	}

	checks = append(checks, legSetup("test-arm64")...)
	for _, step := range []string{
		"Read the Go version go.work names",
		"uses actions/cache/restore go-daemon-",
		"Make the module cache writable for the go-envoy-test restore",
		"uses actions/cache/restore go-envoy-test-",
		"Make the module cache writable for the go-envoy-race restore",
		"uses actions/cache/restore go-envoy-race-",
		"Make the module cache writable for the go-envoy-infra restore",
		"uses actions/cache/restore go-envoy-infra-",
		"uses actions/cache/restore elan-",
		"uses ./.github/actions/setup-bun",
		"uses ./.github/actions/install-jj",
		"uses ./.github/actions/install-zsh",
		"uses ./.github/actions/install-changie",
		"uses ./.github/actions/install-crane",
		"uses ./.github/actions/install-elan",
		"Pull the test container images",
		"Set up Bazel",
	} {
		checks = append(checks, setup("test-arm64", step))
	}
	checks = append(checks, legChecks("test-arm64", true)...)
	checks = append(checks,
		setup("test-arm64", "Set up Bazel for the graph checks"),
		owed("graph-checks", "test-arm64", "Check the graph, its inputs, the image triggers and the Go test name lists", true, recorded("graph-checks")))

	checks = append(checks, legSetup("test-x86_64")...)
	for _, step := range []string{
		"Read the Go version go.work names",
		"uses actions/cache/restore go-daemon-",
		"Make the module cache writable for the go-envoy-test restore",
		"uses actions/cache/restore go-envoy-test-",
		"Make the module cache writable for the go-envoy-infra restore",
		"uses actions/cache/restore go-envoy-infra-",
		"uses actions/cache/restore go-envoy-darwin-vet-",
		"Point the darwin vet at its build cache",
	} {
		checks = append(checks, setup("test-x86_64", step))
	}
	checks = append(checks,
		owed("prepare", "test-x86_64", "Resolve the earlier Dispatch builds", true, runnerPrepare))
	for _, step := range []string{
		"uses actions/cache/restore dispatch-previous-build-",
		"uses actions/cache/restore dispatch-first-rollout-build-",
		"uses ./.github/actions/setup-bun",
		"uses actions/setup-node",
		"uses ./.github/actions/install-jj",
		"uses ./.github/actions/install-tmux",
		"uses ./.github/actions/install-uv",
		"uses ./.github/actions/install-changie",
		"uses ./.github/actions/install-helm",
		"uses ./.github/actions/install-pulumi",
		"uses ./.github/actions/install-docker-plugin #docker-plugin",
		"Hand the live tests the docker provider plugin",
		"Generate en_US.UTF-8 where the runner lacks it",
	} {
		checks = append(checks, setup("test-x86_64", step))
	}
	for _, step := range []string{
		"Pull the test container images",
		"Install the prepush strace recorder",
		"Set up Bazel",
	} {
		checks = append(checks, setup("test-x86_64", step))
	}
	checks = append(checks, legChecks("test-x86_64", true)...)

	checks = append(checks, legSetup("test-browser")...)
	checks = append(checks,
		setup("test-browser", "uses ./.github/actions/setup-bun"),
		setup("test-browser", "Set up Bazel"))
	checks = append(checks, legChecks("test-browser", false)...)

	checks = append(checks,
		notNeeded("rerun", contracts.CIOKJob, "Refuse a re-run attempt of a merge-bot staging run", rerunReason, true),
		setup(contracts.CIOKJob, "uses actions/checkout"),
		setup(contracts.CIOKJob, "uses ./.github/actions/setup-bun"),
		owed("browser-rows", contracts.CIOKJob, "Account for every browser target's rows", true, recorded("browser-rows")),
		owed("untouched", contracts.CIOKJob, "Judge the failed test legs against the group's change", false, recorded("untouched")),
		notNeeded("held", contracts.CIOKJob, "Withhold the verdict of a group the queue no longer holds", heldReason, true),
		owed("judge", contracts.CIOKJob, "Judge every job of this run", true, runnerJudge))
	checks = append(checks, commonSingleJobChecks()...)
	return append(checks,
		notNeeded("setup", contracts.CIJob, "Free disk space", singleJobReason, true),
		notNeeded("setup", contracts.CIJob, "Check out the pull request merge commit", singleJobPullSetupReason, true),
		notNeeded("setup", contracts.CIJob, "Verify CI helper paths", singleJobPullSetupReason, true),
		notNeeded("setup", contracts.CIJob, "Use the pull request build toolchain", singleJobPullSetupReason, true),
		notNeeded("setup", contracts.CIJob, "Stage the base files used by sandboxed tests", singleJobReason, true),
		notNeeded("inventory", contracts.CIJob, "Check test inventory against the comparison base", singleJobReason, true),
		notNeeded("setup", contracts.CIJob, "Install the proposed Go release for the build", singleJobPullSetupReason, true),
		notNeeded("setup", contracts.CIJob, "Export the Go release used by the build", singleJobPullSetupReason, true),
		notNeeded("setup", contracts.CIJob, "Locate Bazel test reports", singleJobReason, true),
		notNeeded("service", contracts.CIJob, "Start isolated test Docker", singleJobReason, true),
		notNeeded("setup", contracts.CIJob, "wait free-disk", singleJobReason, true),
		notNeeded("setup", contracts.CIJob, "Report free space before build", singleJobReason, true),
		notNeeded("service", contracts.CIJob, "Stop isolated test Docker", singleJobReason, true),
		notNeeded("evidence", contracts.CIJob, "Collect test reports", singleJobReason, true),
		notNeeded("oom", contracts.CIJob, "Check for runner out-of-memory kills", singleJobReason, true),
		notNeeded("failed-targets", contracts.CIJob, "Record failed targets and how Bazel ended", singleJobReason, false))
}

type Workflow struct {
	Jobs []WorkflowJob
}

type WorkflowJob struct {
	Key   string
	Name  string
	If    string
	Needs []string
	Steps []WorkflowStep
}

type WorkflowStep struct {
	Label           string
	ContinueOnError bool
	nativeLabel     string
}

type rawStep struct {
	Name            string         `yaml:"name"`
	ID              string         `yaml:"id"`
	Uses            string         `yaml:"uses"`
	Run             string         `yaml:"run"`
	Wait            string         `yaml:"wait"`
	With            map[string]any `yaml:"with"`
	ContinueOnError any            `yaml:"continue-on-error"`
}

type rawJob struct {
	Name  string    `yaml:"name"`
	If    any       `yaml:"if"`
	Needs any       `yaml:"needs"`
	Steps []rawStep `yaml:"steps"`
}

func stepLabel(s rawStep) string {
	if s.Name != "" {
		return s.Name
	}
	var label string
	switch {
	case s.Uses != "":
		action, _, _ := strings.Cut(s.Uses, "@")
		label = "uses " + action
		if key, ok := s.With["key"].(string); ok && strings.HasPrefix(action, "actions/cache") {
			head, _, _ := strings.Cut(key, "${{")
			label += " " + strings.TrimSpace(head)
		}
	case s.Wait != "":
		label = "wait " + s.Wait
	default:
		first, _, _ := strings.Cut(strings.TrimSpace(s.Run), "\n")
		label = "run " + first
	}
	if s.ID != "" {
		label += " #" + s.ID
	}
	return label
}

func ParseWorkflow(data []byte) (Workflow, error) {
	var doc struct {
		Jobs yaml.Node `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Workflow{}, fmt.Errorf("the workflow is not YAML: %w", err)
	}
	if doc.Jobs.Kind != yaml.MappingNode {
		return Workflow{}, fmt.Errorf("the workflow has no jobs mapping")
	}
	var w Workflow
	for i := 0; i+1 < len(doc.Jobs.Content); i += 2 {
		key := doc.Jobs.Content[i].Value
		var raw rawJob
		if err := doc.Jobs.Content[i+1].Decode(&raw); err != nil {
			return Workflow{}, fmt.Errorf("job %s: %w", key, err)
		}
		job := WorkflowJob{Key: key, Name: raw.Name, If: expressionText(raw.If)}
		switch needs := raw.Needs.(type) {
		case string:
			job.Needs = []string{needs}
		case []any:
			for _, need := range needs {
				job.Needs = append(job.Needs, fmt.Sprint(need))
			}
		}
		seen := map[string]bool{}
		for _, s := range raw.Steps {
			label := stepLabel(s)
			if seen[label] {
				return Workflow{}, fmt.Errorf("job %s has two steps labelled %q; give one a name", key, label)
			}
			seen[label] = true
			step := WorkflowStep{Label: label, ContinueOnError: continuesOnGroupRoute(s.ContinueOnError)}
			if s.Wait != "" && s.Name == "" && s.Uses == "" {
				// GitHub's job API calls an unnamed wait "Wait", without the awaited step's ID.
				step.nativeLabel = "Wait"
			}
			job.Steps = append(job.Steps, step)
		}
		w.Jobs = append(w.Jobs, job)
	}
	return w, nil
}

func (w Workflow) Job(key string) *WorkflowJob {
	for i := range w.Jobs {
		if w.Jobs[i].Key == key {
			return &w.Jobs[i]
		}
	}
	return nil
}

func (w Workflow) GroupJobs() []WorkflowJob {
	var jobs []WorkflowJob
	for _, job := range w.Jobs {
		if AdmitsEvent(job.If, "push") || AdmitsEvent(job.If, "merge_group") {
			jobs = append(jobs, job)
		}
	}
	return jobs
}

func expressionText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		return fmt.Sprint(t)
	}
}

func continuesOnGroupRoute(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return evaluate(t, "push") == truthTrue && evaluate(t, "merge_group") == truthTrue
	default:
		return false
	}
}
