package pmdoc

type readingPool struct {
	edges              [][]int
	columns            []int
	columnOf           map[int]int
	rowMatch, colMatch []int
	rowSaved, colSaved []int
	seen               []int
	stamp              int
	classes            []readingPoolClass
	classOf            map[readingPoolPlace]int
	rowClass           []int
	hosts              []int
	hostSeen           map[int]bool
}

type readingPoolPlace struct{ host, run int }

type readingPoolClass struct {
	place                      readingPoolPlace
	row, rows, columns, column int
}

func (s *readingSearch) poolHost(i int) int {
	switch parent := s.r.live.parent[i]; {
	case parent < 0:
		return -1
	case s.match[parent] >= 0:
		return s.match[parent]
	}
	return -2
}

func (s *readingSearch) poolClasses() (size int, ok, classed bool) {
	if !s.shortens {
		return 0, false, false
	}
	r, p := s.r, &s.pool
	live, next := r.live, r.next
	rows, ok := s.chargeWalk(len(s.pooled))
	if !ok {
		return 0, false, true
	}
	if p.classOf == nil {
		p.classOf, p.hostSeen = map[readingPoolPlace]int{}, map[int]bool{}
	}
	defer func() {
		for _, class := range p.classes {
			delete(p.classOf, class.place)
		}
		for _, host := range p.hosts {
			delete(p.hostSeen, host)
		}
	}()
	p.classes, p.hosts = p.classes[:0], p.hosts[:0]
	p.rowClass = readingBuffer(p.rowClass, len(s.pooled))
	siblings := 0
	for row := range s.pooled {
		rows.visit()
		if r.reversesPooled() {
			row = len(s.pooled) - 1 - row
		}
		i := s.pooled[row]
		p.rowClass[row] = -1
		host := s.poolHost(i)
		if host < -1 {
			continue
		}
		place := readingPoolPlace{host, s.order.liveRun[i]}
		class, known := p.classOf[place]
		switch {
		case !known:
			class = len(p.classes)
			p.classOf[place] = class
			p.classes = append(p.classes, readingPoolClass{place: place, row: i})
			if !p.hostSeen[host] {
				p.hostSeen[host] = true
				p.hosts = append(p.hosts, host)
				siblings += len(next.siblingsOf(host))
			}
		case live.key[p.classes[class].row] != live.key[i] || live.claimed[p.classes[class].row] != live.claimed[i]:
			return 0, false, false
		}
		p.rowClass[row] = class
		p.classes[class].rows++
	}
	columns, ok := s.chargeWalk(siblings)
	if !ok {
		return 0, false, true
	}
	for _, host := range p.hosts {
		for _, j := range next.siblingsOf(host) {
			columns.visit()
			if s.inverse[j] >= 0 {
				continue
			}
			if class, known := p.classOf[readingPoolPlace{host, s.order.nextRun[j]}]; known && s.pools(p.classes[class].row, j) && r.editable(p.classes[class].row, j) {
				p.classes[class].columns++
				p.classes[class].column = j
			}
		}
	}
	sizes, ok := s.chargeWalk(len(p.classes))
	if !ok {
		return 0, false, true
	}
	for _, class := range p.classes {
		sizes.visit()
		size += min(class.rows, class.columns)
	}
	agreements, ok := s.chargeWalk(len(s.pooled))
	if !ok {
		return 0, false, true
	}
	for row, i := range s.pooled {
		agreements.visit()
		s.pooledAs[i] = -1
		if p.rowClass[row] < 0 {
			continue
		}
		switch class := p.classes[p.rowClass[row]]; {
		case class.columns == 0:
		case class.rows == 1 && class.columns == 1:
			s.pooledAs[i] = class.column
		default:
			s.pooledAs[i] = readingDisagree
		}
	}
	return size, true, true
}

func (s *readingSearch) poolEdits() (int, bool) {
	if size, ok, classed := s.poolClasses(); classed {
		return size, ok
	}
	r, p := s.r, &s.pool
	next := r.next
	if p.columnOf == nil {
		p.columnOf = map[int]int{}
	}
	defer func() {
		for _, column := range p.columns {
			delete(p.columnOf, column)
		}
	}()
	p.columns = p.columns[:0]
	for len(p.edges) < len(s.pooled) {
		p.edges = append(p.edges, nil)
	}
	edges := 0
	for row, i := range s.pooled {
		p.edges[row] = p.edges[row][:0]
		var siblings []int
		if host := s.poolHost(i); host >= -1 {
			siblings = next.siblingsOf(host)
		}
		if !s.charge(len(siblings)) {
			return 0, false
		}
		for _, j := range siblings {
			if s.inverse[j] >= 0 || !s.pools(i, j) || !r.editable(i, j) {
				continue
			}
			column, known := p.columnOf[j]
			if !known {
				column = len(p.columns)
				p.columnOf[j] = column
				p.columns = append(p.columns, j)
			}
			p.edges[row] = append(p.edges[row], column)
			edges++
		}
	}
	rows := len(s.pooled)
	if !s.chargeProduct(rows+1, rows+len(p.columns)+edges+1, rows+1) {
		return 0, false
	}
	p.rowMatch, p.colMatch = readingBuffer(p.rowMatch, rows), readingBuffer(p.colMatch, len(p.columns))
	for at := range p.rowMatch {
		p.rowMatch[at] = -1
	}
	for at := range p.colMatch {
		p.colMatch[at] = -1
	}
	p.seen = readingBuffer(p.seen, len(p.columns))
	clear(p.seen)
	p.stamp = 0
	size := 0
	for row := range rows {
		p.stamp++
		if p.augment(row, -1, -1) {
			size++
		}
	}
	p.rowSaved, p.colSaved = readingBuffer(p.rowSaved, len(p.rowMatch)), readingBuffer(p.colSaved, len(p.colMatch))
	copy(p.rowSaved, p.rowMatch)
	copy(p.colSaved, p.colMatch)
	rowSaved, colSaved := p.rowSaved, p.colSaved
	for row, i := range s.pooled {
		column := rowSaved[row]
		switch {
		case column < 0 && len(p.edges[row]) == 0:
			s.pooledAs[i] = -1
		case column < 0:
			s.pooledAs[i] = readingDisagree
		default:
			copy(p.rowMatch, rowSaved)
			copy(p.colMatch, colSaved)
			p.rowMatch[row], p.colMatch[column] = -1, -1
			traded := false
			for from := range rows {
				if p.rowMatch[from] >= 0 {
					continue
				}
				p.stamp++
				if p.augment(from, row, column) {
					traded = true
					break
				}
			}
			if traded {
				s.pooledAs[i] = readingDisagree
			} else {
				s.pooledAs[i] = p.columns[column]
			}
		}
	}
	return size, true
}

func (p *readingPool) augment(row, bannedRow, bannedColumn int) bool {
	for _, column := range p.edges[row] {
		if row == bannedRow && column == bannedColumn || p.seen[column] == p.stamp {
			continue
		}
		p.seen[column] = p.stamp
		if held := p.colMatch[column]; held < 0 || p.augment(held, bannedRow, bannedColumn) {
			p.rowMatch[row], p.colMatch[column] = column, row
			return true
		}
	}
	return false
}
