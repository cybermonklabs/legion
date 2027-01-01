package store

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEditsLineShowsTheWaitOfATryInLineThatGetsNoTransaction(t *testing.T) {
	t.Parallel()
	const stood, worked = 3 * time.Second, 50 * time.Millisecond
	for _, test := range []struct {
		name        string
		limit       time.Duration
		opening     func(owners ...Owner) func(context.Context, pgx.Tx) error
		furtherBusy bool
		want        map[string]string
	}{
		{
			name: "its limit ends its wait for two locks of one call", limit: time.Hour,
			opening: func(owners ...Owner) func(context.Context, pgx.Tx) error {
				return func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, owners...) }
			},
			want: map[string]string{"edit_queue_wait_ms": "0", "edit_lock_wait_ms": "3000"},
		},
		{
			name: "it gets the lock it stood for and finds a further one busy", opening: lockEach, furtherBusy: true,
			want: map[string]string{"edit_queue_wait_ms": "0", "edit_lock_wait_ms": "3000", "edit_lock_held_ms": "50"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			process := newTurnProcess(t, database, "turn-line", TurnLimits{Wait: test.limit, Places: defaultTurnLimits.Places})
			release := holdOutside(t, database, issues[0])
			requests := clocktest.New(time.Time{})
			var logged bytes.Buffer
			edit := accesslog.HandlerOn("/edit", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				accesslog.StartEdit(r.Context())
				tx, err := process.pool.BeginInTurn(r.Context(), test.opening(issues...))
				if err != nil {
					return
				}
				requests.Advance(worked)
				_ = tx.Commit(r.Context())
			}), requests, slog.New(slog.NewTextHandler(&logged, nil)), nil)
			request := httptest.NewRequest(http.MethodPost, "/edit", nil).WithContext(turnRequestContext(t))
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				edit.ServeHTTP(httptest.NewRecorder(), request)
			}()
			awaitBackendsAtAnAdvisoryLock(t, database, process.name, 1)
			requests.Advance(stood)
			if test.limit > 0 {
				turnRequestOf(request.Context()).noteWait(test.limit)
				if _, cancelled := process.cancelWait(database, time.Time{}); !cancelled {
					t.Fatal("the edit no longer stood in line when its limit was used up")
				}
			}
			if test.furtherBusy {
				holder := process.begin(turnRequestContext(t), "the holder of the second issue", issues[1])
				release()
				process.awaitCounts("the edit in memory for the second issue", turnCounts{inMemory: 1, working: 1})
				requireTurnCommit(t, holder)
			}
			testwait.Receive(t, "the edit to be answered", answered)
			lines := accesslogtest.Lines(logged.String())
			if len(lines) != 1 || !maps.Equal(accesslogtest.EditFields(lines[0]), test.want) {
				t.Errorf("the edit wrote the request lines %q, want one with the edit fields %v", lines, test.want)
			}
			process.requireNobodyLeft()
		})
	}
}
