package roomtext

import (
	"slices"
	"sort"
)

type stretch struct{ from, to, now, until int }

func differing[Key comparable](was, now []Key) []stretch {
	var found []stretch
	var compare func(at stretch)
	compare = func(at stretch) {
		for at.from < at.to && at.now < at.until && was[at.from] == now[at.now] {
			at.from, at.now = at.from+1, at.now+1
		}
		for at.from < at.to && at.now < at.until && was[at.to-1] == now[at.until-1] {
			at.to, at.until = at.to-1, at.until-1
		}
		if at.from == at.to && at.now == at.until {
			return
		}
		shared := inBoth(was, now, at)
		if len(shared) == 0 {
			found = append(found, at)
			return
		}
		for _, pair := range shared {
			compare(stretch{from: at.from, to: pair.was, now: at.now, until: pair.now})
			at.from, at.now = pair.was+1, pair.now+1
		}
		compare(at)
	}
	compare(stretch{to: len(was), until: len(now)})
	return found
}

type pair struct{ was, now int }

func inBoth[Key comparable](was, now []Key, at stretch) []pair {
	type places struct{ was, now, inWas, inNow int }
	seen := make(map[Key]places, at.to-at.from)
	for index := at.from; index < at.to; index++ {
		held := seen[was[index]]
		held.was, held.inWas = index, held.inWas+1
		seen[was[index]] = held
	}
	for index := at.now; index < at.until; index++ {
		if held, ok := seen[now[index]]; ok {
			held.now, held.inNow = index, held.inNow+1
			seen[now[index]] = held
		}
	}
	var once []pair
	for index := at.from; index < at.to; index++ {
		if held := seen[was[index]]; held.inWas == 1 && held.inNow == 1 {
			once = append(once, pair{was: index, now: held.now})
		}
	}
	return longestInOrder(once)
}

func longestInOrder(pairs []pair) []pair {
	var ends []int
	before := make([]int, len(pairs))
	for index, next := range pairs {
		length := sort.Search(len(ends), func(at int) bool { return pairs[ends[at]].now > next.now })
		before[index] = -1
		if length > 0 {
			before[index] = ends[length-1]
		}
		if length == len(ends) {
			ends = append(ends, index)
		} else {
			ends[length] = index
		}
	}
	if len(ends) == 0 {
		return nil
	}
	longest := make([]pair, 0, len(ends))
	for index := ends[len(ends)-1]; index >= 0; index = before[index] {
		longest = append(longest, pairs[index])
	}
	slices.Reverse(longest)
	return longest
}
