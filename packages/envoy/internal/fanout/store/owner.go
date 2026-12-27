package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Owner is a partition's active owner: the term whose owner key is active with every fence it
// holds. Three locks keep its state, taken in this order. writes serializes every write that the
// owner key's revision conditions or that changes the revision: a state batch, the purge of its
// nonce keys, a fence refresh and every write of the owner key. fences guards the owner key's
// record and revision: a write that changes a fence or the revision holds it alone until that write
// lands or the owner stops, and each reader of a fence holds it shared, a copy among them, so a copy
// waits for a fence write and never for a state batch. mu guards the progress and every other field
// in memory, and is never held across the network. Its liveness renewal runs beside them and waits
// for none of them (Run). A state batch that fails where a read finds the owner key moved, and a
// fence write it cannot make, stop it for good (StopError); a replica that is to own the partition
// again acquires it at a new term. An owner whose owner key is in the phase damaged, by its own
// stop at a skipped sequence (stopAtDamage) or as its takeover found it, holds the slot so, storing
// nothing, until the damage ends and it writes the key active (HoldDamaged).
//
// Advance and Hold take the partition's progress in memory and wait for no write; Checkpoint
// commits it, the progress over more keys than one batch takes split over batches that land in
// order with the checkpoint in the last (maxBatchMessages). The checkpoint moves only at a batch
// that landed, and only then does the owner acknowledge what it covers and purge the nonce keys it
// settled.
type Owner struct {
	cfg   Config
	h     handles
	clock clock.Clock
	log   *slog.Logger
	term  uint64
	// ctx ends when the owner stops, with its StopError as its cause.
	ctx    context.Context
	cancel context.CancelCauseFunc

	writes sync.Mutex
	fences sync.RWMutex
	mu     sync.Mutex
	// record and revision are the owner key's value and the revision it is stored at.
	record   listenerwire.FanoutOwner
	revision uint64
	// stopped is the owner's StopError once it stopped, nil before: set under mu (stopLocked), and
	// read without it (Err), so a renewal and a reader learn of the stop while a write is under way.
	stopped atomic.Pointer[StopError]
	// damaged is the damage the owner key records while it is in the phase damaged, nil while it
	// is active: set with the record under fences, and read without it (HoldDamaged).
	damaged atomic.Pointer[DamagedError]
	// accepted is the source sequence of the last checkpoint a batch of this owner committed, 0
	// before the first, and acceptedStream the identity of ENVOY_NOTIFICATIONS it is a sequence of.
	accepted            uint64
	acceptedStream      string
	committedCheckpoint []byte
	pending             []*progress
	unconfirmed         map[string]bool
	held                []heldSource
	floors              map[string]floor
	// unknown is each field of the checkpoint the owner's next checkpoint replaces that this release
	// does not know, which every checkpoint the owner writes carries on unchanged, as
	// listenerwire.FanoutCheckpoint asks of a writer: the checkpoint its acquisition read, or the one
	// a restore of envoy_fanout put back (Rewind), and so the one it last committed.
	unknown listenerwire.FanoutUnknown
	// notifications is ENVOY_NOTIFICATIONS' chain of recovery records as the owner's copy writer
	// or the router last read it (ObserveNotifications), the zero chain before: its identity is the
	// stream the deliveries come from, and its records map a checkpoint across a restore.
	notifications listenerwire.RecoveryChain
	// nonces are the partition's nonce keys, by the copy or marker id each re-stores (nonce.go):
	// those its activation read, and those it recorded since.
	nonces    map[string]recordedNonce
	stateRead *takeoverRead
	// commits are the state batches the owner committed within the last second, liveNonces the
	// most keys nonces held at once, and markers the nonce keys' purge markers it stored within
	// the last nonceMarkerTTL, each by its clock (Peaks).
	commits    recent
	liveNonces atomic.Int64
	markers    recent
	// mailboxes is ENVOY_MAILBOXES' identity the owner's fence deletes there are sent under: its
	// contender's opening read's, or the one its copy writer took at a recovery in place, after
	// both fences were found the owner's (CopyWriter.RecoverInPlace).
	mailboxes string
	// owed is the mailbox-fence version the owner's takeover or its last refresh replaced while its
	// delete is owed (deleteOwed), and nil after.
	owed *owedDelete
	// cleanupMu is held by a refresh from its start to the end of its delete of the version it
	// replaced, and by the cleanup (CleanUpFence), so a refresh begins only once every delete of a
	// replaced version has ended and a mailbox fence never holds a third version; and by the write
	// that clears the phase damaged, which takes it only while neither holds it (clearDamage).
	cleanupMu sync.Mutex
	// missed is the skipped sequence of ENVOY_NOTIFICATIONS that a gap read last found neither
	// readable nor gone, 0 once a read decides it, and missedFirst when a read first missed it, by
	// the owner's clock (ReadSkipped).
	missed      uint64
	missedFirst time.Time

	head        *pointHead
	pointMinute int64
	pointed     bool

	retirementMu         sync.Mutex
	retirements          map[retirementKey]keptRetirement
	resolveRetirementsAt time.Time
}

// owedDelete is the mailbox-fence version at replaced that a takeover's store at stored replaced.
type owedDelete struct{ replaced, stored uint64 }

// progress is the checkpoint and state the next batch writes: the checkpoint encoded, its source
// sequence and the identity it is a sequence of, and the state keys.
type progress struct {
	checkpoint   []byte
	sourceSeq    uint64
	sourceStream string
	state        map[string][]byte
	head         *pointHead
	sealed       bool
	advanced     bool
}

// Delivery is one delivery of a partition's durable as its owner holds it: Ack acknowledges it,
// and Nak, nil for none, hands it back to the durable to deliver again at once. The durables take
// acknowledgements cumulatively (AckAllPolicy), so the owner acknowledges its deliveries in the
// order it holds them and never one after a delivery it still holds.
type Delivery struct {
	Ack, Nak func() error
}

// heldSource is a source the owner pulled and processed, held until its checkpoint is accepted.
type heldSource struct {
	seq      uint64
	delivery Delivery
}

func newOwner(cfg Config, h handles, record listenerwire.FanoutOwner, revision uint64, nonces map[string]recordedNonce) *Owner {
	ctx, cancel := context.WithCancelCause(context.Background())
	o := &Owner{
		cfg:         cfg,
		h:           h,
		clock:       cmp.Or[clock.Clock](cfg.Clock, clock.Real()),
		log:         logger(cfg),
		term:        record.Term,
		ctx:         ctx,
		cancel:      cancel,
		record:      record,
		revision:    revision,
		nonces:      nonces,
		unconfirmed: map[string]bool{},
	}
	if d := record.Damaged; d != nil {
		o.damaged.Store(&DamagedError{Stream: string(d.Stream), StreamID: d.StreamID, Seq: d.Seq})
	}
	return o
}

// Term is the owner's term.
func (o *Owner) Term() uint64 { return o.term }

// Context ends when the owner stops, with its StopError as its cause. The owner's arm pulls under
// it, so a stop ends every pull it has outstanding.
func (o *Owner) Context() context.Context { return o.ctx }

// Err is the owner's StopError once it stopped, and nil before. It takes no lock, so it never waits
// for a write.
func (o *Owner) Err() error {
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	return nil
}

// CopyFence is the owner's copy fence, which its control records name: each a retirement request,
// authority or pass record conditional on the fence's subject holding Seq last. It waits for a
// fence write under way, and for no state batch.
func (o *Owner) CopyFence() Fence {
	o.fences.RLock()
	defer o.fences.RUnlock()
	return o.copyFenceLocked()
}

// MailboxFence is the owner's mailbox fence, which its copies and markers name: each conditional on
// the fence's subject holding Seq last. A refresh moves Seq; a copy the stream refused under the
// sequence before it is written again under this one. It waits for a fence write under way, until
// it lands or the owner stops, and for no state batch.
func (o *Owner) MailboxFence() Fence {
	o.fences.RLock()
	defer o.fences.RUnlock()
	return o.mailboxFenceLocked()
}

func (o *Owner) mailboxFenceLocked() Fence {
	f := mailboxFenceOf(o.cfg.Partition)
	f.Seq = o.record.MailboxFenceSeq
	return f
}

// ControlFence is partition 0's owner's control fence, which its pass copies name: each
// conditional on the fence's subject holding Seq last. Another partition's owner holds none: a
// Fence with no subject. It waits for a fence write under way, and for no state batch.
func (o *Owner) ControlFence() Fence {
	o.fences.RLock()
	defer o.fences.RUnlock()
	f := controlFenceOf(o.cfg.Partition)
	if f.Subject != "" && o.record.ControlFenceSeq != nil {
		f.Seq = *o.record.ControlFenceSeq
	}
	return f
}

// stopLocked stops the owner for cause, with err what failed, once: it drops its pending progress,
// hands back every delivery it holds (releaseLocked), acknowledging none, and ends its context. It
// answers the owner's StopError.
func (o *Owner) stopLocked(cause, err error) error {
	if o.stopped.Load() == nil {
		stop := &StopError{Partition: o.cfg.Partition, Term: o.term, Cause: cause, Err: err}
		o.stopped.Store(stop)
		o.pending = nil
		o.releaseLocked()
		o.cancel(stop)
	}
	return o.stopped.Load()
}

// Release hands back every delivery the owner holds, with no acknowledgement, so the partition's
// next owner receives each at once rather than after its durable's acknowledgement wait: what an
// owner does once it has drained, and at its stop (stopLocked).
func (o *Owner) Release() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.releaseLocked()
}

func (o *Owner) releaseLocked() {
	for _, source := range o.held {
		if source.delivery.Nak == nil {
			continue
		}
		if err := source.delivery.Nak(); err != nil {
			o.log.Warn("a held delivery could not be handed back; the durable delivers it again after its acknowledgement wait",
				"partition", o.cfg.Partition, "seq", source.seq, "error", err)
		}
	}
	o.held = nil
}

