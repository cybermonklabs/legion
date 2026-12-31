package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEndedByClientReadsOnlyTheEndOfTheRequest(t *testing.T) {
	t.Parallel()
	pastDeadline, end := context.WithCancelCause(t.Context())
	end(accesslog.ErrReadDeadline)
	if err := fmt.Errorf("read: %w", context.Cause(pastDeadline)); !EndedByClient(pastDeadline, err) {
		t.Errorf("EndedByClient(a request that the read deadline ended, %v) = false, want true", err)
	}
	canceled := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}
	for _, row := range []struct {
		name  string
		err   error
		ended bool
	}{
		{"the statement's context canceled", fmt.Errorf("read: %w", context.Canceled), true},
		{"the statement canceled in Postgres", fmt.Errorf("read: %w", canceled), true},
		{"the connection that the abort closed", fmt.Errorf("read: %w", pgconn.ErrConnClosed), true},
		{"a fault that lands as the request ends", fmt.Errorf("write: %w", &pgconn.PgError{Code: pgerrcode.UniqueViolation}), false},
		{"no error", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var ofRequest, ofItsServer bool
			live := make(chan struct{})
			request := aborttest.Serve(t, func(ctx context.Context) error {
				stopped, stop := context.WithCancel(ctx)
				stop()
				ofItsServer = EndedByClient(stopped, row.err)
				close(live)
				<-ctx.Done()
				ofRequest = EndedByClient(ctx, row.err)
				return nil
			})
			testwait.Receive(t, "the live request to ask about a context that the server canceled", live)
			request.End()
			if err := request.Answer(t, "the request whose client left"); err != nil {
				t.Fatal(err)
			}
			if ofRequest != row.ended {
				t.Errorf("EndedByClient(a request whose client left, %v) = %t, want %t", row.err, ofRequest, row.ended)
			}
			if got := EndedByClient(pastDeadline, row.err); got != row.ended {
				t.Errorf("EndedByClient(a request that the read deadline ended, %v) = %t, want %t", row.err, got, row.ended)
			}
			if ofItsServer {
				t.Errorf("EndedByClient(a context that the server canceled in a live request, %v) = true, want false", row.err)
			}
		})
	}
}
