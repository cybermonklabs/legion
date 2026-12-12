package store_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestADeadlockRetryLogsEachAttempt(t *testing.T) {
	// Setup can log; capture only the retries under test.
	database := store.OpenMigratedForTest(t)
	storetest.CopiesActing(t, database)
	// Not parallel: the test captures the process's default logger.
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create sequence deadlock_attempts`); err != nil {
		t.Fatal(err)
	}
	tries := 0
	err := store.RetryDeadlock(ctx, database.Pool, "four failed attempts", func(tx pgx.Tx) error {
		tries++
		if _, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id)
			values ('artifact', '00000000-0000-4000-8000-000000000003', 'issue', 'ACME-404')`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `do $$ begin if nextval('deadlock_attempts') <= 4 then
			raise exception 'retry the whole transaction' using errcode = '40P01'; end if; end $$`)
		return err
	})
	if err != nil || tries != 5 {
		t.Fatalf("tries=%d error=%v, want the fifth attempt committed", tries, err)
	}
	matched := strings.TrimSpace(logs.Lines("dispatch: a deadlock was retried"))
	var lines []string
	if matched != "" {
		lines = strings.Split(matched, "\n")
	}
	if len(lines) != 4 {
		t.Fatalf("retry lines = %v, want four", lines)
	}
	for index, line := range lines {
		if !strings.Contains(line, `writer="four failed attempts"`) || !strings.Contains(line, fmt.Sprintf("try=%d", index+1)) || !strings.Contains(line, "elapsed=") {
			t.Errorf("missing retry fields: %s", line)
		}
	}
	for _, code := range []string{"40001", "23505"} {
		t.Run(code, func(t *testing.T) {
			called := 0
			err := store.RetryDeadlock(ctx, database.Pool, "not a deadlock", func(tx pgx.Tx) error {
				called++
				if _, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id)
					values ('artifact', '00000000-0000-4000-8000-000000000004', 'issue', 'ACME-404')`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `do $$ begin raise exception 'not retryable' using errcode = '`+code+`'; end $$`)
				return err
			})
			var refused *pgconn.PgError
			if called != 1 || !errors.As(err, &refused) || refused.Code != code {
				t.Fatalf("calls=%d error=%v, want one %s", called, err, code)
			}
		})
	}
	t.Run("context cancellation ends the jitter wait", func(t *testing.T) {
		canceled, cancel := context.WithCancel(ctx)
		called := 0
		err := store.RetryDeadlock(canceled, database.Pool, "canceled", func(tx pgx.Tx) error {
			called++
			if _, err := tx.Exec(canceled, `insert into refs (from_kind, from_id, to_kind, to_id)
				values ('artifact', '00000000-0000-4000-8000-000000000005', 'issue', 'ACME-404')`); err != nil {
				return err
			}
			_, err := tx.Exec(canceled, `do $$ begin raise exception 'the caller stops' using errcode = '40P01'; end $$`)
			cancel()
			return err
		})
		cancel()
		if called != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("calls=%d error=%v, want cancellation after one attempt", called, err)
		}
	})
}
