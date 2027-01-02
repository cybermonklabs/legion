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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestAControllerClaimWatchThatEndsStartsAgainWhileItsTurnGoesOn(t *testing.T) {
	t.Parallel()
	noBucket := errors.New("open the role bucket: nats: bucket not found")
	for _, row := range []struct {
		name   string
		ends   []error
		waits  []time.Duration
		warned int
	}{
		{"its connection was closed under it", []error{nil}, []time.Duration{time.Second}, 1},
		{"its bucket does not exist, and a watch that ran ends once it does",
			[]error{noBucket, noBucket, noBucket, noBucket, noBucket, noBucket, noBucket, nil},
			[]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, time.Second}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			timers := clocktest.New(at)
			var logs lockedBuffer
			calls := make(chan int, len(row.ends)+2)
			watches := 0
			outbox := New(Deps{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
				WatchControllerClaims: func(ctx context.Context, wake func(project string)) error {
					watches++
					calls <- watches
					if watches <= len(row.ends) {
						return row.ends[watches-1]
					}
					wake("TT")
					<-ctx.Done()
					return ctx.Err()
				}})
			outbox.clock = timers
			wakes, stop := outbox.startControllerWakes(t.Context())
			for i, wait := range row.waits {
				if call := testwait.Receive(t, "the next watch", calls); call != i+1 {
					t.Fatalf("watch %d started, want %d", call, i+1)
				}
				at = at.Add(wait)
				timers.AwaitArmedAt(t, "the wait after a watch that ended", at)
				timers.Set(at.Add(-time.Nanosecond))
				if len(calls) != 0 {
					t.Fatalf("the watch started again before its wait of %s ended", wait)
				}
				timers.Set(at)
			}
			testwait.Receive(t, "the wake of the claim the last watch found", wakes.ready)
			if projects := wakes.take(); !slices.Equal(projects, []string{"TT"}) {
				t.Fatalf("the last watch woke %q, want TT", projects)
			}
			stop()
			if armed := timers.Armed(); len(armed) != 0 || len(calls) != 1 {
				t.Fatalf("once the turn ended a wait is due at %v and %d watches had started since the last wait, want none and one", armed, len(calls))
			}
			lines, warned := strings.Count(logs.String(), "the controller claim watch ended"), strings.Count(logs.String(), "level=WARN")
			if lines != len(row.ends) || warned != row.warned {
				t.Fatalf("logged %d ends, %d of them as warnings, want %d and %d: %s", lines, warned, len(row.ends), row.warned, logs.String())
			}
		})
	}
}

func TestATurnWarnsWhenItReadsRoleClaimsAndNoClaimWatchIsWired(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		deps  Deps
		warns bool
	}{
		{"role claims are read", Deps{RoleClaims: &roleresolution.Buckets{}}, true},
		{"no role claims are read", Deps{}, false},
		{"role claims are read at the role service", Deps{RoleClaims: &roleresolution.Buckets{}, RoleSender: sendsRoles(nil)}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs lockedBuffer
			row.deps.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			outbox := New(row.deps)
			_, stop := outbox.startControllerWakes(t.Context())
			stop()
			if warned := strings.Contains(logs.String(), "level=WARN") && strings.Contains(logs.String(), "no controller claim watch is wired"); warned != row.warns {
				t.Fatalf("logged %q, want the missing watch warned of: %t", logs.String(), row.warns)
			}
		})
	}
}
