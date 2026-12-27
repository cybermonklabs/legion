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
	"sync/atomic"
	"time"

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
// Config.Recovery, stores the decision in the partition's checkpoint (OpenRebuild) and has the
// writer rebuild from it (CopyWriter.Rebuild) before it processes any later source. Its next
// checkpoint names the identities the writer reads now only once Rebuild has returned, and it
// advances to the recovered checkpoint no earlier, so an activation that stops before the rebuild
// passes Through recovers again, from the decision the checkpoint stores. Every write of the
// rebuild, its gap and rebuild_complete markers among them, is owned by the later of its own source
// and the first source past the rebuild's end as far as the rebuild knows it: past the checkpoint
// it recovers from or the source a live owner had reached (RecoverInPlace), and past Through once
// the rebuild has read it. A commit during a rebuild in place names the source the owner had
// reached, and an activation's commit names the rebuild's progress, so a nonce key a rebuild's
// write needs settles with no checkpoint a commit during the rebuild names while the write is still
// owed, and an owner that recovers the partition before then stores that write again under the
// same nonce.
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
	// Through is the restore boundary: ENVOY_NOTIFICATIONS' last sequence, which the rebuild reads
	// once every value envoy_context_records held when it started has landed in the stream
	// (Rebuilding.Step), never below After; until then it is After, and OpenRebuild names no
	// through. The rebuild copies every source up to it, rebuilt or new, before any
	// rebuild_complete marker. Where no restore is owed it is After, and the rebuild decides nothing.
	Through uint64
	// Restores are the recovery records of the restores the rebuild recovers from, the newest of
	// each stream's chain, each recovery id a rebuild_complete marker's once the rebuild passes
	// Through. An earlier restore on a stream's path writes none: the newest one's rebuild takes its
	// place.
	Restores []listenerwire.RecoveryLink
	// Gaps are the gap markers owed before any later copy, each with no mailbox, in order, each in
	// every registered mailbox of the partition: a stream_replaced marker naming ENVOY_MAILBOXES' new
	// identity at the first sequence past its restored tail; a stream_replaced marker naming
	// ENVOY_NOTIFICATIONS' new identity, after a restore replaced the identity the checkpoint names,
	// at the first sequence the restore may have lost that the partition never decided (replaced);
	// and a retention marker at the first source after the checkpoint that the stream no longer
	// holds. Each marker names the identity its restore gave the stream, so a second restore's marker
	// has another id than the first's, and lands, though both start at the same sequence.
	Gaps    []Marker
	held    map[string]uint64
	mailbox *mailboxRecovery
	start   *recoveryStart
	// replaced is the stream_replaced marker of a restore of ENVOY_NOTIFICATIONS, nil for
	// none, which the rebuild also owes each context of the partition whose head key holds a head
	// and that its core does not hold as registered at its start (StartRebuild); also where the
	// stored rebuild has settled sources past its start and owes no gap marker before them.
	replaced  *Marker
	above     uint64
	open      *listenerwire.FanoutOpenRebuild
	waitSince time.Time
	// reached is the source position of the checkpoint the recovery read, or the source a live
	// owner had reached (RecoverInPlace): no write of the rebuild settles at or below it (owning).
	reached uint64
	below   bool
}

// owning is the source that owns every write of the rebuild that no later source owns: the first
// source past the rebuild's end as far as the rebuild knows it, past Through and past reached.
func (r *Recovery) owning() uint64 { return max(r.Through, r.reached) + 1 }

// OpenRebuild is the rebuild the recovery decided from a restore, as the partition's checkpoint
// stores it (listenerwire.FanoutCheckpoint.OpenRebuild) from before the rebuild's first marker until
// the rebuild has passed Through: the one the recovered checkpoint holds where no later restore
// replaced it, the recovery's own decision where a restore is owed otherwise, and nil where none
// is. The arm stores it before StartRebuild and keeps it in each commit until the rebuild has
// ended, each with the last settled source the commit's stored state covers as its progress,
// after which a new owner resumes. During a rebuild in place, progress is capped at the
// acceptance-time settled source mapped into the rebuild's stream, so it passes no source whose
// state the checkpoint lacks or whose copies its mailbox identity lacks.
func (r *Recovery) OpenRebuild() *listenerwire.FanoutOpenRebuild { return r.open }

// BelowFirst reports whether ENVOY_NOTIFICATIONS no longer holds its first source, and the
// partition has no checkpoint or the recovered checkpoint is below the stream's first sequence: the
// owner then reads every head key of its partition (Owner.ReadStartHeads) and sets each context's
// state at the first retained source (HeadRecords.StartState) before it copies a source.
func (r *Recovery) BelowFirst() bool { return r.below }

