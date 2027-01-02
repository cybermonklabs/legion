package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ErrBuildCauseSuperseded is the journal's refusal to finalize a first run's comparison with the
// base after a later push of the staging: the second run, or another push, follows the run whose
// cause was to be finalized.
var ErrBuildCauseSuperseded = errors.New("a later push of the staging follows the run whose cause was to be finalized")

const pinnedBaseStall = "for 30 minutes after the run's result, the base builds that the first run's comparison read stayed unreadable or no longer gave the failures that it left out, so no cause could keep the failures that the base already has"

var errPinnedBaseLost = errors.New(pinnedBaseStall)

func pinnedBaseError(err error, age time.Duration) error {
	if age < StagingStallAfter {
		return err
	}
	return fmt.Errorf("%w: %w", errPinnedBaseLost, err)
}

func sameOmissions(a, b []OmittedTarget) bool {
	keys := func(list []OmittedTarget) []string {
		out := make([]string, len(list))
		for i, o := range list {
			out[i] = o.Job + "\x00" + o.Label
		}
		return slices.Compact(slices.Sorted(slices.Values(out)))
	}
	return slices.Equal(keys(a), keys(b))
}

func (t *BuildTester) firstRunComparison(ctx context.Context, s Staging, push StagingPush) ([]BuildEvent, *BuildEvent, error) {
	events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.NamedOf)
	if err != nil {
		return nil, nil, err
	}
	for i, e := range events {
		if e.Kind == BuildEvidence && e.Job == "" && e.BaseComparison != nil {
			return events, &events[i], nil
		}
	}
	return events, nil, nil
}

func (t *BuildTester) namedRunBase(ctx context.Context, s Staging, push StagingPush) (*BuildRunRef, error) {
	_, comparison, err := t.firstRunComparison(ctx, s, push)
	if err != nil || comparison == nil {
		return nil, err
	}
	return comparison.Base, nil
}

func (t *BuildTester) pinnedBaseFiles(ctx context.Context, s Staging, refs []BuildRunRef, age time.Duration) ([]BaseFile, *BuildRunRef, error) {
	base, baseBuild, unread, err := t.baseFilesAt(ctx, s, refs)
	if err == nil && len(unread) > 0 {
		err = fmt.Errorf("the full build on main at the base %s (staging %s, push %d) that the first run's comparison read gives no result there", s.BaseSHA, unread[0].Staging, unread[0].Push)
	}
	if err != nil {
		return nil, nil, pinnedBaseError(err, age)
	}
	return base, baseBuild, nil
}

func (t *BuildTester) comparedBaseFiles(ctx context.Context, s Staging, push StagingPush, pinned []BuildRunRef, age time.Duration) ([]BaseFile, *BuildRunRef, error) {
	if len(pinned) > 0 {
		return t.pinnedBaseFiles(ctx, s, pinned, age)
	}
	base, baseBuild, err := t.buildBaseFiles(ctx, s)
	if err != nil && age >= StagingStallAfter {
		t.log().Warn("dispatch: merge bot: the base's full builds stayed unread; the cause leaves out no failure of the base",
			"repo", s.Repo, "staging", s.ID, "push", push.N, "error", err)
		return nil, nil, nil
	}
	return base, baseBuild, err
}

func secondRunCause(cause Cause, first []BuildEvent, comparison *BuildEvent) Cause {
	if verdict, _ := cause.Verdict(); verdict != CauseLeaves {
		return cause
	}
	var omitted []OmittedTarget
	if comparison != nil {
		omitted = comparison.BaseComparison.Omitted
	}
	read, _ := replayResult(first)
	confirmed := map[string]bool{}
	for _, job := range read.Failures.Jobs {
		for _, label := range job.Failed {
			if !slices.ContainsFunc(omitted, func(o OmittedTarget) bool { return o.Job == job.Name && o.Label == label }) {
				confirmed[label] = true
			}
		}
	}
	cause.Targets = slices.Clone(cause.Targets)
	var once []string
	proven := false
	for i, target := range cause.Targets {
		switch {
		case len(target.Members) != 1:
		case confirmed[target.Label]:
			proven = true
		default:
			once = append(once, target.Label)
			cause.Targets[i].Members = nil
		}
	}
	if len(once) > 0 && !proven {
		why := fmt.Sprintf("%s failed first in the second run, so that one failure proves no cause", strings.Join(once, ", "))
		if cause.Unknown != "" {
			why = cause.Unknown + "; " + why
		}
		cause.Unknown, cause.UnknownNamesOnlyMembers, cause.UnknownJobsOnly = why, false, false
	}
	return cause
}

func (t *BuildTester) buildFailureCause(ctx context.Context, reads CauseReads, s Staging, push StagingPush, read BuildRead, secondRuns bool, dbNow time.Time, cache *causeCache) (Cause, SecondRunPlan, error) {
	plan := func(cause Cause) SecondRunPlan {
		if !secondRuns {
			return SecondRunPlan{}
		}
		return secondRunPlan(read, cause, t.Settings.namedListFits)
	}
	switch {
	case read.Cause != nil:
		return *read.Cause, SecondRunPlan{}, nil
	case read.BaseComparison == nil:
		return t.firstCause(ctx, reads, s, push, read, plan, dbNow, cache)
	case plan(*read.BaseComparison).Due():
		return *read.BaseComparison, plan(*read.BaseComparison), nil
	}
	return t.finalCause(ctx, reads, s, push, read, plan, dbNow, cache)
}

