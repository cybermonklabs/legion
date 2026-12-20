// Package runner holds what the merge bot's runner owes a staging in place of a GitHub group run
// of .github/workflows/ci.yaml (INFRA-6469 R18): RequiredChecks, one entry for each step of each
// job that the group route (a push to automation/merge-bot/** and a merge_group) can run, with the
// runner's equivalent or the reason it needs none, and CompareGroup, which holds a runner run's
// evidence against a GitHub group run's.
package runner

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Check is one step of ci.yaml's group route and what the runner owes for it. Exactly one of
// Runner and NotNeeded is set: Runner reads the runner's outcome for the check from its evidence,
// and NotNeeded says why the runner owes nothing for it.
type Check struct {
	// ID names the check as the runner's verdict and CompareGroup name it; steps of one kind share
	// it (each job's checkout is `setup`).
	ID string
	// Job is the job's key under ci.yaml's jobs.
	Job string
	// Step is the step's label (stepLabel): its name, or for a step with none, its action.
	Step string
	// FailsGroup says a failure of the step fails a group run. Evidence steps (failed-targets,
	// untouched) run only on a run already failed, and say false.
	FailsGroup bool
	Runner     func(RunnerEvidence) Outcome
	NotNeeded  string
}

// DockerCanary is the one ci-step test today: the test Docker's contract, ci.yaml's step "Check
// the test Docker's contract", which a leg whose selection entry says docker runs before its part.
const DockerCanary = "//packages/envoy/internal/dockercanary:dockercanary_test"

// PostgresContract is the runner's equivalent of the host legs' two Postgres steps: it reads back
// ci.yaml's services.postgres settings and the connection ceiling on the postgres pool.
const PostgresContract = "//bazel/remote:postgres_contract_test"

// The reasons a step needs no runner equivalent, one sentence each, which RequiredChecks repeats.
const (
	setupReason = "Not needed as a check: the runner's image and warm checkout hold what this step " +
		"installs or keeps, and a failure of the runner's own setup is `unavailable`, never green."
	heldReason = "Not needed: the bot cancels its own staging's runner run (Cancel), so no runner " +
		"run outlives the queue's hold."
	rerunReason = "Not needed: a runner run has one attempt, and the bot reads only it."
	// R8 (spec v88) deletes the whole-repository private-names job.
	privateNamesReason = "Not needed: R8 (INFRA-6469 spec v88) deletes the whole-repository " +
		"private-names job, so the runner owes nothing for it; this entry stays until that " +
		"deletion lands on main."
	prTitleReason = "Not needed: pr-title's if: refuses the merge bot's staging push, so the " +
		"GitHub group run the runner replaces never runs it; the queue's merge_group run keeps it."
	dispatchOnlyReason = "Not needed: its if: admits only a workflow_dispatch of a force-march " +
		"branch, never a group run."
	pullRequestOnlyReason = "Not needed: its if: admits only a pull request, and it has " +
		"continue-on-error, so no group run owes it."
	pullRequestLintReason = "Not needed: its if: admits only a pull request that is not a draft, " +
		"so no group run runs it; the pull request's own run decides it (INFRA-6469 R4), and the " +
		"group runs the same check as its Bazel target among the selection's tests."
	otherRouteGraphReason = "Not needed: its if: admits only the release and named routes; on " +
		"the group route test-arm64 leg 1 runs the graph checks (the graph-checks entry)."
	dailyReason = "Not needed: it runs only on the schedule and a daily-comparison dispatch, never " +
		"on a group run; the runner's daily pair is plan task t-re-daily's."
)

// recorded is the runner's own record of a check it runs as a script or as part of its run: a
// check it did not record is missing, never passed.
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

// legChecks are the steps every test leg runs once Bazel is set up, in ci.yaml's order. The build
// graph that a graph-reading test reads (bazel/staged_graph.bzl) is of the staging's commit, so no
// image holds it: the runner owes it as it owes each preparation. A host leg (test-arm64,
// test-x86_64) also runs the test Docker's canary and the Postgres service's two checks before its
// tests, and its evidence upload continues on error, so a failed upload warns in the step after it
// and fails no group; test-browser's upload fails its leg.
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

