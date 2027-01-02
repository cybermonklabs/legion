package startup

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const storeMoveFailedLine = "a store that opened before its reconnect hook did not move to the new NATS connection; trying again"

// FollowOpenedStore moves a store to each new connection of the client from now on, and first to the
// one that took the place of opened before this call. A failed first move is tried again until ctx ends.
func FollowOpenedStore(ctx context.Context, client *bus.Client, logger *logging.Logger, store string, opened *nats.Conn, hook func(context.Context, *nats.Conn) error) {
	followOpenedStoreOn(ctx, client, logger, store, opened, hook, clock.Real())
}

func followOpenedStoreOn(ctx context.Context, client *bus.Client, logger *logging.Logger, store string, opened *nats.Conn, hook func(context.Context, *nats.Conn) error, clk clock.Clock) {
	client.AddReconnectHook(hook)
	catchUp := func() error {
		for conn := client.Connection(); conn != opened; conn = client.Connection() {
			if err := hook(ctx, conn); err != nil {
				return err
			}
			opened = conn
		}
		return nil
	}
	err := catchUp()
	if err == nil {
		return
	}
	go func() {
		wait := time.Second
		for err != nil {
			logger.Warn(storeMoveFailedLine, slog.String("store", store), slog.String("error", err.Error()), slog.String("retry_in", wait.String()))
			if clk.Sleep(ctx, wait) != nil {
				return
			}
			err = catchUp()
			wait = min(2*wait, 30*time.Second)
		}
	}()
}
