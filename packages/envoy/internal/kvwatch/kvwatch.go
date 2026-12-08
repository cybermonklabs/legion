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
	// Apply takes one record the current read delivered. A record from a watcher already replaced
	// is dropped before it reaches the cache.
	Apply(entry Entry, read Read)
	// BeginRead says a new read of the whole bucket starts. The cache keeps every entry through it.
	// A read whose Recreated is set reads a bucket that was deleted and created again, whose
	// revisions number from 1 again, so the cache drops its revision fence (and keeps its entries).
	BeginRead(read Read)
	// CompleteRead says the read delivered every record of its bucket: the cache removes the entries
	// the read found no evidence of (Copy.CompleteRead). The watcher calls it only once the read
	// has passed its barrier: once the scan has ended the read writes a delete marker on the
	// reserved key bus.BarrierKey (bus.KeyValue.WriteBarrier), its own consumer delivers a record
	// at or past that marker's stream sequence (settling), and the stream's leader answers for
	// every key Unmarked names and every key the answers need; a Dependent cache's answers are
	// applied in stream sequence order (finishSettle, verifyUnmarked). A read that times out or
	// ends before its end marker never completes, and neither does one whose barrier is not
	// written, whose consumer does not reach the barrier within the idle timeout, or whose key
	// list, leader reads or dependency resolution fail (settleFailed): none removes anything. A
	// watcher whose holder writes no key of its bucket (WithoutWrites) writes no barrier: it
	// calls this once the scan has ended and the stream's leader has answered for every key the
	// stream lists and every key Unmarked names (settleWithoutBarrier, verifyStored).
	CompleteRead(read Read)
	// Unmarked names the keys the read has no evidence of among the entries the cache holds,
	// which CompleteRead would remove now, and among stored, the keys the bucket's stream holds a
	// message on, delete markers included, which the cache may never have held (Copy.Unmarked).
	// The watcher asks once the read's own consumer has delivered a record at or past the read's
	// barrier (bus.KeyValue.WriteBarrier), with stored listed from the stream's leader once it has
	// stored through the barrier (bus.KeyValue.StoredKeys). It reads each named key from the
	// stream's leader (bus.KeyValue.HeldFromLeader), resolves the answers' needs (Dependent), and
	// applies every answer through Apply before the read completes, in stream sequence order
	// for a Dependent cache. Thus the completed read holds every key the bucket held at the
	// read's barrier, and CompleteRead removes only a row whose key the leader answered it holds
	// no record of (verifyUnmarked). A watcher whose holder writes no key of its bucket asks once
	// its scan has ended with stored nil, about the entries the cache holds alone: it reads every
	// key the stream's leader lists then, whatever this answers for it, as well as each one this
	// names (verifyStored). A cache that keeps no copy names none.
	Unmarked(stored []string) []string
}

// Read names one read of the bucket: the watcher generation that reads it, as the cache sees it.
type Read struct {
	// Epoch counts the bucket's incarnations the watcher has read: it moves only when a watch
	// installs onto a stream other than the one the watcher read before (the bucket was recreated),
	// and a Rewatch onto the same stream keeps it. A write a store made through a handle of an
	// earlier epoch (Handle) is not applied to the cache.
	Epoch uint64
	// Recreated says this read is the first of a new epoch.
	Recreated bool
	// MaxAge is the stream's MaxAge, the bucket's TTL, as the watch read it before it installed
	// this read: a bucket recreated with another TTL moves it. 0 keeps records for good.
	MaxAge time.Duration
	// Stream is when the bucket's stream was created, as the same read of it found it: the
	// identity of the stream this read reads, which a bucket deleted and created again does not
	// keep.
	Stream time.Time
	// LastSeq is the stream's last sequence as the same read of it found it, before the watch
	// created this read's watcher: a record at a later revision was stored after the read's first
	// request. 0 is a stream that had stored nothing.
	LastSeq uint64
	// StreamRead numbers that read of the stream among every one this watcher's watches began
	// (Watcher.StreamReads), counting from 1: a key a write site applied once that read had begun,
	// at a revision past LastSeq, is the read's evidence of it (Copy.BeginRead); a take the fence
	// dropped is no evidence.
	StreamRead uint64
}

