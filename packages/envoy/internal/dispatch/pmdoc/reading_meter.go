package pmdoc

type readingMeter struct {
	readingCounts
	left  int
	spent bool
}

type readingWalk struct {
	readingCounts
	owed int
}

type readingRunningWalk struct {
	walk  readingWalk
	meter *readingMeter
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
	m.countCharged(left - m.left)
	return readingWalk{readingCounts: m.readingCounts, owed: left - m.left}, true
}

func (m *readingMeter) chargeRunningWalk(factors ...int) (readingRunningWalk, bool) {
	walk, ok := m.chargeWalk(factors...)
	return readingRunningWalk{walk: walk, meter: m}, ok
}

func (w *readingRunningWalk) step() bool {
	if w.walk.owed > 0 {
		w.walk.owed--
	} else if !w.meter.charge(1) {
		return false
	} else {
		w.walk.countCharged(1)
	}
	w.walk.countVisited()
	return true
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
