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
		if job.Name == CIOKCheck {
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
			(cievidence.Conclusion(job.Conclusion).IsExactFailure() && job.Name != CIOKCheck) {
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

// These are workflow step identities, not words searched in a failure message.
// Unnamed actions use GitHub's "Run <uses>" name, with the pinned ref removed.
// Each is a step the bot's push run of ci.yaml runs, in ci.yaml or a workflow it calls, that
// prepares the runner, its tools, caches, images or service, reads what the run already
// selected, or uploads evidence earlier steps wrote: its failure comes from outside the members'
// change. ci-route.test.sh (StagingSetupSteps) places every step that push run runs here or in its
// own work, the runner's own steps included.
var stagingSetupSteps = [...]string{
	// GitHub's own steps: it starts a job's services in Initialize containers, logging in to their
	// image registry there, stops them in Stop containers and cleans the runner in Complete job.
	"Set up job",
	"Initialize containers",
	"Stop containers",
	"Complete job",
	// Checkout and toolchains.
	"Run actions/checkout",
	"Run actions/setup-go",
	"Run actions/setup-node",
	"Run ./.github/actions/setup-bun",
	"Set up Bazel",
	"Set up Bazel and bazel-diff",
	"Set up Go for the graph checks",
	"Set up Bazel for the graph checks",
	// Caches, history and the earlier builds.
	"Run actions/cache/restore",
	"Make the module cache writable for the go-envoy-test restore",
	"Make the module cache writable for the go-envoy-race restore",
	"Make the module cache writable for the go-envoy-infra restore",
	"Point the darwin vet at its build cache",
	"Fetch main's history and the release tags, without their files",
	"Resolve the earlier Dispatch builds",
	"Keep the restored rollback build apart from the previous release",
	// The run's own selection.
	"Download this run's selection",
	"Read what this leg's part needs",
	// Tools.
	"Run ./.github/actions/install-changie",
	"Run ./.github/actions/install-claude-code",
	"Run ./.github/actions/install-codex",
	"Run ./.github/actions/install-crane",
	"Run ./.github/actions/install-docker-plugin",
	"Run ./.github/actions/install-elan",
	"Run ./.github/actions/install-helm",
	"Run ./.github/actions/install-jj",
	"Run ./.github/actions/install-model-tools",
	"Run ./.github/actions/install-omp",
	"Run ./.github/actions/install-pulumi",
	"Run ./.github/actions/install-tmux",
	"Run ./.github/actions/install-uv",
	"Run ./.github/actions/install-zsh",
	"Run docker/setup-buildx-action",
	"Hand the live tests the docker provider plugin",
	"Generate en_US.UTF-8 where the runner lacks it",
	"Install pinned Quint for model replay",
	"Install the prepush strace recorder",
	"Run bun install --frozen-lockfile --ignore-scripts",
	// Images and the job's service.
	"Pull the test container images",
	"Pull test container images",
	"Read the service's settings back",
	"Check the service allows the tests' Dispatch processes",
	"Check the service allows this lane's Dispatch processes",
	"Postgres service version",
	// Probes started before the tests.
	"Record the runner's facts and start its CPU sample",
	"Sample the service's connections while the unit tests run",
	"Time round trips to the idle service and start the round-trip probe",
	// Uploads of evidence the steps before them wrote, which GitHub's artifact service fails, as it
	// did answering HTML at FinalizeArtifact (INFRA-6469). The leg's upload finds no file only as a
	// warning. The go test events' upload fails on none: in envoy-go's legs the events check before
	// it fails that first, as the leg's own; in envoy-go-race-docs, which has no such check, a leg
	// that wrote no events reads as setup, so the staging runs again within recovery's bound and
	// never lands on that failure.
	"Keep this leg's evidence",
	"Upload the go test events",
	// The failed-target file's upload runs only when the writer wrote the file, so only the
	// artifact service fails it.
	"Keep this leg's failed targets for the merge bot",
}

// StagingSetupStep recognizes only the infrastructure steps recovery owns. GitHub lists the
// cleanup half of a step, an action's post hook, as "Post <step>": it is setup where its step is.
func StagingSetupStep(name string) bool {
	name = strings.TrimPrefix(name, "Post ")
	if strings.HasPrefix(name, "Run ") {
		name, _, _ = strings.Cut(name, "@")
	}
	return slices.Contains(stagingSetupSteps[:], name)
}
