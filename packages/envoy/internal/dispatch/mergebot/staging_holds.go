package mergebot

import (
	"context"
	"slices"
)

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

func (h StagingMemberHold) blocks(_ string, cooldowns bool) bool {
	return cooldowns && h.Cooldown.Active
}

// runsAlone reports whether unit ended with no known cause at these heads, so that its next run
// is alone on the current main.
func runsAlone(unit []Member, holds []StagingMemberHold) bool {
	return slices.ContainsFunc(holds, func(h StagingMemberHold) bool {
		return h.History.Count > 0 && sameStagingMembers(h.Members, unit)
	})
}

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

func EligibleAfterStagingHolds(members []Member, base string, holds []StagingMemberHold) []Member {
	return eligibleAfterStagingHolds(members, base, holds, true)
}

// StartsAfterStagingHolds reports whether members may start as one staging: no cooldown holds
// them, and a unit that ended with no known cause at its heads starts only alone.
func StartsAfterStagingHolds(members []Member, base string, holds []StagingMemberHold) bool {
	if len(EligibleAfterStagingHolds(members, base, holds)) != len(members) {
		return false
	}
	units := StagingUnits(members)
	return len(units) == 1 || !slices.ContainsFunc(units, func(unit []Member) bool { return runsAlone(unit, holds) })
}

func eligibleAfterStagingHolds(members []Member, base string, holds []StagingMemberHold, cooldowns bool) []Member {
	eligible, _ := splitByStagingHolds(members, base, holds, cooldowns)
	return eligible
}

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