// StoreOpenRebuild commits checkpoint, the partition's checkpoint as the owner's activation
// recovered it, carrying the rebuild the recovery decided (Recovery.OpenRebuild) or the start of
// the start's wait for its head values to land (FanoutCheckpoint.StartWaitSince), as a state batch
// of the checkpoint alone, before the rebuild's first marker: an owner that recovers the partition
// before the rebuild passes its boundary, or before the wait ends, on any replica, finds them
// there. The checkpoint names the position before the restore, so the batch sets no floor for the
// owner's Advance, whose first checkpoint names the rebuild's end. It refuses once the owner has
// advanced, and a batch that fails answers as Owner.Checkpoint's does.
func (w *CopyWriter) StoreOpenRebuild(ctx context.Context, checkpoint listenerwire.FanoutCheckpoint) error {
	o := w.owner
	o.writes.Lock()
	defer o.writes.Unlock()
	o.mu.Lock()
	if stop := o.stopped.Load(); stop != nil {
		o.mu.Unlock()
		return stop
	}
	if len(o.pending) != 0 || o.acceptedStream != "" {
		o.mu.Unlock()
		return fmt.Errorf("store: partition %d's owner stores an open rebuild only before its first advance", o.cfg.Partition)
	}
	checkpoint.Unknown = o.unknown
	encoded, err := listenerwire.EncodeFanout(checkpoint)
	o.mu.Unlock()
	if err != nil {
		return err
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return err
	}
	if err := o.commitOwnedLocked(ctx, "store the open rebuild", []batchEntry{{key: listenerwire.CheckpointKey(o.cfg.Partition), value: encoded}}); err != nil {
		return err
	}
	o.mu.Lock()
	o.committedCheckpoint = encoded
	o.mu.Unlock()
	return nil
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
// retention marker. The rebuild reads its boundary itself (Rebuilding.Step). Of the restores on
// each stream's way from the checkpoint it owes rebuild_complete for the newest alone.
//
// Where the checkpoint holds an open rebuild (listenerwire.FanoutOpenRebuild) that no later restore
// replaced, the recovery takes its start, restores and gaps, and its boundary where it holds one,
// as stored, whichever replica recovers, and decides none of them again; without a boundary the
// rebuild reads one again. A later restore replaces it: ENVOY_NOTIFICATIONS under another identity
// than the stored one, or a restore the recovery owes now whose recovery id the stored rebuild
// does not name. Where the stored rebuild has settled sources past its start (progress), the
// rebuild starts after them and owes no gap marker, since it stored each one before its first
// copy; it never starts after the checkpoint's position, which a commit during a rebuild in place
// sets to the source the owner had reached, above the rebuild's own reach. The boundary's wait
// counts from the stored rebuild's wait_since while its boundary is unread, whether the recovery
// keeps that rebuild or a later restore replaces it, so no change of owner restarts it; otherwise
// from this recovery's read (RebuildArm.BoundaryWait).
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

// HoldMarks are conn's marks of a writer hold, which the copy writer reads its recovery records
// again after (Restored): how often conn reconnected, and the last permissions violation the server
// reported on it, nil for none. An owner that reads the bucket's epoch after each writer hold
// compares them with the marks of its last read.
func HoldMarks(conn *nats.Conn) (uint64, error) {
	return holdMarksOf(conn)
}

// RecoverInPlace is the live owner's recovery from a restore it read after a writer hold
// (Restored), under its own term: it reads both fences at their streams' leaders, and the owner key
// at envoy_fanout's, first and stops the owner (ErrRestored) unless each still holds the owner's
// own version, its revision for the owner key, since a restore or a takeover may have replaced it;
// then takes the chains and ENVOY_MAILBOXES' identity as they stand now as the writer's, and
// answers the recovery as Recover does from the checkpoint the partition last committed: its
// boundary is ENVOY_NOTIFICATIONS' last sequence read now, whatever source the owner had reached.
// reached, the source the owner had reached, places only the source that owns the rebuild's writes
// (Recovery), since a commit during the rebuild names it. The recovery owes a restore of
// envoy_fanout only where the checkpoint read is one the restore put back, so a checkpoint an
// ordinary commit stored after the restore hides it; the owner's arm reads the partition's state keys
// at a new witness after each recovery in place, whatever it owes (WitnessRepair, ReadState), and
// makes them what its own state holds (CommitRepair).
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
// for a restarted owner, whose rebuild's writes settle past its checkpoint, and RecoverInPlace's for
// a live one, whose rebuild's writes settle past reached. Past its boundary the owner copies as it
// does any source.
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
	rec := &Recovery{Chain: source, Checkpoint: checkpoint, After: protocol.Position{StreamID: source.Identity, Seq: floor}, waitSince: w.owner.clock.Now()}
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
	rec.below = floor > 0 && (checkpoint == nil || rec.After.Seq < floor)
	if rec.After.Seq < floor {
		rec.Gaps = append(rec.Gaps, retentionGap(source.Identity, rec.After.Seq+1))
		rec.After.Seq = floor
	}
	rec.Through = rec.After.Seq
	switch {
	case reached != nil:
		rec.reached = reached.Seq
	case checkpoint != nil:
		rec.reached = checkpoint.SourceSeq
	}
	if checkpoint != nil && checkpoint.OpenRebuild != nil {
		prior := checkpoint.OpenRebuild
		if prior.Through == nil && !prior.WaitSince.IsZero() {
			rec.waitSince = prior.WaitSince
		}
		if links, kept := keptRebuild(*checkpoint.OpenRebuild, streams, rec.Restores); kept {
			rec.keep(checkpoint.OpenRebuild, links, streams)
			if rec.mailbox == nil {
				if floor := checkpoint.OpenCopyFloorSeq; floor != nil && checkpoint.MailboxStreamID == streams.mailboxes.Identity {
					status, err := w.owner.h.status(ctx, native.MailboxStream, "")
					if err != nil {
						return nil, err
					}
					rec.mailbox = &mailboxRecovery{floor: *floor, through: status.LastSequence, identity: streams.mailboxes.Identity, links: streams.mailboxes.Links()}
				}
			}
			if rec.mailbox != nil && rec.start == nil {
				rec.start = &recoveryStart{log: w.owner.log, partition: w.owner.cfg.Partition, restoredThrough: rec.mailbox.through, resumed: true}
			}
			if err := w.walkRecovery(ctx, rec); err != nil {
				return nil, err
			}
			return rec, nil
		}
	}
	if restored {
		rec.open = rec.decision()
	}
	if err := w.walkRecovery(ctx, rec); err != nil {
		return nil, err
	}
	return rec, nil
}

