package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// ScanIdleTimeout is how long a scan of a bucket's existing keys waits for its next entry before it
// gives up as timed out: a cache's read (Watcher), and ScanExistingKeys for the callers that pass
// it. It is the JetStream MaxWait the listener's handles carry, the idle bound nats.go's legacy
// watcher held a scan to before kvwatch moved to the jetstream watcher, which has none.
const ScanIdleTimeout = 10 * time.Second

// KeyScan counts what a key scan or ScanWritesSince delivered. Puts counts entries handed to
// visitLive, from the watch or from the stream's leader. Markers counts the delete and purge
// markers the watch delivered. In a key scan, a key counts in both when the watch delivers a
// marker written after the list and the leader read returns a put. A leader read that finds no
// value adds to neither count. Do not report the counts as one total of "keys": a few claims
// beside many subjects would read as claims left unrestored.
type KeyScan struct {
	Puts    int
	Markers int
	// Prefix is the highest revision ScanExistingRecords' watch delivered, markers included,
	// or zero when it delivered none. It is the scan's peer's prefix, not a leader stream read's
	// LastSeq and not proof that the scan applied every record through that LastSeq.
	Prefix uint64
	// Certificate certifies the first delivery of a ScanExistingRecords watch given ScanCertified
	// (bus.Bracket.Certify): every record of the stream at or below its LastSeq, as of its Sent. A
	// scan with no such certificate leaves it zero (bus.Certificate.Valid), and proves nothing past
	// what it delivered.
	Certificate bus.Certificate
}

// count adds entry to the scan and reports whether it is a live key. A delete, a purge and a
// record the server removed for its TTL (a purge, Entry) are markers.
func (s *KeyScan) count(entry Entry) bool {
	if entry.Op == OpPut {
		s.Puts++
		return true
	}
	s.Markers++
	return false
}

// ScanOption sets how a key scan's watch reads the bucket (ScanMetaOnly). The scan takes no
// jetstream.WatchOpt. Its watch must deliver each key's delete and purge markers, since the scan
// reads from the stream's leader each listed key its watch did not deliver, so a caller's
// IgnoreDeletes would cost one leader read per deleted key; and jetstream.WatchOpt's one method is
// unexported (nats.go v1.55.0 jetstream/kv.go), so the scan could not tell which options it was
// given. IncludeHistory, UpdatesOnly and ResumeFromRevision would each make the watch's first
// delivery something other than the newest message of each key, so none of them can be passed
// either. Use ScanWritesSince to read the writes since a revision.
type ScanOption func(*scanOptions)

// scanOptions is what a scan's ScanOptions set.
type scanOptions struct {
	// metaOnly has the watch deliver no values (ScanMetaOnly).
	metaOnly bool
	// certify has ScanExistingRecords certify its first delivery (ScanCertified).
	certify   bool
	reference bus.StreamState
}

// ScanMetaOnly has the scan's watch deliver each entry without its value (jetstream.MetaOnly), the
// watch nats.go's Keys runs, for a caller that needs only keys and revisions. Unlike Keys, the scan
// keeps each entry's revision, so a caller reads a revision without a round trip per key. A listed
// key the scan reads from the stream's leader is still read whole.
func ScanMetaOnly() ScanOption {
	return func(opts *scanOptions) { opts.metaOnly = true }
}

// ScanCertified has ScanExistingRecords certify its watch's first delivery, as a watcher's whole
// read is certified (certify.go): a read of the stream, the watch's create under a trace of its own
// (bus.TraceSnapshot) and a read of the stream once the create has answered bracket each attempt
// (bus.Bracket.Certify), up to maxCertifyCreates creates within the caller's ctx. Candidates stay
// unread until selection; a usable fallback survives later create or metadata failures and is
// scanned uncertified on exhaustion. A create before the selected scan's first delivery ends takes
// the certificate away (KeyScan.Certificate). The role copy's check takes it (internal/store); no
// other scan does.
func ScanCertified(reference bus.StreamState) ScanOption {
	return func(opts *scanOptions) { opts.certify, opts.reference = true, reference }
}

// scanOptionsOf is what opts set.
func scanOptionsOf(opts []ScanOption) scanOptions {
	var options scanOptions
	for _, opt := range opts {
		opt(&options)
	}
	return options
}