// legSetup is the head of every test leg: checkout, the hold, the history, the selection and
// what the part needs.
func legSetup(job string) []Check {
	return []Check{
		setup(job, "uses actions/checkout"),
		notNeeded("held", job, "Stop when the queue no longer holds this run's group", heldReason, true),
		setup(job, "Fetch HEAD's and main's history, without their files"),
		setup(job, "Download this run's selection"),
		setup(job, "Read what this leg's part needs"),
	}
}

// SetupBazel is the action whose home-rc.sh writes every GitHub job's ~/.bazelrc and the
// downloader config it names.
const SetupBazel = "./.github/actions/setup-bazel"

// downloaderConfig is a step that uses SetupBazel. Its downloader config holds each Bazel fetch of
// the job's later steps (its rewrites, and any allow or block rule), so a fetch it refuses fails
// the group run in whichever step fetched; no ci.yaml step of its own names it. The runner owes it
// as the `downloader` check: before its first Bazel command it runs the tree's own home-rc.sh into
// the ~/.bazelrc each of its Bazel commands reads, the same source and never a copy (run.go,
// downloader). Its other work, installing Bazel, is the runner's image's. INFRA-7803's r13-gate
// adds a gate mode that closes the gate only where each restored repository-cache entry's digest
// file matches the run's digest; once its input exists, the runner also writes that digest file
// for its volume's repository cache after each completed run and passes it, so a new digest opens
// the gate as a missed restore does. Until then home-rc.sh has one call, which the runner makes.
func downloaderConfig(job, step string) Check {
	return owed("downloader", job, step, true, recorded("downloader"))
}

// RequiredChecks is the table: each step of each job of ci.yaml that the group route can run, in
// ci.yaml's order, with the runner's equivalent or why it needs none. checks_inventory_test holds
// it to ci.yaml step for step.
var RequiredChecks = func() []Check {
	checks := []Check{
		setup("targets", "uses actions/checkout"),
		owed("route", "targets", "Refuse a run no route admits", true, recorded("route")),
		setup("targets", "Fetch HEAD's and main's history, without their files"),
		notNeeded("setup", "targets", "Record dispatch inputs", dispatchOnlyReason, true),
		notNeeded("setup", "targets", "Keep dispatch inputs", dispatchOnlyReason, true),
		notNeeded("held", "targets", "Stop when the queue no longer holds this run's group", heldReason, true),
		owed("base", "targets", "Find the commit this run's change is measured against", true, recorded("base")),
		notNeeded("changelog", "targets", "Warn about added changelog fragments", pullRequestOnlyReason, false),
		downloaderConfig("targets", "Set up Bazel"),
		owed("selection", "targets", "Select each leg's tests from the graph", true, recorded("selection")),
		setup("targets", "Keep the selection for the legs and ci-ok"),
		notNeeded("graph-checks", "targets", "Check the graph, its inputs, the image triggers and the Go test name lists", otherRouteGraphReason, false),

		notNeeded("setup", "pr-title", "uses actions/checkout", prTitleReason, true),
		notNeeded("held", "pr-title", "Stop when the queue no longer holds this run's group", prTitleReason, true),
		notNeeded("setup", "pr-title", "Fetch HEAD's and main's history, without their files", prTitleReason, true),
		notNeeded("pr-title", "pr-title", "Check the pull request's title, body, branch name, commits, comments and reviews", prTitleReason, true),
		notNeeded("lint", "pr-title", "Check the whole tree with Biome", pullRequestLintReason, false),
		notNeeded("lint", "pr-title", "Check the changed shell files with ShellCheck", pullRequestLintReason, false),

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
		"uses ./.github/actions/install-model-tools",
		"Pull the test container images",
	} {
		checks = append(checks, setup("test-arm64", step))
	}
	checks = append(checks, downloaderConfig("test-arm64", "Set up Bazel"))
	checks = append(checks, legChecks("test-arm64", true)...)
	checks = append(checks,
		downloaderConfig("test-arm64", "Set up Bazel for the graph checks"),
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
		"uses actions/cache/restore dispatch-previous-build- #retry-rollback",
		"Keep the restored rollback build apart from the previous release",
		"uses actions/cache/restore dispatch-previous-build-",
		"uses actions/cache/restore dispatch-first-rollout-build-",
		"uses actions/cache/restore dispatch-base-build-",
		"uses actions/cache/restore dispatch-rank-first-build-",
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
		"uses docker/setup-buildx-action",
		"Pull the test container images",
		"Install the prepush strace recorder",
	} {
		checks = append(checks, setup("test-x86_64", step))
	}
	checks = append(checks, downloaderConfig("test-x86_64", "Set up Bazel"))
	checks = append(checks, legChecks("test-x86_64", true)...)

	checks = append(checks, legSetup("test-browser")...)
	checks = append(checks,
		setup("test-browser", "uses ./.github/actions/setup-bun"),
		downloaderConfig("test-browser", "Set up Bazel"))
	checks = append(checks, legChecks("test-browser", false)...)

	return append(checks,
		notNeeded("rerun", "ci-ok", "Refuse a re-run attempt of a merge-bot staging run", rerunReason, true),
		setup("ci-ok", "uses actions/checkout"),
		setup("ci-ok", "uses ./.github/actions/setup-bun"),
		// The runner runs packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts over its
		// browser-expected.json and its browser legs' evidence, as ci-ok-browser-rows.sh does, and
		// records exit 0 as passed and exit 1 as failed; any other exit, or no record, is missing.
		owed("browser-rows", "ci-ok", "Account for every browser target's rows", true, recorded("browser-rows")),
		owed("untouched", "ci-ok", "Judge the failed test legs against the group's change", false, recorded("untouched")),
		notNeeded("held", "ci-ok", "Withhold the verdict of a group the queue no longer holds", heldReason, true),
		owed("judge", "ci-ok", "Judge every job of this run", true, runnerJudge))
}()