func keptRebuild(open listenerwire.FanoutOpenRebuild, streams recoveryStreams, owed []listenerwire.RecoveryLink) ([]listenerwire.RecoveryLink, bool) {
	if open.StreamID != streams.notifications.Identity {
		return nil, false
	}
	for _, link := range owed {
		if !slices.Contains(open.RecoveryIDs, link.RecoveryID) {
			return nil, false
		}
	}
	links := make([]listenerwire.RecoveryLink, 0, len(open.RecoveryIDs))
	for _, id := range open.RecoveryIDs {
		link, ok := streams.link(id)
		if !ok {
			return nil, false
		}
		links = append(links, link)
	}
	return links, true
}

func (s recoveryStreams) link(recoveryID string) (listenerwire.RecoveryLink, bool) {
	for _, chain := range []listenerwire.RecoveryChain{s.notifications, s.mailboxes, s.state} {
		for _, link := range chain.Links() {
			if link.RecoveryID == recoveryID {
				return link, true
			}
		}
	}
	return listenerwire.RecoveryLink{}, false
}

func (r *Recovery) keep(open *listenerwire.FanoutOpenRebuild, links []listenerwire.RecoveryLink, streams recoveryStreams) {
	mailboxes := streams.mailboxes.Identity
	r.After = protocol.Position{StreamID: open.StreamID, Seq: open.After}
	r.Restores, r.Gaps, r.replaced, r.open, r.above = links, nil, nil, open, 0
	for _, link := range links {
		if slices.Contains(streams.mailboxes.Links(), link) {
			r.above = link.RestoredThrough
		}
	}
	progressed := open.Progress != nil && *open.Progress > open.After
	if progressed {
		r.After.Seq = *open.Progress
	}
	for _, gap := range open.Gaps {
		m := Marker{Kind: string(gap.Kind), Gap: protocol.Position{StreamID: gap.StreamID, Seq: gap.FirstSeq}}
		if gap.Kind == listenerwire.FanoutRebuildGapKindStreamReplaced && gap.StreamID != mailboxes {
			r.replaced = &m
		}
		if !progressed {
			r.Gaps = append(r.Gaps, m)
		}
	}
	r.Through = r.After.Seq
	if open.Through != nil {
		r.Through = max(*open.Through, r.After.Seq)
	}
}

func (r *Recovery) bounded() bool { return r.open == nil || r.open.Through != nil }

func (r *Recovery) bound(last uint64) {
	r.Through = max(last, r.After.Seq)
	through := r.Through
	open := *r.open
	open.Through = &through
	r.open = &open
}

