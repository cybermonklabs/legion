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

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

type Cache interface {
	Apply(entry Entry, read Read)
	BeginRead(read Read)
	CompleteRead(read Read)
}

type ScanEnd interface {
	EndScan(read Read)
}

type Read struct {
	Epoch      uint64
	Recreated  bool
	MaxAge     time.Duration
	Stream     time.Time
	LastSeq    uint64
	lostFences bool
}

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

	after      AfterFunc
	idleAfter  AfterFunc
	probeAfter AfterFunc
	hooks      watcherHooks

	halt   context.Context
	halted context.CancelFunc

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
	waitSince       time.Time
	waitOwed        bool
	fenceDrops      uint64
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
	endOnce  sync.Once
}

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
	w.halt, w.halted = context.WithCancel(context.Background())
	for _, option := range options {
		option(w)
	}
	if w.idleAfter == nil {
		w.idleAfter = w.after
	}
	if w.probeAfter == nil {
		w.probeAfter = w.after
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
		stopped := w.stopped
		if !current && !stopped {
			w.err = err
			w.reading = false
			w.wakeComplete()
		}
		w.mu.Unlock()
		switch {
		case current:
			w.logger().Info(w.name+" first watch failed after a rewatch replaced it; the replacement feeds the cache",
				slog.String("error", err.Error()))
			return
		case !stopped:
			w.logger().Error(w.name+" watch failed", slog.String("error", err.Error()))
		}
		w.signalReady()
	}()
}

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

func (w *Watcher) Name() string {
	return w.name
}

func (w *Watcher) RequestWait() time.Duration {
	return w.requestWait
}

func (w *Watcher) KV() bus.KeyValue {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.kv
}

func (w *Watcher) Handle() (bus.KeyValue, uint64) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.kv, w.epoch
}

// StreamHandle returns the handle and the creation time of the stream it was opened on.
func (w *Watcher) StreamHandle() (bus.KeyValue, time.Time) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.kv, w.stream
}

func (w *Watcher) Epoch() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.epoch
}

func (w *Watcher) Err() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.err
}

func (w *Watcher) Ready() bool {
	select {
	case <-w.ready:
		return true
	default:
		return false
	}
}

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
	disconnects, fenceDrops := w.disconnects, w.fenceDrops
	w.mu.Unlock()
	if stopped {
		return nil
	}
	defer w.watchDone()
	run, stopRun := context.WithCancel(run)
	defer stopRun()
	stopHalt := context.AfterFunc(w.haltContext(), stopRun)
	defer stopHalt()
	started := time.Now()
	sent := w.now()
	state, err := kv.ReadStreamState(run)
	eventline.APIError("Watcher.watch", "STREAM.INFO", err)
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
			if w.retireStopped(sub) {
				return fmt.Errorf("create the %s watcher: %w", w.name, run.Err())
			}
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
		w.retired = append(w.retired, sub)
		w.mu.Unlock()
		w.applyMu.Unlock()
		sub.discard()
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
	read := Read{Epoch: w.epoch, Recreated: recreated, MaxAge: state.MaxAge, Stream: stream, LastSeq: state.LastSeq, lostFences: recreated || w.fenceDrops != fenceDrops}
	w.mu.Unlock()
	w.cache.BeginRead(read)
	if recreated {
		w.mu.Lock()
		w.fenceDrops++
		w.mu.Unlock()
	}
	w.applyMu.Unlock()
	if recreated {
		w.logger().Info(w.name+" bucket was recreated; its cache is re-read from the new bucket and kept until the read completes",
			slog.String("bucket", w.bucket))
	}
	if previous != nil {
		stopped := make(chan struct{})
		if !previous.stop(context.Background(), func(error) { close(stopped) }) {
			previous.cancel()
			close(stopped)
		}
		select {
		case <-stopped:
		case <-run.Done():
		}
	}
	if !bus.GoOnConnection(context.Background(), sub.watcher.Conn(), func(context.Context) { w.consume(sub, generation, read, started, idle, idleSince) }) {
		w.closed(sub, generation)
	}
	return nil
}

func (w *Watcher) consume(sub *subscription, generation uint64, read Read, started time.Time, idle chan struct{}, since time.Time) {
	var scan KeyScan
	scanning := true
	waits := false
	got := newDeliveries(since)
	updates := sub.watcher.Updates()
	step := func(delivered jetstream.KeyValueEntry, open, idled bool) bool {
		switch {
		case idled:
			switch {
			case scanning && w.idleExpired(generation, got.heard, idle):
				scanning = false
				waits = w.endScan(generation, read, scan, started, true, idle, got)
			case waits && w.idleExpired(generation, got.heard, idle):
				waits = false
				w.expireWait(generation, read, got)
				w.readEnded(generation, got)
			}
			return true
		case !open:
			w.closed(sub, generation)
			return false
		case delivered == nil:
			if scanning {
				scanning = false
				waits = w.endScan(generation, read, scan, started, false, idle, got)
			}
			return true
		}
		entry := JetStreamEntry(delivered)
		if scanning {
			w.hooks.scanDelivered(read)
			scan.count(entry)
			got.heard = w.now()
		}
		w.applyCurrent(entry, generation, read)
		got.take(entry)
		if !waits {
			return true
		}
		got.heard = w.now()
		if waits = w.advanceWait(generation, read, idle, got); !waits {
			w.readEnded(generation, got)
		}
		return true
	}
	for {
		var delivered jetstream.KeyValueEntry
		open, idled := true, false
		select {
		case delivered, open = <-updates:
		case <-idle:
			idled = true
		}
		if !w.enterCurrent(generation) {
			if open {
				for range updates {
				}
			}
			sub.cancel()
			return
		}
		more := step(delivered, open, idled)
		w.watchDone()
		if !more {
			return
		}
	}
}

func (w *Watcher) enterCurrent(generation uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation || w.stopped {
		return false
	}
	w.watching++
	return true
}

func (w *Watcher) endScan(generation uint64, read Read, scan KeyScan, started time.Time, timedOut bool, idle chan<- struct{}, got *deliveries) (waits bool) {
	w.mu.Lock()
	current := generation == w.generation
	if current {
		w.clearIdleArm()
	}
	w.mu.Unlock()
	if current {
		w.logWarmUp(scan, time.Since(started), timedOut)
	}
	if timedOut {
		w.mu.Lock()
		w.readAgainLater(generation, w.rereadDelay(false), timedOutCause)
		w.mu.Unlock()
	} else {
		w.tellScanEnded(generation, read)
		waits = w.completeRead(generation, read, idle, got)
	}
	if !waits {
		w.readEnded(generation, got)
	}
	return waits
}

func (w *Watcher) readEnded(generation uint64, got *deliveries) {
	got.end()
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
