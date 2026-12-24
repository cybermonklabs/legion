package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RecoveryRecords reads the chain of recovery records of one of the streams fan-out recovers from:
// ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES or envoy_fanout's stream. A restore writes its record into
// the restored stream's configuration with the stream's new identity, and reads it back before it
// releases the stream's writers (listenerwire.CatchupRecoveryRecord).
type RecoveryRecords interface {
	// Read is stream's identity and its chain of recovery records, as they stand now.
	Read(ctx context.Context, stream string) (listenerwire.RecoveryChain, error)
}

// StreamRecords is the RecoveryRecords that reads each stream's chain through client: the
// stream's identity and configuration metadata from one answer of its leader
// (bus.Client.StreamStatus), decoded by listenerwire.DecodeRecoveryChain. A record that does not
// decode, or whose key names another identity than its stream_id, refuses the read, so no writer
// resumes on a chain it cannot weigh.
func StreamRecords(client *bus.Client) RecoveryRecords { return streamRecords{client: client} }

type streamRecords struct{ client *bus.Client }

func (r streamRecords) Read(ctx context.Context, stream string) (listenerwire.RecoveryChain, error) {
	status, err := r.client.StreamStatus(ctx, stream, "")
	if err != nil {
		return listenerwire.RecoveryChain{}, fmt.Errorf("store: read %s's recovery records: %w", stream, err)
	}
	return listenerwire.DecodeRecoveryChain(stream, status.ID, status.Metadata)
}

// recoveryStreams are the chains a copy writer reads at its owner's activation and after each
// writer hold: ENVOY_NOTIFICATIONS', whose identities its position publication ids name;
// ENVOY_MAILBOXES', read back before the identity its copies name; and envoy_fanout's, whose restore
// takes the partition's checkpoint back.
type recoveryStreams struct {
	read                            bool
	notifications, mailboxes, state listenerwire.RecoveryChain
}

// readRecoveryStreams reads each of recoveryStreams' chains through records.
func readRecoveryStreams(ctx context.Context, records RecoveryRecords) (recoveryStreams, error) {
	out := recoveryStreams{read: true}
	errs := make([]error, 3)
	var reads sync.WaitGroup
	for i, read := range []struct {
		stream string
		chain  *listenerwire.RecoveryChain
	}{{bus.Stream, &out.notifications}, {native.MailboxStream, &out.mailboxes}, {stateStream, &out.state}} {
		reads.Go(func() { *read.chain, errs[i] = records.Read(ctx, read.stream) })
	}
	reads.Wait()
	if err := errors.Join(errs...); err != nil {
		return recoveryStreams{}, err
	}
	return out, nil
}

// newSince is a restore of one of the streams since before, the same streams' chains as read
// earlier: a recorded restore, connected to the stream's identity or not, that the earlier chain of
// its stream does not hold as it is now. It is false where there is none.
func (s recoveryStreams) newSince(before recoveryStreams) (string, listenerwire.RecoveryLink, bool) {
	for _, pair := range [][2]listenerwire.RecoveryChain{{s.notifications, before.notifications}, {s.mailboxes, before.mailboxes}, {s.state, before.state}} {
		for _, link := range pair[0].Links() {
			if held, ok := pair[1].LinkTo(link.To); !ok || held != link {
				return pair[0].Stream, link, true
			}
		}
	}
	return "", listenerwire.RecoveryLink{}, false
}

// restores is the restore that gave chain's stream its identity now, alone, or none: the restore
// a rebuild recovers from where no chain of records leads from the checkpoint's identity.
func restores(chain listenerwire.RecoveryChain) []listenerwire.RecoveryLink {
	if link, ok := chain.Restore(); ok {
		return []listenerwire.RecoveryLink{link}
	}
	return nil
}

// lowestRestoredThrough is the lowest restored_through of links, the restores on one path: at and
// below it every message of the path's first identity kept its sequence.
func lowestRestoredThrough(links []listenerwire.RecoveryLink) uint64 {
	through := uint64(math.MaxUint64)
	for _, link := range links {
		through = min(through, link.RestoredThrough)
	}
	return through
}

