package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) inBackgroundTx(ctx context.Context, what string, run func(context.Context, pgx.Tx) error) error {
	return runBackgroundTx(ctx, what, s.store.Pool.Begin, run)
}

func runBackgroundTx(ctx context.Context, what string, begin func(context.Context) (pgx.Tx, error), run func(context.Context, pgx.Tx) error) (err error) {
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	defer func() {
		if expired := ctx.Err(); err != nil && expired != nil && !errors.Is(err, expired) {
			err = errors.Join(err, expired)
		}
	}()
	tx, err := begin(ctx)
	if err != nil {
		return fmt.Errorf("begin %s: %w", what, err)
	}
	defer tx.Rollback(ctx)
	if err := store.LimitTransactionToDeadline(ctx, tx); err != nil {
		return fmt.Errorf("set the transaction limit for %s: %w", what, err)
	}
	if err := run(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s: %w", what, err)
	}
	return nil
}
