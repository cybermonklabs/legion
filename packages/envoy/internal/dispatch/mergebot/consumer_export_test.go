package mergebot

import (
	"context"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

var (
	PullBackoffForTest  = pullBackoff
	StoreFailureForTest = storeFailure
)

// SetRunnerConsumerWaitsForTest changes the consumer's waits before it is bound or run.
func SetRunnerConsumerWaitsForTest(c *RunnerConsumer, timeout func(context.Context, time.Duration) (context.Context, context.CancelFunc), nak func(*natsgo.Msg, time.Duration, ...natsgo.AckOpt) error) {
	if timeout != nil {
		c.handlerTimeout = timeout
	}
	c.nakWithDelay = nak
}

// SetRunnerConsumerReadWaitForTest changes how long ReadOne waits where its context has no deadline.
func SetRunnerConsumerReadWaitForTest(c *RunnerConsumer, wait time.Duration) { c.readWait = wait }
