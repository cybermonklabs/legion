package mergebot

import (
	"context"
	"slices"
	"strings"
	"time"
)

// GroupResult is what one ended run of a staging showed. NoResult marks a run that gave no
// result, which runs again at the same commit; OutsideCancel marks such a run as stopped outside
// the bot (PushOutsideCancel). Stalled says why a run gave no verdict in its time, which ends the
// group. Cause is read only for a failed run that leaves a member ready to take its outcome, by
// the one step both testers end a run with. NotReady holds each member not ready at the run's
// end.
// PriorUnknown counts the earlier ends of the same unit, or of the lower layers of its stack, at
// the same heads, whose cause no run proved; a one-unit group with one such end has already run
// once more alone on main.
// RunAgainNamed is each other pull request that the RunAgain works may name (StagingLeft.Named).
// BuildEnded is when the build tester's journal stored the run's result, by the database's clock,
// zero for a GitHub run and for a result stored in the same step: while the window has not judged
// the members at the run's end, the run waits StagingStallAfter past it, then ends the group.
type GroupResult struct {
	Push          StagingPush
	Attempt       int
	At            time.Time
	Passed        bool
	NoResult      bool
	OutsideCancel bool
	Stalled       string
	Cause         Cause
	NotReady      []StagingLeft
	RunAgain      []string
	RunAgainNamed []int
	PriorUnknown  int
	BuildEnded    time.Time
}

// GroupOutcome is the one decision of a group's run. Left holds each departure with the stack
// layers above it; Halves are in board order; Unknown says why a one-unit group runs once more
// alone on main, and UnknownNamesOnlyMembers is Cause.UnknownNamesOnlyMembers of it; RunAgain
// names the works of a run with no result, which a new run at the same commit follows, or which
// ends the group as StagingCancelledThrice; RunAgainNamed, OutsideCancel and Stalled are those of
// GroupResult.
type GroupOutcome struct {
	Verdict                 StagingVerdict
	Left                    []StagingLeft
	Halves                  [][]int
	RunAgain                []string
	OutsideCancel           bool
	RunAgainNamed           []int
	Unknown                 string
	UnknownNamesOnlyMembers bool
	Record                  RunCause
	Stalled                 string
}

