package rechook

import (
	"sync"
	"sync/atomic"
	"unsafe"
)

// labelKey is the key of the profile label that names the test holding a record.
const labelKey = "legion.test"

// getProfLabel and setProfLabel read and set the profile label of the current goroutine. The
// runtime keeps both names and signatures for packages that link to them (go.dev/issue/67401).
//
//go:linkname getProfLabel runtime/pprof.runtime_getProfLabel
func getProfLabel() unsafe.Pointer

//go:linkname setProfLabel runtime/pprof.runtime_setProfLabel
func setProfLabel(labels unsafe.Pointer)

// label and labelSet have the layout of Label and Set in internal/runtime/pprof/label, which the
// runtime's tracebacks and runtime/pprof's profiles read through a goroutine's label pointer.
type label struct {
	key   string
	value string
}

type labelSet struct {
	list []label
}

// labels is the label set of a goroutine that holds a record. The set comes first, because every
// other reader of the pointer reads a labelSet there.
type labels struct {
	labelSet
	held atomic.Pointer[record]
}

// mark marks the declaration of that index in the record, and reports whether the record is sure
// to hold it. The end of a record clears held and then reads the bitmap, so a mark that still
// finds the record held after it set its bit set it before that read. Without the second look, a
// mark that races the end could be in no line at all.
func (l *labels) mark(id int) bool {
	r := l.held.Load()
	return r != nil && r.mark(id) && l.held.Load() == r
}

const (
	firstArena = 1024
	maxArenas  = 32
)

// arenas hold every label set this package makes, so that a comparison of addresses tells one
// from a label set other code made, whose memory ends where held begins. They are never freed: a
// goroutine can outlive its test, and memory given back could hold another package's label set.
// Each arena is twice the size of the one before it, so memory runs out before maxArenas does.
//
// A mark reads count, and then only the bounds below it, which were written before count was.
var arenas struct {
	mu     sync.Mutex
	free   []labels
	kept   [maxArenas][]labels
	bounds [maxArenas]struct{ low, high uintptr }
	count  atomic.Int32
}

// newLabels returns the label set of a goroutine whose label was around and that now holds r. It
// keeps the labels around holds, as pprof.WithLabels does, and names the test over any test they
// name.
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

// ownLabels returns the label set at p where this package made it, and nil where the goroutine
// has no label or has one other code made.
func ownLabels(p unsafe.Pointer) *labels {
	at := uintptr(p)
	for k := range arenas.count.Load() {
		if b := &arenas.bounds[k]; at >= b.low && at < b.high {
			return (*labels)(p)
		}
	}
	return nil
}
