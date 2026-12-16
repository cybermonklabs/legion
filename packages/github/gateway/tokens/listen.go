package tokens

import (
	"context"
	"strconv"
	"time"
)

// listenRetry is how long the listener waits before it connects again after losing its connection.
const listenRetry = time.Second

// listen drops a replica's copy of a token another replica rotated, on that rotation's
// notification, until ctx ends.
func (t *Tokens) listen(ctx context.Context) {
	defer close(t.stopped)
	for {
		t.listenOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(listenRetry):
		}
	}
}

// listenOnce listens on one connection of its own until that connection fails or ctx ends.
func (t *Tokens) listenOnce(ctx context.Context) {
	pooled, err := t.pool.Acquire(ctx)
	if err != nil {
		return
	}
	conn := pooled.Hijack()
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = conn.Close(closing)
	}()
	if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
		return
	}
	// A rotation notified while no connection listened is lost, so every copy is read again.
	t.forgetAll()
	for {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			return
		}
		if installation, err := strconv.ParseInt(notification.Payload, 10, 64); err == nil {
			t.forget(installation)
		}
	}
}
