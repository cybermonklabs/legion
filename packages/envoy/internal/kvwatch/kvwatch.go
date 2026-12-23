// Package kvwatch keeps an in-memory cache fed by one JetStream KV bucket's watcher, and owns that
// cache's whole watch lifecycle: the first start, readiness, moving to a replacement connection,
// telling the current watcher from one it replaced, recording the terminal error when the current
// watcher ends on its own, and arming nothing once stopped. The interest registry (its interest
// and role claim views), the session registry and the CI store keep one per cache, so the listener
// rewatches, health-checks and stops them all the same way. It also owns the one-shot scan of a
// bucket's existing keys (ScanExistingKeys).
//
// Every watcher is the jetstream package's KV watcher (bus.KeyValue.WatchKeys), never nats.go's
// legacy one: the legacy watcher arms an init timer while its scan is pending, and that timer's
// callback can send on the channels the subscription's end has just closed, a "send on closed
// channel" panic in a goroutine nats.go owns that ends the process whenever the subscription ends
// mid-scan -- a Stop, nats.go's own unsubscribe, a connection closed or drained (nats.go v1.55.0
// kv.go:1210-1236, unfixed through v1.55.0). The jetstream watcher has no timer and closes its
// updates only on its subscription goroutine's exit, so no send can follow the close, and a watcher
// may be stopped at any moment provided it is read until it closes. It has no idle bound either, so
// the watcher owns its scan's: a read whose scan delivers nothing for ScanIdleTimeout, or
// BackoffScanIdleTimeout with a re-read backoff, ends as timed out (consume), and a watcher with a
// re-read backoff retires that read's subscription while its re-read waits (retire).
//
// Every watcher a watch installs is a read of the whole bucket (Cache), or of the keys it watches
// alone (WithKeys). The cache keeps every entry through the read, takes each delivered record as an
// update, and only once the read has delivered every record removes the entries it never touched:
// a read is never preceded by emptying the cache, so a list served from it during the read is the
// copy it had, not a part of the bucket. A read that times out or ends early removes nothing, and a
// timed-out one is read again by the watcher itself. A cache that asks for it (WithScheduledRead)
// is also read whole again on a schedule, a set time after each read that completed, beside the
// reads a watch, a timed-out scan, a recreated bucket and a stream that could not be confirmed
// cause: that read repairs a copy that drifted from its bucket in either direction while it
// followed it. The watcher records whether its copy can be served (Servable): never before its
// first complete read, and not once the copy has stopped following the bucket for longer than a
// bound (the stale episode).
//
// The watcher also finds by itself a bucket deleted, or deleted and created again, under it.
// nats.go's ordered consumer does not end on a recreate: once its idle heartbeats stop it moves
// onto the new stream at the old stream's last sequence + 1, says nothing, and so skips the new
// bucket's first records, every one of them when the old stream was the longer. So the watcher reads
// its bucket's stream every few seconds (probe), again before a read completes, and again before it
// applies a record while following when its last confirmation is older than nats.go could have moved
// the consumer (streamConfirmMaxAge), sharing a read already in flight and sending none of its own
// within a probe interval of the last one (confirmation). A different stream stops the copy
// following at once and the watcher reads the new bucket whole; a missing one stops it following
// until the bucket is back, and reads that keep failing stop it following once they outlast the
// stale bound (unread). Check, the stores' health probe, stays the fallback for a recreate these
// reads missed.
package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// Cache is what a watcher feeds: one in-memory copy of a bucket, read again whole by every watcher
// a watch installs. Each hook is called with the watcher's own locks taken as its ordering needs
// and its state lock released, so a hook may take the cache's own mutex and, under it, call the
// watcher's read accessors (Handle, Epoch, Following): the order is the cache's mutex, then the
// watcher's, never the reverse. No two hooks of one watcher run at once.
type Cache interface {
	Apply(entry Entry, read Read)
	BeginRead(read Read)
	CompleteRead(read Read)
}

