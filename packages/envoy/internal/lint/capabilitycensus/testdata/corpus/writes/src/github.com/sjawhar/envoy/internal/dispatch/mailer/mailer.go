// Package mailer stands in for the mail relay's sender, which main wires into the server's Deps.
// No package of api's closure imports it.
package mailer

import (
	"context"
	"errors"
)

// Sender sends mail through the deployment's relay.
type Sender struct {
	relay string
}

// errNoRelay is Send's answer where the deployment names no relay.
var errNoRelay = errors.New("the deployment names no mail relay")

// Send sends a step's mail to to through the relay.
func (s *Sender) Send(ctx context.Context, to string) error {
	if s.relay == "" {
		return errNoRelay
	}
	return ctx.Err()
}
