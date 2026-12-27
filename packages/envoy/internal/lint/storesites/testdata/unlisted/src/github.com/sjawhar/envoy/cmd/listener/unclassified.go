package main

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

var streamVerb = "INFO"

func unclassified(ctx context.Context, nc *nats.Conn) {
	nc.RequestWithContext(ctx, "$JS.API.STREAM.SNAPSHOT.S", nil)       // want `storesites: github.com/sjawhar/envoy/cmd/listener unclassified calls \(\*github.com/nats-io/nats.go.Conn\).RequestWithContext with a stream-API subject whose verb the rule cannot classify: \$JS.API.STREAM.SNAPSHOT.S`
	nc.RequestWithContext(ctx, "$JS.API.STREAM."+streamVerb+".S", nil) // want `storesites: github.com/sjawhar/envoy/cmd/listener unclassified calls \(\*github.com/nats-io/nats.go.Conn\).RequestWithContext with a stream-API subject whose verb the rule cannot classify: \$JS.API.STREAM.\{\?\}.S`
}

func helperVerb(ctx context.Context, nc *nats.Conn) {
	bus.RequestStream(ctx, nc, "INFO", "S")     // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"helperVerb","call":"github.com/sjawhar/envoy/internal/bus.RequestStream","store":"S","ordinal":0,"verbs":\["INFO"\],"reached":\[\]\}`
	bus.RequestStream(ctx, nc, "SNAPSHOT", "S") // want `storesites: github.com/sjawhar/envoy/cmd/listener helperVerb calls github.com/sjawhar/envoy/internal/bus.RequestStream with a stream-API subject whose verb the rule cannot classify: \$JS.API.STREAM.SNAPSHOT.S`
	bus.RequestStream(ctx, nc, streamVerb, "S") // want `storesites: github.com/sjawhar/envoy/cmd/listener helperVerb calls github.com/sjawhar/envoy/internal/bus.RequestStream with a stream-API subject whose verb the rule cannot classify: \$JS.API.STREAM.\{\?\}.S`
}
