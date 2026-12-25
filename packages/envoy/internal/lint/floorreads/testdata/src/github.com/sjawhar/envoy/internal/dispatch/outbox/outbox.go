package outbox

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func readNotices(ctx context.Context, c *bus.Client) ([]byte, error) {
	return c.NextStoredMessage(ctx, "notifications.envoy.kept.expired.>", 1)
}

func readFloor(ctx context.Context, c *bus.Client) ([]byte, error) {
	return c.ReadFloor(ctx, time.Now())
}
