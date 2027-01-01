package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

const readsAtOnce = 16

var errBehind = errors.New("the copy of the leases is not whole now")

type heldLeases struct {
	bucket  *Bucket
	watcher *kvwatch.Watcher

	mu     sync.Mutex
	leases kvwatch.Copy[lease]
	id     string
	made   time.Time
	seen   *SeenLeases
}

type lease struct {
	value    []byte
	revision uint64
}

func follow(ctx context.Context, leases *Bucket, id string, seen *SeenLeases, logger *slog.Logger) (*heldLeases, error) {
	h := &heldLeases{bucket: leases, id: id, seen: seen, leases: kvwatch.NewCopy(kvwatch.Rows[lease]{
		Decode: func(entry kvwatch.Entry) (lease, bool, error) { return lease{entry.Value, entry.Revision}, true, nil },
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
// call. The watch hears of no deletion, so a key that the leader does not list is gone. A watch that ended,
// or that follows nothing, on a connection that still works is started again, and the next call has its
// copy. The watch does not say who wrote a value or a removal, so each new one is read once by itself, which
// also repairs it. A role whose record nobody can know has a value that nobody can decode, so that it does
// not hide the others. After any other error the next call reads only what this one could not.
func (h *heldLeases) All(ctx context.Context) (map[string][]byte, error) {
	if h.watcher.Err() != nil || h.watcher.NeedsRead() {
		if err := h.watcher.Rewatch(ctx, h.bucket.conn); err != nil {
			return nil, err
		}
	}
	progress, err := atLeader(ctx, func(ctx context.Context) (kvwatch.Progress, error) {
		return h.watcher.WaitCaughtUp(ctx, leaderTry/2)
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	if !progress.CaughtUp || !h.watcher.Following() {
		return nil, errBehind
	}
	stored, err := atLeader(ctx, func(ctx context.Context) ([]string, error) { return h.bucket.kv.StoredKeys(ctx, ">", 0) })
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	slices.Sort(stored)
	h.mu.Lock()
	leases, bucket := maps.Collect(h.leases.All()), h.id+h.made.UTC().Format(time.RFC3339Nano)
	h.mu.Unlock()
	maps.DeleteFunc(leases, func(key string, _ lease) bool {
		_, there := slices.BinarySearch(stored, key)
		return !there
	})

	for _, key := range stored {
		if _, held := leases[key]; !held {
			leases[key] = lease{}
		}
	}

	good := h.seen.all(bucket)
	for key := range good {
		if _, held := leases[key]; !held {
			h.seen.forget(key)
		}
	}
	all := make(map[string][]byte, len(leases))
	var mu sync.Mutex
	add := func(key string, value []byte) {
		mu.Lock()
		defer mu.Unlock()
		all[key] = value
	}
	var reads errgroup.Group
	reads.SetLimit(readsAtOnce)
	for key, l := range leases {
		if _, notRole := rolelease.ParseRole(key); notRole != nil || l.revision != 0 && good[key] == l.revision {
			if l.value != nil {
				add(key, l.value)
			}
			continue
		}
		reads.Go(func() error {
			switch record, err := h.bucket.Read(ctx, key); {
			case errors.Is(err, bus.ErrNoGoodValue) || errors.Is(err, bus.ErrUnreadableSubject):
				add(key, nil)
			case err != nil:
				return err
			default:
				h.seen.saw(bucket, key, max(record.Revision, l.revision))
				if record.Found {
					add(key, record.Value)
				}
			}
			return nil
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	return all, nil
}

func (h *heldLeases) BeginRead(read kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.made = read.Stream
	h.leases.BeginRead(read)
}

// Apply keeps a removal as a row without a value, until somebody has read who wrote it.
func (h *heldLeases) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	if entry.Op != kvwatch.OpPut {
		entry.Op, entry.Value = kvwatch.OpPut, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = h.leases.Delivered(entry)
}

func (h *heldLeases) CompleteRead(kvwatch.Read) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.leases.CompleteRead()
}
