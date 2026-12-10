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
// chunks the consumer delivered first or leader verification resolved first (decodeKnownLocked).
// It logs a value it could not decode, which removed the session's record.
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

// CompleteRead removes every record and chunk the read found no evidence of, and each record's
// topics from the index: the bucket no longer holds that key.
func (c knownCache) CompleteRead(kvwatch.Read) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.records.CompleteRead()
	c.s.chunks.CompleteRead()
}

// Unmarked names the records and chunks the read has no evidence of, held or only in stored, the
// stream's keys, for the watcher to read from the stream's leader before the read completes
// (kvwatch.Copy.Unmarked). Each copy is asked about its own keys of stored (kvchunk.SplitKeys):
// the copy of the chunks about the chunk keys, and the copy of the records about the rest, so no
// chunk key is read as a record and no chunk is removed without the leader's answer. This order
// names records first; the watcher resolves their Needs and applies answers in stream order.
func (c knownCache) Unmarked(stored []string) []string {
	records, chunks := kvchunk.SplitKeys(stored)
	c.s.mu.RLock()
	defer c.s.mu.RUnlock()
	return append(c.s.records.Unmarked(records), c.s.chunks.Unmarked(chunks)...)
}

// Needs names the chunks a put manifest needs that this store's copy does not hold
// (kvwatch.Dependent). A chunk, marker or record stored whole needs no other key. Each cursor
// call takes the store's read lock and releases it before the watcher can read a needed key.
func (c knownCache) Needs(entry kvwatch.Entry) func() (key string, more bool) {
	c.s.mu.RLock()
	defer c.s.mu.RUnlock()
	if entry.Op != kvwatch.OpPut || kvchunk.IsChunkKey(entry.Key) {
		return nil
	}
	next := c.s.chunks.Needs(entry.Value)
	if next == nil {
		return nil
	}
	return func() (string, bool) {
		c.s.mu.RLock()
		defer c.s.mu.RUnlock()
		return next()
	}
}
