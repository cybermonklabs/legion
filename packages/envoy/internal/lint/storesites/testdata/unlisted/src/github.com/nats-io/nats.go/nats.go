// Package nats is the part of github.com/nats-io/nats.go the rule's tests call.
package nats

import (
	"context"
	"time"
)

type Conn struct{}

func (nc *Conn) Request(subj string, data []byte, timeout time.Duration) (*Msg, error) {
	return nil, nil
}

func (nc *Conn) RequestWithContext(ctx context.Context, subj string, data []byte) (*Msg, error) {
	return nil, nil
}

func (nc *Conn) RequestMsgWithContext(ctx context.Context, msg *Msg) (*Msg, error) {
	return nil, nil
}

type Msg struct {
	Subject string
	Data    []byte
}

func NewMsg(subject string) *Msg { return &Msg{Subject: subject} }

type JSOpt interface{}

type SubOpt interface{}

func Bind(stream, consumer string) SubOpt { return nil }

func BindStream(stream string) SubOpt { return nil }

func Durable(name string) SubOpt { return nil }

type MsgHandler func(*Msg)

type Subscription struct{}

type StreamConfig struct {
	Name     string
	Subjects []string
}

type StreamInfo struct {
	Config StreamConfig
}

type KeyValueConfig struct {
	Bucket string
}

type KeyValueStatus interface {
	Bucket() string
}

type JetStream interface {
	Subscribe(subj string, cb MsgHandler, opts ...SubOpt) (*Subscription, error)
}

type JetStreamManager interface {
	AddStream(cfg *StreamConfig, opts ...JSOpt) (*StreamInfo, error)
	UpdateStream(cfg *StreamConfig, opts ...JSOpt) (*StreamInfo, error)
	StreamInfo(stream string, opts ...JSOpt) (*StreamInfo, error)
}

type KeyValueManager interface {
	KeyValue(bucket string) (KeyValue, error)
	CreateKeyValue(cfg *KeyValueConfig) (KeyValue, error)
}

type KeyValue interface {
	Bucket() string
	Get(key string) ([]byte, error)
	Status() (KeyValueStatus, error)
}

type JetStreamContext interface {
	JetStream
	JetStreamManager
	KeyValueManager
}
