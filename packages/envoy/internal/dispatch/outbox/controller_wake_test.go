package outbox

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAControllerClaimWatchThatEndsStartsAgainWhileItsTurnGoesOn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended error
	}{
		{"its connection was closed under it", nil},
		{"it could not open the bucket", errors.New("open the role bucket: no servers")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			timers := clocktest.New(start)
			var logs lockedBuffer
			calls := make(chan int, 4)
			watches := 0
			outbox := New(Deps{Logger: slog.New(slog.NewTextHandler(&logs, nil)),
				WatchControllerClaims: func(ctx context.Context, wake func(project string)) error {
					watches++
					calls <- watches
					if watches == 1 {
						return row.ended
					}
					wake("TT")
					<-ctx.Done()
					return ctx.Err()
				}})
			outbox.clock = timers
			wakes, stop := outbox.startControllerWakes(t.Context())
			testwait.Receive(t, "the turn's watch", calls)
			due := start.Add(controllerWatchRetry)
			timers.AwaitArmedAt(t, "the wait before the watch starts again", due)
			timers.Set(due.Add(-time.Nanosecond))
			select {
			case <-calls:
				t.Fatal("the watch started again before its wait ended")
			default:
			}
			timers.Set(due)
			if call := testwait.Receive(t, "the watch started again", calls); call != 2 {
				t.Fatalf("watch %d started, want the second", call)
			}
			testwait.Receive(t, "the wake of the claim the second watch found", wakes.ready)
			if projects := wakes.take(); !slices.Equal(projects, []string{"TT"}) {
				t.Fatalf("the second watch woke %q, want TT", projects)
			}
			stop()
			if armed := timers.Armed(); len(armed) != 0 || len(calls) != 0 {
				t.Fatalf("after the turn ended a wait is due at %v and %d more watches started, want none", armed, len(calls))
			}
			if warned := strings.Count(logs.String(), "level=WARN"); warned != 1 || !strings.Contains(logs.String(), "the controller claim watch ended") {
				t.Fatalf("logged %q, want one warning, of the watch that ended while its turn went on", logs.String())
			}
		})
	}
}

func TestATurnWarnsWhenItReadsRoleClaimsAndNoClaimWatchIsWired(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		claims roles.ClaimStore
		warns  bool
	}{
		{"role claims are read", &roles.Buckets{}, true},
		{"no role claims are read", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs lockedBuffer
			outbox := New(Deps{Logger: slog.New(slog.NewTextHandler(&logs, nil)), RoleClaims: row.claims})
			_, stop := outbox.startControllerWakes(t.Context())
			stop()
			if warned := strings.Contains(logs.String(), "level=WARN") && strings.Contains(logs.String(), "no controller claim watch is wired"); warned != row.warns {
				t.Fatalf("logged %q, want the missing watch warned of: %t", logs.String(), row.warns)
			}
		})
	}
}
