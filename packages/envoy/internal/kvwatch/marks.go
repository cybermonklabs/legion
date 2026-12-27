package kvwatch

type marks struct {
	keys   map[string]struct{}
	active bool
}

func (m *marks) begin() {
	clear(m.keys)
	m.active = true
}

func (m *marks) end() {
	m.keys = nil
	m.active = false
}

func (m *marks) mark(key string) {
	if !m.active {
		return
	}
	if m.keys == nil {
		m.keys = map[string]struct{}{}
	}
	m.keys[key] = struct{}{}
}

func (m *marks) marked(key string) bool {
	_, ok := m.keys[key]
	return ok
}

func sweep[V any](marks *marks, entries map[string]V, removed func(key string, value V)) {
	for key, value := range entries {
		if marks.marked(key) {
			continue
		}
		delete(entries, key)
		if removed != nil {
			removed(key, value)
		}
	}
}
