package duty_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// PostgreSQL can end a take's idle transaction after the process pauses. That expected abort is a
// retryable warning: the error still names PostgreSQL's answer, a later try may take the hold, and
// the aborted insert left no live row. The wrapper holds the client until the server ends the
// transaction. It targets the idle bound, so it sets a short one of its own (takeIdleShort) rather
// than production's, and runs alone (duty/BUILD.bazel ALONE) because it drives a server timer.
func TestATakeWhoseIdleTransactionWasEndedCanBeTriedAgain(t *testing.T) {
	// Not parallel: it sets a short idle bound (takeIdleShort) and waits out PostgreSQL's
	// idle-transaction timer on the take's own backend, which another test's load beside it could
	// delay.
	database := storetest.Open(t)
	pool := &dutytest.PausedTakes{Takes: database.Pool}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, TakeIdle: takeIdleShort})
	var pgErr *pgconn.PgError
	if hold != nil || !errors.Is(err, duty.ErrTakeIdleTimeout) || !errors.As(err, &pgErr) || pgErr.Code != "25P03" || duty.TakeErrorLevel(err) != slog.LevelWarn {
		t.Fatalf("take after its idle transaction ended = %v, %v; want SQLSTATE 25P03 and a retryable warning", hold, err)
	}
	left, _, err := duty.Expiry(context.Background(), database.Pool, holdName)
	if err != nil || left > 0 {
		t.Fatalf("the aborted take left %s on its hold: %v", left, err)
	}
	retried, err := duty.TryHold(context.Background(), database.Pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	if err != nil || retried == nil {
		t.Fatalf("the next take = %v, %v; want the free hold", retried, err)
	}
	t.Cleanup(func() { _ = retried.Release(context.Background()) })
}

// An unrelated PostgreSQL failure stays an error, not a warning. The wrapper makes a statement in
// the take fail with division-by-zero. It does not target the idle bound, so it turns it off.
func TestATakeStillReportsAnUnrelatedPostgresError(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &dutytest.PausedTakes{Takes: database.Pool, FailOther: true}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, TakeIdle: takeIdleTestOff})
	var pgErr *pgconn.PgError
	if hold != nil || !errors.As(err, &pgErr) || pgErr.Code != "22012" || duty.TakeErrorLevel(err) != slog.LevelError {
		t.Fatalf("take with a division-by-zero error = %v, %v; want an error with SQLSTATE 22012", hold, err)
	}
}
