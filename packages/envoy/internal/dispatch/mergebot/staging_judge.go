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

const (
	preparePackagesJob = "prepare-packages"
	packagePartJob     = "package-part"
)

// StagingCIIndex returns the index of the native ci job, alone or with both skipped package jobs,
// or -1 for any other layout. It reads where a Legion run keeps its failed-test file, never a
// verdict: the GitHub tester judges a staging by the checks of its list (judgeStagingChecks).
func StagingCIIndex(jobs []RunJob) int {
	if len(jobs) == 1 && jobs[0].Name == CICheck {
		return 0
	}
	if len(jobs) != 3 || jobs[0].HeadSHA == "" {
		return -1
	}
	ci := -1
	var prepare, part bool
	for index, job := range jobs {
		if job.HeadSHA != jobs[0].HeadSHA {
			return -1
		}
		switch job.Name {
		case CICheck:
			ci = index
			continue
		case preparePackagesJob:
			prepare = true
		case packagePartJob:
			part = true
		default:
			return -1
		}
		if job.Status != "completed" || !cievidence.Conclusion(job.Conclusion).RanNothing() || job.Steps != 0 {
			return -1
		}
	}
	if !prepare || !part {
		return -1
	}
	return ci
}

type causeCache struct {
	failures map[stagingEvidenceKey]RunFailures
	changes  map[headKey]MemberChange
	change   func(context.Context, QueueEntry) (MemberChange, error)
}

func stagingCauseOf(ctx context.Context, reads CauseReads, repo string, run GroupRun, members []QueueEntry, timedOut string, cache *causeCache) (Cause, error) {
	return stagingCauseOfRuns(ctx, reads, repo, []GroupRun{run}, nil, members, timedOut, cache)
}

// stagingCauseOfRuns finds the cause of a red staging from the failed-test files of runs, the
// Actions run and attempt behind each failed check of its list, read as one run's failures: of
// each, the failed jobs behind listed, the check runs of those failed checks (behindChecks). With
// no run there is no file, so the cause is unknown. timedOut names a job that ended at its time
// limit.
func stagingCauseOfRuns(ctx context.Context, reads CauseReads, repo string, runs []GroupRun, listed []int64, members []QueueEntry, timedOut string, cache *causeCache) (Cause, error) {
	var failures RunFailures
	for _, run := range runs {
		read, err := readRunFailures(ctx, reads, repo, run, cache)
		if err != nil {
			return Cause{}, err
		}
		read = read.behindChecks(listed)
		failures.Jobs = append(slices.Clip(failures.Jobs), read.Jobs...)
		failures.Cancelled = failures.Cancelled || read.Cancelled
	}
	var changes []MemberChange
	if failures.usesMemberChanges() {
		var err error
		changes, err = causeMemberChanges(ctx, reads, repo, members, cache)
		if err != nil {
			return Cause{}, err
		}
	}
	return failures.stagingCause(changes, nil, timedOut), nil
}

// behindChecks keeps, of the failed jobs of one attempt, those whose check runs are among listed,
// the failed checks of a staging's list (spec R21): another failed job of the attempt, which no
// listed check is, does not explain its failure. Where a listed check of the attempt is no failed
// job of its own, it sums up the attempt's other jobs, as ci-ok does (the reader keeps no entry of
// it), and each failed job counts. Where the attempt holds none of listed, or the reader did not
// say which check runs it holds, each failed job counts too.
func (f RunFailures) behindChecks(listed []int64) RunFailures {
	here := slices.DeleteFunc(slices.Clone(listed), func(id int64) bool { return !slices.Contains(f.CheckRuns, id) })
	if len(here) == 0 {
		return f
	}
	for _, id := range here {
		if !slices.ContainsFunc(f.Jobs, func(job FailedJob) bool { return job.CheckRunID == id }) {
			return f
		}
	}
	// The cached listing stays whole: keep the jobs behind listed in a copy.
	f.Jobs = slices.DeleteFunc(slices.Clone(f.Jobs), func(job FailedJob) bool { return !slices.Contains(here, job.CheckRunID) })
	return f
}

func (f RunFailures) StagingCause(changes []MemberChange, base []BaseFile) Cause {
	return f.stagingCause(changes, base, "")
}

func (f RunFailures) stagingCause(changes []MemberChange, base []BaseFile, timedOut string) Cause {
	if slices.ContainsFunc(f.Jobs, func(job FailedJob) bool { return job.SetupOnly }) {
		// The cached listing stays whole: drop setup-only jobs from a copy.
		f.Jobs = slices.DeleteFunc(slices.Clone(f.Jobs), func(job FailedJob) bool { return job.SetupOnly && !job.Evidence.Present() })
		// Like cancelled work, setup that never ran its tests forbids landing,
		// but cannot erase a test target's independently known attribution.
		f.Cancelled = true
	}
	cause := findCause(f.Jobs, changes, true, validBaseFiles(base), timedOut)
	cause.Cancelled = f.Cancelled
	return cause
}

func readRunFailures(ctx context.Context, reads CauseReads, repo string, run GroupRun, cache *causeCache) (RunFailures, error) {
	if cache.failures == nil {
		cache.failures = map[stagingEvidenceKey]RunFailures{}
	}
	key := stagingEvidenceKey{run: runKey{run.ID, max(run.Attempt, 1)}, head: run.HeadSHA, base: run.BaseSHA}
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

type stagingEvidenceKey struct {
	run        runKey
	head, base string
}
