package marks

import (
	"errors"
	"time"
)

// EndsFrontier is a partition's ends frontier: the time from which its lag on ends counts while a
// hold defers its end checks. The zero value is the only frontier that holds nothing; a set one
// holds a time and, set to EarliestFrontierAt where no owed read had answered, at most one kept
// move, the oldest owed source's sequence and ENVOY_NOTIFICATIONS identity, which a later read
// under that identity moves the frontier to once. Each method answers a new value.
type EndsFrontier struct {
	at   time.Time
	move *frontierMove
}

type frontierMove struct {
	seq      uint64
	streamID string
}

var (
	errZeroFrontier = errors.New("marks: an ends frontier is never the zero time, which the checkpoint's codec refuses")
	errNoKeptMove   = errors.New("marks: the ends frontier keeps no move")
)

// Observe is the frontier once the partition's holds are weighed: cleared, with any kept move,
// where nothing holds; unchanged where something holds, and needOwed where it holds and the
// frontier is unset, for the caller to Set it from the owed time.
func (f EndsFrontier) Observe(holding bool) (next EndsFrontier, needOwed bool) {
	if !holding {
		return EndsFrontier{}, false
	}
	return f, f.at.IsZero()
}

// Set sets an unset frontier to owed; a set frontier stays as it is, since it never moves while a
// hold stands.
func (f EndsFrontier) Set(owed time.Time) (EndsFrontier, error) {
	if owed.IsZero() {
		return f, errZeroFrontier
	}
	if !f.at.IsZero() {
		return f, nil
	}
	return EndsFrontier{at: owed}, nil
}

// SetEarliest sets an unset frontier to EarliestFrontierAt, keeping seq, the oldest owed source's
// sequence, under streamID, its ENVOY_NOTIFICATIONS identity, for one Move.
func (f EndsFrontier) SetEarliest(seq uint64, streamID string) (EndsFrontier, error) {
	if seq == 0 || streamID == "" {
		return f, errors.New("marks: an earliest ends frontier keeps a source's sequence and identity")
	}
	if !f.at.IsZero() {
		return f, nil
	}
	return EndsFrontier{at: EarliestFrontierAt, move: &frontierMove{seq: seq, streamID: streamID}}, nil
}

// Move is the one move a frontier takes: from the earliest time to storedAt, the kept source's
// stored time read under streamID, where streamID is the kept identity; under another identity the
// kept move is dropped and the earliest time stays. A frontier that keeps no move refuses it.
func (f EndsFrontier) Move(storedAt time.Time, streamID string) (EndsFrontier, error) {
	if storedAt.IsZero() {
		return f, errZeroFrontier
	}
	if f.move == nil {
		return f, errNoKeptMove
	}
	if f.move.streamID != streamID {
		return EndsFrontier{at: f.at}, nil
	}
	return EndsFrontier{at: storedAt}, nil
}

// Resume is the frontier an activation reads from its checkpoint record, at, with no kept move, so
// a restart before the move keeps the earliest time.
func (f EndsFrontier) Resume(at time.Time) (EndsFrontier, error) {
	if at.IsZero() {
		return f, errZeroFrontier
	}
	return EndsFrontier{at: at}, nil
}

// At is the frontier's time, false where it is unset.
func (f EndsFrontier) At() (time.Time, bool) { return f.at, !f.at.IsZero() }

// KeptMove is the kept source's sequence and identity, false where the frontier keeps no move.
func (f EndsFrontier) KeptMove() (seq uint64, streamID string, ok bool) {
	if f.move == nil {
		return 0, "", false
	}
	return f.move.seq, f.move.streamID, true
}

// OwedReading is a partition's last answered read of its oldest owed source, as the frontier
// takes it: NoAnsweredRead, OwedAnswer or NothingOwedAnswer.
type OwedReading interface{ isOwedReading() }

// NoAnsweredRead is a partition whose owed reads have not answered since its acquisition.
type NoAnsweredRead struct{}

// OwedAnswer is a last answered read that found a source owed: its stored time, read under the
// ENVOY_NOTIFICATIONS identity Identity.
type OwedAnswer struct {
	StoredTime time.Time
	Identity   string
}

// NothingOwedAnswer is a last answered read that found nothing owed: its STREAM.INFO answer's
// server time, read under the ENVOY_NOTIFICATIONS identity Identity.
type NothingOwedAnswer struct {
	ServerTime time.Time
	Identity   string
}

func (NoAnsweredRead) isOwedReading()    {}
func (OwedAnswer) isOwedReading()        {}
func (NothingOwedAnswer) isOwedReading() {}

// OwedTime is the owed time a hold under the ENVOY_NOTIFICATIONS identity hold takes from r where
// the read it needs fails: an owed answer's stored time, or a nothing-owed answer's server time
// less skew, which the caller gives as twice contracts.ClockSkewBound, since a source stored after
// that read can carry a time that much earlier where the stream's leader moved to a server whose
// clock runs behind. An answer under another identity, a server time of zero and no answered read
// give none, so the frontier takes the earliest time.
func OwedTime(r OwedReading, hold string, skew time.Duration) (time.Time, bool) {
	switch r := r.(type) {
	case OwedAnswer:
		if r.Identity == hold && !r.StoredTime.IsZero() {
			return r.StoredTime, true
		}
	case NothingOwedAnswer:
		if r.Identity == hold && !r.ServerTime.IsZero() {
			return r.ServerTime.Add(-skew), true
		}
	}
	return time.Time{}, false
}
