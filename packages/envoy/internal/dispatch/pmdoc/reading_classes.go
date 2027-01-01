package pmdoc

import "slices"

func (s *readingSearch) readCopies() bool {
	s.copies, s.copyClass = s.copies[:0], s.copyClass[:0]
	if s.order == nil || s.order.edits || s.r.searchesWhole() {
		return true
	}
	live, free := s.r.live, s.part.live
	if !s.chargeProduct(12, len(free)) {
		return false
	}
	s.copyClass = readingBuffer(s.copyClass, len(free))
	s.copyRoot = readingBuffer(s.copyRoot, len(free))
	s.copyTarget = readingBuffer(s.copyTarget, len(free))
	s.copyKept = slices.Grow(s.copyKept[:0], len(free))[:len(free)]
	type place struct{ parent, run, key, size int }
	classOf := make(map[place]int)
	for at, i := range free {
		s.copyClass[at], s.copyRoot[at] = -1, -1
		size := live.end[i] - i
		if len(live.children[i]) == 0 || at+size > len(free) || free[at+size-1] != i+size-1 {
			continue
		}
		if !s.charge(size) {
			return false
		}
		whole := true
		for block := i; block < i+size && whole; block++ {
			whole = s.match[block] == readingUndecided && !live.idKey[block] && !live.claimed[block]
		}
		if !whole {
			continue
		}
		key := place{live.parent[i], s.order.liveRun[i], live.key[i], size}
		class, known := classOf[key]
		if !known {
			class = len(s.copies)
			classOf[key] = class
			s.copies = append(s.copies, nil)
		}
		s.copies[class] = append(s.copies[class], at)
	}
	kept := s.copies[:0]
	for _, members := range s.copies {
		if len(members) < 2 {
			continue
		}
		for _, at := range members {
			s.copyClass[at] = len(kept)
		}
		kept = append(kept, members)
	}
	s.copies = kept
	return true
}

func (s *readingSearch) tradable(i int) bool {
	j := s.match[i]
	return j == -1 || j >= 0 && s.changed[i] && s.order.liveRun[i] == s.order.nextRun[j]
}

func (s *readingSearch) copyMember(at int) bool {
	return len(s.copyClass) > 0 && s.copyClass[at] >= 0
}

func (s *readingSearch) copyOrdered(at, j int) (ordered, ok bool) {
	if !s.copyMember(at) || s.order.liveRun[s.part.live[at]] != s.order.nextRun[j] {
		return true, true
	}
	members := s.copies[s.copyClass[at]]
	if !s.charge(len(members)) {
		return false, false
	}
	for _, other := range members {
		if other >= at {
			break
		}
		earlier := s.part.live[other]
		if s.tradable(earlier) && (s.match[earlier] == -1 || s.match[earlier] > j) {
			return false, true
		}
	}
	return true, true
}

func (s *readingSearch) foldCopies() {
	if len(s.copies) == 0 {
		return
	}
	r, set, free := s.r, &s.set, s.part.live
	s.copyTouched = s.copyTouched[:0]
	for _, members := range s.copies {
		if !s.charge(len(members)) {
			return
		}
		first, trades := -1, 0
		for _, at := range members {
			if s.tradable(free[at]) {
				trades++
				if first < 0 {
					first = at
				}
			}
		}
		if trades < 2 {
			continue
		}
		size := r.live.end[free[first]] - free[first]
		if !s.chargeProduct(2, len(members)) || !s.chargeProduct(8, trades, size) {
			return
		}
		for _, at := range members {
			if !s.tradable(free[at]) {
				continue
			}
			for offset := range size {
				if s.copyRoot[at+offset] < 0 {
					s.copyRoot[at+offset] = at + offset
					s.copyTouched = append(s.copyTouched, at+offset)
				}
			}
		}
		for _, at := range members {
			if at == first || !s.tradable(free[at]) {
				continue
			}
			for offset := range size {
				s.copyRoot.union(first+offset, at+offset)
			}
		}
	}
	if !s.chargeProduct(4, len(s.copyTouched)) {
		return
	}
	for _, at := range s.copyTouched {
		s.copyTarget[at], s.copyKept[at] = readingUndecided, false
	}
	for _, at := range s.copyTouched {
		root, i := s.copyRoot.find(at), free[at]
		j := s.match[i]
		switch target := s.copyTarget[root]; {
		case target == readingUndecided:
			s.copyTarget[root] = j
		case target != j:
			s.copyTarget[root] = readingDisagree
		}
		s.copyKept[root] = s.copyKept[root] || j >= 0 && r.same(i, j)
	}
	for _, at := range s.copyTouched {
		root := s.copyRoot.find(at)
		if s.copyTarget[root] == readingDisagree {
			set.agreed[at] = readingDisagree
		}
		set.keptUnchanged[at] = set.keptUnchanged[at] || s.copyKept[root]
	}
	for _, at := range s.copyTouched {
		s.copyRoot[at] = -1
	}
}

func (s *readingSearch) readTwins() bool {
	s.twin = s.twin[:0]
	if !s.shortens {
		return true
	}
	live, free := s.r.live, s.part.live
	walk, ok := s.chargeWalk(len(free))
	if !ok {
		return false
	}
	s.twin = slices.Grow(s.twin, len(free))[:len(free)]
	copied, outside := 0, false
	for at, i := range free {
		walk.visit()
		if s.copyMember(at) {
			copied = max(copied, at+live.end[i]-i)
		}
		before := outside
		outside = at >= copied
		s.twin[at] = at > 0 && before && outside && free[at-1] == i-1 && live.end[i-1] == i && live.end[i] == i+1 && live.parent[i-1] == live.parent[i] &&
			live.key[i-1] == live.key[i] && !live.claimed[i-1] && !live.claimed[i]
	}
	return true
}

func (s *readingSearch) foldTwins() {
	if !s.shortens {
		return
	}
	set, free := &s.set, s.part.live
	walk, ok := s.chargeWalk(2, len(free))
	if !ok {
		return
	}
	for from := 0; from < len(free); {
		to, matched := from, 0
		for to == from || to < len(free) && s.twin[to] {
			walk.visit()
			if s.match[free[to]] >= 0 {
				matched++
			}
			to++
		}
		if matched > 0 && matched < to-from {
			for at := from; at < to; at++ {
				walk.visit()
				set.agreed[at] = readingDisagree
				if !s.order.edits {
					set.keptUnchanged[at] = true
				}
			}
		}
		from = to
	}
}
