package kvwatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"
)

// settling is one read's wait past its barrier, which consume keeps while the read waits. The
// barrier is the stream sequence its write was acknowledged at, 0 until the acknowledgement
// arrives on acks; passed is the highest stream sequence the consumer has delivered. The read stops
// waiting once passed has reached the barrier, and then reads from the stream's leader every key
// it has no evidence of, among the copy's rows and the keys the stream lists, before it removes
// any (verifyUnmarked).
//
// What a delivery at or past the barrier proves is the consumer's place: it walks the stream in
// sequence order, handing over every message it passes that the store still holds
// (nats-server v2.15.1 consumer.go:6400-6406, 5050-5074), so every key the read has delivered
// nothing for by then either has no record or has one written after the consumer passed its old
// one, which the leader's read finds: a row the copy holds, and a key only the stream lists, one
// a window write of another writer's stored and the bucket replaced ahead of the consumer. The
// pending count a delivery carries (its Delta) is read for nothing: it is the server's cached
// count, not a reading of the store, and it is wrong both ways. A stored message is acknowledged
// before its consumer signal is queued (stream.go:7505-7526), the signal is counted later on
// another goroutine (stream.go:8416-8449, consumer.go:7084-7102), the removal of an undelivered
// message the bucket replaced is counted at once (consumer.go:7020-7026), and a count below zero is
// reported as zero (consumer.go:5709-5713), so a delivery can carry 0 while a replacement is stored
// and undelivered; and a removal the cursor had already skipped is not counted at all
// (consumer.go:5688-5689, 7020-7022), so a delivery can carry 1 with nothing left to deliver, and a
// read that waited for a 0 would wait out its timeout.
type settling struct {
	since   time.Time
	acks    chan barrierAck
	barrier uint64
	passed  uint64
}

// barrierAck is the answer to a read's barrier write: the sequence it was committed at, or err.
type barrierAck struct {
	sequence uint64
	err      error
}

// settleAcks is the channel settle's barrier answer arrives on, nil while no read is waiting, so
// consume selects on it only then.
func settleAcks(settle *settling) <-chan barrierAck {
	if settle == nil {
		return nil
	}
	return settle.acks
}

// delivered records entry, a record the read's consumer delivered, and reports whether the read
// may stop waiting now: the consumer has delivered a record at or past the barrier.
func (s *settling) delivered(entry jetstream.KeyValueEntry) bool {
	s.passed = max(s.passed, entry.Revision())
	return s.barrier != 0 && s.passed >= s.barrier
}

// caughtUp reports whether the consumer has already delivered a record at or past barrier: the
// barrier's acknowledgement can arrive after its own delivery.
func (s *settling) caughtUp(barrier uint64) bool {
	return s.passed >= barrier
}

// errSettleTimedOut is what a read that did not read its consumer past its barrier within the idle
// timeout fails with (expireSettle).
var errSettleTimedOut = errors.New("the read did not settle past its barrier")

// beginSettle starts generation's wait past a barrier, once its scan has ended: it writes the
// barrier from a goroutine of its own, whose answer consume reads on the returned wait's acks, so
// the consumer's deliveries go on meanwhile. A read that may no longer complete - replaced,
// stopped, ended, or disconnected since its watch began - waits for nothing: it is ended here
// (completeRead, which completes nothing for it) and nil is returned.
func (w *Watcher) beginSettle(generation uint64, read Read) *settling {
	w.mu.Lock()
	if !w.completes(generation) {
		w.mu.Unlock()
		w.finishSettle(generation, read, time.Time{}, nil)
		return nil
	}
	kv := w.kv
	settle := &settling{since: w.now(), acks: make(chan barrierAck, 1)}
	w.settleSince = settle.since
	w.mu.Unlock()
	go func() {
		sequence, err := kv.WriteBarrier(context.Background())
		settle.acks <- barrierAck{sequence: sequence, err: err}
	}()
	return settle
}

