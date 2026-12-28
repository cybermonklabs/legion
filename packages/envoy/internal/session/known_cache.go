package session

import (
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

type knownCache struct{ s *KnownSessions }

func (c knownCache) BeginRead(read kvwatch.Read) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.records.BeginRead(read)
	c.s.chunks.BeginRead(read)
	c.s.census.BeginRead(read)
	c.s.expiryWalk.BeginRead(read)
}

func (c knownCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if kvchunk.IsChunkKey(entry.Key) {
		_ = c.s.chunks.Delivered(entry)
		c.s.markers.Delivered(entry, c.s.now())
		return
	}
	if entry.Key == ExpiryWalkKey {
		if err := c.s.expiryWalk.Delivered(entry); err != nil {
			c.s.logger().Warn("known session store could not read its expiry cursor", slog.String("error", err.Error()))
		}
		return
	}
	if strings.HasPrefix(entry.Key, CensusKeyPrefix) {
		if c.s.censusView {
			_ = c.s.census.Delivered(entry)
		}
		return
	}
	if err := c.s.records.Delivered(entry); err != nil {
		c.s.logger().Warn("known session store evicted a malformed record",
			slog.String("key", entry.Key), slog.Uint64("revision", entry.Revision), slog.String("error", err.Error()))
	}
}

func (c knownCache) CompleteRead(kvwatch.Read) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.records.CompleteRead()
	c.s.chunks.CompleteRead()
	c.s.census.CompleteRead()
	c.s.expiryWalk.CompleteRead()
	select {
	case <-c.s.firstRead:
	default:
		close(c.s.firstRead)
	}
}