// stop stops the owner for cause, with err what failed (stopLocked), and answers its StopError.
func (o *Owner) stop(cause, err error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stopLocked(cause, err)
}

// Abandon stops the owner where its arm's loop ended with err, an error that stopped nothing: an
// owner renews its liveness only while a loop runs its partition, so another replica takes the
// partition once the key ages out. It answers the owner's StopError.
func (o *Owner) Abandon(err error) error { return o.stop(ErrAbandoned, err) }

// maxBatchMessages is the most messages one state batch carries, the checkpoint among them:
// nats-server's default limit of an atomic batch (streamMaxAtomicBatchSize, 1000 in v2.15.1).
const maxBatchMessages = 1000

// Advance records the owner's progress in memory: checkpoint, the partition's checkpoint as of the
// last source every copy of which is stored, and state, the keys of envoy_fanout that progress
// changed, each with its new value, a context's state (context.<partition>.<sid>.<ctx>), a project's
// authority (authority.<partition>.<project>) or the wakes owed to a session (WakeKey), never the
// owner key nor a checkpoint. The next state batch writes them all, with the checkpoint, in one
// batch; a later Advance of a key replaces its value there. A nil value purges a context or wake
// key in that batch, conditional on the owner key as every message of the batch is; no other key
// takes one. A checkpoint never goes
// back: under the identity of ENVOY_NOTIFICATIONS the owner's last checkpoint names, never below
// its sequence; under another identity, never below that sequence mapped through the stream's
// chain of recovery records (ObserveNotifications), at the lower of it and each restored_through
// on the way, and not at all under an identity the chain does not link the last one to. An owner
// that recovered the partition's checkpoint advances to it before its first source, so its first
// batch accepts it as its own and acknowledges the sources at or below it that the partition's
// durable delivers again. Where adding state would carry the pending batch past the largest
// atomic batch a stream takes, or a commit has taken that batch already, the progress starts a
// batch of its own after it, which lands after it: the batch before keeps the checkpoint that
// came with its own state. Advance waits for no write. The checkpoint carries the fields this
// release does not know of the one it replaces (unknown), whatever checkpoint's Unknown holds.
// Its head (Recovery points in the package comment) becomes the partition's recovery point only
// once that checkpoint commits. A repair after a recovery in place (CommitRepair) advances its last
// batch through the same checks.
func (o *Owner) Advance(_ context.Context, checkpoint listenerwire.FanoutCheckpoint, state map[string][]byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, err := o.advanceLocked(checkpoint, state)
	return err
}

// advanceLocked is Advance under mu, which its caller holds, and answers the pending batch that
// takes the progress.
func (o *Owner) advanceLocked(checkpoint listenerwire.FanoutCheckpoint, state map[string][]byte) (*progress, error) {
	if err := o.checkAdvanceLocked(checkpoint, state); err != nil {
		return nil, err
	}
	if len(state)+1 > maxBatchMessages {
		return nil, fmt.Errorf("store: partition %d's progress changes %d keys, past the %d one state batch takes beside its checkpoint", o.cfg.Partition, len(state), maxBatchMessages-1)
	}
	checkpoint.Unknown = o.unknown
	encoded, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		return nil, err
	}
	var last *progress
	if n := len(o.pending); n > 0 && !o.pending[n-1].sealed {
		last = o.pending[n-1]
		keys := len(last.state)
		for key := range state {
			if _, ok := last.state[key]; !ok {
				keys++
			}
		}
		if keys+1 > maxBatchMessages {
			last.sealed, last = true, nil
		}
	}
	if last == nil {
		last = &progress{state: map[string][]byte{}}
		o.pending = append(o.pending, last)
	}
	last.checkpoint, last.sourceSeq, last.sourceStream = encoded, checkpoint.SourceSeq, checkpoint.SourceStreamID
	last.advanced = true
	last.head = nil
	if head, ok := headOf(checkpoint); ok && o.cfg.Partition != listenerwire.RouterSlot {
		last.head = &head
	}
	maps.Copy(last.state, state)
	return last, nil
}

// checkAdvanceLocked refuses the progress Advance refuses but for its size: a stopped owner, a
// checkpoint that goes back or names an identity no recovery record links, and a key a state
// batch may not write or purge. Its caller holds mu.
func (o *Owner) checkAdvanceLocked(checkpoint listenerwire.FanoutCheckpoint, state map[string][]byte) error {
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	floor, from := o.accepted, o.acceptedStream
	if n := len(o.pending); n > 0 {
		floor, from = o.pending[n-1].sourceSeq, o.pending[n-1].sourceStream
	}
	if from != "" && checkpoint.SourceStreamID != from {
		mapped, linked := o.notifications.Map(from, floor)
		if !linked || checkpoint.SourceStreamID != o.notifications.Identity {
			return fmt.Errorf("store: partition %d's checkpoint names %s, to which no recovery record of %s links %s", o.cfg.Partition, checkpoint.SourceStreamID, o.notifications.Stream, from)
		}
		floor = mapped
	}
	if checkpoint.SourceSeq < floor {
		return fmt.Errorf("store: partition %d's checkpoint goes back from %d to %d", o.cfg.Partition, floor, checkpoint.SourceSeq)
	}
	for key, value := range state {
		if err := o.checkStateKey(key); err != nil {
			return err
		}
		if value == nil && !strings.HasPrefix(key, ContextPrefix(o.cfg.Partition)) && !strings.HasPrefix(key, WakePrefix(o.cfg.Partition)) {
			return fmt.Errorf("store: a state batch purges only a context or wake key of partition %d, not %q", o.cfg.Partition, key)
		}
	}
	return nil
}

// checkStateKey refuses key unless a state batch may write it: a key of envoy_fanout that is not
// the owner key, which only the owner's compare-and-set writes, nor a checkpoint, which the batch
// writes itself, nor a nonce key, which only the copy writer's re-store creates (nonce.go), nor a
// recovery point, which the owner writes from its checkpoint.
func (o *Owner) checkStateKey(key string) error {
	switch {
	case !validKey(key):
		return fmt.Errorf("store: %q is no key of %s", key, stateStream)
	case strings.HasPrefix(key, "owner."), strings.HasPrefix(key, "checkpoint."), strings.HasPrefix(key, "nonce."), strings.HasPrefix(key, "point."):
		return fmt.Errorf("store: a state batch writes no owner key, checkpoint, nonce key nor recovery point, not %q", key)
	}
	return nil
}

// validKey reports whether key is a key nats.go's KV takes: tokens of letters, digits and -/_=,
// joined by single dots.
func validKey(key string) bool {
	if key == "" || strings.HasPrefix(key, ".") || strings.HasSuffix(key, ".") || strings.Contains(key, "..") {
		return false
	}
	return !strings.ContainsFunc(key, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-/_=.", r))
	})
}

// Hold holds d, the delivery of the source at seq of ENVOY_NOTIFICATIONS, which the owner's arm
// pulled and processed, a source with no recipients among them, until a state batch the owner
// commits carries a checkpoint at or past it, and acknowledges it then; it acknowledges it at once
// where the accepted checkpoint covers it already (covers), a delivery again of such a source, and
// the owner holds no earlier delivery, and answers its error. The owner acknowledges no source above
// its accepted checkpoint, and no delivery after one it holds, since an acknowledgement covers
// every delivery before it, so a source a new owner must process again stays on the partition's
// durable. A stopped owner holds nothing and acknowledges nothing: Hold answers its stop.
func (o *Owner) Hold(seq uint64, d Delivery) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	if len(o.held) == 0 && o.coversLocked(seq) {
		return d.Ack()
	}
	o.held = append(o.held, heldSource{seq: seq, delivery: d})
	return nil
}

// coversLocked reports whether the accepted checkpoint covers seq, a sequence of the stream the
// partition's deliveries come from, ENVOY_NOTIFICATIONS under its identity the copy writer last
// read: at or below the checkpoint, and under that identity. After a restore of the stream the
// checkpoint of the identity before covers no delivery, since the restored stream stores new
// sources at the sequences above its restored_through. An owner with no copy writer knows no
// identity, and takes the sequence alone.
func (o *Owner) coversLocked(seq uint64) bool {
	return seq <= o.accepted && (o.notifications.Identity == "" || o.acceptedStream == o.notifications.Identity)
}

// ObserveNotifications takes chain as ENVOY_NOTIFICATIONS' chain of recovery records, which the
// owner's copy writer or the router read: the identity its deliveries come from and the records
// Advance maps a checkpoint through. Where chain names another identity than the one before, a
// restore replaced the stream and the deliveries the owner holds are the replaced stream's: no
// checkpoint under the new identity covers one, and the first of them would keep every delivery
// held behind it unacknowledged. The owner drops them with neither acknowledgement nor negative
// one, since either reaches the restored stream's durable as one of its own deliveries at that
// sequence: an acknowledgement acknowledges its sources through it, and a negative one delivers
// again a source the owner may hold already.
func (o *Owner) ObserveNotifications(chain listenerwire.RecoveryChain) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notifications.Identity != "" && chain.Identity != o.notifications.Identity {
		o.held = nil
	}
	o.notifications = chain
}

// Checkpoint commits the pending progress, each pending batch in the order Advance made them, and
// waits for each to land; after each it acknowledges the held sources the committed checkpoint
// covers, in the order held, up to the first it does not cover. With no pending progress it writes
// only the partition's recovery point where one is due, alone in a batch of its own (Recovery
// points in the package comment). Each batch is one NATS atomic batch on envoy_fanout's stream
// (commitBatch): the changed state keys, in ascending order, the recovery point where one is due
// and fits, then the checkpoint, each message conditional on the owner key's last sequence being
// the owner's revision, so the stream commits all of it only while the owner key is the owner's,
// and none of it otherwise (commitOwnedLocked). A batch that fails stops the owner
// (ErrStateWriteRefused) only where a read of the owner key finds another writer's record there;
// while the key holds the owner's revision, or where the read cannot decide, it answers
// ErrWriteUnavailable, stops nothing, acknowledges nothing past the last committed checkpoint and
// leaves the progress pending. One the replica's clock skew holds (ClockSkew.Held) is not sent,
// stops nothing, and leaves the progress pending too. After each batch it purges each nonce key
// whose source the committed checkpoint has settled (purgeSettledNoncesLocked). It waits for a
// commit Run has under way, so one batch is in flight at a time.
func (o *Owner) Checkpoint(ctx context.Context) error {
	o.writes.Lock()
	defer o.writes.Unlock()
	return o.checkpointLocked(ctx)
}