func (t *BuildTester) firstCause(ctx context.Context, reads CauseReads, s Staging, push StagingPush, read BuildRead, plan func(Cause) SecondRunPlan, dbNow time.Time, cache *causeCache) (Cause, SecondRunPlan, error) {
	var first []BuildEvent
	var comparison *BuildEvent
	if push.NamedOf > 0 {
		var err error
		if first, comparison, err = t.firstRunComparison(ctx, s, push); err != nil {
			return Cause{}, SecondRunPlan{}, err
		}
	}
	var base []BaseFile
	var baseBuild *BuildRunRef
	if read.Failures.hasFailureRecords() {
		var err error
		var pinned []BuildRunRef
		if comparison != nil {
			pinned = comparison.BaseComparison.BaseBuilds
			if comparison.Base != nil && !slices.Contains(pinned, *comparison.Base) {
				pinned = append(slices.Clone(pinned), *comparison.Base)
			}
		}
		if base, baseBuild, err = t.comparedBaseFiles(ctx, s, push, pinned, resultAge(read, dbNow)); err != nil {
			return Cause{}, SecondRunPlan{}, err
		}
	}
	var changes []MemberChange
	changesRead := read.Failures.noResultNeedsMembers()
	if changesRead {
		var err error
		if changes, err = causeChanges(ctx, reads, s, read, cache); err != nil {
			return Cause{}, SecondRunPlan{}, err
		}
	}
	cause := runCause(read, changes, base)
	if plan(cause).Due() {
		comparison := Cause{BaseRuns: cause.BaseRuns, BaseBuilds: cause.BaseBuilds, Omitted: cause.Omitted}
		return t.journalCause(ctx, s, push, plan, BuildEvent{BaseComparison: &comparison, Base: baseBuild, At: dbNow})
	}
	if !changesRead {
		var err error
		if changes, err = causeChanges(ctx, reads, s, read, cache); err != nil {
			return Cause{}, SecondRunPlan{}, err
		}
		cause = runCause(read, changes, base)
	}
	if push.NamedOf > 0 {
		cause = secondRunCause(cause, first, comparison)
	}
	return t.journalCause(ctx, s, push, plan, BuildEvent{Cause: &cause, Base: baseBuild, At: dbNow})
}

func (t *BuildTester) finalCause(ctx context.Context, reads CauseReads, s Staging, push StagingPush, read BuildRead, plan func(Cause) SecondRunPlan, dbNow time.Time, cache *causeCache) (Cause, SecondRunPlan, error) {
	comparison, age := *read.BaseComparison, resultAge(read, dbNow)
	var base []BaseFile
	var baseBuild *BuildRunRef
	if read.Failures.hasFailureRecords() {
		var err error
		if base, baseBuild, err = t.comparedBaseFiles(ctx, s, push, comparison.BaseBuilds, age); err != nil {
			return Cause{}, SecondRunPlan{}, err
		}
	}
	if len(comparison.BaseBuilds) > 0 && !sameOmissions(read.Failures.StagingCause(nil, base).Omitted, comparison.Omitted) {
		return Cause{}, SecondRunPlan{}, pinnedBaseError(errors.New("the base builds that the first run's comparison names no longer give the failures that it left out"), age)
	}
	changes, err := causeChanges(ctx, reads, s, read, cache)
	if err != nil {
		return Cause{}, SecondRunPlan{}, err
	}
	cause := runCause(read, changes, base)
	return t.journalCause(ctx, s, push, plan, BuildEvent{Cause: &cause, Base: baseBuild, At: dbNow, FinalizesCause: true})
}

func (t *BuildTester) journalCause(ctx context.Context, s Staging, push StagingPush, plan func(Cause) SecondRunPlan, e BuildEvent) (Cause, SecondRunPlan, error) {
	e.Repo, e.Staging, e.Push = s.Repo, s.ID, push.N
	journaled, interim, err := t.Journal.RecordBuildCause(ctx, e)
	if err != nil || !interim {
		return journaled, SecondRunPlan{}, err
	}
	if p := plan(journaled); p.Due() {
		return journaled, p, nil
	}
	return Cause{}, SecondRunPlan{}, errPeerReadPending
}

func resultAge(read BuildRead, dbNow time.Time) time.Duration {
	if read.ResultAt.IsZero() {
		return 0
	}
	return dbNow.Sub(read.ResultAt)
}

func causeChanges(ctx context.Context, reads CauseReads, s Staging, read BuildRead, cache *causeCache) ([]MemberChange, error) {
	if !read.Failures.usesMemberChanges() {
		return nil, nil
	}
	members := make([]QueueEntry, len(s.Members))
	for i, m := range s.Members {
		members[i] = QueueEntry{Number: m.Number, Head: m.Head}
	}
	return causeMemberChanges(ctx, reads, s.Repo, members, cache)
}

func runCause(read BuildRead, changes []MemberChange, base []BaseFile) Cause {
	cause := read.Failures.StagingCause(changes, base)
	cause.Complete = cause.Complete && read.MissingTestOutput == ""
	return cause
}

func (f RunFailures) noResultNeedsMembers() bool {
	return slices.ContainsFunc(f.Jobs, func(job FailedJob) bool {
		file := job.Evidence.File
		return file != nil && file.noResultReadsMembers()
	})
}
