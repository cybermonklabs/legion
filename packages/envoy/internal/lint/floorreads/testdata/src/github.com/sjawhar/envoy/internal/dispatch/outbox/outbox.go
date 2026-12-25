package outbox

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func readNotices(ctx context.Context, c *bus.Client) ([]byte, error) {
	return c.NextStoredMessage(ctx, "notifications.envoy.kept.expired.>", 1)
}