func (o *Owner) checkpointLocked(ctx context.Context) error {
	for {
		batch, entries, pointAt, err := o.nextBatch()
		if err != nil {
			return err
		}
		if batch == nil {
			return o.storePointLocked(ctx)
		}
		if err := o.commitOwnedLocked(ctx, "commit the checkpoint", entries); err != nil {
			return err
		}
		accepted := o.land(batch, pointAt)
		if err := o.purgeSettledNoncesLocked(ctx); errors.Is(err, ErrWriteUnavailable) {
			o.log.Warn("the owner could not purge the nonce keys its checkpoint settled; its next commit purges them",
				"partition", o.cfg.Partition, "term", o.term, "checkpoint", accepted, "error", err)
		} else if err != nil {
			return err
		}
	}
}

// PutReadiness commits partition zero's readiness body with its pending checkpoint, or its last
// committed checkpoint when idle, under the owner's revision.
func (o *Owner) PutReadiness(ctx context.Context, body []byte) error {
	if o.cfg.Partition != 0 {
		return errors.New("store: only partition zero puts readiness")
	}
	o.writes.Lock()
	defer o.writes.Unlock()
	batch, created, err := o.queueReadiness(body)
	if err != nil {
		return err
	}
	if err := o.checkpointLocked(ctx); err != nil {
		o.mu.Lock()
		delete(batch.state, "readiness")
		if created && !batch.advanced && len(batch.state) == 0 {
			if i := slices.Index(o.pending, batch); i >= 0 {
				o.pending = slices.Delete(o.pending, i, i+1)
			}
		}
		o.mu.Unlock()
		return err
	}
	return nil
}

func (o *Owner) queueReadiness(body []byte) (*progress, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return nil, false, stop
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return nil, false, err
	}
	var batch *progress
	if n := len(o.pending); n > 0 {
		last := o.pending[n-1]
		if !last.sealed && len(last.state)+2 <= maxBatchMessages {
			batch = last
		} else {
			batch = &progress{
				checkpoint: last.checkpoint, sourceSeq: last.sourceSeq, sourceStream: last.sourceStream,
				state: make(map[string][]byte), head: last.head,
			}
		}
	} else {
		if len(o.committedCheckpoint) == 0 {
			return nil, false, errors.New("store: readiness has no committed checkpoint to carry")
		}
		batch = &progress{
			checkpoint: o.committedCheckpoint, sourceSeq: o.accepted, sourceStream: o.acceptedStream,
			state: make(map[string][]byte), head: o.head,
		}
	}
	created := len(o.pending) == 0 || o.pending[len(o.pending)-1] != batch
	if created {
		o.pending = append(o.pending, batch)
	}
	batch.state["readiness"] = body
	return batch, created, nil
}

func (o *Owner) nextBatch() (*progress, []batchEntry, time.Time, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return nil, nil, time.Time{}, stop
	}
	if len(o.pending) == 0 {
		return nil, nil, time.Time{}, nil
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return nil, nil, time.Time{}, err
	}
	batch := o.pending[0]
	batch.sealed = true
	entries := make([]batchEntry, 0, len(batch.state)+2)
	for _, key := range slices.Sorted(maps.Keys(batch.state)) {
		entry, err := o.stateEntryLocked(key, batch.state[key])
		if err != nil {
			return nil, nil, time.Time{}, err
		}
		entries = append(entries, entry)
	}
	var pointAt time.Time
	now := o.clock.Now()
	if point, due := o.pointLocked(batch.head, now); due && len(entries)+2 <= maxBatchMessages {
		entries = append(entries, point)
		pointAt = now
	}
	entries = append(entries, batchEntry{key: listenerwire.CheckpointKey(o.cfg.Partition), value: batch.checkpoint})
	return batch, entries, pointAt, nil
}

// stateEntryLocked is key's message in a state batch that writes value: a purge marker with its
// key kind's TTL for a nil value, and otherwise value with the visibility floor the owner stored
// for the key on it (AuthorityWriter.storeFloors). Its caller holds mu.
func (o *Owner) stateEntryLocked(key string, value []byte) (batchEntry, error) {
	if value == nil {
		ttl := nonceMarkerTTL
		if strings.HasPrefix(key, WakePrefix(o.cfg.Partition)) {
			ttl = wakeMarkerTTL
		}
		return batchEntry{key: key, purgeTTL: ttl}, nil
	}
	if f, ok := o.floors[key]; ok {
		carried, err := f.carriedBy(value)
		if err != nil {
			return batchEntry{}, fmt.Errorf("store: partition %d's state batch: %s: %w", o.cfg.Partition, key, err)
		}
		value = carried
	}
	return batchEntry{key: key, value: value}, nil
}

func (o *Owner) land(batch *progress, pointAt time.Time) uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped.Load() != nil || len(o.pending) == 0 || o.pending[0] != batch {
		return o.accepted
	}
	o.pending = slices.Delete(o.pending, 0, 1)
	o.accepted, o.acceptedStream = batch.sourceSeq, batch.sourceStream
	if !pointAt.IsZero() {
		o.notePointLocked(pointAt)
	}
	if batch.head != nil {
		o.head = batch.head
	}
	o.committedCheckpoint = batch.checkpoint
	o.commits.add(o.clock.Now(), time.Second, 1)
	covered := 0
	for covered < len(o.held) && o.coversLocked(o.held[covered].seq) {
		if err := o.held[covered].delivery.Ack(); err != nil {
			o.log.Warn("a source the accepted checkpoint covers stays unacknowledged until it is delivered again",
				"partition", o.cfg.Partition, "seq", o.held[covered].seq, "checkpoint", o.accepted, "error", err)
		}
		covered++
	}
	o.held = slices.Delete(o.held, 0, covered)
	return o.accepted
}

// commitOwnedLocked commits entries as one state batch conditional on the owner key's revision
// (commitBatch). No failure of the batch proves that another writer moved the key: a wrong last
// sequence (JetStream 10071 or 10164) no server version tells apart from a fault, and a batch with
// no answer, which a writer hold that ends the connection leaves, may have landed. So on any
// failure the owner reads the key at envoy_fanout's leader through the guard
// (bus.ReadSubjectMessage) before it acts: another revision or value there, or none, stops the
// owner (ErrStateWriteRefused); the owner's own sends the batch again, maxAttempts batches in all,
// and past them, or where the read cannot decide, the batch answers ErrWriteUnavailable with the
// owner running. what names the batch in its errors.
func (o *Owner) commitOwnedLocked(ctx context.Context, what string, entries []batchEntry) error {
	subject := stateSubject(OwnerKey(o.cfg.Partition))
	for attempt := 1; ; attempt++ {
		if err := o.h.mayServe(ctx); err != nil {
			return err
		}
		err := commitBatch(ctx, o.h, subject, o.revision, entries)
		if err == nil {
			return nil
		}
		read, readErr := readGuarded(ctx, o.h.api, stateStream, subject)
		switch {
		case errors.Is(readErr, bus.ErrUnreadableSubject):
			return fmt.Errorf("store: %s: %w: the batch failed: %w, and %w", what, ErrWriteUnavailable, err, keyUnavailable(o.log, stateStream, OwnerKey(o.cfg.Partition), readErr))
		case readErr != nil:
			return fmt.Errorf("store: %s: %w: the batch failed: %w, and the owner key's read failed: %w", what, ErrWriteUnavailable, err, readErr)
		case !o.holdsOwnerKeyLocked(read):
			return o.stop(ErrStateWriteRefused, fmt.Errorf("%s: the owner key moved past revision %d: %w: %w", what, o.revision, ErrSuperseded, err))
		case attempt == maxAttempts:
			return fmt.Errorf("store: %s: %w: %d batches failed while the owner key held the owner's revision %d, the last with: %w", what, ErrWriteUnavailable, maxAttempts, o.revision, err)
		}
	}
}

// holdsOwnerKeyLocked reports whether read, the owner key read at envoy_fanout's leader, is the
// owner's own record at its revision.
func (o *Owner) holdsOwnerKeyLocked(read bus.SubjectMessageRead) bool {
	if !read.Read.Listed || read.Read.Marker || read.Read.Seq != o.revision {
		return false
	}
	held, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](read.Message.Data)
	return err == nil && held.Term == o.term && held.Holder == o.cfg.Holder
}

// Peaks are the most an owner wrote to envoy_fanout at once since its activation.
type Peaks struct {
	// CommitsPerSecond is the most state batches, each carrying a checkpoint, that the owner
	// committed within one second of its clock.
	CommitsPerSecond int
	// LiveNonces is the most of the partition's nonce keys that held a value at once: those the
	// owner's activation read and those it created or found created since, each until it purged
	// the key.
	LiveNonces int
	// NonceMarkers is the most purge markers of the partition's nonce keys, one for each key the
	// owner purged, that it had stored less than nonceMarkerTTL before, by its clock, as it stored
	// more: the markers whose TTL had not lapsed, which the bucket holds until its TTL removes
	// each. A marker a former owner stored, and one the stream removes past its TTL, is not counted.
	NonceMarkers int
}

// Peaks are the most the owner wrote to envoy_fanout at once since its activation.
func (o *Owner) Peaks() Peaks {
	return Peaks{
		CommitsPerSecond: int(o.commits.most.Load()),
		LiveNonces:       int(o.liveNonces.Load()),
		NonceMarkers:     int(o.markers.most.Load()),
	}
}