// DecideGroupOutcome decides what follows one ended run of s. A stalled run ends the group. A
// member not ready at the run's end leaves with the layers above it, and the others take the
// run's outcome; after a run with no result, or when no member is left, they go to the next group.
// A run with no result runs again, and the third run with no result, counted from s.Pushes
// whichever works gave none (noResultRuns), ends the group. A failed run that runs again names the
// jobs that gave no result beside its cancelled ones, or CancelledInFailedTargetsWork when only its
// failed targets name a cancel. A passed run, or a failure that no member can have caused, merges
// the group. Each ready member that a failed test proves as its only possible cause leaves, and the
// others run again together; a member not ready that a failed test proves leaves not ready, with
// no failure exclusion, and where the test proves no ready member the others go to the next group.
// With no proven cause the group splits in two, in board order. A group of one unit cannot split:
// with no proven cause it runs once more alone on main, and leaves when that run fails too.
func DecideGroupOutcome(s Staging, r GroupResult) GroupOutcome {
	run := r.Push.Run
	if r.Stalled != "" {
		return GroupOutcome{Verdict: StagingStalled, Stalled: r.Stalled}
	}
	notReady, rest, ends := notReadyEnd(s, r)
	if ends {
		return GroupOutcome{Verdict: StagingNotReady, Left: notReady}
	}
	runAgain := func(o GroupOutcome, works []string) GroupOutcome {
		works = slices.Compact(slices.Sorted(slices.Values(works)))
		o.RunAgain, o.RunAgainNamed, o.OutsideCancel = works, r.RunAgainNamed, r.OutsideCancel
		if noResultRuns(s, r.Push.N) >= CancelLimit {
			o.Verdict = StagingCancelledThrice
			o.Left = stagingLefts(s, memberNumbers(s.Members), LeftCancelledThrice, run, strings.Join(works, ", "), r.RunAgainNamed)
		}
		return o
	}
	if r.NoResult {
		return runAgain(GroupOutcome{}, r.RunAgain)
	}
	if r.Passed {
		return GroupOutcome{Verdict: StagingPassed, Left: notReady}
	}
	record, verdict := runCauseOf(RunCause{Repo: s.Repo, Run: run, Attempt: max(r.Attempt, 1), GroupSHA: s.SHA, At: r.At}, r.Cause)
	o := GroupOutcome{Record: record}
	switch verdict {
	case CauseLands:
		o.Verdict, o.Left = StagingLands, notReady
		return o
	case CauseRunsAgain:
		if len(notReady) > 0 {
			o.Verdict, o.Left = StagingNotReady, notReady
			return o
		}
		works := append(slices.Clone(r.Cause.NoResult), r.RunAgain...)
		if len(works) == 0 {
			works = []string{CancelledInFailedTargetsWork}
		}
		return runAgain(o, works)
	case CauseLeaves:
		var left []StagingLeft
		for _, number := range record.Named {
			if m, ok := memberNumber(rest, number); ok {
				target := namingTarget(r.Cause, number)
				l := stagingLeft(s, m, LeftOwnFailure, run, target.Label, nil)
				l.Log = target.Log
				left = append(left, l)
			}
		}
		if len(left) == 0 && len(notReady) > 0 {
			o.Verdict, o.Left = StagingNotReady, notReady
			return o
		}
		o.Verdict, o.Left = StagingLeaves, withLayersAbove(s, append(left, r.NotReady...), run)
		return o
	}
	if len(notReady) > 0 {
		o.Verdict, o.Left = StagingNotReady, notReady
		if halves := splitStaging(rest); len(halves) >= 2 {
			o.Verdict, o.Halves = StagingSplits, halves
		}
		return o
	}
	if halves := splitStaging(s.Members); len(halves) >= 2 {
		o.Verdict, o.Halves = StagingSplits, halves
		return o
	}
	if r.PriorUnknown > 0 {
		numbers := make([]int, len(s.Members))
		for i, m := range s.Members {
			numbers[i] = m.Number
		}
		o.Verdict, o.Left = StagingLeaves, stagingLefts(s, numbers, LeftFailedAlone, run, strings.Join(record.Tests, ", "), nil)
		return o
	}
	o.Verdict = StagingUnknown
	o.Unknown, o.UnknownNamesOnlyMembers = r.Cause.Unknown, r.Cause.UnknownNamesOnlyMembers
	if o.Unknown == "" {
		o.Unknown, o.UnknownNamesOnlyMembers = "the failed targets do not identify a unique responsible member of this unit", true
	}
	return o
}

func memberNumbers(members []Member) []int {
	numbers := make([]int, len(members))
	for i, m := range members {
		numbers[i] = m.Number
	}
	return numbers
}

func noResultRuns(s Staging, n int) int {
	runs := 1
	for _, p := range s.Pushes {
		if p.N <= n && (p.Reason == PushOutsideCancel || p.Reason == PushRunsAgain) {
			runs++
		}
	}
	return runs
}

func notReadyEnd(s Staging, r GroupResult) ([]StagingLeft, []Member, bool) {
	notReady := withLayersAbove(s, r.NotReady, r.Push.Run)
	rest := slices.DeleteFunc(slices.Clone(s.Members), func(m Member) bool {
		return slices.ContainsFunc(notReady, func(l StagingLeft) bool { return l.Number == m.Number })
	})
	return notReady, rest, len(notReady) > 0 && (r.NoResult || len(rest) == 0)
}