func (r *Recovery) decision() *listenerwire.FanoutOpenRebuild {
	open := &listenerwire.FanoutOpenRebuild{StreamID: r.Chain.Identity, After: r.After.Seq, WaitSince: r.waitSince}
	for _, link := range r.Restores {
		if !slices.Contains(open.RecoveryIDs, link.RecoveryID) {
			open.RecoveryIDs = append(open.RecoveryIDs, link.RecoveryID)
		}
	}
	for _, m := range r.Gaps {
		open.Gaps = append(open.Gaps, listenerwire.FanoutRebuildGap{Kind: listenerwire.FanoutRebuildGapKind(m.Kind), StreamID: m.Gap.StreamID, FirstSeq: m.Gap.Seq})
	}
	return open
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
		gap := Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: source.Identity, Seq: checkpoint.SourceSeq + 1}}
		links, linked := source.Path(checkpoint.SourceStreamID)
		if linked {
			through := lowestRestoredThrough(links)
			after = min(checkpoint.SourceSeq, through)
			gap.Gap.Seq = max(checkpoint.SourceSeq, through) + 1
		} else {
			after = floor
			links = restores(source)
		}
		rec.Restores = append(rec.Restores, links[:min(len(links), 1)]...)
		sourceGap = &gap
	}
	if checkpoint.MailboxStreamID != mailboxes.Identity {
		restored = true
		gap := Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: mailboxes.Identity, Seq: 1}}
		start := floor
		links, linked := mailboxes.Path(checkpoint.MailboxStreamID)
		if !linked {
			links = restores(mailboxes)
			if len(links) > 0 {
				linked = true
			}
		}
		if linked {
			gap.Gap.Seq = links[0].RestoredThrough + 1
			rec.above = links[0].RestoredThrough
			rec.start = &recoveryStart{log: w.owner.log, partition: w.owner.cfg.Partition, restoredThrough: links[0].RestoredThrough}
			start, walkFloor, err := w.recoveryPoint(ctx, source, links, floor, rec.start)
			if err != nil {
				return false, err
			}
			rec.mailbox = &mailboxRecovery{floor: walkFloor, through: links[0].RestoredThrough, identity: mailboxes.Identity, links: links}
			after = min(after, start)
		}
		rec.Restores = append(rec.Restores, links[:min(len(links), 1)]...)
		rec.Gaps = append(rec.Gaps, gap)
		if !linked {
			after = min(after, start)
		}
	}
	if sourceGap != nil {
		rec.Gaps = append(rec.Gaps, *sourceGap)
		rec.replaced = sourceGap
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
	// StoreBoundary stores the open rebuild with its boundary (Recovery.OpenRebuild) in the
	// partition's checkpoint, unless the checkpoint holds it already. The rebuild calls it before
	// its first rebuild_complete marker, so an owner that recovers the partition after that marker
	// passes the same boundary and never stores rebuild_complete at a later one.
	StoreBoundary(ctx context.Context) error
	// BoundaryWait reports how long the rebuild has waited for its boundary: from the wait's start
	// (FanoutOpenRebuild.WaitSince, which Recover keeps across owners) to now, on the owner's clock,
	// while the boundary is unread, and 0 once it is read or the wait ends with the owner's stop or
	// ctx's end. The rebuild calls it from its read of the boundary, which runs beside its steps, so
	// it must be safe to call from another goroutine.
	BoundaryWait(wait time.Duration)
	// HeldSession reports whether session sid is held, so its mailboxes take the rebuild's end phase
	// at its hold's release (OweEndPhase), never at the rebuild's end.
	HeldSession(sid string) bool
	// OweEndPhase hands the arm end, the rebuild's end phase, before the rebuild stores it in any
	// mailbox: each held session's mailboxes take it at the session's release, in source order at
	// end.Boundary, and so does the session of each context of unmarked, registered but with a state
	// that cannot give its registration marker, which the arm holds from the source after
	// end.Boundary with an error that names the context. A step taken again calls it again with the
	// same end.
	OweEndPhase(ctx context.Context, end EndPhase, unmarked []protocol.ContextKey) error
}

// EndPhase is a rebuild's end phase as a held session's mailboxes take it at the session's release
// (RebuildArm.OweEndPhase): at the restore boundary, the end-phase registration marker of each
// context's registration in force at the boundary (RegistrationMarker), then a rebuild_complete
// marker of each of RecoveryIDs, in their order.
type EndPhase struct {
	// Boundary is the restore boundary, a position of ENVOY_NOTIFICATIONS.
	Boundary protocol.Position
	// RecoveryIDs are the recovery id of each restore the rebuild recovers from, the newest of each
	// stream's chain, in the order the rebuild stores their rebuild_complete markers.
	RecoveryIDs []string
}

