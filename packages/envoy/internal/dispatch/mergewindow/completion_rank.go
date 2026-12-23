package mergewindow

import (
	"encoding/binary"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

// completionRankDomains gives each unread source the same domain. The Cartesian
// product preserves the outcomes of CompareRank and compareEffective, including
// ties. Only compare the normalized ranks within a replay; they are not ranks
// to publish. On overflow there is no partial domain to replay.
func completionRankDomains(prs []PullRequest, relevant []bool, n, budget int) (read []DeliveryRank, values []DeliveryRank, ok bool) {
	if budget < 1 {
		return nil, nil, false
	}

	// No issue is always one class, below every issue rank, even if there
	// are no read ranks in that class.
	values = []DeliveryRank{{Known: true}}
	canAdd := func(slots int) bool {
		if slots > budget-len(values) {
			return false
		}
		// Check (len(values)+slots)^n without overflowing an int.
		size, left := len(values)+slots, budget
		for range n {
			if left < size {
				return false
			}
			left /= size
		}
		return true
	}
	addOwnGap := func(effective deliveryrank.Base, slots int) bool {
		if !canAdd(slots) {
			return false
		}
		for range slots {
			own := deliveryrank.Base{Board: completionRankBoard(len(values))}
			values = append(values, completionRank(effective, own))
		}
		return true
	}

	// Unread sources in a gap can form several effective groups, each with
	// one or more distinct own ranks. To fit groups using at most k own
	// ranks in total, put the first group whose cumulative count crosses
	// k/2 at the middle effective slot. The groups to its left use at most
	// k/2 own slots, and those to its right at most (k-1)/2. If no group
	// crosses k/2, all groups fit on the left.
	var addEffectiveGap func(int) bool
	addEffectiveGap = func(slots int) bool {
		if slots == 0 {
			return true
		}
		if !addEffectiveGap(slots / 2) {
			return false
		}
		effective := deliveryrank.Base{Board: completionRankBoard(len(values))}
		return addOwnGap(effective, slots) && addEffectiveGap((slots-1)/2)
	}
	if !addEffectiveGap(n) {
		return nil, nil, false
	}

	read = make([]DeliveryRank, len(prs))
	var ranked []int
	for i := range prs {
		read[i] = prs[i].Rank
		if relevant[i] && read[i].Known && read[i].HasIssue {
			ranked = append(ranked, i)
		}
	}
	slices.SortFunc(ranked, func(a, b int) int {
		return int(deliveryrank.CompareRanked(read[a].Ranked, read[b].Ranked))
	})
	for len(ranked) != 0 {
		first := read[ranked[0]].Ranked
		end := 1
		for end < len(ranked) && deliveryrank.Compare(first.Effective, read[ranked[end]].Ranked.Effective) == deliveryrank.Same {
			end++
		}
		group := ranked[:end]
		ranked = ranked[end:]
		effective := first.Effective
		effective.Board = completionRankBoard(len(values))
		// At a read effective rank, all n sources may land in any one
		// own-rank gap. Keep each read own-rank tie as a separate slot.
		for len(group) != 0 {
			if !addOwnGap(effective, n) || !canAdd(1) {
				return nil, nil, false
			}
			base := read[group[0]].Ranked.Own
			own := base
			own.Board = completionRankBoard(len(values))
			values = append(values, completionRank(effective, own))
			for len(group) != 0 && deliveryrank.Compare(base, read[group[0]].Ranked.Own) == deliveryrank.Same {
				r := &read[group[0]].Ranked
				r.Effective.Board, r.Own.Board = effective.Board, own.Board
				group = group[1:]
			}
		}
		if !addOwnGap(effective, n) || !addEffectiveGap(n) {
			return nil, nil, false
		}
	}
	fillUnrelatedRanks(prs, relevant, read)
	return read, values, true
}

// Keep the read order unchanged outside the domain. These ranks need no
// slots in a completion, but the ordinary evaluator can still compare them.
func fillUnrelatedRanks(prs []PullRequest, relevant []bool, read []DeliveryRank) {
	var ranked []int
	for i := range prs {
		if prs[i].Rank.Known && prs[i].Rank.HasIssue {
			ranked = append(ranked, i)
		}
	}
	slices.SortFunc(ranked, func(i, j int) int {
		return int(deliveryrank.CompareRanked(prs[i].Rank.Ranked, prs[j].Rank.Ranked))
	})
	effective := completionRankBoard(0)
	for slot := 1; len(ranked) != 0; slot++ {
		first := prs[ranked[0]].Rank.Ranked.Effective
		end := 1
		for end < len(ranked) && deliveryrank.Compare(first, prs[ranked[end]].Rank.Ranked.Effective) == deliveryrank.Same {
			end++
		}
		group := ranked[:end]
		ranked = ranked[end:]
		board := effective + completionRankBoard(slot)
		if k := slices.IndexFunc(group, func(i int) bool { return relevant[i] }); k >= 0 {
			board = read[group[k]].Ranked.Effective.Board
			effective = board
		}
		own := completionRankBoard(0)
		for ownSlot := 1; len(group) != 0; ownSlot++ {
			first := prs[group[0]].Rank.Ranked.Own
			end := 1
			for end < len(group) && deliveryrank.Compare(first, prs[group[end]].Rank.Ranked.Own) == deliveryrank.Same {
				end++
			}
			tied := group[:end]
			group = group[end:]
			ownBoard := own + completionRankBoard(ownSlot)
			if k := slices.IndexFunc(tied, func(i int) bool { return relevant[i] }); k >= 0 {
				ownBoard = read[tied[k]].Ranked.Own.Board
				own = ownBoard
			}
			for _, i := range tied {
				read[i].Ranked.Effective.Board, read[i].Ranked.Own.Board = board, ownBoard
			}
		}
	}
}

func completionRank(effective, own deliveryrank.Base) DeliveryRank {
	return DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Effective: effective, Own: own}}
}

// Fixed-width big-endian ordinals compare in the same order as board bytes.
func completionRankBoard(slot int) string {
	var board [8]byte
	binary.BigEndian.PutUint64(board[:], uint64(slot))
	return string(board[:])
}
