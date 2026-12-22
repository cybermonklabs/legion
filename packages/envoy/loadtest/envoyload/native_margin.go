package envoyload

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

// The stops of a raise_partition ladder (README "The native run files").
const (
	marginStopBehind        = "behind"
	marginStopCeiling       = "ceiling"
	marginStopDriverLimited = "driver_limited"
)

// sourceMaker stores sources on a step plan's routed subjects: publish stores one on a subject in
// ENVOY_NOTIFICATIONS and answers its sequence, and reach is the contexts of each partition a
// source on a subject reaches.
type sourceMaker struct {
	publish  func(ctx context.Context, subject string) (uint64, error)
	reach    func(subject string) map[uint32]int
	subjects []string
}

// copyTally is how many copies a partition stored in a window and their stored bytes.
type copyTally struct {
	copies, bytes uint64
}

// MarginRung is one rung of the ladder.
type MarginRung struct {
	Rung               int       `json:"rung"`
	From               time.Time `json:"window_from"`
	To                 time.Time `json:"window_to"`
	IntendedCopiesPerS float64   `json:"intended_copies_per_s"`
	IntendedBytesPerS  float64   `json:"intended_bytes_per_s"`
	OfferedCopiesPerS  float64   `json:"offered_copies_per_s"`
	OfferedBytesPerS   float64   `json:"offered_bytes_per_s"`
	StoredCopiesPerS   float64   `json:"stored_copies_per_s"`
	StoredBytesPerS    float64   `json:"stored_bytes_per_s"`
	AddedSources       int       `json:"added_sources"`
	DriverLimited      bool      `json:"driver_limited"`
	Behind             bool      `json:"behind"`
}

// MarginRecord is the margin record of results.json.
type MarginRecord struct {
	OCopiesPerS   *float64        `json:"o_copies_per_s"`
	OBytesPerS    *float64        `json:"o_bytes_per_s"`
	Rungs         []MarginRung    `json:"rungs"`
	Stop          *string         `json:"stop"`
	LastSource    uint64          `json:"last_source"`
	Drain         *FullStoreDrain `json:"drain"`
	DrainFinished bool            `json:"drain_finished"`
}

// marginLadderConfig is what a ladder is made of.
type marginLadderConfig struct {
	sources    sourceMaker
	offered    func(from, to time.Time) map[uint32]uint64
	stored     func(ctx context.Context, from, to time.Time) (map[uint32]copyTally, error)
	conn       func(stream string) *nats.Conn
	partitions uint32
	router     bool
	rung       time.Duration
	window     time.Duration
	ceiling    int
	drainBound time.Duration
}

// marginLadder is one raise_partition event's ladder.
type marginLadder struct {
	marginLadderConfig
	record MarginRecord
	added  map[uint64]string
}

func newMarginLadder(config marginLadderConfig) *marginLadder {
	return &marginLadder{marginLadderConfig: config, added: map[uint64]string{}}
}

func (l *marginLadder) acts(k int, length time.Duration) ([]ScheduleAct, error) { return nil, nil }

func (l *marginLadder) end(ctx context.Context, k int, from, to time.Time) (bool, error) {
	return k < l.ceiling, nil
}

func (l *marginLadder) drain(ctx context.Context, sleep func(context.Context, time.Duration) error) (FullStoreDrain, error) {
	return FullStoreDrain{}, nil
}

func offeredCopies(messages []StoredMessage, e eligibility, partitions uint32, from, to time.Time) map[uint32]uint64 {
	return nil
}

func mailboxCopies(conn *nats.Conn, partitions uint32) func(ctx context.Context, from, to time.Time) (map[uint32]copyTally, error) {
	return func(context.Context, time.Time, time.Time) (map[uint32]copyTally, error) { return nil, nil }
}
