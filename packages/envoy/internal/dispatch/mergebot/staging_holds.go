package mergebot

import (
	"context"
	"slices"
)

type StagingHoldReader interface {
	StagingHold(context.Context, string, []Member) (StagingHold, error)
	StagingUnitHold(context.Context, string, []Member) (StagingHold, error)
	StagingMemberCooldowns(context.Context, string, []Member) (map[int]StagingCooldown, error)
}

type StagingMemberHold struct {
	Members   []Member
	History   StagingHold
	Whole     bool
	OneMember bool
	Cooldown  StagingCooldown
}

func runsAlone(unit []Member, holds []StagingMemberHold) bool {
	return slices.ContainsFunc(holds, func(h StagingMemberHold) bool {
		return h.History.Count > 0 && h.prefixOf(unit)
	})
}

func (h StagingMemberHold) prefixOf(unit []Member) bool {
	return !h.Whole && len(h.Members) <= len(unit) && sameStagingMembers(h.Members, unit[:len(h.Members)])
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
	if whole.Count > 0 {
		holds = append(holds, StagingMemberHold{Members: members, History: whole, Whole: true})
	}
	for _, unit := range StagingUnits(members) {
		for n := range len(unit) {
			prefix := unit[:n+1]
			h, err := source.StagingUnitHold(ctx, repo, prefix)
			if err != nil {
				return nil, err
			}
			if h.Count > 0 {
				holds = append(holds, StagingMemberHold{Members: prefix, History: h})
			}
		}
	}
	cooldowns, err := source.StagingMemberCooldowns(ctx, repo, members)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if cooldown := cooldowns[m.Number]; cooldown.Active {
			holds = append(holds, StagingMemberHold{Members: []Member{m}, Cooldown: cooldown, OneMember: true})
		}
	}
	return holds, nil
}

// StartsAfterStagingHolds reports whether members may start as one staging: no cooldown holds
// them, and a unit that ended with no known cause at its heads, alone or as the lower layers of a
// stack, starts only alone.
func StartsAfterStagingHolds(members []Member, holds []StagingMemberHold) bool {
	if eligible, _ := splitByStagingHolds(members, holds); len(eligible) != len(members) {
		return false
	}
	units := StagingUnits(members)
	return len(units) == 1 || !slices.ContainsFunc(units, func(unit []Member) bool { return runsAlone(unit, holds) })
}

func splitByStagingHolds(members []Member, holds []StagingMemberHold) ([]Member, map[int]StagingMemberHold) {
	if len(holds) == 0 {
		return members, nil
	}
	for _, h := range holds {
		if h.Whole && h.Cooldown.Active && sameStagingMembers(h.Members, members) {
			blocked := make(map[int]StagingMemberHold, len(members))
			for _, m := range members {
				blocked[m.Number] = h
			}
			return nil, blocked
		}
	}
	blocked := map[int]StagingMemberHold{}
	for _, unit := range StagingUnits(members) {
		for _, h := range holds {
			if h.OneMember || !h.Cooldown.Active || !h.prefixOf(unit) {
				continue
			}
			for _, m := range unit {
				blocked[m.Number] = h
			}
			break
		}
	}
	for _, m := range members {
		if _, held := blocked[m.Number]; held {
			continue
		}
		i := slices.IndexFunc(holds, func(h StagingMemberHold) bool {
			return h.OneMember && h.Cooldown.Active && sameStagingMembers(h.Members, []Member{m})
		})
		if i >= 0 {
			blocked[m.Number] = holds[i]
		} else if h, held := blocked[m.Lower]; held {
			blocked[m.Number] = h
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
