package natsgrant

import (
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	OwnerWakeStream  = bus.Stream
	OwnerWakeDurable = "ownerwake-theorem-session"
	OwnerWakeSubject = "notifications.envoy.ownerwake.theorem-session"
	OwnerInbox       = ReplyRoot + ".owner.theorem-session"
)

// OwnerWakeConsumer is the durable the watch creates after the hub protects it.
func OwnerWakeConsumer() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       OwnerWakeDurable,
		FilterSubject: OwnerWakeSubject,
		AckPolicy:     jetstream.AckExplicitPolicy,
	}
}

// Owner takes replies to pulls in its own inbox. It never subscribes to the
// wake subject itself: the durable keeps wakes while the watch is offline.
func Owner() Permissions {
	const durable = OwnerWakeStream + "." + OwnerWakeDurable
	return built(Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.CREATE." + durable + "." + OwnerWakeSubject,
			jsAPI + "CONSUMER.MSG.NEXT." + durable,
			jsAck + durable + ".>",
			jsAck + "_.*." + durable + ".>",
			"notifications.envoy.mark.owner.theorem-session.*",
			kvSubjects + "envoy_session_ends.end.theorem-session.*",
		},
		Subscribe: []string{OwnerInbox + ".>"},
	})
}