// Workflow is ci.yaml's jobs in file order, each with its steps labelled.
type Workflow struct {
	Jobs []WorkflowJob
}

// WorkflowJob is one job of a workflow: its key, its name, its if:, the jobs it needs and its
// steps.
type WorkflowJob struct {
	Key   string
	Name  string
	If    string
	Needs []string
	Steps []WorkflowStep
}

// WorkflowStep is one step: its label (stepLabel), the action it uses without its ref ("" for a
// run step), and whether a failure of it leaves its job failed (no continue-on-error that holds
// on the group route).
type WorkflowStep struct {
	Label           string
	Uses            string
	ContinueOnError bool
}

type rawStep struct {
	Name            string         `yaml:"name"`
	ID              string         `yaml:"id"`
	Uses            string         `yaml:"uses"`
	Run             string         `yaml:"run"`
	With            map[string]any `yaml:"with"`
	ContinueOnError any            `yaml:"continue-on-error"`
}

type rawJob struct {
	Name  string    `yaml:"name"`
	If    any       `yaml:"if"`
	Needs any       `yaml:"needs"`
	Steps []rawStep `yaml:"steps"`
}

// stepLabel names a step as RequiredChecks does: its name; for a step with none, `uses <action>`
// without the action's ref, then for a cache step the literal head of its key, then ` #<id>` where
// it has an id; for an unnamed run step, `run <first line>`. A run's steps are labelled by their
// place in its own ci.yaml (LoadNative), since GitHub names an unnamed step by its action alone.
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
	default:
		first, _, _ := strings.Cut(strings.TrimSpace(s.Run), "\n")
		label = "run " + first
	}
	if s.ID != "" {
		label += " #" + s.ID
	}
	return label
}

// ParseWorkflow reads a workflow file's jobs in order. It refuses a job with two steps of one
// label, since no entry could then name either.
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
			action, _, _ := strings.Cut(s.Uses, "@")
			job.Steps = append(job.Steps, WorkflowStep{Label: label, Uses: action, ContinueOnError: continuesOnGroupRoute(s.ContinueOnError)})
		}
		w.Jobs = append(w.Jobs, job)
	}
	return w, nil
}

// Job is the job of that key, or nil.
func (w Workflow) Job(key string) *WorkflowJob {
	for i := range w.Jobs {
		if w.Jobs[i].Key == key {
			return &w.Jobs[i]
		}
	}
	return nil
}

// GroupJobs are the jobs whose if: can hold on a push or a merge_group: a job is left out only
// where its if: is false for both events (AdmitsEvent).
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

// continuesOnGroupRoute says the step's continue-on-error holds on both group events: true, or an
// expression true for each.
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
