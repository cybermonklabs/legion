package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/listenerwire"
)

// Owner is a partition's active owner: the term whose owner key is active with both of its
// fences. Its writes are serialized: a state batch, a fence refresh and an acknowledgement never
// overlap. A state batch the stream does not commit and a fence write it cannot make stop it for
// good (StopError); a replica that is to own the partition again acquires it at a new term.
type Owner struct {
	cfg   Config
	h     handles
	clock clock.Clock
	log   *slog.Logger
	term  uint64
	// ctx ends when the owner stops, with its StopError as its cause.
	ctx    context.Context
	cancel context.CancelCauseFunc

	mu sync.Mutex
	// record and revision are the owner key's value and the revision it is stored at.
	record   listenerwire.FanoutOwner
	revision uint64
	stopped  *StopError
	// accepted is the source sequence of the last checkpoint a batch of this owner committed, 0
	// before the first, and acceptedStream the identity of ENVOY_NOTIFICATIONS it is a sequence of.
	accepted       uint64
	acceptedStream string
	pending        *progress
	held           []heldSource
	// notifications is ENVOY_NOTIFICATIONS' chain of recovery records as the owner's copy writer
	// or the router last read it (ObserveNotifications), the zero chain before: its identity is the
	// stream the deliveries come from, and its records map a checkpoint across a restore.
	notifications listenerwire.RecoveryChain
	// nonces are the partition's nonce keys, by the copy or marker id each re-stores (nonce.go):
	// those its activation read, and those it recorded since.
	nonces map[string]recordedNonce

	// retirementMu serializes retirement requests and resolution of their uncertain publications.
	// A caller whose context ended can resolve its pending request on its next call.
	retirementMu sync.Mutex
	retirements  map[retirementKey]pendingRetirement
}

// progress is the checkpoint and state the next batch writes: the checkpoint encoded, its source
// sequence and the identity it is a sequence of, and the state keys.
type progress struct {
	checkpoint   []byte
	sourceSeq    uint64
	sourceStream string
	state        map[string][]byte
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
	return &Owner{
		cfg:      cfg,
		h:        h,
		clock:    cmp.Or[clock.Clock](cfg.Clock, clock.Real()),
		log:      logger(cfg),
		term:     record.Term,
		ctx:      ctx,
		cancel:   cancel,
		record:   record,
		revision: revision,
		nonces:   nonces,
	}
}

// Term is the owner's term.
func (o *Owner) Term() uint64 { return o.term }

// Context ends when the owner stops, with its StopError as its cause. The owner's arm pulls under
// it, so a stop ends every pull it has outstanding.
func (o *Owner) Context() context.Context { return o.ctx }

// Err is the owner's StopError once it stopped, and nil before.
func (o *Owner) Err() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped == nil {
		return nil
	}
	return o.stopped
}

// CopyFence is the owner's copy fence, which its control records name: each a retirement request,
// authority or pass record conditional on the fence's subject holding Seq last.
func (o *Owner) CopyFence() Fence {
	o.mu.Lock()
	defer o.mu.Unlock()
	f := copyFenceOf(o.cfg.Partition)
	f.Seq = o.record.CopyFenceSeq
	return f
}

// MailboxFence is the owner's mailbox fence, which its copies and markers name: each conditional on
// the fence's subject holding Seq last. A refresh moves Seq; a copy the stream refused under the
// sequence before it is written again under this one.
func (o *Owner) MailboxFence() Fence {
	o.mu.Lock()
	defer o.mu.Unlock()
	f := mailboxFenceOf(o.cfg.Partition)
	f.Seq = o.record.MailboxFenceSeq
	return f
}