// expireSettle handles an idle signal while settle waits past its barrier. An unarmed wait, or
// one whose bound has not expired (settleExpired), stays as it is; an expired wait ends and
// returns nil.
func (w *Watcher) expireSettle(generation uint64, read Read, settle *settling, idle chan<- struct{}) *settling {
	if settle == nil || settle.barrier == 0 || !w.settleExpired(generation, idle) {
		return settle
	}
	// A consumer left on a bucket deleted and created again never reaches a barrier
	// written to the new one: the stream check says so, and reads the new bucket.
	if w.confirmStream(generation) == streamReplaced {
		w.settleReplaced(generation)
	} else {
		w.settleFailed(generation, read, settle.since, fmt.Errorf("%w: no record at or past the read barrier at %d within %s",
			errSettleTimedOut, settle.barrier, w.scanIdle))
	}
	return nil
}

// acknowledgeSettle handles settle's barrier acknowledgement: a failed write ends the read, a
// consumer already past the barrier completes it (completeSettle), and otherwise the stream check
// either ends the wait on a replaced bucket or arms its bound (armSettle). It returns the wait
// that remains, nil once it ended.
func (w *Watcher) acknowledgeSettle(generation uint64, read Read, settle *settling, ack barrierAck, idle chan<- struct{}) *settling {
	switch {
	case ack.err != nil:
		w.settleFailed(generation, read, settle.since, fmt.Errorf("write the read barrier of KV bucket %s: %w", w.bucket, ack.err))
		return nil
	case settle.caughtUp(ack.sequence):
		return w.completeSettle(generation, read, settle, ack.sequence)
	case w.confirmStream(generation) == streamReplaced:
		// The barrier went to a bucket other than the one the read was installed on, which
		// was deleted and created again during the scan: the check has stopped the copy
		// following and arms the read of the new bucket, so this read waits for nothing.
		w.settleReplaced(generation)
		return nil
	default:
		settle.barrier = ack.sequence
		w.armSettle(generation, idle)
	}
	return settle
}

// deliverSettle records a delivery while settle waits, and completes the read once the consumer
// has delivered a record at or past its barrier (completeSettle). It returns the wait that remains,
// nil once it ended. consume calls it only while a wait is under way.
func (w *Watcher) deliverSettle(generation uint64, read Read, settle *settling, delivered jetstream.KeyValueEntry) *settling {
	if settle.delivered(delivered) {
		return w.completeSettle(generation, read, settle, settle.barrier)
	}
	return settle
}

// completeSettle verifies the keys the read has no evidence of and ends the read (finishSettle),
// returning nil for no wait left. Both a delivery past the barrier and an acknowledgement arriving
// after such a delivery end the wait here.
func (w *Watcher) completeSettle(generation uint64, read Read, settle *settling, through uint64) *settling {
	since := settle.since
	w.finishSettle(generation, read, since, w.verifyUnmarked(generation, read, through))
	return nil
}

// armSettle arms generation's bound on its wait past the barrier, on the scan's idle wait, which
// the scan's end disarmed: the idle timeout from now. acknowledgeSettle calls it once the barrier's
// acknowledgement has arrived and the stream check that follows it (confirmStream, bounded by
// bus.RequestTimeout) has returned, so the bound starts when that check returns, not at the
// acknowledgement. The bound's deadline is kept (settleDeadline), so a signal on that channel
// ends the wait only once it has gone (settleExpired).
func (w *Watcher) armSettle(generation uint64, idle chan<- struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation && !w.stopped {
		w.settleDeadline = w.now().Add(w.scanIdle)
		w.armIdle(w.scanIdle, idle)
	}
}

