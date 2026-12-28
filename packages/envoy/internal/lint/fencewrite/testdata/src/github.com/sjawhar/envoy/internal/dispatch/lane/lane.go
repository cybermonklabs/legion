// Package lane stands in for a lane that sends through the function its constructor stores.
package lane

import "context"

// Lane sends through send.
type Lane struct {
	send func(ctx context.Context) error
}

// New is the package's first function, as relay.Forward, which hands it send, is relay's.
func New(send func(ctx context.Context) error) *Lane {
	return &Lane{send: send}
}

// Send runs the function the lane holds.
func (l *Lane) Send(ctx context.Context) error {
	return l.send(ctx)
}
