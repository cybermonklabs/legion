package main

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/returnedcallables"
)

func returned(js nats.JetStreamContext) {
	run := returnedcallables.Give(js)
	run("S")
}

func inward(js nats.JetStreamContext) {
	returnedcallables.Invoke(js.StreamInfo)
}

func wrapped(js nats.JetStreamContext) {
	run := returnedcallables.GiveWrapped(js)
	run("S")
}

func main() {}
