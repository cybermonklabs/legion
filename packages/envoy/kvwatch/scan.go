package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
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
	onUnread     func(key string)
}

func ScanMetaOnly() ScanOption {
	return func(opts *scanOptions) { opts.metaOnly = true }
}

// ScanFailOnUnread ends the scan with bus.ErrUnreadableSubject at a key that the stream's leader lists
// and does not read (bus.KeyValue.GetListedFromLeader). A scan without it leaves that key out, as it
// does a deleted one.
func ScanFailOnUnread() ScanOption {
	return func(opts *scanOptions) { opts.failOnUnread = true }
}

// ScanOnUnread hands unread each key that the scan leaves out because the stream's leader lists it and does
// not read it. The scan can still end with an error after that.
func ScanOnUnread(unread func(key string)) ScanOption {
	return func(opts *scanOptions) { opts.onUnread = unread }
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

const lateWatches = 3

// ScanWritesSince hands visitLive each put of keys that the bucket holds from revision from on, in
// stream order, until the leader holds no newer one. Where writes come faster than that, it ends after
// lateWatches past the newest write at its start, and a scan from the revision after the last one handed
// over takes the rest.
// A watch can end its first delivery before a write that replaced a message as the watch was made, and
// it delivers nothing past a block that the stream's leader cannot open. So the scan watches again from
// the last revision delivered, and where a watch delivers nothing, or nothing more for idle, it takes
// the next write from the leader. It goes on past revisions in which the leader lists a write and reads
// none: a bus.ErrUnreadableSubject names them, beside the count of what the scan handed over. It looks for
// the next write that the leader reads in growing steps, one request each, so the revisions it names can
// hold a few that the leader reads between two blocks that it cannot open. Each other error comes with no
// count.
func ScanWritesSince(ctx context.Context, kv bus.KeyValue, keys, what string, from uint64, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...jetstream.WatchOpt) (KeyScan, error) {
	if from == 0 {
		return KeyScan{}, fmt.Errorf("%s: the starting revision must be at least 1", what)
	}
	var whole KeyScan
	var unread []error
	unreadable := func(from, through uint64) {
		unread = append(unread, fmt.Errorf("%s: revisions %d to %d: %w", what, from, through,
			&bus.UnreadableSubjectError{Stream: "KV_" + kv.Bucket(), Subject: "$KV." + kv.Bucket() + "." + keys}))
	}
	var through uint64
	newest := func() (unread bool, err error) {
		through, err = kv.LastRevisionFromLeader(ctx, keys)
		if unread = errors.Is(err, bus.ErrUnreadableSubject); unread {
			var state bus.StreamState
			state, err = kv.ReadStreamState(ctx)
			eventline.APIError("ScanWritesSince", "STREAM.INFO", err)
			if err == nil && !state.FromLeader {
				err = ErrNotFromLeader
			}
			through = state.LastSeq
		}
		if err != nil {
			return unread, fmt.Errorf("%s: read the bucket's newest revision: %w", what, err)
		}
		return unread, nil
	}
	if _, err := newest(); err != nil {
		return KeyScan{}, err
	}
	end := through
	for missed, late := uint64(0), 0; from <= through; {
		if from > end {
			if late == lateWatches {
				break
			}
			late++
		}
		watchCtx, cancel := context.WithCancel(ctx)
		watcher, err := kv.WatchKeys(watchCtx, keys, append([]jetstream.WatchOpt{jetstream.ResumeFromRevision(from)}, opts...)...)
		if err != nil {
			cancel()
			return KeyScan{}, err
		}
		var last uint64
		scan, err := scanFirstDelivery(ctx, watcher, cancel, what, idle, clock.Real(), log, visitLive, func(live Entry) bool {
			if live.Revision < from {
				return false
			}
			last = live.Revision
			return true
		})
		stalled := errors.Is(err, ErrScanTimedOut)
		if err != nil && !stalled {
			return KeyScan{}, err
		}
		whole.Puts += scan.Puts
		whole.Markers += scan.Markers
		from = max(from, last+1)

		newestUnread, err := newest()
		if err != nil {
			return KeyScan{}, err
		}
		if through < from {
			break
		}
		if last != 0 && !stalled && !newestUnread {
			continue
		}

		next, first, err := nextWrite(ctx, kv, keys, from, through)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			if newestUnread || missed == from {
				unreadable(from, through)
				return whole, errors.Join(unread...)
			}
			missed = from
			continue
		case err != nil:
			return KeyScan{}, fmt.Errorf("%s: %w", what, err)
		case first > from:
			unreadable(from, first-1)
		}
		live := LegacyEntry(next)
		if whole.count(live) {
			if err := visitLive(live); err != nil {
				return KeyScan{}, err
			}
		}
		from = live.Revision + 1
	}
	return whole, errors.Join(unread...)
}

