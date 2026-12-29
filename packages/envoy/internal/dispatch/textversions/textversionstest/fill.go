package textversionstest

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type Fill struct {
	events  chan struct{}
	logs    *logtest.Buffer
	cancel  context.CancelFunc
	stopped chan struct{}
}

func StartFill(t testing.TB, start func(ctx context.Context, wake <-chan struct{}, logger *slog.Logger) error) *Fill {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	fill := &Fill{events: make(chan struct{}, 1), logs: &logtest.Buffer{}, cancel: cancel, stopped: make(chan struct{})}
	logger := slog.New(slog.NewJSONHandler(fill.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	go func() {
		defer close(fill.stopped)
		if err := start(ctx, fill.events, logger); err != nil {
			t.Errorf("run the keyword fill: %v", err)
		}
	}()
	t.Cleanup(func() { fill.Stop(t) })
	return fill
}

func (f *Fill) Wake() {
	select {
	case f.events <- struct{}{}:
	default:
	}
}

func (f *Fill) Stop(t testing.TB) {
	t.Helper()
	f.cancel()
	testwait.Until(t, "the keyword fill's Run to return once its context ended (the fill's log)", func() (string, bool) {
		select {
		case <-f.stopped:
			return "", true
		default:
			return f.Log(), false
		}
	})
}

func (f *Fill) Log() string {
	return f.logs.String()
}

func (f *Fill) Lines(t testing.TB, prefix string) []string {
	t.Helper()
	var messages []string
	for _, line := range logtest.JSONLines(t, f.logs.String()) {
		if message, _ := line["msg"].(string); strings.HasPrefix(message, prefix) {
			messages = append(messages, message)
		}
	}
	return messages
}

func (f *Fill) Logged(t testing.TB, prefix string) bool {
	t.Helper()
	return len(f.Lines(t, prefix)) > 0
}

func (f *Fill) AwaitLine(t *testing.T, prefix string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("the keyword fill to log a %q line (its log)", prefix), func() (string, bool) {
		if f.Logged(t, prefix) {
			return "", true
		}
		return f.Log(), false
	})
}
