package store

import (
	"context"
	"testing"
	"time"
)

// NotifyCommits sends one notification on CommitsChannel for each payload, which a LISTEN on the
// channel hears, on the test database DISPATCH_TEST_DATABASE_URL names (openTestStore skips without
// one). The statement is autocommitted, so each notification is delivered at once, and the test
// hears one per payload regardless of the order they arrive in.
func TestNotifyCommitsNotifiesEachPayloadOnCommitsChannel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := openTestStore(t).Pool
	conn, err := pool.Listener(ctx)
	if err != nil {
		t.Fatalf("listener connection: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "listen "+CommitsChannel); err != nil {
		t.Fatalf("listen %s: %v", CommitsChannel, err)
	}

	payloads := []string{"1700000000000000:1,2", "1700000000000001:3"}
	if err := NotifyCommits(ctx, pool, payloads); err != nil {
		t.Fatalf("NotifyCommits: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got := map[string]bool{}
	for range payloads {
		notification, err := conn.WaitForNotification(waitCtx)
		if err != nil {
			t.Fatalf("waiting for a notification: %v", err)
		}
		if notification.Channel != CommitsChannel {
			t.Fatalf("notification on channel %q, want %q", notification.Channel, CommitsChannel)
		}
		got[notification.Payload] = true
	}
	for _, payload := range payloads {
		if !got[payload] {
			t.Fatalf("no notification carried payload %q; heard %v", payload, got)
		}
	}
}
