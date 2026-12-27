// Package jetstream is the part of github.com/nats-io/nats.go/jetstream the rule's tests call.
package jetstream

import "context"

type Stream interface{}

type StreamManager interface {
	Stream(ctx context.Context, stream string) (Stream, error)
}

type JetStream interface {
	StreamManager
	ObjectStoreManager
}