// settleExpired reports whether generation's wait past its barrier has gone the idle timeout, when
// a signal came on its channel: a signal for a generation no longer current, after Stop, or once
// the bound was disarmed ends nothing. The scan's idle wait signals the same channel, and a
// stopped wait's callback may already be running (time.Timer.Stop does not wait for it), so a
// signal before the bound's deadline - the scan's retired wait - ends nothing either: the bound is
// armed again for what remains of it, as idleExpired does for a scan.
func (w *Watcher) settleExpired(generation uint64, idle chan<- struct{}) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation || w.stopped || w.idleTimer == nil {
		return false
	}
	if remaining := w.settleDeadline.Sub(w.now()); remaining > 0 {
		w.armIdle(remaining, idle)
		return false
	}
	w.clearIdleArm()
	return true
}

// finishSettle ends generation's read, which began waiting at since, once its reads from the
// stream's leader of what it has no evidence of have answered verified: verifyUnmarked's, once its
// consumer has delivered a record at or past its barrier, or verifyStored's, once the scan of a
// watcher whose holder writes no key of its bucket has ended (settleWithoutBarrier). A failure
// among them ends the read as settleFailed does, so the read removes nothing and is read again.
// Otherwise it disarms the wait's bound, completes the read (completeRead) and releases readiness.
func (w *Watcher) finishSettle(generation uint64, read Read, since time.Time, verified error) {
	if verified != nil {
		w.settleFailed(generation, read, since, verified)
		return
	}
	w.endSettle(generation)
	w.completeRead(generation, read)
	if w.current(generation) {
		w.signalReady()
	}
}

// settleWithoutBarrier ends generation's read once its scan has ended, for a watcher whose holder
// writes no key of its bucket (WithoutWrites): it writes no barrier and waits for nothing, reads
// from the stream's leader every key the stream holds a message on and every row the read has no
// evidence of (verifyStored), and then completes the read or fails it (finishSettle). Those reads
// count as a wait past a barrier does while they run (settleSince), so ReadErr measures a run of
// such reads that fail from the first one's start. A read that may no longer complete reads
// nothing and completes nothing (completeRead).
func (w *Watcher) settleWithoutBarrier(generation uint64, read Read) {
	w.mu.Lock()
	since := w.now()
	if w.completes(generation) {
		w.settleSince = since
	}
	w.mu.Unlock()
	w.finishSettle(generation, read, since, w.verifyStored(generation, read))
}

// unmarkedReads is how many keys verifyUnmarked, or verifyStored, reads from the stream's leader at
// once.
const unmarkedReads = 16

// RewrittenReadAttempts bounds how many times a record is read again after a rewrite deleted, under
// the read, a key the record needs: resolveNeeds reads a leader's answer whose needed key the
// leader holds no record of again up to this many times while each read answers another revision,
// and kvchunk.Read reads a record whose chunk it could not find by the same bound. It lives here
// because kvchunk imports kvwatch.
const RewrittenReadAttempts = 5

