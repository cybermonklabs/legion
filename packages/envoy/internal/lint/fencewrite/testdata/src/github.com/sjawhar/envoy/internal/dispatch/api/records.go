package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// postRecord records two writes, each retried in the background with its write held in a
// variable.
func (s *server) postRecord(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.recordRelated(ctx)
	s.recordNearCopy(ctx)
}

func (s *server) recordRelated(ctx context.Context) {
	write := func(ctx context.Context) error { return s.insertRelated(ctx) }
	s.retryRecord(ctx, write)
}

// retryRecord runs write on the server's lifetime, which holds no request's fence step.
func (s *server) retryRecord(request context.Context, write func(context.Context) error) {
	s.detached.Go(func() {
		_ = write(s.lifetime)
	})
}

func (s *server) insertRelated(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	_ = tx.Exec(ctx, "insert into related_checks (id) values ($1)")
	return tx.Commit(ctx)
}

func (s *server) recordNearCopy(ctx context.Context) {
	write := func(ctx context.Context) error { return s.insertNearCopy(ctx) }
	s.retryRecordFenced(ctx, write)
}

// retryRecordFenced runs write on the server's lifetime with the request's fence step put on it.
func (s *server) retryRecordFenced(request context.Context, write func(context.Context) error) {
	s.detached.Go(func() {
		ctx := legion.WithTransactionStep(s.lifetime, legion.TransactionStepOf(request))
		_ = write(ctx)
	})
}

func (s *server) insertNearCopy(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	_ = tx.Exec(ctx, "insert into near_copy_checks (id) values ($1)")
	return tx.Commit(ctx)
}
