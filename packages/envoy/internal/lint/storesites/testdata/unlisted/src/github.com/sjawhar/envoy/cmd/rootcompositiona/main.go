package main

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/rootcomposition"
)

type forwarder struct{ js nats.JetStreamContext }

func (f forwarder) StreamInfo(name string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return f.js.StreamInfo(name, opts...)
}

func Run(js nats.JetStreamContext) {
	rootcomposition.Invoke(forwarder{js})
}

func main() {}
