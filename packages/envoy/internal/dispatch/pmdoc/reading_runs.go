package pmdoc

import "slices"

func (r *readings) runsFor(part *readingPart, anchors [][2]int) (liveRun, nextRun []int) {
	scope := r.scopeFor(part)
	for _, pair := range anchors {
		r.liveAnchor[pair[0]], r.nextAnchor[pair[1]] = true, true
	}
	runs := func(groups [][]int, anchor []bool, run []int) {
		for _, siblings := range groups {
			before := 0
			for _, block := range siblings {
				run[block] = before
				if anchor[block] {
					before++
				}
			}
		}
	}
	runs(scope.groups, r.liveAnchor, r.liveRun)
	runs(scope.nextGroups, r.nextAnchor, r.nextRun)
	for _, pair := range anchors {
		r.liveAnchor[pair[0]], r.nextAnchor[pair[1]] = false, false
	}
	return r.liveRun, r.nextRun
}

func (r *readings) moves(groups [][]int, match []int, changed []bool, order *readingFree, fixed []bool, partial bool, keeping *readingKeeping) (moves, reads int, valid bool) {
	live, next := r.live, r.next
	k := keeping
	for _, group := range groups {
		reads += len(group)
		k.places, k.lives, k.pinned = k.places[:0], k.lives[:0], k.pinned[:0]
		for _, i := range group {
			j := match[i]
			if j < 0 {
				continue
			}
			edited := changed != nil && changed[i]
			parent, want := live.parent[i], -1
			if parent >= 0 {
				if partial && match[parent] == readingUndecided {
					continue
				}
				if want = match[parent]; want < 0 {
					want = -3
				}
			}
			if next.parent[j] != want {
				if edited {
					return 0, reads, false
				}
				moves++
				continue
			}
			if order != nil && edited && order.liveRun[i] == order.nextRun[j] {
				continue
			}
			k.places, k.lives, k.pinned = append(k.places, next.sibling[j]), append(k.lives, i), append(k.pinned, edited && (order == nil || order.edits))
		}
		reads += 2 * len(k.places)
		if !k.fitting() {
			return 0, reads, false
		}
		longest := k.longest()
		reads += len(k.fits)
		moves += len(k.places) - longest
		if fixed != nil {
			reads += 3 * len(k.fits)
			k.markInEvery(longest, fixed)
		}
	}
	return moves, reads, true
}

type readingKeeping struct {
	places, lives                            []int
	pinned                                   []bool
	pins, fits, run, ending, starting, onRun []int
}

func (k *readingKeeping) fitting() bool {
	k.pins, k.fits = k.pins[:0], k.fits[:0]
	for at, pin := range k.pinned {
		if pin {
			if len(k.pins) > 0 && k.places[k.pins[len(k.pins)-1]] > k.places[at] {
				return false
			}
			k.pins = append(k.pins, at)
		}
	}
	next := 0
	for at, place := range k.places {
		for next < len(k.pins) && k.pins[next] < at {
			next++
		}
		if !k.pinned[at] && (next > 0 && k.places[k.pins[next-1]] > place || next < len(k.pins) && k.places[k.pins[next]] < place) {
			continue
		}
		k.fits = append(k.fits, at)
	}
	return true
}

func (k *readingKeeping) longest() int {
	k.run = k.run[:0]
	k.ending = readingBuffer(k.ending, len(k.places))
	for _, at := range k.fits {
		length, _ := slices.BinarySearch(k.run, k.places[at])
		if length == len(k.run) {
			k.run = append(k.run, k.places[at])
		} else {
			k.run[length] = k.places[at]
		}
		k.ending[at] = length + 1
	}
	return len(k.run)
}

func (k *readingKeeping) markInEvery(longest int, fixed []bool) {
	k.run = k.run[:0]
	k.starting = readingBuffer(k.starting, len(k.places))
	for index := len(k.fits) - 1; index >= 0; index-- {
		at := k.fits[index]
		length, _ := slices.BinarySearch(k.run, -k.places[at])
		if length == len(k.run) {
			k.run = append(k.run, -k.places[at])
		} else {
			k.run[length] = -k.places[at]
		}
		k.starting[at] = length + 1
	}
	k.onRun = readingBuffer(k.onRun, longest+1)
	clear(k.onRun)
	for _, at := range k.fits {
		if k.ending[at]+k.starting[at]-1 == longest {
			k.onRun[k.ending[at]]++
		}
	}
	for _, at := range k.fits {
		if k.ending[at]+k.starting[at]-1 == longest && k.onRun[k.ending[at]] == 1 {
			fixed[k.lives[at]] = true
		}
	}
}

func readingBuffer(buffer []int, n int) []int {
	if cap(buffer) < n {
		return make([]int, n)
	}
	return buffer[:n]
}
