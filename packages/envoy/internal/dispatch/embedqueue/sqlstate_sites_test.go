package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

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

func TestFillFailedTellsATimeoutFromAStoppedLoop(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	spent, stop := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer stop()
	canceled := fmt.Errorf("statement failed: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled})
	other := errors.New("the recount failed")
	const bound = 3 * time.Second
	for _, tt := range []struct {
		name         string
		ctx, fillCtx context.Context
		err          error
		timeout      bool
	}{
		{"statement timeout", live, live, canceled, true},
		{"query canceled after counts loop stopped", ended, ended, canceled, false},
		{"context error after counts loop stopped", ended, ended, context.Canceled, false},
		{"fill deadline expired while counts loop is live", live, spent, other, true},
		{"other error before fill deadline", live, live, other, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := fillFailed(tt.ctx, tt.fillCtx, bound, tt.err)
			if tt.timeout {
				wantText := fmt.Sprintf("%s (%s): %s", errFillTimedOut, bound, tt.err)
				if !errors.Is(got, errFillTimedOut) || !errors.Is(got, tt.err) || got.Error() != wantText {
					t.Errorf("fillFailed = %v, want %q wrapping the original and the timeout", got, wantText)
				}
			} else if got != tt.err {
				t.Errorf("fillFailed = %v, want the original error %v", got, tt.err)
			}
		})
	}
}
