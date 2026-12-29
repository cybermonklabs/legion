package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

const ScanIdleTimeout = 10 * time.Second

type KeyScan struct {
	Puts    int
	Markers int
}

func (s *KeyScan) count(entry Entry) bool {
	if entry.Op == OpPut {
		s.Puts++
		return true
	}
	s.Markers++
	return false
}

type ScanOption func(*scanOptions)

type scanOptions struct {
	metaOnly     bool
	failOnUnread bool
}

func ScanMetaOnly() ScanOption {
	return func(opts *scanOptions) { opts.metaOnly = true }
}

// ScanFailOnUnread ends the scan with bus.ErrUnreadableSubject at a key that the stream's leader lists
// and does not read (ReadListed). A scan without it leaves that key out, as it does a deleted one.
func ScanFailOnUnread() ScanOption {
	return func(opts *scanOptions) { opts.failOnUnread = true }
}

func ScanExistingKeys(ctx context.Context, kv bus.KeyValue, keys, what string, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	return ScanExistingKeysOn(ctx, kv, keys, what, idle, clock.Real(), log, visitLive, opts...)
}

func ScanExistingKeysOn(ctx context.Context, kv bus.KeyValue, keys, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visitLive func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	return drainScan(ctx, kv, []string{keys}, false, what, idle, idleClock, log, visitLive, opts)
}

func ScanFilteredKeys(kv bus.KeyValue, keys []string, what string, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	var stops ScanStops
	scan, err := drainScan(stops.Context(context.Background()), kv, keys, true, what, idle, clock.Real(), log, visitLive, opts)
	stops.Wait()
	return scan, err
}

// ScanWritesSince hands visitLive each put of keys that the bucket holds from revision from on, in
// stream order. A watch made while a write replaces a message can end its first delivery before
// that write, so the scan watches again from the last revision delivered until the stream's leader
// holds no newer one. The scan ends with bus.ErrUnreadableSubject where the leader lists a write that it
// cannot read: where it finds no newest revision of listed keys, or where two watches in a row deliver
// nothing while the newest revision stays the same.
func ScanWritesSince(ctx context.Context, kv bus.KeyValue, keys, what string, from uint64, idle time.Duration, log *slog.Logger, visitLive func(Entry) error) (KeyScan, error) {
	if from == 0 {
		return KeyScan{}, fmt.Errorf("%s: the starting revision must be at least 1", what)
	}
	var whole KeyScan
	var undelivered uint64
	for {
		watchCtx, cancel := context.WithCancel(ctx)
		watcher, err := kv.WatchKeys(watchCtx, keys, jetstream.ResumeFromRevision(from))
		if err != nil {
			cancel()
			return KeyScan{}, err
		}
		var last uint64
		scan, err := scanFirstDelivery(ctx, kv.Conn(), watcher, cancel, what, idle, clock.Real(), log, visitLive, func(live Entry) bool {
			if live.Revision < from {
				return false
			}
			last = live.Revision
			return true
		})
		if err != nil {
			return KeyScan{}, err
		}
		whole.Puts += scan.Puts
		whole.Markers += scan.Markers
		from = max(from, last+1)
		newest, err := newestRevision(ctx, kv, keys)
		if err != nil {
			return KeyScan{}, fmt.Errorf("%s: read the bucket's newest revision: %w", what, err)
		}
		if newest < from {
			return whole, nil
		}
		if last != 0 {
			undelivered = 0
			continue
		}
		if newest == undelivered {
			return KeyScan{}, fmt.Errorf("%s: two watches from revision %d delivered nothing, and the bucket's newest revision is %d: %w", what, from, newest, unreadable(kv, keys))
		}
		undelivered = newest
	}
}

