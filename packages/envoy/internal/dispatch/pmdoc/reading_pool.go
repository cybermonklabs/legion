package pmdoc

type readingPool struct {
	edges              [][]int
	columns            []int
	columnOf           map[int]int
	rowMatch, colMatch []int
	rowSaved, colSaved []int
	seen               []int
	stamp              int
}

func (s *readingSearch) poolEdits() (int, bool) {
	r, p := s.r, &s.pool
	live, next := r.live, r.next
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
		switch parent := live.parent[i]; {
		case parent < 0:
			siblings = next.roots
		case s.match[parent] >= 0:
			siblings = next.children[s.match[parent]]
		}
		if !s.charge(len(siblings)) {
			return 0, false
		}
		for _, j := range siblings {
			if s.inverse[j] >= 0 || len(next.children[j]) > 0 || s.order.nextRun[j] != s.order.liveRun[i] || !r.editable(i, j) {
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