// scanWatchOptions converts the decoded scan options to nats.go's watch options.
func scanWatchOptions(options scanOptions) []jetstream.WatchOpt {
	if !options.metaOnly {
		return nil
	}
	return []jetstream.WatchOpt{jetstream.MetaOnly()}
}

// ScanExistingKeys hands visitLive each live key kv holds under the key pattern keys
// (jetstream.AllKeys for every key), with its value and revision, and returns what it read. The
// keys come from the bucket's stream: its state (bus.KeyValue.ReadStreamState), then the list of
// every key the stream holds a message on through that state's last sequence
// (bus.KeyValue.StoredKeys), which names a key another client writes again while the scan runs. The
// values come from one watch of the same pattern, opened after the list, that delivers the markers
// too. The watch's nil entry ends only its first delivery, and that delivery can end before a key
// another client writes again while it runs, whose new message then comes after the nil entry. So
// the scan ends only once it has handed over each listed key the bucket still holds. After the nil
// entry, the scan reads a listed key from the stream's leader (bus.KeyValue.GetFromLeader) if the
// first delivery left it out or its newest entry for the key is a marker written after the list.
// The scan hands over a value from that read and skips the key if the leader finds none. The scan
// hands over each put the watch delivers, even for a key the list does not name or one it has
// already handed over. visitLive never sees a marker, and an error it returns ends the scan with
// that error.
//
// Beside the watch, a scan sends one STREAM.INFO for the state, one for each page of the list, and
// one stream message get per listed key it reads from the leader. A key whose newest message is
// a delete marker from the list until the scan ends costs no leader read; each other listed key
// costs at most one (a key deleted during the scan, or one whose marker a purge or the age limit
// removes during the scan).
//
// The watch can deliver keys this build cannot read (bus.ErrRefused: too long, or outside nats.go's
// key alphabet), since a watch of a pattern names no key. If the scan needs a leader read of such
// a key, the refusal fails the scan.
//
// A snapshot short of the bucket is not a reading of it, so a scan that did not hand over every
// listed key fails the caller instead of handing it what happened to arrive. The jetstream watcher
// (nats.go v1.55.0 jetstream/kv.go) ends its first delivery two ways: with the nil entry, and by
// closing its updates with no nil at all when its subscription ends first, an ordered consumer it
// could not recreate or a closed connection. It has no idle timer, so the scan holds its own: a
// watch that delivers no entry for idle gives up as timed out. Only the nil entry is a whole first
// delivery. A failed read of the stream's state, of the list or of a key from the leader fails the
// scan too. what names the caller at the head of each of those errors; a watch that cannot be made
// is the error nats.go gave.
//
// ctx is the caller's: the whole read ends with it, so a read answering a request waits no longer
// than that request's own bound. A caller that answers none, and holds the watch to its idle bound
// alone, passes context.Background(), and each read of the stream is then bounded by
// bus.RequestTimeout (bus.WithBucketReadTimeout's bound where the owning client set one). The
// watch lives in a context derived from ctx. Once the scan is done with its watcher -- its first
// delivery whole, timed out, ended by ctx, or ended by visitLive -- a separate goroutine stops it
// and cancels its context, releasing the goroutine nats.go parks on it. The scan never waits for
// that stop's consumer delete. A caller that must wait for the delete uses ScanStops.Context.
// ScanStops.Wait joins Stop, not the drain after it. Retirement reads while the stop runs, joins it
// and keeps reading until the updates close or bus.AbandonedWatcherDrain passes on the idle clock
// after the stop. nats.go's delivery callback blocks holding the watcher's lock on a full 256-entry
// buffer, so a watcher stopped and left unread would park its subscription's goroutine for good.
// A stop that fails is logged through log at WARN, except after the caller's ctx ends, which
// unsubscribes the watch through nats.go itself. An early close cancels the watch's context
// without stopping it.
func ScanExistingKeys(ctx context.Context, kv bus.KeyValue, keys, what string, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	return ScanExistingKeysOn(ctx, kv, keys, what, idle, clock.Real(), log, visitLive, opts...)
}

// ScanExistingKeysOn is ScanExistingKeys whose idle bound runs on idleClock, the clock the caller
// passes: ScanExistingKeys passes clock.Real(), and a caller whose own timers a test drives on a
// clocktest fake (the role claim scan, scanRoleClaims; the Legion agent registry's listing,
// legionagents.Store.list; and on the registry's timer clock the interest marker collector's pass
// and the role claim listing, roleClaimsUntil) passes that clock, so the test moves the fake past
// the idle bound once the scan has armed it, or holds it still, rather than wait it out. A nil
// idleClock is the real clock.
func ScanExistingKeysOn(ctx context.Context, kv bus.KeyValue, keys, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visitLive func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	return drainScan(ctx, kv, []string{keys}, false, what, idle, idleClock, log, visitLive, opts)
}