// ScanEnd is a Cache that is told when the current read's scan has ended, its whole snapshot
// delivered: a record Apply takes after EndScan, and before CompleteRead, was stored while the
// read waited for its consumer to deliver the newest record of its keys (completeRead), a write
// made during the read and not one its scan found. It is called as the other hooks are, and only
// for a scan that ended at its nil; a scan the idle wait ended completes nothing.
type ScanEnd interface {
	EndScan(read Read)
}

// Read names one read of the bucket: the watcher generation that reads it, as the cache sees it.
type Read struct {
	Epoch      uint64
	Recreated  bool
	MaxAge     time.Duration
	Stream     time.Time
	LastSeq    uint64
	StreamRead uint64
}

// Watcher is one cache's KV watcher, from New.
type Watcher struct {
	name              string
	bucket            string
	cache             Cache
	log               *slog.Logger
	keys              string
	requestWait       time.Duration
	now               func() time.Time
	staleBound        time.Duration
	probeInterval     time.Duration
	scheduledInterval time.Duration
	scanIdle          time.Duration
	rereadWait        time.Duration
	rereadBackoff     Backoff
	rereads           int

	ready     chan struct{}
	readyOnce sync.Once

	applyMu sync.Mutex

	first bus.KeyValue

	after       AfterFunc
	idleAfter   AfterFunc
	beforeApply func(Read)

	mu              sync.RWMutex
	kv              bus.KeyValue
	watcher         *subscription
	generation      uint64
	stopped         bool
	err             error
	completeChanged chan struct{}
	repairTimer     Timer
	rereadTimer     Timer
	scheduledTimer  Timer
	probeTimer      Timer
	idleTimer       Timer
	stream          time.Time
	confirmedAt     time.Time
	confirming      int
	confirmDone     chan struct{}
	attemptedAt     time.Time
	unreadSince     time.Time
	epoch           uint64
	bound           time.Duration
	applied         uint64
	appliedChanged  chan struct{}
	streamReads     uint64
	// waitSince is when the current read began waiting for its consumer to deliver the newest
	// record of its keys (completeRead's settle), on now, zero while it waits for none. The wait
	// ends where its read stops waiting: the read's end past it (finishRead, finishWaitedRead), its
	// idle expiry (expireWait), and the end of its generation (watch, recordEnd, Stop, retire).
	// incompleteSince is when the first of an unbroken run of reads that completeRead read again
	// without completing began waiting, or failed for one that never waited (readIncomplete), zero
	// once a read completes (finishRead); incompleteRuns counts the run's reads and incompleteErr
	// is the last one's error. ReadErr reports the run, or else the wait, once it outlasts the
	// stale bound.
	waitSince       time.Time
	incompleteSince time.Time
	incompleteRuns  int
	incompleteErr   error

	completedOnce   bool
	following       bool
	staleSince      time.Time
	reading         bool
	disconnects     uint64
	readDisconnects uint64

	watching int
	idle     chan struct{}
	retired  []*subscription
	stopping map[*subscription]chan error
	ended    bool
	endCause error
	endOnce  sync.Once
}

// New returns the watcher that feeds cache from the bucket kv is a handle on. name labels its log
// lines and its terminal error ("<name> watcher stopped"). Every watcher it installs is a read of
// the whole bucket (Cache): the cache keeps its entries through the read and removes what the read
// did not find only once it completes. New watches nothing until Start. kv is a bus.KeyValue, the
// handle bus.EnsureKeyValue (or bus.OpenKeyValueWaiting) opens, and each Rewatch opens its
// replacement with bus.OpenKeyValue, or with bus.OpenKeyValueWaiting at the same wait for a handle
// that has one (bus.KeyValue.DefaultWait), so every handle the store reads and writes through
// checks its keys.
func New(name string, kv bus.KeyValue, cache Cache, options ...Option) *Watcher {
	w := &Watcher{
		name:            name,
		bucket:          kv.Bucket(),
		cache:           cache,
		keys:            jetstream.AllKeys,
		requestWait:     defaultRequestWait,
		now:             time.Now,
		staleBound:      defaultStaleBound,
		probeInterval:   streamProbeInterval,
		scanIdle:        ScanIdleTimeout,
		rereadWait:      RereadDelay,
		ready:           make(chan struct{}),
		completeChanged: make(chan struct{}),
		first:           kv,
		kv:              kv,
		after:           func(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) },
	}
	for _, option := range options {
		option(w)
	}
	if w.idleAfter == nil {
		w.idleAfter = w.after
	}
	w.bound = w.staleBound
	return w
}