// Recovery is a partition's recovery at its owner's activation (CopyWriter.Recover): where its
// rebuild starts and ends, the restores it recovers from and the gap markers owed before any later
// copy. The arm recovers the partition's core with After as its State.Applied and Chain as its
// Config.Recovery, and has the writer rebuild from it (CopyWriter.Rebuild) before it processes any
// later source. Its next checkpoint names the identities the writer reads now only once Rebuild has
// returned, and it advances to the recovered checkpoint no earlier, so an activation that stops
// before the rebuild passes Through recovers again.
type Recovery struct {
	// Chain is ENVOY_NOTIFICATIONS' chain of recovery records, as the writer read it before writers
	// resumed: the core maps the agent-input cut through it, as the writer maps each position
	// publication id (listenerwire.RecoveryChain.FirstStored).
	Chain listenerwire.RecoveryChain
	// Checkpoint is the partition's checkpoint as envoy_fanout's leader holds it, nil before any.
	Checkpoint *listenerwire.FanoutCheckpoint
	// Witness is the sequence of envoy_fanout's stream at which Recover's rewrite of the checkpoint
	// was stored (witnessCheckpoint), 0 from RecoverInPlace: every state key a batch of the
	// partition wrote lies below it, since a batch's checkpoint is its last message and no batch of
	// a former owner lands after the takeover's write of the owner key (ReadState).
	Witness uint64
	// After is the source position the rebuild starts after, under Chain.Identity: at or before the
	// oldest source whose copies the restored mailbox stream may lack, the lowest of the restored
	// checkpoint, the source position recorded at ENVOY_MAILBOXES' restored_through and
	// ENVOY_NOTIFICATIONS' restored_through, and never a checkpoint newer than the mailbox stream.
	After protocol.Position
	// Through is the restore boundary: ENVOY_NOTIFICATIONS' last sequence when the recovery was
	// read. Where no restore is owed it is After, and the rebuild decides nothing.
	Through uint64
	// Restores are the recovery records of the restores the rebuild recovers from, each recovery id
	// a rebuild_complete marker's once the rebuild passes Through.
	Restores []listenerwire.RecoveryLink
	// Gaps are the gap markers owed before any later copy, each with no mailbox, in order, each in
	// every registered mailbox of the partition: a stream_replaced marker naming ENVOY_MAILBOXES' new
	// identity at the first sequence past its restored tail; a stream_replaced marker naming a
	// replaced identity of ENVOY_NOTIFICATIONS at the first sequence the restore may have lost that
	// the partition never decided, which also goes into the mailbox of each context of the
	// partition whose head key holds a head, applied or not (StartRebuild); and a retention marker at
	// the first source after the checkpoint that the stream no longer holds.
	Gaps []Marker
	// held are the partition's copies of the source the restored mailbox stream's newest copy of the
	// partition names, which that stream holds at or below its restored tail, each sequence by copy
	// id: the rebuild decides that source again, and takes each of these as stored.
	held      map[string]uint64
	sourceGap int
}

// Recover is the partition's recovery at its owner's activation, read before the writer stores
// anything: the chains of recovery records the writer read beside ENVOY_MAILBOXES' identity, read
// again first where a writer hold may have come since; the acquisition's checkpoint witnessed
// after its owner-key CAS, whose rewrite's sequence it answers as Witness; and ENVOY_NOTIFICATIONS'
// first and last sequences at its leader, from the information the writer read beside the chains
// where this is the first recovery since that read, and read again otherwise. A changed
// envoy_fanout identity stops the owner.
//
// A restore is owed where the checkpoint names another identity of ENVOY_NOTIFICATIONS or of
// ENVOY_MAILBOXES than the stream's now, or where envoy_fanout's restore took the checkpoint back:
// the checkpoint is stored at or below that restore's restored_through. The rebuild then starts
// after the lowest of: the checkpoint, mapped through ENVOY_NOTIFICATIONS' chain to its identity
// now, so no checkpoint of an old identity is reused for the sequences its restore lets the stream
// reuse; and, for a new mailbox identity, the source position the partition's newest copy at or
// below that stream's restored_through records, so the rebuild never starts after a checkpoint newer
// than the mailbox stream. An identity of either stream that no chain of records links to the
// checkpoint's leaves the rebuild to start before the first source the stream holds. Where
// retention took sources after that start, the rebuild starts before the first one left, behind a
// retention marker.
func (w *CopyWriter) Recover(ctx context.Context) (*Recovery, error) {
	if err := w.owner.Err(); err != nil {
		return nil, err
	}
	w.mu.Lock()
	err := w.readAfterHold(ctx)
	streams, tail := w.streams, w.tail
	w.tail = nil
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	read, witness, acquired := w.owner.acquiredCheckpoint()
	if !acquired {
		return nil, errors.New("store: recovery has no acquired checkpoint")
	}
	if streams.state.Identity != w.owner.stateRead.identity {
		return nil, w.owner.stop(ErrRestored, errors.New("state identity changed after acquisition"))
	}
	rec, err := w.recoverFrom(ctx, streams, tail, read, nil)
	if err != nil {
		return nil, err
	}
	rec.Witness = witness
	return rec, nil
}