// ScanFilteredKeys is ScanExistingKeys over several key patterns at once, for a caller reading a
// window of a bucket keyed by time (the webhook redelivery index): the list is read for each pattern
// in turn, each key taken once, and one watcher carries every pattern, so the window costs one
// consumer rather than one per pattern, and one STREAM.INFO for each pattern and page of the list.
// The scan is whole only once it has handed over each listed key of them all that the bucket still
// holds. Its one caller answers no request, so this scan holds its watch to its idle bound and each
// read of the stream to bus.RequestTimeout (bus.WithBucketReadTimeout's bound where the owning
// client set one), as a scan under context.Background() does.
// It owns its watcher's Stop through ScanStops, on success or failure. It returns only after Stop
// returns and the watch context is cancelled, without waiting for discarded updates to finish draining.
func ScanFilteredKeys(kv bus.KeyValue, keys []string, what string, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	var stops ScanStops
	scan, err := drainScan(stops.Context(context.Background()), kv, keys, true, what, idle, clock.Real(), log, visitLive, opts)
	stops.Wait()
	return scan, err
}

// ScanWritesSince hands visitLive each retained put matching keys at or after from (at least 1),
// in stream order, including repeated puts of a key. The watch delivers markers too; they count
// in KeyScan but are not handed to visitLive. This is not a key scan: it takes no list, reads no
// stream state and makes no leader read. The key scans take no revision because they need the
// watch to deliver only the newest message of each key, not a sequence of writes.
//
// The watch's nil entry ends the read. A write made after the watch starts can arrive before or
// after the nil entry. The scan hands it over only if it arrives before the nil entry. A caller
// that keeps the newest revision handed over as its cursor reads the rest next time by starting
// one revision past that cursor. cistore.Writer.ReadMarks does this with a cursor set to the
// newest of the stream's LastSeq and the revisions handed over.
//
// As in ScanExistingKeys, a watch that delivers no entry for idle times out. An early close
// without a nil entry, ctx ending or a visitLive error also fails the read. The watch uses a
// context derived from ctx, with the same independent stop-and-drain ownership as ScanExistingKeys.
func ScanWritesSince(ctx context.Context, kv bus.KeyValue, keys, what string, from uint64, idle time.Duration, log *slog.Logger, visitLive func(Entry) error) (KeyScan, error) {
	if from == 0 {
		return KeyScan{}, fmt.Errorf("%s: the starting revision must be at least 1", what)
	}
	watchCtx, cancel := context.WithCancel(ctx)
	watcher, err := kv.WatchKeys(watchCtx, keys, jetstream.ResumeFromRevision(from))
	if err != nil {
		cancel()
		return KeyScan{}, err
	}
	return scanFirstDelivery(ctx, watcher, cancel, what, idle, clock.Real(), log, visitLive, nil, false)
}

