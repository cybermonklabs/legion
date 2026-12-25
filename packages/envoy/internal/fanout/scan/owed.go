package scan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
)

// DefaultLagReadEvery is Config.LagReadEvery's default: the partition lag gauge reads the oldest
// owed source at least once a minute.
const DefaultLagReadEvery = time.Minute

// MarksHooks are the natslive test seams of an owner's reads, each nil in production. Each takes
// the owner's partition, so a test fails or answers the reads of one partition of one replica alone,
// where a refusal at the proxy would fail every owner's reads of the same subject.
type MarksHooks struct {
	// BeforeOwedInfo runs before the owed read's STREAM.INFO of ENVOY_NOTIFICATIONS
	// (Partition.ReadOwedNow): an error fails the read, a status answers it in place of the stream's
	// leader, and neither sends it. It sits above store.ClockSkew.Read, so a status it gives moves no
	// skew reading.
	BeforeOwedInfo func(ctx context.Context, partition uint32) (*bus.StreamStatus, error)
	// BeforeStoredTime runs before the stored-time read of seq (Partition.StoredTimeAt): an error
	// fails the read.
	BeforeStoredTime func(ctx context.Context, partition uint32, seq uint64) error
	// BeforeMarkDecision runs in a mark's job before it decides the mark of session sid, which
	// waits until it returns while the partition and the loop go on.
	BeforeMarkDecision func(sid string)
	// HoldViews runs on the partition's goroutine before it serves the marks loop's views hand-off.
	HoldViews func(partition uint32)
	// MarkWakeDecided takes each marked session's wake the core decides (protocol.WriteMarkWake),
	// and changes nothing.
	MarkWakeDecided func(w protocol.Write)
	// ProjectWakeDecided takes each project wake (protocol.WriteWake) a decided source owes, which
	// stays on its project path and never reaches an owner lane, and changes nothing.
	ProjectWakeDecided func(w protocol.Write)
	// MarkStore wraps the partition's marks store adapter, for a test's fake answers.
	MarkStore func(partition uint32, s MarkStore) MarkStore
	// BeforeAnsweredWalk runs in the ends step immediately before each listing of the partition's
	// answered keys, initial true for the walk at the start or takeover, which comes before any end
	// is answered.
	BeforeAnsweredWalk func(partition uint32, initial bool)
	// BeforeTakeoverEndC runs in the ends step once at the start or takeover, before it derives
	// each marked session's end (c).
	BeforeTakeoverEndC func(partition uint32)
	// BeforeTombstonePurge runs in the ends step after it read session sid's tombstone, past its
	// keep, and before it purges it at that read's revision.
	BeforeTombstonePurge func(sid string)
	// AtZeroStep runs in partition 0's tasks immediately before each of its steps, step one of
	// "wake-key-create", "restore-wake", "flag-clear", "marks-reconciled" and "ends-identity", which
	// waits until it returns, for a crash or a second owner's race at that step.
	AtZeroStep func(step string)
	// BeforeMarkcopyListing runs in the reconcile before its listing of the partition's markcopy.*
	// keys returns, which waits until it returns.
	BeforeMarkcopyListing func()
	// BeforeReconcileSession runs in the reconcile after that listing and before it sends the read
	// of listed session sid's keys, so before it settles the session's copy.
	BeforeReconcileSession func(sid string)
	// ReconcileSettled runs once the reconcile has settled listed session sid: its skip, write-back
	// or forward write done.
	ReconcileSettled func(sid string)
	// BeforeCreateMarkheld runs in the reconcile before its create of session sid's markheld.<sid>,
	// which comes before that of held.<sid>, and BeforeCreateHeld between the two creates.
	BeforeCreateMarkheld func(sid string)
	BeforeCreateHeld     func(sid string)
	// KeepCopies runs on the partition's goroutine at each commit before it prunes the copies it
	// kept below its checkpoint (pruneCopies): while it answers true the commit prunes none, so a
	// mark's answer reads every copy the partition stored below P.
	KeepCopies func(partition uint32) bool
}

// OwedOutcome is what a read of a partition's oldest owed source found.
type OwedOutcome int

const (
	// OwedUnknown is no answer: from the owner's acquisition until its term's first answered read,
	// and after a failed read that follows a read that found nothing owed.
	OwedUnknown OwedOutcome = iota
	// OwedSource is a source owed, whose stored time the read kept.
	OwedSource
	// OwedNothing is nothing owed: no source above the committed checkpoint and no held source.
	OwedNothing
)

// OwedRead is an owner's reads of its partition's oldest owed source (Partition.ReadOwedNow), as it
// publishes them: Outcome, the latest read's, which stays OwedSource through later failed reads
// once a read found a source owed, and Answered, the last answered read's; StoredAt, Seq and
// StreamID, the source the last answered stored-time read found, its stored time, its sequence and
// the ENVOY_NOTIFICATIONS identity it was read under, which only the next such read replaces; and
// NothingOwedAt and NothingOwedStreamID, the STREAM.INFO server time and identity of the latest read
// that found nothing owed. A term starts with none of them, since each acquisition makes a new
// Partition.
type OwedRead struct {
	Outcome, Answered   OwedOutcome
	StoredAt            time.Time
	Seq                 uint64
	StreamID            string
	NothingOwedAt       time.Time
	NothingOwedStreamID string
}

