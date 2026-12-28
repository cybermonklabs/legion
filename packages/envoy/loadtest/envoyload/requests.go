package envoyload

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	natsRequestLimit     = 5 * time.Second
	postgresRequestLimit = 10 * time.Second
)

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

func limitedRequest(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if _, own := ctx.Deadline(); own {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, limit)
}

func namedRequest(name string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", name, err)
}

func (w *loadWorkload) openJetStream() (err error) {
	if w.js, err = jetstream.New(w.conn, jetstream.WithDefaultTimeout(natsRequestLimit)); err != nil {
		return err
	}
	w.legacy, err = w.conn.JetStream(nats.MaxWait(natsRequestLimit))
	return err
}

func requestNATS(ctx context.Context, conn *nats.Conn, subject string, data []byte) (*nats.Msg, error) {
	ctx, cancel := limitedRequest(ctx, natsRequestLimit)
	defer cancel()
	reply, err := conn.RequestWithContext(ctx, subject, data)
	return reply, namedRequest("request "+subject, err)
}

func flushNATS(ctx context.Context, conn *nats.Conn) error {
	ctx, cancel := limitedRequest(ctx, natsRequestLimit)
	defer cancel()
	return namedRequest("flush", conn.FlushWithContext(ctx))
}

func nextNATS(ctx context.Context, subscription *nats.Subscription) (*nats.Msg, error) {
	ctx, cancel := limitedRequest(ctx, natsRequestLimit)
	defer cancel()
	message, err := subscription.NextMsgWithContext(ctx)
	return message, namedRequest("next message on "+subscription.Subject, err)
}

func connectPostgres(ctx context.Context, dsn string) (*pgx.Conn, error) {
	ctx, cancel := limitedRequest(ctx, postgresRequestLimit)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	return conn, namedRequest("connect to PostgreSQL", err)
}

func execPostgres(ctx context.Context, conn *pgx.Conn, name, statement string, arguments ...any) error {
	ctx, cancel := limitedRequest(ctx, postgresRequestLimit)
	defer cancel()
	_, err := conn.Exec(ctx, statement, arguments...)
	return namedRequest(name, err)
}

func readPostgres(ctx context.Context, conn *pgx.Conn, name, query string, arguments []any, into ...any) error {
	ctx, cancel := limitedRequest(ctx, postgresRequestLimit)
	defer cancel()
	return namedRequest(name, conn.QueryRow(ctx, query, arguments...).Scan(into...))
}
