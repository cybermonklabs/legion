// Package processor is webhook intake's private processor (R5, R6, R7, R8 and R9 of
// dispatch://INFRA-8421): it pulls the stored deliveries of envoy-intake-github and
// envoy-intake-slack apart, so a GitHub backlog never delays a Slack event, maps each with the
// listener's own mappers, publishes each envelope with a publication id keyed on the sender's id
// and the topic, records each CI observation, and acknowledges the delivery only after. A body that
// does not decode is acknowledged and counted malformed; a delivery an envelope of which NATS
// refuses for good is written to the held bucket first (internal/intake/held). It deletes a
// delivery's object once the delivery is processed, and once an hour each object that no stored
// delivery and no held record names an hour after its put.
package processor

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/metrics"
)

// errNotBuilt is what each call answers until the processor is built.
var errNotBuilt = errors.New("intake processor: not built")

// Publisher publishes an envelope on each of its topics, keyed on its publication id, as the
// listener's publish path does (ghrename.Publishing over bus.Client): published is called for each
// topic, with whether the stream answered it a duplicate. An error that is bus.ErrRefused is a
// refusal for good.
type Publisher interface {
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
}

// CIRecorder records each CI observation of a GitHub delivery into the fold, a run's with Record
// and a suite's with RecordSuite, as the listener's webhook.CIRecorder does.
type CIRecorder interface {
	Record(ctx context.Context, observation contracts.CIObservation) error
	RecordSuite(ctx context.Context, observation contracts.CIObservation) error
}

// The processor's metrics (the spec's "Names a reader needs").
const (
	// ProcessedMetric counts each delivery the processor acknowledges, by route and outcome:
	// processed, malformed, or held once its held record is written.
	ProcessedMetric = "envoy_intake_processed_total"
	// LateCopiesMetric counts by hook each copy taken more than LateCopyAge after the receiver
	// stored it.
	LateCopiesMetric = "envoy_intake_late_copies_total"
	// UnlistedHookMetric counts by hook each stored delivery whose hook is not on the hook list.
	UnlistedHookMetric = "envoy_intake_unlisted_hook_deliveries_total"
	// StoreFullMetric counts by store each write of the processor a full store refused.
	StoreFullMetric = "envoy_intake_store_full_refusals_total"
)

// The outcomes ProcessedMetric counts.
const (
	Processed = "processed"
	Malformed = "malformed"
	Held      = "held"
)

// LateCopyAge is the age past which a copy's envelopes can publish again:
// ENVOY_NOTIFICATIONS' duplicate window (contracts.DeliveryDuplicateWindow).
const LateCopyAge = contracts.DeliveryDuplicateWindow

// ReclaimAge is the age past which an object that no stored delivery and no held record names is
// deleted.
const ReclaimAge = time.Hour

// Config is one processor.
type Config struct {
	// JS reaches the delivery stream and its two durables, the body store and the held bucket,
	// each opened, never made.
	JS nats.JetStreamContext
	// Publisher publishes the envelopes, and CI records the CI observations.
	Publisher Publisher
	CI        CIRecorder
	// Hooks is the hook list (ENVOY_INTAKE_HOOK_LIST).
	Hooks hooks.List
	// Holder names this process in the leases it takes, the held records' timer's among them.
	Holder string
	// VerdictAppID and MentionTrigger are the listener's ENVOY_VERDICT_APP_ID and
	// ENVOY_GITHUB_MENTION_TRIGGER, which the mappers take.
	VerdictAppID   string
	MentionTrigger string
	// Clock is the clock each copy's age, each held record's next try and each object's age are
	// read on.
	Clock clock.Clock
	// Logger takes the processor's lines and Metrics its metrics.
	Logger  *slog.Logger
	Metrics *metrics.Registry
}

// Processor is one running processor.
type Processor struct{}

// New is the processor config describes.
func New(config Config) (*Processor, error) { return nil, errNotBuilt }

// Run takes the stored deliveries of both durables and processes each, until ctx ends.
func (p *Processor) Run(ctx context.Context) error { return errNotBuilt }

// Reclaim is one pass of the object reclaim, which Run makes once an hour and once at its start:
// it deletes each object of the body store that no stored delivery and no held record names and
// that is ReclaimAge old, and answers how many it deleted.
func (p *Processor) Reclaim(ctx context.Context) (int, error) { return 0, errNotBuilt }

// TryHeld is one pass of the held records' timer (held.Timer.Pass), which Run makes each time a
// record's next try comes due: under the timer's lease, it publishes each due record's delivery as
// Run publishes a stored one.
func (p *Processor) TryHeld(ctx context.Context) (held.Report, error) {
	return held.Report{}, errNotBuilt
}
