package sessionmail

import (
	"context"
	"github.com/nats-io/nats.go"
)

// NewClient creates a client over a request transport.
func NewClient(func(context.Context, string, []byte) ([]byte, error)) Service { return nil }

// NewNATS creates a client over NATS.
func NewNATS(*nats.Conn, context.Context) Service { return nil }
