package pmdoc

type readingMeter struct {
	left  int
	spent bool
	walks *readingWalks
}

type readingWalks struct {
	charged, visited, overdrawn int
}

type readingWalk struct {
	owed  int
	walks *readingWalks
}

func (m *readingMeter) charge(units int) bool {
	if m.spent || units < 0 || units > m.left {
		m.spent = true
		return false
	}
	m.left -= units
	return true
}

func (m *readingMeter) chargeProduct(factors ...int) bool {
	units, fits := readingProduct(m.left, factors...)
	if !fits {
		return m.charge(-1)
	}
	return m.charge(units)
}

func (m *readingMeter) chargeWalk(factors ...int) (readingWalk, bool) {
	left := m.left
	if !m.chargeProduct(factors...) {
		return readingWalk{}, false
	}
	if m.walks != nil {
		m.walks.charged += left - m.left
	}
	return readingWalk{owed: left - m.left, walks: m.walks}, true
}

func (w *readingWalk) visit() {
	if w.walks == nil {
		return
	}
	w.walks.visited++
	if w.owed > 0 {
		w.owed--
		return
	}
	w.walks.overdrawn++
}

func readingProduct(limit int, factors ...int) (int, bool) {
	if limit < 0 {
		return 0, false
	}
	for _, factor := range factors {
		if factor < 0 {
			return 0, false
		}
	}
	for _, factor := range factors {
		if factor == 0 {
			return 0, true
		}
	}
	units := 1
	for _, factor := range factors {
		if units > limit/factor {
			return 0, false
		}
		units *= factor
	}
	return units, units <= limit
}