// Restored reports whether the writer read, after a writer hold, a recovery record it did not
// read at its owner's activation or last in-place recovery: a restore the live owner recovers from
// in place (RecoverInPlace) before its next write. It stops nothing; until that recovery every
// store answers ErrRecoverInPlace.
func (w *CopyWriter) Restored(ctx context.Context) (bool, error) {
	if err := w.owner.Err(); err != nil {
		return false, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.readAfterHold(ctx); err != nil && !errors.Is(err, ErrRecoverInPlace) {
		return false, err
	}
	return w.restored, nil
}

// RecoverInPlace is the live owner's recovery from a restore it read after a writer hold
// (Restored), under its own term: it reads both fences at their streams' leaders, and the owner key
// at envoy_fanout's, first and stops the owner (ErrRestored) unless each still holds the owner's
// own version, its revision for the owner key, since a restore or a takeover may have replaced it;
// then takes the chains and ENVOY_MAILBOXES' identity as they stand now as the writer's, and
// answers the recovery as Recover does, except that the rebuild ends at reached, the source the
// owner had reached, mapped through ENVOY_NOTIFICATIONS' chain and so never above a restore's
// restored_through on the way.
func (w *CopyWriter) RecoverInPlace(ctx context.Context, reached protocol.Position) (*Recovery, error) {
	if err := w.owner.Err(); err != nil {
		return nil, err
	}
	if err := w.owner.checkFences(ctx); err != nil {
		return nil, err
	}
	if err := w.owner.checkOwnerKey(ctx); err != nil {
		return nil, err
	}
	w.mu.Lock()
	err := w.acceptRestore(ctx)
	streams, tail := w.streams, w.tail
	w.tail = nil
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	read, err := readCheckpoint(ctx, w.owner.h, w.owner.log, w.owner.cfg.Partition)
	if err != nil {
		return nil, err
	}
	return w.recoverFrom(ctx, streams, tail, read, &reached)
}

// recoverFrom is the recovery from streams, the chains the writer read, tail, ENVOY_NOTIFICATIONS'
// information read beside them, nil to read it now, and read, the partition's checkpoint: Recover's
// for a restarted owner, whose rebuild ends at its checkpoint, and RecoverInPlace's for a live one,
// whose rebuild ends at reached. Past that boundary the owner copies as it does any source.
func (w *CopyWriter) recoverFrom(ctx context.Context, streams recoveryStreams, tail *bus.StreamStatus, read storedCheckpoint, reached *protocol.Position) (*Recovery, error) {
	checkpoint := read.value
	if tail == nil {
		status, err := w.owner.h.status(ctx, bus.Stream, "")
		if err != nil {
			return nil, err
		}
		tail = &status
	}
	floor := max(tail.FirstSequence, 1) - 1
	source := streams.notifications
	rec := &Recovery{Chain: source, Checkpoint: checkpoint, After: protocol.Position{StreamID: source.Identity, Seq: floor}}
	restored := false
	var err error
	if checkpoint != nil {
		if restored, err = w.recoverCheckpoint(ctx, rec, streams, *checkpoint, floor); err != nil {
			return nil, err
		}
	}
	if link, ok := streams.state.Restore(); ok && read.stored <= link.RestoredThrough {
		restored = true
		rec.Restores = append(rec.Restores, link)
	}
	if rec.After.Seq < floor {
		rec.Gaps = append(rec.Gaps, retentionGap(source.Identity, rec.After.Seq+1))
		rec.After.Seq = floor
	}
	rec.Through = rec.After.Seq
	boundary := reached
	if boundary == nil && checkpoint != nil {
		boundary = &protocol.Position{StreamID: checkpoint.SourceStreamID, Seq: checkpoint.SourceSeq}
	}
	if restored && boundary != nil {
		rec.Through = max(mapBoundary(source, *boundary), rec.After.Seq)
	}
	return rec, nil
}

// RetentionFloor is the sequence before ENVOY_NOTIFICATIONS' first, read at the stream's leader:
// every source at or below it has left the stream.
func (w *CopyWriter) RetentionFloor(ctx context.Context) (uint64, error) {
	tail, err := w.owner.h.status(ctx, bus.Stream, "")
	if err != nil {
		return 0, err
	}
	return max(tail.FirstSequence, 1) - 1, nil
}

// StoreRetentionGap stores, in each registered mailbox of the partition as arm's core holds it,
// the retention marker recoverFrom owes where retention passed a checkpoint, for a live owner's gap
// that starts at gap: every source from gap through one at or below RetentionFloor left the stream
// before the owner took it.
func (w *CopyWriter) StoreRetentionGap(ctx context.Context, arm RebuildArm, gap protocol.Position) error {
	return w.storeInRegistered(ctx, arm, []Marker{retentionGap(gap.StreamID, gap.Seq)})
}

// retentionGap is the retention marker of a gap that starts at the source of identity at seq.
func retentionGap(identity string, seq uint64) Marker {
	return Marker{Kind: native.GapKindRetention, Gap: protocol.Position{StreamID: identity, Seq: seq}}
}

// mapBoundary is boundary, a source position, under chain's identity: unchanged under that
// identity, and otherwise mapped through chain's restores, at the lower of its sequence and each
// restored_through on the way; 0 where no chain of records links its identity to chain's.
func mapBoundary(chain listenerwire.RecoveryChain, boundary protocol.Position) uint64 {
	if boundary.StreamID == chain.Identity {
		return boundary.Seq
	}
	seq, _ := chain.Map(boundary.StreamID, boundary.Seq)
	return seq
}

// recoverCheckpoint sets rec's start, restores and gaps from the partition's checkpoint and the
// chains of both streams, and reports whether a restore of either stream is owed: rec.After is the
// checkpoint, mapped to ENVOY_NOTIFICATIONS' identity now, lowered for a new ENVOY_MAILBOXES
// identity to before the source of the partition's newest copy the restored stream holds, and
// floor, before the first source the stream holds, where no chain links the checkpoint's identity
// of either stream to the one now.
func (w *CopyWriter) recoverCheckpoint(ctx context.Context, rec *Recovery, streams recoveryStreams, checkpoint listenerwire.FanoutCheckpoint, floor uint64) (bool, error) {
	source, mailboxes := streams.notifications, streams.mailboxes
	restored := false
	after := checkpoint.SourceSeq
	var sourceGap *Marker
	if checkpoint.SourceStreamID != source.Identity {
		restored = true
		gap := Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: checkpoint.SourceStreamID, Seq: checkpoint.SourceSeq + 1}}
		links, linked := source.Path(checkpoint.SourceStreamID)
		if linked {
			through := lowestRestoredThrough(links)
			after = min(checkpoint.SourceSeq, through)
			gap.Gap.Seq = max(checkpoint.SourceSeq, through) + 1
		} else {
			after = floor
			links = restores(source)
		}
		rec.Restores = append(rec.Restores, links...)
		sourceGap = &gap
	}
	if checkpoint.MailboxStreamID != mailboxes.Identity {
		restored = true
		gap := Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: mailboxes.Identity, Seq: 1}}
		start := floor
		links, linked := mailboxes.Path(checkpoint.MailboxStreamID)
		through := lowestRestoredThrough(links)
		if !linked {
			links = restores(mailboxes)
			if len(links) > 0 {
				through, linked = links[0].RestoredThrough, true
			}
		}
		if linked {
			gap.Gap.Seq = links[0].RestoredThrough + 1
			newest, held, found, err := newestCopy(ctx, w.client, w.owner.cfg.Partition, through)
			if err != nil {
				return false, err
			}
			if mapped, ok := source.Map(newest.StreamID, newest.Seq); found && ok && mapped > 0 {
				start = mapped - 1
				rec.held = held
			}
		}
		rec.Restores = append(rec.Restores, links...)
		rec.Gaps = append(rec.Gaps, gap)
		after = min(after, start)
	}
	if sourceGap != nil {
		rec.Gaps = append(rec.Gaps, *sourceGap)
		rec.sourceGap = len(rec.Gaps)
	}
	rec.After.Seq = after
	return restored, nil
}

