package deployread

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The window: the read decides at its end, 15 minutes after the apply, from two readings five
// minutes apart.
const (
	windowLength  = 15 * time.Minute
	readingsApart = 5 * time.Minute
)

// stateStream is envoy_fanout's stream, which holds the owner keys and the checkpoints.
const stateStream = "KV_" + topology.FanoutStateBucket

// Stack is a running stack as the live mode reads it: through Client, on fan-out's own storage
// connection and so under fan-out's own grant, with its partition count, waiting on Clock (nil for
// clock.Real) and logging a key its leader lists and cannot read to Log (nil for slog.Default).
type Stack struct {
	Client     *bus.Client
	Partitions uint32
	Clock      clock.Clock
	Log        *slog.Logger
}

// Read takes the window after appliedAt from s, waiting for each of its two readings: the first
// five minutes before the window's end, or at once where that has passed, and the second five
// minutes after the first. Each read is at its stream's leader and none a direct get, since a copy
// behind the leader can answer an older owner key, checkpoint, readiness entry or pass record, and
// the read would revert a healthy apply: ENVOY_NOTIFICATIONS' STREAM.INFO, a STREAM.MSG.GET of
// envoy_fanout naming last_by_subj for each owner key, each checkpoint and readiness, and the
// STREAM.MSG.GETs of the pass subject that walk its chain back to appliedAt.
func Read(ctx context.Context, s Stack, appliedAt time.Time) (Records, error) {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	clk := s.Clock
	if clk == nil {
		clk = clock.Real()
	}
	at := appliedAt.Add(windowLength - readingsApart)
	if now := clk.Now(); now.After(at) {
		at = now
	}
	r := Records{AppliedAt: appliedAt, Owners: make([][]byte, s.Partitions)}
	for i := range r.Readings {
		if err := waitUntil(ctx, clk, at.Add(time.Duration(i)*readingsApart)); err != nil {
			return Records{}, err
		}
		reading, err := s.reading(ctx, clk)
		if err != nil {
			return Records{}, err
		}
		r.Readings[i] = reading
	}
	for p := range s.Partitions {
		owner, err := s.value(ctx, store.OwnerKey(p))
		if err != nil {
			return Records{}, err
		}
		r.Owners[p] = owner.Data
	}
	readiness, err := s.value(ctx, fanoutready.Key)
	if err != nil {
		return Records{}, err
	}
	r.Readiness = readiness
	passes, err := s.passes(ctx, appliedAt)
	if err != nil {
		return Records{}, err
	}
	r.Passes = passes
	return r, nil
}

func waitUntil(ctx context.Context, clk clock.Clock, at time.Time) error {
	timer := clk.NewTimerAt(at)
	defer timer.Stop()
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// reading is ENVOY_NOTIFICATIONS' last sequence, at the time its leader answered by its own clock,
// and each partition's checkpoint.
func (s Stack) reading(ctx context.Context, clk clock.Clock) (RecordedReading, error) {
	status, err := s.Client.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return RecordedReading{}, err
	}
	reading := RecordedReading{At: status.ServerTime, LastSeq: status.LastSequence, Checkpoints: make([][]byte, s.Partitions)}
	if reading.At.IsZero() {
		reading.At = clk.Now()
	}
	for p := range s.Partitions {
		checkpoint, err := s.value(ctx, listenerwire.CheckpointKey(p))
		if err != nil {
			return RecordedReading{}, err
		}
		reading.Checkpoints[p] = checkpoint.Data
	}
	return reading, nil
}

// value is the last message of key in envoy_fanout at its leader, with its server-stored sequence
// and time, or zero for a key never written, deleted or purged.
// A key the leader lists and cannot read is an error (store.ReadLast).
func (s Stack) value(ctx context.Context, key string) (Stored, error) {
	msg, found, err := store.ReadLast(ctx, s.Client, s.Log, nil, stateStream, "$KV."+topology.FanoutStateBucket+"."+key, key)
	switch {
	case err != nil:
		return Stored{}, err
	case !found || nats.Header(msg.Header).Get("KV-Operation") != "":
		return Stored{}, nil
	}
	return Stored{Seq: msg.Sequence, Time: msg.Time, Data: msg.Data}, nil
}

// passes are the pass records stored at or after since, oldest first, read from the pass subject's
// last message back along its chain. A validation record names the message its store expected to
// be the subject's last, and the walk goes on from there: partition 0's owner writes a pass record
// only after its own validation record's claim held, which it checks only while the stream denies
// deletes, purges and per-message TTLs (store.ErrClaimUnavailable), so the server's check of that
// expectation stands. One that names 0 was stored on an empty subject.
func (s Stack) passes(ctx context.Context, since time.Time) ([]Stored, error) {
	msg, found, err := store.ReadLast(ctx, s.Client, s.Log, nil, bus.Stream, native.AuthorityPassSubject, native.AuthorityPassSubject)
	if err != nil || !found {
		return nil, err
	}
	var passes []Stored
	for !msg.Time.Before(since) {
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			return nil, fmt.Errorf("deployread: the pass subject's message at %d: %w", msg.Sequence, err)
		}
		if !link.Validation {
			passes = append(passes, Stored{Seq: msg.Sequence, Time: msg.Time, Data: msg.Data})
		}
		if link.Names == 0 {
			break
		}
		if msg, err = s.Client.MessageAt(ctx, bus.Stream, link.Names); err != nil {
			return nil, fmt.Errorf("deployread: the pass chain at %d: %w", link.Names, err)
		}
		if msg.Subject != native.AuthorityPassSubject {
			return nil, fmt.Errorf("deployread: the pass chain names the message at %d, which is on %s", msg.Sequence, msg.Subject)
		}
	}
	slices.Reverse(passes)
	return passes, nil
}
