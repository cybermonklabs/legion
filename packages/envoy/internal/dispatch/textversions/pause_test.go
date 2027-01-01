package textversions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestThePauseFollowsItsSignal(t *testing.T) {
	t.Parallel()
	const bound = 3
	const second = time.Second
	says := PauseLines{Paused: "paused", Continues: "continues", ReadError: "read failed"}
	unavailable := errors.New("signal unavailable")
	type reading struct {
		at       time.Duration
		backends int
		err      error
	}
	type logLine struct {
		message  string
		backends int
	}
	for _, row := range []struct {
		name       string
		readings   []reading
		batches    []time.Duration
		starts     []time.Duration
		cancelWait bool
		logs       []logLine
	}{
		{
			name:     "running below the bound takes the batch",
			readings: []reading{{at: 0, backends: 2}},
			batches:  []time.Duration{0},
		},
		{
			name:     "running at the bound pauses",
			readings: []reading{{at: 0, backends: 3}, {at: second, backends: 0}},
			batches:  []time.Duration{second},
			logs:     []logLine{{says.Paused, 3}, {says.Continues, 0}},
		},
		{
			name:     "paused at or above the bound at the next second stays paused",
			readings: []reading{{at: 0, backends: 4}, {at: second, backends: 3}, {at: 2 * second, backends: 4}, {at: 3 * second, backends: 0}},
			batches:  []time.Duration{3 * second},
			logs:     []logLine{{says.Paused, 4}, {says.Continues, 0}},
		},
		{
			name:     "paused below the bound takes the next batch",
			readings: []reading{{at: 0, backends: 0}, {at: second, backends: 4}, {at: 2 * second, backends: 2}},
			starts:   []time.Duration{0, second},
			batches:  []time.Duration{0, 2 * second},
			logs:     []logLine{{says.Paused, 4}, {says.Continues, 2}},
		},
		{
			name:     "failed read pauses logs the error and reads again a second later",
			readings: []reading{{at: 0, err: unavailable}, {at: second, backends: 1}},
			batches:  []time.Duration{second},
			logs:     []logLine{{message: says.ReadError}, {says.Paused, bound}, {says.Continues, 1}},
		},
		{
			name:     "fast batches reuse the reading from the last second",
			readings: []reading{{at: 0, backends: 0}, {at: second, backends: 3}, {at: 2 * second, backends: 2}},
			starts:   []time.Duration{0, time.Millisecond, second - time.Millisecond, second, 2*second + time.Millisecond},
			batches:  []time.Duration{0, time.Millisecond, second - time.Millisecond, 2 * second, 2*second + time.Millisecond},
			logs:     []logLine{{says.Paused, 3}, {says.Continues, 2}},
		},
		{
			name:       "context ending while paused returns without taking a batch",
			readings:   []reading{{at: 0, backends: 3}},
			cancelWait: true,
			logs:       []logLine{{says.Paused, 3}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fake := clocktest.New(fakeStart)
			clock := pauseTestClock{Fake: fake, sleep: func(ctx context.Context, d time.Duration) error {
				if d != second {
					t.Fatalf("paused sleep = %s, want 1s", d)
				}
				if row.cancelWait {
					cancel()
				}
				fake.Set(fake.Now().Add(d))
				return nil
			}}
			var logs logtest.Buffer
			reads := 0
			signal := loadSignalFunc(func(context.Context) (int, error) {
				at := fake.Now().Sub(fakeStart)
				if reads >= len(row.readings) || at != row.readings[reads].at {
					t.Fatalf("unexpected read %d at %s; want readings %+v", reads+1, at, row.readings)
				}
				read := row.readings[reads]
				reads++
				return read.backends, read.err
			})
			pause := NewPause(signal, bound, &clock, slog.New(slog.NewJSONHandler(&logs, nil)), says)
			if row.cancelWait {
				if err := pause(ctx); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled pause returned %v, want context.Canceled", err)
				}
			} else {
				for i, want := range row.batches {
					if row.starts != nil {
						fake.Set(fakeStart.Add(row.starts[i]))
					}
					if err := pause(ctx); err != nil {
						t.Fatalf("batch %d: %v", i+1, err)
					}
					if got := fake.Now().Sub(fakeStart); got != want {
						t.Fatalf("batch %d allowed at %s, want %s", i+1, got, want)
					}
				}
			}
			if reads != len(row.readings) {
				t.Errorf("%d reads, want %d", reads, len(row.readings))
			}
			lines := logtest.JSONLines(t, logs.String())
			if len(lines) != len(row.logs) {
				t.Fatalf("got logs %v, want %v", lines, row.logs)
			}
			for i, want := range row.logs {
				line := lines[i]
				if line["msg"] != want.message {
					t.Errorf("log %d message = %q, want %q", i+1, line["msg"], want.message)
				}
				if want.message == says.ReadError {
					if line["error"] != unavailable.Error() {
						t.Errorf("read failure log = %v, want error %v", line, unavailable)
					}
				} else if line["backends"] != float64(want.backends) || line["bound"] != float64(bound) {
					t.Errorf("load transition log = %v, want backends %d and bound %d", line, want.backends, bound)
				}
			}
		})
	}
}

func TestAPauseThatItsDeadlineCutsGoesOnAtTheNextCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deadline bool
		want     []string
	}{
		{"cut by its deadline", true, []string{"paused", "continues after 3000 ms"}},
		{"cancelled", false, []string{"paused", "paused", "continues after 1000 ms"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(fakeStart)
			ctx, cut := context.WithCancel(t.Context())
			end := cut
			if row.deadline {
				ctx, end = fake.WithDeadline(ctx, fakeStart.Add(2*time.Second))
				cut = func() {}
			}
			defer end()
			clock := pauseTestClock{Fake: fake, sleep: func(ctx context.Context, d time.Duration) error {
				fake.Set(fake.Now().Add(d))
				if fake.Now().Equal(fakeStart.Add(2 * time.Second)) {
					cut()
				}
				return ctx.Err()
			}}
			busy := loadSignalFunc(func(context.Context) (int, error) {
				if fake.Now().Before(fakeStart.Add(time.Minute + 3*time.Second)) {
					return 3, nil
				}
				return 0, nil
			})
			var logs logtest.Buffer
			pause := NewPause(busy, 3, &clock, slog.New(slog.NewJSONHandler(&logs, nil)), PauseLines{Paused: "paused", Continues: "continues"})
			if err := pause(ctx); err == nil {
				t.Fatal("the cut wait took its batch under load")
			}
			fake.Set(fake.Now().Add(time.Minute))
			if err := pause(t.Context()); err != nil {
				t.Fatalf("the wait after the cut one: %v", err)
			}
			var said []string
			for _, line := range logtest.JSONLines(t, logs.String()) {
				words := line["msg"].(string)
				if took, ends := line["paused_ms"]; ends {
					words += fmt.Sprintf(" after %v ms", took)
				}
				said = append(said, words)
			}
			if !slices.Equal(said, row.want) {
				t.Errorf("the two waits wrote %q, want %q", said, row.want)
			}
		})
	}
}

type loadSignalFunc func(context.Context) (int, error)

func (read loadSignalFunc) Read(ctx context.Context) (int, error) { return read(ctx) }

type pauseTestClock struct {
	*clocktest.Fake
	sleep func(context.Context, time.Duration) error
}

func (c *pauseTestClock) Sleep(ctx context.Context, d time.Duration) error { return c.sleep(ctx, d) }
