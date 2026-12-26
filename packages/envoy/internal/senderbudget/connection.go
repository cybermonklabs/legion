package senderbudget

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// NewOn builds the shared budget on one serving attempt's existing storage connection.
// Its reads, writes and guarded creates stop with attempt and never reconnect or dial.
// A Charge error grants no permission to perform the send, even if its debit was stored.
func NewOn(attempt context.Context, storage *nats.Conn, limit Limit, now func() time.Time) (*Budget, error) {
	transport, err := bus.NewSenderBudgetTransport(attempt, storage)
	if err != nil {
		return nil, err
	}
	return New(transport, bus.JetStreamAPI{Requests: transport}, limit, now)
}

var _ Transport = (*bus.Client)(nil)
var _ Transport = (*bus.SenderBudgetTransport)(nil)
