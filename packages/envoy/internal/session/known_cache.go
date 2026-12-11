package session

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// knownCache is the store as the cache its watcher feeds (kvwatch.Cache). The hooks are its own
// type's, not the store's methods, so nothing but the watcher calls them.
type knownCache struct{ s *KnownSessions }

// BeginRead starts a read of the bucket (kvwatch.Copy.BeginRead), in the copy of its records and
// the copy of its chunks alike. Every record and chunk stays through it.
func (c knownCache) BeginRead(read kvwatch.Read) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.records.BeginRead(read)
	c.s.chunks.BeginRead(read)
}

// Apply takes one record the read delivered (kvwatch.Copy.Delivered): a chunk into the copy of the
// chunks, and its marker, when the record is one, into the markers the marker pass purges
// (purgeChunkMarkers); anything else into the copy of the records, which joins a manifest from the
// chunks delivered before it (decodeKnownLocked). It logs a value it could not decode, which
// removed the session's record.
func (c knownCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if kvchunk.IsChunkKey(entry.Key) {
		_ = c.s.chunks.Delivered(entry)
		c.s.markers.Delivered(entry, c.s.now())
		return
	}
	if err := c.s.records.Delivered(entry); err != nil {
		c.s.logger().Warn("known session store evicted a malformed record",
			slog.String("key", entry.Key), slog.Uint64("revision", entry.Revision), slog.String("error", err.Error()))
	}
}

// CompleteRead removes every record and chunk a whole read found no evidence of, and each record's
// topics from the index: the bucket no longer holds that key. A resumed read removes nothing
// (kvwatch.Copy.CompleteRead). The first read that reaches here closes firstRead, which the sweep's
// start pass waits for (awaitStart).
func (c knownCache) CompleteRead(read kvwatch.Read) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.records.CompleteRead(read)
	c.s.chunks.CompleteRead(read)
	select {
	case <-c.s.firstRead:
	default:
		close(c.s.firstRead)
	}
}

// CleanupFences forgets, in the copy of the records and the copy of the chunks, the fence of each
// key the bucket deleted that the copy is now complete through (kvwatch.Copy.CleanupFences).
func (c knownCache) CleanupFences(w *kvwatch.Watcher) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.records.CleanupFences(w)
	c.s.chunks.CleanupFences(w)
}

// FenceLen reads both real owned fences for cross-package adapter lifecycle tests.
func (c knownCache) FenceLen() int {
	c.s.mu.RLock()
	defer c.s.mu.RUnlock()
	return c.s.records.FenceLen() + c.s.chunks.Fenced()
}
