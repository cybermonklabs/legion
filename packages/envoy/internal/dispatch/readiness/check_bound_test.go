package readiness_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The readiness check ends at its own bound: while another transaction holds schema_migrations
// ACCESS EXCLUSIVE, the check's read of it waits for the table and PostgreSQL ends it at its
// statement_timeout with SQLSTATE 57014, well inside the 6 s its caller gives it and the 5 s rule.
// Mutant: the check's plain BEGIN (the read waits until the caller's context ends; fails).
func TestTheReadinessCheckEndsAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table schema_migrations in access exclusive mode`); err != nil {
		t.Fatalf("hold schema_migrations: %v", err)
	}
	caller, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	started := time.Now()
	_, err = readiness.Check(caller, database.Pool, readiness.Build{})
	elapsed := time.Since(started)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" || elapsed >= 5*time.Second {
		t.Fatalf("the check beside the held table answered after %s with %v; want PostgreSQL to end it at its bound with 57014 within 5 s", elapsed, err)
	}
	t.Logf("the check ended after %s with %v", elapsed, err)
}
