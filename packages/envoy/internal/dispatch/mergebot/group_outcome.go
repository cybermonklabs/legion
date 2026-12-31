package mergebot

import (
	"context"
	"strings"
	"time"
)

// GroupResult is what one ended run of a staging showed. NoResult marks a run that gave no
// result, which runs again at the same commit; OutsideCancel marks such a run as stopped outside
// the bot (PushOutsideCancel). Cause is read only for a failed run.
// PriorUnknown counts the earlier ends of the same unit, or of the lower layers of its stack, at
// the same heads, whose cause no run proved; a one-unit group with one such end has already run
// once more alone on main.
// RunAgainNamed is each other pull request that the RunAgain works may name (StagingLeft.Named).
type GroupResult struct {
	Push          StagingPush
	Attempt       int
	At            time.Time
	Passed        bool
	NoResult      bool
	OutsideCancel bool
	Cause         Cause
	NotReady      []StagingLeft
	RunAgain      []string
	RunAgainNamed []int
	PriorUnknown  int
}

// GroupOutcome is the one decision of a group's run. Left holds each departure with the stack
// layers above it; Halves are in board order; Unknown says why a one-unit group runs once more
// alone on main, and UnknownNamesOnlyMembers is Cause.UnknownNamesOnlyMembers of it; RunAgain
// names the works of a new run at the same commit, and RunAgainNamed and OutsideCancel are those
// of GroupResult.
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
}

// DecideGroupOutcome decides what follows one ended run of s. A member not ready at the run's end
// leaves with the layers above it. A run with no result runs again. A passed run, or a failure
// that no member can have caused, merges the group. Each member that a failed test proves as its
// only possible cause leaves, and the others run again together. With no proven cause the group
// splits in two, in board order. A group of one unit cannot split: with no proven cause it runs
// once more alone on main, and leaves when that run fails too.
func DecideGroupOutcome(s Staging, r GroupResult) GroupOutcome {
	run := r.Push.Run
	if len(r.NotReady) > 0 {
		return GroupOutcome{Verdict: StagingNotReady, Left: withLayersAbove(s, r.NotReady, run)}
	}
	if r.NoResult {
		return GroupOutcome{RunAgain: r.RunAgain, RunAgainNamed: r.RunAgainNamed, OutsideCancel: r.OutsideCancel}
	}
	if r.Passed {
		return GroupOutcome{Verdict: StagingPassed}
	}
	record, verdict := runCauseOf(RunCause{Repo: s.Repo, Run: run, Attempt: max(r.Attempt, 1), GroupSHA: s.SHA, At: r.At}, r.Cause)
	o := GroupOutcome{Record: record}
	switch verdict {
	case CauseLands:
		o.Verdict = StagingLands
		return o
	case CauseRunsAgain:
		o.RunAgain, o.RunAgainNamed = r.RunAgain, r.RunAgainNamed
		return o
	case CauseLeaves:
		var left []StagingLeft
		for _, number := range record.Named {
			if m, ok := memberNumber(s.Members, number); ok {
				target := namingTarget(r.Cause, number)
				l := stagingLeft(s, m, LeftOwnFailure, run, target.Label, nil)
				l.Log = target.Log
				left = append(left, l)
			}
		}
		o.Verdict, o.Left = StagingLeaves, withLayersAbove(s, left, run)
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

func (b *Bot) applyGroupOutcome(ctx context.Context, s Staging, push StagingPush, o GroupOutcome) (bool, error) {
	switch o.Verdict {
	case "":
		reason := PushRunsAgain
		if o.OutsideCancel {
			reason = PushOutsideCancel
		}
		return b.cancelStaging(ctx, s, push, o.RunAgain, o.RunAgainNamed, reason)
	case StagingUnknown:
		return stagingCAS(b.Stagings.EndUnknownStaging(ctx, s.Repo, s.ID, push.N, push.Run, o.Unknown, o.UnknownNamesOnlyMembers, b.endMode(s), b.departureIssueChanges(s)))
	}
	return b.endStaging(ctx, s, push.N, push.Run, o.Verdict, o.Left, o.Halves)
}

func (b *Bot) cancelledOutside(ctx context.Context, s Staging, push StagingPush, works []string, named []int) (bool, error) {
	return b.applyGroupOutcome(ctx, s, push, DecideGroupOutcome(s, GroupResult{Push: push, NoResult: true, OutsideCancel: true, RunAgain: works, RunAgainNamed: named}))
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
