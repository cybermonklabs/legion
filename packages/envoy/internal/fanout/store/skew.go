package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// ErrClockSkewed is wrapped by the error of the alert a replica logs once its reading of its clock
// against a NATS server's passes half of contracts.ClockSkewBound in magnitude (ClockSkew).
var ErrClockSkewed = errors.New("store: fan-out's clock is more than half the skew bound from a NATS server's")

// ErrClockSkewHold is wrapped by the error of each write an owner holds while its replica's latest
// reading of its clock against a NATS server's is past contracts.ClockSkewBound in magnitude
// (ClockSkew.Held): the write is not made, nothing is published, and the source that owes it
// stays unsettled until a later reading is back within the bound.
var ErrClockSkewHold = errors.New("store: fan-out's clock is past the skew bound from a NATS server's; the owner stores nothing until a reading is back within it")

// ClockSkew is one replica's reading of its clock against the NATS servers'. Fan-out takes a source
// as gone from ENVOY_NOTIFICATIONS by its stored time, which the stream's leader stamps, against
// its own clock, allowing contracts.ClockSkewBound, so that decision holds only while the two
// clocks are within the bound. Each STREAM.INFO the replica's contenders, owners, writers'
// readings and router make at a stream's leader through Read is a reading: the time the leader
// built its answer (bus.StreamStatus.ServerTime) less the replica's clock at the midpoint of the
// request, server minus fan-out, exact within half the request's round trip. Past half the bound in
// magnitude the replica logs an alert naming the reading and its stream, once each time a reading
// passes it; past the bound it logs the hold, and every owner of the replica holds its writes
// (Held) until a later reading is back within the bound. Every contender and owner of one replica
// shares one ClockSkew.
type ClockSkew struct {
	log *slog.Logger

	mu sync.Mutex
	// latest is the newest reading and read whether there is one; alerted is whether the newest
	// reading is past half the bound; held is the hold's error while the newest reading is past the
	// bound, nil otherwise.
	latest  SkewReading
	read    bool
	alerted bool
	held    error
}

// SkewReading is one reading of a ClockSkew: the stream whose STREAM.INFO it took, the skew, the
// leader's time less the replica's clock at the request's midpoint, and the request's round trip.
type SkewReading struct {
	Stream          string
	Skew, RoundTrip time.Duration
}

// NewClockSkew is a ClockSkew with no reading yet, which logs its alerts and holds to log.
func NewClockSkew(log *slog.Logger) *ClockSkew { return &ClockSkew{log: log} }

// Read reads stream's state at its leader under filter on client (bus.Client.StreamStatus) and
// takes the answer's server time as a reading; an answer with none, and a read that fails, take
// none.
func (s *ClockSkew) Read(ctx context.Context, client *bus.Client, stream, filter string) (bus.StreamStatus, error) {
	// The process's wall clock, not the owners' Config.Clock: tests move that clock by hours, and
	// production's is this one.
	sent := time.Now()
	status, err := client.StreamStatus(ctx, stream, filter)
	if err != nil || status.ServerTime.IsZero() {
		return status, err
	}
	roundTrip := time.Since(sent)
	s.take(SkewReading{Stream: stream, Skew: status.ServerTime.Sub(sent.Add(roundTrip / 2)), RoundTrip: roundTrip})
	return status, nil
}

// take takes r as the newest reading, and logs the alert, the hold and its end as r passes half
// the bound, passes the bound, or comes back within it.
func (s *ClockSkew) take(r SkewReading) {
	magnitude := r.Skew.Abs()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.latest, s.read = r, true
	alert := magnitude > contracts.ClockSkewBound/2
	if alert && !s.alerted {
		s.log.Error("fan-out's clock is more than half the skew bound from a NATS server's",
			"stream", r.Stream, "skew", r.Skew, "bound", contracts.ClockSkewBound,
			"error", fmt.Errorf("%w: %s's leader answered %s from fan-out's clock", ErrClockSkewed, r.Stream, r.Skew))
	}
	s.alerted = alert
	switch held := magnitude > contracts.ClockSkewBound; {
	case held && s.held == nil:
		s.held = fmt.Errorf("%w: %s's leader answered %s from fan-out's clock", ErrClockSkewHold, r.Stream, r.Skew)
		s.log.Error("fan-out's clock is past the skew bound from a NATS server's; every partition the replica owns holds its writes until a reading is back within it",
			"stream", r.Stream, "skew", r.Skew, "bound", contracts.ClockSkewBound, "error", s.held)
	case !held && s.held != nil:
		s.held = nil
		s.log.Info("fan-out's clock is back within the skew bound; the replica's partitions write again",
			"stream", r.Stream, "skew", r.Skew, "bound", contracts.ClockSkewBound)
	}
}

// Reading is the newest reading, and false before the first: the gauge
// envoy_fanout_clock_skew_seconds.
func (s *ClockSkew) Reading() (SkewReading, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest, s.read
}

// Held is nil while the newest reading is within contracts.ClockSkewBound, and the hold's error,
// wrapping ErrClockSkewHold, while it is past it.
func (s *ClockSkew) Held() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}