func (w *Watcher) logger() *slog.Logger {
	if w.log == nil {
		return slog.Default()
	}
	return w.log
}

// Start arms the first watcher in the background, so a store's Open never waits on its watch. The
// watch fails only before it has installed a watcher, so the error is always the first watch's
// own. While no watcher is current it is logged at ERROR, recorded and followed by the readiness
// release, so a caller waiting for the cache sees a cache with no complete read (which Servable
// refuses) rather than hanging. When a reconnect hook's Rewatch has installed one meanwhile, it
// does none of that: the failure is logged at INFO, since the replacement already feeds the cache,
// and that watcher releases readiness once it has delivered every existing key. An operator is
// paged for a cache nothing feeds, not for a failed watch a repair has already taken over, and the
// end of a replaced watcher is silent on the other path too (consume).
//
// The read it orders is under way from here, not from the moment its watch takes the locks: a
// caller's Open returns as soon as this returns, and until the watch has installed its read or
// failed, the copy is one no Rewatch would repair, so NeedsRead must not report it. Without that
// the listener's self-health check reads a cache it has just opened as one to rebuild
// (cmd/listener/main.go, errCacheNeedsRead).
func (w *Watcher) Start() {
	w.mu.Lock()
	if !w.stopped {
		w.reading = true
	}
	w.mu.Unlock()
	go func() {
		err := w.watch(context.Background(), w.first, 0)
		if err == nil {
			return
		}
		w.mu.Lock()
		current := w.watcher != nil
		if !current && !w.stopped {
			w.err = err
			w.reading = false
			w.wakeComplete()
		}
		w.mu.Unlock()
		if current {
			w.logger().Info(w.name+" first watch failed after a rewatch replaced it; the replacement feeds the cache",
				slog.String("error", err.Error()))
			return
		}
		w.logger().Error(w.name+" watch failed", slog.String("error", err.Error()))
		w.signalReady()
	}()
}

// Rewatch opens the bucket on conn and replaces the current watcher with one there, clearing a
// recorded terminal error once the replacement has started; the replacement reads the whole bucket
// again (Cache). The handle (KV) moves with it, so the store writes through the connection its
// cache reads. After a server restart conn is the connection the store opened on, reconnected in
// place; when the bus replaces a closed connection, conn is the new one and the cache moves to it.
// A failure leaves the watcher, the handle and whether the copy follows its bucket as they were: a
// healthy watcher stays following, and one that had stopped already began its stale episode.
// After Stop it arms nothing and still moves the handle. A failure reports nothing of its own: it
// is not the end of the attempt to repair, because another attempt follows. The bus arms one
// within seconds while its hooks are due after a connection event (internal/bus/recovery.go,
// recoverUntilHealthy), and a watcher that stopped on its own while the hooks are current is
// rewatched by the listener's self-health rebuild on the monitor's tick instead
// (cmd/listener/main.go, rewatchListenerKVWatchers, called from rebuildListenerDependencies).
// Either way the wait armed at the stop reports the outage once, at bus.RepairGrace (closed). The
// error is returned unchanged, which its caller already logs. The move waits on nothing past ctx,
// which a reconnect hook passes as the run's context: the bucket's open, the stream read and the
// watcher's create are made under it, and the legacy lookup and the previous watcher's consumer
// delete, which nats.go gives no context, are waited for only until it ends (bus.OpenKeyValue,
// watch). So a move on a connection that drops ends at the drop; the watcher a move installs does
// not end with ctx (watch). The legacy lookup of the bucket's open and the legacy handle the move
// installs use the watcher's request wait as their JetStream MaxWait (WithRequestWait). A handle
// opened with a default wait for its jetstream requests (bus.OpenKeyValueWaiting, read back by
// bus.KeyValue.DefaultWait) is opened again with the same wait, so a write with no deadline of its
// own waits as long after the move as before it.
func (w *Watcher) Rewatch(ctx context.Context, conn *nats.Conn) error {
	js, err := bus.JetStreamOn(conn, nats.MaxWait(w.requestWait))
	if err != nil {
		return fmt.Errorf("open %s JetStream: %w", w.name, err)
	}
	var kv bus.KeyValue
	if wait := w.KV().DefaultWait(); wait > 0 {
		kv, err = bus.OpenKeyValueWaiting(ctx, conn, js, w.bucket, wait)
	} else {
		kv, err = bus.OpenKeyValue(ctx, conn, js, w.bucket)
	}
	if err != nil {
		return fmt.Errorf("open %s KV bucket: %w", w.name, err)
	}
	if err := w.watch(ctx, kv, 0); err != nil {
		return fmt.Errorf("watch %s KV bucket: %w", w.name, err)
	}
	return nil
}