// ScanExistingRecords hands visit every record one watch of kv's keys matching keys delivers in its
// first delivery, delete and purge markers included, each with its key, revision, operation and the
// time the server stored it (Entry.Created): what one watch of the bucket says of each key's last
// record, the markers a live-key scan counts and never hands on among them. It is not a key scan:
// it takes no list and makes no leader read. Its consumer can read a peer behind the stream's
// leader, and a key written again while the watch runs can arrive after its nil entry.
// Neither the nil nor a leader stream-state check proves which records the watch applied.
// KeyScan.Prefix reports the highest revision this watch delivered. The role collector caps its
// floor at Prefix+1; the role copy's check bounds its comparison by the scan's own evidence.
// Its idle bound, its refusal of a watch that ends before its nil entry, ctx's end and its watcher's
// retirement (and ScanStops) are those of ScanExistingKeys's first delivery (scanFirstDelivery),
// with the idle bound on idleClock, as ScanExistingKeysOn's: the registry's timer clock, which a
// test moves (internal/store). A nil idleClock is the real clock. A caller that needs no value
// passes ScanMetaOnly: the role copy's check compares revisions alone (internal/store). One that
// needs the scan proved through a stream read's LastSeq passes ScanCertified, and reads
// KeyScan.Certificate.
// A certified scan keeps its subscription independent of ctx: ctx bounds the create and reads,
// but only the explicit Stop may unsubscribe a successfully created consumer. A caller that
// drains the connection after the scan ends must supply and join a ScanStops owner.
func ScanExistingRecords(ctx context.Context, kv bus.KeyValue, keys, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visit func(Entry) error, opts ...ScanOption) (KeyScan, error) {
	if idleClock == nil {
		idleClock = clock.Real()
	}
	options := scanOptionsOf(opts)
	watchOpts := scanWatchOptions(options)
	if !options.certify {
		watchCtx, cancel := context.WithCancel(ctx)
		watcher, err := kv.WatchKeys(watchCtx, keys, watchOpts...)
		if err != nil {
			cancel()
			return KeyScan{}, err
		}
		return scanFirstDelivery(ctx, watcher, cancel, what, idle, idleClock, log, visit, nil, true)
	}
	// The scan's reads of the stream are its own, as a key scan's listing reads are: they feed no
	// copy, and only decide what the scan may say of its delivery.
	read := func(ctx context.Context) (bus.StreamState, error) { return kv.ReadStreamState(ctx) }
	chosen, err := certifiedScanWatch(ctx, context.WithoutCancel(ctx), kv, keys, watchOpts, what, idleClock, log, read, options.reference)
	if err != nil {
		return KeyScan{}, err
	}
	scan, err := scanFirstDelivery(ctx, chosen.sub.watcher, chosen.sub.cancel, what, idle, idleClock, log, visit, nil, true)
	if err != nil || !chosen.certified() {
		return scan, err
	}
	// The trace's claim decides the certificate: a create of the scan's watch sent before its nil
	// took it away, and one sent after is no part of the delivery the scan returns.
	if chosen.trace.Hold() {
		scan.Certificate = chosen.certificate
	}
	chosen.trace.Settle(true)
	return scan, nil
}

// certifiedScanWatch uses budget for metadata, creates and certification, and watchParent for
// subscription lifetime. Ending the budget must not race a candidate's explicit consumer delete.
// It reads the stream (read), creates the watch under its own trace, and reads the stream again
// (certification.bracket). A watch that is not certified is tried again as a watcher's whole read
// is (certification.again), each watch it does not keep retired (retireScan); with none certified
// a retained usable watch is returned uncertified. With no usable watch the real failure ends the scan.
func certifiedScanWatch(budget, watchParent context.Context, kv bus.KeyValue, keys string, watchOpts []jetstream.WatchOpt, what string, idleClock clock.Clock, log *slog.Logger, read func(context.Context) (bus.StreamState, error), reference bus.StreamState) (attempt, error) {
	c := certification{
		budget:  budget,
		cluster: kv.ConnectedCluster(),
		setup:   reference,
		read:    read,
		create: func() (attempt, error) {
			watchCtx, cancel := context.WithCancel(watchParent)
			watcher, trace, err := tracedWatch(watchCtx, budget, kv, keys, watchOpts...)
			if err != nil {
				cancel()
				return attempt{}, err
			}
			return attemptOf(watcher, cancel, trace), nil
		},
		retire: func(a attempt) {
			retireScan(watchParent, a.sub.watcher, a.sub.watcher.Updates(), a.sub.cancel, what, idleClock, log)
		},
	}
	first, err := c.create()
	if err != nil {
		return attempt{}, err
	}
	c.bracket(&first)
	if first.certified() {
		return first, nil
	}
	kept, _ := c.again(first)
	if !kept.trace.Alive() {
		c.retire(kept)
		return attempt{}, fmt.Errorf("%s: the subscription ended during certification", what)
	}
	return kept, nil
}

