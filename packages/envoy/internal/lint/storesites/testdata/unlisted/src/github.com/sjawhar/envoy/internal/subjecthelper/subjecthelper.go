package subjecthelper

import (
	"context"

	"github.com/nats-io/nats.go"
)

type Sender struct {
	NC *nats.Conn
}

func (s Sender) Call(verb, stream string) error {
	return s.Publish("$JS.API.STREAM." + verb + "." + stream)
}

func (s Sender) Publish(subject string) error {
	_, err := s.NC.RequestWithContext(context.Background(), subject, nil)
	return err
}