// Name is the watcher's name, as passed to New, which labels its log lines and terminal error.
func (w *Watcher) Name() string {
	return w.name
}

// RequestWait is the JetStream MaxWait of the legacy lookup and the legacy handle a Rewatch opens
// (WithRequestWait, defaultRequestWait unless set).
func (w *Watcher) RequestWait() time.Duration {
	return w.requestWait
}

// KV is the bucket handle the store reads and writes through.
func (w *Watcher) KV() bus.KeyValue {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.kv
}

// Handle is the bucket handle the store reads and writes through and the epoch of the bucket it is
// a handle on, read together: a store captures both before a KV call and applies the call's result
// to its cache only while Epoch is still that epoch, so a result from a bucket since recreated
// never fences out the new bucket's revisions.
func (w *Watcher) Handle() (bus.KeyValue, uint64) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.kv, w.epoch
}

// Epoch is the current read's Read.Epoch: it moves only when a watch installs onto a recreated
// bucket.
func (w *Watcher) Epoch() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.epoch
}

// StreamReads is how many reads of the bucket's stream this watcher's watches have begun, each the
// start of a read: a copy stamps with it a key a write site applied in a read's gap, after that
// read's stream read and before its BeginRead (Copy.stamp).
func (w *Watcher) StreamReads() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.streamReads
}

// Err is the current watcher's terminal error, or nil while it runs.
func (w *Watcher) Err() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.err
}

// Ready reports whether the cache is ready: the current watcher's read ended (its scan timed out,
// or the read completed or completed nothing: readEnded) or the
// watcher ended on its own, or the first start failed with no watcher current. It is the one-shot
// release of a startup's warm-up, not whether the copy can be served (Servable).
func (w *Watcher) Ready() bool {
	select {
	case <-w.ready:
		return true
	default:
		return false
	}
}

