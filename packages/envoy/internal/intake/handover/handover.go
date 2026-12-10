// Package handover is the processor's side of the hand-over from Dispatch's three CI loops (R11
// of dispatch://INFRA-8421): the processor starts its reconcile, its verify and read answers and
// its App-hook sweep only after it reads the stopped marker, the key stopped of
// envoy_webhook_redelivery, which a Dispatch replica under DISPATCH_CI_LOOPS=intake writes once
// it holds the loops' three locks and no live process runs them. The first time it reads the
// marker it writes the taken-over record, the key handover.taken of envoy_intake_state, which has
// no age limit, and from then on it starts those loops from the record and never waits for the
// marker again: not after a restart, a rollout, the marker's expiry, or the removal of the
// setting.
//
// Beside the gate (Handover) the package holds the hand-over's reader (Reader), which counts each
// change of the CI state and redelivery buckets that neither the processor nor a Dispatch
// replica's fallback marked, and the answerer of Dispatch's coverage asks (Answerer). No file of
// it imports a Dispatch package: the names both sides read are written here as data.
package handover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The two keys the hand-over reads.
const (
	// MarkerKey is the stopped marker's key in envoy_webhook_redelivery.
	MarkerKey = "stopped"
	// RecordKey is the taken-over record's key in envoy_intake_state.
	RecordKey = "handover.taken"
)

// awaitPoll is how often Await reads the hand-over again while the loops wait.
const awaitPoll = 5 * time.Second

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
	// Cursors, where set, writes the reader's first cursor of each bucket (Reader.FirstCursors)
	// with the record, so no change from before the hand-over is counted. A processor that runs
	// its reader sets it.
	Cursors func(ctx context.Context) error
}

// record is the taken-over record's value: when the processor first read the marker.
type record struct {
	At time.Time `json:"at"`
}

// Handover is one processor's hand-over.
type Handover struct {
	config Config
}

// New is the hand-over config describes. It refuses a config with no bucket.
func New(config Config) (*Handover, error) {
	if config.Redelivery == nil || config.State == nil {
		return nil, errors.New("intake handover: the redelivery and the state buckets are required")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Handover{config: config}, nil
}

// Decide reads the record and, with none, the marker, writes the record where it reads the
// marker with no record, and answers the state the loops are in. A record another processor
// wrote first is the record: FromRecord.
func (h *Handover) Decide(ctx context.Context) (State, error) {
	if err := ctx.Err(); err != nil {
		return Waiting, err
	}
	if _, err := h.config.State.Get(RecordKey); err == nil {
		return FromRecord, nil
	} else if !errors.Is(err, nats.ErrKeyNotFound) {
		return Waiting, fmt.Errorf("intake handover: read %s: %w", RecordKey, err)
	}
	if _, err := h.config.Redelivery.Get(MarkerKey); errors.Is(err, nats.ErrKeyNotFound) {
		return Waiting, nil
	} else if err != nil {
		return Waiting, fmt.Errorf("intake handover: read the stopped marker %s: %w", MarkerKey, err)
	}
	if h.config.Cursors != nil {
		if err := h.config.Cursors(ctx); err != nil {
			return Waiting, fmt.Errorf("intake handover: write the reader's first cursors: %w", err)
		}
	}
	value, err := json.Marshal(record{At: h.config.Clock.Now().UTC()})
	if err != nil {
		return Waiting, err
	}
	if _, err := h.config.State.Create(RecordKey, value); errors.Is(err, nats.ErrKeyExists) {
		return FromRecord, nil
	} else if err != nil {
		return Waiting, fmt.Errorf("intake handover: write %s: %w", RecordKey, err)
	}
	h.config.Logger.Info("intake handover: read the stopped marker and wrote the taken-over record; the processor's reconcile, its answers and its sweep start", "record", RecordKey)
	return TookOver, nil
}

// Await returns once the loops may start (Decide answers TookOver or FromRecord), or with ctx's
// error once ctx ends first. A read that fails is logged and read again.
func (h *Handover) Await(ctx context.Context) error {
	for {
		state, err := h.Decide(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			h.config.Logger.Warn("intake handover: the hand-over could not be read; the loops wait", "error", err)
		case state != Waiting:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.config.Clock.After(awaitPoll):
		}
	}
}
