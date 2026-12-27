package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type HeldDurable struct {
	heldDurable
}

type HeldMessage struct {
	Msg      *envoybus.DurableMessage
	Envelope *contracts.Envelope
	Key      string
	delivery *intakeDelivery
}

func NewHeldDurable(natsClient *envoybus.Publisher, consumer *envoybus.PushConsumer, leases DurableLeases, config func() envoybus.ConsumerConfig,
	key func(*envoybus.DurableMessage) (string, *contracts.Envelope, bool), handle func(HeldMessage), subscribing, bound func(),
	options ...IntakeOption,
) *HeldDurable {
	declaration := func(*intakeTuning) envoybus.ConsumerConfig { return config() }
	held := &HeldDurable{heldDurable: newHeldDurable(tunedBy(options), natsClient, consumer, leases, declaration, key, func(delivery *intakeDelivery, message intakeMessage) {
		handle(HeldMessage{Msg: message.msg, Envelope: message.envelope, Key: message.key, delivery: delivery})
	})}
	held.subscribing, held.bound = subscribing, bound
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
	m.delivery.acknowledge(m.Msg)
}

func (m HeldMessage) HandBack() {
	m.delivery.handBack(m.Msg)
}

func (m HeldMessage) HandBackAfter(after time.Duration) bool {
	return m.delivery.handBackOwn(m.Msg, after)
}