// WaitReady blocks until the cache is ready or ctx is done. Callers bound ctx: a watch on a
// healthy cluster completes in milliseconds, but a bucket can be unreachable.
func (w *Watcher) WaitReady(ctx context.Context) error {
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Watcher) watch(run context.Context, kv bus.KeyValue, expect uint64) error {
	w.mu.Lock()
	stopped := w.stopped
	if stopped {
		w.kv = kv
	} else {
		w.watching++
	}
	disconnects := w.disconnects
	w.streamReads++
	streamRead := w.streamReads
	w.mu.Unlock()
	if stopped {
		return nil
	}
	defer w.watchDone()
	started := time.Now()
	sent := w.now()
	state, err := kv.ReadStreamState(run)
	if err != nil {
		return err
	}
	stream := state.Created
	ctx, cancel := context.WithCancel(context.Background())
	abandon := context.AfterFunc(run, cancel)
	watcher, err := kv.WatchKeys(ctx, w.keys)
	if !abandon() {
		if err == nil {
			sub := &subscription{watcher: watcher, cancel: cancel}
			sub.retireWithin(run, w.after)
		}
		cancel()
		return fmt.Errorf("create the %s watcher: %w", w.name, run.Err())
	}
	if err != nil {
		cancel()
		return err
	}
	sub := &subscription{watcher: watcher, cancel: cancel}
	w.applyMu.Lock()
	w.mu.Lock()
	if w.stopped {
		w.kv = kv
		ended, endCause := w.ended, w.endCause
		if !ended {
			w.retired = append(w.retired, sub)
		}
		w.mu.Unlock()
		w.applyMu.Unlock()
		go sub.discard()
		if ended {
			w.logEnd(lateStop(sub.stop(), endCause))
		}
		return nil
	}
	older := expect == 0 && w.err == nil && w.watcher != nil && stream.Before(w.stream)
	if older || (expect != 0 && w.generation != expect) {
		w.mu.Unlock()
		w.applyMu.Unlock()
		sub.retireWithin(run, w.after)
		return nil
	}
	previous := w.watcher
	recreated := !w.stream.IsZero() && !stream.Equal(w.stream)
	if recreated {
		w.epoch++
	}
	w.applied = 0
	w.wakeApplied()
	w.generation++
	generation := w.generation
	w.watcher = sub
	w.kv = kv
	w.stream = stream
	w.confirmedAt = sent
	w.unreadSince = time.Time{}
	w.err = nil
	w.bound = w.boundFor(state.MaxAge)
	w.stopFollowing()
	w.reading = true
	w.readDisconnects = disconnects
	w.clearRepairArm()
	w.clearRereadArm()
	w.clearScheduledArm()
	w.armProbe(generation)
	idle := make(chan struct{}, 1)
	idleSince := w.now()
	w.armIdle(w.scanIdle, idle)
	w.waitSince = time.Time{}
	read := Read{Epoch: w.epoch, Recreated: recreated, MaxAge: state.MaxAge, Stream: stream, LastSeq: state.LastSeq, StreamRead: streamRead}
	w.mu.Unlock()
	w.cache.BeginRead(read)
	w.applyMu.Unlock()
	if recreated {
		w.logger().Info(w.name+" bucket was recreated; its cache is re-read from the new bucket and kept until the read completes",
			slog.String("bucket", w.bucket))
	}
	if previous != nil {
		stopped := make(chan struct{})
		go func() {
			_ = previous.stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-run.Done():
		}
	}
	go w.consume(sub, generation, read, started, idle, idleSince)
	return nil
}

func (w *Watcher) consume(sub *subscription, generation uint64, read Read, started time.Time, idle chan struct{}, since time.Time) {
	var scan KeyScan
	scanning := true
	var settle uint64
	last := since
	updates := sub.watcher.Updates()
	for {
		var delivered jetstream.KeyValueEntry
		select {
		case entry, open := <-updates:
			if !open {
				w.closed(sub, generation)
				return
			}
			delivered = entry
		case <-idle:
			switch {
			case scanning && w.idleExpired(generation, last, idle):
				scanning = false
				settle = w.endScan(generation, read, scan, started, true, idle)
			case settle != 0 && w.idleExpired(generation, last, idle):
				w.expireWait(generation, read, settle)
				settle = 0
				w.readEnded(generation)
			}
			continue
		}
		if delivered == nil {
			if scanning {
				scanning = false
				last = w.now()
				settle = w.endScan(generation, read, scan, started, false, idle)
			}
			continue
		}
		entry := JetStreamEntry(delivered)
		if scanning {
			if w.beforeApply != nil {
				w.beforeApply(read)
			}
			scan.count(entry)
			last = w.now()
		}
		w.applyCurrent(entry, generation, read)
		if settle != 0 {
			last = w.now()
			if entry.Revision >= settle {
				settle = 0
				w.finishWaitedRead(generation, read)
				w.readEnded(generation)
			}
		}
	}
}

