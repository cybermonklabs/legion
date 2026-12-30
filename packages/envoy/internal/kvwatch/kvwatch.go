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
	StreamRead uint64
	resumeFrom uint64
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
	resumeOnRewatch   bool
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
	replayState     bus.StreamState
	replayBoundary  replayBoundary
	replayKeys      replayKeys
	replayThrough   uint64
	replayComplete  bool
	replayReset     bool

	watching int
	idle     chan struct{}
	retired  []*subscription
	stopping map[*subscription]chan error
	ended    bool
	endCause error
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
	for _, option := range options {
		option(w)
	}
	w.resumeOnRewatch = w.resumeOnRewatch && w.keys == jetstream.AllKeys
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

func (w *Watcher) Start() {
	w.mu.Lock()
	if !w.stopped {
		w.reading = true
	}
	w.mu.Unlock()
	go func() {
		err := w.watch(context.Background(), w.first, 0, false)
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
	if err := w.watch(ctx, kv, 0, w.resumeOnRewatch); err != nil {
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

func (w *Watcher) StreamReads() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.streamReads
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

func (w *Watcher) watch(run context.Context, kv bus.KeyValue, expect uint64, allowResume bool) error {
	w.mu.Lock()
	stopped := w.stopped
	if stopped {
		w.kv = kv
	} else {
		w.watching++
	}
	disconnects := w.disconnects
	previousGeneration := w.generation
	previousApplied := w.applied
	resumeThrough, resumeState, resumeComplete := w.replayThrough, w.replayState, w.replayComplete
	boundary := w.replayBoundary
	since := w.staleSince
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
	eventline.APIError("Watcher.watch", "STREAM.INFO", err)
	if err != nil {
		return err
	}
	var resumeFrom uint64
	var options []jetstream.WatchOpt
	var history historyStatus
	if allowResume && resumeComplete && resumeThrough != ^uint64(0) &&
		state.FromLeader && state.Created.Equal(resumeState.Created) {
		history = boundary.check(run, kv, resumeThrough)
		if history == historyConfirmed && canReplay(resumeState, state, resumeThrough) &&
			(state.MaxAge <= 0 || since.IsZero() || w.now().Sub(since) < state.MaxAge) {
			resumeFrom = resumeThrough + 1
			options = []jetstream.WatchOpt{jetstream.ResumeFromRevision(resumeFrom)}
		}
	}
	stream := state.Created
	ctx, cancel := context.WithCancel(context.Background())
	abandon := context.AfterFunc(run, cancel)
	watcher, err := kv.WatchKeys(ctx, w.keys, options...)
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
		if resumeFrom != 0 && run.Err() == nil {
			return w.watch(run, kv, previousGeneration, false)
		}
		return err
	}
	sub := &subscription{watcher: watcher, cancel: cancel}
	if resumeFrom != 0 {
		confirmed, err := kv.ReadStreamState(run)
		eventline.APIError("Watcher.watch", "STREAM.INFO", err)
		if err != nil || !canReplay(state, confirmed, resumeThrough) {
			sub.retireWithin(run, w.after)
			return w.watch(run, kv, previousGeneration, false)
		}
		state = confirmed
	}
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
	if resumeFrom != 0 && (w.generation != previousGeneration || w.disconnects != disconnects ||
		!w.replayComplete || w.replayThrough != resumeThrough || w.applied > state.LastSeq) {
		w.mu.Unlock()
		w.applyMu.Unlock()
		sub.retireWithin(run, w.after)
		return w.watch(run, kv, previousGeneration, false)
	}
	previous := w.watcher
	recreated := !w.stream.IsZero() && !stream.Equal(w.stream)
	resetHistory := w.resumeOnRewatch && w.generation == previousGeneration &&
		(history == historyDiverged || w.replayReset || (state.FromLeader && state.LastSeq < max(previousApplied, resumeState.LastSeq)))
	recreated = recreated || resetHistory
	if recreated {
		w.epoch++
	}
	w.applied = 0
	if resumeFrom != 0 {
		w.applied = resumeThrough
	}
	w.wakeApplied()
	w.generation++
	generation := w.generation
	w.watcher = sub
	w.kv = kv
	w.stream = stream
	held := w.replayKeys
	if w.resumeOnRewatch {
		w.replayState = state
		w.replayComplete = false
		w.replayKeys = nil
		w.replayReset = false
	}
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
	read := Read{Epoch: w.epoch, Recreated: recreated, MaxAge: state.MaxAge, Stream: stream, LastSeq: state.LastSeq, StreamRead: streamRead, resumeFrom: resumeFrom}
	w.mu.Unlock()
	w.cache.BeginRead(read)
	w.applyMu.Unlock()
	if resetHistory {
		w.logger().Info(w.name+" bucket history changed; its cache is kept until a full read completes",
			slog.String("bucket", w.bucket))
	} else if recreated {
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
	go w.consume(sub, generation, read, newReplayEvidence(w.resumeOnRewatch, read, state, boundary, held), started, idle, idleSince)
	return nil
}

func (w *Watcher) consume(sub *subscription, generation uint64, read Read, replay *replayEvidence, started time.Time, idle chan struct{}, since time.Time) {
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
				settle = w.endScan(generation, read, scan, replay, started, true, idle)
				replay = nil
			case settle != 0 && w.idleExpired(generation, last, idle):
				w.expireWait(generation, read, settle)
				replay = nil
				settle = 0
				w.readEnded(generation)
			}
			continue
		}
		if delivered == nil {
			if scanning {
				scanning = false
				last = w.now()
				settle = w.endScan(generation, read, scan, replay, started, false, idle)
				if settle == 0 {
					replay = nil
				}
			}
			continue
		}
		entry := JetStreamEntry(delivered)
		if replay != nil {
			replay.observe(entry)
			if read.resumeFrom != 0 && replay.gap {
				w.mu.Lock()
				w.rejectReplay(generation, false)
				w.mu.Unlock()
				return
			}
		}
		if scanning {
			if w.beforeApply != nil {
				w.beforeApply(read)
			}
			scan.count(entry)
			last = w.now()
		}
		w.applyCurrent(entry, generation, read)
		if settle != 0 {
			if read.resumeFrom != 0 {
				scan.count(entry)
			}
			last = w.now()
			if entry.Revision >= settle {
				if read.resumeFrom != 0 {
					settle = w.completeRead(generation, read, replay, scan, started, idle)
				} else {
					settle = 0
					w.finishWaitedRead(generation, read, replay, scan, started)
				}
				if settle == 0 {
					replay = nil
					w.readEnded(generation)
				}
			}
		}
	}
}

