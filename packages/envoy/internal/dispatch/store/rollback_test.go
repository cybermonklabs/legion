package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type rollbackProbe struct {
	pgx.Tx
	run func(context.Context) error
}

func (p rollbackProbe) Rollback(ctx context.Context) error {
	return p.run(ctx)
}

func TestRollbackOnItsOwnContextSurvivesCancellationAndIsBounded(t *testing.T) {
	t.Parallel()

	type contextKey struct{}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "trace"))
	cancel()
	called := false
	RollbackOnItsOwnContext(parent, rollbackProbe{run: func(ctx context.Context) error {
		called = true
		if err := ctx.Err(); err != nil {
			t.Errorf("rollback context already ended: %v", err)
		}
		if got := ctx.Value(contextKey{}); got != "trace" {
			t.Errorf("rollback context value = %v, want trace", got)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Second {
			t.Errorf("rollback deadline = %v, present = %t; want a deadline within two seconds", deadline, ok)
		}
		select {
		case <-ctx.Done():
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Errorf("rollback ended with %v, want deadline exceeded", ctx.Err())
			}
		case <-time.After(4 * time.Second):
			t.Error("rollback context did not end within four seconds")
		}
		return nil
	}})
	if !called {
		t.Error("rollback was not called")
	}
}
