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
// alone (WithKeys), unless it resumes. The cache keeps every entry through the read, takes each
// delivered record as an update, and only once the read has delivered every record removes the
// entries it never touched: a read is never preceded by emptying the cache, so a list served from
// it during the read is the copy it had, not a part of the bucket. A read that times out or ends
// early removes nothing, and a timed-out one is read again by the watcher itself. A Rewatch of a
// watcher given a resume age (WithResumeAge) resumes instead after the revision its copy is
// complete through, when the stream shows that nothing the copy needs is gone (resume.go): its
// watcher delivers every record since, deletes included, and its completion removes nothing. A
// cache that asks for it (WithScheduledRead) is also read whole again on a schedule, a set time
// after each read that completed, beside the reads a watch, a timed-out scan, a recreated bucket,
// a stream that went back and a stream that could not be confirmed cause: that read repairs a copy
// that drifted from its bucket in either direction while it followed it. A cache that asks for it
// (WithMissedChangeRead) is read whole instead once its copy has stayed behind the stream's last
// sequence, as a probe found it, for a bound: records it was to be delivered went missing. The
// watcher records whether its copy can be served (Servable): never before its first complete read,
// and not once the copy has stopped following the bucket for longer than a bound (the stale
// episode).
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

// Cache is what a watcher feeds: one in-memory copy of a bucket, read again by every watcher a
// watch installs, whole or from the revision the copy is complete through (Read.Resumed). Each hook
// is called with the watcher's own locks taken as its ordering needs and its state lock released,
// so a hook may take the cache's own mutex and, under it, call the watcher's read accessors
// (Handle, Epoch, Following): the order is the cache's mutex, then the watcher's, never the
// reverse. No two hooks of one watcher run at once.
type Cache interface {
	// Apply takes one record the current read delivered. A record from a watcher already replaced
	// is dropped before it reaches the cache.
	Apply(entry Entry, read Read)
	// BeginRead says a new read of the bucket starts. The cache keeps every entry through it. A
	// read whose Recreated is set is the first of a new revision space -- a bucket deleted and
	// created again, or a stream found back at a lower sequence -- whose revisions say nothing of
	// the old one's, so the cache drops the old space's revision fence (and keeps its entries),
	// unless a result through the new epoch's handle already took the copy into the new space
	// (Copy.BeginRead).
	BeginRead(read Read)
	// CompleteRead says the read delivered every record it was to deliver. After a whole read the
	// cache removes the entries the read found no evidence of (Copy.CompleteRead); a resumed read
	// (Read.Resumed) delivered only what changed after its resume point, and removes nothing. A
	// read that times out or ends before its end marker never completes, and removes nothing.
	CompleteRead(read Read)
	// CleanupFences has each copy the cache owns forget the fence of every key the bucket deleted
	// that the copy is now complete through (Copy.CleanupFences). The watcher calls it once no
	// watch setup is left, after a read completes, and after a record moves the revision the copy
	// is complete through, under the same ordering as the other hooks.
	CleanupFences(w *Watcher)
}