// RebuildArm is the owner's arm as a rebuild drives it, with the core it recovered for the rebuild:
// the core takes the recovery's After as its State.Applied and its Chain as its Config.Recovery.
type RebuildArm interface {
	// Process processes src, the partition's next source, as the arm processes each source it
	// takes: it fills a context record's value through its adapter of the stored record, decides
	// src with its core, a source on a writer's lane through DecideLaneSource, which the rebuild
	// hands it with no header block, resolves any read the core holds src for, and stores each copy
	// and marker src owes with the writer, in the order owed.
	Process(ctx context.Context, src protocol.Source) error
	// State is the core's state as of the last source it decided.
	State() protocol.State
	// Partitions is the partition count the arm's partition is one of (native.FanoutPartition), by
	// which the rebuild finds the partition's head keys.
	Partitions() uint32
}

// Rebuild rebuilds the partition's copies from rec, the recovery Recover or RecoverInPlace
// answered, through arm: StartRebuild, then each Step until the rebuild is done. An error leaves the
// rest unstored, so the activation that recovers next rebuilds again.
func (w *CopyWriter) Rebuild(ctx context.Context, rec *Recovery, arm RebuildArm) error {
	r, err := w.StartRebuild(ctx, rec, arm)
	if err != nil {
		return err
	}
	for {
		done, err := r.Step(ctx)
		if err != nil {
			w.setHeld(nil)
			return err
		}
		if done {
			return nil
		}
	}
}

