//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type HeldDurable struct {
	heldDurable
}

type HeldMessage struct {
	Msg      *natsgo.Msg
	Envelope *contracts.Envelope
	Key      string
	delivery *intakeDelivery
}

func NewHeldDurable(natsClient *bus.Client, leases DurableLeases, config func() natsgo.ConsumerConfig,
	key func(*natsgo.Msg) (string, *contracts.Envelope, bool), handle func(HeldMessage), subscribing, bound func(),
	options ...IntakeOption,
) *HeldDurable {
	consumer := func(*intakeTuning) natsgo.ConsumerConfig { return config() }
	held := &HeldDurable{heldDurable: newHeldDurable(tunedBy(options), natsClient, leases, consumer, key, func(delivery *intakeDelivery, message intakeMessage) {
		handle(HeldMessage{Msg: message.msg, Envelope: message.envelope, Key: message.key, delivery: delivery})
	})}
	held.subscribing, held.bound = subscribing, bound
	return held
}

// ApplyNaming names the durable's consumers by naming, the process's ENVOY_CONSUMER_NAMES, by the
// rule StartIntakes names its two durables by (IntakeNaming.apply): in the fixed mode each
// take-over reads the cutover marker in pool before it deletes or creates anything, and over a
// store the cutover converted refuses and tells naming.Converted; in the fresh mode the durable's
// selection record is its row dispatch/<durable> of pool's intake_consumers, each take-over
// connects its generation's connection through connect (dispatch-intake/<durable>/<generation>,
// fresh_names.go), and the client NewHeldDurable was given only reads the stream. The owner calls
// it once, before Run. A durable the family table refuses, none of Dispatch's, is its error.
func (h *HeldDurable) ApplyNaming(pool *store.Pool, connect func(name string) (*bus.Client, error), naming IntakeNaming) error {
	return naming.apply(pool, connect, &h.heldDurable)
}

func (h *HeldDurable) SetStopBudget(budget time.Duration) {
	h.tuning.stopBudget = budget
}

func (h *HeldDurable) Run(ctx context.Context) {
	h.run(ctx)
}

func (h *HeldDurable) Stop() {
	closeDurables(&h.heldDurable)
}

func (h *HeldDurable) Queue(key string, work func(context.Context)) bool {
	h.mu.Lock()
	delivery := h.delivering
	h.mu.Unlock()
	if delivery == nil || delivery.stopping.Load() || !delivery.holdCovers() {
		return false
	}
	return delivery.keys.run(key, intakeMessage{work: work})
}

func (m HeldMessage) Context() context.Context {
	return m.delivery.handling
}

func (m HeldMessage) Ack() {
	m.delivery.acknowledge(m.Msg)
}

func (m HeldMessage) HandBack() {
	m.delivery.handBack(m.Msg)
}

func (m HeldMessage) HandBackAfter(after time.Duration) bool {
	return m.delivery.handBackOwn(m.Msg, after)
}
