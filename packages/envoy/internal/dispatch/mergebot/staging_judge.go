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

// SelectionReportJob publishes evidence but does not test the staging.
const SelectionReportJob = "selection-report"

// stagingJobViews separates test work from the advisory relay. An unfinished relay still makes
// the jobs listing incomplete, but its outcome never enters the verdict or recovery.
func stagingJobViews(jobs []RunJob, head string) ([]RunJob, RunState) {
	relayPending := false
	tests := slices.DeleteFunc(jobs, func(job RunJob) bool {
		if job.Name != SelectionReportJob {
			return false
		}
		relayPending = relayPending || job.Status != "completed"
		return true
	})
	if relayPending {
		return tests, RunIncomplete
	}
	return tests, judgeRun(tests, head)
}

// judgeRun reads a staging run's verdict as main's ruleset reads a merge group's: ci-ok, once, at
// the staging head, once every job of the run completed. ci-ok carries the private-names
// verdict, and selection-report only publishes evidence. A run GitHub ended failed is red
// (the staging step's run conclusion). A missing verdict or unknown conclusion is not green.
func judgeRun(jobs []RunJob, head string) RunState {
	ci, red := false, false
	for _, job := range jobs {
		if job.Status != "completed" {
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
		if job.Name == CIOKCheck {
			// ci-ok judges the run it ran in, so it must have run at the tree staged.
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

func retryPairs(ctx context.Context, f FlakyRecord, repo string, c Cause, retried []string, failure FailureContext) ([]RetryPair, error) {
	if c.Unknown != "" || !c.Complete || f == nil || failure.Run <= 0 || failure.StartedAt.IsZero() {
		return nil, nil
	}
	verdict, _ := c.Verdict()
	if verdict != CauseLeaves && verdict != CauseSplits {
		return nil, nil
	}
	var pairs []RetryPair
	for _, target := range c.Targets {
		if len(target.Members) == 0 {
			continue
		}
		if len(target.Keys) == 0 || slices.Contains(retried, target.Label) {
			return nil, nil
		}
		for _, key := range target.Keys {
			ok, err := f.Confirmed(ctx, repo, target.Label, key, failure.Run, failure.StartedAt)
			if err != nil || !ok {
				return nil, err
			}
			pair := RetryPair{Target: target.Label, Key: key, Members: slices.Clone(target.Members)}
			if !slices.ContainsFunc(pairs, func(p RetryPair) bool {
				return p.Target == pair.Target && p.Key == pair.Key && slices.Equal(p.Members, pair.Members)
			}) {
				pairs = append(pairs, pair)
			}
		}
	}
	return pairs, nil
}

func admitRetry(staging Staging, push StagingPush, run RunState, retryCause Cause, executed []ExecutedTarget) (bool, Cause) {
	merged := retryCause
	if run == RunGreen {
		merged = Cause{Complete: true}
	} else {
		merged.Targets = slices.Clone(retryCause.Targets)
	}
	all := true
	for _, pair := range push.Retry {
		passed := retryTargetPassed(pair, executed, earlierRetryPass(staging, push, pair))
		if passed {
			continue
		}
		all = false
		merged.Targets = append(merged.Targets, CauseTarget{Label: pair.Target, Status: "FAILED", Members: slices.Clone(pair.Members), Keys: []string{pair.Key}})
	}
	return run == RunGreen && all, merged
}

type causeCache struct {
	failures map[runKey]RunFailures
	changes  map[headKey]MemberChange
	change   func(context.Context, QueueEntry) (MemberChange, error)
}

// causeOf reads exact run/attempt evidence for known members, without queue
// inference or the pod clock. A partial file set retains the targets it does know.
func causeOf(ctx context.Context, reads CauseReads, repo string, run GroupRun, members []QueueEntry, cache *causeCache) (Cause, error) {
	failures, err := readRunFailures(ctx, reads, repo, run, cache)
	if err != nil {
		return Cause{}, err
	}
	return causeFromFailures(ctx, reads, repo, failures, members, cache)
}

func stagingCauseOf(ctx context.Context, reads CauseReads, repo string, run GroupRun, members []QueueEntry, cache *causeCache) (Cause, error) {
	failures, err := readRunFailures(ctx, reads, repo, run, cache)
	if err != nil {
		return Cause{}, err
	}
	if slices.ContainsFunc(failures.Jobs, func(job FailedJob) bool { return job.SetupOnly }) {
		// The cached listing stays whole: drop setup-only jobs from a copy.
		failures.Jobs = slices.DeleteFunc(slices.Clone(failures.Jobs), func(job FailedJob) bool { return job.SetupOnly && job.TargetsFile == nil })
		// Like cancelled work, setup that never ran its tests forbids landing,
		// but cannot erase a test target's independently known attribution.
		failures.Cancelled = true
	}
	return causeFromFailures(ctx, reads, repo, failures, members, cache)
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

func causeFromFailures(ctx context.Context, reads CauseReads, repo string, failures RunFailures, members []QueueEntry, cache *causeCache) (Cause, error) {
	if cache.changes == nil {
		cache.changes = map[headKey]MemberChange{}
	}
	if !slices.ContainsFunc(failures.Jobs, func(job FailedJob) bool { return job.TargetsFile != nil }) {
		cause := FindCause(failures.Jobs, nil)
		cause.Cancelled = failures.Cancelled
		return cause, nil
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
				cause := FindCause(failures.Jobs, changes)
				cause.Cancelled = failures.Cancelled
				return cause, err
			}
			cache.changes[head] = change
		}
		changes = append(changes, change)
	}
	cause := FindCause(failures.Jobs, changes)
	cause.Cancelled = failures.Cancelled
	return cause, nil
}
