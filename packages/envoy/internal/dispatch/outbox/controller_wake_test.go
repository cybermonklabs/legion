package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/testnatsstream"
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

const turnLabel = "controller wakes of"

func startLabelledControllerWakes(t *testing.T, outbox *Outbox) (wakes *controllerWakes, stop func()) {
	t.Helper()
	pprof.Do(t.Context(), pprof.Labels(turnLabel, t.Name()), func(ctx context.Context) {
		wakes, stop = outbox.startControllerWakes(ctx)
	})
	return wakes, stop
}

func turnGoroutines(t *testing.T) (all, wakes int, stacks string) {
	t.Helper()
	var profile strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
		t.Fatalf("read the goroutine profile: %v", err)
	}
	_, records, _ := strings.Cut(profile.String(), "\n")
	label := fmt.Sprintf("%q:%q", turnLabel, t.Name())
	var kept []string
	for _, record := range strings.Split(records, "\n\n") {
		head, rest, _ := strings.Cut(record, "\n")
		labels, _, _ := strings.Cut(rest, "\n")
		if !strings.HasPrefix(labels, "# labels: ") || !strings.Contains(labels, label) {
			continue
		}
		count, _, _ := strings.Cut(head, " ")
		n, err := strconv.Atoi(count)
		if err != nil {
			t.Fatalf("read the goroutine count of %q: %v", head, err)
		}
		all += n
		if strings.Contains(record, "outbox.(*Outbox).startControllerWakes") {
			wakes += n
		}
		kept = append(kept, record)
	}
	return all, wakes, strings.Join(kept, "\n\n")
}

func TestATurnEndsWhileItsClaimWatchIsStillStopping(t *testing.T) {
	t.Parallel()
	var logs lockedBuffer
	started, stopping, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	outbox := New(Deps{Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		WatchControllerClaims: func(ctx context.Context, wake func(project string)) error {
			close(started)
			<-ctx.Done()
			close(stopping)
			<-released
			return ctx.Err()
		}})
	_, stop := startLabelledControllerWakes(t, outbox)
	testwait.Receive(t, "the claim watch to start", started)
	ended := make(chan struct{})
	go func() {
		stop()
		close(ended)
	}()
	testwait.Receive(t, "the claim watch to start stopping", stopping)
	testwait.Receive(t, "the turn to end while its claim watch has not stopped", ended)
	testwait.Until(t, "the turn's one goroutine left to be the claim watch that is still stopping", func() (string, bool) {
		all, wakes, stacks := turnGoroutines(t)
		return stacks, all == 1 && wakes == 1
	})
	release()
	testwait.Until(t, "every goroutine of the turn to end once its claim watch stopped", func() (string, bool) {
		all, _, stacks := turnGoroutines(t)
		return stacks, all == 0
	})
}

func TestAClaimWatchOnASilentConnectionLeavesNoGoroutineOnceThatConnectionCloses(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	registry := roleresolutiontest.OpenRoleRegistry(t, envoybustest.Fixture(testnats.Connect(t, url)))
	if _, _, err := registry.SetRole("ses_tt_controller", "test-machine", contracts.ControllerRoleToken("tt"), false); err != nil {
		t.Fatalf("claim TT's controller role: %v", err)
	}
	proxy := testnats.StartProxy(t, url)
	client, err := bus.Connect([]string{proxy.URL()}, bustest.Answered(t, bus.WithSilentCutDetection(),
		bus.WithJetStreamDefaultTimeout(bustest.AnsweredWait(t)))...)
	if err != nil {
		t.Fatalf("connect the outbox's shared client: %v", err)
	}
	closeClient := sync.OnceFunc(func() { bustest.Close(t, client) })
	t.Cleanup(closeClient)
	var logs lockedBuffer
	returns := make(chan error, 4)
	outbox := New(Deps{Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		WatchControllerClaims: func(ctx context.Context, wake func(project string)) error {
			err := roles.WatchControllerClaims(ctx, client, wake)
			returns <- err
			return err
		}})
	wakes, stop := startLabelledControllerWakes(t, outbox)
	testwait.Receive(t, "the wake of TT's controller claim", wakes.ready)
	if projects := wakes.take(); !slices.Equal(projects, []string{"TT"}) {
		t.Fatalf("the claim watch woke %q, want TT", projects)
	}
	if _, inWakes, stacks := turnGoroutines(t); inWakes != 2 {
		t.Fatalf("control: %d goroutines of the turn run its watch loop and its watch, want 2: %s", inWakes, stacks)
	}
	proxy.Freeze()
	testwait.Until(t, "the client to find its connection silent", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	stop()
	closeClient()
	testwait.Receive(t, "the claim watch to return once its connection closed", returns)
	testwait.Until(t, "every goroutine of the turn to end once its connection closed", func() (string, bool) {
		all, _, stacks := turnGoroutines(t)
		return stacks, all == 0
	})
}

func TestAWakeFromAClaimWatchStillStoppingReachesNoLaterTurn(t *testing.T) {
	t.Parallel()
	var logs lockedBuffer
	var watches atomic.Int32
	calls, released, lateWake := make(chan int32, 2), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	outbox := New(Deps{Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		WatchControllerClaims: func(ctx context.Context, wake func(project string)) error {
			watch := watches.Add(1)
			calls <- watch
			wake("TT")
			<-ctx.Done()
			if watch == 1 {
				<-released
				wake("TT")
				close(lateWake)
			}
			return ctx.Err()
		}})
	first, stopFirst := outbox.startControllerWakes(t.Context())
	if call := testwait.Receive(t, "the first turn's claim watch", calls); call != 1 {
		t.Fatalf("watch %d started, want 1", call)
	}
	testwait.Receive(t, "the first turn's wake", first.ready)
	if projects := first.take(); !slices.Equal(projects, []string{"TT"}) {
		t.Fatalf("the first turn's watch woke %q, want TT", projects)
	}
	stopFirst()
	second, stopSecond := outbox.startControllerWakes(t.Context())
	t.Cleanup(stopSecond)
	if call := testwait.Receive(t, "the second turn's claim watch", calls); call != 2 {
		t.Fatalf("watch %d started, want 2", call)
	}
	testwait.Receive(t, "the second turn's wake", second.ready)
	if projects := second.take(); !slices.Equal(projects, []string{"TT"}) {
		t.Fatalf("the second turn's watch woke %q, want TT", projects)
	}
	release()
	testwait.Receive(t, "the first turn's watch to wake as it stops", lateWake)
	if len(first.ready) != 1 {
		t.Fatalf("control: the first turn's watch woke as it stopped, and its turn holds %d wakes, want 1", len(first.ready))
	}
	if projects := second.take(); len(second.ready) != 0 || len(projects) != 0 {
		t.Fatalf("the second turn holds %d wakes for %q after the first turn's watch woke as it stopped, want none", len(second.ready), projects)
	}
}

func TestATurnWarnsWhenItReadsRoleClaimsAndNoClaimWatchIsWired(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		claims roleresolution.ClaimStore
		warns  bool
	}{
		{"role claims are read", &roleresolution.Buckets{}, true},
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
