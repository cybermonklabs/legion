package adapter

import "github.com/nats-io/nats.go"

type Opener struct {
	JS nats.JetStreamContext
}

func (o Opener) Open(bucket string) error {
	_, err := o.JS.KeyValue(bucket)
	return err
}

type LocalOpener struct{}

func (LocalOpener) Open(bucket string) error {
	return nil
}
