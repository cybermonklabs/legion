//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file holds the red commit's stubs for the #14165′ tests, with PR-α's behaviour; the
// implementation replaces it.

// Red-commit stubs, replaced by the implementation: PR-α records no row of either reason.
const (
	ciGapUnattributedJump = cievents.CIGapUnattributedJump
	ciGapFilterNarrowed   = cievents.CIGapFilterNarrowed
)

// ciDelivery is a red-commit stub, replaced by the implementation: PR-α judges no delivery.
type ciDelivery struct {
	seq, consumerSeq uint64
	published        time.Time
	redelivered      bool
}

// ciDeliveryFrontier is a red-commit stub, replaced by the implementation: PR-α holds no frontier.
type ciDeliveryFrontier struct {
	epoch, created   int64
	seq, consumerSeq uint64
	chain, known     bool
}

// ciConsumerRead is a red-commit stub, replaced by the implementation: PR-α names no consumer read.
type ciConsumerRead struct {
	of     ciDeliveryFrontier
	covers bool
}

// ciJump is a red-commit stub, replaced by the implementation: PR-α holds no jumped span.
type ciJump struct {
	gap       ciGap
	delivered map[uint64]bool
}

// ciLaneMemory is a red-commit stub, replaced by the implementation: PR-α's watch keeps nothing.
type ciLaneMemory struct{}

// findCIGapsFrom is a red-commit stub, replaced by the implementation: PR-α's findCIGaps.
func findCIGapsFrom(stored ciPosition, reading ciStreamReading, _ ciDeliveryFrontier, now time.Time) ciGapFinding {
	return findCIGaps(stored, reading, now)
}

// watchCIPositionFrom is a red-commit stub, replaced by the implementation: PR-α's watchCIPosition.
func watchCIPositionFrom(ctx context.Context, pool *store.Pool, positionKey string, read func(context.Context) (ciStreamReading, error),
	_ ciDeliveryFrontier, now time.Time) (ciGapFinding, []ciGap, error) {
	return watchCIPosition(ctx, pool, positionKey, read, now)
}

// judgeCIJumps is a red-commit stub, replaced by the implementation: it records no span and keeps every one.
func judgeCIJumps(held []ciJump, _ *ciGapFinding, _ ciStreamReading) []ciJump {
	return held
}

// ciConsumerCoversStream is a red-commit stub, replaced by the implementation: no consumer proves a loss.
func ciConsumerCoversStream(_ nats.ConsumerConfig, _ []string) bool {
	return false
}

// keepUnjudged is a red-commit stub, replaced by the implementation: PR-α keeps no delivery.
func (c *CIIntake) keepUnjudged(_ ciConsumerRead, _ []bus.CIMessage) {}

// withUnjudged is a red-commit stub, replaced by the implementation: PR-α adds no kept delivery.
func (c *CIIntake) withUnjudged(reading ciStreamReading) ciStreamReading {
	return reading
}
