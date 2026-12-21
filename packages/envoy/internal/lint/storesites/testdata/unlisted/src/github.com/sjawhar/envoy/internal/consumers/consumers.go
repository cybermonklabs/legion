package consumers

import (
	"context"

	"github.com/nats-io/nats.go"
)

// Requester sends a request: a module interface, whose calls the rule judges by their subject.
type Requester interface {
	Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
}
