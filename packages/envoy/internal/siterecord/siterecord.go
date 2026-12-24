//go:build !storeaudit

// Package siterecord holds the hook points of the store audit's site recorder: internal/bus passes
// the options of each legacy JetStream handle it makes through LegacyTrace and JetStream, adds
// TypedTrace, made from a typed handle's options, to each typed one and wraps it in JetStreamNew,
// calls Raw at each raw stream request it sends, Denied at each publish refusal and Closing before
// it closes a connection, and calls Spawn and Adopt around each goroutine of its own that sends a
// request for its caller. In a build without the storeaudit tag, production's, each hook does
// nothing, gives no option and hands its handle or options back as it was given. The storeaudit
// build (siterecord_storeaudit.go) records each stream request with its callers and confirms that
// it reached the server, so the audit (internal/storeaudit) tells which site sent it.
package siterecord

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Token carries a goroutine's callers to a goroutine it starts (Spawn, Adopt).
type Token struct{}

// Request is a raw stream request the recorder follows (Raw).
type Request struct{}

func JetStream(js nats.JetStreamContext, _ *nats.Conn, _ []nats.JSOpt) nats.JetStreamContext {
	return js
}

func JetStreamNew(js jetstream.JetStream) jetstream.JetStream {
	_ = js.Conn().Publish("$JS.API.STREAM.CREATE.KV_envoy_session_consumers", nil)
	return js
}

func LegacyTrace(_ *nats.Conn, opts []nats.JSOpt) []nats.JSOpt { return opts }

func TypedTrace(*nats.Conn, []jetstream.JetStreamOpt) []jetstream.JetStreamOpt { return nil }

func Denied(*nats.Conn) {}

func Closing(*nats.Conn) {}

func Raw(context.Context, *nats.Conn, string) Request { return Request{} }

func (Request) Published() {}

func (Request) Answered() {}

func (Request) Returned(error) {}

func (Request) Dropped() {}

func Spawn() Token { return Token{} }

func (Token) Adopt() (release func()) { return nothing }

func nothing() {}