// RegistrationMarker is the end-phase registration marker that st, a registered context's state,
// names in mailbox before the rebuild_complete markers of recoveryIDs: the pair and identity of
// protocol.ContextState's CutStreamID, Cut, RegistrationOrigin and RegistrationRevision, under the
// end place's own id (Marker.RebuildPlace); false where st names none.
func RegistrationMarker(st protocol.ContextState, mailbox string, recoveryIDs []string) (Marker, bool) {
	if st.Status != listenerwire.FanoutContextStatusRegistered || st.CutStreamID == "" {
		return Marker{}, false
	}
	return Marker{
		Kind: native.MarkerRegistration, Mailbox: mailbox,
		Registration:       protocol.Position{StreamID: st.CutStreamID, Seq: st.Cut},
		RegistrationOrigin: st.RegistrationOrigin, RegistrationRevision: st.RegistrationRevision,
		RebuildPlace: native.RebuildPlaceEnd, RebuildRecoveryIDs: recoveryIDs,
	}, true
}

func (r *Recovery) recoveryIDs() []string {
	var ids []string
	for _, link := range r.Restores {
		if !slices.Contains(ids, link.RecoveryID) {
			ids = append(ids, link.RecoveryID)
		}
	}
	return ids
}

// Rebuild rebuilds the partition's copies from rec, the recovery Recover or RecoverInPlace
// answered, through arm: StartRebuild, then each Step until the rebuild is done. A step that
// decides nothing (ErrUndecided), as each step at the stream's tail does until the boundary read
// beside the steps has found the boundary, is taken again headLandingPoll later on the owner's
// clock. Any other error, the owner's stop among them, and ctx's end leave the rest unstored, so
// the activation that recovers next rebuilds again.
func (w *CopyWriter) Rebuild(ctx context.Context, rec *Recovery, arm RebuildArm) error {
	r, err := w.StartRebuild(ctx, rec, arm)
	if err != nil {
		return err
	}
	for {
		done, err := r.Step(ctx)
		if errors.Is(err, ErrUndecided) {
			err = w.owner.clock.Sleep(ctx, headLandingPoll)
		}
		if err != nil {
			r.Stop()
			w.setHeld(nil, 0)
			w.setRebuilt(nil)
			w.oweReplaced(nil, nil)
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
	w        *CopyWriter
	rec      *Recovery
	arm      RebuildArm
	boundary chan uint64
	reading  atomic.Bool
	next     uint64
	done     bool
	// ctx is the rebuild's own context, under which the boundary read beside the steps runs, so a
	// step's context that ends with the step ends no read: the owner's, which ends at its stop,
	// and ended once the rebuild ends (end).
	ctx context.Context
	end context.CancelFunc

	stopping sync.Mutex
	readers  sync.WaitGroup
}

// StartRebuild starts the rebuild of the partition's copies from rec through arm: it stores rec's
// gap markers in each registered mailbox of the partition, as arm's core holds it, in rec's order;
// owes the stream_replaced marker of a restore of ENVOY_NOTIFICATIONS
// (Recovery.replaced) also to each other context of the partition whose head key holds a head, a
// registration, a follow, an unfollow, a retirement or a loss mark, read before the first copy at
// the bucket stream's leader on the owner's storage connection (HeadAttempt.PartitionHeads), a
// bucket whose stream does not exist holding none; and takes the copies the restored mailbox
// stream holds (Recovery.held) as stored until the rebuild is done. The rebuild stores an owed
// stream_replaced marker right after the first registration marker it stores in that context's
// mailbox (CopyWriter.Store), and in each mailbox where it stores none, before rebuild_complete
// (Step): a registration committed before the restore that the core applies only in the rebuild
// is marked where the delivery-promise model's lateReplacedMarker marks it. Each store is the
// writer's: a copy of the source the restored mailbox stream's newest copy of the partition names,
// which that stream holds at or below its restored tail, is taken as stored there, since a
// restored stream's duplicate window need not hold its id; and any other copy is stored under its
// copy id. After a restore of ENVOY_MAILBOXES, a registration marker the rebuild stores at the
// registration's own place takes the rebuilt place's id (Marker.RebuildPlace) with the rebuild's
// recovery ids, so it lands as a new message above restored_through though the restore kept the
// marker stored there before. A failed read or store answers its error and stores nothing more;
// the boundary is read beside the steps (Step), so nothing of it is read here.
func (w *CopyWriter) StartRebuild(ctx context.Context, rec *Recovery, arm RebuildArm) (*Rebuilding, error) {
	r := &Rebuilding{w: w, rec: rec, arm: arm, next: rec.After.Seq + 1, boundary: make(chan uint64, 1)}
	registered, err := registeredMailboxes(arm)
	if err != nil {
		return nil, err
	}
	var owed []string
	if rec.replaced != nil {
		if owed, err = w.headMailboxes(ctx, arm, registered); err != nil {
			return nil, err
		}
	}
	w.setHeld(nil, rec.owning())
	for _, m := range rec.Gaps {
		if err := w.storeIn(ctx, registered, m); err != nil {
			w.setHeld(nil, 0)
			return nil, err
		}
	}
	w.setHeld(rec.held, rec.owning())
	if rec.above > 0 {
		w.setRebuilt(rec.recoveryIDs())
	}
	w.oweReplaced(owed, rec.replaced)
	r.ctx, r.end = context.WithCancel(w.owner.Context())
	return r, nil
}

// headMailboxes are the mailboxes of the partition's contexts whose head key holds a head and that
// registered does not name, in order.
func (w *CopyWriter) headMailboxes(ctx context.Context, arm RebuildArm, registered []string) ([]string, error) {
	reader := &HeadAttempt{o: w.owner, h: w.owner.h}
	keys, err := reader.PartitionHeads(ctx, w.owner.cfg.Partition, arm.Partitions())
	switch {
	case errors.Is(err, bus.ErrNoStream):
		keys = nil
	case err != nil:
		return nil, fmt.Errorf("store: read the head keys of partition %d before the stream_replaced marker: %w", w.owner.cfg.Partition, err)
	}
	var mailboxes []string
	for _, key := range keys {
		if key.Head == nil {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(registered, mailbox) && !slices.Contains(mailboxes, mailbox) {
			mailboxes = append(mailboxes, mailbox)
		}
	}
	slices.Sort(mailboxes)
	return mailboxes, nil
}

// AwaitBoundary fixes the native rebuild boundary before later sources can arrive, without
// processing a source. It runs on the rebuild's owning goroutine, never beside Step. Cancelling
// the caller leaves the owner-lifetime landing proof and its result available to a later call,
// until the rebuild stops (Stop).
func (r *Rebuilding) AwaitBoundary(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.w.owner.Err(); err != nil {
		return err
	}
	if r.rec.bounded() {
		return nil
	}
	var through uint64
	select {
	case through = <-r.boundary:
	default:
		r.startBoundary()
		select {
		case through = <-r.boundary:
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return context.Cause(r.ctx)
		}
	}
	if err := ctx.Err(); err != nil {
		r.boundary <- through
		return err
	}
	if err := r.w.owner.Err(); err != nil {
		r.boundary <- through
		return err
	}
	r.takeBoundary(through)
	return nil
}

func (r *Rebuilding) startBoundary() {
	r.stopping.Lock()
	defer r.stopping.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	if r.reading.CompareAndSwap(false, true) {
		r.readers.Go(func() { r.awaitBoundary(r.ctx) })
	}
}

// Stop ends the boundary read beside the steps and returns once it has returned, with the wait
// reported as 0; no read starts after it. A rebuild stopped before it ended answers an error at
// each later step. Stop leaves the owner running, so a partition that closes while its rebuild
// waits for its boundary can still commit its last checkpoint.
func (r *Rebuilding) Stop() {
	r.stopping.Lock()
	r.end()
	r.stopping.Unlock()
	r.readers.Wait()
}

func (r *Rebuilding) takeBoundary(through uint64) {
	r.rec.bound(through)
	r.w.setHeld(r.rec.held, r.rec.owning())
}

// Step hands the arm the next message of ENVOY_NOTIFICATIONS after the last it handed, read at the
// stream's leader, as a source of rec.Chain's identity, and reports false, through rec.Through once
// the rebuild knows it; once the rebuild has passed rec.Through, the arm stores the open rebuild
// with that boundary (RebuildArm.StoreBoundary), and then the step stores the stream_replaced
// marker in each mailbox the rebuild still owes it (StartRebuild) and the end phase, after the
// rebuilt copies, and reports true from then on. The end phase goes in each mailbox registered
// then: the end-phase registration marker its context's state names (RegistrationMarker), always
// as a new message, at any age of the registration and with no read of its record, under an id
// that takes in the rebuild's recovery ids (Marker.RebuildPlace), so no marker stored before the
// rebuild answers it as a duplicate and a step taken again stores it once; then a rebuild_complete
// marker of each recovery id of rec.Restores. A registration whose resolved pair lies above the
// boundary gets no end-phase marker: its marker stands at that pair's own place. A held session's
// mailboxes, and those of a session with a registered context whose state names no marker, take
// the end phase at the session's release instead (RebuildArm.OweEndPhase). An error leaves the step
// to be taken again, except once the rebuild was stopped before it ended (Stop).
//
// Where rec holds no boundary yet, the step takes the boundary the read beside the steps found, if
// it has found one, and otherwise starts that read where none runs and the rebuild has not stopped
// (awaitBoundary), under the rebuild's own context, and goes on without waiting for it. That read
// checks whether every head value envoy_context_records held when it began has landed in
// ENVOY_NOTIFICATIONS: the newest record of notifications.envoy.context.> of a counted epoch names
// the newest head message's revision or a later one, read at the stream's leader, or, where none
// does, a sync record the check puts to h.sync has landed (HeadLanding). Once it has, it reads
// ENVOY_NOTIFICATIONS' last sequence at its leader as rec.Through, which the open rebuild then names
// (Recovery.OpenRebuild), so a registration committed before the restore, landed late or landed
// again, is decided before rebuild_complete. A failed read, a refused or unanswered sync put and an
// unlanded value hold the boundary and rebuild_complete alone: each step still hands the arm the
// stream's next source, the gap markers are stored, the arm commits between steps, and at the
// stream's tail the step answers ErrUndecided. The rebuild passes rec.Through only at a read that
// returns a message above it, so a read that returns no message at or below Through
// (ReadNoMessage) decides nothing (ErrUndecided).
func (r *Rebuilding) Step(ctx context.Context) (bool, error) {
	if r.done {
		return true, nil
	}
	if err := r.w.owner.Err(); err != nil {
		return false, err
	}
	if err := r.ctx.Err(); err != nil {
		return false, fmt.Errorf("store: the rebuild was stopped before its end: %w", context.Cause(r.ctx))
	}
	if !r.rec.bounded() {
		select {
		case through := <-r.boundary:
			r.takeBoundary(through)
		default:
			r.startBoundary()
		}
	}
	if !r.rec.bounded() || r.next <= r.rec.Through {
		msg, err := r.w.client.NextBySubject(ctx, bus.Stream, ">", r.next)
		err = CountUnreadable(r.w.owner.h.api.Unreadable, bus.Stream, err)
		switch {
		case ReadNoMessage(err) && !r.rec.bounded():
			return false, fmt.Errorf("store: %w: the restore boundary waits until every value %s held at the rebuild's start has landed in %s", ErrUndecided, ContextRecordsStream, bus.Stream)
		case ReadNoMessage(err):
			return false, fmt.Errorf("store: %w: the read of the source at %d to rebuild returned no message at or below the restore boundary %d: %w", ErrUndecided, r.next, r.rec.Through, err)
		case err != nil:
			return false, fmt.Errorf("store: read the source at %d to rebuild: %w", r.next, err)
		case !r.rec.bounded() || msg.Sequence <= r.rec.Through:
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
	if r.rec.open != nil {
		if err := r.arm.StoreBoundary(ctx); err != nil {
			return false, fmt.Errorf("store: store the restore boundary %d before rebuild_complete: %w", r.rec.Through, err)
		}
	}
	for _, mailbox := range r.w.owedReplaced() {
		if err := r.w.storeReplaced(ctx, mailbox); err != nil {
			return false, err
		}
	}
	if ids := r.rec.recoveryIDs(); len(ids) > 0 {
		end := EndPhase{Boundary: protocol.Position{StreamID: r.rec.Chain.Identity, Seq: r.rec.Through}, RecoveryIDs: ids}
		markers, mailboxes, unmarked, err := endPhaseMarkers(r.arm, end)
		if err != nil {
			return false, err
		}
		if err := r.arm.OweEndPhase(ctx, end, unmarked); err != nil {
			return false, fmt.Errorf("store: owe the end phase of the rebuild through %d: %w", r.rec.Through, err)
		}
		for _, m := range markers {
			if _, err := r.w.StoreMarker(ctx, m); err != nil {
				return false, fmt.Errorf("store: store the registration marker in %s: %w", m.Mailbox, err)
			}
		}
		for _, id := range end.RecoveryIDs {
			if err := r.w.storeIn(ctx, mailboxes, Marker{Kind: native.MarkerRebuildComplete, RecoveryID: id}); err != nil {
				return false, err
			}
		}
	}
	r.w.setHeld(nil, 0)
	r.w.setRebuilt(nil)
	r.Stop()
	r.done = true
	return true, nil
}

func endPhaseMarkers(arm RebuildArm, end EndPhase) ([]Marker, []string, []protocol.ContextKey, error) {
	state := arm.State()
	keys := slices.SortedFunc(maps.Keys(state.Contexts), func(a, b protocol.ContextKey) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Context, b.Context))
	})
	var unmarked []protocol.ContextKey
	for _, key := range keys {
		st := state.Contexts[key]
		if st.Status == listenerwire.FanoutContextStatusRegistered && st.CutStreamID == "" && !arm.HeldSession(key.Session) {
			unmarked = append(unmarked, key)
		}
	}
	var markers []Marker
	var mailboxes []string
	for _, key := range keys {
		st := state.Contexts[key]
		if st.Status != listenerwire.FanoutContextStatusRegistered || arm.HeldSession(key.Session) ||
			slices.ContainsFunc(unmarked, func(k protocol.ContextKey) bool { return k.Session == key.Session }) {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return nil, nil, nil, err
		}
		mailboxes = append(mailboxes, mailbox)
		if st.CutStreamID == end.Boundary.StreamID && st.Cut > end.Boundary.Seq {
			continue
		}
		if m, ok := RegistrationMarker(st, mailbox, end.RecoveryIDs); ok {
			markers = append(markers, m)
		}
	}
	return markers, mailboxes, unmarked, nil
}

// awaitBoundary reads the rebuild's boundary beside its steps: every headLandingPoll on the owner's
// clock it reports the wait (RebuildArm.BoundaryWait) and checks the landing once (readBoundary),
// logging a check that fails, until it hands Step the boundary it read. The owner's stop and ctx's
// end, the rebuild's end with its context (Rebuilding.ctx), end it with the wait reported as 0,
// and Step starts it again while the boundary is unread.
func (r *Rebuilding) awaitBoundary(ctx context.Context) {
	o := r.w.owner
	var landing *HeadLanding
	for {
		if o.Err() != nil || ctx.Err() != nil {
			r.arm.BoundaryWait(0)
			r.reading.Store(false)
			return
		}
		r.arm.BoundaryWait(o.clock.Now().Sub(r.rec.waitSince))
		through, found, err := r.readBoundary(ctx, &landing)
		if err != nil && ctx.Err() == nil {
			o.log.Warn("the owner could not read its restore boundary yet; it reads it again",
				"partition", o.cfg.Partition, "error", err)
		}
		if found {
			r.arm.BoundaryWait(0)
			r.boundary <- through
			return
		}
		if err := o.clock.Sleep(ctx, headLandingPoll); err != nil {
			r.arm.BoundaryWait(0)
			r.reading.Store(false)
			return
		}
	}
}

func (r *Rebuilding) readBoundary(ctx context.Context, landing **HeadLanding) (uint64, bool, error) {
	if *landing == nil {
		l, err := (&HeadAttempt{o: r.w.owner, h: r.w.owner.h}).Landing(ctx)
		switch {
		case errors.Is(err, bus.ErrNoStream):
		case err != nil:
			return 0, false, err
		default:
			*landing = l
		}
	}
	if *landing != nil {
		landed, err := (*landing).landed(ctx)
		if err != nil || !landed {
			return 0, false, err
		}
	}
	status, err := r.w.owner.h.status(ctx, bus.Stream, "")
	if err != nil {
		return 0, false, err
	}
	return status.LastSequence, true, nil
}

// setHeld sets the copies the rebuild under way takes as stored (Recovery.held) and the source that
// owns its writes (Recovery.owning); nil and 0 outside a rebuild.
func (w *CopyWriter) setHeld(held map[string]uint64, owning uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held, w.rebuildOwning = held, owning
}

// oweReplaced sets the stream_replaced marker m, nil for none, that the rebuild under way owes each
// of mailboxes (CopyWriter.replaced).
func (w *CopyWriter) oweReplaced(mailboxes []string, m *Marker) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.replaced = nil
	if m == nil || len(mailboxes) == 0 {
		return
	}
	w.replaced = make(map[string]Marker, len(mailboxes))
	for _, mailbox := range mailboxes {
		owed := *m
		owed.Mailbox = mailbox
		w.replaced[mailbox] = owed
	}
}

// owedReplaced are the mailboxes the rebuild under way still owes its stream_replaced marker, in
// order.
func (w *CopyWriter) owedReplaced() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Sorted(maps.Keys(w.replaced))
}

// storeReplaced stores the stream_replaced marker the rebuild under way owes mailbox, where it owes
// one, and owes it no more once it is stored.
func (w *CopyWriter) storeReplaced(ctx context.Context, mailbox string) error {
	w.mu.Lock()
	m, ok := w.replaced[mailbox]
	w.mu.Unlock()
	if !ok {
		return nil
	}
	if _, err := w.StoreMarker(ctx, m); err != nil {
		return fmt.Errorf("store: store the %s marker in %s: %w", m.Kind, mailbox, err)
	}
	w.mu.Lock()
	delete(w.replaced, mailbox)
	w.mu.Unlock()
	return nil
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

// heldCopy is one of the partition's copies a session mailbox holds: the source position it
// records, its copy id and its sequence.
type heldCopy struct {
	source protocol.Position
	id     string
	seq    uint64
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
