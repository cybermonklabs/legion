package mergebot

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
)

type RunState string

const (
	RunIncomplete RunState = "incomplete"
	RunGreen      RunState = "green"
	RunRed        RunState = "red"
)

const StagingRunEvent = "push"

// StagingCIIndex returns the index of the run's single job, or -1 where the run has another
// layout. One rule answers for every reader of a staging run's job list: the run lists the
// configured single job; it may list the publisher's report job, once, beside it; and it may list
// the package jobs of the split test selection, where every one of them is there, skipped with no
// steps, and carries the single job's head. A run that lists the configured verdict job, or the
// exempt job, is a run of the split workflow, which this reader does not answer for, and where
// the two settings name one job, only a run that lists that job alone is a one-job run.
func (c StagingConfig) StagingCIIndex(jobs []RunJob) int {
	if c.SingleJob == "" {
		return -1
	}
	if c.SingleJob == c.VerdictJob {
		if len(jobs) == 1 && jobs[0].Name == c.SingleJob {
			return 0
		}
		return -1
	}
	ci, published := -1, 0
	packages := make([]int, 0, len(c.PackageJobs))
	for index, job := range jobs {
		switch {
		case job.Name == c.SingleJob:
			if ci >= 0 {
				return -1
			}
			ci = index
			continue
		case c.VerdictJob != "" && job.Name == c.VerdictJob:
			return -1
		case c.reports(job.Name):
			// Nothing tells two jobs of the publisher's name apart, and one of them may run tests
			// of the group, so a run lists the publisher once.
			if published++; published > 1 {
				return -1
			}
			continue
		case slices.Contains(c.PackageJobs, job.Name):
			// The package jobs run nothing on a staging push: the run lists them skipped, with no
			// steps. One that ran, or ran at another head, is a layout this reader does not know.
			if job.Status != "completed" || !cievidence.Conclusion(job.Conclusion).RanNothing() || job.Steps != 0 {
				return -1
			}
			if slices.ContainsFunc(packages, func(other int) bool { return jobs[other].Name == job.Name }) {
				return -1
			}
			packages = append(packages, index)
		default:
			return -1
		}
	}
	if ci < 0 || (len(packages) != 0 && len(packages) != len(c.PackageJobs)) {
		// A run lists every package job or none: one of them alone is a layout this reader does
		// not know, since the other may have run the group's tests.
		return -1
	}
	head := jobs[ci].HeadSHA
	for _, index := range packages {
		if head == "" || jobs[index].HeadSHA != head {
			return -1
		}
	}
	return ci
}

// reports names the one job the run may list beside the jobs that give the verdict. It publishes
// the run's results and tests nothing of the group.
func (c StagingConfig) reports(name string) bool {
	// A name under both settings is no publisher: an exempt job must complete and leave the run
	// green, so reading it as the publisher would land a run that job failed.
	return c.ReportJob != "" && c.ReportJob != c.ExemptJob && name == c.ReportJob
}

// reportJobs counts the jobs of the run that carry the configured report job's name.
func (c StagingConfig) reportJobs(jobs []RunJob) int {
	n := 0
	for _, job := range jobs {
		if c.reports(job.Name) {
			n++
		}
	}
	return n
}

// reportFailure names the report job that did not pass, and how it ended, for a run that
// failedOnlyInReport answers for: the cause of such a run keeps which job failed.
func (c StagingConfig) reportFailure(jobs []RunJob) (name, conclusion string) {
	for _, job := range jobs {
		if c.reports(job.Name) && cievidence.Conclusion(job.Conclusion).Class() != cievidence.ClassPass {
			return job.Name, job.Conclusion
		}
	}
	return "", ""
}

// failedOnlyInReport reports whether the report job is the only job of the run that did not pass,
// while the rest of the run is a green run of the staging's own head. The report job's failure
// says nothing about the group's own tests, so the staging lands on the verdict job's result and
// the run's failure is recorded as the run's cause. The rest of the run must give that verdict:
// the jobs without the report job are judged exactly as any run is (JudgeRun), so a verdict job
// that is missing, skipped, repeated, unfinished or run at another head lands nothing, and any
// other job that did not pass, the exempt job too, keeps the staging red with the report job's
// failure beside it.
func (c StagingConfig) failedOnlyInReport(jobs []RunJob, head string) bool {
	if c.ReportJob == "" {
		return false
	}
	if c.reportJobs(jobs) != 1 {
		// Two jobs of the configured name are no publisher: one of them may run tests of the
		// group, and nothing tells them apart.
		return false
	}
	report := false
	rest := make([]RunJob, 0, len(jobs))
	for _, job := range jobs {
		if !c.reports(job.Name) {
			// Every other job must have passed, the exempt job too: the run's own conclusion is
			// red for a failure of any of them, and only the report job's is read this way.
			if job.Status != "completed" {
				return false
			}
			switch cievidence.Conclusion(job.Conclusion).Class() {
			case cievidence.ClassPass, cievidence.ClassNoResult:
			default:
				return false
			}
			rest = append(rest, job)
			continue
		}
		if job.Status != "completed" || job.Conclusion == "" {
			// An unfinished report job, or one whose conclusion was not read, ends no run: the
			// staging waits for it as for any job.
			return false
		}
		switch cievidence.Conclusion(job.Conclusion).Class() {
		case cievidence.ClassPass, cievidence.ClassNoResult:
			// A skipped report job gives no failure to read past.
		default:
			report = true
		}
	}
	return report && c.JudgeRun(rest, head) == RunGreen
}