func nextWrite(ctx context.Context, kv bus.KeyValue, keys string, from, through uint64) (nats.KeyValueEntry, uint64, error) {
	var next nats.KeyValueEntry
	var failed error
	finds := func(revision uint64) bool {
		if failed != nil {
			return true
		}
		entry, err := kv.NextFromLeader(ctx, keys, revision)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return false
		}
		next, failed = entry, err
		return true
	}
	at, before := from, from
	for step := uint64(1); !finds(at); step *= 2 {
		if at >= through {
			return nil, 0, nats.ErrKeyNotFound
		}
		at, before = min(at+step, through), at+1
	}
	at = before + uint64(sort.Search(int(at-before), func(i int) bool { return finds(before + uint64(i)) }))
	if at > from && finds(from) {
		at = from
	}
	return next, at, failed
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
	var watcher jetstream.KeyWatcher
	if filtered {
		watcher, err = kv.WatchFilteredKeys(watchCtx, patterns, watchOpts...)
	} else {
		watcher, err = kv.WatchKeys(watchCtx, patterns[0], watchOpts...)
	}
	if err != nil {
		cancel()
		return KeyScan{}, err
	}

	var last uint64
	scan, stalled := scanFirstDelivery(ctx, watcher, cancel, what, idle, idleClock, log, visitLive, func(live Entry) bool {
		last = live.Revision
		settled[live.Key] = live.Op == OpPut || live.Revision <= state.LastSeq
		return true
	})
	if stalled != nil {
		if !errors.Is(stalled, ErrScanTimedOut) {
			return KeyScan{}, stalled
		}
		for _, pattern := range patterns {
			if next, err := nextReadable(ctx, kv, pattern, last); err != nil || next != last {
				return KeyScan{}, stalled
			}
		}
	}

	read := kv.GetFromLeader
	if options.failOnUnread || options.onUnread != nil || stalled != nil {
		read = kv.GetListedFromLeader
	}
	unread := false
	for _, key := range listed {
		if settled[key] {
			continue
		}
		entry, err := read(ctx, key)
		if !options.failOnUnread && errors.Is(err, bus.ErrUnreadableSubject) {
			unread = true
			if options.onUnread != nil {
				options.onUnread(key)
			}
			continue
		}
		if errors.Is(err, nats.ErrKeyNotFound) || !options.failOnUnread && bus.LeaderReturnedNoMessage(err) {
			continue
		}
		if err != nil {
			return KeyScan{}, fmt.Errorf("%s: read key %q from the bucket's leader: %w", what, key, err)
		}
		if stalled != nil {
			return KeyScan{}, stalled
		}
		scan.Puts++
		if err := visitLive(LegacyEntry(entry)); err != nil {
			return KeyScan{}, err
		}
	}
	if stalled != nil && !unread {
		return KeyScan{}, stalled
	}
	return scan, nil
}

func scanFirstDelivery(ctx context.Context, watcher jetstream.KeyWatcher, cancel context.CancelFunc, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visitLive func(Entry) error, take func(Entry) bool) (KeyScan, error) {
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
		go func() {
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				defer stops.done()
				defer cancel()
				err := watcher.Stop()
				eventline.APIError("scanFirstDelivery", "CONSUMER.DELETE", err)
				if err != nil && ctx.Err() == nil {
					log.Warn("could not stop the "+what+" watch of the bucket", slog.String("error", err.Error()))
				}
			}()
			drainAfterStop(updates, stopped, func(d time.Duration, f func()) Timer {
				return idleClock.AfterFunc(d, f)
			}, nil)
		}()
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
			if !take(live) {
				continue
			}
			if !scan.count(live) {
				continue
			}
			if err := visitLive(live); err != nil {
				return KeyScan{}, err
			}
		case <-timer.C():
			return scan, fmt.Errorf("%s: the bucket's watch delivered nothing for %s after %d entries: %w", what, idle, scan.Puts+scan.Markers, ErrScanTimedOut)
		case <-ctx.Done():
			return KeyScan{}, fmt.Errorf("%s: the read's context ended after %d entries, before the bucket's watch had delivered them all: %w", what, scan.Puts+scan.Markers, ctx.Err())
		}
	}
}

var ErrScanTimedOut = errors.New("the scan timed out")
