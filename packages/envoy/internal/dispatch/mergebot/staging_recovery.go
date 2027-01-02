package mergebot

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
)

// Recovery names cancelled work that needs a new push of the same staging commit.
type Recovery struct {
	Restart bool
	Works   []string
}

func aggregateFailureJob(name string) bool { return name == CIOKCheck }

func recoveryOf(jobs []RunJob, failures []FailedJob) Recovery {
	restart, setup, test := false, false, false
	var setupWorks []string
	for _, job := range jobs {
		if cievidence.Conclusion(job.Conclusion).IsExactTimeout() {
			return Recovery{}
		}
		if cievidence.Conclusion(job.Conclusion).IsExactFailure() && job.FailedInGroupsStep {
			return Recovery{}
		}
		class := cievidence.Conclusion(job.Conclusion).Class()
		if class == cievidence.ClassCancelled || lostStagingRunner(job) {
			restart = true
		}
		if aggregateFailureJob(job.Name) {
			if cievidence.Conclusion(job.Conclusion).IsExactFailure() && failedInSetupOnly(failures, job.CheckRunID) {
				setup = true
				setupWorks = append(setupWorks, job.Name)
			}
			continue
		}
		if lostStagingRunner(job) {
			continue
		}
		if job.Conclusion == "" {
			continue
		}
		switch class {
		case cievidence.ClassPass, cievidence.ClassNoResult, cievidence.ClassCancelled:
			continue
		}
		knownSetup := failedInSetupOnly(failures, job.CheckRunID)
		setup = setup || knownSetup
		test = test || !knownSetup
	}
	if setup && test {
		return Recovery{}
	}
	if !restart && !setup {
		return Recovery{}
	}
	works := setupWorks
	for _, job := range jobs {
		if cievidence.Conclusion(job.Conclusion).Class() == cievidence.ClassCancelled || lostStagingRunner(job) ||
			(cievidence.Conclusion(job.Conclusion).IsExactFailure() && !aggregateFailureJob(job.Name)) {
			works = append(works, job.Name)
		}
	}
	slices.Sort(works)
	return Recovery{Restart: true, Works: slices.Compact(works)}
}

func failedInSetupOnly(failures []FailedJob, id int64) bool {
	return id > 0 && slices.ContainsFunc(failures, func(failure FailedJob) bool { return failure.CheckRunID == id && failure.SetupOnly })
}

func lostStagingRunner(job RunJob) bool {
	return cievidence.Conclusion(job.Conclusion).IsExactFailure() && (job.Steps == 0 || job.FailedSteps == 0)
}

// noResultRun reports a run conclusion that tested nothing (spec R5): GitHub ended the run
// cancelled, stale or startup_failure. It blames no member, and the staging tests the same commit
// again, as after an outside cancel.
func noResultRun(conclusion string) bool {
	switch cievidence.Conclusion(conclusion) {
	case cievidence.ConclusionCancelled, cievidence.ConclusionStale, cievidence.ConclusionStartupFailure:
		return true
	}
	return false
}

var stagingSetupSteps = [...]string{
	"Set up job",
	"Initialize containers",
	"Stop containers",
	"Complete job",
	"Run actions/checkout",
	"Read the Go version go.work names",
	"Run actions/setup-node",
	"Run ./.github/actions/setup-bun",
	"Set up Bazel",

	"Set up Bazel for the graph checks",
	"Run actions/cache/restore",
	"Make the module cache writable for the go-envoy-test restore",
	"Make the module cache writable for the go-envoy-race restore",
	"Make the module cache writable for the go-envoy-infra restore",
	"Point the darwin vet at its build cache",
	"Fetch HEAD's and main's history, without their files",
	"Resolve the earlier Dispatch builds",
	"Download this run's selection",
	"Give Bazel the staged change base",
	"Stage the base files used by sandboxed tests",
	"Read what this leg's part needs",
	"Read whether this leg runs a test that reads the build graph",
	"Write the build graph for this leg's tests that read it",
	"Run ./.github/actions/install-changie",
	"Run ./.github/actions/install-crane",
	"Run ./.github/actions/install-docker-plugin",
	"Run ./.github/actions/install-elan",
	"Run ./.github/actions/install-helm",
	"Run ./.github/actions/install-jj",
	"Run ./.github/actions/install-pulumi",
	"Run ./.github/actions/install-tmux",
	"Run ./.github/actions/install-uv",
	"Run ./.github/actions/install-zsh",
	"Hand the live tests the docker provider plugin",
	"Generate en_US.UTF-8 where the runner lacks it",
	"Pull the test container images",
	"Check the test Docker's contract",
	"Read the service's settings back",
	"Check the service allows the tests' Dispatch processes",
	"Stop when the queue no longer holds this run's group",
	"Start no tests for a group the queue no longer holds",
	"Withhold the verdict of a group the queue no longer holds",
	"Keep this leg's evidence",
	"Warn that this leg's evidence was not kept",
}

var oneJobStagingSetupSteps = [...]string{
	"Set up job",
	"Complete job",
	"Run actions/checkout",
	"Run ./.github/actions/setup-bazel",
	"Run actions/upload-artifact",
}

// StagingSetupStep recognizes infrastructure steps of the split CI workflow.
func StagingSetupStep(name string) bool {
	return slices.Contains(stagingSetupSteps[:], stagingStepName(name))
}

// OneJobStagingSetupStep recognizes infrastructure steps of the one-job CI workflow.
func OneJobStagingSetupStep(name string) bool {
	return slices.Contains(oneJobStagingSetupSteps[:], stagingStepName(name))
}

func stagingStepName(name string) string {
	name = strings.TrimPrefix(name, "Post ")
	if strings.HasPrefix(name, "Run ") {
		name, _, _ = strings.Cut(name, "@")
	}
	return name
}
