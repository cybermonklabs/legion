package nativeclient

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNoAnswer is the error of a request that nobody answered in time, or that nobody listened for.
var ErrNoAnswer = errors.New("nativeclient: no answer")

// Connection is one connection of the session under one set of rights. It ends for good when it
// breaks. It knows nothing of roles.
type Connection interface {
	// Send puts one request on its way, behind every request that was sent before it, and does not wait
	// for the network. id, 32 lowercase hexadecimal characters and new for each request, is the last word
	// of the address at which its answer comes.
	Send(subject string, header nats.Header, body []byte, id string) (Pending, error)
	// Close ends the connection and every open request. It does not call Events.Lost.
	Close()
}

// Pending is a request that has no answer yet.
type Pending interface {
	// Answer waits for the request's one answer and returns its body. Its error is ErrNoAnswer once ctx
	// ends. The request is given up when it returns.
	Answer(ctx context.Context) ([]byte, error)
}

// Events are what a Connection tells the session, each from a goroutine of the connection's.
type Events struct {
	// Push is a message on the session's live subject.
	Push func(body []byte)
	// Lost says once that the connection has broken.
	Lost func(error)
	// Failed is an error of the connection that ends neither it nor a request, such as a subject that the
	// rights do not allow: its request only gets no answer.
	Failed func(error)
}

// Dial opens a connection under rights. It has subscribed the session's own subjects, and the server
// has taken the subscriptions, when it returns.
type Dial func(ctx context.Context, rights Rights, events Events) (Connection, error)

// Rights are what one sign-in gave the session, as the contracts write them (NewRights). The zero Rights
// are those of a session that no sign-in has given any.
type Rights struct {
	// Context is the session's context under these rights, the last part of each subject.
	Context string
	// Authority is the text that states them in each role call.
	Authority string
	// NATS are the options that sign a connection in under them.
	NATS []nats.Option
}

// NewRights are the rights that a sign-in's answer states for session, whose connection signs in with
// options.
func NewRights(session string, answer native.TokenAnswer, options ...nats.Option) (Rights, error) {
	id, err := answer.ContextID(session)
	if err != nil {
		return Rights{}, fmt.Errorf("nativeclient: the session's context: %w", err)
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &answer})
	if err != nil {
		return Rights{}, fmt.Errorf("nativeclient: the session's rights: %w", err)
	}
	return Rights{Context: id, Authority: string(authority), NATS: options}, nil
}
