package goingplan

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// ListReads keeps what each list that the rows of a plan name answered in one pass over the plan (its
// build, one read of it, its approval, the check before a write), so that the pass reads each list
// once: the records of one list at one path and query, as the pass's person reads them. A read that
// failed is not kept. It is safe for concurrent use; a nil ListReads keeps nothing.
type ListReads struct {
	mu   sync.Mutex
	read map[string]listRead
}

type listRead struct {
	records []map[string]any
	places  map[string]goingapi.RecordPlace
	whole   bool
}

func (l *ListReads) kept(key string) (listRead, bool) {
	if l == nil {
		return listRead{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	read, held := l.read[key]
	return read, held
}

func (l *ListReads) keep(key string, read listRead) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.read == nil {
		l.read = map[string]listRead{}
	}
	l.read[key] = read
}