// recent are an owner's writes of one kind within the last span of its clock, and the most there
// were at once. Its writer holds the owner's lock; most is read without it.
type recent struct {
	writes []recentWrite
	held   int
	most   atomic.Int64
}

// recentWrite is n writes the owner made at at.
type recentWrite struct {
	at time.Time
	n  int
}

// add takes n writes made at now into r, once those made span or more before now have left it.
func (r *recent) add(now time.Time, span time.Duration, n int) {
	gone := 0
	for gone < len(r.writes) && now.Sub(r.writes[gone].at) >= span {
		r.held -= r.writes[gone].n
		gone++
	}
	r.writes = append(r.writes[gone:], recentWrite{at: now, n: n})
	r.held += n
	if int64(r.held) > r.most.Load() {
		r.most.Store(int64(r.held))
	}
}

// RefreshFences stores a new version of each fence the owner holds, the copy fence, then the
// mailbox fence and then partition 0's control fence, through the protocol that installed them. It
// begins only once any delete of a replaced mailbox-fence version under way has ended (cleanupMu).
// It confirms first that the owner key is still at the owner's revision, by writing the owner's
// record again at that revision, which the key's leader alone judges; installs each fence as a
// contender does (install), the copy and control fences deleting no version and the mailbox fence
// deleting every older version before it stores, the one the owner's takeover replaced among them
// where its cleanup has not deleted it (CleanUpFence); records every new sequence in the owner key;
// and then deletes the mailbox-fence version it replaced, attempt after attempt until it is gone
// (deleteOwed), so the fence holds one version before the next refresh. The same call repairs a
// copy or mailbox fence whose versions are gone, or whose current version is a former owner's late
// install; partition 0's control fence it refreshes only while it holds the owner's own version,
// and stops the owner restored (ErrRestored) where it does not, as after a restore of ENVOY_CONTROL
// from before that version, writing no fence. A store its stream refuses for room waits and is
// made again (installLocked), and the owner goes on writing under the versions it holds meanwhile.
// A fence store or read whose outcome is unknown, one with no answer, one nats.go refused while it
// reconnects or lost with its connection, or one no stream answered, is no refusal (R8): the owner
// lets its writes go, waits a retry interval and reads the fence at its leader, then goes on where
// it holds the owner's new version, stores again under the same condition where it holds the
// version the owner held, and stops superseded where it holds another holder's; only the owner's
// stop or ctx ends that wait. Any other write it cannot make stops the owner (ErrFenceWriteFailed);
// a fence that holds a higher term's version, or an owner key that moved, stops it superseded; and
// ENVOY_MAILBOXES under another identity than the owner's (Owner.mailboxes), which a delete of a
// mailbox-fence version reads first, stops it restored (ErrRestored). While the replica's clock
// skew holds its writes (ClockSkew.Held) it writes nothing and stops nothing, and answers the hold.
func (o *Owner) RefreshFences(ctx context.Context) error {
	o.cleanupMu.Lock()
	defer o.cleanupMu.Unlock()
	if err := o.refreshStores(ctx); err != nil {
		return err
	}
	return o.deleteOwed(ctx, true)
}

// refreshStores is RefreshFences' stores and owner-key writes, under writes and fences but while a
// store waits for room.
func (o *Owner) refreshStores(ctx context.Context) error {
	o.writes.Lock()
	defer o.writes.Unlock()
	o.fences.Lock()
	defer o.fences.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return err
	}
	if err := o.writeRecordLocked(ctx, o.record); err != nil {
		return o.stop(ErrFenceWriteFailed, fmt.Errorf("confirm the owner revision before a fence write: %w", err))
	}
	if f := o.controlFenceLocked(); f.Subject != "" {
		current, err := o.readFenceLocked(ctx, f)
		if err != nil {
			if stop := o.stopped.Load(); stop != nil {
				return stop
			}
			return o.stop(ErrFenceWriteFailed, fmt.Errorf("read %s before its refresh: %w", f.Subject, err))
		}
		if current == nil || current.seq != f.Seq || current.fence.Term != o.term || current.fence.Holder != o.cfg.Holder {
			return o.stop(ErrRestored, fmt.Errorf("%s no longer holds the owner's version at %d before its refresh", f.Subject, f.Seq))
		}
	}
	var deletes deleteBudget
	var owed *owedDelete
	for _, fence := range []struct {
		f   Fence
		set func(record *listenerwire.FanoutOwner, seq uint64)
	}{
		{o.copyFenceLocked(), func(record *listenerwire.FanoutOwner, seq uint64) { record.CopyFenceSeq = seq }},
		{o.mailboxFenceLocked(), func(record *listenerwire.FanoutOwner, seq uint64) { record.MailboxFenceSeq = seq }},
		{o.controlFenceLocked(), func(record *listenerwire.FanoutOwner, seq uint64) { record.ControlFenceSeq = &seq }},
	} {
		if fence.f.Subject == "" {
			continue
		}
		version := listenerwire.FanoutFence{Term: o.term, Holder: o.cfg.Holder, Phase: o.record.Phase}
		seq, replaced, err := o.installLocked(ctx, fence.f, version, &deletes)
		switch {
		case o.stopped.Load() != nil:
			return o.stopped.Load()
		case errors.Is(err, ErrRestored):
			return o.stop(ErrRestored, fmt.Errorf("refresh %s: %w", fence.f.Subject, err))
		case err != nil:
			return o.stop(ErrFenceWriteFailed, fmt.Errorf("refresh %s: %w", fence.f.Subject, err))
		}
		// Every write under the replaced version is refused from here on: the owner's writes take
		// the new sequence at once. Only the fence's own field is set, on the record as it stands
		// now, so a field another write of the owner key set while the install waited for room
		// (installLocked lets writes and fences go) stands.
		record := o.record
		fence.set(&record, seq)
		o.record = record
		if replaced != 0 {
			owed = &owedDelete{replaced: replaced, stored: seq}
		}
	}
	o.mu.Lock()
	o.owed = owed
	o.mu.Unlock()
	if err := o.writeRecordLocked(ctx, o.record); err != nil {
		return o.stop(ErrFenceWriteFailed, fmt.Errorf("record the refreshed fences in the owner key: %w", err))
	}
	return nil
}

// refreshAlertAfter is how long a fence refresh waits for room, or for a record of its fence that
// the stream's leader cannot read, before the owner alerts: a third of the 72 hours after which
// the copy fence's version leaves ENVOY_NOTIFICATIONS by age.
const refreshAlertAfter = 24 * time.Hour

// installLocked installs f's new version (install) under writes and fences, which its caller
// holds. Where the stream refuses the store for room (refusedForRoom), or the fence holds no version
// the read finds and its subject is a record the stream's leader lists and cannot read
// (ErrKeyUnavailable), it reports it, lets writes and fences go, so the owner's copies, state
// batches and other writes go on under the versions it holds, waits retryEvery on the owner's
// clock, takes both again and installs again, until a store lands; it alerts once it has waited
// refreshAlertAfter. A copy or control fence whose subject a read after the wait finds empty
// (readLast), its version having left its stream by age, stops the owner, since every write that
// fence guards is refused, and so does the owner's stop by another cause.
func (o *Owner) installLocked(ctx context.Context, f Fence, version listenerwire.FanoutFence, budget *deleteBudget) (uint64, uint64, error) {
	var since time.Time
	alerted := false
	for {
		seq, replaced, err := install(ctx, o.h, o.log, o.clock, f, o.mailboxIdentity(), version, budget)
		if unknownOutcome(err) && ctx.Err() == nil {
			o.log.Warn("a fence refresh's store drew no answer that decides it; the owner lets its writes go, reads the fence again after a retry interval and stores again only where the fence still holds its version",
				"partition", o.cfg.Partition, "term", o.term, "fence", f.Subject, "stream", f.Stream, "error", err)
			if err := o.waitUnlocked(ctx); err != nil {
				return 0, 0, err
			}
			current, err := o.readFenceLocked(ctx, f)
			switch {
			case err != nil:
				return 0, 0, err
			case current == nil || current.seq == f.Seq:
				continue
			case current.fence.Term == version.Term && current.fence.Holder == version.Holder:
				if f.Stream == native.MailboxStream {
					return current.seq, f.Seq, nil
				}
				return current.seq, 0, nil
			}
			return 0, 0, fmt.Errorf("%s holds %s's version of term %d at %d, not the owner's at %d: %w", f.Subject, current.fence.Holder, current.fence.Term, current.seq, f.Seq, ErrSuperseded)
		}
		room := refusedForRoom(err)
		if !room && !errors.Is(err, ErrKeyUnavailable) {
			return seq, replaced, err
		}
		now := o.clock.Now()
		switch {
		case since.IsZero() && room:
			o.log.Warn("a fence refresh was refused for room; the owner stores it again each retry interval and writes under the version it holds meanwhile",
				"partition", o.cfg.Partition, "term", o.term, "fence", f.Subject, "stream", f.Stream, "error", err)
		case since.IsZero():
			o.log.Warn("a fence refresh found its fence's record listed and unreadable at its stream's leader; the owner stores it again each retry interval and writes under the version it holds meanwhile",
				"partition", o.cfg.Partition, "term", o.term, "fence", f.Subject, "stream", f.Stream, "error", err)
		case !alerted && now.Sub(since) >= refreshAlertAfter && room:
			alerted = true
			o.log.Error("a fence refresh has been refused for room for a day; its stream needs room before the copy fence's version leaves ENVOY_NOTIFICATIONS by age",
				"partition", o.cfg.Partition, "term", o.term, "fence", f.Subject, "stream", f.Stream, "since", since, "error", err)
		case !alerted && now.Sub(since) >= refreshAlertAfter:
			alerted = true
			o.log.Error("a fence refresh has found its fence's record unreadable for a day; its stream's leader needs that record readable before the copy fence's version leaves ENVOY_NOTIFICATIONS by age",
				"partition", o.cfg.Partition, "term", o.term, "fence", f.Subject, "stream", f.Stream, "since", since, "error", err)
		}
		if since.IsZero() {
			since = now
		}
		o.fences.Unlock()
		o.writes.Unlock()
		slept := o.clock.Sleep(ctx, retryEvery)
		o.writes.Lock()
		o.fences.Lock()
		if stop := o.stopped.Load(); stop != nil {
			return 0, 0, stop
		}
		if slept != nil {
			return 0, 0, slept
		}
		if f.Stream != bus.Stream && f.Stream != topology.ControlStream {
			continue
		}
		_, found, err := readLast(ctx, o.h, o.log, f.Stream, f.Subject, f.Subject)
		switch {
		case errors.Is(err, ErrKeyUnavailable), unknownOutcome(err) && ctx.Err() == nil:
		case err != nil:
			return 0, 0, err
		case !found:
			return 0, 0, o.stop(ErrFenceWriteFailed, fmt.Errorf("%s's version left %s by age while its refresh waited", f.Subject, f.Stream))
		}
	}
}

