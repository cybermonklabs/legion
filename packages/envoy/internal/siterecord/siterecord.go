//go:build !storeaudit

// Package siterecord holds the hook points of the store audit's site recorder, which only
// internal/bus calls. The recorder follows the requests on a $JS.API.STREAM. subject of the audited
// processes, the three that internal/storesites lists as run with ENVOY_STREAMS_OPERATOR_MADE, and
// no other request. For them internal/bus passes the options of a legacy JetStream handle through
// LegacyTrace and the handle through JetStream (bus.RecordedJetStream makes such a handle for
// another package), adds TypedTrace, made from a typed handle's options, to the typed handle and
// wraps it in JetStreamNew, calls Raw at a raw stream request, Denied at a publish refusal and
// Closing before Client's Close, Drain and CloseConnection close a connection, and calls Spawn and
// Adopt around a goroutine of its own that sends a request for its caller (bus.Bounded runs such a
// goroutine for another package). Two handles of internal/bus pass no hook, since no audited process
// sends a stream request on them: the CI purge operator's (bus.ConnectCIPurgeOperator), which only
// the ci-purge command makes, and that of Client.EnsureClickHouseDurable, which sends only a
// consumer request.
//
// In a build without the storeaudit tag, production's, each hook does nothing, gives no option and
// hands its handle or options back as it was given. The storeaudit build
// (siterecord_storeaudit.go) records each of those requests with its callers and confirms that it
// reached the server, so the audit (internal/storeaudit) tells which site sent it. It confirms a
// request by its reply, or by a PONG on the socket that carried it once the request has shown it was
// sent: its goroutine parked in nats.go's wait for the reply, or its call's return with an error
// nats.go gives only after the publish. nats.go makes a call's context when the method begins, and a
// listing's pages share one, so a request about to be sent past its call's start plus its wait, as
// one the rig's gate held, may have been given up before its publish: its return with a deadline's
// error is no such sign.
//
// Known limit: a method can make a request's context later than its call's start, and nats.go
// publishes such a request while that context has time left. Where its reply then comes too late or
// never, the recorder drops it all the same, and the audit fails for a request the server did get.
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
