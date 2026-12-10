// Package kvwatch is a fixture of the sweeping-read inventory
// (internal/kvwatch/sweeping_reads_test.go, TestTheSweepingReadInventoryNamesWhatItsTableLacks):
// it is parsed, never built. It holds the fixture's one read start and its one read end, and
// three things the inventory must not count: a CompleteRead that takes no Read, a CompleteRead an
// interface declares, and a call of a copy's sweep inside this package.
package kvwatch

// Read stands for the read a cache's CompleteRead is handed.
type Read struct{}

// Cache declares CompleteRead, which no method declaration is.
type Cache interface {
	CompleteRead(read Read)
}

// Copy stands for the copy kvwatch keeps for a cache: its CompleteRead takes no Read, so Copy is
// no cache.
type Copy[V any] struct{}

// CompleteRead sweeps the copy.
func (c *Copy[V]) CompleteRead() {}

// Watcher holds the fixture's read start and read end.
type Watcher struct {
	copy *Copy[string]
}

// Start is the fixture's read start: it calls watch.
func (w *Watcher) Start() {
	go func() { w.watch() }()
}

// endScan is the fixture's read end: it calls completeRead.
func (w *Watcher) endScan(read Read) {
	w.completeRead(read)
}

// sweep calls a copy's sweep in kvwatch, which is no copy sweep: those are the callers outside it.
func (w *Watcher) sweep() {
	w.copy.CompleteRead()
}

func (w *Watcher) watch() {}

func (w *Watcher) completeRead(Read) {}
