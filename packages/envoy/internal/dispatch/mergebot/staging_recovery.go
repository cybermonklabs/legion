package mergebot

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
)

// Recovery names cancelled work that needs a new push of the same staging commit.
type Recovery struct {
	Restart bool
	Works   []string // sorted job names
}

// Only the split layout has an aggregate failure which can be skipped during recovery.
func aggregateFailureJob(name string) bool { return name == CIOKCheck }

func recoveryOf(jobs []RunJob, failures []FailedJob) Recovery {
	restart, setup, test := false, false, false
	var setupWorks []string
	for _, job := range jobs {
		// The run's private-names is no recovery evidence: a failure of it is the members' own
		// text, which a restart cannot erase, so the run stays red as the staging step reads it.
		if job.Name == PrivateNamesCheck {
			continue
		}
		if cievidence.Conclusion(job.Conclusion).IsExactTimeout() {
			// A known job timeout is failed test work even when fail-fast
			// cancelled its siblings. It cannot be erased by a restart.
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
	// A setup failure must not turn an unexplained test failure into a rerun.
	if setup && test {
		return Recovery{}
	}
	if !restart && !setup {
		return Recovery{}
	}
	works := setupWorks
	for _, job := range jobs {
		if job.Name == PrivateNamesCheck {
			continue
		}
		if cievidence.Conclusion(job.Conclusion).Class() == cievidence.ClassCancelled || lostStagingRunner(job) ||
			(cievidence.Conclusion(job.Conclusion).IsExactFailure() && !aggregateFailureJob(job.Name)) {
			works = append(works, job.Name)
		}
	}
	slices.Sort(works)
	return Recovery{Restart: true, Works: slices.Compact(works)}
}

// failedInSetupOnly matches setup evidence to one known check run, never a display name.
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

// These are step names GitHub lists on a staging push using the split CI workflow.
// A setup step prepares the runner or its services, reads the run's selection, or uploads
// evidence. ci-route.test.sh checks each workflow's setup and work inventories against its push.
var stagingSetupSteps = [...]string{
	// GitHub's own steps: it starts a job's services in Initialize containers, logging in to their
	// image registry there, stops them in Stop containers and cleans the runner in Complete job.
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
	"Install the prepush strace recorder",
	"Pull the test container images",
	"Check the test Docker's contract",
	"Read the service's settings back",
	"Check the service allows the tests' Dispatch processes",
	// The queue-hold reads (group-held.sh): a staging push tests no queue group, so each exits 0, and
	// a failure of one is the runner's or git's, not the members' change.
	"Stop when the queue no longer holds this run's group",
	"Start no tests for a group the queue no longer holds",
	"Withhold the verdict of a group the queue no longer holds",
	"Keep this leg's evidence",
	// It only warns when the leg's upload did not succeed, which the members' change does not decide.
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

// GitHub prefixes cleanup steps with "Post " and may append a ref to an unnamed action.
func stagingStepName(name string) string {
	name = strings.TrimPrefix(name, "Post ")
	if strings.HasPrefix(name, "Run ") {
		name, _, _ = strings.Cut(name, "@")
	}
	return name
}
