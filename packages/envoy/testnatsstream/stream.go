// Package testnatsstream provisions Envoy's notification stream for tests.
package testnatsstream

import (
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// Settings are the listener's stream settings, the environment its connection reads and when the
// caller gives up. Zero fields leave the bus's defaults in place: one replica, no byte limit, the
// process environment and the bus's own waits.
type Settings struct {
	Replicas    int
	MaxBytes    int64
	Environment func(string) (string, bool)
	// GiveUp is when the caller's own wait ends, a test's give-up: the owning connect's start and
	// every JetStream request of it wait for the server until then (bus.WithStartHangGuard,
	// bus.WithRequestWait), in place of the bus's 36 s guard and 10 s request wait, which a loaded
	// runner can pass. Zero keeps the bus's waits, as natsd's provisioning does.
	GiveUp time.Time
}

// Provision is the one body that makes the notification stream for a test. It stands in for the
// provisioning step by making the same foreground owning connect a listener makes, reading back
// the server's configuration and closing the client before returning. Close waits for the keeper
// to end, so the fixture leaves no client to change the stream during the test.
//
// The fixture lives outside cmd/dispatch and internal/dispatch so neither tree writes a stream.
// It is public so packages/daemon can call it through its module's replace: Go's
// internal-package rule keeps that module from importing internal/bus/bustest.
func Provision(urls []string, s Settings) (natsgo.StreamConfig, error) {
	opts := make([]bus.ConnectOption, 0, 5)
	if !s.GiveUp.IsZero() {
		left := time.Until(s.GiveUp)
		opts = append(opts, bus.WithStartHangGuard(left), bus.WithRequestWait(left))
	}
	if s.Replicas != 0 {
		opts = append(opts, bus.WithReplicas(s.Replicas))
	}
	if s.MaxBytes != 0 {
		opts = append(opts, bus.WithStreamMaxBytes(s.MaxBytes))
	}
	if s.Environment != nil {
		opts = append(opts, bus.WithEnvironment(s.Environment))
	}
	client, err := bus.ConnectOwningStream(urls, opts...)
	if err != nil {
		return natsgo.StreamConfig{}, fmt.Errorf("provision %s: %w", bus.Stream, err)
	}
	defer client.Close()

	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		return natsgo.StreamConfig{}, fmt.Errorf("read the provisioned %s configuration: %w", bus.Stream, err)
	}
	return info.Config, nil
}