// verifyUnmarked reads from the stream's leader each key generation's read has no evidence of
// (Cache.Unmarked): each row of the copy, which CompleteRead would remove, and each key of the
// watcher's keys (WithKeys) the bucket's stream holds a message on (bus.KeyValue.StoredKeys, asked
// for that pattern through barrier) that the copy does not hold. It applies each record the leader
// holds to the cache as a delivered record (Cache.Apply): the key takes the leader's value and
// revision through the copy's fence and is marked, so CompleteRead keeps it. A key the leader
// answers it holds no record of - none, or a delete or purge marker as its newest message
// (nats.ErrKeyNotFound) - is left for CompleteRead to remove, or is never added. Any other answer,
// a refusal, a timeout, a list of the keys that is incomplete or from a copy of the stream behind
// the barrier, or an error from the stream, keeps every row and is returned, for the caller to fail
// the read; nothing is applied then.
//
// The leader is the authority because it alone answers the stream message get
// (bus.KeyValue.HeldFromLeader; nats-server v2.15.1 jetstream_api.go:3956-3958), and it stores a
// write before it acknowledges it (stream.go:7505-7526), so a write the copy took through a
// write-through is in the leader's store. A direct get is answered by any copy of the stream 90%
// caught up (jetstream_cluster.go:4810-4822) and may not hold it yet.
//
// The list is what finds a key the copy never held. Another writer's window write - stored after
// the read's consumer was made, before the read began - that the bucket replaced ahead of the
// consumer, after the barrier, is delivered only once the consumer passes the barrier, after a
// delivery at the barrier has ended the wait. The list is taken only from the stream's leader,
// and only once it has stored through the barrier (bus.ErrKeyListBehind), and the leader holds a
// message on every key that held a record at the barrier, that record or a later one, so the list
// names it, and the leader's read applies it before the read completes. A read that reaches its
// barrier makes one key listing: one STREAM.INFO per page of 100,000 subjects, normally one page,
// and one more for each step back past a subject removed between two pages
// (bus.KeyValue.StoredKeys), of one entry per key of the watcher's keys the bucket holds a message
// on. That is beside the barrier write and the stream check (confirmStream, a STREAM.INFO)
// acknowledgeSettle makes when the acknowledgement arrives before its consumer has passed the
// barrier, which is the usual order. The scan delivers every key's newest message, delete markers
// included, so the leader reads only what the scan and the wait did not deliver.
//
// At most unmarkedReads reads are in flight, each bounded as the list is (bus.RequestTimeout, or
// the bound the bus client's WithBucketReadTimeout set), and the first failure ends the rest. A
// read that may no longer complete, or a generation replaced or stopped meanwhile, reads and
// applies nothing.
func (w *Watcher) verifyUnmarked(generation uint64, read Read, barrier uint64) error {
	return w.verifyFromLeader(generation, read, barrier, false)
}

// verifyStored is verifyUnmarked for a read of a watcher whose holder writes no key of its bucket
// (WithoutWrites), which writes no barrier and uses no stream sequence as a cut: after a purge, a
// sequence can name a record the stream no longer holds. Once the read's scan has ended it lists
// the watcher's keys the bucket's stream holds a message on, from the stream's leader alone
// (bus.KeyValue.StoredKeys, asked through no sequence), and reads from the leader the newest
// message of every key listed, whatever the read delivered for it, and of every row of the copy
// the read has no evidence of (Cache.Unmarked), by the key's subject
// (bus.KeyValue.NewestHeldFromLeader: a stream message get, never a direct get, which a copy
// behind the leader may answer, as verifyUnmarked says). It applies each message the leader
// answers, a delete or purge marker included, through Cache.Apply, whose fence takes only a record
// newer by revision than the copy's record of its key and marks the key either way; a key the
// leader holds no message of is left for CompleteRead to remove, or is never added.
//
// That is complete with no barrier. The list is taken from the leader once the scan has ended, and
// the leader stores a write before it acknowledges it (stream.go:7505-7526), so the list names
// every key that held a message before the read began, a write stored in the read's window (after
// its consumer was made, before the read began) included, which its scan may not have delivered.
// Each listed key is read from the leader whatever the scan delivered for it, so a put stored in
// the window over an older delete the scan delivered is applied, as a delete stored over a put the
// scan delivered is. A key whose newest record was purged is not listed and the leader holds no
// message of it, so a row the copy holds of it is swept; a row the list does not name is read too,
// so one written again after the list is kept. A record stored after the list is the consumer's to
// deliver, as one stored after a barrier is.
//
// It costs one key listing, as verifyUnmarked's does, and one leader read for every key the bucket
// holds a message on, and for every row of the copy the read has no evidence of, at every read,
// where verifyUnmarked reads only what the read did not deliver: fit for a bucket of a few keys, as
// the task bucket is. Every request it sends is one natsgrant.KVRead grants: the bucket's
// STREAM.INFO and STREAM.MSG.GET. Its bounds and failures are verifyUnmarked's.
func (w *Watcher) verifyStored(generation uint64, read Read) error {
	return w.verifyFromLeader(generation, read, 0, true)
}