// Rebuilding is a rebuild under way from a recovery (StartRebuild), which its owner's arm drives
// one source at a time (Step).
type Rebuilding struct {
	w    *CopyWriter
	rec  *Recovery
	arm  RebuildArm
	next uint64
	done bool
}

// StartRebuild starts the rebuild of the partition's copies from rec through arm: it stores rec's
// gap markers in each registered mailbox of the partition, as arm's core holds it, in rec's order,
// and the stream_replaced marker of a replaced identity of ENVOY_NOTIFICATIONS also in each context
// of the partition whose head key holds a head, a registration, a follow, an unfollow, a
// retirement or a loss mark, whether or not the core applied it, read before the first copy at
// the bucket stream's leader on the owner's storage connection (HeadAttempt.PartitionHeads), a
// bucket whose stream does not exist holding none; and takes the copies the restored mailbox
// stream holds (Recovery.held) as stored until the rebuild is done. Each store is the writer's: a
// copy of the source the restored mailbox stream's newest copy of the partition names, which that
// stream holds at or below its restored tail, is taken as stored there, since a restored stream's
// duplicate window need not hold its id; and any other copy is stored under its copy id.
func (w *CopyWriter) StartRebuild(ctx context.Context, rec *Recovery, arm RebuildArm) (*Rebuilding, error) {
	registered, err := registeredMailboxes(arm)
	if err != nil {
		return nil, err
	}
	for i, m := range rec.Gaps {
		mailboxes := registered
		if i+1 == rec.sourceGap {
			if mailboxes, err = w.headMailboxes(ctx, arm, registered); err != nil {
				return nil, err
			}
		}
		if err := w.storeIn(ctx, mailboxes, m); err != nil {
			return nil, err
		}
	}
	w.setHeld(rec.held)
	return &Rebuilding{w: w, rec: rec, arm: arm, next: rec.After.Seq + 1}, nil
}