// Read names one read of the bucket: the watcher generation that reads it, as the cache sees it.
type Read struct {
	// Epoch counts the revision-number spaces the watcher has read the bucket in: it moves only
	// when a watch installs onto a stream other than the one the watcher read before (the bucket
	// was recreated, or restored as another Raft group), or onto the stream it found back at a
	// lower sequence under the same identity (a rollback), and a Rewatch onto the same space keeps
	// it. It is not a role holder's epoch, nor the task protocol's creation-time epoch. A write a
	// store made through a handle of an earlier epoch (Handle) is not applied to the cache.
	Epoch uint64
	// Recreated says this read is the first of a new epoch. It can be set while Stream and
	// RaftGroup equal the earlier read's: a stream that went back keeps its identity.
	Recreated bool
	// Resumed says this read resumes after the revision the copy is complete through
	// (Watcher.Rewatch's continuity check passed): its watcher delivers every record from
	// FromRevision on, in stream order, deletes included, and its completion removes nothing.
	Resumed bool
	// FromRevision is a resumed read's first revision, one past the revision the copy was
	// complete through when the read began; 0 for a whole read.
	FromRevision uint64
	// MaxAge is the stream's MaxAge, the bucket's TTL, as the watch read it before it installed
	// this read: a bucket recreated with another TTL moves it. 0 keeps records for good.
	MaxAge time.Duration
	// Stream is when the bucket's stream was created, as the same read of it found it, and
	// RaftGroup the Raft group that read named (bus.StreamState.RaftGroup): together the identity
	// of the stream this read reads, which a bucket deleted and created again does not keep.
	Stream    time.Time
	RaftGroup string
	// LastSeq is the stream's last sequence as the same read of it found it, before the watch
	// created this read's watcher: a record at a later revision was stored after the read's first
	// request. 0 is a stream that had stored nothing. Only a certified read leaves the copy
	// complete through it once the read completes (Read.Certified).
	LastSeq uint64
	// FirstSeq is the stream's first sequence as the same read of it found it: past LastSeq for a
	// stream that held no message.
	FirstSeq uint64
	// Sent is when that read of the stream was sent, on the watcher's clock (WithNow): a certified
	// read that completes shows the copy complete as of this moment (proveLocked).
	Sent time.Time
	// StreamRead numbers that read of the stream among every one this watcher's watches began
	// (Watcher.StreamReads), counting from 1: a key a write site applied once that read had begun,
	// at a revision past LastSeq, is the read's evidence of it (Copy.BeginRead); a take the fence
	// dropped is no evidence.
	StreamRead uint64
	// ProofGeneration is the watcher's proof generation the read began in (ReadPoint): a read
	// whose proof generation an invalidation has since moved past completes nothing.
	ProofGeneration uint64
	// Certified is set on the read a cache's CompleteRead is handed when that completion proves the
	// copy complete through LastSeq as of Sent (certify.go): the read's own create was certified,
	// no create overlapped it before its first delivery ended, and, for a resumed read, the current
	// view's lineage it resumed under still holds. A read completes whether or not it is set, and
	// BeginRead's read never has it: a cache counts and sweeps what a completed read found either
	// way, and publishes a freshness only for a certified one.
	Certified bool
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
	// requestWait is the JetStream MaxWait of Rewatch's legacy lookup and of the legacy handle it
	// installs (WithRequestWait).
	requestWait time.Duration
	// now is the clock the stale episode, the age of a stream confirmation, the time since a
	// scan's last entry (idleExpired) and the wall-clock half of an outage (instant) are measured
	// on, time.Now unless WithNow replaced it. monotonic is the other half of an outage: how long
	// the process has run on Go's monotonic clock, which does not count a suspend, unless
	// WithMonotonic replaced it.
	now       func() time.Time
	monotonic func() time.Duration
	// resumeAge is the youngest age at which a program purges the bucket's markers (WithResumeAge):
	// a Rewatch resumes only after an outage shorter than it, and a resumed read must end before
	// it. 0, the default, never resumes; NoMarkerPurge resumes after any outage.
	resumeAge time.Duration
	// staleBound is the longest stale episode served (defaultStaleBound unless WithStaleBound
	// replaced it); a stream's MaxAge can shorten it (boundFor).
	staleBound time.Duration
	// probeInterval is how often the watcher reads its bucket's stream (probe): StreamProbeInterval
	// unless WithStreamProbeInterval replaced it, 0 for no periodic probe.
	probeInterval time.Duration
	// scheduledInterval is how long after a read that completed the watcher reads its bucket whole
	// again (scheduledTimer): 0, for no scheduled read, unless WithScheduledRead set it.
	scheduledInterval time.Duration
	// missedChange is how long the copy may stay behind the last sequence a probe found before the
	// watcher reads its bucket whole (WithMissedChangeRead, missedChangePassed): 0, for no such
	// read, unless that option set it.
	missedChange time.Duration
	// completed is called with each read that completed, once the copy follows its bucket again
	// (WithCompleted): nil, for no call, unless that option set it.
	completed func(Read)
	// wrapHandle decorates each handle the watcher reads through (WithHandleWrapper): nil, for
	// none, unless that test seam set it.
	wrapHandle func(bus.KeyValue) bus.KeyValue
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
	// the wait before a read is read again, the wait before a scheduled read, the wait before the
	// next stream probe, the bound on draining a discarded watcher and the bound of a WaitCaughtUp
	// barrier: time.AfterFunc unless WithAfterFunc replaced it, so a test fires those waits itself.
	// idleAfter arms the scan's idle wait: after, unless WithScanIdleAfterFunc replaced it.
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
	// deadlineTimer is the armed wait of the current generation's resumed read: it passes at
	// resumeFrom plus the resume age, the end of the window in which no collector can have purged
	// a marker the replay still needs (deadlinePassed). The install of a resumed read arms it, and
	// the read's completion, the next install, the watcher's own end and Stop clear it.
	// resumeFrom is the proof time the resumed read began with, fixed for its attempt: no record
	// or probe the read applies moves its deadline.
	deadlineTimer Timer
	resumeFrom    instant
	// missedTimer is the armed wait of the current generation's missed change, at the oldest kept
	// probe's send plus the missed-change bound (armMissedLocked, missedChangePassed). The answer
	// that becomes the oldest kept probe arms it, a record that applies the oldest moves it to the
	// next, and whatever clears the kept probes clears it (clearCandidatesLocked).
	missedTimer Timer
	// stream is when the bucket's stream the current watcher reads was created, and raftGroup the
	// Raft group it was read in (bus.StreamState.RaftGroup): the stream's identity. A different
	// pair on a later read of the stream means the bucket was deleted and created again, or
	// restored as another stream.
	stream    time.Time
	raftGroup string
	// confirmedAt is when the latest read that found the bucket's stream to be stream was sent (the
	// installing watch's own, and confirmStream's), on now: the gate on records delivered while
	// following measures streamConfirmMaxAge from it (confirmation).
	confirmedAt time.Time
	// confirming counts the reads of the bucket's stream in flight (confirmStream), and confirmDone,
	// made when the count rises from 0, is closed when it falls back to 0: a record the gate holds,
	// and a probe that finds a read in flight, wait on it rather than send a read of their own
	// (confirmation, probe). End waits on it too, within its context after it waits for its stops.
	// attemptedAt is when the latest of those reads ended, whatever it found, on now: the gate sends
	// no read of its own within the probe interval after it. unreadSince is when the first of an
	// unbroken run of reads that got no answer was sent, zero once one answers or a watch installs
	// (unread).
	confirming  int
	confirmDone chan struct{}
	attemptedAt time.Time
	unreadSince time.Time
	// epoch is the current read's Read.Epoch, the revision-number space it reads, and bound its
	// stale bound (boundFor).
	epoch uint64
	bound time.Duration
	// applied is the highest stream sequence the current read has applied since its watch
	// installed: the highest Entry.Revision the current watcher handed to Cache.Apply
	// (applyCurrent), and once the read completed, at least the revision its completion left the
	// copy complete through (completeRead). Every whole read's install starts it again at 0, so
	// only the current read's own progress counts: a record the replaced watcher delivered past
	// this read's stream read is one the read can sweep until the current watcher delivers it
	// again, and a recreated bucket's stream numbers from 1. A resumed read's install starts it at
	// the revision the read resumes after, which the copy it keeps has applied. A replaced
	// generation's deliveries and completion are dropped after the install (applyCurrent,
	// completes). appliedChanged is created when a WaitCaughtUp waiter blocks, and closed and
	// cleared whenever applied moves or a read installs, so steady-state Apply calls allocate
	// nothing.
	applied        uint64
	appliedChanged chan struct{}
	// streamReads counts the reads of the bucket's stream that this watcher's watches began, each
	// one the start of a read (Read.StreamRead), whether or not its watch then installed.
	streamReads uint64

	// The resume point, kept across generations (resume.go). through is the revision the copy is
	// complete through in the revision space throughEpoch: a completed whole read's prefix, the
	// highest revision its own consumer delivered, or its LastSeq once it is certified
	// (certify.go), raised by each record applied in stream order while the copy follows or a
	// resumed read runs, as long as no disconnect or reconnect broke that order since the read's
	// watch began (advanceThroughLocked), and by a resumed read's completion. A resumed read's
	// install takes it back to the revision the read resumes after, past which the read delivers
	// every record again. shownAt is when the copy was last shown complete through it: the send of
	// the stream read of a certified read, or of a later probe whose LastSeq the copy had applied
	// under the lineage that read established (showLocked). resumable is the resume proof, set only
	// by a certified whole read that completed in the proof generation it began in, and
	// proofGeneration counts its invalidations: a read, probe or check that began in an earlier one
	// proves nothing. Once a whole read installs, resumable and shownAt are history: they bound the
	// continuity check alone until a certified whole read completes again (certify.go).
	// candidates are the answered stream reads whose LastSeq the copy had not applied yet, a
	// probe's or an uncertified read's own, in send order on the monotonic clock (keepLocked): once
	// it has, each probe's send moves shownAt, while the lineage it was kept in holds. Their backing
	// is candidate, inline, for a watcher that keeps one, and otherwise one array of the bound's
	// capacity (candidateCap), made at the first answer kept, so keeping answers never allocates
	// again. resetPending records a stream found back at a lower sequence under the same identity:
	// the next install begins a new revision space (Read.Recreated), and until then no record of the
	// current generation reaches the cache.
	through, throughEpoch uint64
	shownAt               instant
	resumable             bool
	proofGeneration       uint64
	candidates            []proofCandidate
	candidate             [1]proofCandidate
	resetPending          bool
	// The current view's lineage (certify.go): lineage names it and moves at each change, valid
	// while a certified whole read established it and no whole read has installed since, and
	// certifiedThrough the revision it certifies the copy complete through, meaningful only while
	// valid. readLineage is the lineage the current read installed under. snapshot is the trace of
	// the current read's create (bus.SnapshotTrace) and snapshotEligible whether its bracket
	// certified it (certify); the read's completion takes the trace's claim.
	lineage             uint64
	lineageValid        bool
	certifiedThrough    uint64
	readLineage         uint64
	snapshot            *bus.SnapshotTrace
	snapshotEligible    bool
	snapshotCertificate bus.Certificate
	// read is the current generation's read, as its install handed it to the cache, and readSent
	// its stream read's send on both clocks; readOpen is set from that install until the read
	// completes. While no reset of the revision space is pending, the LastSeq of a read of the
	// current revision space is part of the reference a stream read is compared with
	// (pointLocked), whether the read is whole or resumed, open or completed, and whatever proof
	// generation it began in.
	read     Read
	readSent instant
	readOpen bool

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
	// disconnects counts the disconnects Disconnected has reported, and each reconnect the current
	// read's consume found before any was reported for it (lifeEnded); readDisconnects is the count
	// when the current generation's watch began. A read a disconnect overlapped completes nothing
	// (completes), and no record it applies after the disconnect moves the revision the copy is
	// complete through (advanceThroughLocked): what the watcher delivered across the outage is no
	// proof it delivered every record, and a copy whose connection is down does not follow its
	// bucket.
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
// lines and its terminal error ("<name> watcher stopped"). Its first watch, and every re-read it
// makes itself, is a read of the whole bucket (Cache): the cache keeps its entries through the read
// and removes what the read did not find only once it completes. A Rewatch resumes instead when the
// bucket's purges allow it (WithResumeAge). New watches nothing until Start. kv is a bus.KeyValue,
// the handle bus.EnsureKeyValue opens, and each Rewatch opens its replacement with
// bus.OpenKeyValue, so every handle the store reads and writes through checks its keys.
func New(name string, kv bus.KeyValue, cache Cache, options ...Option) *Watcher {
	w := &Watcher{
		name:            name,
		bucket:          kv.Bucket(),
		cache:           cache,
		keys:            jetstream.AllKeys,
		requestWait:     defaultRequestWait,
		now:             time.Now,
		monotonic:       sinceProcessStart,
		staleBound:      defaultStaleBound,
		probeInterval:   StreamProbeInterval,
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
	if w.wrapHandle != nil {
		w.first = w.wrapHandle(kv)
		w.kv = w.first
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
		err := w.watch(context.Background(), w.first, 0, false)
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
// recorded terminal error once the replacement has started. The replacement resumes after the
// revision the copy is complete through when the stream's continuity check passes (resume.go,
// continuityLocked), and reads the whole bucket again otherwise (Cache). The handle (KV) moves with
// it, so the store writes through the connection its cache reads. After a server restart conn is
// the connection the store opened on, reconnected in place; when the bus replaces a closed
// connection, conn is the new one and the cache moves to it.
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
	if w.wrapHandle != nil {
		kv = w.wrapHandle(kv)
	}
	if err := w.watch(ctx, kv, 0, true); err != nil {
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

// Handle is the bucket handle the store reads and writes through and the revision space it is a
// handle in (Epoch), read together: a store captures both before a KV call and applies the call's
// result to its cache only while Epoch is still that epoch, so a result from a bucket since
// recreated, or from before its stream went back, never fences out the new space's revisions.
func (w *Watcher) Handle() (bus.KeyValue, uint64) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.kv, w.epoch
}

// Epoch is the current read's Read.Epoch, the revision-number space the copy is in: it moves only
// when a watch installs onto a recreated bucket, or onto a stream found back at a lower sequence.
func (w *Watcher) Epoch() uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.epoch
}

// StreamReads is how many reads of the bucket's stream this watcher's watches have begun, each the
// start of a read: a copy stamps with it a key a write site applied in a read's gap, after that
// read's stream read and before its BeginRead, while a watch setup is under way (Copy.stamp).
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

// Ready reports whether the cache is ready: the current watcher's scan ended (complete or timed
// out) or the watcher ended on its own, or the first start failed with no watcher current. It is
// the one-shot release of a startup's warm-up, not whether the copy can be served (Servable).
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
// is a new read of the bucket: a resumed read when move is set (a Rewatch) and the stream's
// continuity check passes (decideSetup), and a read of the whole bucket otherwise. The replaced watcher
// is stopped at once, whether or not its scan has ended, and its consume goes on reading it until
// it closes, dropping what it delivers. The switch to the new watcher and the read's BeginRead
// happen under applyMu, so no cache hook runs between them: an apply the replaced watcher already
// started finishes first, and a watch that switches after this one computes recreated against the
// new stream and applies only after this read began. Two Rewatches do overlap, the bus's
// reconnect hook and the listener's self-health rebuild. A watch reads its stream before it arms
// its watcher and takes the locks, so it can arrive after a newer watch has switched to a
// recreated bucket: a watch whose stream is older than a running, healthy watcher's is discarded,
// and that watcher stays. A watch with a nonzero expect, a re-read of generation expect (reread),
// installs only while that generation is still current, and is discarded the same way otherwise:
// whatever moved the generation began a read of its own. A resumed watch is discarded as well once
// the proof it resumed on no longer holds: whatever invalidated it starts the whole read that
// replaces it. A watch that began before a disconnect is discarded and not tried again through its
// connection: the reconnect that follows owns the replacement. A whole read whose setup began before
// a rollback that is still pending is discarded and set up again with a fresh read of the stream on
// the same connection, since its stream read would become the new revision space's reference. A
// discarded watcher is stopped at once and read until it closes. A watch that
// installs arms its generation's stream probe and its scan's idle wait, a resumed one its resume
// deadline too, and counts the read of the stream it made as the latest confirmation of it
// (confirmedAt). The install of the first read of a new revision space -- another stream, or a
// stream found back at a lower sequence (resetPending) -- moves the epoch and clears the resume
// point, so no result of the old space reaches the copy. After Stop it arms nothing and only moves
// the handle; a watcher it armed while Stop ran is kept for End.
//
// Each watcher lives in a context of its own (subscription): nats.go ends the subscription when
// that context ends and parks a goroutine on it until then (bus.KeyValue.WatchKeys), so it is
// cancelled once the watcher is stopped or has ended, never before. Its create request is bounded
// by the request wait of the bus client that owns kv's connection where that client set one, on
// its clock, and otherwise by nats.go itself, since the context carries no deadline (WatchKeys);
// that wait ends the create alone, never the watcher it built. The create is bounded by run too:
// the stream read is made under run, and a run that ends while the create is in flight cancels
// the watcher's context, which ends the create; a watcher the create still returned then is
// discarded as an overtaken one is. A resumed watch's create is bounded by its fixed resume
// deadline too, and a resumed watch whose create fails, or does not return before that deadline,
// falls back, once, to the create of a whole read in the same watch (createWatch). A create that
// fails is the watch's error, as a failed stream read is. A run that ends after the create
// returned leaves the watcher's context alone (context.AfterFunc's stop), so the watcher never
// ends with the hook run that installed it.
func (w *Watcher) watch(run context.Context, kv bus.KeyValue, expect uint64, move bool) error {
	w.mu.Lock()
	stopped := w.stopped
	if stopped {
		w.kv = kv
	} else {
		w.watching++
	}
	disconnects := w.disconnects
	// The retention boundary belongs to the attempt, not to a later probe or setup answer.
	proofFrom, attemptPoint := w.shownAt, w.pointLocked()
	// Only a resume-eligible move has a retention deadline to bound its setup; every move of a
	// watcher with a resume age still runs the continuity check, which names why a move without a
	// proof reads in full.
	mayResume, decideMove := move && w.resumable, move
	w.mu.Unlock()
	if stopped {
		return nil
	}
	defer w.watchDone()
	// The life of the connection the read is created on, read after the disconnect count and before
	// the stream read and the create, outside the locks, since it waits for nats.go's connection
	// lock: what the read hands on once that connection has reconnected proves nothing (readLife).
	life := lifeOf(kv)
	// The warm-up's cost as the caller waiting on readiness sees it: the stream read and the
	// watcher's create request are part of it, not just the entries that follow.
	started := time.Now()
	metadataCtx := run
	var metadataBound *setupBound
	if mayResume && w.resumeAge > 0 && w.resumeAge != NoMarkerPurge {
		var cancelMetadata context.CancelFunc
		metadataCtx, cancelMetadata = context.WithCancel(run)
		defer cancelMetadata()
		metadataBound = w.boundSetup(proofFrom, cancelMetadata)
		defer metadataBound.end(w, proofFrom)
	}
	var s setup
	for attempt := 1; ; attempt++ {
		s = w.beginSetupRead()
		s.shownAt = proofFrom
		state, err := kv.ReadStreamState(metadataCtx)
		if err != nil {
			if metadataBound == nil || !metadataBound.end(w, proofFrom) || run.Err() != nil {
				return err
			}
			// The resumed attempt exhausted its fixed window before metadata answered. Its
			// replacement starts with fresh metadata and no retention deadline. Only the first read
			// gets here: a later one runs with no deadline (below).
			w.mu.Lock()
			if !w.pointHoldsLocked(attemptPoint) {
				w.mu.Unlock()
				return nil
			}
			w.invalidateLocked()
			w.stopFollowing()
			w.mu.Unlock()
			w.logSetupLate()
			decideMove, metadataCtx, metadataBound = false, run, nil
			continue
		}
		s.state = state
		if !w.decideSetup(&s, attempt, decideMove) {
			break
		}
		// decideSetup took the rollback transition, or found the proof this watch began on
		// invalidated elsewhere: the resume its deadline was armed for cannot happen, so the reads
		// left keep no deadline, and one that fails ends the watch with its error, never as a
		// missed deadline judged against the point the watch began at, which the invalidation
		// overtook. A resume they still decide on is held to its window by the check at its
		// decision and by its create's own bound (createWatch).
		if metadataBound != nil {
			metadataBound.end(w, proofFrom)
			metadataCtx, metadataBound = run, nil
		}
	}
	if metadataBound != nil {
		metadataBound.end(w, proofFrom)
	}
	state := s.state
	stream := state.Created
	// Only a watcher with a resume age certifies its reads (certify); one with none keeps its
	// ordinary untraced watch.
	if w.resumeAge > 0 {
		budget, endBudget := kv.CertificationBudget(run)
		defer endBudget()
		s.budget = budget
		if s.resume && w.resumeAge != NoMarkerPurge {
			var endResume context.CancelFunc
			s.budget, endResume = context.WithCancel(budget)
			defer endResume()
			s.deadline = w.boundSetup(s.shownAt, endResume)
			defer s.deadline.end(w, s.shownAt)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	abandon := context.AfterFunc(run, cancel)
	watcher, trace, err := w.createWatch(ctx, run, kv, &s)
	if !abandon() {
		// run ended while the create was in flight, and cancelled the watcher's context.
		if err == nil {
			sub := &subscription{watcher: watcher, cancel: cancel}
			sub.retireWithin(run, w.after)
		}
		cancel()
		return fmt.Errorf("create the %s watcher: %w", w.name, run.Err())
	}
	if err != nil {
		cancel()
		switch err {
		case errResumeSetupExpired:
			// The old metadata predates invalidation. Start the full attempt with a fresh
			// request through this setup's candidate connection, never the retired handle.
			return w.watch(run, kv, expect, false)
		case errResumeSetupMoot:
			return nil
		default:
			return err
		}
	}
	// The watcher the create made is usable whatever its certificate: certification only picks,
	// within its budget, a certified watcher where one can be had, and retires the rest.
	chosen, wentBack := w.certify(run, kv, &s, attemptOf(watcher, cancel, trace), life)
	if s.resume && s.deadline != nil && s.deadline.end(w, s.shownAt) {
		w.retireAttempt(chosen)
		w.mu.Lock()
		current := w.pointHoldsLocked(s.point)
		if current {
			w.invalidateLocked()
			w.stopFollowing()
		}
		w.mu.Unlock()
		if !current {
			return nil
		}
		w.logSetupLate()
		return w.watch(run, kv, expect, false)
	}
	if run.Err() != nil {
		w.retireAttempt(chosen)
		return run.Err()
	}
	if !chosen.trace.Alive() {
		w.retireAttempt(chosen)
		return fmt.Errorf("create the %s watcher: the subscription ended during certification", w.name)
	}
	sub := chosen.sub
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
	if disconnects != w.disconnects {
		// What it would install could never complete (completes), and the reconnect that follows
		// the disconnect sets up the replacement.
		w.mu.Unlock()
		w.applyMu.Unlock()
		sub.retireWithin(run, w.after)
		return nil
	}
	if wentBack {
		w.mu.Unlock()
		w.applyMu.Unlock()
		w.retireAttempt(chosen)
		return w.watch(run, kv, expect, false)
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
	// A resumed watch resumes the copy's proof: one that an observer invalidated, or a revision
	// space a rollback ended, since the watch's continuity check is no resume point any more.
	unproved := s.resume && (!w.resumable || w.resetPending || !w.pointHoldsLocked(s.point) || !w.sameStreamLocked(state))
	// A later installed generation owns the view even when this is an otherwise usable full
	// snapshot of the same native stream. Its old token cannot regain publication authority.
	superseded := s.point.Generation != w.generation
	if older || unproved || superseded || (expect != 0 && w.generation != expect) {
		w.mu.Unlock()
		w.applyMu.Unlock()
		sub.retireWithin(run, w.after)
		return nil
	}
	if !s.resume && w.resetPending && s.proofGeneration != w.proofGeneration {
		// The setup's stream read predates the rollback, so its LastSeq would become the reference
		// of the revision space this install begins.
		w.mu.Unlock()
		w.applyMu.Unlock()
		w.retireAttempt(chosen)
		return w.watch(run, kv, expect, false)
	}
	previous := w.watcher
	replaced := !w.stream.IsZero() && !w.sameStreamLocked(state)
	recreated := replaced || w.resetPending
	if recreated {
		w.epoch++
		w.resetPending = false
		w.through, w.throughEpoch = 0, w.epoch
		w.shownAt = instant{}
		w.resumable = false
	}
	w.clearCandidatesLocked()
	if !s.resume {
		// A whole read's records reach the copy from its BeginRead on, so the view the lineage
		// certified ends here, before that call, whatever this read's certificate turns out to
		// be: only its certified completion establishes the next one (certify.go).
		w.invalidateLineageLocked()
	}
	w.readLineage = w.lineage
	w.snapshot, w.snapshotEligible = chosen.trace, chosen.certified()
	w.snapshotCertificate = chosen.certificate
	w.applied = 0
	if s.resume {
		// The replaced generation can have applied records past s.from while this setup ran, and
		// the deletes among them queued fences that no setup let the copy forget. The replay from
		// s.from+1 delivers those records again, and a delivery is held to no rule of a forgotten
		// key (Copy.Delivered): the revision the copy is complete through goes back to s.from, so
		// the cleanup at this setup's end (watchDone) forgets no fence the replay still meets, and
		// the replay's own records move it on again. Every fence forgotten before is at or below
		// s.from, since none is forgotten while a setup runs.
		w.applied = s.from
		w.through = min(w.through, s.from)
	}
	w.wakeApplied()
	w.generation++
	generation := w.generation
	w.watcher = sub
	w.kv = kv
	w.stream = stream
	w.raftGroup = state.RaftGroup
	w.confirmedAt = s.sent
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
	// and the scan's idle wait follow the new generation, and so does a resumed read's deadline.
	w.clearRepairArm()
	w.clearRereadArm()
	w.clearScheduledArm()
	w.clearDeadlineArm()
	w.armProbe(generation)
	idle := make(chan struct{}, 1)
	idleSince := w.now()
	w.armIdle(w.scanIdle, idle)
	read := Read{
		Epoch:           w.epoch,
		Recreated:       recreated,
		Resumed:         s.resume,
		MaxAge:          state.MaxAge,
		Stream:          stream,
		RaftGroup:       state.RaftGroup,
		LastSeq:         state.LastSeq,
		FirstSeq:        state.FirstSeq,
		Sent:            s.sent,
		StreamRead:      s.streamRead,
		ProofGeneration: s.proofGeneration,
	}
	if s.resume {
		read.FromRevision = s.from + 1
		w.armDeadlineLocked(generation, s.shownAt)
	}
	w.read, w.readSent, w.readOpen = read, s.sentAt, true
	w.mu.Unlock()
	w.cache.BeginRead(read)
	w.applyMu.Unlock()
	switch {
	case replaced:
		w.logger().Info(w.name+" bucket was recreated; its cache is re-read from the new bucket and kept until the read completes",
			slog.String("bucket", w.bucket), slog.String("cause", recreatedCause))
	case recreated:
		w.logger().Info(w.name+" reads its bucket in a new revision space; its cache is re-read whole and kept until the read completes",
			slog.String("bucket", w.bucket), slog.String("cause", wentBackCause), slog.Uint64("last_seq", state.LastSeq))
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
	go w.consume(sub, generation, read, life, started, idle, idleSince)
	return nil
}

// consume feeds the cache what the watcher of generation delivers, as the read read, and reads it
// until nats.go closes its updates, whether or not it is still current. The first nil ends the
// read's scan: a complete scan completes the read (completeRead). A scan that delivers nothing for
// the idle timeout, counted from since (when its idle wait was armed) and then from its last entry,
// ends as timed out instead (idleExpired, signalled on idle by the scan's idle wait): the read
// completes nothing and is read again (readAgainLater). Until the re-read replaces it, the watcher
// goes on applying what it delivers, its scan's nil included as nothing more than a late marker; a
// watcher with a re-read backoff retires it at once instead (retire). A watcher that ends before its
// scan's nil completes nothing either: the cache removes nothing for a read it cannot vouch for. A
// record delivered after the read completed waits for a read of the bucket's stream when the latest
// confirmation of it is too old to vouch for the record (applyCurrent). While the scan is under way,
// a watcher given a hook (WithBeforeApply) first hands it the read of each entry, and the entry is
// the scan's last from the moment the hook returns. Each record that can move the revision the copy
// is complete through, and the scan's nil, is checked, once in hand, against life, the life of the
// connection the read was created on (readLife): the first one that came after a reconnect ends the
// read as a reported disconnect does (lifeEnded), once the read of the stream it waits for, if any,
// has had its say, so it moves nothing and the copy needs a read. A life that ended stays ended, so
// its connection is read no more.
func (w *Watcher) consume(sub *subscription, generation uint64, read Read, life readLife, started time.Time, idle chan struct{}, since time.Time) {
	var scan KeyScan
	scanning := true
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
			if scanning && w.idleExpired(generation, last, idle) {
				scanning = false
				w.endScan(generation, read, scan, started, true, false)
			}
			continue
		}
		if delivered == nil {
			// The watcher sends a nil once it has delivered the current value of every key. Only
			// the current watcher's completes a read, releases readiness, or logs: a replaced
			// one's scan says nothing about what the current watcher has delivered. A nil past
			// the scan's end -- one that came after its idle wait ended it -- says nothing more.
			if scanning {
				scanning = false
				w.endScan(generation, read, scan, started, false, life.endsNow())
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
		// A whole read's scan moves no revision (advanceThroughLocked), so its records leave the
		// connection's lock alone.
		w.applyCurrent(entry, generation, read, (read.Resumed || !scanning) && life.endsNow())
	}
}

// endScan ends generation's scan, which delivered scan, at its nil or, when timedOut, at its idle
// wait. The current generation's scan disarms that wait, logs its warm-up line and releases
// readiness. A complete scan completes the read (completeRead), and ended, which says its nil was
// the first thing in hand after the read's connection reconnected, ends the read there instead
// (readLife, lifeEnded). A timed-out one is logged and never recorded as the watcher's error: the
// watcher has not ended -- its subscription runs on, or, with a re-read backoff, is retired until
// the re-read (retire) -- so Err(), Ping(), /healthz and the self-health rebuild must not read it as
// dead, and the watcher reads the bucket again itself (readAgainLater).
func (w *Watcher) endScan(generation uint64, read Read, scan KeyScan, started time.Time, timedOut, ended bool) {
	w.mu.Lock()
	current := generation == w.generation
	if current {
		w.clearIdleArm()
	}
	w.mu.Unlock()
	if current {
		w.logWarmUp(read, scan, time.Since(started), timedOut)
	}
	if timedOut {
		w.readAgainLater(generation, timedOutCause)
	} else {
		w.completeRead(generation, read, ended)
	}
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
	// Only a Rewatch repairs a watcher that ended on its own, and a scheduled read would install
	// over the terminal error recorded here, on the handle whose connection may be the one that
	// closed.
	w.clearScheduledArm()
	w.clearDeadlineArm()
	w.clearCandidatesLocked()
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
	// failed says only that the outage is still running. An ERROR is required when nothing has
	// repaired the watcher within a minute, with unrepairedDelay as the single point where it
	// is reported.
	w.repairTimer = w.after(unrepairedDelay, func() { w.reportUnrepaired(generation) })
}

// armIdle arms the current generation's scan idle wait after d, under mu, in place of any armed
// before. Its callback signals idle, the channel that generation's consume reads, and does nothing
// else; a signal already pending is enough.
func (w *Watcher) armIdle(d time.Duration, idle chan<- struct{}) {
	w.clearIdleArm()
	w.idleTimer = w.idleAfter(d, notify(idle))
}

// notify returns a callback that signals ch without blocking. A pending signal is enough.
func notify(ch chan<- struct{}) func() {
	return func() {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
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

// completeRead completes generation's read, whose scan delivered every record. While the read may
// complete, it first reads the bucket's stream, outside the locks (confirmStream): nats.go's ordered
// consumer can move onto a bucket recreated during the scan and end the scan with records of two
// streams, so a read is complete only of the stream it was installed on. Another stream, or none,
// stops the copy following and completes nothing, and the new bucket is read again; a stream back
// at a lower sequence takes the rollback transition (rollBackLocked) and completes nothing; a
// stream read that fails completes nothing and is read again (readAgainLater), as a timed-out scan
// is. Then, under applyMu, so no other hook runs between the check and the state write, it checks
// a resumed read's fixed deadline (lateLocked) and that the read may still complete (completes),
// has the cache sweep what a whole read did not find (CompleteRead), and only then records that
// the copy follows its bucket and that it is complete through the read's prefix, the highest
// revision the read's own consumer delivered, or through its LastSeq once the read is certified
// (Read.Certified, proveLocked), so expiry that waits on following resumes only after the sweep.
// A recreate found, or a disconnect, between the sweep and the state write skips the write: the
// read did deliver every record of the stream it read, so its sweep stands, and the copy stays not
// following until the next read. A read an
// invalidation took the right to complete from is replaced by one whole read, unless a re-read is
// already due or a watch is starting that replaces it. A read that completes has the cache forget
// the fences its completion proved (Cache.CleanupFences), arms the generation's scheduled read
// (WithScheduledRead), so its wait counts from this completion, and starts the re-read backoff
// again (WithRereadBackoff). Once both locks are let go it hands the read to the completion call
// (WithCompleted), so a caller that takes the watcher's point then finds the copy following. When
// ended says the scan's nil was the first thing in hand after the read's connection reconnected
// (readLife), the read's stream is still read first, since that read can find a rollback or a
// recreate, and then the read ends as a reported disconnect ends it (lifeEnded), before anything
// acts on what the read found: it completes nothing, since its watcher can have stepped over
// records a purge removed while the connection was down, and its completion would raise the
// revision the copy is complete through past them.
func (w *Watcher) completeRead(generation uint64, read Read, ended bool) {
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	found := streamSame
	if completes {
		found = w.confirmStream(generation)
	}
	if ended {
		w.lifeEnded(generation)
	}
	switch found {
	case streamReplaced, streamWentBack:
		return
	case streamUnread:
		w.readAgainLater(generation, unconfirmedCause)
		return
	}
	w.applyMu.Lock()
	w.mu.RLock()
	var snapshot *bus.SnapshotTrace
	eligible := false
	if generation == w.generation {
		snapshot, eligible = w.snapshot, w.snapshotEligible
	}
	w.mu.RUnlock()
	// The trace's claim is held from the certification decision through CompleteRead and the proof
	// the completion records, and no request is made under it: a create sent beside the read's
	// before the decision took the certificate away, and one sent after it is an ordered reset of
	// a delivery already settled (bus.SnapshotTrace).
	untainted := snapshot.Hold()
	w.mu.Lock()
	late := w.lateLocked(generation)
	if late {
		w.expireLocked(generation)
	}
	completes = w.completes(generation)
	// A read is certified only by its own create's bracket and trace, and a resumed one only while
	// the lineage it resumed under still holds: its certificate covers its replay, never a view a
	// whole read has since replaced (certify.go).
	read.Certified = completes && eligible && untainted && (!read.Resumed || (w.lineageValid && w.readLineage == w.lineage))
	// The read stays under way across CompleteRead: that call is the cache's own work, it is made
	// with mu released, and a reader asking in between would otherwise find a copy that neither
	// follows its bucket nor is being read - a copy NeedsRead reports, and the listener's
	// self-health check rebuilds (cmd/listener/main.go, errCacheNeedsRead), while nothing at all
	// is wrong with it. A read that cannot complete ends here instead, and clears it now.
	if !completes && generation == w.generation {
		w.reading = false
		if w.invalidatedLocked() && w.rereadTimer == nil && w.watching == 0 {
			w.armReread(generation, 0, invalidatedCause)
		}
	}
	w.mu.Unlock()
	if late {
		w.logLate()
	}
	if !completes {
		snapshot.Settle(false)
		w.applyMu.Unlock()
		return
	}
	w.cache.CompleteRead(read)
	w.mu.Lock()
	if generation == w.generation {
		w.reading = false
	}
	completed := w.completes(generation)
	if completed {
		w.readOpen = false
		w.clearDeadlineArm()
		w.following = true
		w.completedOnce = true
		w.staleSince = time.Time{}
		prefix := w.applied
		through := prefix
		if read.Certified {
			through = max(prefix, read.LastSeq)
		}
		w.advanceApplied(read.Epoch, through)
		w.proveLocked(generation, read, through, read.Certified)
		w.rereads = 0
		w.armScheduledRead(generation)
		// The copy can be served now, so a caller waiting for one (WaitComplete) is released.
		w.wakeComplete()
	}
	w.mu.Unlock()
	snapshot.Settle(completed)
	if completed {
		w.cache.CleanupFences(w)
	}
	w.applyMu.Unlock()
	if completed && w.completed != nil {
		w.completed(read)
	}
}

// completes reports, under mu, whether generation's read may complete: it is still the current
// one, the watcher is not stopped, no terminal error is recorded (its own end, or a recreate Check
// found), no disconnect came since its watch began, and no invalidation came since its proof
// generation began (invalidatedLocked).
func (w *Watcher) completes(generation uint64) bool {
	return generation == w.generation && !w.stopped && w.err == nil && w.disconnects == w.readDisconnects && !w.invalidatedLocked()
}

// invalidatedLocked reports, under mu, whether the current read lost the right to complete to an
// invalidation of the proof it began in (invalidateLocked), or to a stream found back at a lower
// sequence whose new revision space it does not read (resetPending).
func (w *Watcher) invalidatedLocked() bool {
	return w.resetPending || w.read.ProofGeneration != w.proofGeneration
}

// logWarmUp logs the line that says what one read's scan cost: the cache, the bucket, how long it
// took, the live keys the scan delivered, the delete markers it streamed past to find them, and how
// it ended, so a restart's own log names what a slow readiness spent. Every read logs
// one, so a re-read after a timed-out scan or a recreate is in the log too. The two counts are
// disjoint, as the role restore line's are: a marker is not a key the cache keeps, and one total of
// both reads as keys the warm-up failed to apply.
// entries counts what the scan delivered, which is what sizes the replay; a cache can hold fewer,
// since each one evicts a value it cannot decode. A resumed read's scan is the replay of what
// changed from its from_revision on, and its line says "resumed" with that revision; a whole
// read's says "completed". A scan the idle wait ended logs the same line at WARN, since the read
// behind it is incomplete and is read again.
func (w *Watcher) logWarmUp(read Read, scan KeyScan, elapsed time.Duration, timedOut bool) {
	level, outcome := slog.LevelInfo, "completed"
	if read.Resumed {
		outcome = "resumed"
	}
	if timedOut {
		level, outcome = slog.LevelWarn, "timed out"
	}
	attrs := []slog.Attr{
		slog.String("bucket", w.bucket),
		slog.Int64("elapsed_ms", elapsed.Milliseconds()),
		slog.Int("entries", scan.Puts),
		slog.Int("delete_markers", scan.Markers),
		slog.String("outcome", outcome),
	}
	if read.Resumed {
		attrs = append(attrs, slog.Uint64("from_revision", read.FromRevision))
	}
	w.logger().LogAttrs(context.Background(), level, w.name+" cache warm-up", attrs...)
}

// applyCurrent applies entry, a record of read, only while generation is still the current
// watcher's and no stream read found the stream back at a lower sequence since (resetPending): a
// record of the revision space that rollback ended reaches the copy never. A record delivered
// while the copy follows its bucket on a stream confirmation older than streamConfirmMaxAge first
// waits for the read of the stream in flight, or one it sends itself when none is and none ended
// within the probe interval (confirmation), so a record from a consumer nats.go moved onto a
// recreated bucket is applied only once the copy has stopped following whenever such a read can
// tell. The probe keeps the confirmation of a healthy bucket fresh, so the wait is rare; a read
// that fails changes nothing, and the record is applied. A record applied while the copy follows,
// or while a resumed read runs, moves the revision the copy is complete through
// (advanceThroughLocked), and the cache then forgets the fences that revision proves
// (Cache.CleanupFences). A record at or below the revision the current view's valid lineage
// certifies the copy complete through, delivered while the copy follows or to a resumed read, is
// not handed to the cache: that view holds its effect already, and a consumer nats.go made again
// after its last delivered record, on a copy of the stream behind the leader, can replay a put
// whose delete marker a collector purged (certify.go). It still counts as applied. A whole read's
// scan is never held to it: no lineage is valid while a whole read runs. When ended says the
// record is the first thing in hand after the read's connection reconnected (readLife), the read
// ends as a reported disconnect ends it (lifeEnded) once that wait or read is over, so the read
// of the stream it makes still finds a rollback or a recreate first: the cache still takes the
// record, and it moves nothing.
func (w *Watcher) applyCurrent(entry Entry, generation uint64, read Read, ended bool) {
	switch wait, send := w.confirmation(generation); {
	case wait != nil:
		<-wait
	case send:
		w.confirmStream(generation)
	}
	if ended {
		w.lifeEnded(generation)
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	applies, represented := w.appliesAs(generation, read, entry.Revision)
	if !applies {
		return
	}
	if !represented {
		w.cache.Apply(entry, read)
	}
	w.mu.Lock()
	w.advanceApplied(read.Epoch, entry.Revision)
	progressed := w.advanceThroughLocked(generation, read, entry.Revision)
	w.mu.Unlock()
	if progressed {
		w.cache.CleanupFences(w)
	}
}

// appliesAs reports whether a record at revision of read, which generation's watcher delivered,
// may reach the cache (applies), and whether the current view's valid lineage already represents
// it (applyCurrent): read is of the lineage's revision space, the copy follows or read is a
// resumed one, and revision is at or below the revision the lineage certifies.
func (w *Watcher) appliesAs(generation uint64, read Read, revision uint64) (applies, represented bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	applies = generation == w.generation && !w.resetPending
	represented = applies && w.lineageValid && read.Epoch == w.epoch && (w.following || read.Resumed) && revision <= w.certifiedThrough
	return applies, represented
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