func (w *Watcher) endScan(generation uint64, read Read, scan KeyScan, replay *replayEvidence, started time.Time, timedOut bool, idle chan<- struct{}) uint64 {
	w.mu.Lock()
	current := generation == w.generation
	if current {
		w.clearIdleArm()
	}
	w.mu.Unlock()
	if current && (read.resumeFrom == 0 || timedOut) {
		w.logWarmUp(scan, time.Since(started), timedOut, false)
	}
	var settle uint64
	if timedOut {
		w.mu.Lock()
		w.readAgainLater(generation, w.rereadDelay(false), timedOutCause)
		w.mu.Unlock()
	} else {
		if read.resumeFrom == 0 {
			w.tellScanEnded(generation, read)
		}
		settle = w.completeRead(generation, read, replay, scan, started, idle)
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

func (w *Watcher) logWarmUp(scan KeyScan, elapsed time.Duration, timedOut, resumed bool) {
	level, outcome := slog.LevelInfo, "completed"
	if timedOut {
		level, outcome = slog.LevelWarn, "timed out"
	} else if resumed {
		outcome = "resumed"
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
	if w.replayComplete {
		switch {
		case entry.Revision == w.replayThrough+1:
			w.replayThrough = entry.Revision
			w.replayBoundary.observe(entry)
			w.replayKeys.note(entry)
		case entry.Revision > w.replayThrough:
			w.replayComplete = false
			w.replayKeys = nil
		}
	}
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
