package mergebot

import (
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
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
		if job.Name == StagingCIOKCheck {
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
		if cievidence.Conclusion(job.Conclusion).Class() == cievidence.ClassCancelled || lostStagingRunner(job) ||
			(cievidence.Conclusion(job.Conclusion).IsExactFailure() && job.Name != StagingCIOKCheck) {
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
// Sources: GitHub runner setup, ci.yaml and the workflows/actions it calls.
var stagingSetupSteps = [...]string{
	"Set up job",
	"Download this run's selection",
	"Pull the test container images",
	"Run ./.github/actions/install-codex",
	"Run ./.github/actions/install-model-tools",
	"Run ./.github/actions/install-tmux",
	"Run ./.github/actions/install-zsh",
	"Run docker/setup-buildx-action",
	"Install PostgreSQL 18, pgvector and pg_textsearch",
	"Set up Bazel and bazel-diff",
	"Generate en_US.UTF-8 where the runner lacks it",
	"Run actions/checkout",
	"Run actions/setup-go",
	"Run actions/setup-node",
	"Run actions/cache/restore",
	"Run actions/download-artifact",
	"Run docker/login-action",
	"Run ./.github/actions/setup-bun",
	"Run ./.github/actions/setup-bazel",
	"Run ./.github/actions/install-changie",
	"Run ./.github/actions/install-claude-code",
	"Run ./.github/actions/install-crane",
	"Run ./.github/actions/install-docker-plugin",
	"Run ./.github/actions/install-elan",
	"Run ./.github/actions/install-gotestsum",
	"Run ./.github/actions/install-helm",
	"Run ./.github/actions/install-jj",
	"Run ./.github/actions/install-omp",
	"Run ./.github/actions/install-pulumi",
	"Run ./.github/actions/install-uv",
	"Set up Bazel",
	"Set up Bazel for the selector harnesses",
	"Setup Bun",
	"Install dependencies",
	"Install pinned Quint for model replay",
	"Install Playwright Chromium",
	"Install PostgreSQL 18, pgvector and pg_textsearch (the launcher's TestPGDisk tests)",
	"Install the PostgreSQL 18 client (the API's restore test)",
	"Install the Pulumi CLI",
	"Install tmux",
	"Install zsh",
	"Install bazelisk and the Bazel .bazelversion names",
	"Ensure patch and jq are installed",
	"Run bun install --frozen-lockfile",
	"Run bun install --frozen-lockfile --ignore-scripts",
	"Pull test container images",
	"Pull the NATS test container images",
	"Pull the NATS and Postgres test container images",
	"Pull the NATS, PgBouncer and PostgreSQL 16 test container images",
	"Pre-pull the NATS image the reply-grant row runs",
	"Pre-pull the NATS image the credential tests run",
	"Download the binaries again, after a first attempt that did not complete",
	"Download the dashboard again, after a first attempt that did not complete",
	"Download every leg's blob report",
	"Download the legs' Bazel test logs",
	"Download the Go workspace's modules for legion-carry's offline build",
	"Download the docker provider plugin the live tests install",
	"Check out again, after a first attempt that did not complete",
	"Fetch history for HEAD's contract entries in main's merge order",
	"Fetch main's history and the release tags, without their files",
	"Restore the Go fuzz corpus",
	"Restore the first-rollout build",
	"Restore the previous build",
	"Fetch the base commits the daemon API contract check, ShellCheck and the quality report read",
}

// StagingSetupStep recognizes only the infrastructure steps recovery owns.
func StagingSetupStep(name string) bool {
	if strings.HasPrefix(name, "Run ") {
		name, _, _ = strings.Cut(name, "@")
	}
	return slices.Contains(stagingSetupSteps[:], name)
}

// stagingRefOf admits only this staging's canonical two-level ref and a positive
// push number that fits an int. The caller also checks that this push was sent.
func stagingRefOf(id uuid.UUID, branch string) (int, bool) {
	tail, ok := strings.CutPrefix(branch, "automation/merge-bot/")
	if !ok {
		return 0, false
	}
	staging, number, ok := strings.Cut(tail, "/")
	if !ok || staging != id.String() || number == "" || number[0] < '1' || number[0] > '9' {
		return 0, false
	}
	for _, digit := range number {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(number)
	return n, err == nil
}
