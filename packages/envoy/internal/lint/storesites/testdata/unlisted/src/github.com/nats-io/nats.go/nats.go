// Package nats is the part of github.com/nats-io/nats.go the rule's tests call.
package nats

import "context"

type Conn struct{}

func (nc *Conn) RequestWithContext(ctx context.Context, subj string, data []byte) (*Msg, error) {
	return nil, nil
}

type Msg struct {
	Subject string
}

type JSOpt interface{}

type SubOpt interface{}

func Bind(stream, consumer string) SubOpt { return nil }

func BindStream(stream string) SubOpt { return nil }

type MsgHandler func(*Msg)

type Subscription struct{}

type StreamConfig struct {
	Name string
}

type StreamInfo struct{}

type KeyValueConfig struct {
	Bucket string
}

type JetStream interface {
	Subscribe(subj string, cb MsgHandler, opts ...SubOpt) (*Subscription, error)
}

type JetStreamManager interface {
	AddStream(cfg *StreamConfig, opts ...JSOpt) (*StreamInfo, error)
	StreamInfo(stream string, opts ...JSOpt) (*StreamInfo, error)
}

type KeyValueManager interface {
	KeyValue(bucket string) (KeyValue, error)
	CreateKeyValue(cfg *KeyValueConfig) (KeyValue, error)
}

type KeyValue interface{}

type JetStreamContext interface {
	JetStream
	JetStreamManager
	KeyValueManager
	ObjectStoreManager
}
