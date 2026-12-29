package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The reply's id is lower than its comment's, so an order by id alone takes the reply first.

type graphCrossingWriter struct {
	name  string
	write func(context.Context, pgx.Tx) error
}

type graphCrossingStarted struct {
	graphCrossingWriter
	tx       pgx.Tx
	pid      uint32
	answered <-chan error
}

func (s graphCrossingStarted) finish(t *testing.T, ctx context.Context) error {
	t.Helper()
	if err := testwait.Receive(t, s.name+" to answer once nothing else holds its rows", s.answered); err != nil {
		_ = s.tx.Rollback(ctx)
		return fmt.Errorf("%s: %w", s.name, err)
	}
	if err := s.tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s: %w", s.name, err)
	}
	return nil
}
