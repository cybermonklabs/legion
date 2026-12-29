//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

// NewHeldDurable makes a durable whose handling is fenced by its hold's generation: each
// subscription a take-over makes first advances the hold's generation (duty.AdvanceGeneration), and
// the handling of what that subscription delivers runs under it (duty.WithFence), so a write the
// handling makes through duty.BeginFenced commits only while no later take-over of the durable has
// advanced it.
func NewHeldDurable(natsClient *bus.Client, leases DurableLeases, config func() natsgo.ConsumerConfig,
	key func(*natsgo.Msg) (string, *contracts.Envelope, bool), handle func(HeldMessage), subscribing, bound func(),
	options ...IntakeOption,
) *HeldDurable {
	consumer := func(*intakeTuning) natsgo.ConsumerConfig { return config() }
	held := &HeldDurable{heldDurable: newHeldDurable(tunedBy(options), natsClient, leases, consumer, key, func(delivery *intakeDelivery, message intakeMessage) {
		handle(HeldMessage{Msg: message.msg, Envelope: message.envelope, Key: message.key, delivery: delivery})
	})}
	held.fencedHold, held.subscribing, held.bound = true, subscribing, bound
	return held
}

func (h *HeldDurable) SetStopBudget(budget time.Duration) {
	h.tuning.stopBudget = budget
}

func (h *HeldDurable) Run(ctx context.Context) {
	h.run(ctx)
}

func (h *HeldDurable) Stop() {
	h.nats.Close()
	h.waitFinalizers()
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
	m.delivery.acknowledge(m.Msg, eventline.AckAck)
}

// GiveUp acknowledges the message as Ack does, for a message the handler stops trying without
// handling it, so its line is a give-up rather than an acknowledgement (eventline.AckGiveUp).
func (m HeldMessage) GiveUp() {
	m.delivery.acknowledge(m.Msg, eventline.AckGiveUp)
}

func (m HeldMessage) HandBack() {
	m.delivery.handBack(m.Msg)
}

func (m HeldMessage) HandBackAfter(after time.Duration) bool {
	return m.delivery.handBackOwn(m.Msg, after)
}
