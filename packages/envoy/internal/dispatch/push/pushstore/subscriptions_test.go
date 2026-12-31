package pushstore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

// A statement that its own bound or another session's cancel ends as its request's client leaves
// comes back as Postgres's 57014, not context.Canceled. A subscription statement's error keeps only
// its code and its operation (subscriptionDBError), so that 57014 is answered as context.Canceled,
// the error that reads as the client's close; a 57014 on a live request is the statement's own
// bound and keeps its code.
func TestASubscriptionStatementTheClientClosedEndsWithContextCanceled(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	answered := fmt.Errorf("delete: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"})
	for _, row := range []struct {
		name     string
		ctx      context.Context
		canceled bool
	}{
		{"the cancel's answer once the request ended", ended, true},
		{"the same answer on a live request", live, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := subscriptionDBError(row.ctx, "remove push subscriptions", answered)
			if canceled := errors.Is(err, context.Canceled); canceled != row.canceled {
				t.Errorf("subscriptionDBError = %v, context.Canceled %t, want %t", err, canceled, row.canceled)
			}
			if pgErr, coded := errors.AsType[*pgconn.PgError](err); !row.canceled && (!coded || pgErr.Code != pgerrcode.QueryCanceled) {
				t.Errorf("subscriptionDBError = %v, want the statement's SQLSTATE %s", err, pgerrcode.QueryCanceled)
			}
		})
	}
}
