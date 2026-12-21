// Package jetstream is the part of github.com/nats-io/nats.go/jetstream the rule's tests call.
package jetstream

import "context"

type StreamConfig struct {
	Name string
}

type StreamInfo struct {
	Config StreamConfig
}

type KeyValueStatus interface {
	Bucket() string
}

type Stream interface {
	Info(ctx context.Context) (*StreamInfo, error)
}

type KeyValue interface {
	Bucket() string
	Status(ctx context.Context) (KeyValueStatus, error)
}

type StreamManager interface {
	CreateStream(ctx context.Context, cfg StreamConfig) (Stream, error)
	Stream(ctx context.Context, stream string) (Stream, error)
}

type KeyValueManager interface {
	KeyValue(ctx context.Context, bucket string) (KeyValue, error)
}

type JetStream interface {
	StreamManager
	KeyValueManager
}
