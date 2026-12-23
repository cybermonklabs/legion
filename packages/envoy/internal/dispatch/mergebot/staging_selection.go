package mergebot

import (
	"context"
	"errors"
	"slices"
)

var ErrStagingHalfSelectionBudget = errors.New("staging half selection reached its per-step limit")

type StagingSelection struct {
	Matched     bool
	Members     []Member
	ReadHeads   []int
	CoolingDown bool // only active cooldowns, not durable stored filters, empty this selection
	// Drops is each candidate the selection left out of Members, with its cause (StagingDrop). A
	// beyond-size candidate it keeps, to read its head again, is no drop.
	Drops []StagingDrop
}

// SelectStagingCandidates owns stored admission, exclusions, stack closure and
// holds. Matched distinguishes obsolete heads from a matching but emptied half.
// It does not mutate the candidates or the recorded group. Each candidate it leaves
// out is a drop, with its cause (StagingSelection.Drops).
func SelectStagingCandidates(candidates []Member, group Group, excluded map[int][]string, holds []StagingMemberHold) StagingSelection {
	var out StagingSelection
	for _, m := range candidates {
		current, known := memberNumber(group.Members, m.Number)
		if known {
			if current.Head != m.Head {
				out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: movedCause(m.Head, current.Head)})
				continue
			}
			m = current
		} else if !slices.ContainsFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == m.Number && l.Reason == LeftOutBeyondSize }) {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: omittedCause(group, m)})
			continue
		}
		out.Matched = true
		if slices.Contains(excluded[m.Number], m.Head) {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: string(LeftOutLeftStaging)})
			continue
		}
		out.Members = append(out.Members, m)
		if !known {
			out.ReadHeads = append(out.ReadHeads, m.Number)
		}
	}
	kept := out.Members[:0]
	for _, m := range out.Members {
		if m.Lower != 0 && !slices.ContainsFunc(kept, func(lower Member) bool { return lower.Number == m.Lower }) {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: leftOutCause(LeftOut{Reason: LeftOutWaitsForLayer, Behind: m.Lower})})
			continue
		}
		kept = append(kept, m)
	}
	eligible, blocked := splitByStagingHolds(kept, group.BaseSHA, holds, true)
	for _, m := range kept {
		if h, held := blocked[m.Number]; held {
			out.Drops = append(out.Drops, StagingDrop{Member: m, Cause: holdCause(h, group.BaseSHA)})
		}
	}
	out.Members = eligible
	if len(out.Members) == 0 && len(kept) > 0 {
		out.CoolingDown = len(eligibleAfterStagingHolds(kept, group.BaseSHA, holds, false)) > 0
	}
	out.ReadHeads = slices.DeleteFunc(out.ReadHeads, func(number int) bool {
		return !slices.ContainsFunc(out.Members, func(m Member) bool { return m.Number == number })
	})
	return out
}

type StagingSelectionReader interface {
	StagingHoldReader
	ExcludedHeads(context.Context, string, []Member) (map[int][]string, error)
}

// ReadStagingSelection prepares keyed reads from current matching candidates.
// The same pure selector runs before and after those reads in both consumers; the answer's drops
// are both runs'.
func ReadStagingSelection(ctx context.Context, source StagingSelectionReader, repo string, candidates []Member, group Group) (StagingSelection, error) {
	preview := SelectStagingCandidates(candidates, group, nil, nil)
	if len(preview.Members) == 0 {
		return preview, nil
	}
	excluded, err := source.ExcludedHeads(ctx, repo, preview.Members)
	if err != nil {
		return StagingSelection{}, err
	}
	holds, err := ReadStagingHolds(ctx, source, repo, preview.Members)
	if err != nil {
		return StagingSelection{}, err
	}
	out := SelectStagingCandidates(preview.Members, group, excluded, holds)
	out.Drops = append(preview.Drops, out.Drops...)
	return out, nil
}

func StagingHalfMembers(members []Member, numbers []int) []Member {
	out := make([]Member, 0, len(numbers))
	for _, m := range members {
		if slices.Contains(numbers, m.Number) {
			out = append(out, m)
		}
	}
	return out
}
