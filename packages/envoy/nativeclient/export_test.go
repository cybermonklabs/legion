package nativeclient

import (
	"context"

	"github.com/nats-io/nats.go"
)

// What the package's external tests reach of a Session's inside: its link, so a test hands a
// session a fake connection; its position read and the parse of a direct get's answer; the
// decoder of an agent-stream control; and the carrying out of one effect.

// Link is the connection a session drives (link), which a test's fake implements.
type Link = link

// PositionRead is what a read of a context's position found (positionRead).
type PositionRead = positionRead

// StartWith is Start with clk, and with dial for the dial of each connection, which is told of the
// connection's loss by lost and of each asynchronous error by failed.
func StartWith(ctx context.Context, cfg SessionConfig, clk Clock, dial func(ctx context.Context, cid string, lost func(), failed func(error)) (Link, error)) (*Session, error) {
	return start(ctx, cfg, clk, func(ctx context.Context, cid string, events linkEvents) (link, error) {
		return dial(ctx, cid, events.lost, events.failed)
	})
}

// ReadPosition is readPosition, the one read of a context's position.
func ReadPosition(ctx context.Context, conn *nats.Conn, sid, cid string) (PositionRead, error) {
	return readPosition(ctx, conn, sid, cid)
}

// PositionAnswer is positionAnswer, what a direct get's answer says a position key holds.
func PositionAnswer(key string, msg *nats.Msg) (PositionRead, error) {
	return positionAnswer(key, msg)
}

// DecodeControl is decodeControl.
func DecodeControl(msg *nats.Msg) (AgentStreamControl, error) {
	return decodeControl(msg)
}

// NewRequestID is newRequestID, which draws each catch-up request id and each reply token.
func NewRequestID() string { return newRequestID() }

// Apply carries out effect e on s's loop, as if s's machine had returned it, and returns once it
// has.
func Apply(s *Session, e Effect) bool {
	applied := make(chan struct{})
	if !s.post(func() {
		s.apply(e)
		close(applied)
	}) {
		return false
	}
	select {
	case <-applied:
		return true
	case <-s.done:
		return false
	}
}
