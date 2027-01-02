package intakerun

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/topology"
)

// OpenRepeatGuard returns the record of handled deliveries, which both the queues and the direct webhooks
// need: one delivery can come by each. Where its bucket cannot be opened yet, each later use tries again,
// and the delivery goes back to its queue.
func OpenRepeatGuard(ctx context.Context, client *bus.Client, replicas int, logger *slog.Logger) *webhook.RepeatGuard {
	bucket := topology.WebhookHandledBucket
	var mu sync.Mutex
	var current *nats.Conn
	var bound bus.KeyValue
	open := func(ctx context.Context) (bus.KeyValue, error) {
		mu.Lock()
		defer mu.Unlock()
		conn := client.ConnectedConn()
		if conn == nil {
			return bus.KeyValue{}, nats.ErrConnectionClosed
		}
		if current == conn {
			return bound, nil
		}
		js, err := bus.JetStreamOn(conn, nats.MaxWait(bus.RequestTimeout))
		if err != nil {
			return bus.KeyValue{}, err
		}
		var kv bus.KeyValue
		if client.StreamsOperatorMade() {
			kv, err = bus.OpenKeyValue(ctx, conn, js, bucket)
		} else {
			kv, err = bus.EnsureKeyValue(ctx, conn, js, topology.WebhookHandledConfig(replicas))
			if err == nil {
				err = bus.RaiseMaxAge(ctx, conn, js, bucket, topology.WebhookHandledMaxAge)
			}
		}
		if err != nil {
			return bus.KeyValue{}, err
		}
		info, err := js.StreamInfo("KV_"+bucket, nats.Context(ctx))
		eventline.APIError("openIntakeRepeatGuard", "STREAM.INFO", err)
		if err != nil {
			return bus.KeyValue{}, err
		}
		if age := info.Config.MaxAge; age != topology.WebhookHandledMaxAge {
			return bus.KeyValue{}, fmt.Errorf("%s retention %s does not match %s", bucket, age, topology.WebhookHandledMaxAge)
		}
		if info.Config.MaxBytes < topology.WebhookHandledMaxBytes {
			return bus.KeyValue{}, fmt.Errorf("%s max_bytes is %d, need at least %d", bucket, info.Config.MaxBytes, topology.WebhookHandledMaxBytes)
		}
		if info.Config.Discard != nats.DiscardNew || info.Config.DiscardNewPerSubject {
			return bus.KeyValue{}, fmt.Errorf("%s must discard new writes at capacity and allow updates to an existing key", bucket)
		}
		client.KeepBucket(bucket)
		current, bound = conn, kv
		return bound, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := open(ctx); err != nil {
		logger.Warn("webhook repeat records unavailable; intake deliveries will retry", "bucket", bucket, "error", err)
	}
	return webhook.NewRepeatGuard(open)
}
