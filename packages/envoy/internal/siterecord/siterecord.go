//go:build !storeaudit

// Package siterecord holds the hook points of the store audit's site recorder, which only
// internal/bus calls: it passes the options of each legacy JetStream handle it makes through
// LegacyTrace and JetStream (bus.RecordedJetStream makes such a handle for another package), adds
// TypedTrace, made from a typed handle's options, to each typed one and wraps it in JetStreamNew,
// calls Raw at each raw stream request it sends, Denied at each publish refusal and Closing before
// it closes a connection, and calls Spawn and Adopt around each goroutine of its own that sends a
// request for its caller (bus.Bounded runs such a goroutine for another package). In a build
// without the storeaudit tag, production's, each hook does nothing, gives no option and hands its
// handle or options back as it was given. The storeaudit build (siterecord_storeaudit.go) records
// each stream request with its callers and confirms that it reached the server, so the audit
// (internal/storeaudit) tells which site sent it. It confirms a request by its reply, or by a PONG
// on the socket that carried it once the request has shown it was sent: its goroutine parked in
// nats.go's wait for the reply, or its call's return with an error nats.go gives only after the
// publish. nats.go makes a call's context when the method begins, and a listing's pages share one,
// so a request about to be sent past its call's start plus its wait, as one the rig's gate held,
// may have been given up before its publish: its return with a deadline's error is no such sign.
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
