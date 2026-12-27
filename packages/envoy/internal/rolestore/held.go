package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

var errBehind = errors.New("the copy of the leases is not whole now")

// heldLeases follows the bucket of the leases. It is the cache of its own watcher.
type heldLeases struct {
	conn    *nats.Conn
	watcher *kvwatch.Watcher

	mu     sync.Mutex
	leases kvwatch.Copy[[]byte]
}

func follow(ctx context.Context, leases *Bucket, logger *slog.Logger) (*heldLeases, error) {
	h := &heldLeases{conn: leases.conn, leases: kvwatch.NewCopy(kvwatch.Rows[[]byte]{
		Decode: func(entry kvwatch.Entry) ([]byte, bool, error) { return entry.Value, true, nil },
	})}
	h.watcher = kvwatch.New("role leases", leases.kv, h, kvwatch.WithLogger(logger))
	return h, h.watcher.Rewatch(ctx, h.conn)
}

func (h *heldLeases) end() {
	ctx, cancel := context.WithTimeout(context.Background(), storeLimit)
	defer cancel()
	h.watcher.End(ctx)
}

// All asks the leader how far the bucket is, so an answer has every write that was confirmed before the
// call. A watch that ended on a connection that still works is started again, and the next call has its
// copy.
func (h *heldLeases) All(ctx context.Context) (map[string][]byte, error) {
	if h.watcher.Err() != nil {
		if err := h.watcher.Rewatch(ctx, h.conn); err != nil {
			return nil, err
		}
	}
	seen, err := atLeader(ctx, func(ctx context.Context) (kvwatch.Observation, error) {
		return h.watcher.Observe(ctx, leaderTry/2)
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	if !seen.CaughtUp {
		return nil, errBehind
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Collect(h.leases.All()), nil
}

func (h *heldLeases) BeginRead(read kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.leases.BeginRead(read)
}

func (h *heldLeases) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = h.leases.Delivered(entry)
}

func (h *heldLeases) CompleteRead(kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.leases.CompleteRead()
}
