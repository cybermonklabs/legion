package main

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fixture"
)

func TestFixture(t *testing.T) {
	var js nats.JetStreamContext
	fixture.Read(js)
}
