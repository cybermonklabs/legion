package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sameTime(a *time.Time, b time.Time) bool { return a != nil && a.Equal(b) }

func listenConn(t *testing.T, ctx context.Context, pool *store.Pool, channel string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
		t.Fatalf("listen %s: %v", channel, err)
	}
	return conn
}

func nextNotification(t *testing.T, conn *pgx.Conn, what string) *pgconn.Notification {
	t.Helper()
	notification, err := conn.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for %s: %v", what, err)
	}
	return notification
}

func notifyMarker(t *testing.T, ctx context.Context, pool *store.Pool, channel string) string {
	t.Helper()
	marker := "marker " + testID(t)
	if _, err := pool.Exec(ctx, `select pg_notify($1, $2)`, channel, marker); err != nil {
		t.Fatalf("notify %s with the marker: %v", channel, err)
	}
	return marker
}

func notifiedBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel string) *pgconn.Notification {
	t.Helper()
	marker := notifyMarker(t, ctx, pool, channel)
	notification := nextNotification(t, conn, "the marker notified on "+channel)
	if notification.Channel == channel && notification.Payload == marker {
		return nil
	}
	return notification
}

func notificationsBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel string) []*pgconn.Notification {
	t.Helper()
	marker := notifyMarker(t, ctx, pool, channel)
	var before []*pgconn.Notification
	for {
		notification := nextNotification(t, conn, "the marker notified on "+channel)
		if notification.Channel == channel && notification.Payload == marker {
			return before
		}
		before = append(before, notification)
	}
}

func requireNotifiedBeforeMarker(t *testing.T, ctx context.Context, pool *store.Pool, conn *pgx.Conn, channel, name string, heard bool) {
	t.Helper()
	switch notified := notifiedBeforeMarker(t, ctx, pool, conn, channel); {
	case heard && notified == nil:
		t.Fatalf("%s: nothing was notified before the marker, want a notification on %s", name, channel)
	case !heard && notified != nil:
		t.Fatalf("%s: notified %q on %s before the marker, want nothing", name, notified.Payload, notified.Channel)
	}
}