func (w *CopyWriter) headMailboxes(ctx context.Context, arm RebuildArm, registered []string) ([]string, error) {
	reader := &HeadAttempt{o: w.owner, h: w.owner.h}
	keys, err := reader.PartitionHeads(ctx, w.owner.cfg.Partition, arm.Partitions())
	switch {
	case errors.Is(err, bus.ErrNoStream):
		keys = nil
	case err != nil:
		return nil, fmt.Errorf("store: read the head keys of partition %d before the stream_replaced marker: %w", w.owner.cfg.Partition, err)
	}
	mailboxes := slices.Clone(registered)
	for _, key := range keys {
		if key.Head == nil {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(mailboxes, mailbox) {
			mailboxes = append(mailboxes, mailbox)
		}
	}
	slices.Sort(mailboxes)
	return mailboxes, nil
}

// Step hands the arm the next message of ENVOY_NOTIFICATIONS after the last it handed, through
// rec.Through, read at the stream's leader, as a source of rec.Chain's identity, and reports false;
// once the rebuild has passed rec.Through, it stores a rebuild_complete marker of each recovery id
// of rec.Restores in each registered mailbox, after the rebuilt copies, and reports true from then
// on. An error leaves the step to be taken again. The rebuild passes rec.Through only at a read
// that returns a message above it: Through is a sequence the stream committed, and at an
// activation this term's copy fence version lies above it, so a "no message" answer at or below
// Through decides nothing (ErrUndecided).
func (r *Rebuilding) Step(ctx context.Context) (bool, error) {
	if r.done {
		return true, nil
	}
	if err := r.w.owner.Err(); err != nil {
		return false, err
	}
	if r.next <= r.rec.Through {
		msg, err := r.w.client.NextBySubject(ctx, bus.Stream, ">", r.next)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return false, fmt.Errorf("store: %w: the read of the source at %d to rebuild answered no message at or below the restore boundary %d: %w", ErrUndecided, r.next, r.rec.Through, err)
		case err != nil:
			return false, fmt.Errorf("store: read the source at %d to rebuild: %w", r.next, err)
		case msg.Sequence <= r.rec.Through:
			src := protocol.Source{
				StreamID: r.rec.Chain.Identity, Seq: msg.Sequence, Subject: msg.Subject,
				StoredAt: msg.Time, Header: msg.Header, Data: msg.Data,
			}
			if err := r.arm.Process(ctx, src); err != nil {
				return false, fmt.Errorf("store: rebuild the source at %d: %w", msg.Sequence, err)
			}
			r.next = msg.Sequence + 1
			return false, nil
		}
		r.next = r.rec.Through + 1
	}
	var completes []Marker
	for _, link := range r.rec.Restores {
		m := Marker{Kind: native.MarkerRebuildComplete, RecoveryID: link.RecoveryID}
		if !slices.Contains(completes, m) {
			completes = append(completes, m)
		}
	}
	if err := r.w.storeInRegistered(ctx, r.arm, completes); err != nil {
		return false, err
	}
	r.w.setHeld(nil)
	r.done = true
	return true, nil
}

// setHeld sets the copies the rebuild under way takes as stored (Recovery.held); nil outside one.
func (w *CopyWriter) setHeld(held map[string]uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held = held
}

// storeInRegistered stores each of markers in each registered mailbox of the partition, as arm's
// core holds it now, in ascending order of context, each marker in every mailbox before the next.
func (w *CopyWriter) storeInRegistered(ctx context.Context, arm RebuildArm, markers []Marker) error {
	if len(markers) == 0 {
		return nil
	}
	mailboxes, err := registeredMailboxes(arm)
	if err != nil {
		return err
	}
	for _, m := range markers {
		if err := w.storeIn(ctx, mailboxes, m); err != nil {
			return err
		}
	}
	return nil
}

func registeredMailboxes(arm RebuildArm) ([]string, error) {
	state := arm.State()
	var mailboxes []string
	for _, key := range slices.SortedFunc(maps.Keys(state.Contexts), func(a, b protocol.ContextKey) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Context, b.Context))
	}) {
		if state.Contexts[key].Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return nil, err
		}
		mailboxes = append(mailboxes, mailbox)
	}
	return mailboxes, nil
}

