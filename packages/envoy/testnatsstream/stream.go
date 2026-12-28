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

// Subjects are the subjects the notification stream carries, as the listener provisions it.
func Subjects() []string {
	return bus.StreamCarriedSubjects()
}

// SubjectContains reports whether a filter or subscription on pattern takes every message on
// subject, in the bus's subject grammar.
func SubjectContains(pattern, subject string) bool {
	return bus.SubjectContains(pattern, subject)
}
