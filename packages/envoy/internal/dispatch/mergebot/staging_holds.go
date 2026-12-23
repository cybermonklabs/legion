package mergebot

import "context"

// StagingHoldReader distinguishes whole-group failures from one-unit failures.
type StagingHoldReader interface {
	StagingHold(context.Context, string, []Member) (StagingHold, error)
	StagingUnitHold(context.Context, string, []Member) (StagingHold, error)
	StagingCooldown(context.Context, string, []Member) (StagingCooldown, error)
	StagingUnitCooldown(context.Context, string, []Member) (StagingCooldown, error)
}

type StagingMemberHold struct {
	Members  []Member
	History  StagingHold
	Whole    bool
	Cooldown StagingCooldown
}

func (h StagingMemberHold) blocks(base string, cooldowns bool) bool {
	return h.History.Holds(base) || (cooldowns && h.Cooldown.Active)
}

// StagingUnits keeps each stacked chain together, in admission order.
func StagingUnits(members []Member) [][]Member {
	var units [][]Member
	unitOf := make(map[int]int, len(members))
	for _, m := range members {
		unit, stacked := unitOf[m.Lower]
		if m.Lower == 0 || !stacked {
			unit = len(units)
			units = append(units, nil)
		}
		units[unit] = append(units[unit], m)
		unitOf[m.Number] = unit
	}
	return units
}

// ReadStagingHolds performs one whole-group lookup and one per stacked prefix.
// Each lookup reads at most three rows through its exact-head partial index.
func ReadStagingHolds(ctx context.Context, source StagingHoldReader, repo string, members []Member) ([]StagingMemberHold, error) {
	if len(members) == 0 {
		return nil, nil
	}
	whole, err := source.StagingHold(ctx, repo, members)
	if err != nil {
		return nil, err
	}
	var holds []StagingMemberHold
	cooldown, err := source.StagingCooldown(ctx, repo, members)
	if err != nil {
		return nil, err
	}
	if whole.Count > 0 || cooldown.Active {
		holds = append(holds, StagingMemberHold{Members: members, History: whole, Cooldown: cooldown, Whole: true})
	}
	for _, unit := range StagingUnits(members) {
		for n := range len(unit) {
			prefix := unit[:n+1]
			h, err := source.StagingUnitHold(ctx, repo, prefix)
			if err != nil {
				return nil, err
			}
			cooldown, err := source.StagingUnitCooldown(ctx, repo, prefix)
			if err != nil {
				return nil, err
			}
			if h.Count > 0 || cooldown.Active {
				holds = append(holds, StagingMemberHold{Members: prefix, History: h, Cooldown: cooldown})
			}
		}
	}
	return holds, nil
}

// EligibleAfterStagingHolds never mutates its input. A held prefix removes its
// upper layers, but a strict part of a held chain remains different work.
func EligibleAfterStagingHolds(members []Member, base string, holds []StagingMemberHold) []Member {
	return eligibleAfterStagingHolds(members, base, holds, true)
}

func eligibleAfterStagingHolds(members []Member, base string, holds []StagingMemberHold, cooldowns bool) []Member {
	eligible, _ := splitByStagingHolds(members, base, holds, cooldowns)
	return eligible
}

// splitByStagingHolds splits members by holds: the members no hold blocks, and, by number, the
// hold that blocks each of the others.
func splitByStagingHolds(members []Member, base string, holds []StagingMemberHold, cooldowns bool) ([]Member, map[int]StagingMemberHold) {
	if len(holds) == 0 {
		return members, nil
	}
	for _, h := range holds {
		if h.Whole && h.blocks(base, cooldowns) && sameStagingMembers(h.Members, members) {
			blocked := make(map[int]StagingMemberHold, len(members))
			for _, m := range members {
				blocked[m.Number] = h
			}
			return nil, blocked
		}
	}
	var blocked map[int]StagingMemberHold
	for _, unit := range StagingUnits(members) {
		for _, h := range holds {
			if h.Whole || !h.blocks(base, cooldowns) || len(h.Members) > len(unit) || !sameStagingMembers(h.Members, unit[:len(h.Members)]) {
				continue
			}
			if blocked == nil {
				blocked = map[int]StagingMemberHold{}
			}
			for _, m := range unit {
				blocked[m.Number] = h
			}
			break
		}
	}
	if len(blocked) == 0 {
		return members, nil
	}
	out := make([]Member, 0, len(members))
	for _, m := range members {
		if _, held := blocked[m.Number]; !held {
			out = append(out, m)
		}
	}
	return out, blocked
}
