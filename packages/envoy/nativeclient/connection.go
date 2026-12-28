package nativeclient

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
)

// ErrNoAnswer is the error of a Request that nobody answered in time, or that nobody listened for.
var ErrNoAnswer = errors.New("nativeclient: no answer")

// Connection is one connection of the session under one set of rights. It ends for good when it
// breaks. It knows nothing of roles.
type Connection interface {
	// Request sends one request and returns the body of its one answer, or an error that is
	// ErrNoAnswer once ctx ends.
	Request(ctx context.Context, subject string, header nats.Header, body []byte) ([]byte, error)
	// Close ends the connection. It ends every open Request and does not call Events.Lost.
	Close()
}

// Events are what a Connection tells the session, each from a goroutine of the connection's.
type Events struct {
	// Push is a message on the session's live subject.
	Push func(body []byte)
	// Lost says once that the connection has broken.
	Lost func(error)
}

// Dial opens a connection under rights. It has subscribed the session's own subjects, and the server
// has taken the subscriptions, when it returns.
type Dial func(ctx context.Context, rights Rights, events Events) (Connection, error)

// Rights are what one sign-in gave the session, as the contracts write them.
type Rights struct {
	// Context is the session's context under these rights, the last part of each subject.
	Context string
	// Authority is the text that states them in each role call.
	Authority string
	// NATS are the options that sign a connection in under them.
	NATS []nats.Option
}
