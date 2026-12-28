package session

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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
				waitFor(t, "the connection to read RECONNECTING after its server stopped", func() bool {
					return client.Conn.Status() == nats.RECONNECTING
				})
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
				js, err := jetStreamUntilGiveUp(t, client.Conn)
				if err != nil {
					t.Fatalf("open a JetStream context on the store's connection: %v", err)
				}
				if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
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
			client, err := bus.Connect([]string{uri}, append(givenUpWallOptions(t), bus.WithName(t.Name()))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			if buffer, reconnects := client.Conn.Opts.ReconnectBufSize, client.Conn.Opts.MaxReconnect; buffer != -1 || reconnects != -1 {
				t.Fatalf("the connection has ReconnectBufSize %d and MaxReconnect %d, want -1 and -1 as the bus sets them", buffer, reconnects)
			}
			fake := clocktest.New(time.Now())
			known, err := OpenKnownSessions(t.Context(), client.Conn, append(givenUpKnownOptions(t),
				WithKnownSessionReplicas(1),
				WithKnownSessionLogger(slog.New(slog.NewTextHandler(&lockedWriter{}, nil))),
				WithKnownSessionTimers(fake),
				withKnownSessionRetry(7*time.Second, time.Minute))...)
			if err != nil {
				t.Fatalf("open the known-session store: %v", err)
			}
			t.Cleanup(known.StopWatch)
			cacheReady(t, "the known-session store's first servable read", known)
			if !known.Opened() {
				t.Fatal("the store's watcher is not open once its first read ended; the case needs one open")
			}
			if repairRunning(known) {
				t.Fatal("a retry runs before the move; the case needs none")
			}

			ctx := tc.arrange(t, srv, client)
			err = known.Rewatch(ctx, client.Conn)
			if err == nil {
				t.Fatal("the move succeeded; the case needs one that fails")
			}
			if armed := repairRunning(known); armed != tc.arms {
				t.Fatalf("the failed move armed the store's retry: %t, want %t", armed, tc.arms)
			}
			if tc.arms {
				if errors.Is(err, nats.ErrPermissionViolation) || !errors.Is(err, nats.ErrBucketNotFound) {
					t.Fatalf("the move failed with %v, want a missing-bucket error, not a permission error", err)
				}
				fake.AwaitArmedAt(t, "the generic retry after the bucket-gone move", fake.Now().Add(known.retryFirst))
			}
		})
	}
}
