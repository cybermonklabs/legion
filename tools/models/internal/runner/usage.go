package runner

import (
	"context"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/report"
)

// A meter adds up what one check's checker processes used: their user and system CPU time, each
// with the children it waited for, and, for an exhaustive check, the time it spent transpiling its
// entry. A check runs with a meter of its own in its context, and every checker the check starts
// through captureSlots adds to it, so the summary gives that CPU time beside the check's time.
type meter struct {
	mu             sync.Mutex
	cpu, transpile *time.Duration
}

type meterKey struct{}

// metered gives ctx a new meter for one check.
func metered(ctx context.Context) (context.Context, *meter) {
	m := &meter{}
	return context.WithValue(ctx, meterKey{}, m), m
}

func meterOf(ctx context.Context) *meter {
	m, _ := ctx.Value(meterKey{}).(*meter)
	return m
}

func add(total **time.Duration, d *time.Duration) {
	if d == nil {
		return
	}
	if *total == nil {
		*total = new(time.Duration)
	}
	**total += *d
}

// addCPU adds a checker process's CPU time to the check that started it.
func addCPU(ctx context.Context, cpu *time.Duration) {
	if m := meterOf(ctx); m != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		add(&m.cpu, cpu)
	}
}

// addTranspile adds the time an exhaustive check spent transpiling its entry.
func addTranspile(ctx context.Context, elapsed *time.Duration) {
	if m := meterOf(ctx); m != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		add(&m.transpile, elapsed)
	}
}

// transpiled is the time the metered check has spent transpiling so far, zero without a meter.
func (m *meter) transpiled() time.Duration {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.transpile == nil {
		return 0
	}
	return *m.transpile
}

// usage is what the metered check used, with when it ran. A go test's row carries its split.
func (m *meter) usage(at report.Span) report.Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return report.Usage{At: at, CPU: m.cpu, Transpile: m.transpile}
}

// measure runs one check under a meter of its own and returns what it used.
func measure[T any](ctx context.Context, check func(context.Context) T) (T, report.Usage) {
	ctx, m := metered(ctx)
	start := time.Now()
	value := check(ctx)
	return value, m.usage(since(start))
}