func drainScan(ctx context.Context, kv bus.KeyValue, patterns []string, filtered bool, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visitLive func(Entry) error, opts []ScanOption) (KeyScan, error) {
	state, err := kv.ReadStreamState(ctx)
	eventline.APIError("drainScan", "STREAM.INFO", err)
	if err != nil {
		return KeyScan{}, fmt.Errorf("%s: read the bucket's stream state: %w", what, err)
	}
	var listed []string
	var settled map[string]bool
	for i, pattern := range patterns {
		keys, err := kv.StoredKeys(ctx, pattern, state.LastSeq)
		if err != nil {
			return KeyScan{}, fmt.Errorf("%s: %w", what, err)
		}
		if i == 0 {
			listed = keys
			settled = make(map[string]bool, len(keys))
			for _, key := range keys {
				settled[key] = false
			}
			continue
		}
		for _, key := range keys {
			if _, alreadyListed := settled[key]; !alreadyListed {
				listed = append(listed, key)
				settled[key] = false
			}
		}
	}
	if settled == nil {
		settled = make(map[string]bool)
	}

	var options scanOptions
	for _, opt := range opts {
		opt(&options)
	}
	var watchOpts []jetstream.WatchOpt
	if options.metaOnly {
		watchOpts = append(watchOpts, jetstream.MetaOnly())
	}
	watchCtx, cancel := context.WithCancel(ctx)
	var watcher *bus.KeyWatcher
	if filtered {
		watcher, err = kv.WatchFilteredKeys(watchCtx, patterns, watchOpts...)
	} else {
		watcher, err = kv.WatchKeys(watchCtx, patterns[0], watchOpts...)
	}
	if err != nil {
		cancel()
		return KeyScan{}, err
	}

	scan, err := scanFirstDelivery(ctx, kv.Conn(), watcher, cancel, what, idle, idleClock, log, visitLive, func(live Entry) bool {
		settled[live.Key] = live.Op == OpPut || live.Revision <= state.LastSeq
		return true
	})
	if err != nil {
		return KeyScan{}, err
	}

	read := kv.GetFromLeader
	if options.failOnUnread {
		read = func(ctx context.Context, key string) (nats.KeyValueEntry, error) { return ReadListed(ctx, kv, key) }
	}
	for _, key := range listed {
		if settled[key] {
			continue
		}
		entry, err := read(ctx, key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return KeyScan{}, fmt.Errorf("%s: read key %q from the bucket's leader: %w", what, key, err)
		}
		scan.Puts++
		if err := visitLive(LegacyEntry(entry)); err != nil {
			return KeyScan{}, err
		}
	}
	return scan, nil
}

func scanFirstDelivery(ctx context.Context, conn *nats.Conn, watcher *bus.KeyWatcher, cancel context.CancelFunc, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visitLive func(Entry) error, take func(Entry) bool) (KeyScan, error) {
	if idleClock == nil {
		idleClock = clock.Real()
	}
	updates := watcher.Updates()
	updatesClosed := false
	defer func() {
		if updatesClosed {
			cancel()
			return
		}
		stops := scanStopsOf(ctx)
		stops.add()
		stopped := make(chan struct{})
		if !bus.GoOnConnection(context.Background(), conn, func(retained context.Context) {
			defer close(stopped)
			defer stops.done()
			defer cancel()
			err := watcher.StopWithin(retained)
			eventline.APIError("scanFirstDelivery", "CONSUMER.DELETE", err)
			if err != nil && ctx.Err() == nil {
				log.Warn("could not stop the "+what+" watch of the bucket", slog.String("error", err.Error()))
			}
		}) {
			cancel()
			stops.done()
			return
		}
		bus.GoOnConnection(context.Background(), conn, func(context.Context) {
			drainAfterStop(updates, stopped, func(d time.Duration, f func()) Timer {
				return idleClock.AfterFunc(d, f)
			}, nil)
		})
	}()
	timer := idleClock.NewTimer(idle)
	defer timer.Stop()
	var scan KeyScan
	for {
		select {
		case entry, open := <-updates:
			if !open {
				updatesClosed = true
				return KeyScan{}, fmt.Errorf("%s: the bucket's watch ended after %d entries, before it had delivered them all", what, scan.Puts+scan.Markers)
			}
			if entry == nil {
				return scan, nil
			}
			timer.Reset(idle)
			live := JetStreamEntry(entry)
			if take != nil && !take(live) {
				continue
			}
			if !scan.count(live) {
				continue
			}
			if err := visitLive(live); err != nil {
				return KeyScan{}, err
			}
		case <-timer.C():
			return KeyScan{}, fmt.Errorf("%s: the bucket's watch delivered nothing for %s after %d entries: %w", what, idle, scan.Puts+scan.Markers, ErrScanTimedOut)
		case <-ctx.Done():
			return KeyScan{}, fmt.Errorf("%s: the read's context ended after %d entries, before the bucket's watch had delivered them all: %w", what, scan.Puts+scan.Markers, ctx.Err())
		}
	}
}

var ErrScanTimedOut = errors.New("the scan timed out")