func unknownOutcome(err error) bool {
	return timedOut(err) || storedNothing(err) || errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrNoResponders)
}

func (o *Owner) waitUnlocked(ctx context.Context) error {
	o.fences.Unlock()
	o.writes.Unlock()
	slept := o.clock.Sleep(ctx, retryEvery)
	o.writes.Lock()
	o.fences.Lock()
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	return slept
}

func (o *Owner) readFenceLocked(ctx context.Context, f Fence) (*fenceVersion, error) {
	for {
		current, err := currentVersion(ctx, o.h, o.log, f)
		if !unknownOutcome(err) || ctx.Err() != nil {
			return current, err
		}
		o.log.Warn("a fence refresh's read of its fence drew no answer that decides it; the owner lets its writes go and reads it again after a retry interval",
			"partition", o.cfg.Partition, "term", o.term, "fence", f.Subject, "stream", f.Stream, "error", err)
		if err := o.waitUnlocked(ctx); err != nil {
			return nil, err
		}
	}
}

// jsStreamStoreFailed is JetStream's code for a message a stream did not store
// (JSStreamStoreFailedF), which a stream at its byte limit answers ("maximum bytes exceeded").
const jsStreamStoreFailed = 10077

// refusedForRoom reports whether err is a stream's refusal of a write for room: ENVOY_NOTIFICATIONS
// at its byte limit (bus.ErrStreamFull), or another stream's refusal (bus.ErrStreamRefused) under
// jsStreamStoreFailed.
func refusedForRoom(err error) bool {
	if errors.Is(err, bus.ErrStreamFull) {
		return true
	}
	var refusal *jetstream.APIError
	return errors.Is(err, bus.ErrStreamRefused) && errors.As(err, &refusal) && refusal.ErrorCode == jsStreamStoreFailed
}

// CleanUpFence deletes the mailbox-fence version the owner's takeover replaced
// (Contender.InstallMailboxFence) until it is gone (deleteOwed). The arm calls it once the
// partition's first copy of the term is stored, so the delete's wait never comes before that copy;
// until then the fence holds that version and the owner's. It runs beside the owner's other writes
// but a refresh (cleanupMu): a refresh under way ends first, deleting the version itself, as one
// older than the fence's current version, and the one it replaced too, so the cleanup then finds
// nothing owed; and a refresh begins only once the cleanup has ended. The cleanup never stops the
// owner. It answers nil once no delete is owed, and ctx's error, or the owner's stop, where either
// ends first.
func (o *Owner) CleanUpFence(ctx context.Context) error {
	o.cleanupMu.Lock()
	defer o.cleanupMu.Unlock()
	return o.deleteOwed(ctx, false)
}

// deleteOwed deletes the mailbox-fence version owed (Owner.owed) until it is gone: each attempt
// reads it at ENVOY_MAILBOXES' leader, under the identity the owner's deletes there are sent under
// (Owner.mailboxes), and sends one delete where it is still there (cleanUp); an attempt that fails,
// at a lost answer or at a read that decides nothing among the causes, is reported and made again
// retryEvery later on the owner's clock. A restore found by an attempt stops the owner where
// stopRestored says so (RefreshFences), and is reported and attempted again otherwise. It answers
// nil once nothing is owed, and ctx's error, or the owner's stop, where either ends first. Its
// caller holds cleanupMu.
func (o *Owner) deleteOwed(ctx context.Context, stopRestored bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(o.ctx, cancel)()
	for {
		if stop := o.Err(); stop != nil {
			return stop
		}
		err := o.cleanUp(ctx)
		if err == nil {
			return nil
		}
		if stop := o.Err(); stop != nil {
			return stop
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stopRestored && errors.Is(err, ErrRestored) {
			return o.stop(ErrRestored, fmt.Errorf("delete the mailbox-fence version the refresh replaced: %w", err))
		}
		o.log.Warn("the owner could not delete the mailbox-fence version it replaced; it reads and deletes again",
			"partition", o.cfg.Partition, "term", o.term, "error", err)
		if err := o.clock.Sleep(ctx, retryEvery); err != nil {
			if stop := o.Err(); stop != nil {
				return stop
			}
			return err
		}
	}
}

// cleanUp is one attempt of deleteOwed: it deletes the version owed (deleteReplaced), sending its
// delete once, so the attempt waits DeleteTimeout at most for its answer, and owes it no more once
// it is gone.
func (o *Owner) cleanUp(ctx context.Context) error {
	o.mu.Lock()
	owed, identity := o.owed, o.mailboxes
	o.mu.Unlock()
	if owed == nil {
		return nil
	}
	// A budget already spent to its tolerance fails the attempt at its first lost answer.
	budget := deleteBudget{n: MaxLostDeleteAnswers}
	if err := deleteReplaced(ctx, o.h, mailboxFenceOf(o.cfg.Partition), identity, owed.replaced, owed.stored, &budget); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.owed == owed {
		o.owed = nil
	}
	return nil
}

// checkFences reads every fence the owner holds at its stream's leader and stops the owner
// (ErrRestored) unless each still holds the version the owner recorded, of its term and holder, at
// the sequence its writes name: a restore or a takeover may have replaced any.
func (o *Owner) checkFences(ctx context.Context) error {
	for _, f := range []Fence{o.CopyFence(), o.MailboxFence(), o.ControlFence()} {
		if f.Subject == "" {
			continue
		}
		version, err := currentVersion(ctx, o.h, o.log, f)
		if err != nil {
			return fmt.Errorf("store: read %s after a restore: %w", f.Subject, err)
		}
		if version == nil || version.seq != f.Seq || version.fence.Term != o.term || version.fence.Holder != o.cfg.Holder {
			return o.stop(ErrRestored, fmt.Errorf("%s no longer holds the owner's version at %d after a restore", f.Subject, f.Seq))
		}
	}
	return nil
}

// checkOwnerKey reads the owner key at envoy_fanout's leader by the guard's reader rule (readLast)
// and stops the owner (ErrRestored) unless its last write is still the owner's, at the owner's
// revision: a restore of envoy_fanout can take the key back to a snapshot from before the owner's
// activation, and the owner revision is a fence of its own, so an owner whose revision the key no
// longer holds stores nothing more. A key the leader lists and cannot read stops nothing and
// answers ErrKeyUnavailable.
func (o *Owner) checkOwnerKey(ctx context.Context) error {
	o.fences.RLock()
	revision := o.revision
	o.fences.RUnlock()
	key := OwnerKey(o.cfg.Partition)
	msg, found, err := readLast(ctx, o.h, o.log, stateStream, stateSubject(key), key)
	if err != nil {
		return fmt.Errorf("store: read partition %d's owner key after a restore: %w", o.cfg.Partition, err)
	}
	if !found || msg.Sequence != revision {
		return o.stop(ErrRestored, fmt.Errorf("partition %d's owner key no longer holds the owner's revision %d after a restore", o.cfg.Partition, revision))
	}
	return nil
}

// takeMailboxes takes identity as ENVOY_MAILBOXES' identity the owner's fence deletes there are
// sent under (Owner.mailboxes).
func (o *Owner) takeMailboxes(identity string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.mailboxes = identity
}

func (o *Owner) mailboxIdentity() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.mailboxes
}

// writeRecordLocked writes record to the owner key by compare-and-set on the owner's revision
// (writeOwnerRecord), and takes the revision it is stored at.
func (o *Owner) writeRecordLocked(ctx context.Context, record listenerwire.FanoutOwner) error {
	value, err := listenerwire.EncodeFanout(record)
	if err != nil {
		return err
	}
	revision, err := writeOwnerRecord(ctx, o.h, o.log, o.clock, o.cfg.Partition, value, o.revision)
	if err != nil {
		return err
	}
	o.revision = revision
	return nil
}

func writeOwnerRecord(ctx context.Context, h handles, log *slog.Logger, clk clock.Clock, partition uint32, value []byte, revision uint64) (uint64, error) {
	key := OwnerKey(partition)
	attemptAt := clk.Now()
	var last error
	for attempt := 0; attempt < maxAttempts; {
		if err := h.mayServe(ctx); err != nil {
			return 0, err
		}
		write, cancel := context.WithTimeout(ctx, takeoverRequestWait)
		stored, err := h.state.Update(write, key, value, revision)
		cancel()
		switch {
		case err == nil:
			return stored, nil
		case ctx.Err() != nil:
			return 0, ctx.Err()
		case writeInProcess(err) && clk.Now().Sub(attemptAt) < takeoverRequestWait:
			if err := clk.Sleep(ctx, retryEvery); err != nil {
				return 0, err
			}
			continue
		case !writeInProcess(err) && !timedOut(err) && !errors.Is(err, jetstream.ErrKeyRevisionMismatch):
			return 0, err
		}
		read, readErr := readGuarded(ctx, h.api, stateStream, stateSubject(key))
		switch {
		case errors.Is(readErr, bus.ErrUnreadableSubject):
			return 0, keyUnavailable(log, stateStream, key, readErr)
		case readErr != nil:
			return 0, fmt.Errorf("%w: the write of the owner key at revision %d failed: %w, and the key's read failed: %w", ErrWriteUnavailable, revision, err, readErr)
		case read.Read.Listed && !read.Read.Marker && bytes.Equal(read.Message.Data, value):
			return read.Read.Seq, nil
		case !read.Read.Listed || read.Read.Marker || read.Read.Seq != revision:
			return 0, fmt.Errorf("the owner key moved past revision %d: %w: %w", revision, ErrSuperseded, err)
		}
		last = err
		attempt++
		attemptAt = clk.Now()
	}
	return 0, fmt.Errorf("%w: %d writes of the owner key failed while it held revision %d, the last with: %w", ErrWriteUnavailable, maxAttempts, revision, last)
}

