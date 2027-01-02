package owner

import (
	"cmp"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type slot struct {
	process string
	read    bool
}

func plan(self string, live []string, slots [native.FanoutSlices]slot) (take []int, over int) {
	if !slices.Contains(live, self) {
		return nil, 0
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
	order := slices.SortedFunc(slices.Values(live), func(a, b string) int {
		return cmp.Or(cmp.Compare(held[b], held[a]), cmp.Compare(a, b))
	})
	for rank, process := range order {
		share := native.FanoutSlices / len(live)
		if rank < native.FanoutSlices%len(live) {
			share++
		}
		given := min(max(share-held[process], 0), len(free))
		if process == self {
			if settled {
				over = max(held[self]-share, 0)
			}
			return free[:given], over
		}
		free = free[given:]
	}
	return nil, 0
}
