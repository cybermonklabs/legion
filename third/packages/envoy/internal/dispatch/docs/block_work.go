package docs

import (
	"slices"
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
	site    string
	cause   string
}

func (c *blockWorkScope) countWholeLocked(site, cause string) {
	if cause == "load" && c.write.loadWhole {
		return
	}
	c.write.wholeWork++
	if cause != "" && !slices.Contains(c.write.wholeCauses, cause) {
		c.write.wholeCauses = append(c.write.wholeCauses, cause)
	}
	c.service.blockWork().wholeDocument(site, cause)
}

func (c *blockWorkScope) countWhole(site, cause string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countWholeLocked(site, cause)
}

func countWholeLoad(write *liveWrite) {
	write.scope.mu.Lock()
	defer write.scope.mu.Unlock()
	write.loadWhole = true
	write.wholeWork++
	if !slices.Contains(write.wholeCauses, "load") {
		write.wholeCauses = append(write.wholeCauses, "load")
	}
	write.blockWork().wholeDocument(blockWorkColdLoad, "load")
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
	cause := w.scope.cause
	if cause == "" {
		cause = w.wholeCause()
	}
	w.scope.countWholeLocked(site, cause)
	w.loadCounted = true
}

func (w *liveWrite) countForkTreeRead(site string) {
	if w == nil {
		return
	}
	w.forkTreeReads++
	w.countWholeRead(site)
}

func (w *liveWrite) wholeRenderAt(site, cause string) func() {
	if w == nil {
		return func() {}
	}
	scope := w.scope
	scope.mu.Lock()
	previousSite, previousCause := scope.site, scope.cause
	scope.site, scope.cause = site, cause
	scope.mu.Unlock()
	return func() {
		scope.mu.Lock()
		scope.site, scope.cause = previousSite, previousCause
		scope.mu.Unlock()
	}
}

func (w *liveWrite) countWholeRender() {
	if w == nil {
		return
	}
	w.scope.mu.Lock()
	defer w.scope.mu.Unlock()
	site, cause := w.scope.site, w.scope.cause
	if site == "" {
		site = "renderDocument"
	}
	if cause == "" {
		cause = w.wholeCause()
	}
	w.scope.countWholeLocked(site, cause)
}

func (w *liveWrite) wholeRenders() pmdoc.WholeRenderCount {
	if w == nil {
		return nil
	}
	return w.countWholeRender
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