// renewLiveness writes the partition's liveness key, the owner's holder and term, by
// compare-and-set on revision, the revision the owner's last renewal stored, and answers the
// revision the key holds the owner's renewal at, revision where it stored none. So a renewal that
// arrives late, held in the client while its connection was down or slow on its way, is refused
// once anything else wrote the key, and never renews a partition another replica took over. The
// first, at revision 0, takes the key over from whatever its stream's leader holds (takeLiveness).
// A refusal, and a write with no answer within its wait, which may have stored, read the key at
// its stream's leader (readLast): the owner's own holder and term there are its renewal, whose
// revision it takes; anything else, or nothing, the key having aged out, stops the owner
// (ErrLivenessLost), since another replica may be taking the partition over. Any other failure
// renews nothing and answers its error. A stopped owner renews nothing and answers its stop. Each
// request of a renewal, its write and its read at the leader, waits for its answer at most half of
// LivenessEvery on the owner's clock (livenessWait): a write the stream's old leader drops at a
// leader change costs that wait, not nats.go's five seconds, so the read at the leader and the next
// renewal both land within the liveness bucket's age of the last one stored.
func (o *Owner) renewLiveness(ctx context.Context, revision uint64) (uint64, error) {
	if err := o.Err(); err != nil {
		return revision, err
	}
	if err := o.h.mayServe(ctx); err != nil {
		return revision, err
	}
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: o.cfg.Holder, Term: o.term})
	if err != nil {
		return revision, err
	}
	if revision == 0 {
		return o.takeLiveness(ctx, value)
	}
	key := LivenessKey(o.cfg.Partition)
	stored, err := o.updateLiveness(ctx, key, value, revision)
	switch {
	case err == nil:
		return stored, nil
	case !errors.Is(err, jetstream.ErrKeyRevisionMismatch) && !timedOut(err):
		return revision, fmt.Errorf("store: renew %s's liveness at revision %d: %w", slotName(o.cfg.Partition), revision, bus.Reconnecting(err))
	}
	msg, found, readErr := o.readLiveness(ctx, key)
	switch {
	case readErr != nil:
		return revision, fmt.Errorf("store: renew %s's liveness at revision %d: %w; its read at the leader: %w", slotName(o.cfg.Partition), revision, err, readErr)
	case found && o.holdsLiveness(msg):
		return msg.Sequence, nil
	}
	return revision, o.stop(ErrLivenessLost, fmt.Errorf("renew %s's liveness at revision %d: %w", slotName(o.cfg.Partition), revision, err))
}

// takeLiveness makes the owner's first renewal, value: it reads the key at its stream's leader
// (readLast) and writes value by compare-and-set on the sequence of the message it found there, 0
// for none, so it replaces a former owner's renewal, and that owner's next renewal is refused. A
// refusal, or a write with no answer, reads again, and takes the owner's own value there as its
// renewal, maxAttempts writes in all. Each read and write waits for its answer as a renewal's does
// (livenessWait).
func (o *Owner) takeLiveness(ctx context.Context, value []byte) (uint64, error) {
	key := LivenessKey(o.cfg.Partition)
	var moved error
	for range maxAttempts {
		msg, found, err := o.readLiveness(ctx, key)
		if err != nil {
			return 0, fmt.Errorf("store: read %s's liveness before its first renewal: %w", slotName(o.cfg.Partition), err)
		}
		var last uint64
		if found {
			if o.holdsLiveness(msg) {
				return msg.Sequence, nil
			}
			last = msg.Sequence
		}
		stored, err := o.updateLiveness(ctx, key, value, last)
		switch {
		case err == nil:
			return stored, nil
		case !errors.Is(err, jetstream.ErrKeyRevisionMismatch) && !timedOut(err):
			return 0, fmt.Errorf("store: renew %s's liveness at revision %d: %w", slotName(o.cfg.Partition), last, err)
		}
		moved = err
	}
	return 0, fmt.Errorf("store: %s's liveness key moved before each of %d first renewals: %w", slotName(o.cfg.Partition), maxAttempts, moved)
}

func (o *Owner) updateLiveness(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := o.h.mayServe(ctx); err != nil {
		return 0, err
	}
	ctx, cancel := livenessWait(ctx, o.clock, o.cfg.LivenessEvery)
	defer cancel()
	return o.h.liveness.Update(ctx, key, value, last)
}

func (o *Owner) readLiveness(ctx context.Context, key string) (bus.SubjectMessage, bool, error) {
	ctx, cancel := livenessWait(ctx, o.clock, o.cfg.LivenessEvery)
	defer cancel()
	return readLast(ctx, o.h, o.log, livenessStream, livenessSubject(key), key)
}

func livenessWait(ctx context.Context, c clock.Clock, every time.Duration) (context.Context, context.CancelFunc) {
	return c.WithTimeout(ctx, LivenessRequestWait(every))
}

// LivenessRequestWait is how long each request on a liveness key waits for its answer, an owner's
// renewal and every contender's read of the key, for an owner renewing each every, 0 for
// LivenessEvery: half of it, so a request the stream's old leader drops at a leader change costs
// that wait, not nats.go's five seconds, and the read or renewal after it still lands within the
// liveness bucket's age.
func LivenessRequestWait(every time.Duration) time.Duration {
	return cmp.Or(every, LivenessEvery) / 2
}

// holdsLiveness reports whether msg, the liveness key's last message, is a renewal of the owner's:
// its holder and term, and no delete or purge marker.
func (o *Owner) holdsLiveness(msg bus.SubjectMessage) bool {
	if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
		return false
	}
	held, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
	return err == nil && held.Holder == o.cfg.Holder && held.Term == o.term
}

// timedOut reports whether err is a write's wait for its answer ending with none: its context's
// deadline, or nats.go's own request timeout. The write may have been stored.
func timedOut(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout)
}

// ReadSkipped reads, from ENVOY_NOTIFICATIONS' leader, each source stored on filter after sequence
// after and before sequence before, in stream order: the sources a delivery at before skipped past
// the last one the owner processed, at after. A partition's durable has no subject filter, so a
// jump in its delivered sequence is an interior delete, a delivery another pull took, as a former
// owner's outstanding pull holds its sources until the durable's acknowledgement wait lapses, a
// record that left the stream's front by age, a transient fault, or damage; the owner's arm reads
// the skipped sources so, and processes them in order, rather than wait for their delivery. A
// stopped owner reads nothing and answers its stop.
//
// It reads each skipped sequence by its own message get, which never answers another sequence: a
// record that reads whole is a source to take, whatever kept it from the durable's deliveries. A
// "no message" answer decides nothing by itself, since a deposed leader or a failed load answers so
// for a record the stream holds; the owner then weighs the sequence by the stream's first sequence
// and deleted list (weigh).
//
// It answers the sources it read and through, the last sequence below before it decided: before-1
// where it decided each, and otherwise the one before the first it could not decide, with why. The
// caller takes those sources, which come before that sequence, and reads again from through.
func (o *Owner) ReadSkipped(ctx context.Context, filter string, after, before uint64) ([]bus.SubjectMessage, uint64, error) {
	if err := o.Err(); err != nil {
		return nil, after, err
	}
	o.mu.Lock()
	missed := o.missed
	o.mu.Unlock()
	var skipped []bus.SubjectMessage
	var gap *gapState
	through := after
	for seq := after + 1; seq < before; seq++ {
		if gap == nil || !gap.deleted[seq] {
			msg, err := o.h.client.MessageAt(ctx, bus.Stream, seq)
			if err == nil {
				if subjectMatches(filter, msg.Subject) {
					skipped = append(skipped, msg)
				}
			} else if gap, err = o.weigh(ctx, err, seq, before, gap); err != nil {
				return skipped, through, err
			}
		}
		if seq == missed {
			o.mu.Lock()
			if o.missed == seq {
				o.missed = 0
			}
			o.mu.Unlock()
		}
		through = seq
	}
	return skipped, through, nil
}

// weigh weighs seq, a skipped sequence below before whose message get failed with read, by gap,
// the stream's first sequence and deleted list, read where gap is nil (readGap), and answers that
// reading with nil where the deleted list names seq, which the stream passed, or else with why the
// owner takes nothing from seq on. A sequence below the first left by age: the owner stops
// (ErrLeftByAge), so its partition's next activation recovers from below the stream's first
// sequence, as R6's restart path does. Any other is undecided (missedAt).
func (o *Owner) weigh(ctx context.Context, read error, seq, before uint64, gap *gapState) (*gapState, error) {
	if !errors.Is(read, bus.ErrNoMessage) {
		return gap, fmt.Errorf("store: read the source at %d before %d: %w", seq, before, read)
	}
	if gap == nil {
		var err error
		if gap, err = readGap(ctx, o.h.js, bus.Stream); err != nil {
			return nil, fmt.Errorf("store: weigh the skipped sequence %d before %d: %w", seq, before, err)
		}
	}
	switch {
	case seq < gap.first:
		return gap, o.stop(ErrLeftByAge, fmt.Errorf("the skipped sequence %d of %s is below the stream's first, %d", seq, bus.Stream, gap.first))
	case gap.deleted[seq]:
		return gap, nil
	}
	return gap, o.missedAt(ctx, seq, before, gap)
}

