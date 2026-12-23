package testnatsstream

import (
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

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
