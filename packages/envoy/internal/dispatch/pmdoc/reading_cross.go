package pmdoc

type readingCross struct {
	on         bool
	place      map[[2]int]int
	live, next []int
	open, kept []int
	bound      []int
	total      int
}

func (c *readingCross) charge(units, children int) int {
	if !c.on {
		return units
	}
	return 2*units + 8*children
}

func (s *readingSearch) readCross() bool {
	c := &s.cross
	c.on, c.total = false, 0
	return s.r.searchesWhole() || s.readCrossPlaces()
}

func (s *readingSearch) readCrossPlaces() bool {
	c := &s.cross
	live, next := s.r.live, s.r.next
	if !s.chargeProduct(8, len(s.part.live)+len(s.part.next)+len(c.place)) {
		return false
	}
	if c.place == nil {
		c.place = map[[2]int]int{}
	}
	clear(c.place)
	for _, j := range s.part.next {
		place := [2]int{next.key[j], next.parent[j]}
		if _, known := c.place[place]; !known {
			c.place[place] = len(c.place)
		}
		c.open[next.key[j]], c.kept[next.key[j]], c.bound[next.key[j]] = 0, 0, 0
	}
	c.live, c.next = readingBuffer(c.live, len(c.place)), readingBuffer(c.next, len(c.place))
	clear(c.live)
	clear(c.next)
	for _, i := range s.part.live {
		c.open[live.key[i]], c.kept[live.key[i]], c.bound[live.key[i]] = 0, 0, 0
	}
	c.on = true
	for _, j := range s.part.next {
		if s.inverse[j] < 0 {
			s.crossNext(j, 1)
		}
	}
	for _, i := range s.part.live {
		if s.match[i] == readingUndecided {
			s.crossLive(i, 1)
		}
	}
	for _, i := range s.part.live {
		s.crossRefresh(live.key[i])
	}
	return true
}

func (s *readingSearch) settle(i, to int) {
	children := s.r.live.children[i]
	if s.cross.on {
		for _, child := range children {
			if s.match[child] == readingUndecided {
				s.crossLive(child, -1)
			}
		}
		if s.match[i] == readingUndecided {
			s.crossLive(i, -1)
		}
	}
	s.match[i] = to
	if s.cross.on {
		if to == readingUndecided {
			s.crossLive(i, 1)
		}
		for _, child := range children {
			if s.match[child] == readingUndecided {
				s.crossLive(child, 1)
			}
		}
	}
}

func (s *readingSearch) crossLive(i, delta int) {
	c, live := &s.cross, s.r.live
	key, want := live.key[i], -1
	if parent := live.parent[i]; parent >= 0 {
		switch to := s.match[parent]; {
		case to == readingUndecided:
			c.open[key] += delta
			s.crossRefresh(key)
			return
		case to < 0:
			return
		default:
			want = to
		}
	}
	if place, known := c.place[[2]int{key, want}]; known {
		c.kept[key] -= min(c.live[place], c.next[place])
		c.live[place] += delta
		c.kept[key] += min(c.live[place], c.next[place])
		s.crossRefresh(key)
	}
}

func (s *readingSearch) crossNext(j, delta int) {
	c, next := &s.cross, s.r.next
	if !c.on {
		return
	}
	key := next.key[j]
	if place, known := c.place[[2]int{key, next.parent[j]}]; known {
		c.kept[key] -= min(c.live[place], c.next[place])
		c.next[place] += delta
		c.kept[key] += min(c.live[place], c.next[place])
		s.crossRefresh(key)
	}
}

func (s *readingSearch) crossRefresh(key int) {
	c := &s.cross
	bound := max(0, min(s.liveLeft[key], s.nextFree[key])-c.kept[key]-c.open[key])
	c.total += bound - c.bound[key]
	c.bound[key] = bound
}