// DamageRecheck is how long after a skipped sequence first reads neither whole nor gone the owner
// reads it and the deleted list again before it takes it for damage: longer than the 10 to 20
// seconds for which a deposed stream leader keeps answering (lostQuorumIntervalDefault and
// lostQuorumCheckIntervalDefault, server/raft.go in nats-server v2.15.4).
const DamageRecheck = 30 * time.Second

// missedAt weighs seq, a skipped sequence below before that a message get and the deleted list of
// gap both missed: the first such miss of seq is undecided, and so is one less than DamageRecheck
// after it, or one whose deleted list does not reach before; one at or past DamageRecheck after it
// is damage, at which the owner stops copying and holds its slot (stopAtDamage) with an alert that
// is only a candidate for the stream-damage entry.
func (o *Owner) missedAt(ctx context.Context, seq, before uint64, gap *gapState) error {
	now := o.clock.Now()
	o.mu.Lock()
	if o.missed != seq {
		o.missed, o.missedFirst = seq, now
	}
	since := now.Sub(o.missedFirst)
	o.mu.Unlock()
	if since < DamageRecheck || gap.last < before {
		return fmt.Errorf("store: %w: the skipped sequence %d of %s reads no message and its deleted list does not name it; it is damage only where a read %v after the first misses it too",
			ErrUndecided, seq, bus.Stream, DamageRecheck)
	}
	damaged := &DamagedError{Stream: bus.Stream, StreamID: gap.identity, Seq: seq}
	stop := o.stopAtDamage(ctx, damaged)
	if errors.Is(stop, ErrDamaged) {
		o.log.Error("a stored record of the partition's stream cannot be loaded, a candidate for the stream-damage entry; the owner holds its slot stopped at it and restores nothing",
			"partition", o.cfg.Partition, "stream", damaged.Stream, "stream_id", damaged.StreamID, "seq", damaged.Seq, "delivered", before, "first_miss", since)
	}
	return stop
}

// stopAtDamage stops the owner's copying at damaged (ErrDamaged), a skipped sequence of
// ENVOY_NOTIFICATIONS, writing its owner key in the phase damaged with damaged's record, by
// compare-and-set on the owner's revision, and answers ErrDamaged with damaged: the owner then holds
// its slot at its term, its liveness renewed while its replica lives, until the damage ends
// (HoldDamaged), and whichever replica takes the slot after a loss of its replica keeps it stopped
// there (Contender.TakeOwnerKey). A write that the revision refuses means another holder has the
// key, and the owner stops without it (StopError). A write that fails otherwise stops nothing and
// answers ErrUndecided: the owner writes again at its next reading of the damage, and a write
// whose answer was lost and that landed is refused then, which stops the owner and leaves the key
// damaged.
func (o *Owner) stopAtDamage(ctx context.Context, damaged *DamagedError) error {
	o.writes.Lock()
	defer o.writes.Unlock()
	o.fences.Lock()
	defer o.fences.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	record := o.record
	record.Phase = listenerwire.FanoutPhaseDamaged
	record.Damaged = &listenerwire.FanoutDamage{
		Kind:     listenerwire.FanoutDamageKindSkippedSequence,
		Stream:   listenerwire.FanoutDamageStream(damaged.Stream),
		StreamID: damaged.StreamID,
		Seq:      damaged.Seq,
	}
	switch err := o.writeRecordLocked(ctx, record); {
	case errors.Is(err, ErrSuperseded):
		o.log.Warn("the owner key moved before the owner recorded its stop at damage there: another holder has the key, and the owner stops without it",
			"partition", o.cfg.Partition, "error", err)
		return o.stop(ErrDamaged, damaged)
	case err != nil:
		return fmt.Errorf("store: %w: record the stop at damage in partition %d's owner key: %w", ErrUndecided, o.cfg.Partition, err)
	}
	o.record = record
	o.damaged.Store(damaged)
	return fmt.Errorf("store: %s holds its slot at damage: %w: %w", slotName(o.cfg.Partition), ErrDamaged, damaged)
}

// DamageRelease is how often the holder of a slot in the phase damaged reads the damage again
// (HoldDamaged), and a replica whose owner stopped at a broken lead the lead (DamageHold), and so
// the longest a slot stays stopped once its damage has ended.
const DamageRelease = 5 * time.Minute

// DamageCleared reads damaged again at its stream's leader on conn, a connection as fan-out's
// storage user, and reports whether the damage has ended: the record reads whole, the stream's
// deleted list names it, the stream's first sequence has passed it, or the stream's identity is no
// longer the one damaged names, after a restore. A stale answer can only release the slot early,
// and its next owner reads the gap again under ReadSkipped's rule. For a broken lead (DamageLead)
// it runs the takeover's comparison again in place of a read of the record, reading only and
// writing no validation record (leadCleared): the record it names loads, and only the lead's end
// releases the hold. A subject the leader lists and cannot read is counted on unreadable.
func DamageCleared(ctx context.Context, conn *nats.Conn, unreadable *metrics.Counter, damaged *DamagedError) (bool, error) {
	if damaged.Kind == DamageLead {
		cleared, err := leadCleared(ctx, StorageClient(conn), unreadable)
		if err != nil {
			return false, fmt.Errorf("store: compare ENVOY_CONTROL's lead again: %w", err)
		}
		return cleared, nil
	}
	_, err := StorageClient(conn).MessageAt(ctx, damaged.Stream, damaged.Seq)
	switch {
	case err == nil:
		return true, nil
	case !errors.Is(err, bus.ErrNoMessage):
		return false, fmt.Errorf("store: read the damaged record of %s at %d again: %w", damaged.Stream, damaged.Seq, err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return false, fmt.Errorf("store: open JetStream: %w", err)
	}
	gap, err := readGap(ctx, js, damaged.Stream)
	if err != nil {
		return false, fmt.Errorf("store: weigh the damaged record of %s at %d again: %w", damaged.Stream, damaged.Seq, err)
	}
	return damaged.Seq < gap.first || gap.deleted[damaged.Seq] || gap.identity != damaged.StreamID, nil
}

// DamageHold is a replica's hold of partition 0 whose owner stopped at a broken lead (DamageLead),
// which no owner key records: the replica contends for it again only once Release reports the lead
// ended.
type DamageHold struct {
	record     *DamagedError
	next       time.Time
	unreadable *metrics.Counter
}

// HoldDamage is the hold of a slot whose owner stopped with err at now at a broken lead, its first
// read of the lead due DamageRelease later, and false where err is no such stop: a stop at a
// skipped sequence its owner key holds (stopAtDamage). Its reads count a subject the leader lists
// and cannot read on unreadable.
func HoldDamage(err error, now time.Time, unreadable *metrics.Counter) (*DamageHold, bool) {
	var damaged *DamagedError
	if !errors.Is(err, ErrDamaged) || !errors.As(err, &damaged) || damaged.Kind != DamageLead {
		return nil, false
	}
	return &DamageHold{record: damaged, next: now.Add(DamageRelease), unreadable: unreadable}, true
}

// Release reads the lead again on conn where its read is due at now, and reports whether it has
// ended (DamageCleared). A read that finds it still broken, or fails, releases nothing, and the
// next is due DamageRelease later; one before that reads nothing.
func (h *DamageHold) Release(ctx context.Context, conn *nats.Conn, now time.Time) (bool, error) {
	if now.Before(h.next) {
		return false, nil
	}
	h.next = now.Add(DamageRelease)
	return DamageCleared(ctx, conn, h.unreadable, h.record)
}

// HoldDamaged holds the slot of an owner whose owner key is in the phase damaged, by its own stop
// at a skipped sequence (stopAtDamage) or as its takeover found it (Contender.TakeOwnerKey), and
// answers nil once the owner is active, at once for an owner whose key is. While it holds the slot
// the owner's liveness keeps it (Run) and its arm, which waits for it, stores nothing. On the
// owner's clock, once DamageRelease has passed since the hold began and each DamageRelease after,
// it reads the damage again (DamageCleared), alerting where it still holds. Once a read finds it
// ended, the owner, whose fences are installed, writes its owner key active, with no damage, by
// compare-and-set on its revision (clearDamage), and its arm copies from the partition's
// checkpoint. A write the revision refuses stops the owner (ErrActivationRefused); one that fails
// otherwise, or that a fence refresh under way holds back, is made again each retry interval. It
// answers the owner's stop, or ctx's error, where either ends first.
func (o *Owner) HoldDamaged(ctx context.Context) error {
	damaged := o.damaged.Load()
	if damaged == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(o.ctx, cancel)()
	o.log.Warn("the owner holds its slot in the phase damaged: it stores nothing, and reads the damage again each DamageRelease until it has ended",
		"partition", o.cfg.Partition, "term", o.term, "stream", damaged.Stream, "stream_id", damaged.StreamID, "seq", damaged.Seq)
	next, ended := o.clock.Now().Add(DamageRelease), false
	for {
		if now := o.clock.Now(); !ended && !now.Before(next) {
			next = now.Add(DamageRelease)
			cleared, err := DamageCleared(ctx, o.h.client.Conn, o.h.api.Unreadable, damaged)
			switch {
			case err != nil:
				o.log.Warn("the owner could not read again the damage its slot is held at; it reads it again once DamageRelease has passed",
					"partition", o.cfg.Partition, "term", o.term, "error", err)
			case !cleared:
				o.log.Error("the damage the slot's owner key records still holds, a candidate for the stream-damage entry; the owner holds the slot stopped at it and restores nothing",
					"partition", o.cfg.Partition, "term", o.term, "stream", damaged.Stream, "stream_id", damaged.StreamID, "seq", damaged.Seq)
			default:
				ended = true
			}
		}
		if ended {
			cleared, err := o.clearDamage(ctx)
			switch {
			case cleared:
				o.log.Info("the damage the slot's owner key recorded has ended; the owner wrote the key active and copies from its checkpoint",
					"partition", o.cfg.Partition, "term", o.term, "stream", damaged.Stream, "seq", damaged.Seq)
				return nil
			case errors.Is(err, ErrSuperseded):
				return o.stop(ErrActivationRefused, fmt.Errorf("clear the phase damaged from %s's owner key: %w", slotName(o.cfg.Partition), err))
			case err != nil:
				if stop := o.Err(); stop != nil {
					return stop
				}
				o.log.Warn("the owner could not write its owner key active once the damage ended; it writes it again",
					"partition", o.cfg.Partition, "term", o.term, "error", err)
			}
		}
		if err := o.clock.Sleep(ctx, retryEvery); err != nil {
			if stop := o.Err(); stop != nil {
				return stop
			}
			return err
		}
	}
}

// clearDamage writes the owner key active, with no damage, by compare-and-set on the owner's
// revision, takes that record as the owner's, and reports whether it did. While a fence refresh
// runs (cleanupMu) it writes nothing and reports false, and HoldDamaged makes it again at its next
// retry interval.
func (o *Owner) clearDamage(ctx context.Context) (bool, error) {
	if !o.cleanupMu.TryLock() {
		return false, nil
	}
	defer o.cleanupMu.Unlock()
	o.writes.Lock()
	defer o.writes.Unlock()
	o.fences.Lock()
	defer o.fences.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return false, stop
	}
	record := o.record
	record.Phase, record.Damaged = listenerwire.FanoutPhaseActive, nil
	if err := o.writeRecordLocked(ctx, record); err != nil {
		return false, err
	}
	o.record = record
	o.damaged.Store(nil)
	o.mu.Lock()
	o.missed = 0
	o.mu.Unlock()
	return true, nil
}