func (b *Bot) endRun(ctx context.Context, s Staging, r GroupResult) (bool, error) {
	return b.applyGroupOutcome(ctx, s, r, DecideGroupOutcome(s, r))
}

func (b *Bot) endTestedRun(ctx context.Context, s Staging, r GroupResult, readCause func() (Cause, error), recordCause bool) (bool, error) {
	notReady, _, judged, pending := b.notReadyAtConclusion(ctx, s, r.Push.Run)
	if pending {
		return false, errPeerReadPending
	}
	if !judged {
		if r.BuildEnded.IsZero() || r.At.Before(r.BuildEnded.Add(StagingStallAfter)) {
			return false, nil
		}
		return b.endRun(ctx, s, GroupResult{Push: r.Push, At: r.At, Stalled: buildResultStall, BuildEnded: r.BuildEnded})
	}
	r.NotReady = notReady
	return b.endJudgedRun(ctx, s, r, readCause, recordCause)
}

func (b *Bot) endJudgedRun(ctx context.Context, s Staging, r GroupResult, readCause func() (Cause, error), recordCause bool) (bool, error) {
	_, _, ends := notReadyEnd(s, r)
	failed := !ends && !r.Passed && !r.NoResult
	if failed {
		var err error
		if r.Cause, err = readCause(); err != nil {
			return false, err
		}
		if r.PriorUnknown, err = b.priorUnknown(ctx, s); err != nil {
			return false, err
		}
	}
	o := DecideGroupOutcome(s, r)
	if failed && recordCause {
		if _, err := b.Store.RecordRunCause(ctx, o.Record); err != nil {
			return false, err
		}
	}
	return b.applyGroupOutcome(ctx, s, r, o)
}

func (b *Bot) applyGroupOutcome(ctx context.Context, s Staging, r GroupResult, o GroupOutcome) (bool, error) {
	push := r.Push
	reason := PushRunsAgain
	if o.OutsideCancel {
		reason = PushOutsideCancel
	}
	if o.Verdict == "" || o.Verdict == StagingCancelledThrice {
		_, ok, err := b.Stagings.ObserveCancels(ctx, s.Repo, s.ID, push.N, push.Run, o.RunAgain, o.RunAgainNamed, reason)
		if err != nil {
			return false, err
		}
		if !ok {
			return true, nil
		}
	}
	var ended bool
	var err error
	switch o.Verdict {
	case "":
		return b.intendStagingPush(ctx, s, push.N, push.Run, reason)
	case StagingUnknown:
		ended, err = b.Stagings.EndUnknownStaging(ctx, s.Repo, s.ID, push.N, push.Run, o.Unknown, o.UnknownNamesOnlyMembers, b.endMode(s), b.departureIssueChanges(s))
	case StagingStalled:
		progress := s.Progress()
		progress.BuildEnded = r.BuildEnded
		ended, err = b.Stagings.EndStalledStaging(ctx, s.Repo, s.ID, progress, o.Stalled, b.endMode(s), b.departureIssueChanges(s))
	default:
		return b.endStaging(ctx, s, push.N, push.Run, o.Verdict, o.Left, o.Halves)
	}
	b.retireBuild(s, ended, err)
	return stagingCAS(ended, err)
}

func (b *Bot) cancelledOutside(ctx context.Context, s Staging, push StagingPush, works []string, named []int) (bool, error) {
	return b.endRun(ctx, s, GroupResult{Push: push, NoResult: true, OutsideCancel: true, RunAgain: works, RunAgainNamed: named})
}

func (b *Bot) priorUnknown(ctx context.Context, s Staging) (int, error) {
	units := StagingUnits(s.Members)
	if len(units) != 1 {
		return 0, nil
	}
	prior := 0
	for n := range units[0] {
		h, err := b.Stagings.StagingUnitHold(ctx, s.Repo, units[0][:n+1])
		if err != nil {
			return 0, err
		}
		prior = max(prior, h.Count)
	}
	return prior, nil
}
