package owner

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type slot struct {
	process string
	read    bool
}

func plan(self string, live, leaving []string, slots [native.FanoutSlices]slot) (take []int, over int, quick bool) {
	if !slices.Contains(live, self) {
		return nil, 0, false
	}
	held := make(map[string]int, len(live))
	var free []int
	complete := true
	for slice, slot := range slots {
		switch {
		case !slot.read:
			complete = false
		case slices.Contains(live, slot.process):
			held[slot.process]++
		default:
			free = append(free, slice)
		}
	}
	settled := complete && len(free) == 0
	if slices.Contains(leaving, self) {
		if settled {
			over = held[self]
		}
		return nil, over, false
	}
	var stay []string
	for _, process := range live {
		if !slices.Contains(leaving, process) {
			stay = append(stay, process)
		} else if held[process] > 0 {
			settled = false
		}
	}
	order := slices.SortedFunc(slices.Values(stay), func(a, b string) int {
		return cmp.Or(cmp.Compare(held[b], held[a]), cmp.Compare(a, b))
	})
	for rank, process := range order {
		share := native.FanoutSlices / len(stay)
		if rank < native.FanoutSlices%len(stay) {
			share++
		}
		given := min(max(share-held[process], 0), len(free))
		if process == self {
			if settled {
				over = max(held[self]-share, 0)
			}
			return free[:given], over, len(leaving) > 0 || held[self] < share
		}
		free = free[given:]
	}
	return nil, 0, false
}
