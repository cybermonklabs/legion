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

func (c StagingConfig) recoveryOf(jobs []RunJob, failures []FailedJob) Recovery {
	// The publisher's job is read this way only where the run lists it once: two jobs of that
	// name are no publisher, and a cancellation of either must run the group again.
	publisher := c.reportJobs(jobs) == 1
	verdictJob := c.VerdictJob
	if SingleJobRun(c, jobs, func(j RunJob) string { return j.Name }) {
		verdictJob = ""
	}
	restart, setup, test := false, false, false
	var setupWorks []string
	for _, job := range jobs {
		// The report job publishes results and runs no test of the group, so neither its
		// cancellation nor its failure asks for the group to run again.
		if c.ExemptJob != "" && job.Name == c.ExemptJob || publisher && c.reports(job.Name) {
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
		if verdictJob != "" && job.Name == verdictJob {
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
		if c.ExemptJob != "" && job.Name == c.ExemptJob || publisher && c.reports(job.Name) {
			continue
		}
		if cievidence.Conclusion(job.Conclusion).Class() == cievidence.ClassCancelled || lostStagingRunner(job) ||
			(cievidence.Conclusion(job.Conclusion).IsExactFailure() && job.Name != verdictJob) {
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

// IsSetupStep classifies a step in the recorded run's layout.
func (c StagingConfig) IsSetupStep(name string, single bool) bool {
	steps := c.SetupSteps
	if single {
		steps = c.SingleSetupSteps
	}
	return slices.Contains(steps, name) || slices.Contains(steps, stagingStepName(name))
}

// GitHub prefixes cleanup steps with "Post " and may append a ref to an unnamed action.
func stagingStepName(name string) string {
	name = strings.TrimPrefix(name, "Post ")
	if strings.HasPrefix(name, "Run ") {
		name, _, _ = strings.Cut(name, "@")
	}
	return name
}
