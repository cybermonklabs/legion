package pmdoc

type lineCursor struct {
	source []byte
	i      int
	end    int
	col    int
	tab    int
}

func (c *lineCursor) offset() int {
	if c.tab > 0 {
		return c.i + 1
	}
	return c.i
}

func (m *lineMachine) cursorAt(line int) lineCursor {
	start := m.lines.starts[line]
	end := start + len(m.lines.text(line))
	for end > start && m.source[end-1] == '\n' {
		end--
	}
	return lineCursor{source: m.source, i: start, end: end}
}

func (c *lineCursor) at() byte {
	if c.i >= c.end {
		return 0
	}
	return c.source[c.i]
}

func (c *lineCursor) space() bool {
	char := c.at()
	return char == ' ' || char == '\t'
}

func (c *lineCursor) take() {
	if c.source[c.i] == '\t' {
		c.col++
		c.tab++
		if c.col%tabWidth == 0 {
			c.i++
			c.tab = 0
		}
		return
	}
	c.i++
	c.col++
}

func (c *lineCursor) step() {
	c.i++
	c.col++
}

func (c *lineCursor) toEnd() { c.i = c.end }

func (m *lineMachine) blankFrom(cursor lineCursor) bool {
	for index := cursor.i; index < cursor.end; index++ {
		if m.source[index] != ' ' && m.source[index] != '\t' {
			return false
		}
	}
	return true
}
