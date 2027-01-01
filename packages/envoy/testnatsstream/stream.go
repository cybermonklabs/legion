package testnatsstream

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type Settings struct {
	Replicas    int
	MaxBytes    int64
	Environment func(string) (string, bool)
	RequestWait time.Duration
	Logger      *slog.Logger
	GiveUp      time.Time
}

func Provision(urls []string, s Settings) (natsgo.StreamConfig, error) {
	ctx := context.Background()
	var opts []bus.ConnectOption
	var requests []natsgo.JSOpt
	if !s.GiveUp.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, s.GiveUp)
		defer cancel()
		left := time.Until(s.GiveUp)
		if left <= 0 {
			return natsgo.StreamConfig{}, fmt.Errorf("provision %s: %w", bus.Stream, context.DeadlineExceeded)
		}
		bounds := fixtureClock{Clock: clock.Real(), giveUp: s.GiveUp}
		opts = append(opts,
			bus.WithClock(bounds),
			bus.WithDialClock(bounds),
			bus.WithStartHangGuard(left),
			bus.WithRequestWait(left),
		)
		requests = append(requests, natsgo.Context(ctx))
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
	if s.RequestWait != 0 {
		opts = append(opts, bus.WithRequestWait(s.RequestWait), bus.WithStartHangGuard(s.RequestWait))
	}
	if s.Logger != nil {
		opts = append(opts, bus.WithLogger(s.Logger))
	}
	client, err := connect(ctx, urls, opts)
	if err != nil {
		return natsgo.StreamConfig{}, fmt.Errorf("provision %s: %w", bus.Stream, err)
	}
	defer client.Close()

	info, err := client.JS().StreamInfo(bus.Stream, requests...)
	if err != nil {
		return natsgo.StreamConfig{}, fmt.Errorf("read the provisioned %s configuration: %w", bus.Stream, err)
	}
	return info.Config, nil
}

func connect(ctx context.Context, urls []string, opts []bus.ConnectOption) (*bus.Client, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return bus.ConnectOwningStream(urls, opts...)
	}
	type start struct {
		client *bus.Client
		err    error
	}
	started := make(chan start)
	go func() {
		if ctx.Err() != nil {
			return
		}
		client, err := bus.ConnectOwningStream(urls, opts...)
		select {
		case started <- start{client, err}:
		case <-ctx.Done():
			if client != nil {
				client.Close()
			}
		}
	}()
	select {
	case result := <-started:
		return result.client, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type fixtureClock struct {
	clock.Clock
	giveUp time.Time
}

func (c fixtureClock) WithTimeoutCause(ctx context.Context, wait time.Duration, cause error) (context.Context, context.CancelFunc) {
	at := c.Now().Add(wait)
	if c.giveUp.Before(at) {
		at = c.giveUp
	}
	return c.WithDeadlineCause(ctx, at, cause)
}

func (c fixtureClock) Sleep(ctx context.Context, wait time.Duration) error {
	ctx, cancel := c.WithDeadline(ctx, c.giveUp)
	defer cancel()
	if err := c.Clock.Sleep(ctx, wait); err != nil {
		return err
	}
	if !c.Now().Before(c.giveUp) {
		return context.DeadlineExceeded
	}
	return ctx.Err()
}

// Subjects are the subjects the notification stream carries, as the listener provisions it.
func Subjects() []string {
	return bus.StreamCarriedSubjects()
}
