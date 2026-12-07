// Package handover is the processor's side of the hand-over from Dispatch's three CI loops (R11
// of dispatch://INFRA-8421): the processor starts its reconcile, its verify and read answers and
// its App-hook sweep only after it reads the stopped marker, the key stopped of
// envoy_webhook_redelivery, which a Dispatch replica under DISPATCH_CI_LOOPS=intake writes once
// it holds the loops' three locks and no live process runs them. The first time it reads the
// marker it writes the taken-over record, the key handover.taken of envoy_intake_state, which has
// no age limit, and from then on it starts those loops from the record and never waits for the
// marker again: not after a restart, a rollout, the marker's expiry, or the removal of the
// setting.
package handover

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// errNotBuilt is what each call answers until the hand-over is built.
var errNotBuilt = errors.New("intake handover: not built")

// The two keys the hand-over reads.
const (
	// MarkerKey is the stopped marker's key in envoy_webhook_redelivery.
	MarkerKey = "stopped"
	// RecordKey is the taken-over record's key in envoy_intake_state.
	RecordKey = "handover.taken"
)

// State is what the processor reads of the hand-over.
type State int

const (
	// Waiting is neither the marker nor the record: the loops wait.
	Waiting State = iota
	// TookOver is the marker read with no record: the record is written now, and the loops
	// start.
	TookOver
	// FromRecord is the record present: the loops start from it, the marker unread.
	FromRecord
)

// Config is one processor's hand-over.
type Config struct {
	// Redelivery is the bucket envoy_webhook_redelivery and State envoy_intake_state, each
	// opened, never made.
	Redelivery nats.KeyValue
	State      nats.KeyValue
	// Clock stamps the record.
	Clock clock.Clock
	// Logger and Metrics take the hand-over's lines and counts.
	Logger  *slog.Logger
	Metrics *metrics.Registry
}

// Handover is one processor's hand-over.
type Handover struct{}

// New is the hand-over config describes.
func New(config Config) (*Handover, error) { return nil, errNotBuilt }

// Decide reads the record and, with none, the marker, writes the record where it reads the
// marker with no record, and answers the state the loops are in.
func (h *Handover) Decide(ctx context.Context) (State, error) { return Waiting, errNotBuilt }

// Await returns once the loops may start (Decide answers TookOver or FromRecord), or with ctx's
// error once ctx ends first.
func (h *Handover) Await(ctx context.Context) error { return errNotBuilt }