// JudgeRun reads the staging's exact head and the configured verdict job, or the single job of a
// run this reader knows the layout of (StagingCIIndex). Any job that is not exempt and failed or
// was cancelled makes the run red.
func (c StagingConfig) JudgeRun(jobs []RunJob, head string) RunState {
	verdict := c.VerdictJob
	if verdict == "" || !slices.ContainsFunc(jobs, func(j RunJob) bool { return j.Name == verdict }) {
		verdict = ""
		if c.StagingCIIndex(jobs) >= 0 {
			verdict = c.SingleJob
		}
	}
	if verdict == "" {
		return RunIncomplete
	}
	ci, red := false, false
	for _, job := range jobs {
		if job.Status != "completed" {
			return RunIncomplete
		}
		if c.VerdictJob != "" && verdict == c.VerdictJob && verdict != c.SingleJob &&
			(job.Name == c.SingleJob || slices.Contains(c.PackageJobs, job.Name)) {
			// A run that gives its verdict in the split workflow's job runs no job of the one-job
			// workflow beside it: a run that lists both is a layout this reader does not know.
			return RunIncomplete
		}
		if c.ExemptJob != "" && job.Name == c.ExemptJob {
			continue
		}
		class := cievidence.Conclusion(job.Conclusion).Class()
		switch class {
		case cievidence.ClassPass, cievidence.ClassNoResult:
		default:
			red = true
		}
		if job.Name == verdict {
			if class == cievidence.ClassNoResult || job.Conclusion == "" || ci || head == "" || job.HeadSHA != head {
				return RunIncomplete
			}
			ci = true
		}
	}
	if !ci {
		return RunIncomplete
	}
	if red {
		return RunRed
	}
	return RunGreen
}

type causeCache struct {
	failures map[runKey]RunFailures
	changes  map[headKey]MemberChange
	change   func(context.Context, QueueEntry) (MemberChange, error)
}

func stagingCauseOf(ctx context.Context, reads CauseReads, repo string, run GroupRun, members []QueueEntry, cache *causeCache, readBase func() []BaseFile) (Cause, error) {
	failures, err := readRunFailures(ctx, reads, repo, run, cache)
	if err != nil {
		return Cause{}, err
	}
	var changes []MemberChange
	if failures.usesMemberChanges() {
		changes, err = causeMemberChanges(ctx, reads, repo, members, cache)
		if err != nil {
			return Cause{}, err
		}
	}
	var base []BaseFile
	if readBase != nil && failures.hasFailureRecords() {
		base = readBase()
	}
	return failures.StagingCause(changes, base), nil
}

func (f RunFailures) StagingCause(changes []MemberChange, base []BaseFile) Cause {
	if slices.ContainsFunc(f.Jobs, func(job FailedJob) bool { return job.SetupOnly }) {
		// The cached listing stays whole: drop setup-only jobs from a copy.
		f.Jobs = slices.DeleteFunc(slices.Clone(f.Jobs), func(job FailedJob) bool { return job.SetupOnly && !job.Evidence.Present() })
		// Like cancelled work, setup that never ran its tests forbids landing,
		// but cannot erase a test target's independently known attribution.
		f.Cancelled = true
	}
	cause := FindStagingCause(f.Jobs, changes, base)
	cause.Cancelled = f.Cancelled
	return cause
}

func readRunFailures(ctx context.Context, reads CauseReads, repo string, run GroupRun, cache *causeCache) (RunFailures, error) {
	if cache.failures == nil {
		cache.failures = map[runKey]RunFailures{}
	}
	key := runKey{run.ID, max(run.Attempt, 1)}
	failures, held := cache.failures[key]
	if !held {
		var err error
		failures, err = reads.FailedTargets(ctx, repo, run)
		if err != nil {
			return RunFailures{}, err
		}
		cache.failures[key] = failures
	}
	return failures, nil
}

func (f RunFailures) cause(changes []MemberChange) Cause {
	cause := FindCause(f.Jobs, changes)
	cause.Cancelled = f.Cancelled
	return cause
}

func (f RunFailures) usesMemberChanges() bool {
	return slices.ContainsFunc(f.Jobs, func(job FailedJob) bool { return job.Evidence.File.usesMemberChanges() })
}

func causeFromFailures(ctx context.Context, reads CauseReads, repo string, failures RunFailures, members []QueueEntry, cache *causeCache) (Cause, error) {
	changes, err := causeMemberChanges(ctx, reads, repo, members, cache)
	return failures.cause(changes), err
}

func causeMemberChanges(ctx context.Context, reads CauseReads, repo string, members []QueueEntry, cache *causeCache) ([]MemberChange, error) {
	if cache.changes == nil {
		cache.changes = map[headKey]MemberChange{}
	}
	var changes []MemberChange
	if len(members) == 0 {
		changes = append(changes, MemberChange{Truncated: true})
	}
	for _, m := range members {
		if m.Number == 0 || m.Head == "" {
			changes = append(changes, MemberChange{Number: m.Number, Truncated: true})
			break
		}
		head := headKey{m.Number, m.Head}
		change, held := cache.changes[head]
		if !held {
			var err error
			if cache.change != nil {
				change, err = cache.change(ctx, m)
			} else {
				change, err = reads.Changes(ctx, repo, m.Number, m.Head)
			}
			if err != nil {
				return changes, err
			}
			cache.changes[head] = change
		}
		changes = append(changes, change)
	}
	return changes, nil
}