func (w *CopyWriter) storeIn(ctx context.Context, mailboxes []string, m Marker) error {
	for _, mailbox := range mailboxes {
		m.Mailbox = mailbox
		if _, err := w.StoreMarker(ctx, m); err != nil {
			return fmt.Errorf("store: store the %s marker in %s: %w", m.Kind, mailbox, err)
		}
	}
	return nil
}

// newestCopyWindow is how many sequences of ENVOY_MAILBOXES newestCopy reads first below the
// sequence it starts at, doubling each time it has not found every copy it looks for there.
const newestCopyWindow = 64

// heldCopy is one of the partition's copies a session mailbox holds: the source position it
// records, its copy id and its sequence.
type heldCopy struct {
	source protocol.Position
	id     string
	seq    uint64
}

// newestCopy is the source position the partition's newest copy at or below seq in ENVOY_MAILBOXES
// records (Envoy-Source-Stream-Id and Envoy-Source-Seq), with the sequence of each of the
// partition's copies of that source at or below seq, by copy id; false where the stream holds no
// copy of the partition there. A copy is the partition's when its stored header names the
// partition's mailbox fence as its condition, and a marker is no copy (partitionCopy), though a
// registration marker records its registration record's position. An owner stores the copies of
// its sources in their order, so every copy of that source lies above the partition's newest copy
// of an earlier one. It reads the session mailboxes' messages at the stream's leader,
// in stream order, in windows below seq that double in width, down to a copy of an earlier source.
func newestCopy(ctx context.Context, client *bus.Client, partition uint32, seq uint64) (protocol.Position, map[string]uint64, bool, error) {
	fence := native.MailboxFenceSubject(uint64(partition))
	var newest protocol.Position
	held := map[string]uint64{}
	found := false
	for high, width := seq, uint64(newestCopyWindow); high > 0; width *= 2 {
		low := uint64(1)
		if high > width {
			low = high - width + 1
		}
		var copies []heldCopy
		for next := low; next <= high; {
			msg, err := client.NextBySubject(ctx, native.MailboxStream, native.SessionMailboxPrefix+">", next)
			if errors.Is(err, bus.ErrNoMessage) {
				break
			}
			if err != nil {
				return protocol.Position{}, nil, false, fmt.Errorf("store: read %s at %d for the partition's newest copy: %w", native.MailboxStream, next, err)
			}
			if msg.Sequence > high {
				break
			}
			if c, ok := partitionCopy(msg, fence); ok {
				copies = append(copies, c)
			}
			next = msg.Sequence + 1
		}
		if !found && len(copies) > 0 {
			newest, found = copies[len(copies)-1].source, true
		}
		for i := len(copies) - 1; i >= 0; i-- {
			if copies[i].source != newest {
				return newest, held, true, nil
			}
			held[copies[i].id] = copies[i].seq
		}
		high = low - 1
	}
	return newest, held, found, nil
}

// partitionCopy is msg, a message of a session mailbox, as a copy conditional on fence: the source
// position it records, its copy id, its Nats-Msg-Id with no envoy-fanout: before it and no nonce
// after it, and its sequence; false for a marker or another partition's copy.
func partitionCopy(msg bus.SubjectMessage, fence string) (heldCopy, bool) {
	header := nats.Header(msg.Header)
	if header.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != fence || header.Get(native.HeaderPublicationDigest) == "" {
		return heldCopy{}, false
	}
	stream := header.Get(native.HeaderSourceStreamID)
	seq, ok := native.ParseSequence(header.Get(native.HeaderSourceSeq))
	id, isFanout := strings.CutPrefix(header.Get(jetstream.MsgIDHeader), native.FanoutMsgIDPrefix)
	id, _, _ = strings.Cut(id, ":")
	if !ok || !native.ValidStreamID(stream) || !isFanout || id == "" {
		return heldCopy{}, false
	}
	return heldCopy{source: protocol.Position{StreamID: stream, Seq: seq}, id: id, seq: msg.Sequence}, true
}
