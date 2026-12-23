package mergebot

import (
	"context"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

func SetRunnerConsumerWaitsForTest(c *RunnerConsumer, timeout func(context.Context, time.Duration) (context.Context, context.CancelFunc), nak func(*natsgo.Msg, time.Duration, ...natsgo.AckOpt) error) {
	if timeout != nil {
		c.handlerTimeout = timeout
	}
	c.nakWithDelay = nak
}
