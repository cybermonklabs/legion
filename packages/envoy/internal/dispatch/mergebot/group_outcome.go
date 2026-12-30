package mergebot

import (
	"context"
	"strings"
	"time"
)

// GroupResult is what one ended run of a staging showed. Cause is read only for a failed run.
// PriorUnknown counts the earlier ends of the same unit, at the same heads, whose cause no run
// proved; a one-unit group with one such end has already run once more alone on main.
type GroupResult struct {
	Push         StagingPush
	Attempt      int
	At           time.Time
	Passed       bool
	Cause        Cause
	NotReady     []StagingLeft
	RunAgain     []string
	PriorUnknown int
}

// GroupOutcome is the one decision of a group's run. Left holds each departure with the stack
// layers above it; Halves are in board order; Unknown says why a one-unit group runs once more
// alone on main; RunAgain names the works of a new run at the same commit.
type GroupOutcome struct {
	Verdict  StagingVerdict
	Left     []StagingLeft
	Halves   [][]int
	RunAgain []string
	Unknown  string
	Record   RunCause
}

// DecideGroupOutcome decides what follows one ended run of s. A passed run, or a failure that no
// member can have caused, merges the group. Each member that a failed test proves as its only
// possible cause leaves, and the others run again together. With no proven cause the group splits
// in two, in board order; a group of one unit cannot split, so it runs once more alone on main,
// and leaves when that run fails too.
func DecideGroupOutcome(s Staging, r GroupResult) GroupOutcome {
	run := r.Push.Run
	if len(r.NotReady) > 0 {
		return GroupOutcome{Verdict: StagingNotReady, Left: withLayersAbove(s, r.NotReady, run)}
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
		o.RunAgain = r.RunAgain
		return o
	case CauseLeaves:
		var left []StagingLeft
		for _, number := range record.Named {
			if m, ok := memberNumber(s.Members, number); ok {
				target := namingTarget(r.Cause, number)
				l := stagingLeft(s, m, LeftOwnFailure, run, target.Label)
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
	if r.PriorUnknown > 0 || r.Cause.Unknown == "" && !r.Cause.Complete {
		numbers := make([]int, len(s.Members))
		for i, m := range s.Members {
			numbers[i] = m.Number
		}
		o.Verdict, o.Left = StagingLeaves, stagingLefts(s, numbers, LeftFailedAlone, run, strings.Join(record.Tests, ", "))
		return o
	}
	o.Verdict, o.Unknown = StagingUnknown, r.Cause.Unknown
	if o.Unknown == "" {
		o.Unknown = "the failed targets do not identify a unique responsible member of this unit"
	}
	return o
}

// applyGroupOutcome writes o as the end of push, the run of s that decided it.
func (b *Bot) applyGroupOutcome(ctx context.Context, s Staging, push StagingPush, o GroupOutcome) (bool, error) {
	switch o.Verdict {
	case "":
		return b.cancelStaging(ctx, s, push, o.RunAgain, PushRunsAgain)
	case StagingUnknown:
		return stagingCAS(b.Stagings.EndUnknownStaging(ctx, s.Repo, s.ID, push.N, push.Run, o.Unknown, b.endMode(s), b.departureIssueChanges(s)))
	}
	return b.endStaging(ctx, s, push.N, push.Run, o.Verdict, o.Left, o.Halves)
}

// priorUnknown counts the earlier ends of s's one unit, at its heads, with no known cause.
func (b *Bot) priorUnknown(ctx context.Context, s Staging) (int, error) {
	if len(StagingUnits(s.Members)) != 1 {
		return 0, nil
	}
	h, err := b.Stagings.StagingUnitHold(ctx, s.Repo, s.Members)
	return h.Count, err
}
