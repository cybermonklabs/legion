package docs

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	blockWorkColdLoad  = "cold load"
	blockWorkDecodeCap = "decode cap"
)

type blockWorkScope struct {
	service *Service
	write   *liveWrite
	mu      sync.Mutex
}

func (c *blockWorkScope) countWholeLocked(site, cause string) {
	c.write.wholeWork++
	c.service.blockWork().wholeDocument(site, cause)
}

func (w *liveWrite) blockWork() *blockWorkRecorder {
	if w == nil || w.scope == nil {
		return nil
	}
	return w.scope.service.blockWork()
}

func (w *liveWrite) wholeCause() string {
	if w.cold && !w.loadCounted {
		return "load"
	}
	return ""
}

func (w *liveWrite) countWholeRead(site string) {
	if w == nil {
		return
	}
	w.scope.mu.Lock()
	defer w.scope.mu.Unlock()
	w.scope.countWholeLocked(site, w.wholeCause())
	w.loadCounted = true
}

func (w *liveWrite) countForkTreeRead(site string) {
	if w == nil {
		return
	}
	w.forkTreeReads++
	w.countWholeRead(site)
}

func (w *liveWrite) shadowRenders() pmdoc.WholeRenderCount {
	if w == nil {
		return nil
	}
	scope := w.scope
	return func() {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		scope.countWholeLocked("renderDocument", w.wholeCause())
	}
}
