package mergebot

import (
	"context"
	"errors"
	"slices"
)

var ErrStagingHalfSelectionBudget = errors.New("staging half selection reached its per-step limit")

// StagingSelection is the members a staging takes from its candidates. RunsAlone says that the
// selection shrank to one unit that must run alone on main, leaving out other eligible members.
type StagingSelection struct {
	Matched     bool
	Members     []Member
	ReadHeads   []int
	CoolingDown bool
	Drops       []StagingDrop
	RunsAlone   bool
}

// SelectStagingCandidates selects which candidates a staging of group takes. A candidate the group
// does not hold stays one where the group leaves it out beyond its size or as cooling down, as a
// half of a split may hold: holds then keep one that waits out, naming its deadline (holdCause).
func SelectStagingCandidates(candidates []Member, group Group, excluded map[int][]string, holds []StagingMemberHold) StagingSelection {
	var out StagingSelection
	for _, m := range candidates {
		current, known := memberNumber(group.Members, m.Number)
		if known {
			if current.Head != m.Head {
				out.Drops = append(out.Drops, ownDrop(m, movedCause(m.Head, current.Head)))
				continue
			}
			m = current
		} else {
			i := slices.IndexFunc(group.LeftOut, func(l LeftOut) bool { return l.Number == m.Number })
			if i >= 0 && claimMatchesStagedHead(m, group.LeftOut[i].Head, group.LeftOut[i].Rank) {
				m.Rank = group.LeftOut[i].Rank
			}
			if i < 0 || group.LeftOut[i].Reason != LeftOutBeyondSize && group.LeftOut[i].Reason != LeftOutCoolingDown {
				out.Drops = append(out.Drops, omittedDrop(group, m))
				continue
			}
		}
		out.Matched = true
		if slices.Contains(excluded[m.Number], m.Head) {
			out.Drops = append(out.Drops, ownDrop(m, string(LeftOutLeftStaging)))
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
			out.Drops = append(out.Drops, leftOutDrop(m, LeftOut{Reason: LeftOutWaitsForLayer, Behind: m.Lower, NamesKnown: true}))
			continue
		}
		kept = append(kept, m)
	}
	eligible, blocked := splitByStagingHolds(kept, holds)
	for _, m := range kept {
		if h, held := blocked[m.Number]; held {
			out.Drops = append(out.Drops, ownDrop(m, holdCause(h)))
		}
	}
	out.Members = eligible
	for _, unit := range StagingUnits(out.Members) {
		if runsAlone(unit, holds) {
			out.RunsAlone = len(unit) < len(out.Members)
			out.Members = unit
			break
		}
	}
	out.CoolingDown = len(out.Members) == 0 && len(kept) > 0
	out.ReadHeads = slices.DeleteFunc(out.ReadHeads, func(number int) bool {
		return !slices.ContainsFunc(out.Members, func(m Member) bool { return m.Number == number })
	})
	return out
}

type StagingSelectionReader interface {
	StagingHoldReader
	ExcludedHeads(context.Context, string, []Member) (map[int][]string, error)
	LandedHeads(context.Context, string, []Member) (map[int][]string, error)
}

// ReadStagingSelection selects what a staging of group takes from candidates (SelectStagingCandidates),
// after it leaves out each candidate head that the bot landed (LandedHeads) with no drop: such a pull
// request is merged, so it leaves no staging and is told nothing. Where every candidate landed, the
// selection matches and holds no members, so a half of them is consumed.
func ReadStagingSelection(ctx context.Context, source StagingSelectionReader, repo string, candidates []Member, group Group) (StagingSelection, error) {
	landed, err := source.LandedHeads(ctx, repo, candidates)
	if err != nil {
		return StagingSelection{}, err
	}
	open := slices.DeleteFunc(slices.Clone(candidates), func(m Member) bool { return slices.Contains(landed[m.Number], m.Head) })
	if len(open) == 0 && len(candidates) > 0 {
		return StagingSelection{Matched: true}, nil
	}
	preview := SelectStagingCandidates(open, group, nil, nil)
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
