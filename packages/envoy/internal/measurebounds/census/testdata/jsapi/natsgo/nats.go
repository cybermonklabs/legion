// Package nats stands in for nats.go's root package in the census's -jsapi test: the types and
// methods the test module calls, each sending what nats.go's own sends, so the census grows its
// sets from the same seeds.
package nats

import (
	"context"
	"time"
)

type Msg struct {
	Subject string
	Data    []byte
}

type MsgHandler func(msg *Msg)

type Conn struct{}

func (nc *Conn) Request(subj string, data []byte, timeout time.Duration) (*Msg, error) {
	return nc.RequestMsg(&Msg{Subject: subj, Data: data}, timeout)
}

func (nc *Conn) RequestWithContext(ctx context.Context, subj string, data []byte) (*Msg, error) {
	return nc.RequestMsgWithContext(ctx, &Msg{Subject: subj, Data: data})
}

func (nc *Conn) RequestMsg(msg *Msg, timeout time.Duration) (*Msg, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return nc.RequestMsgWithContext(ctx, msg)
}

// RequestMsgWithContext takes its reply on a subscription of its own, which it unsubscribes, as
// nats.go's does.
func (nc *Conn) RequestMsgWithContext(ctx context.Context, msg *Msg) (*Msg, error) {
	reply := &Subscription{}
	defer reply.Unsubscribe()
	return &Msg{}, ctx.Err()
}

func (nc *Conn) JetStream() (JetStreamContext, error) {
	return &js{nc: nc}, nil
}

// Subscription is a core subscription, or a JetStream one, whose consumer its Unsubscribe deletes
// when nats.go made that consumer.
type Subscription struct {
	js       *js
	consumer string
}

func (s *Subscription) Unsubscribe() error {
	if s.js == nil {
		return nil
	}
	_, err := s.js.apiRequestWithContext(context.Background(), "$JS.API.CONSUMER.DELETE.STREAM."+s.consumer, nil)
	return err
}

// KeyWatcher is a watch of a bucket's keys.
type KeyWatcher interface {
	Stop() error
}

// watcher's Stop unsubscribes the consumer nats.go made for the watch, which deletes it, as
// nats.go's key-value watcher's does.
type watcher struct {
	sub *Subscription
}

func (w *watcher) Stop() error {
	return w.sub.Unsubscribe()
}

type PubAck struct{}

type StreamInfo struct{}

type ConsumerInfo struct{}

type ConsumerConfig struct {
	Durable string
}

type JetStreamContext interface {
	JetStream
	JetStreamManager
}

type JetStream interface {
	Publish(subj string, data []byte) (*PubAck, error)
	Subscribe(subj string, cb MsgHandler) (*Subscription, error)
}

type JetStreamManager interface {
	StreamInfo(stream string) (*StreamInfo, error)
	ConsumerInfo(stream, consumer string) (*ConsumerInfo, error)
	AddConsumer(stream string, config *ConsumerConfig) (*ConsumerInfo, error)
	UpdateConsumer(stream string, config *ConsumerConfig) (*ConsumerInfo, error)
}

type js struct {
	nc *Conn
}

func (js *js) apiRequestWithContext(ctx context.Context, subj string, data []byte) (*Msg, error) {
	return js.nc.RequestWithContext(ctx, subj, data)
}

// Publish waits for the stream's acknowledgement, a reply to a publish: no API request.
func (js *js) Publish(subj string, data []byte) (*PubAck, error) {
	_, err := js.nc.RequestMsg(&Msg{Subject: subj, Data: data}, time.Second)
	return &PubAck{}, err
}

// Subscribe reads its consumer's info before it binds, as nats.go's Subscribe does.
func (js *js) Subscribe(subj string, cb MsgHandler) (*Subscription, error) {
	_, err := js.ConsumerInfo("STREAM", "durable")
	return &Subscription{}, err
}

func (js *js) StreamInfo(stream string) (*StreamInfo, error) {
	_, err := js.apiRequestWithContext(context.Background(), "$JS.API.STREAM.INFO."+stream, nil)
	return &StreamInfo{}, err
}

func (js *js) ConsumerInfo(stream, consumer string) (*ConsumerInfo, error) {
	_, err := js.apiRequestWithContext(context.Background(), "$JS.API.CONSUMER.INFO."+stream+"."+consumer, nil)
	return &ConsumerInfo{}, err
}

func (js *js) AddConsumer(stream string, config *ConsumerConfig) (*ConsumerInfo, error) {
	_, err := js.apiRequestWithContext(context.Background(), "$JS.API.CONSUMER.CREATE."+stream+"."+config.Durable, nil)
	return &ConsumerInfo{}, err
}

func (js *js) UpdateConsumer(stream string, config *ConsumerConfig) (*ConsumerInfo, error) {
	_, err := js.apiRequestWithContext(context.Background(), "$JS.API.CONSUMER.CREATE."+stream+"."+config.Durable, nil)
	return &ConsumerInfo{}, err
}
