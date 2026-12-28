package envoyload

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

const natsRequestLimit = 5 * time.Second

type runDeadlineKey struct{}

type workContext struct{ context.Context }

func (workContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c workContext) Value(key any) any {
	if _, asked := key.(runDeadlineKey); asked {
		if until, ok := c.Context.Deadline(); ok {
			return until
		}
	}
	return c.Context.Value(key)
}

type hookContext struct {
	context.Context
	until time.Time
}

func (c hookContext) Deadline() (time.Time, bool) { return c.until, true }

func withRunDeadline(ctx context.Context) context.Context {
	if _, own := ctx.Deadline(); own {
		return ctx
	}
	if until, ok := ctx.Value(runDeadlineKey{}).(time.Time); ok {
		return hookContext{ctx, until}
	}
	return ctx
}

func limitedRequest(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, own := ctx.Deadline(); own {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, natsRequestLimit)
}

func requestNATS(ctx context.Context, conn *nats.Conn, subject string, data []byte) (*nats.Msg, error) {
	ctx, cancel := limitedRequest(ctx)
	defer cancel()
	return conn.RequestWithContext(ctx, subject, data)
}

func flushNATS(ctx context.Context, conn *nats.Conn) error {
	ctx, cancel := limitedRequest(ctx)
	defer cancel()
	return conn.FlushWithContext(ctx)
}

func nextNATS(ctx context.Context, subscription *nats.Subscription) (*nats.Msg, error) {
	ctx, cancel := limitedRequest(ctx)
	defer cancel()
	return subscription.NextMsgWithContext(ctx)
}
