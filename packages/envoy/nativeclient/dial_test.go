package nativeclient_test

import (
	"context"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/nativeclient"
)

func TestADialThroughNATSLastsAsLongAsTheHostSets(t *testing.T) {
	t.Parallel()
	hangs := func(t *testing.T, ctx context.Context) error {
		select {
		case <-ctx.Done():
		case <-t.Context().Done():
		}
		return context.Canceled
	}
	finds := func(context.Context) ([]string, error) { return []string{"192.0.2.1", "192.0.2.2"}, nil }
	for _, run := range []struct {
		name    string
		network func(t *testing.T) *pushNetwork
	}{
		{"the lookup hangs", func(t *testing.T) *pushNetwork {
			return &pushNetwork{lookup: func(ctx context.Context) ([]string, error) { return nil, hangs(t, ctx) }}
		}},
		{"an address hangs", func(t *testing.T) *pushNetwork {
			return &pushNetwork{lookup: finds, dial: func(ctx context.Context) (net.Conn, error) { return nil, hangs(t, ctx) }}
		}},
		{"the handshake hangs", func(t *testing.T) *pushNetwork {
			return &pushNetwork{lookup: finds, dial: func(context.Context) (net.Conn, error) {
				near, far := net.Pipe()
				context.AfterFunc(t.Context(), func() { _ = far.Close() })
				go func() { _, _ = io.Copy(io.Discard, far) }()
				return near, nil
			}}
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				network := run.network(t)
				dial := nativeclient.NATS(nativeclient.NATSConfig{
					Servers: []string{"nats://hub.example:4222"}, Session: mySession, Name: "test", Resolver: network, Dialer: network,
				})
				lasted := make(chan time.Duration, 16)
				r := newRig(t, reviewer)
				r.config.Times.Dial = time.Minute
				r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
					begun := time.Now()
					c, err := dial(ctx, rights, events)
					lasted <- time.Since(begun)
					return c, err
				}
				r.start(t)
				after(90 * time.Second)
				select {
				case first := <-lasted:
					pushWithin(t, "the session's first dial lasts", first, time.Minute, time.Minute)
				default:
					t.Error("the session's first dial still runs after 90 seconds, want its end after the host's minute")
				}
			})
		})
	}
}

func TestTheEndOfASignInIsNoWarning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(10 * time.Minute)
		r.svc.mu.Lock()
		events := r.svc.conn.events
		r.svc.mu.Unlock()
		events.Failed(nats.ErrAuthExpired)
		r.svc.lose(nil)
		after(time.Minute)
		if lines := r.logs.lines("WARN"); len(lines) != 0 {
			t.Errorf("a healthy session warns of %q", lines)
		}
		if !slices.ContainsFunc(r.logs.lines("INFO"), func(line string) bool { return strings.Contains(line, "the session's sign-in has ended") }) {
			t.Error("the log does not say why the connection has ended")
		}
	})
}
