package rechook

import (
	"sync"
	"sync/atomic"
	"unsafe"
)

const labelKey = "legion.test"

//go:linkname getProfLabel runtime/pprof.runtime_getProfLabel
func getProfLabel() unsafe.Pointer

//go:linkname setProfLabel runtime/pprof.runtime_setProfLabel
func setProfLabel(labels unsafe.Pointer)

type label struct {
	key   string
	value string
}

type labelSet struct {
	list []label
}

type labels struct {
	labelSet
	held atomic.Pointer[record]
}

func (l *labels) mark(id int) bool {
	r := l.held.Load()
	return r != nil && r.mark(id) && l.held.Load() == r
}

const (
	firstArena = 1024
	maxArenas  = 32
)

var arenas struct {
	mu     sync.Mutex
	free   []labels
	kept   [maxArenas][]labels
	bounds [maxArenas]struct{ low, high uintptr }
	count  atomic.Int32
}

func newLabels(around unsafe.Pointer, name string, r *record) *labels {
	var list []label
	added := false
	if around != nil {
		for _, l := range (*labelSet)(around).list {
			if !added && l.key >= labelKey {
				list = append(list, label{labelKey, name})
				added = true
			}
			if l.key != labelKey {
				list = append(list, l)
			}
		}
	}
	if !added {
		list = append(list, label{labelKey, name})
	}

	arenas.mu.Lock()
	defer arenas.mu.Unlock()
	if len(arenas.free) == 0 {
		at := arenas.count.Load()
		arena := make([]labels, firstArena<<at)
		low := uintptr(unsafe.Pointer(&arena[0]))
		arenas.free, arenas.kept[at] = arena, arena
		arenas.bounds[at].low = low
		arenas.bounds[at].high = low + uintptr(len(arena))*unsafe.Sizeof(arena[0])
		arenas.count.Store(at + 1)
	}
	l := &arenas.free[0]
	arenas.free = arenas.free[1:]
	l.list = list
	l.held.Store(r)
	return l
}

func ownLabels(p unsafe.Pointer) *labels {
	at := uintptr(p)
	for k := range arenas.count.Load() {
		if b := &arenas.bounds[k]; at >= b.low && at < b.high {
			return (*labels)(p)
		}
	}
	return nil
}
