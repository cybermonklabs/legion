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

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	readsAtOnce = 16
	// readWholeEvery is how long the copy can name a former holder. All waits leaderTry/2 for a whole read and then
	// is an error, so a read of all leases has to end well within that.
	readWholeEvery = time.Minute
)

var errBehind = errors.New("the copy of the leases is not whole now")

type heldLeases struct {
	bucket  *Bucket
	seen    *Seen
	watcher *kvwatch.Watcher

	mu     sync.Mutex
	leases kvwatch.Copy[lease]
}

type lease struct {
	value    []byte
	revision uint64
}

func follow(ctx context.Context, leases *Bucket, seen *Seen, logger *slog.Logger, options ...kvwatch.Option) (*heldLeases, error) {
	h := &heldLeases{bucket: leases, seen: seen, leases: kvwatch.NewCopy(kvwatch.Rows[lease]{
		Decode: func(entry kvwatch.Entry) (lease, bool, error) { return lease{entry.Value, entry.Revision}, true, nil },
	})}
	h.watcher = kvwatch.New("role leases", leases.kv, h, append([]kvwatch.Option{kvwatch.WithLogger(logger), kvwatch.WithScheduledRead(readWholeEvery)}, options...)...)
	return h, h.watcher.Rewatch(ctx, leases.conn)
}

func (h *heldLeases) end() {
	ctx, cancel := context.WithTimeout(context.Background(), storeLimit)
	defer cancel()
	h.watcher.End(ctx)
}

// All asks the leader how far the bucket is, so an answer has every write that was confirmed before the
// call. The watch hears of no deletion, so a key that the leader does not list counts as gone. A watch that
// ended, or that follows nothing, on a connection that still works is started again, and the next call has its
// copy. A server that cannot open a block sends the watch nothing of the leases in it, so a lease that the leader
// lists and the watch did not bring is read by itself, also where the copy still has an older one. Only a whole read
// tells of such an older one: a watch that was down goes on after the gap and is silent about it, so the role can
// have its former holder here until the next whole read. The watch does not say who wrote a value or a removal, so
// each new one is read once by itself, which also repairs it, and so is a lease that this process has seen and that
// is not listed. A role whose lease is spoiled, or older than the one that was seen, or that the leader lists and
// cannot read, has a value that nobody can decode, so that it does not hide the others. After any other error the
// next call reads only what this one could not.
func (h *heldLeases) All(ctx context.Context) (map[string][]byte, error) {
	if h.watcher.Err() != nil || h.watcher.NeedsRead() {
		if err := h.watcher.Rewatch(ctx, h.bucket.conn); err != nil {
			return nil, err
		}
	}
	before, asked := h.seen.all()
	progress, err := atLeader(ctx, func(ctx context.Context) (kvwatch.Progress, error) {
		return h.watcher.WaitCaughtUp(ctx, leaderTry/2)
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	if !progress.CaughtUp {
		return nil, errBehind
	}
	firstRead, end := context.WithTimeout(ctx, leaderTry/2)
	defer end()
	if err := h.watcher.WaitFollowing(firstRead); err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	unread := h.watcher.Unread()
	stored, err := h.bucket.Keys(ctx, ">")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBehind, err)
	}
	h.seen.followedAt(asked)
	slices.Sort(stored)
	h.mu.Lock()
	leases := maps.Collect(h.leases.All())
	h.mu.Unlock()
	maps.DeleteFunc(leases, func(key string, _ lease) bool {
		_, there := slices.BinarySearch(stored, key)
		return !there || slices.Contains(unread, key)
	})
	for _, key := range slices.AppendSeq(stored, maps.Keys(before)) {
		if _, there := leases[key]; !there {
			leases[key] = lease{}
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
		known, seen := before[key]
		if _, notRole := rolelease.ParseRole(key); notRole != nil || seen && known.is(l) {
			if l.value != nil {
				add(key, l.value)
			}
			continue
		}
		reads.Go(func() error {
			switch record, err := h.bucket.Read(ctx, key); {
			case nobodyKnows(err):
				add(key, nil)
			case err != nil:
				return err
			case record.Found:
				add(key, record.Value)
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
