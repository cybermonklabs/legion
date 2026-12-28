package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestCoverageFailedTellsATimeoutFromACallerThatLeft(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	canceled := fmt.Errorf("statement failed: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled})
	for _, tt := range []struct {
		name    string
		ctx     context.Context
		err     error
		timeout bool
	}{
		{"statement timeout", live, canceled, true},
		{"query canceled after caller left", ended, canceled, false},
		{"context error", ended, context.Canceled, false},
		{"different code", live, &pgconn.PgError{Code: pgerrcode.UndefinedTable}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := coverageFailed(tt.ctx, tt.err)
			if !errors.Is(got, tt.err) || errors.Is(got, ErrCoverageTimedOut) != tt.timeout {
				t.Errorf("coverageFailed = %v, want original error wrapped, timeout = %v", got, tt.timeout)
			}
			if !tt.timeout && got.Error() != "search coverage: "+tt.err.Error() {
				t.Errorf("coverageFailed = %v, want a plain search coverage wrap", got)
			}
		})
	}
}
