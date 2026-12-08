package store

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// newInterestCopy is the copy of the interest bucket r keeps, which holds every interest it can
// decode (decodeStoredLocked) and keeps r's subject index in step with its rows (kvwatch.Rows).
func newInterestCopy(r *Registry) kvwatch.Copy[storedRow] {
	return kvwatch.NewCopy(kvwatch.Rows[storedRow]{Decode: r.decodeStoredLocked, Stored: r.indexInterestLocked, Removed: r.unindexInterestLocked})
}

// indexInterestLocked and unindexInterestLocked keep the subject index in step with the copy: the
// index is what Match walks, so every interest the copy stores is set in it and every
// one it removes is taken out. The copy calls each under r.mu, held for writing.
func (r *Registry) indexInterestLocked(sessionID string, item storedRow) {
	if r.index == nil {
		r.index = newSubjectIndex()
	}
	r.index.set(sessionID, item.Interest)
}

func (r *Registry) unindexInterestLocked(sessionID string, _ storedRow) {
	if r.index != nil {
		r.index.remove(sessionID)
	}
}

// interestKeys are Interest's JSON keys; any other key of a stored interest is kept in its
// unknown map, and written back by every rewrite of the record, so pods of two builds taking
// turns at one record during a roll do not drop each other's fields.
var interestKeys = JSONKeys(reflect.TypeFor[Interest]())

// decodeInterestValue reads a stored interest record, keeping the keys this build does not name.
func decodeInterestValue(data []byte) (Interest, error) {
	var item Interest
	unknown, err := DecodeKeeping(data, &item, interestKeys)
	if err != nil {
		return Interest{}, err
	}
	item.unknown = unknown
	return item, nil
}

// encodeInterest writes item for the bucket: its known fields, and the unknown keys it was decoded
// with.
func encodeInterest(item Interest) ([]byte, error) {
	return EncodeKeeping(item, item.unknown)
}

// interestCache is the registry as the cache its watcher feeds (kvwatch.Cache). The hooks are its
// own type's, not the registry's methods, so nothing but the watcher calls them.
type interestCache struct{ r *Registry }

// BeginRead starts a read of the interest bucket (kvwatch.Copy.BeginRead), in the copy of its
// interests and the copy of its chunks alike. Every interest and chunk stays.
func (c interestCache) BeginRead(read kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache.BeginRead(read)
	r.chunks.BeginRead(read)
}

// Apply takes one record the read delivered (kvwatch.Copy.Delivered): a chunk into the copy of the
// chunks, and anything else into the copy of the interests, which joins a manifest from the
// chunks the consumer delivered first or leader verification resolved first (decodeStoredLocked).
// It logs a value it could not decode, which evicted the interest. The revision fence keeps a
// delayed local write-through and a watcher update from undoing each other.
func (c interestCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	var malformed error
	if kvchunk.IsChunkKey(entry.Key) {
		malformed = r.chunks.Delivered(entry)
	} else {
		malformed = r.cache.Delivered(entry)
	}
	r.mu.Unlock()
	if malformed != nil {
		r.logger().Warn("registry watcher evicted malformed value",
			slog.String("key", entry.Key),
			slog.Uint64("revision", entry.Revision),
			slog.String("error", malformed.Error()),
		)
	}
}

// CompleteRead removes every interest, chunk and fence entry the read found no evidence of: the
// bucket no longer holds that key.
func (c interestCache) CompleteRead(kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache.CompleteRead()
	r.chunks.CompleteRead()
}

// Unmarked names the interests and chunks the read has no evidence of, held or only in stored, the
// stream's keys, for the watcher to read from the stream's leader before the read completes
// (kvwatch.Copy.Unmarked). Each copy is asked about its own keys of stored (kvchunk.SplitKeys):
// the copy of the chunks about the chunk keys, and the copy of the interests about the rest, so no
// chunk key is read as an interest and no chunk is removed without the leader's answer. This order
// names interests first; the watcher resolves their Needs and applies answers in stream order.
func (c interestCache) Unmarked(stored []string) []string {
	records, chunks := kvchunk.SplitKeys(stored)
	r := c.r
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append(r.cache.Unmarked(records), r.chunks.Unmarked(chunks)...)
}

// Needs names the chunks a put manifest needs that this registry's copy does not hold
// (kvwatch.Dependent). A chunk, marker or record stored whole needs no other key. Each cursor
// call takes the registry's read lock and releases it before the watcher can read a needed key.
func (c interestCache) Needs(entry kvwatch.Entry) func() (key string, more bool) {
	c.r.mu.RLock()
	defer c.r.mu.RUnlock()
	if entry.Op != kvwatch.OpPut || kvchunk.IsChunkKey(entry.Key) {
		return nil
	}
	next := c.r.chunks.Needs(entry.Value)
	if next == nil {
		return nil
	}
	return func() (string, bool) {
		c.r.mu.RLock()
		defer c.r.mu.RUnlock()
		return next()
	}
}

// WaitForCacheReady blocks until both views answer, or until ctx is done. The interest watcher is
// waited for as ready (kvwatch.Watcher.WaitReady), having ended its first scan or failed to
// start, and the role claim watcher as servable (kvwatch.Watcher.WaitComplete): the interest view
// answers from whatever its copy holds, so a partial read still serves, while the role claim view
// refuses every read until a read of its bucket has completed (ErrRoleViewNotReady), so readiness
// alone would let a caller serve a view that answers nothing. After it returns nil, Match sees
// every existing subscription in the bucket and RolesHeldBy answers. A read whose scan timed out
// releases readiness without completing, and the watcher reads the bucket again itself after it,
// so this wait ends on that re-read rather than hanging. Callers bound ctx: a watcher that fails
// to start releases it too, and so does one that can complete no read at all, through its
// terminal error or its stop; the caller then serves the write-through path while /healthz
// exposes the unavailable registry. Its error names the cache that did not answer.
func (r *Registry) WaitForCacheReady(ctx context.Context) error {
	if err := r.watcher.WaitReady(ctx); err != nil {
		return fmt.Errorf("interest cache: %w", err)
	}
	if err := r.roleWatcher.WaitComplete(ctx); err != nil {
		return fmt.Errorf("role claim cache: %w", err)
	}
	return nil
}