// Lag is the partition lag gauge's value at now, and whether the gauge exports a series for it:
// now less the owed source's stored time where a source is owed, 0 where nothing is, and no series
// while the outcome is unknown, since a 0 that no read found would read as no lag.
func (r OwedRead) Lag(now time.Time) (time.Duration, bool) {
	switch r.Outcome {
	case OwedSource:
		return now.Sub(r.StoredAt), true
	case OwedNothing:
		return 0, true
	}
	return 0, false
}

// LastOwedRead is the owner's published owed read, safe from any goroutine, and false only before
// its term's first answered read.
func (p *Partition) LastOwedRead() (OwedRead, bool) {
	read := p.owedRead.Load()
	if read == nil {
		return OwedRead{}, false
	}
	return *read, read.Answered != OwedUnknown
}

// ReadOwedNow reads the partition's oldest owed source and publishes the read (LastOwedRead): it
// reads ENVOY_NOTIFICATIONS' STREAM.INFO at its leader through the replica's ClockSkew, picks the
// source from the committed checkpoint (store.OldestOwedSeq), each candidate looked up by a message
// get at the leader, and reads that source's stored time (StoredTimeAt). A read that fails, an
// undecided rule among the causes, keeps the owed values it had and answers the failure; after a
// read that found nothing owed it makes the outcome unknown. It runs on the partition's goroutine:
// at the acquisition, at each LagReadEvery, and whenever a caller there asks.
func (p *Partition) ReadOwedNow(ctx context.Context) (OwedRead, error) {
	var read OwedRead
	if last := p.owedRead.Load(); last != nil {
		read = *last
	}
	status, seq, owed, err := p.oldestOwed(ctx)
	if err == nil && owed {
		var storedAt time.Time
		if storedAt, seq, err = p.StoredTimeAt(ctx, seq); err == nil {
			read.Outcome, read.Answered = OwedSource, OwedSource
			read.StoredAt, read.Seq, read.StreamID = storedAt, seq, status.ID
		}
	} else if err == nil {
		read.Outcome, read.Answered = OwedNothing, OwedNothing
		read.NothingOwedAt, read.NothingOwedStreamID = status.ServerTime, status.ID
	}
	if err != nil && read.Outcome == OwedNothing {
		read.Outcome = OwedUnknown
	}
	p.owedRead.Store(&read)
	return read, err
}

// oldestOwed is ENVOY_NOTIFICATIONS' status and the oldest owed source by the committed
// checkpoint, false where nothing is owed.
func (p *Partition) oldestOwed(ctx context.Context) (bus.StreamStatus, uint64, bool, error) {
	var status *bus.StreamStatus
	if hook := p.cfg.MarksHooks.BeforeOwedInfo; hook != nil {
		answer, err := hook(ctx, p.partition)
		if err != nil {
			return bus.StreamStatus{}, 0, false, err
		}
		status = answer
	}
	if status == nil {
		read, err := p.cfg.ClockSkew.Read(ctx, p.client, bus.Stream, "")
		if err != nil {
			return bus.StreamStatus{}, 0, false, fmt.Errorf("scan: read %s's status: %w", bus.Stream, err)
		}
		status = &read
	}
	seq, owed, err := store.OldestOwedSeq(p.owedCheckpoint(), *status, func(seq uint64) store.SeqState {
		msg, err := p.client.NextBySubject(ctx, bus.Stream, ">", seq)
		switch {
		case err != nil:
			return store.SeqUndecided
		case msg.Sequence == seq:
			return store.SeqHolds
		}
		return store.SeqGone
	})
	return *status, seq, owed, err
}

// StoredTimeAt is the stored time of ENVOY_NOTIFICATIONS' source at seq, read at the stream's
// leader, and the sequence it read: the stream's first retained source where retention has passed
// seq, which the message above seq that the read answers proves. A load error, or a deposed
// leader's short answer of no message, decides nothing (store.ErrUndecided).
func (p *Partition) StoredTimeAt(ctx context.Context, seq uint64) (time.Time, uint64, error) {
	if hook := p.cfg.MarksHooks.BeforeStoredTime; hook != nil {
		if err := hook(ctx, p.partition, seq); err != nil {
			return time.Time{}, 0, err
		}
	}
	msg, err := p.client.NextBySubject(ctx, bus.Stream, ">", seq)
	if err != nil {
		if errors.Is(err, bus.ErrNoMessage) {
			err = fmt.Errorf("%w: %w", store.ErrUndecided, err)
		}
		return time.Time{}, 0, fmt.Errorf("scan: read the stored time of %s at %d: %w", bus.Stream, seq, err)
	}
	return msg.Time, msg.Sequence, nil
}

// readOwedIfDue reads the oldest owed source where LagReadEvery has passed since the last read,
// and reports a failed read, which the next interval reads again.
func (p *Partition) readOwedIfDue(ctx context.Context, now time.Time) {
	if now.Before(p.owedAt) {
		return
	}
	p.owedAt = now.Add(p.lagReadEvery())
	read, err := p.ReadOwedNow(ctx)
	if err != nil {
		p.log.Warn("the owner could not read its oldest owed source; the partition lag is unknown until a read answers", "error", err)
	}
	p.moveFrontier(ctx, read, err)
}

func (p *Partition) lagReadEvery() time.Duration {
	if p.cfg.LagReadEvery > 0 {
		return p.cfg.LagReadEvery
	}
	return DefaultLagReadEvery
}
