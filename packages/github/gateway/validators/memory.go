package validators

import (
	"container/list"
	"sync"
)

type id struct {
	installation, generation int64
	key                      Key
}

// entryOverhead stands for what an entry costs beyond its bytes: the struct, its list element and
// its map slot.
const entryOverhead = 256

// memory holds the most recently used entries, up to limit bytes.
type memory struct {
	mu    sync.Mutex
	limit int64
	bytes int64
	order *list.List // of *item, the most recently used first
	items map[id]*list.Element
}

type item struct {
	id    id
	entry Entry
	size  int64
}

func newMemory(limit int64) *memory {
	return &memory{limit: limit, order: list.New(), items: map[id]*list.Element{}}
}

// get answers the entry with a header of the caller's own.
func (m *memory) get(k id) (Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	element, ok := m.items[k]
	if !ok {
		return Entry{}, false
	}
	m.order.MoveToFront(element)
	e := element.Value.(*item).entry
	e.Header = e.Header.Clone()
	return e, true
}

// put keeps e, which the caller no longer changes, and drops the least recently used entries past
// the limit. An entry bigger than the whole limit is not kept.
func (m *memory) put(k id, e Entry) {
	size := sizeOf(e)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.removeLocked(k)
	if size > m.limit {
		return
	}
	m.items[k] = m.order.PushFront(&item{id: k, entry: e, size: size})
	m.bytes += size
	for m.bytes > m.limit {
		m.removeLocked(m.order.Back().Value.(*item).id)
	}
}

func (m *memory) remove(k id) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.removeLocked(k)
}

func (m *memory) removeLocked(k id) {
	element, ok := m.items[k]
	if !ok {
		return
	}
	m.bytes -= element.Value.(*item).size
	m.order.Remove(element)
	delete(m.items, k)
}

func (m *memory) used() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bytes
}

func sizeOf(e Entry) int64 {
	size := entryOverhead + len(e.Body) + len(e.ETag) + len(e.LastModified) + len(e.Accepted) + len(e.Repository)
	for name, values := range e.Header {
		size += len(name)
		for _, value := range values {
			size += len(value)
		}
	}
	return int64(size)
}
