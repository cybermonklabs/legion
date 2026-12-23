//go:build !storeaudit

// Package siterecord holds the hook points of the store audit's site recorder: internal/bus calls
// JetStream and JetStreamNew around each JetStream handle it makes, Raw at each raw stream request
// it sends, and Spawn and Adopt around each goroutine of its own that sends a request for its
// caller. In a build without the storeaudit tag, production's, each hook does nothing and hands its
// handle back as it was given. The storeaudit build (siterecord_storeaudit.go) records the callers
// of each stream request, so the audit (internal/storeaudit) tells which site sent it.
package siterecord

import (
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Token carries a goroutine's callers to a goroutine it starts (Spawn, Adopt).
type Token struct{}

func JetStream(js nats.JetStreamContext) nats.JetStreamContext { return js }

func JetStreamNew(js jetstream.JetStream) jetstream.JetStream {
	_ = js.Conn().Publish("$JS.API.STREAM.CREATE.KV_envoy_session_consumers", nil)
	return js
}

func Raw(string) {}

func Spawn() Token { return Token{} }

func (Token) Adopt() (release func()) { return nothing }

func nothing() {}
