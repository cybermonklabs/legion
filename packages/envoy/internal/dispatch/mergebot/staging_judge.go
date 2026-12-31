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

// StagingCIIndex returns the index of the native ci job, alone or with both
// skipped package jobs, or -1 for any other layout. The caller judges ci itself.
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

func judgeRun(jobs []RunJob, head string) RunState {
	verdict := VerdictJobName(
		slices.ContainsFunc(jobs, func(j RunJob) bool { return j.Name == CIOKCheck }),
		StagingCIIndex(jobs) >= 0,
	)
	if verdict == "" {
		return RunIncomplete
	}
	ci, red := false, false
	for _, job := range jobs {
		if job.Status != "completed" {
			return RunIncomplete
		}
		if verdict == CIOKCheck && (job.Name == CICheck || job.Name == preparePackagesJob || job.Name == packagePartJob) {
			return RunIncomplete
		}
		if job.Name == PrivateNamesCheck {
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
	failures map[stagingEvidenceKey]RunFailures
	changes  map[headKey]MemberChange
	change   func(context.Context, QueueEntry) (MemberChange, error)
}

func stagingCauseOf(ctx context.Context, reads CauseReads, repo string, run GroupRun, members []QueueEntry, timedOut string, cache *causeCache) (Cause, error) {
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
	return failures.stagingCause(changes, nil, timedOut), nil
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
