package mergebot

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/envoybus"
)

// SetRunnerConsumerWaitsForTest changes the consumer's waits before it is bound or run.
func SetRunnerConsumerWaitsForTest(c *RunnerConsumer, timeout func(context.Context, time.Duration) (context.Context, context.CancelFunc), nak func(*envoybus.DurableMessage, time.Duration) error) {
	if timeout != nil {
		c.handlerTimeout = timeout
	}
	c.nakWithDelay = nak
}