func (w *Watcher) endScan(generation uint64, read Read, scan KeyScan, started time.Time, timedOut bool, idle chan<- struct{}) uint64 {
	w.mu.Lock()
	current := generation == w.generation
	if current {
		w.clearIdleArm()
	}
	w.mu.Unlock()
	if current {
		w.logWarmUp(scan, time.Since(started), timedOut)
	}
	var settle uint64
	if timedOut {
		w.mu.Lock()
		w.readAgainLater(generation, w.rereadDelay(false), timedOutCause)
		w.mu.Unlock()
	} else {
		w.tellScanEnded(generation, read)
		settle = w.completeRead(generation, read, idle)
	}
	if settle == 0 {
		w.readEnded(generation)
	}
	return settle
}

func (w *Watcher) readEnded(generation uint64) {
	if w.current(generation) {
		w.signalReady()
	}
}

func (w *Watcher) closed(sub *subscription, generation uint64) {
	sub.cancel()
	w.mu.Lock()
	if w.watcher != sub {
		w.mu.Unlock()
		return
	}
	err := errors.New(w.name + " watcher stopped")
	w.recordEnd(generation, err)
	w.mu.Unlock()
	w.reportEnd(err)
}

func (w *Watcher) reportEnd(err error) {
	w.logger().Warn(w.name+" watcher stopped", slog.String("error", err.Error()))
	w.signalReady()
}

func (w *Watcher) recordEnd(generation uint64, err error) {
	w.watcher = nil
	w.clearIdleArm()
	w.waitSince = time.Time{}
	w.clearScheduledArm()
	w.err = err
	w.stopFollowing()
	w.wakeComplete()
	w.repairTimer = w.after(unrepairedDelay, func() { w.reportUnrepaired(generation) })
}

func (w *Watcher) armIdle(d time.Duration, idle chan<- struct{}) {
	w.clearIdleArm()
	w.idleTimer = w.idleAfter(d, notify(idle))
}

func notify(ch chan<- struct{}) func() {
	return func() {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (w *Watcher) idleExpired(generation uint64, last time.Time, idle chan<- struct{}) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation || w.stopped || w.idleTimer == nil {
		return false
	}
	if remaining := w.scanIdle - w.now().Sub(last); remaining > 0 {
		w.armIdle(remaining, idle)
		return false
	}
	w.clearIdleArm()
	return true
}

func (w *Watcher) clearIdleArm() {
	if w.idleTimer == nil {
		return
	}
	w.idleTimer.Stop()
	w.idleTimer = nil
}

func (w *Watcher) logWarmUp(scan KeyScan, elapsed time.Duration, timedOut bool) {
	level, outcome := slog.LevelInfo, "completed"
	if timedOut {
		level, outcome = slog.LevelWarn, "timed out"
	}
	w.logger().Log(context.Background(), level, w.name+" cache warm-up",
		slog.String("bucket", w.bucket),
		slog.Int64("elapsed_ms", elapsed.Milliseconds()),
		slog.Int("entries", scan.Puts),
		slog.Int("delete_markers", scan.Markers),
		slog.String("outcome", outcome),
	)
}

func (w *Watcher) applyCurrent(entry Entry, generation uint64, read Read) {
	switch wait, send := w.confirmation(generation); {
	case wait != nil:
		<-wait
	case send:
		w.confirmStream(generation)
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	if !w.current(generation) {
		return
	}
	w.cache.Apply(entry, read)
	w.mu.Lock()
	w.advanceApplied(read.Epoch, entry.Revision)
	w.mu.Unlock()
}

func (w *Watcher) current(generation uint64) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return generation == w.generation
}

func (w *Watcher) signalReady() {
	w.readyOnce.Do(func() { close(w.ready) })
}
