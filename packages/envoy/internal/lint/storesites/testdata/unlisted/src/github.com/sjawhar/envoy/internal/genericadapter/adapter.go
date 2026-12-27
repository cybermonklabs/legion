package genericadapter

import "github.com/nats-io/nats.go"

type Opener[T any] struct {
	JS nats.JetStreamContext
}

func (o Opener[T]) Open(bucket string) error {
	_, err := o.JS.KeyValue(bucket)
	return err
}