// gapState is what one STREAM.INFO of a stream answered about the sequences it no longer holds: its
// first and last sequences and the sequences of its deleted list, and its identity
// (bus.StreamIDMetadataKey).
type gapState struct {
	first, last uint64
	deleted     map[uint64]bool
	identity    string
}

// readGap reads stream's first and last sequences, its deleted list and its identity at the
// stream's leader, in one STREAM.INFO asking for the list (deleted_details), which only the
// stream's leader answers (jsStreamInfoRequest, server/jetstream_api.go in nats-server v2.15.4). A
// deposed leader answers from an older prefix: its first sequence is no later than its successor's,
// so a sequence below it has left, and its list can lack a later delete, which missedAt weighs.
func readGap(ctx context.Context, js jetstream.JetStream, stream string) (*gapState, error) {
	ctx, cancel := context.WithTimeout(ctx, gapReadWait)
	defer cancel()
	reply, err := js.Conn().RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stream, []byte(`{"deleted_details":true}`))
	if err != nil {
		return nil, fmt.Errorf("read %s's deleted list: %w", stream, bus.Reconnecting(err))
	}
	var info struct {
		Error  *jetstream.APIError `json:"error"`
		Config *struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		State *struct {
			FirstSeq uint64   `json:"first_seq"`
			LastSeq  uint64   `json:"last_seq"`
			Deleted  []uint64 `json:"deleted"`
		} `json:"state"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return nil, fmt.Errorf("decode %s's information: %w", stream, err)
	}
	if info.Error != nil {
		return nil, fmt.Errorf("read %s's deleted list: %w", stream, info.Error)
	}
	if info.State == nil {
		return nil, fmt.Errorf("%s's information holds no state", stream)
	}
	gap := &gapState{first: info.State.FirstSeq, last: info.State.LastSeq, deleted: map[uint64]bool{}}
	if info.Config != nil {
		gap.identity = info.Config.Metadata[bus.StreamIDMetadataKey]
	}
	for _, seq := range info.State.Deleted {
		gap.deleted[seq] = true
	}
	return gap, nil
}

// subjectMatches reports whether subject is one filter names: the same tokens, a * standing for
// any one token and a closing > for one or more.
func subjectMatches(filter, subject string) bool {
	want, got := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range want {
		switch {
		case token == ">":
			return i == len(want)-1 && len(got) > i
		case i >= len(got):
			return false
		case token != "*" && token != got[i]:
			return false
		}
	}
	return len(got) == len(want)
}

// Run keeps the owner's intervals on its clock until ctx ends or the owner stops, and returns why:
// ctx's error, or the owner's stop. It renews the partition's liveness on a goroutine of its own
// (renew), whose cancellation it waits for before it returns; commits the pending progress each
// CheckpointEvery; and refreshes both fences each FenceRefreshEvery, beside its other ticks, so a
// refresh that waits for room, or for the delete of a replaced version, holds back no commit. Each
// next tick is armed once the work of the one before is done (clock.Ticker), a refresh's once it
// has ended. A state batch whose failure stops the owner (Checkpoint) and a fence write that fails
// end it. A batch or a refresh the replica's clock skew holds (ErrClockSkewHold) stops nothing: the
// batch is committed at a later checkpoint tick, and the refresh is made at the first checkpoint
// tick the hold no longer keeps it from. Nor does a batch answered ErrWriteUnavailable, which is
// reported and committed at a later checkpoint tick.
func (o *Owner) Run(ctx context.Context) error {
	checkpoints := clock.NewTicker(o.clock, cmp.Or(o.cfg.CheckpointEvery, CheckpointEvery), false)
	defer checkpoints.Stop()
	refreshes := clock.NewTicker(o.clock, cmp.Or(o.cfg.FenceRefreshEvery, FenceRefreshEvery), false)
	defer refreshes.Stop()
	refreshCtx, cancelRefresh := context.WithCancel(ctx)
	defer cancelRefresh()
	defer context.AfterFunc(o.ctx, cancelRefresh)()
	renewCtx, cancelRenewals := context.WithCancel(ctx)
	defer context.AfterFunc(o.ctx, cancelRenewals)()
	renewed := make(chan error, 1)
	var renewals sync.WaitGroup
	renewals.Go(func() { renewed <- o.renew(renewCtx) })
	defer renewals.Wait()
	defer cancelRenewals()
	// refreshed answers the refresh under way, nil while none runs; ticked is whether a refresh tick
	// began it, whose ticker is armed again once it ends; owed is whether the clock skew held the
	// last one.
	var refreshed chan error
	ticked, owed := false, false
	refresh := func(tick bool) {
		done := make(chan error, 1)
		refreshed, ticked = done, tick
		go func() { done <- o.RefreshFences(refreshCtx) }()
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-o.ctx.Done():
			return o.Err()
		case err := <-renewed:
			return err
		case <-checkpoints.C():
			checkpoints.Took()
			switch err := o.Checkpoint(ctx); {
			case errors.Is(err, ErrWriteUnavailable):
				o.log.Warn("the owner could not commit its checkpoint; it commits at its next tick",
					"partition", o.cfg.Partition, "term", o.term, "error", err)
			case err != nil && !errors.Is(err, ErrClockSkewHold):
				return err
			}
			if owed && refreshed == nil {
				refresh(false)
			}
			checkpoints.Next()
		case <-refreshes.C():
			refreshes.Took()
			if refreshed != nil {
				ticked = true
				continue
			}
			refresh(true)
		case err := <-refreshed:
			refreshed = nil
			owed = errors.Is(err, ErrClockSkewHold)
			if err != nil && !owed {
				return err
			}
			if ticked {
				refreshes.Next()
			}
		}
	}
}

// renew renews the partition's liveness (renewLiveness) as it starts and each LivenessEvery after,
// on its clock, until ctx ends or the owner stops, and answers why: the owner's stop, or ctx's
// error. Its caller runs it beside the owner's writes: it reads the owner's stop without the owner's
// lock, so no write that waits for its answer holds a renewal back. Each next tick is armed once the
// renewal before it is done (clock.Ticker). A renewal the storage connection refused while nats.go
// reconnects it is made again as soon as the connection is back (AwaitReconnection), not at the
// next tick: after a writer hold released within the liveness bucket's age of the last renewal, the
// next renewal then lands before the key ages out, where one a tick later could come after. Any
// other renewal that fails and stops nothing is reported and made again at the next tick.
func (o *Owner) renew(ctx context.Context) error {
	ticks := clock.NewTicker(o.clock, cmp.Or(o.cfg.LivenessEvery, LivenessEvery), true)
	defer ticks.Stop()
	var revision uint64
	for {
		select {
		case <-ctx.Done():
			if stop := o.Err(); stop != nil {
				return stop
			}
			return ctx.Err()
		case <-ticks.C():
			ticks.Took()
			renewed, err := o.renewLiveness(ctx, revision)
			if errors.Is(err, bus.ErrReconnecting) && o.Err() == nil {
				o.log.Warn("the owner's liveness renewal was refused while its connection reconnects; it renews again once the connection is back",
					"partition", o.cfg.Partition, "term", o.term, "error", err)
				for errors.Is(err, bus.ErrReconnecting) && o.Err() == nil && AwaitReconnection(ctx, o.h.client.Conn) {
					renewed, err = o.renewLiveness(ctx, renewed)
				}
			}
			if stop := o.Err(); stop != nil {
				return stop
			}
			if err != nil {
				o.log.Warn("the owner's liveness renewal failed; it renews again at its next tick",
					"partition", o.cfg.Partition, "term", o.term, "error", err)
			}
			revision = renewed
			ticks.Next()
		}
	}
}

// AwaitReconnection waits while nats.go connects or reconnects conn, a replica's storage
// connection, and reports whether conn is connected: false where it closed, or where ctx ended
// first. Its reads of conn's status and its listener's registration wait for nats.go's connection
// lock, which nats.go holds through each connect's handshake.
func AwaitReconnection(ctx context.Context, conn *nats.Conn) bool {
	changed := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer conn.RemoveStatusListener(changed)
	switch conn.Status() {
	case nats.CONNECTED:
		return true
	case nats.CLOSED:
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case status := <-changed:
		return status == nats.CONNECTED
	}
}