// Watcher is one cache's KV watcher, from New.
type Watcher struct {
	name   string
	bucket string
	cache  Cache
	log    *slog.Logger
	// keys is the pattern of the keys the watcher watches (WithKeys): jetstream.AllKeys unless
	// WithKeys replaced it.
	keys string
	// withoutWrites says the watcher's holder writes no key of the bucket (WithoutWrites): its reads
	// write no barrier and read every stored key from the stream's leader instead (verifyStored).
	withoutWrites bool
	// requestWait is the JetStream MaxWait of Rewatch's legacy lookup and of the legacy handle it
	// installs (WithRequestWait).
	requestWait time.Duration
	// now is the clock the stale episode, the age of a stream confirmation and the time since a
	// scan's last entry (idleExpired) are measured on, time.Now unless WithNow replaced it.
	now func() time.Time
	// staleBound is the longest stale episode served (defaultStaleBound unless WithStaleBound
	// replaced it); a stream's MaxAge can shorten it (boundFor).
	staleBound time.Duration
	// probeInterval is how often the watcher reads its bucket's stream (probe): streamProbeInterval
	// unless WithStreamProbeInterval replaced it, 0 for no periodic probe.
	probeInterval time.Duration
	// scheduledInterval is how long after a read that completed the watcher reads its bucket whole
	// again (scheduledTimer): 0, for no scheduled read, unless WithScheduledRead set it.
	scheduledInterval time.Duration
	// scanIdle is how long a read's scan may deliver nothing before the read ends as timed out
	// (idleExpired): ScanIdleTimeout unless WithRereadBackoff or WithScanIdleTimeout replaced it.
	scanIdle time.Duration
	// rereadBackoff is how long each re-read waits (WithRereadBackoff), the zero value for the fixed
	// delays; rereads counts the re-reads armed since the last read that completed, under mu.
	rereadBackoff Backoff
	rereads       int

	ready     chan struct{}
	readyOnce sync.Once

	// applyMu serializes the cache's hooks, and lets watch wait out an entry already being applied
	// by the watcher it replaces. It is taken before mu.
	applyMu sync.Mutex

	// first is the handle Start watches.
	first bus.KeyValue

	// after arms the wait between a stop nobody asked for and the ERROR that says no repair came,
	// the wait before a read is read again, the wait before a scheduled read and the wait before the
	// next stream probe: time.AfterFunc unless WithAfterFunc replaced it, so a test fires those waits
	// itself. idleAfter arms the scan's idle wait: after, unless WithScanIdleAfterFunc replaced it.
	after     AfterFunc
	idleAfter AfterFunc
	// beforeApply is called with the read before each entry the read's scan delivers is applied
	// (consume): nil, for no call, unless WithBeforeApply set it.
	beforeApply func(Read)

	mu sync.RWMutex
	// kv is the handle the store reads and writes through: first, until a watch moves it together
	// with the watcher, so the store writes through the connection its cache reads.
	kv bus.KeyValue
	// watcher is the current generation's subscription, nil when none runs: before the first
	// install, after its own end (closed) or Stop, and while a re-read of a watcher with a re-read
	// backoff waits (retire), until that re-read installs the next.
	watcher    *subscription
	generation uint64
	stopped    bool
	err        error
	// completeChanged is closed, and replaced with an open channel, at every change that can end a
	// wait (waitFor: WaitComplete, WaitFollowing): a read that completed, a terminal error recorded,
	// and the stop. A change that leaves a blocked waiter's reading as it was - a replacement
	// watcher installed, whose copy is no more servable than before - wakes nobody, since such a
	// waiter has already read err == nil, not stopped and a copy it cannot serve. A waiter takes
	// the state and this channel together under mu, so a change made after that reading is already
	// a wake-up it will see, and reads the state again on every wake-up, since being servable is
	// not one-way. New makes it, and every replacement is made under mu, so it is never nil and no
	// waiter blocks on a nil channel.
	completeChanged chan struct{}
	// repairTimer is the armed wait left by a stop nobody asked for, and is the marker that such a
	// stop is outstanding and not yet reported: a repair that worked, and an ordered Stop, clear
	// it, and the one report clears it too, so exactly one ERROR follows one stop. It always
	// belongs to the current generation: a stop arms it only while its generation is current, and
	// the two places the generation moves (watch, Stop) clear it. Its callback carries the
	// generation it was armed for, so one still running after a repair cleared it reports nothing
	// (reportUnrepaired).
	repairTimer Timer
	// rereadTimer is the armed wait before the current generation's bucket is read again (reread):
	// after its scan timed out, after a read of its stream found the bucket recreated, or after a
	// re-read, a scheduled one included, failed to start. It is the marker that such a read is due,
	// so a probe that finds the same recreate again starts no second one. The two places the
	// generation moves (watch, Stop) clear it, and its callback carries the generation it was armed
	// for, so one still running after that reads nothing.
	rereadTimer Timer
	// scheduledTimer is the armed wait before the current generation's scheduled read
	// (WithScheduledRead), a re-read of its bucket (reread). The generation's read that completed
	// arms it, and every watch that installs, the current watcher's own end, a disconnect and Stop
	// clear it, so it is never armed while a read is under way. Its callback carries the generation
	// it was armed for, so one still running after a watch moved the generation reads nothing, and a
	// scheduled read whose watch a newer one overtook is discarded (watch). It is not rereadTimer,
	// which says a re-read is due now: NeedsRead reads that one, and a probe that finds the bucket
	// recreated starts its own re-read only while none is armed, so a scheduled read armed there
	// would hold a recreated bucket's read back until its interval passed.
	scheduledTimer Timer
	// probeTimer is the armed wait before the current generation's next stream probe (probe). Each
	// watch that installs arms it for its own generation and Stop clears it; its callback carries
	// that generation, so one still running after either reads nothing.
	probeTimer Timer
	// idleTimer is the armed wait of the current generation's scan, from its install until its
	// nil, its time out or its watcher's end, replaced by the next watch and cleared by Stop. Its
	// callback only signals that generation's consume, which reads the time since the scan's last
	// entry before it ends anything (idleExpired), so a callback that runs late, after a reset,
	// the scan's end or a newer generation, ends nothing.
	idleTimer Timer
	// stream is when the bucket's stream the current watcher reads was created. A different time
	// on a later read of the stream means the bucket was deleted and created again.
	stream time.Time
	// confirmedAt is when the latest read that found the bucket's stream to be stream was sent (the
	// installing watch's own, and confirmStream's), on now: the gate on records delivered while
	// following measures streamConfirmMaxAge from it (confirmation).
	confirmedAt time.Time
	// confirming counts the reads of the bucket's stream in flight (confirmStream), and confirmDone,
	// made when the count rises from 0, is closed when it falls back to 0: a record the gate holds,
	// and a probe that finds a read in flight, wait on it rather than send a read of their own
	// (confirmation, probe). attemptedAt is when the latest of those reads ended, whatever it found,
	// on now: the gate sends no read of its own within the probe interval after it. unreadSince is
	// when the first of an unbroken run of reads that got no answer was sent, zero once one answers
	// or a watch installs (unread).
	confirming  int
	confirmDone chan struct{}
	attemptedAt time.Time
	unreadSince time.Time
	// epoch is the current read's Read.Epoch, and bound its stale bound (boundFor).
	epoch uint64
	bound time.Duration
	// applied is the highest stream sequence the current read has applied since its watch
	// installed: the highest Entry.Revision the current watcher handed to Cache.Apply
	// (applyCurrent) or delivered as a read barrier (passBarrier), and the read's own LastSeq once
	// it completed (completeRead). Every install starts it again at 0, so only the current read's
	// own progress counts: a record the replaced watcher delivered past this read's stream read is
	// one this read has no evidence of until its own watcher delivers it or the stream's leader is
	// read for it (verifyUnmarked, verifyStored), and a recreated bucket's stream numbers from 1. A
	// replaced generation's deliveries and completion are dropped after the install (applyCurrent,
	// passBarrier, completes). appliedChanged is created when a WaitCaughtUp waiter blocks, and
	// closed and cleared whenever applied moves or a read installs, so steady-state Apply calls
	// allocate nothing.
	applied        uint64
	appliedChanged chan struct{}
	// streamReads counts the reads of the bucket's stream that this watcher's watches began, each
	// one the start of a read (Read.StreamRead), whether or not its watch then installed.
	streamReads uint64
	// unverifiedSince is when the first of an unbroken run of reads whose settlement past their
	// barrier failed (settleFailed: the barrier was not written, the consumer did not reach it in
	// time, or the key list or a leader read after it failed) began waiting past it (settle), on
	// now, zero once a read completes; unverifiedErr is the last of their errors and
	// unverifiedRuns how many there were. The run spaces its re-reads apart (readAgainUnverified),
	// and ReadErr reports it once it outlasts the stale bound. settleSince is when the current read
	// began waiting past its barrier, zero when none is waiting, so ReadErr reports a wait that
	// outlasts the bound before it has failed.
	unverifiedSince time.Time
	unverifiedErr   error
	unverifiedRuns  int
	settleSince     time.Time
	// settleDeadline is when the armed bound on the current read's wait past its barrier runs
	// out (armSettle, settleExpired).
	settleDeadline time.Time

	// completedOnce is set by the first read that completed, and following while the copy follows
	// the bucket: from a read's completion until the next stop (stopFollowing, watch). staleSince is
	// when the current stale episode began, zero while following and before any stop: an episode
	// lasts from the first stop until a read completes, across any number of failed reads.
	completedOnce bool
	following     bool
	staleSince    time.Time
	// reading is set while the current generation's read is under way: installed, its scan not yet
	// ended, and nothing has taken from it the right to complete (Check, Disconnected). Start sets
	// it before it arms the first watch, which is a read under way from the moment it is ordered:
	// until that watch installs its own read or fails, the copy is one a Rewatch would repair
	// nothing of, and NeedsRead must not report it.
	reading bool
	// disconnects counts the disconnects Disconnected has reported, and readDisconnects is the
	// count when the current generation's watch began. A read a disconnect overlapped completes
	// nothing (completes): what the watcher delivered across the outage is no proof it delivered
	// every record, and a copy whose connection is down does not follow its bucket.
	disconnects     uint64
	readDisconnects uint64

	// watching counts the watches in flight, so End can wait for one that may still arm a watcher.
	// A watch joins it under mu, and only while the watcher is not stopped, so once Stop has run it
	// only falls. idle, set by End while it waits, is closed when it falls to 0.
	watching int
	idle     chan struct{}
	// retired are the watchers Stop took out of service and those a watch armed after it, which
	// End ends. stopping are the watchers retire took out of service whose stop has not returned
	// yet, each with the channel that stop's error comes on, which End waits for. ended is set once
	// End has taken them, and endCause, with it, to why End stopped waiting for a watch still
	// starting, when it did.
	retired  []*subscription
	stopping map[*subscription]chan error
	ended    bool
	endCause error
	// endOnce runs End's work once: a later End waits for it to finish.
	endOnce sync.Once
}