// stopLocked stops the owner for cause, with err what failed, once: it drops its pending progress,
// hands back every delivery it holds (releaseLocked), acknowledging none, and ends its context. It
// answers the owner's StopError.
func (o *Owner) stopLocked(cause, err error) error {
	if o.stopped == nil {
		o.stopped = &StopError{Partition: o.cfg.Partition, Term: o.term, Cause: cause, Err: err}
		o.pending = nil
		o.releaseLocked()
		o.cancel(o.stopped)
	}
	return o.stopped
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

// maxBatchMessages is the most messages one state batch carries, the checkpoint among them:
// nats-server's default limit of an atomic batch (streamMaxAtomicBatchSize, 1000 in v2.15.1).
const maxBatchMessages = 1000

// Advance records the owner's progress: checkpoint, the partition's checkpoint as of the last
// source every copy of which is stored, and state, the keys of envoy_fanout that progress changed,
// each with its new value, a context's state (context.<sid>.<ctx>) or a project's authority
// (authority.<partition>.<project>), never the owner key nor a checkpoint. The next state batch
// (Checkpoint) writes them all, with the checkpoint, in one batch; a later Advance of a key
// replaces its value there. A checkpoint never goes back: under the identity of ENVOY_NOTIFICATIONS
// the owner's last checkpoint names, never below its sequence; under another identity, never below
// that sequence mapped through the stream's chain of recovery records (ObserveNotifications), at the
// lower of it and each restored_through on the way, and not at all under an identity the chain does
// not link the last one to. An owner that recovered the partition's checkpoint advances to it
// before its first source, so its first batch accepts it as its own and acknowledges the sources
// at or below it that the partition's durable delivers again. Advance commits the pending progress
// first where adding state would carry the batch past the largest atomic batch a stream takes.
func (o *Owner) Advance(ctx context.Context, checkpoint listenerwire.FanoutCheckpoint, state map[string][]byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped != nil {
		return o.stopped
	}
	floor, from := o.accepted, o.acceptedStream
	if o.pending != nil {
		floor, from = o.pending.sourceSeq, o.pending.sourceStream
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
	for key := range state {
		if err := o.checkStateKey(key); err != nil {
			return err
		}
	}
	if len(state)+1 > maxBatchMessages {
		return fmt.Errorf("store: partition %d's progress changes %d keys, past the %d one state batch takes beside its checkpoint", o.cfg.Partition, len(state), maxBatchMessages-1)
	}
	encoded, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		return err
	}
	if o.pending != nil {
		keys := len(o.pending.state)
		for key := range state {
			if _, ok := o.pending.state[key]; !ok {
				keys++
			}
		}
		if keys+1 > maxBatchMessages {
			if err := o.commitLocked(ctx); err != nil {
				return err
			}
		}
	}
	if o.pending == nil {
		o.pending = &progress{state: map[string][]byte{}}
	}
	o.pending.checkpoint, o.pending.sourceSeq, o.pending.sourceStream = encoded, checkpoint.SourceSeq, checkpoint.SourceStreamID
	maps.Copy(o.pending.state, state)
	return nil
}

// checkStateKey refuses key unless a state batch may write it: a key of envoy_fanout that is not
// the owner key, which only the owner's compare-and-set writes, nor a checkpoint, which the batch
// writes itself, nor a nonce key, which only the copy writer's re-store creates (nonce.go).
func (o *Owner) checkStateKey(key string) error {
	switch {
	case !validKey(key):
		return fmt.Errorf("store: %q is no key of %s", key, stateStream)
	case strings.HasPrefix(key, "owner."), strings.HasPrefix(key, "checkpoint."), strings.HasPrefix(key, "nonce."):
		return fmt.Errorf("store: a state batch writes no owner key, checkpoint nor nonce key, not %q", key)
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
	if o.stopped != nil {
		return o.stopped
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

// Checkpoint commits the pending progress as one state batch, then acknowledges the held sources
// the committed checkpoint covers, in the order held, up to the first it does not cover; with no
// pending progress it writes nothing. The batch is one NATS atomic batch on envoy_fanout's stream
// (commitBatch): the changed state keys, in ascending order, then the checkpoint, each message
// conditional on the owner key's last sequence being the owner's revision, so the stream commits
// all of it only while the owner key is the owner's, and none of it otherwise. A batch the stream
// does not commit stops the owner (ErrStateWriteRefused). Then it purges each nonce key whose
// source the committed checkpoint has settled (purgeSettledNoncesLocked).
func (o *Owner) Checkpoint(ctx context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.commitLocked(ctx)
}

func (o *Owner) commitLocked(ctx context.Context) error {
	if o.stopped != nil {
		return o.stopped
	}
	if o.pending == nil {
		return nil
	}
	entries := make([]batchEntry, 0, len(o.pending.state)+1)
	for _, key := range slices.Sorted(maps.Keys(o.pending.state)) {
		entries = append(entries, batchEntry{key: key, value: o.pending.state[key]})
	}
	entries = append(entries, batchEntry{key: CheckpointKey(o.cfg.Partition), value: o.pending.checkpoint})
	if err := commitBatch(ctx, o.h.js, stateSubject(OwnerKey(o.cfg.Partition)), o.revision, entries); err != nil {
		return o.stopLocked(ErrStateWriteRefused, err)
	}
	o.accepted, o.acceptedStream = o.pending.sourceSeq, o.pending.sourceStream
	o.pending = nil
	covered := 0
	for covered < len(o.held) && o.coversLocked(o.held[covered].seq) {
		if err := o.held[covered].delivery.Ack(); err != nil {
			o.log.Warn("a source the accepted checkpoint covers stays unacknowledged until it is delivered again",
				"partition", o.cfg.Partition, "seq", o.held[covered].seq, "checkpoint", o.accepted, "error", err)
		}
		covered++
	}
	o.held = slices.Delete(o.held, 0, covered)
	return o.purgeSettledNoncesLocked(ctx)
}

// RefreshFences stores a new version of both fences, the copy fence and then the mailbox fence,
// through the protocol that installed them. It confirms first that the owner key is still at the
// owner's revision, by writing the owner's record again at that revision, which the key's leader
// alone judges; installs each fence (install), a settling write from its stream's reserve,
// deleting every older version before it stores and the version it replaced after, unlike a
// takeover; and records both new sequences in the owner key. The same call repairs a fence whose
// versions are gone, or whose current version is a former owner's late install. A write it cannot
// make stops the owner (ErrFenceWriteFailed); a fence that holds a higher term's version, or an
// owner key that moved, stops it superseded.
func (o *Owner) RefreshFences(ctx context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped != nil {
		return o.stopped
	}
	if err := o.writeRecordLocked(ctx, o.record); err != nil {
		return o.stopLocked(ErrFenceWriteFailed, fmt.Errorf("confirm the owner revision before a fence write: %w", err))
	}
	record := o.record
	var lost lostAnswers
	for _, fence := range []struct {
		f   Fence
		seq *uint64
	}{
		{copyFenceOf(o.cfg.Partition), &record.CopyFenceSeq},
		{mailboxFenceOf(o.cfg.Partition), &record.MailboxFenceSeq},
	} {
		version := listenerwire.FanoutFence{Term: o.term, Holder: o.cfg.Holder, Phase: listenerwire.FanoutPhaseActive}
		seq, err := install(ctx, o.h, fence.f, version, o.cfg.admission(fence.f.Stream), &lost, refreshKeeps, o.log)
		if err != nil {
			return o.stopLocked(ErrFenceWriteFailed, fmt.Errorf("refresh %s: %w", fence.f.Subject, err))
		}
		// Every write under the replaced version is refused from here on: the owner's writes take
		// the new sequence at once.
		*fence.seq = seq
		o.record = record
	}
	if err := o.writeRecordLocked(ctx, record); err != nil {
		return o.stopLocked(ErrFenceWriteFailed, fmt.Errorf("record the refreshed fences in the owner key: %w", err))
	}
	return nil
}

// checkFences reads both of the owner's fences at their streams' leaders and stops the owner
// (ErrRestored) unless each still holds the version the owner recorded, of its term and holder, at
// the sequence its writes name: a restore or a takeover may have replaced either.
func (o *Owner) checkFences(ctx context.Context) error {
	for _, f := range []Fence{o.CopyFence(), o.MailboxFence()} {
		if f.Subject == "" {
			continue
		}
		version, err := currentVersion(ctx, o.h.client, f)
		if err != nil {
			return fmt.Errorf("store: read %s after a restore: %w", f.Subject, err)
		}
		if version == nil || version.seq != f.Seq || version.fence.Term != o.term || version.fence.Holder != o.cfg.Holder {
			return o.stop(ErrRestored, fmt.Errorf("%s no longer holds the owner's version at %d after a restore", f.Subject, f.Seq))
		}
	}
	return nil
}

// writeRecordLocked writes record to the owner key by compare-and-set on the owner's revision,
// and takes the revision it is stored at.
func (o *Owner) writeRecordLocked(ctx context.Context, record listenerwire.FanoutOwner) error {
	value, err := listenerwire.EncodeFanout(record)
	if err != nil {
		return err
	}
	revision, err := o.h.state.Update(ctx, OwnerKey(o.cfg.Partition), value, o.revision)
	if errors.Is(err, jetstream.ErrKeyExists) {
		return fmt.Errorf("the owner key moved past revision %d: %w: %w", o.revision, ErrSuperseded, err)
	}
	if err != nil {
		return err
	}
	o.revision = revision
	return nil
}

// RenewLiveness writes the partition's liveness key: the owner's holder and term. A stopped owner
// renews nothing and answers its stop.
func (o *Owner) RenewLiveness(ctx context.Context) error {
	if err := o.Err(); err != nil {
		return err
	}
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: o.cfg.Holder, Term: o.term})
	if err != nil {
		return err
	}
	if _, err := o.h.liveness.Put(ctx, LivenessKey(o.cfg.Partition), value); err != nil {
		return fmt.Errorf("store: renew %s's liveness: %w", slotName(o.cfg.Partition), err)
	}
	return nil
}

// ReadSkipped reads, from ENVOY_NOTIFICATIONS' leader, each source stored on filter after sequence
// after and before sequence before, in stream order: the sources a delivery at before skipped past
// the last one the owner processed, at after. A former owner's outstanding pull holds them on the
// partition's durable until the durable's acknowledgement wait lapses; the owner's arm reads them
// so, and processes them in order, rather than wait for their delivery. A stopped owner reads
// nothing and answers its stop.
func (o *Owner) ReadSkipped(ctx context.Context, filter string, after, before uint64) ([]bus.SubjectMessage, error) {
	if err := o.Err(); err != nil {
		return nil, err
	}
	var skipped []bus.SubjectMessage
	for next := after + 1; next < before; {
		msg, err := o.h.client.NextBySubject(ctx, bus.Stream, filter, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("store: read the sources on %s after %d and before %d: %w", filter, after, before, err)
		}
		if msg.Sequence >= before {
			break
		}
		skipped = append(skipped, msg)
		next = msg.Sequence + 1
	}
	return skipped, nil
}

// RemoveLeftovers deletes from each of the owner's fences every version older than the owner's
// own: a former owner's leftover, which the takeover left in place rather than delete on its way
// to the partition (install), or a replaced version whose delete failed. Its deletes share a budget
// of MaxLostDeleteAnswers lost answers of their own; a version it cannot delete stays until the
// next refresh deletes it before its store.
func (o *Owner) RemoveLeftovers(ctx context.Context) error {
	var lost lostAnswers
	var errs []error
	for _, f := range []Fence{o.CopyFence(), o.MailboxFence()} {
		if f.Subject == "" {
			continue
		}
		if err := deleteOlder(ctx, o.h, f, f.Seq, 0, &lost); err != nil {
			errs = append(errs, fmt.Errorf("store: remove the versions of %s below %d: %w", f.Subject, f.Seq, err))
		}
	}
	return errors.Join(errs...)
}

// Run keeps the owner's intervals on its clock until ctx ends or the owner stops, and returns why:
// ctx's error, or the owner's stop. It renews the partition's liveness as it starts and each
// LivenessEvery after; commits the pending progress each CheckpointEvery; and refreshes both fences
// each FenceRefreshEvery. Each next tick is armed once the work of the one before is done
// (clock.Ticker). A liveness renewal that fails is reported and tried again at the next tick; a
// state batch or a fence write that fails stops the owner. Beside its intervals, it removes its
// fences' leftovers once (RemoveLeftovers), so the takeover that made the owner waited on none.
func (o *Owner) Run(ctx context.Context) error {
	go func() {
		if err := o.RemoveLeftovers(ctx); err != nil && ctx.Err() == nil {
			o.log.Warn("a fence version older than the owner's stays until its next refresh deletes it",
				"partition", o.cfg.Partition, "term", o.term, "error", err)
		}
	}()
	checkpoints := clock.NewTicker(o.clock, cmp.Or(o.cfg.CheckpointEvery, CheckpointEvery), false)
	defer checkpoints.Stop()
	liveness := clock.NewTicker(o.clock, cmp.Or(o.cfg.LivenessEvery, LivenessEvery), true)
	defer liveness.Stop()
	refreshes := clock.NewTicker(o.clock, cmp.Or(o.cfg.FenceRefreshEvery, FenceRefreshEvery), false)
	defer refreshes.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-o.ctx.Done():
			return o.Err()
		case <-checkpoints.C():
			checkpoints.Took()
			if err := o.Checkpoint(ctx); err != nil {
				return err
			}
			checkpoints.Next()
		case <-liveness.C():
			liveness.Took()
			if err := o.RenewLiveness(ctx); err != nil {
				if stop := o.Err(); stop != nil {
					return stop
				}
				o.log.Warn("the owner's liveness renewal failed; it renews again at its next tick",
					"partition", o.cfg.Partition, "term", o.term, "error", err)
			}
			liveness.Next()
		case <-refreshes.C():
			refreshes.Took()
			if err := o.RefreshFences(ctx); err != nil {
				return err
			}
			refreshes.Next()
		}
	}
}
