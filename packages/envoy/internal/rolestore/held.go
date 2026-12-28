package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/rolelease"
)

var errBehind = errors.New("the copy of the leases is not whole now")

type heldLeases struct {
	bucket  *Bucket
	watcher *kvwatch.Watcher

	mu     sync.Mutex
	epoch  uint64
	leases kvwatch.Copy[[]byte]
}

func follow(ctx context.Context, leases *Bucket, logger *slog.Logger) (*heldLeases, error) {
	h := &heldLeases{bucket: leases, leases: kvwatch.NewCopy(kvwatch.Rows[[]byte]{
		Decode: func(entry kvwatch.Entry) ([]byte, bool, error) { return entry.Value, true, nil },
	})}
	h.watcher = kvwatch.New("role leases", leases.kv, h, kvwatch.WithLogger(logger))
	return h, h.watcher.Rewatch(ctx, leases.conn)
}

func (h *heldLeases) end() {
	ctx, cancel := context.WithTimeout(context.Background(), storeLimit)
	defer cancel()
	h.watcher.End(ctx)
}

// All asks the leader how far the bucket is, so an answer has every write that was confirmed before the
// call. A watch that ended, or that follows nothing, on a connection that still works is started again, and
// the next call has its copy. A role whose value is spoiled is read by itself, which repairs it, and so is one
// whose lease is older than this process has seen, here or at the last read of it. If that fails, the role has
// its spoiled value or none, so that it does not hide the others.
func (h *heldLeases) All(ctx context.Context) (map[string][]byte, error) {
	if h.watcher.Err() != nil || h.watcher.NeedsRead() {
		if err := h.watcher.Rewatch(ctx, h.bucket.conn); err != nil {
			return nil, err
		}
	}
	before, asked := h.bucket.seen.all()
	now, err := atLeader(ctx, func(ctx context.Context) (kvwatch.Observation, error) {
		return h.watcher.Observe(ctx, leaderTry/2)
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	if !now.CaughtUp {
		return nil, errBehind
	}
	h.bucket.seen.followedAt(asked)
	h.mu.Lock()
	all := maps.Collect(h.leases.All())
	for key, seen := range before {
		if seen.refused || seen.ahead(h.leases.FenceFor(h.epoch, key)) {
			all[key] = nil
		}
	}
	h.mu.Unlock()
	for key, value := range all {
		if _, notRole := rolelease.ParseRole(key); notRole != nil || h.bucket.ours(key, value) {
			continue
		}
		switch record, err := h.bucket.Read(ctx, key); {
		case err != nil:
		case record.Found:
			all[key] = record.Value
		default:
			delete(all, key)
		}
	}
	return all, nil
}

func (h *heldLeases) BeginRead(read kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.epoch = read.Epoch
	h.leases.BeginRead(read)
}

func (h *heldLeases) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	deleted := entry.Op != kvwatch.OpPut
	h.bucket.seen.saw(entry.Key, entry.Revision, deleted, deleted || h.bucket.ours(entry.Key, entry.Value))
	_ = h.leases.Delivered(entry)
}

func (h *heldLeases) CompleteRead(kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.leases.CompleteRead()
}
