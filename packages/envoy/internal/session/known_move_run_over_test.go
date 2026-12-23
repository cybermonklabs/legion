package session

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/logtest"
)

// If this test fails because it is brittle, delete it.
func TestAMoveWhoseRunIsOverArmsNoRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, srv *testnats.Server, client *bus.Client) context.Context
		arms    bool
	}{
		{
			name: "the connection is reconnecting and the context is live",
			arrange: func(t *testing.T, srv *testnats.Server, client *bus.Client) context.Context {
				srv.Stop(t)
				if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool { return client.Conn.Status() == nats.RECONNECTING }) {
					t.Fatalf("the connection reads %v 10s after its server stopped, want RECONNECTING", client.Conn.Status())
				}
				return context.Background()
			},
		},
		{
			name: "the context ended",
			arrange: func(*testing.T, *testnats.Server, *bus.Client) context.Context {
				ended, end := context.WithCancel(context.Background())
				end()
				return ended
			},
		},
		{
			name: "the run is live and the bucket is gone",
			arrange: func(t *testing.T, _ *testnats.Server, client *bus.Client) context.Context {
				if err := client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
					t.Fatalf("delete the known-session bucket: %v", err)
				}
				return context.Background()
			},
			arms: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			bustest.ProvisionURL(t, uri, 1)
			client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			if buffer, reconnects := client.Conn.Opts.ReconnectBufSize, client.Conn.Opts.MaxReconnect; buffer != -1 || reconnects != -1 {
				t.Fatalf("the connection has ReconnectBufSize %d and MaxReconnect %d, want -1 and -1 as the bus sets them", buffer, reconnects)
			}
			known, err := OpenKnownSessions(t.Context(), client.Conn,
				WithKnownSessionReplicas(1),
				WithKnownSessionLogger(slog.New(slog.NewTextHandler(&logtest.Buffer{}, nil))),
				withKnownSessionRetry(time.Hour, time.Hour))
			if err != nil {
				t.Fatalf("open the known-session store: %v", err)
			}
			t.Cleanup(known.StopWatch)
			ready, cancelReady := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancelReady()
			if err := known.WaitForCacheReady(ready); err != nil || !known.Opened() {
				t.Fatalf("the store's watcher is not open (WaitForCacheReady %v, Opened %t); the case needs one open", err, known.Opened())
			}
			if repairRunning(known) {
				t.Fatal("a retry runs before the move; the case needs none")
			}

			ctx := tc.arrange(t, srv, client)
			if err := known.Rewatch(ctx, client.Conn); err == nil {
				t.Fatal("the move succeeded; the case needs one that fails")
			}
			if armed := repairRunning(known); armed != tc.arms {
				t.Fatalf("the failed move armed the store's retry: %t, want %t", armed, tc.arms)
			}
		})
	}
}