// verifyFromLeader is verifyUnmarked's and verifyStored's work: it lists the watcher's keys the
// bucket's stream holds a message on, from a leader that has stored through sequence through
// (bus.KeyValue.StoredKeys), asks the cache which keys the read has no evidence of
// (Cache.Unmarked), and reads those from the stream's leader, and every listed key too when every
// is set, at most unmarkedReads at once. For a Dependent cache it then resolves each answer's
// needs before applying anything (resolveNeeds): it reads from the leader each needed key no read
// of this verification has read, and an answer whose needed key the leader holds no record of is
// read again as kvchunk.Read reads such a record. A Dependent cache's answers are applied through
// Cache.Apply in ascending stream sequence, the order its consumer delivers them in, so a manifest
// follows its chunks; other caches' answers are applied in the order their keys were read.
// With every set the cache is asked about its own rows alone (stored nil), since every listed key
// is read whatever the cache answers for it, and a key's newest message is read and applied
// whatever it is (bus.KeyValue.NewestHeldFromLeader); without it the cache is asked about its rows
// and the listed keys, and a key whose newest message is a marker reads as one holding no record
// (bus.KeyValue.HeldFromLeader) and is left for CompleteRead. The first failure ends the rest and
// is returned, and nothing is applied then. A read that may no longer complete, or a generation
// replaced or stopped meanwhile, reads and applies nothing.
func (w *Watcher) verifyFromLeader(generation uint64, read Read, through uint64, every bool) error {
	w.mu.RLock()
	completes := w.completes(generation)
	kv := w.kv
	w.mu.RUnlock()
	if !completes {
		return nil
	}
	stored, err := kv.StoredKeys(context.Background(), w.keys, through)
	if err != nil {
		return fmt.Errorf("list the keys of KV bucket %s before the read completes: %w", w.bucket, err)
	}
	w.applyMu.Lock()
	w.mu.RLock()
	completes = w.completes(generation)
	w.mu.RUnlock()
	var keys []string
	switch {
	case !completes:
	case every:
		keys = listedAndUnmarked(stored, w.cache.Unmarked(nil))
	default:
		keys = w.cache.Unmarked(stored)
	}
	w.applyMu.Unlock()
	if len(keys) == 0 {
		return nil
	}
	newest := kv.HeldFromLeader
	if every {
		newest = kv.NewestHeldFromLeader
	}
	readKeys := func(keys []string) ([]nats.KeyValueEntry, error) {
		held := make([]nats.KeyValueEntry, len(keys))
		reads, ctx := errgroup.WithContext(context.Background())
		reads.SetLimit(unmarkedReads)
		for i, key := range keys {
			reads.Go(func() error {
				if !w.current(generation) {
					return nil
				}
				entry, err := newest(ctx, key)
				switch {
				case err == nil:
					held[i] = entry
				case errors.Is(err, nats.ErrKeyNotFound):
				default:
					return err
				}
				return nil
			})
		}
		if err := reads.Wait(); err != nil {
			return nil, fmt.Errorf("read from the stream's leader a key of KV bucket %s before the read completes: %w", w.bucket, err)
		}
		return held, nil
	}
	held, err := readKeys(keys)
	if err != nil {
		return err
	}
	dependent, hasNeeds := w.cache.(Dependent)
	if hasNeeds {
		var resolved bool
		held, resolved, err = w.resolveNeeds(generation, dependent, keys, held, readKeys)
		if err != nil || !resolved {
			return err
		}
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	if !w.current(generation) {
		return nil
	}
	if hasNeeds {
		held = slices.DeleteFunc(held, func(entry nats.KeyValueEntry) bool { return entry == nil })
		slices.SortFunc(held, func(a, b nats.KeyValueEntry) int {
			return cmp.Compare(a.Revision(), b.Revision())
		})
	}
	for _, entry := range held {
		if entry != nil {
			w.cache.Apply(LegacyEntry(entry), read)
		}
	}
	return nil
}

// resolveNeeds resolves the needs of each answer in held, the leader's answers to keys, before any
// is applied, and returns held with the answers of every needed key it read appended. It reports
// false, with nothing to apply, once the read may no longer complete. For each answer it reads the
// keys the answer needs (readNeeds). An answer one of whose needed keys the leader holds no record
// of is read again, as kvchunk.Read reads a record one of whose chunks it could not find: an
// answer at the same revision is damaged, and is kept for Apply to evict and fence as a delivery of
// it would; none at all leaves the key for CompleteRead; one at another revision is resolved in
// its place, up to RewrittenReadAttempts reads, past which the verification fails naming the key.
func (w *Watcher) resolveNeeds(generation uint64, dependent Dependent, keys []string, held []nats.KeyValueEntry,
	readKeys func([]string) ([]nats.KeyValueEntry, error)) ([]nats.KeyValueEntry, bool, error) {
	positions := make(map[string]int, len(keys))
	for i, key := range keys {
		positions[key] = i
	}
	// held grows as readNeeds appends the answers of needed keys, whose own needs it resolves too.
	for i := 0; i < len(held); i++ {
		for attempt := 1; held[i] != nil; attempt++ {
			var missing, completes bool
			var err error
			held, missing, completes, err = w.readNeeds(generation, dependent, held, i, positions, readKeys)
			if err != nil || !completes {
				return nil, false, err
			}
			if !missing {
				break
			}
			answers, err := readKeys([]string{held[i].Key()})
			if err != nil {
				return nil, false, err
			}
			latest := answers[0]
			if latest != nil && latest.Revision() == held[i].Revision() {
				break
			}
			if latest != nil && attempt == RewrittenReadAttempts {
				return nil, false, fmt.Errorf("resolve key %s of KV bucket %s before the read completes: it was rewritten under each of %d reads from the stream's leader",
					held[i].Key(), w.bucket, attempt)
			}
			held[i] = latest
		}
	}
	return held, true, nil
}

// readNeeds reads from the stream's leader the keys held[owner] needs (Dependent.Needs) that no
// read of this verification has read, and appends their answers to held, positions naming where
// in held each key read so far stands. It pulls at most unmarkedReads keys from the cursor before
// it reads them, the cursor only under applyMu and every read under no lock, and it stops at the
// first needed key the leader holds no record of (missing), so neither an allocation nor a read
// is sized by what an answer claims to need. completes is false, with nothing read, once the read
// may no longer complete.
func (w *Watcher) readNeeds(generation uint64, dependent Dependent, held []nats.KeyValueEntry, owner int, positions map[string]int,
	readKeys func([]string) ([]nats.KeyValueEntry, error)) (_ []nats.KeyValueEntry, missing, completes bool, err error) {
	if !w.lockApplyWhileCompletes(generation) {
		return held, false, false, nil
	}
	next := dependent.Needs(LegacyEntry(held[owner]))
	w.applyMu.Unlock()
	for done := next == nil; !done; {
		if !w.lockApplyWhileCompletes(generation) {
			return held, false, false, nil
		}
		var needed []string
		for !done && !missing && len(needed) < unmarkedReads {
			key, more := next()
			at, read := positions[key]
			switch {
			case !more:
				done = true
			case !read:
				positions[key] = len(held) + len(needed)
				needed = append(needed, key)
			case at >= len(held):
				// Already among needed.
			case held[at] == nil || held[at].Operation() != nats.KeyValuePut:
				missing = true
			}
		}
		w.applyMu.Unlock()
		if missing {
			for _, key := range needed {
				delete(positions, key)
			}
			return held, true, true, nil
		}
		if len(needed) == 0 {
			break
		}
		answers, err := readKeys(needed)
		if err != nil {
			return nil, false, false, err
		}
		held = append(held, answers...)
		for _, entry := range answers {
			if entry == nil || entry.Operation() != nats.KeyValuePut {
				return held, true, true, nil
			}
		}
	}
	return held, false, true, nil
}

// lockApplyWhileCompletes takes applyMu, as a hook is called, and reports true while generation's
// read may complete; otherwise it lets applyMu go again and reports false.
func (w *Watcher) lockApplyWhileCompletes(generation uint64) bool {
	w.applyMu.Lock()
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if !completes {
		w.applyMu.Unlock()
	}
	return completes
}

// listedAndUnmarked is listed, the keys the stream lists, followed by every key of unmarked, the
// keys the read has no evidence of, that listed does not name: each key once. With no key
// unmarked it is listed itself.
func listedAndUnmarked(listed, unmarked []string) []string {
	if len(unmarked) == 0 {
		return listed
	}
	named := make(map[string]struct{}, len(listed))
	for _, key := range listed {
		named[key] = struct{}{}
	}
	keys := listed
	for _, key := range unmarked {
		if _, ok := named[key]; !ok {
			keys = append(keys, key)
		}
	}
	return keys
}

// settleFailed ends generation's wait past its barrier, begun at since, without completing the
// read. The barrier was not written (TestReadErrReportsAReadFailureThatOutlastsTheStaleBound); the
// consumer did not read past it in time, whatever the stream check after the timeout answered
// except a replaced bucket (TestAReadsWaitPastItsBarrierIsBoundedAndReported,
// TestReadErrCountsATimedOutWaitWhoseStreamCheckFails); or, once the consumer was past it, the key
// list or a leader read of what the read did not deliver failed (finishSettle, verifyUnmarked;
// TestReadErrCountsAReadWhoseKeyListFailsAfterTheBarrier,
// TestReadErrCountsAReadWhoseLeaderReadFailsAfterTheBarrier). A read of a watcher whose holder
// writes no key of its bucket writes no barrier, and fails here only when its key list or a leader
// read after its scan failed (settleWithoutBarrier, verifyStored), with the same line and the same
// count. A read that may still complete removes nothing, is read again after the run's next wait
// and adds to the run ReadErr reports (readAgainUnverified), logged at WARN; one that may not
// (completeRead) ends as any such read does, and adds nothing
// (TestReadErrCountsNoFailureOfAReadTheConnectionDroppedUnder). Readiness is released either way.
func (w *Watcher) settleFailed(generation uint64, read Read, since time.Time, err error) {
	w.endSettle(generation)
	w.mu.RLock()
	completes := w.completes(generation)
	w.mu.RUnlock()
	if completes {
		w.logger().Warn(w.name+" read could not read its bucket past a barrier; it removes nothing and is read again",
			slog.String("bucket", w.bucket), slog.String("error", err.Error()))
		w.readAgainUnverified(generation, since, err)
	} else {
		w.completeRead(generation, read)
	}
	if w.current(generation) {
		w.signalReady()
	}
}

// settleReplaced ends generation's wait past its barrier, whose bucket the stream check found
// deleted, or deleted and created again (confirmStream, which stopped the copy following and arms
// the read of the new bucket): the read completes nothing, as completeRead's own check of a
// replaced stream leaves it, and readiness is released.
func (w *Watcher) settleReplaced(generation uint64) {
	w.endSettle(generation)
	if w.current(generation) {
		w.signalReady()
	}
}

// endSettle disarms generation's bound on its wait past the barrier and clears the wait's start.
func (w *Watcher) endSettle(generation uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation {
		w.clearIdleArm()
		w.clearSettleLocked()
	}
}

// clearSettleLocked clears the current read's wait past its barrier: its start, which ReadErr
// measures from while no failed read has begun a run, and its bound's deadline. A wait ends when
// its read does (endSettle), and also when its generation ends without it: a new watch replaces it
// (watch), its watcher ends on its own (closed), or the watcher stops (Stop). Callers hold mu.
func (w *Watcher) clearSettleLocked() {
	w.settleSince = time.Time{}
	w.settleDeadline = time.Time{}
}
