// Package held is the held bucket envoy_intake_held and the timer that tries its records (R7 of
// dispatch://INFRA-8421). A delivery an envelope of which NATS refuses for good (bus.ErrRefused) is
// written here whole, with its reason, its count of tries and its next try, before its delivery is
// acknowledged, so it loses nothing and holds no place of a durable; a copy of a delivery already
// held writes nothing more. A timer, which one process at a time runs under a lease
// (internal/intake/lease), tries each record when its next try is due, in the order of those
// times, each with a backoff of its own up to MaxBackoff, and deletes a record whose envelopes all
// publish, with its object.
//
// Key is the one place a record's key is written.
package held

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/metrics"
)

// errNotBuilt is what each call answers until the held bucket is built.
var errNotBuilt = errors.New("intake held: not built")

// Key is the key of the record of a delivery of route from senderID: <route>.<token>, the token
// the delivery's subject carries (delivery.Token), since a key cannot hold every id a sender may
// send; the record holds the sender's id itself.
func Key(route delivery.Route, senderID string) string {
	return string(route) + "." + delivery.Token(senderID)
}

// MaxBackoff is the longest a record waits between two tries.
const MaxBackoff = time.Hour

// LeaseName is the timer's lease (lease.Key), and LeaseTerm how long after a take or a renewal its
// deadline lies.
const (
	LeaseName = "held"
	LeaseTerm = time.Minute
)

// HeldMetric is the gauge of the held records by route and reason.
const HeldMetric = "envoy_intake_held_deliveries"

// Record is one held delivery.
type Record struct {
	// Delivery is the whole delivery, its sender's id among it, its object named where its body
	// is one.
	Delivery delivery.Delivery
	// Reason is the refusal that held it.
	Reason string
	// Tries is how many times the timer has tried it, and NextTry when it tries it next.
	Tries   int
	NextTry time.Time
}

// Backoff is how long a record waits after its tries-th refused try: it grows with each try, to
// at most MaxBackoff.
func Backoff(tries int) time.Duration { return 0 }

// Store is the held bucket, opened, never made.
type Store struct{}

// Open binds the held bucket js reaches.
func Open(ctx context.Context, js nats.JetStreamContext) (*Store, error) { return nil, errNotBuilt }

// Hold writes d's record with reason, tries 0 and its first next try, and reports whether it
// wrote one: a delivery already held writes nothing.
func (s *Store) Hold(ctx context.Context, d delivery.Delivery, reason string) (bool, error) {
	return false, errNotBuilt
}

// List is every record, in the order of their next tries.
func (s *Store) List(ctx context.Context) ([]Record, error) { return nil, errNotBuilt }

// TimerConfig is one process's timer.
type TimerConfig struct {
	// Store is the held bucket, and Lease the timer's lease (LeaseName).
	Store *Store
	Lease *lease.Lease
	// Publish publishes each envelope of a held delivery, as the processor publishes a stored
	// one; an error that is bus.ErrRefused is refused again.
	Publish func(ctx context.Context, d delivery.Delivery) error
	// Clock is the clock the next tries are read on.
	Clock clock.Clock
	// Logger takes a line for each try, with the sender's id and the reason, and Metrics the
	// gauge of the held records.
	Logger  *slog.Logger
	Metrics *metrics.Registry
}

// Timer tries the held records.
type Timer struct{}

// NewTimer is the timer config describes.
func NewTimer(config TimerConfig) (*Timer, error) { return nil, errNotBuilt }

// Report is what one pass of the timer did.
type Report struct {
	// Leased is whether this process held the timer's lease for the pass.
	Leased bool
	// Tried is how many records it tried, and Published how many of them published whole and
	// were deleted.
	Tried     int
	Published int
}

// Pass is one pass: it takes or renews the lease, and tries each record whose next try is due, in
// the order of those times.
func (t *Timer) Pass(ctx context.Context) (Report, error) { return Report{}, errNotBuilt }

// Run makes a pass each time a record's next try comes due, until ctx ends.
func (t *Timer) Run(ctx context.Context) error { return errNotBuilt }
