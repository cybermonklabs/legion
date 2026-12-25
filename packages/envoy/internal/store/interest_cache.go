package store

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

func newInterestCopy(r *Registry) kvwatch.Copy[storedRow] {
	return kvwatch.NewCopy(kvwatch.Rows[storedRow]{Decode: r.decodeStoredLocked, Stored: r.indexInterestLocked, Removed: r.unindexInterestLocked})
}

func (r *Registry) indexInterestLocked(sessionID string, item, _ storedRow, _ bool) {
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

var interestKeys = JSONKeys(reflect.TypeFor[Interest]())

func decodeInterestValue(data []byte) (Interest, error) {
	var item Interest
	unknown, err := DecodeKeeping(data, &item, interestKeys)
	if err != nil {
		return Interest{}, err
	}
	item.unknown = unknown
	return item, nil
}

func encodeInterest(item Interest) ([]byte, error) {
	return EncodeKeeping(item, item.unknown)
}

type interestCache struct{ r *Registry }

func (c interestCache) BeginRead(read kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache.BeginRead(read)
	r.chunks.BeginRead(read)
}

func (c interestCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	if entry.Key == kvrecords.HoldBarrierKey {
		return
	}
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

func (c interestCache) CompleteRead(kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache.CompleteRead()
	r.chunks.CompleteRead()
}

func (r *Registry) WaitForCacheReady(ctx context.Context) error {
	if err := r.watcher.WaitReady(ctx); err != nil {
		return fmt.Errorf("interest cache: %w", err)
	}
	if err := r.roleWatcher.WaitComplete(ctx); err != nil {
		return fmt.Errorf("role claim cache: %w", err)
	}
	return nil
}
