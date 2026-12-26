package scan

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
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
	seq, owed, err := store.OldestOwedSeq(p.checkpoint, *status, func(seq uint64) store.SeqState {
		msg, err := p.client.NextBySubject(ctx, bus.Stream, ">", seq)
		err = store.CountUnreadable(p.cfg.Unreadable, bus.Stream, err)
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
// seq, which the message above seq that the read answers proves. A read that returns no message
// (store.ReadNoMessage), as a load error or a deposed leader's short answer does, decides nothing
// (store.ErrUndecided).
func (p *Partition) StoredTimeAt(ctx context.Context, seq uint64) (time.Time, uint64, error) {
	if hook := p.cfg.MarksHooks.BeforeStoredTime; hook != nil {
		if err := hook(ctx, p.partition, seq); err != nil {
			return time.Time{}, 0, err
		}
	}
	msg, err := p.client.NextBySubject(ctx, bus.Stream, ">", seq)
	err = store.CountUnreadable(p.cfg.Unreadable, bus.Stream, err)
	if err != nil {
		if store.ReadNoMessage(err) {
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
	if _, err := p.ReadOwedNow(ctx); err != nil {
		p.log.Warn("the owner could not read its oldest owed source; the partition lag is unknown until a read answers", "error", err)
	}
}

func (p *Partition) lagReadEvery() time.Duration {
	if p.cfg.LagReadEvery > 0 {
		return p.cfg.LagReadEvery
	}
	return DefaultLagReadEvery
}

func (p *Partition) lagClock() clock.Clock {
	if p.cfg.LagClock != nil {
		return p.cfg.LagClock
	}
	return p.clock
}

// LastOwedRead is the owed read of partition by the arm's owner of it (Partition.LastOwedRead),
// and false where the arm does not run the partition.
func (a *Arm) LastOwedRead(partition uint32) (OwedRead, bool) {
	a.mu.Lock()
	p := a.owned[partition]
	a.mu.Unlock()
	if p == nil {
		return OwedRead{}, false
	}
	return p.LastOwedRead()
}

// OwedReads is the published owed read of each partition the arm runs now that has read once, by
// partition: a partition the arm no longer runs has none.
func (a *Arm) OwedReads() map[uint32]OwedRead {
	a.mu.Lock()
	defer a.mu.Unlock()
	reads := make(map[uint32]OwedRead, len(a.owned))
	for partition, p := range a.owned {
		if read := p.owedRead.Load(); read != nil {
			reads[partition] = *read
		}
	}
	return reads
}
