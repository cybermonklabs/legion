package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type optionalReadAdmissionKey struct{}

// OptionalReadAcquireError identifies admission failures before BEGIN has run.
// A caller can give up optional parallelism without hiding a required statement's error.
type OptionalReadAcquireError struct {
	Err error
}

func (e *OptionalReadAcquireError) Error() string {
	return "optional read acquisition: " + e.Err.Error()
}

func (e *OptionalReadAcquireError) Unwrap() error { return e.Err }

// ConfigureOptionalReadAdmission must run after the caller's final configuration,
// before opening a pool for NewPoolWithConfiguredOptionalReads. Copies retain the
// policy; repeated installation preserves ordinary hook calls and their order.
func ConfigureOptionalReadAdmission(config *pgxpool.Config) {
	ping, connect := config.ShouldPing, config.BeforeConnect
	config.ShouldPing = func(ctx context.Context, params pgxpool.ShouldPingParams) bool {
		if optionalReadAdmission(ctx) {
			return false
		}
		if ping != nil {
			return ping(ctx, params)
		}
		return params.IdleDuration > time.Second
	}
	config.BeforeConnect = func(ctx context.Context, conn *pgx.ConnConfig) error {
		if optionalReadAdmission(ctx) {
			return errors.New("optional read requires an existing connection")
		}
		if connect != nil {
			return connect(ctx, conn)
		}
		return nil
	}
}

// NewPoolWithConfiguredOptionalReads requires pool to have been opened from a
// configuration finalized by ConfigureOptionalReadAdmission. NewPool refuses
// optional reads because it cannot establish that precondition on an open pool.
func NewPoolWithConfiguredOptionalReads(pool *pgxpool.Pool, decorators ...Decorator) *Pool {
	wrapped := NewPool(pool, decorators...)
	wrapped.optionalReads = true
	return wrapped
}

func optionalReadAdmission(ctx context.Context) bool {
	marked, _ := ctx.Value(optionalReadAdmissionKey{}).(bool)
	return marked
}

// BeginOptionalReadTx admits an existing connection with acquireCtx, then begins
// a repeatable-read, read-only transaction with ctx. The short admission context
// runs no ping, custom preparation hook or connection establishment. BEGIN and
// later statements use the parent's deadline and retain their required failures.
func (p *Pool) BeginOptionalReadTx(ctx, acquireCtx context.Context) (pgx.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if !p.optionalReads {
		return nil, &OptionalReadAcquireError{Err: errors.New("pool is not configured for optional reads")}
	}
	acquireCtx = context.WithValue(acquireCtx, optionalReadAdmissionKey{}, true)
	return p.conn.BeginTx(context.WithValue(ctx, acquireBoundKey{}, acquireCtx), pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	})
}
