//go:build !storeaudit

// Package siterecord holds the store audit's request hooks. Untagged builds use original dependencies
// and no-op hooks, retaining their handles, options and native request behavior without recording.
//
// Tagged builds observe candidates for $JS.API.STREAM. requests. Traced calls arm only after the
// caller's request observer returns. Raw calls arm only through the evaluated native-publication
// adapter's selected attempt. The observed NATS package selects one candidate-specific atomic cell at
// native entry and populates it only after that candidate's publication is queued on a dialed socket.
// The cell proves enqueue identity, not delivery.
//
// Both replies and fences require the candidate's populated cell. Confirmation records the receipt
// socket's endpoints. An unanswered request needs a write-error-free round trip followed by a read
// showing that the receipt socket is still the newest dialed socket. An empty cell receives no credit.
// Closing waits boundedly for other goroutines' empty cells, then fences eligible queued requests.
//
// Generated origin, application, native API/operation/role and Raw actual-publication evidence remain
// independent of physical confirmation. Adoption retains causal ancestry, never another candidate's
// receipt. The audit checks that connected evidence and independently accounts for each server
// observation once; a receipt or a confirmation alone supplies no site attribution.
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

func JetStreamNew(js jetstream.JetStream) jetstream.JetStream { return js }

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
