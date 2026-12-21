package main

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/consumers"
)

const name = "S"

func main() {}

func legacy(js nats.JetStreamContext) {
	js.StreamInfo("S") // want `storesites: github.com/sjawhar/envoy/cmd/listener legacy calls \(github.com/nats-io/nats.go.JetStreamManager\).StreamInfo on S \[INFO\], which internal/storesites/sites.json does not list: add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"legacy","call":"\(github.com/nats-io/nats.go.JetStreamManager\).StreamInfo","store":"S","ordinal":0,"verbs":\["INFO"\],"reached":\[\]\}`
}

func current(ctx context.Context, js jetstream.JetStream) {
	js.Stream(ctx, "S") // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"current","call":"\(github.com/nats-io/nats.go/jetstream.StreamManager\).Stream","store":"S","ordinal":0,"verbs":\["INFO"\],"reached":\[\]\}`
}

func raw(ctx context.Context, nc *nats.Conn) {
	nc.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+name, nil) // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"raw","call":"\(\*github.com/nats-io/nats.go.Conn\).RequestWithContext","store":"S","ordinal":0,"verbs":\["INFO"\],"reached":\[\]\}`
}

func built(ctx context.Context, nc *nats.Conn) {
	nc.RequestWithContext(ctx, bus.JSAPI("STREAM.INFO", name), nil) // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"built","call":"\(\*github.com/nats-io/nats.go.Conn\).RequestWithContext","store":"S","ordinal":0,"verbs":\["INFO"\],"reached":\[\]\}`
}

func helped(ctx context.Context, js nats.JetStreamContext) {
	bus.EnsureKeyValue(ctx, js, &nats.KeyValueConfig{Bucket: "b"}) // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"helped","call":"github.com/sjawhar/envoy/internal/bus.EnsureKeyValue","store":"KV_b","ordinal":0,"verbs":\["CREATE","INFO","UPDATE"\],"reached":\[\]\}`
}

func subscribed(js nats.JetStreamContext) {
	js.Subscribe("notifications.x", func(*nats.Msg) {}) // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"subscribed","call":"\(github.com/nats-io/nats.go.JetStream\).Subscribe","store":"","ordinal":0,"verbs":\["NAMES"\],"reached":\[\]\}`
	js.Subscribe("notifications.y", func(*nats.Msg) {}, nats.Bind("S", "durable"))
	js.Subscribe("notifications.z", func(*nats.Msg) {}, nats.BindStream("S"))
}

func requested(ctx context.Context, r consumers.Requester) {
	r.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET." + name}) // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"requested","call":"\(github.com/sjawhar/envoy/internal/consumers.Requester\).Request","store":"S","ordinal":0,"verbs":\["MSG.GET"\],"reached":\[\]\}`
}

func valued(ctx context.Context, js nats.JetStreamContext) {
	open := bus.EnsureKeyValue // want `storesites: github.com/sjawhar/envoy/cmd/listener valued calls github.com/sjawhar/envoy/internal/bus.EnsureKeyValue on a store that folds to no constant \[CREATE INFO UPDATE\]: list it once for each store it can take, as \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"valued","call":"github.com/sjawhar/envoy/internal/bus.EnsureKeyValue","store":"<store>","ordinal":0,`
	open(ctx, js, &nats.KeyValueConfig{Bucket: "v"})
}

func made(js nats.JetStreamContext) {
	bus.MakeStream(js, &nats.KeyValueConfig{Bucket: "m"}) // want `add \{"package":"github.com/sjawhar/envoy/cmd/listener","function":"made","call":"github.com/sjawhar/envoy/internal/bus.MakeStream","store":"KV_m","ordinal":0,"verbs":\["CREATE"\],"reached":\[\]\}`
}

func emptyFormat(js nats.JetStreamContext) {
	type config struct{ Name string }
	js.StreamInfo(fmt.Sprintf(config{}.Name)) // want `storesites: github.com/sjawhar/envoy/cmd/listener emptyFormat calls \(github.com/nats-io/nats.go.JetStreamManager\).StreamInfo on a store that folds to no constant \[INFO\]`
}