// New returns the watcher that feeds cache from the bucket kv is a handle on. name labels its log
// lines and its terminal error ("<name> watcher stopped"). Every watcher it installs is a read of
// the whole bucket (Cache): the cache keeps its entries through the read and removes what the read
// did not find only once it completes. New watches nothing until Start. kv is a bus.KeyValue, the
// handle bus.EnsureKeyValue opens, and each Rewatch opens its replacement with bus.OpenKeyValue,
// so every handle the store reads and writes through checks its keys.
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

// logger is the logger WithLogger set, or the default one.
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
			// The read this ordered never began, and nothing but a Rewatch will start one: the
			// copy needs a read again (NeedsRead), which is how the listener's self-health
			// rebuild finds a watcher whose own watch left it with nothing feeding the cache.
			w.reading = false
			// Nothing will complete a scan for this watcher until a Rewatch, so a caller waiting
			// for a complete view reads this error rather than waiting its own ctx out.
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
// installs use the watcher's request wait as their JetStream MaxWait (WithRequestWait).
func (w *Watcher) Rewatch(ctx context.Context, conn *nats.Conn) error {
	js, err := conn.JetStream(nats.MaxWait(w.requestWait))
	if err != nil {
		return fmt.Errorf("open %s JetStream: %w", w.name, err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, w.bucket)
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

// Ready reports whether the cache is ready. Readiness is released when the current watcher's read
// ends one way or another: its scan timed out (endScan), or its scan completed and the wait past
// its barrier and the leader's reads of what it did not deliver then completed the read
// (finishSettle) or failed it (settleFailed), or the barrier found its bucket replaced
// (settleReplaced). It is released too when the watcher ended on its own (closed), or the first
// start failed with no watcher current. It is the one-shot release of a startup's warm-up, not
// whether the copy can be served (Servable).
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

// watch arms a watcher on kv and replaces the current one, moving the handle to kv; the new watcher
// is a new read of the whole bucket. The replaced watcher is stopped at once, whether or not its
// scan has ended, and its consume goes on reading it until it closes, dropping what it delivers.
// The switch to the new watcher and the read's BeginRead happen under applyMu, so no cache hook
// runs between them: an apply the replaced watcher already started finishes first, and a watch
// that switches after this one computes recreated against the new stream and applies only after
// this read began. Two Rewatches do overlap, the bus's reconnect hook and the listener's
// self-health rebuild. A watch reads its stream before it arms its watcher and takes the locks, so
// it can arrive after a newer watch has switched to a recreated bucket: a watch whose stream is
// older than a running, healthy watcher's is discarded, and that watcher stays. A watch with a
// nonzero expect, a re-read of generation expect (reread), installs only while that generation is
// still current, and is discarded the same way otherwise: whatever moved the generation began a
// read of its own. A discarded watcher is stopped at once and read until it closes. A watch that
// installs arms its generation's stream probe and its scan's idle wait, and counts the read of the
// stream it made as the latest confirmation of it (confirmedAt). After Stop it arms nothing and
// only moves the handle; a watcher it armed while Stop ran is kept for End.
//
// Each watcher lives in a context of its own (subscription): nats.go ends the subscription when
// that context ends and parks a goroutine on it until then (bus.KeyValue.WatchKeys), so it is
// cancelled once the watcher is stopped or has ended, never before. Its create request is bounded
// by nats.go itself, since the context carries no deadline (WatchKeys), and by run: the stream read
// is made under run, and a run that ends while the create is in flight cancels the watcher's
// context, which ends the create; a watcher the create still returned then is discarded as an
// overtaken one is. A create that fails is the watch's error, as a failed stream read is. A run that
// ends after the create returned leaves the watcher's context alone (context.AfterFunc's stop), so
// the watcher never ends with the hook run that installed it.
func (w *Watcher) watch(run context.Context, kv bus.KeyValue, expect uint64) error {
	w.mu.Lock()
	stopped := w.stopped
	if stopped {
		w.kv = kv
	} else {
		w.watching++
	}
	disconnects := w.disconnects
	// Counted before the stream read is sent, so a take stamped with this count or a later one
	// came after it.
	w.streamReads++
	streamRead := w.streamReads
	w.mu.Unlock()
	if stopped {
		return nil
	}
	defer w.watchDone()
	// The warm-up's cost as the caller waiting on readiness sees it: the stream read and the
	// watcher's create request are part of it, not just the entries that follow.
	started := time.Now()
	sent := w.now()
	state, err := kv.ReadStreamState(run)
	if err != nil {
		return err
	}
	stream := state.Created
	ctx, cancel := context.WithCancel(context.Background())
	abandon := context.AfterFunc(run, cancel)
	watcher, err := w.watchKeys(ctx, kv)
	if !abandon() {
		// run ended while the create was in flight, and cancelled the watcher's context.
		if err == nil {
			sub := &subscription{watcher: watcher, cancel: cancel}
			sub.retireWithin(run, abandonedDrain)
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
		// Stop ran while the watch was starting. Stopping this watcher here would be a server
		// request outside the drain's deadline, so it is kept for End, which runs within it; until
		// then it is read and dropped, since a drain waits for every pending message to be
		// delivered. Once End has taken the retired watchers, which it does only after this watch
		// returns or its deadline passes, nothing else would end this one, so the watch ends it.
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
	// A newer watch already switched to a recreated bucket and its watcher is running. This
	// watcher may be on the old stream, so installing it would begin a read of the old bucket over
	// the copy the current watcher reads. The rule holds only against a live, healthy watcher (an
	// installed watcher with no recorded error is running): creation times do not always grow
	// (a JetStream restore keeps the snapshot's, and a recreate can follow a clock step back), so
	// when the current watcher has ended, was retired while a re-read waits (retire), or
	// Check has flagged its bucket, the watch installs as usual, and if it did read the old stream
	// the next Check flags that too. A re-read needs no such rule: its generation is still current,
	// so no watch switched since, and the stream it read is the bucket's, however old its creation
	// time (a probe that found a restored bucket).
	older := expect == 0 && w.err == nil && w.watcher != nil && stream.Before(w.stream)
	if older || (expect != 0 && w.generation != expect) {
		w.mu.Unlock()
		w.applyMu.Unlock()
		sub.retireWithin(run, abandonedDrain)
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
	// A read the new generation replaces waits for nothing now, so its wait's start goes with it:
	// ReadErr would otherwise measure from a wait nobody is in.
	w.clearSettleLocked()
	generation := w.generation
	w.watcher = sub
	w.kv = kv
	w.stream = stream
	w.confirmedAt = sent
	w.unreadSince = time.Time{}
	w.err = nil
	w.bound = w.boundFor(state.MaxAge)
	// A new read begins: the copy stops following until it completes. No wake here (WaitComplete):
	// a waiter still blocked has read err == nil, not stopped and a copy it cannot serve, and this
	// switch leaves the copy no more servable than it found it, so there is nothing it would read
	// differently. The replacement's own read ends that wait, through completeRead's wake.
	w.stopFollowing()
	w.reading = true
	w.readDisconnects = disconnects
	// The replacement runs, so the stop it repaired needs no ERROR, and the read a timed-out scan
	// or a recreate was waiting to begin is this one. A scheduled read is armed again only once
	// this read completes (completeRead), so none is armed while it is under way. The stream probe
	// and the scan's idle wait follow the new generation.
	w.clearRepairArm()
	w.clearRereadArm()
	w.clearScheduledArm()
	w.armProbe(generation)
	idle := make(chan struct{}, 1)
	idleSince := w.now()
	w.armIdle(w.scanIdle, idle)
	read := Read{Epoch: w.epoch, Recreated: recreated, MaxAge: state.MaxAge, Stream: stream, LastSeq: state.LastSeq, StreamRead: streamRead}
	w.mu.Unlock()
	w.cache.BeginRead(read)
	w.applyMu.Unlock()
	if recreated {
		w.logger().Info(w.name+" bucket was recreated; its cache is re-read from the new bucket and kept until the read completes",
			slog.String("bucket", w.bucket))
	}
	if previous != nil {
		// Its consume goes on reading it until it closes. Stop reports a consumer the server has
		// lost to its caller, never at ERROR. Stop deletes the consumer nats.go created for the
		// previous watcher, a request that takes no context, so it is waited for only until run
		// ends: a reconnect hook's run whose connection drops while that delete is unanswered ends
		// at the drop rather than at the request's own bound, and the stop goes on by itself
		// (TestAWatchsRunDoesNotWaitOutThePreviousWatchersDelete). A run that does not end waits
		// for it, so a caller that returns from a live Rewatch has the previous watcher stopped.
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

// watchKeys creates, on kv, the watcher of a read of the keys the watcher watches (WithKeys), in
// ctx, the context its subscription lives in. A watcher whose reads write barriers watches the
// barrier's key too (bus.KeyValue.WatchKeysAndBarrier, which watches a pattern that already
// matches that key, every key among them, alone): its read waits until its own consumer delivers
// that barrier, which a consumer filtered to its keys alone never does, so every read would wait
// out its bound and fail. A watcher whose holder writes no key of the bucket (WithoutWrites)
// writes none, and watches its keys alone.
func (w *Watcher) watchKeys(ctx context.Context, kv bus.KeyValue) (jetstream.KeyWatcher, error) {
	if w.withoutWrites {
		return kv.WatchKeys(ctx, w.keys)
	}
	return kv.WatchKeysAndBarrier(ctx, w.keys)
}

// consume feeds the cache what the watcher of generation delivers, as the read read, and reads it
// until nats.go closes its updates, whether or not it is still current. The first nil ends the
// read's scan, and a complete scan does not complete the read on its own: the read then waits past
// a barrier (settle) until its own consumer has delivered a record at or past the barrier's
// sequence, and completes once the stream's leader was asked about every key it has no evidence
// of, whether the copy holds it or only the stream does (finishSettle, completeRead). A watcher
// whose holder writes no key of its bucket (WithoutWrites) writes no barrier: its read reads every
// key the stream lists from the leader once its scan has ended, and completes then
// (settleWithoutBarrier). Every record delivered until then is applied as the read's, and every
// barrier delivered moves the read's applied sequence (passBarrier). A scan that delivers nothing
// for the idle timeout, counted from since (when its idle wait was armed) and then from its last
// entry, ends as timed out instead (idleExpired, signalled on idle by the scan's idle wait): the
// read completes nothing and is read again (readAgainLater). Until the re-read replaces it, the
// watcher goes on applying what it delivers, its scan's nil included as nothing more than a late
// marker; a watcher with a re-read backoff retires it at once instead (retire). A watcher that
// ends before its read completes completes nothing either: the cache removes nothing for a read it
// cannot vouch for. A record delivered after the read completed waits for a read of the bucket's
// stream when the latest confirmation of it is too old to vouch for the record (applyCurrent).
// While the scan is under way, a watcher given a hook (WithBeforeApply) first hands it the read of
// each record it will apply, and the entry is the scan's last from the moment the hook returns; a
// barrier, which no cache sees, is handed to no hook.
func (w *Watcher) consume(sub *subscription, generation uint64, read Read, started time.Time, idle chan struct{}, since time.Time) {
	var scan KeyScan
	scanning := true
	last := since
	updates := sub.watcher.Updates()
	var settle *settling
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
				w.endScan(generation, scan, started, true)
			case settle != nil && settle.barrier != 0 && w.settleExpired(generation, idle):
				// A consumer left on a bucket deleted and created again never reaches a barrier
				// written to the new one: the stream check says so, and reads the new bucket.
				if w.confirmStream(generation) == streamReplaced {
					w.settleReplaced(generation)
				} else {
					w.settleFailed(generation, read, settle.since, fmt.Errorf("%w: no record at or past the read barrier at %d within %s",
						errSettleTimedOut, settle.barrier, w.scanIdle))
				}
				settle = nil
			}
			continue
		case ack := <-settleAcks(settle):
			switch {
			case ack.err != nil:
				w.settleFailed(generation, read, settle.since, fmt.Errorf("write the read barrier of KV bucket %s: %w", w.bucket, ack.err))
				settle = nil
			case settle.caughtUp(ack.sequence):
				since := settle.since
				settle = nil
				w.finishSettle(generation, read, since, w.verifyUnmarked(generation, read, ack.sequence))
			case w.confirmStream(generation) == streamReplaced:
				// The barrier went to a bucket other than the one the read was installed on, which
				// was deleted and created again during the scan: the check has stopped the copy
				// following and arms the read of the new bucket, so this read waits for nothing.
				settle = nil
				w.settleReplaced(generation)
			default:
				settle.barrier = ack.sequence
				w.armSettle(generation, idle)
			}
			continue
		}
		if delivered == nil {
			// The watcher sends a nil once it has delivered as many records as were pending when
			// its consumer was made (nats.go v1.53.1 jetstream/kv.go:1322-1328), which is no proof
			// it has delivered every key: a later record it counts can stand in for one the
			// bucket replaced before delivering it. So the nil ends the scan, and the read then
			// waits past a barrier (settle). Only the current watcher's scan does: a replaced
			// one's says nothing about what the current watcher has delivered. A nil past the
			// scan's end -- one that came after its idle wait ended it -- says nothing more.
			if scanning {
				scanning = false
				w.endScan(generation, scan, started, false)
				if w.withoutWrites {
					w.settleWithoutBarrier(generation, read)
				} else {
					settle = w.beginSettle(generation, read)
				}
			}
			continue
		}
		entry := JetStreamEntry(delivered)
		if scanning {
			if w.beforeApply != nil && entry.Key != bus.BarrierKey {
				w.beforeApply(read)
			}
			last = w.now()
		}
		// A read barrier (bus.BarrierKey) is no record of the bucket's: no cache sees it, and no
		// scan counts it. Its delivery moves the read's applied sequence all the same
		// (passBarrier), and counts toward the settle below, as every delivery does.
		if entry.Key != bus.BarrierKey {
			if scanning {
				scan.count(entry)
			}
			w.applyCurrent(entry, generation, read)
		} else {
			w.passBarrier(entry.Revision, generation, read)
		}
		if settle != nil && settle.delivered(delivered) {
			since, barrier := settle.since, settle.barrier
			settle = nil
			w.finishSettle(generation, read, since, w.verifyUnmarked(generation, read, barrier))
		}
	}
}

// endScan ends generation's scan, which delivered scan, at its nil or, when timedOut, at its idle
// wait. The current generation's scan disarms that wait and logs its warm-up line. A complete scan
// leaves its read to consume, which waits past a barrier before the read completes (beginSettle).
// A timed-out one is logged and never recorded as the watcher's error: the watcher has not ended --
// its subscription runs on, or, with a re-read backoff, is retired until the re-read (retire) -- so
// Err(), Ping(), /healthz and the self-health rebuild must not read it as dead, and the watcher
// reads the bucket again itself (readAgainLater) and releases readiness.
func (w *Watcher) endScan(generation uint64, scan KeyScan, started time.Time, timedOut bool) {
	w.mu.Lock()
	current := generation == w.generation
	if current {
		w.clearIdleArm()
	}
	w.mu.Unlock()
	if current {
		w.logWarmUp(scan, time.Since(started), timedOut)
	}
	if !timedOut {
		return
	}
	w.readAgainLater(generation, timedOutCause)
	if w.current(generation) {
		w.signalReady()
	}
}

// closed handles the end of sub, generation's watcher, whose updates nats.go has closed: it cancels
// sub's context, which releases the goroutine nats.go parks on it, and, when sub is still the
// current watcher, records the end as the watcher's terminal error and reports it (recordEnd,
// reportEnd). The current watcher is always the current generation's: a watch sets it only as it
// moves the generation.
func (w *Watcher) closed(sub *subscription, generation uint64) {
	sub.cancel()
	w.mu.Lock()
	if w.watcher != sub {
		// Replaced, stopped, or retired while a re-read waits (retire): the end belongs to no
		// live watcher.
		w.mu.Unlock()
		return
	}
	err := errors.New(w.name + " watcher stopped")
	w.recordEnd(generation, err)
	w.mu.Unlock()
	w.reportEnd(err)
}

// reportEnd logs the watcher's own end, which recordEnd recorded, at WARN, and releases readiness,
// once the caller has let mu go. The refill rig matches the line's text
// (internal/testnats/cmd/refillrig, judge_interrupt.go and judge_recreate_live.go).
func (w *Watcher) reportEnd(err error) {
	w.logger().Warn(w.name+" watcher stopped", slog.String("error", err.Error()))
	w.signalReady()
}

// recordEnd records err, under mu, as the terminal error of generation, the current one: the
// watcher ended on its own, its subscription closed (closed) or a re-read met its connection closed
// for good (reread). The caller reports it (reportEnd) once it has let mu go.
func (w *Watcher) recordEnd(generation uint64, err error) {
	w.watcher = nil
	w.clearIdleArm()
	w.clearSettleLocked()
	// Only a Rewatch repairs a watcher that ended on its own, and a scheduled read would install
	// over the terminal error recorded here, on the handle whose connection may be the one that
	// closed.
	w.clearScheduledArm()
	w.err = err
	w.stopFollowing()
	// Nothing this watcher does will complete a read now, so a caller waiting for a copy it can
	// serve reads this error rather than waiting its own ctx out.
	w.wakeComplete()
	// The watcher ended on its own: the connection it was on closed, or the bucket went away. The
	// cache is frozen until a Rewatch replaces it, and Err says so. The stop is logged at WARN and
	// not at ERROR, because nothing repairs a watcher while the listener's connection to NATS is
	// down: a line held back until a repair result is known would leave such an outage ending in a
	// restart with no line at all, while an ERROR at the stop itself is noise whenever the rebuild
	// a moment later repairs it. This wait is the stop's one report. A Rewatch that failed makes
	// none of its own, because it is not the end of the attempt: the bus arms another repair
	// within seconds while its hooks are due after a connection event (internal/bus/recovery.go,
	// recoverUntilHealthy), and a watcher that stopped while they are current is rewatched by the
	// listener's self-health rebuild on the monitor's tick (cmd/listener/main.go,
	// rewatchListenerKVWatchers, called from rebuildListenerDependencies), so one attempt that
	// failed says only that the outage is still running. That refines, and does not drop, what
	// INFRA-182 settled - an ERROR when nothing has repaired the watcher within a minute - by
	// making unrepairedDelay the single point it is reported at.
	w.repairTimer = w.after(unrepairedDelay, func() { w.reportUnrepaired(generation) })
}

// armIdle arms the current generation's scan idle wait after d, under mu, in place of any armed
// before. Its callback signals idle, the channel that generation's consume reads, and does nothing
// else; a signal already pending is enough.
func (w *Watcher) armIdle(d time.Duration, idle chan<- struct{}) {
	w.clearIdleArm()
	w.idleTimer = w.idleAfter(d, func() {
		select {
		case idle <- struct{}{}:
		default:
		}
	})
}

// idleExpired reports whether generation's scan, whose last entry consume took at last, has gone
// the idle timeout without one, when its idle wait signalled. A signal for a generation no longer
// current, after Stop, or once the wait was disarmed (the scan's nil, or the watcher's end) ends
// nothing. Within the timeout -- an entry came since the wait was armed -- it arms the wait again
// for what remains, so a scan times out the idle timeout after its last entry, with one wait armed
// per timeout rather than one per entry.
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

// clearIdleArm drops the armed scan idle wait, under mu.
func (w *Watcher) clearIdleArm() {
	if w.idleTimer == nil {
		return
	}
	w.idleTimer.Stop()
	w.idleTimer = nil
}

// completeRead completes generation's read, whose consumer has delivered a record at or past the
// read's barrier, and whose every row without evidence the stream's leader was asked about
// (finishSettle, verifyUnmarked). While the read may complete, it first reads the bucket's stream,
// outside the locks (confirmStream): nats.go's ordered consumer can move onto a bucket recreated
// during the scan and end the scan with records of two streams, so a read is complete only of the
// stream it was installed on, and that read comes after the barrier's and the leader's reads, so it
// vouches for both. Another stream, or none, stops the copy
// following and completes nothing, and the new bucket is read again; a stream read that fails
// completes nothing and is read again (readAgainLater), as a timed-out scan is. Then, under
// applyMu, so no other hook runs between the check and the state write, it checks the read may
// still complete (completes), has the cache sweep what the read did not find (CompleteRead), and
// only then records that the copy follows its bucket, so expiry that waits on following resumes
// only after the sweep. A recreate found, or a disconnect, between the sweep and the state write
// skips the write: the read did deliver every record of the stream it read, so its sweep stands,
// and the copy stays not following until the next read. A read that completes arms the
// generation's scheduled read (WithScheduledRead), so its wait counts from this completion, and
// starts the re-read backoff again (WithRereadBackoff).
func (w *Watcher) completeRead(generation uint64, read Read) {
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if completes {
		switch w.confirmStream(generation) {
		case streamReplaced:
			return
		case streamUnread:
			w.readAgainLater(generation, unconfirmedCause)
			return
		}
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	w.mu.Lock()
	completes = w.completes(generation)
	// The read stays under way across CompleteRead: that call is the cache's own work, it is made
	// with mu released, and a reader asking in between would otherwise find a copy that neither
	// follows its bucket nor is being read - a copy NeedsRead reports, and the listener's
	// self-health check rebuilds (cmd/listener/main.go, errCacheNeedsRead), while nothing at all
	// is wrong with it. A read that cannot complete ends here instead, and clears it now.
	if !completes && generation == w.generation {
		w.reading = false
	}
	w.mu.Unlock()
	if !completes {
		return
	}
	w.cache.CompleteRead(read)
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation {
		w.reading = false
	}
	if w.completes(generation) {
		w.following = true
		w.completedOnce = true
		w.staleSince = time.Time{}
		w.advanceApplied(read.Epoch, read.LastSeq)
		w.rereads = 0
		w.unverifiedSince, w.unverifiedErr, w.unverifiedRuns = time.Time{}, nil, 0
		w.armScheduledRead(generation)
		// The copy can be served now, so a caller waiting for one (WaitComplete) is released.
		w.wakeComplete()
	}
}

// completes reports, under mu, whether generation's read may complete: it is still the current
// one, the watcher is not stopped, no terminal error is recorded (its own end, or a recreate Check
// found), and no disconnect came since its watch began.
func (w *Watcher) completes(generation uint64) bool {
	return generation == w.generation && !w.stopped && w.err == nil && w.disconnects == w.readDisconnects
}

// logWarmUp logs the line that says what one read's scan cost: the cache, the bucket, how long it
// took, the live keys the scan delivered, the delete markers it streamed past to find them, and how
// it ended, so a restart's own log names what a slow readiness spent (LEGION-374). Every read logs
// one, so a re-read after a timed-out scan or a recreate is in the log too. The two counts are
// disjoint, as the role restore line's are: a marker is not a key the cache keeps, and one total of
// both reads as keys the warm-up failed to apply.
// entries counts what the scan delivered, which is what sizes the replay; a cache can hold fewer,
// since each one evicts a value it cannot decode. A scan the idle wait ended logs the same line at
// WARN, since the read behind it is incomplete and is read again.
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

// applyCurrent applies entry, a record of read, only while generation is still the current
// watcher's. A record delivered while the copy follows its bucket on a stream confirmation older
// than streamConfirmMaxAge first waits for the read of the stream in flight, or one it sends itself
// when none is and none ended within the probe interval (confirmation), so a record from a consumer
// nats.go moved onto a recreated bucket is applied only once the copy has stopped following
// whenever such a read can tell. The probe keeps the confirmation of a healthy bucket fresh, so the
// wait is rare; a read that fails changes nothing, and the record is applied.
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

// passBarrier records that the watcher of generation delivered a read barrier (bus.BarrierKey) at
// stream sequence seq: no record reaches the cache, and, while generation is still the current
// one, the read's applied sequence moves to seq (advanceApplied), as a record's delivery moves it.
// A watcher delivers in stream order, and consume applies each record before it takes the next
// delivery, so by then the read has applied every record its watcher delivered before seq, which
// is what applied stands for (WaitCaughtUp). On a bucket that takes no write after a read, the
// read's barrier is the stream's last message, so without this the copy would read one message
// behind its bucket until the next write, and the chunk collection that asks first
// (kvchunk.CollectionReady) would skip every pass meanwhile.
//
// Every barrier the current watcher delivers counts, whichever read wrote it: the current read's
// own, an earlier read's marker its scan delivered, or a read of another listener's copy of the
// same bucket, since what a delivery proves is the watcher's place in the stream, not whose read
// wrote it. Counting the current read's alone would leave every listener but the last to read a
// shared bucket behind it until the bucket's next write. A barrier holds no row either way. A
// replaced watcher's delivery moves nothing, as applyCurrent drops its records; a barrier of a
// bucket recreated under the watcher moves applied in an epoch whose stream WaitCaughtUp finds
// replaced, and it answers behind.
func (w *Watcher) passBarrier(seq uint64, generation uint64, read Read) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation {
		w.advanceApplied(read.Epoch, seq)
	}
}

// current reports whether generation is still the current watcher's.
func (w *Watcher) current(generation uint64) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return generation == w.generation
}

func (w *Watcher) signalReady() {
	w.readyOnce.Do(func() { close(w.ready) })
}