// drainScan is both scans (ScanExistingKeys, ScanFilteredKeys) over patterns: the stream's state;
// the list of each pattern's keys through its last sequence; one watch of them all
// (WatchFilteredKeys where filtered, else WatchKeys of the one pattern), opened even when the list
// names no key, so a scan makes exactly one; its first delivery up to the nil entry
// (scanFirstDelivery); and then each listed key that the first delivery left out or whose newest
// entry in it was a marker written after the list, read from the leader in the list's order. The
// first delivery's idle bound runs on idleClock (scanFirstDelivery).
func drainScan(ctx context.Context, kv bus.KeyValue, patterns []string, filtered bool, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visitLive func(Entry) error, opts []ScanOption) (KeyScan, error) {
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return KeyScan{}, fmt.Errorf("%s: read the bucket's stream state: %w", what, err)
	}
	var listed []string
	var settled map[string]bool // true if the key needs no leader read after the watch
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

	watchOpts := scanWatchOptions(scanOptionsOf(opts))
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

	scan, err := scanFirstDelivery(ctx, watcher, cancel, what, idle, idleClock, log, visitLive, func(live Entry) {
		settled[live.Key] = live.Op == OpPut || live.Revision <= state.LastSeq
	}, false)
	if err != nil {
		return KeyScan{}, err
	}

	for _, key := range listed {
		if settled[key] {
			continue
		}
		entry, err := kv.GetFromLeader(ctx, key)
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

// scanFirstDelivery reads a watch through its nil entry, distinguishing an early close, ctx
// ending and the idle bound. beforeCount, if set, sees every entry, including markers. visit sees
// each live entry, and each marker too where markers is set (ScanExistingRecords). The idle
// bound's timer runs on idleClock: ScanExistingKeysOn's through drainScan, ScanExistingRecords'
// own, and the real clock for ScanFilteredKeys and ScanWritesSince. A nil idleClock is the real
// clock.
//
// The caller creates the watch and hands its cancel to this loop. Retirement owns the stop, that
// cancel and the bounded drain (drainAfterStop), so no return waits for the stop's consumer
// delete. If ctx carries a ScanStops owner, the loop registers Stop before it returns and
// releases the registration after Stop returns and cancel runs, not after the drain's tail. An
// early close needs only the cancel, and registers nothing. A failed stop after ctx ends is not
// logged: no caller waits for the scan then. The watcher's stop ends at its connection's loss
// (bus.KeyWatcher.Stop), so a stop the loss cut off returns at the loss, with its WARN naming it,
// rather than at the delete's own wait, and a ScanStops owner waits no longer than that.
func scanFirstDelivery(ctx context.Context, watcher jetstream.KeyWatcher, cancel context.CancelFunc, what string, idle time.Duration, idleClock clock.Clock, log *slog.Logger, visit func(Entry) error, beforeCount func(Entry), markers bool) (KeyScan, error) {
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
		retireScan(ctx, watcher, updates, cancel, what, idleClock, log)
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
			if beforeCount != nil {
				beforeCount(live)
			}
			if markers {
				scan.Prefix = max(scan.Prefix, live.Revision)
			}
			if !scan.count(live) && !markers {
				continue
			}
			if err := visit(live); err != nil {
				return KeyScan{}, err
			}
		case <-timer.C():
			return KeyScan{}, fmt.Errorf("%s: the bucket's watch delivered nothing for %s after %d entries: %w", what, idle, scan.Puts+scan.Markers, ErrScanTimedOut)
		case <-ctx.Done():
			return KeyScan{}, fmt.Errorf("%s: the read's context ended after %d entries, before the bucket's watch had delivered them all: %w", what, scan.Puts+scan.Markers, ctx.Err())
		}
	}
}

// retireScan retires a scan's watcher, whose updates the caller took (updates), once the scan is
// done with it or never read it (certifiedScanWatch): its stop runs on a goroutine of its own and
// is registered with the ScanStops ctx carries, released once the stop has returned and cancel has
// run; meanwhile and for bus.AbandonedWatcherDrain after, on idleClock, its updates are read and
// dropped (drainAfterStop). A failed stop after ctx ends is not logged: no caller waits for the
// scan then.
func retireScan(ctx context.Context, watcher jetstream.KeyWatcher, updates <-chan jetstream.KeyValueEntry, cancel context.CancelFunc, what string, idleClock clock.Clock, log *slog.Logger) {
	stops := scanStopsOf(ctx)
	stops.add()
	go func() {
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			defer stops.done()
			defer cancel()
			if err := watcher.Stop(); err != nil && ctx.Err() == nil {
				log.Warn("could not stop the "+what+" watch of the bucket", slog.String("error", err.Error()))
			}
		}()
		drainAfterStop(updates, stopped, func(d time.Duration, f func()) Timer {
			return idleClock.AfterFunc(d, f)
		}, nil)
	}()
}

// ErrScanTimedOut is the error a scan that delivered no entry within its idle bound carries
// (ScanExistingKeys, ScanWritesSince, ScanExistingRecords).
var ErrScanTimedOut = errors.New("the scan timed out")
