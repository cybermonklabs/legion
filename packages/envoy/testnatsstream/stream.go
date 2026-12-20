// Package testnatsstream provisions Envoy's notification stream for tests.
package testnatsstream

import (
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// Settings are the listener's stream settings and the environment its connection reads. Zero
// fields leave the bus's defaults in place: one replica, no byte limit, the process environment
// and the bus's own request wait.
type Settings struct {
	Replicas    int
	MaxBytes    int64
	Environment func(string) (string, bool)
	// RequestWait is the provisioning client's request wait (bus.WithRequestWait) and its start's
	// hang guard (bus.WithStartHangGuard), which also bound its read of the configuration back. A
	// test hands the time left to its give-up, so a server a loaded machine answers late fails no
	// provisioning; no deployment sets it.
	RequestWait time.Duration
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
	opts := make([]bus.ConnectOption, 0, 4)
	if s.Replicas != 0 {
		opts = append(opts, bus.WithReplicas(s.Replicas))
	}
	if s.MaxBytes != 0 {
		opts = append(opts, bus.WithStreamMaxBytes(s.MaxBytes))
	}
	if s.Environment != nil {
		opts = append(opts, bus.WithEnvironment(s.Environment))
	}
	if s.RequestWait != 0 {
		opts = append(opts, bus.WithRequestWait(s.RequestWait), bus.WithStartHangGuard(s.RequestWait))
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
